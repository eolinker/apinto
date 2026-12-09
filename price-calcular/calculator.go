package price_calcular

import (
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"

	context_label "github.com/eolinker/apinto/common/context-label"

	"github.com/Knetic/govaluate"
	"github.com/eolinker/eosc/eocontext"
	http_context "github.com/eolinker/eosc/eocontext/http-context"
)

const (
	LabelICalculator = "i_calculator"
)

func SetICalculator(ctx eocontext.EoContext, value ICalculator) {
	ctx.WithValue(LabelICalculator, value)
}

func GetICalculator(ctx eocontext.EoContext) ICalculator {
	v, ok := ctx.Value(LabelICalculator).(ICalculator)
	if !ok {
		return nil
	}
	return v
}

type ICalculator interface {
	ID() string
	Currency() string
	VariablesExtractor() IExtractor
	Calculate(ctx eocontext.EoContext, enableBalance bool, pricingData *PricingData) (*CalculateResult, error)
	CalculateFromChunk(ctx eocontext.EoContext, enableBalance bool, chunk []byte, pricingData *PricingData) (*CalculateResult, error)
	// PreDeduct 计算预扣金额。返回预估扣款销售额与命中的规则 ID；命中免费策略或规则匹配失败时返回 0。
	PreDeduct(ctx eocontext.EoContext, pricingData *PricingData) (float64, string, error)
	// CalculateByRule 根据已知的规则 ID、变量字典与计费规则价格数据，直接计算计费金额结果
	CalculateByRule(ctx eocontext.EoContext, pricingData *PricingData) (*CalculateResult, error)
	Rules(ctx eocontext.EoContext) ([]*ProcessedRule, error)
}

// ProcessedRule 描述一个经过预编译及性能优化的高级定价规则实例。
type ProcessedRule struct {
	id           string      // 规则 ID
	name         string      // 规则名称
	conditions   *Condition  // 规则的递归触发条件树
	costExpr     IExpression // 预编译后的进货价（成本）计算表达式
	saleExpr     IExpression // 预编译后的销售价（计费）计算表达式
	officialExpr IExpression // 预编译后的官方参考价计算表达式
	markedExpr   IExpression // 预编译后的标价计算表达式
	billingMode  string      // 从 saleExpr 中自动推断的计费模式：per_call / per_second / token
}

// CalculateResult 代表高级规则计算后输出的价格评估结果。
type CalculateResult struct {
	Cost     float64 // 进货（成本）价
	Sale     float64 // 销售（计费）价
	Official float64 // 官方参考建议价
	Marked   float64 // 标价
}

// Calculator 高性能定价计算器，其计算所依赖的全部上下文计量属性均通过配置的变量动态提取。
type Calculator struct {
	id                 string
	currency           string           // 扣减所采用的的货币类型（USD, CNY）
	variablesExtractor IExtractor       // 该计算器关联的上下文变量提取调度器
	rules              []*ProcessedRule // 按顺序配置的 ProcessedRule 定价规则链
}

// NewCalculator 根据传入的基础 Config 数据，初始化并预编译一套高性能的定价计算器。
// 每条规则的计费模式会从 SaleExpression 中自动推断：
//   - 表达式引用了 #sale.per_call 视为按次计费
//   - 表达式引用了 #sale.per_second 视为按秒计费
//   - 其余（含 #sale.input_token / #sale.output_token）视为按 token 计费
func NewCalculator(id string, currency string, variables Variables, rules []*Rule) (ICalculator, error) {
	// 初始化自定义变量提取器
	extractor, err := NewVariablesExtractor(variables)
	if err != nil {
		return nil, fmt.Errorf("create variables extractor error: %w", err)
	}

	processedRules := make([]*ProcessedRule, 0, len(rules))
	for _, rule := range rules {
		var costExpr, saleExpr, officialExpr, markedExpr IExpression

		// 预编译进货价计算公式
		if rule.CostExpression != "" {
			expr, err := NewExpression(rule.CostExpression)
			if err != nil {
				return nil, fmt.Errorf("compile cost_expression '%s' error: %w", rule.CostExpression, err)
			}
			costExpr = expr
		}

		// 预编译销售价计算公式
		if rule.SaleExpression != "" {
			expr, err := NewExpression(rule.SaleExpression)
			if err != nil {
				return nil, fmt.Errorf("compile sale_expression '%s' error: %w", rule.SaleExpression, err)
			}
			saleExpr = expr
		}

		if rule.OfficialExpression == "" {
			expr, err := NewExpression(rule.SaleExpression)
			if err != nil {
				return nil, fmt.Errorf("compile official_expression '%s' error: %w", rule.OfficialExpression, err)
			}
			officialExpr = expr
		} else {
			// 预编译官方价计算公式
			expr, err := NewExpression(rule.OfficialExpression)
			if err != nil {
				return nil, fmt.Errorf("compile official_expression '%s' error: %w", rule.OfficialExpression, err)
			}
			officialExpr = expr
		}

		if rule.MarkedExpression == "" {
			expr, err := NewExpression(rule.SaleExpression)
			if err != nil {
				return nil, fmt.Errorf("compile marked_expression '%s' error: %w", rule.MarkedExpression, err)
			}
			markedExpr = expr
		} else {
			// 预编译标价计算公式
			expr, err := NewExpression(rule.MarkedExpression)
			if err != nil {
				return nil, fmt.Errorf("compile marked_expression '%s' error: %w", rule.MarkedExpression, err)
			}
			markedExpr = expr
		}

		processedRules = append(processedRules, &ProcessedRule{
			id:           rule.ID,
			name:         rule.Name,
			conditions:   rule.Conditions,
			costExpr:     costExpr,
			saleExpr:     saleExpr,
			officialExpr: officialExpr,
			markedExpr:   markedExpr,
			billingMode:  detectBillingMode(rule.SaleExpression),
		})
	}

	return &Calculator{
		id:                 id,
		currency:           currency,
		variablesExtractor: extractor,
		rules:              processedRules,
	}, nil
}

// detectBillingMode 通过原始 sale 表达式中引用的价格字段，推断该条规则的计费模式。
// 优先级：per_call > per_second > token。
func detectBillingMode(saleExpr string) string {
	if saleExpr == "" {
		return BillingModeToken
	}
	if strings.Contains(saleExpr, "#sale.per_call") || strings.Contains(saleExpr, "sale_per_call") {
		return BillingModePerCall
	}
	if strings.Contains(saleExpr, "#sale.per_second") || strings.Contains(saleExpr, "sale_per_second") {
		return BillingModePerSecond
	}
	return BillingModeToken
}

func (c *Calculator) ID() string {
	return c.id
}

// Currency 获取计算器币种类型。
func (c *Calculator) Currency() string {
	return c.currency
}

// VariablesExtractor 获取关联的变量提取调度器实例。
func (c *Calculator) VariablesExtractor() IExtractor {
	return c.variablesExtractor
}

// Calculate 根据 EoContext 进行自定义属性抽取，结合从 Redis 获取的最新的资源定价内容执行公式计费。
func (c *Calculator) Calculate(ctx eocontext.EoContext, enableBalance bool, pricingData *PricingData) (*CalculateResult, error) {
	extractor := c.VariablesExtractor()
	if extractor == nil {
		tmp := GetICalculator(ctx)
		if tmp == nil {
			return nil, fmt.Errorf("tmp is nil")
		}
		if tmp.ID() == c.id {
			return nil, fmt.Errorf("not found tmp for id: %s", c.id)
		}
		extractor = tmp.VariablesExtractor()
	}
	rules := c.rules
	if len(rules) == 0 {
		tmp := GetICalculator(ctx)
		if tmp == nil {
			return nil, fmt.Errorf("tmp is nil")
		}
		if tmp.ID() == c.id {
			return nil, fmt.Errorf("not found tmp for id: %s", c.id)
		}
		rs, err := tmp.Rules(ctx)
		if err != nil {
			return nil, err
		}
		rules = rs
	}
	if len(rules) < 1 {
		return nil, errors.New("no pricing rules configured")
	}
	// 动态抓取当前 EoContext 下的所有已配置变量集
	vars := make(map[string]interface{})
	if extractor != nil {
		tmp := extractor.ExtractAll(ctx)
		if tmp != nil {
			vars = tmp
		}
	}

	//if len(vars) < 1 {
	//	return nil, errors.New("no context variables extracted")
	//}
	oldVar := context_label.GetPriceVariables(ctx)
	for k, v := range oldVar {
		_, ok := vars[k]
		if ok {
			continue
		}
		vars[k] = v
	}

	context_label.SetPriceVariables(ctx, vars)
	if !enableBalance {
		return &CalculateResult{}, nil
	}

	if pricingData == nil {
		return nil, errors.New("redis pricing data is required but got nil")
	}

	// 1. 按配置的高级计费规则顺序，依次匹配条件
	strategyId := pricingData.MaxSaleStrategyID()
	var strategyRule *ProcessedRule
	var matchedRule *ProcessedRule
	for _, rule := range rules {
		if matchCondition(rule.conditions, vars) {
			matchedRule = rule
			break
		}
		if rule.id == strategyId {
			strategyRule = rule
		}
	}

	if matchedRule == nil {
		if strategyRule == nil {
			return nil, errors.New("no advanced rules matched the given context variables")
		}
		matchedRule = strategyRule
	}

	context_label.SetChargeRule(ctx, matchedRule.id)
	context_label.SetPriceUnit(ctx, matchedRule.billingMode)
	context_label.SetExprCost(ctx, matchedRule.costExpr.String())
	context_label.SetExprSale(ctx, matchedRule.saleExpr.String())
	context_label.SetExprOfficial(ctx, matchedRule.officialExpr.String())
	if matchedRule.markedExpr != nil {
		context_label.SetExprMarked(ctx, matchedRule.markedExpr.String())
	}
	context_label.SetPriceMatchRule(ctx, matchedRule)
	context_label.SetPriceMatchCondition(ctx, matchedRule.conditions)
	context_label.SetPriceCurrency(ctx, c.Currency())
	params, err := c.generateParams(ctx, vars, pricingData, matchedRule)
	if err != nil {
		return nil, err
	}
	return c.CalculateFromVariables(params, matchedRule)
}

// CalculateFromChunk 根据流式的单个响应原始字节块进行提取转换，结合从 Redis 获取的最新的资源定价内容执行公式计费。
func (c *Calculator) CalculateFromChunk(ctx eocontext.EoContext, enableBalance bool, chunk []byte, pricingData *PricingData) (*CalculateResult, error) {
	extractor := c.VariablesExtractor()
	if extractor == nil {
		calculator := GetICalculator(ctx)
		if calculator == nil {
			return nil, fmt.Errorf("calculator is nil")
		}
		if calculator.ID() == c.id {
			return nil, fmt.Errorf("not found calculator for id: %s", c.id)
		}
		if len(c.rules) == 0 {
			return calculator.CalculateFromChunk(ctx, enableBalance, chunk, pricingData)
		}
		extractor = calculator.VariablesExtractor()
	}

	// 从流式 Chunk 里解包和转换出最新的计量参数变量集
	newVars := make(map[string]interface{})
	if extractor != nil {
		tmp := extractor.ExtractAllFromChunk(ctx, chunk)
		if tmp != nil {
			newVars = tmp
		}
	}
	if len(newVars) < 1 {
		return nil, nil
	}
	vars := context_label.GetPriceVariables(ctx)
	if vars == nil {
		vars = make(map[string]interface{})
	}
	for k, v := range newVars {
		vars[k] = v
	}
	context_label.SetPriceVariables(ctx, vars)
	if !enableBalance {
		return nil, nil
	}
	if pricingData == nil {
		return nil, errors.New("redis pricing data is required but got nil")
	}
	var mr *ProcessedRule
	strategyId := pricingData.MaxSaleStrategyID()
	var strategyRule *ProcessedRule
	maxRule := context_label.GetMaxSaleRule(ctx)
	strategyRule, _ = maxRule.(*ProcessedRule)

	matchedRule := context_label.GetPriceMatchRule(ctx)
	if matchedRule == nil {
		for _, rule := range c.rules {
			if matchCondition(rule.conditions, vars) {
				matchedRule = rule
				break
			}
			if strategyRule == nil && rule.id == strategyId {
				strategyRule = rule
				context_label.SetMaxSaleRule(ctx, strategyRule)
			}
		}
		if matchedRule == nil {
			if strategyRule == nil {
				return nil, errors.New("no advanced rules matched the given context variables")
			}
			matchedRule = strategyRule
		} else {
			context_label.SetPriceMatchRule(ctx, matchedRule)
		}
		mr = matchedRule.(*ProcessedRule)
		context_label.SetChargeRule(ctx, mr.id)
		context_label.SetPriceUnit(ctx, mr.billingMode)
		context_label.SetExprCost(ctx, mr.costExpr.String())
		context_label.SetExprSale(ctx, mr.saleExpr.String())
		context_label.SetExprOfficial(ctx, mr.officialExpr.String())
		if mr.markedExpr != nil {
			context_label.SetExprMarked(ctx, mr.markedExpr.String())
		}
		context_label.SetPriceMatchCondition(ctx, mr.conditions)

	} else {
		mr = matchedRule.(*ProcessedRule)
	}

	params, err := c.generateParams(ctx, vars, pricingData, mr)
	if err != nil {
		return nil, err
	}
	return c.CalculateFromVariables(params, mr)
}

// parseDiscountRat 使用十进制有理数解析折扣字符串，避免 float64 除法（如 d/100.0）引入二进制浮点误差。
func parseDiscountRat(dStr string) *big.Rat {
	dStr = strings.TrimSpace(dStr)
	if dStr == "" {
		return big.NewRat(1, 1)
	}
	d, err := strconv.ParseFloat(dStr, 64)
	if err != nil || d <= 0 || math.IsNaN(d) || math.IsInf(d, 0) {
		return big.NewRat(1, 1)
	}
	r, ok := new(big.Rat).SetString(dStr)
	if !ok || r.Sign() <= 0 {
		return big.NewRat(1, 1)
	}
	if r.Cmp(big.NewRat(1, 1)) > 0 {
		r.Quo(r, big.NewRat(100, 1))
	}
	return r
}

func float64ToDecimalRat(v float64) (*big.Rat, bool) {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return nil, false
	}
	return new(big.Rat).SetString(strconv.FormatFloat(v, 'f', -1, 64))
}

// ParseDiscount 解析折扣字符串。若为空或<=0默认 1.0；若 > 1 则按百分比除以 100；否则直接使用浮点数。
func ParseDiscount(dStr string) float64 {
	f, _ := parseDiscountRat(dStr).Float64()
	return f
}

// 生成计费参数
func (c *Calculator) generateParams(ctx eocontext.EoContext, vars map[string]interface{}, pricingData *PricingData, matchedRule *ProcessedRule) (map[string]interface{}, error) {
	var plan *PricePlan
	if matchedRule.id != "" {
		// 从缓存中获取对应的价格包
		plan = pricingData.Strategy[matchedRule.id]
	}
	if plan == nil {
		plan = pricingData.Strategy["base"]
		if plan == nil {
			return nil, fmt.Errorf("neither price plan for rule '%s' nor base pricing plan is configured in strategy", matchedRule.id)
		}
	}

	// 3. 构建公式运行所需的上下文变量 map (合并自定义提取变量与绑定的动态价格变量)
	params := make(map[string]interface{}, len(vars)+len(plan.Cost)+len(plan.Sale)+len(plan.Official)+len(plan.Marked)+2)

	for k, v := range vars {
		params[k] = v
		if k == context_label.LabelCacheToken {
			context_label.SetCacheToken(ctx, fmt.Sprintf("%v", v))
		} else if k == context_label.LabelCacheWrites {
			context_label.SetCacheWrites(ctx, fmt.Sprintf("%v", v))
		}
	}
	if _, ok := vars[context_label.LabelCacheToken]; !ok {
		if ct := context_label.GetCacheToken(ctx); ct != "" {
			if f, err := strconv.ParseFloat(ct, 64); err == nil {
				params[context_label.LabelCacheToken] = f
			}
		}
	}
	if _, ok := vars[context_label.LabelCacheWrites]; !ok {
		if cw := context_label.GetCacheWrites(ctx); cw != "" {
			if f, err := strconv.ParseFloat(cw, 64); err == nil {
				params[context_label.LabelCacheWrites] = f
			}
		}
	}
	for k, v := range plan.Cost {
		params["cost_"+k] = v
	}

	discountRat := big.NewRat(1, 1)
	if ctx != nil {
		if dStr := context_label.GetDiscount(ctx); dStr != "" {
			discountRat = parseDiscountRat(dStr)
		}
	}
	hasDiscount := discountRat.Cmp(big.NewRat(1, 1)) != 0

	costFloorApplied := false
	actualSale := make(map[string]float64, len(plan.Sale))
	for k, v := range plan.Sale {
		actualUnit := v
		var actualRat *big.Rat
		if hasDiscount {
			if vRat, ok := float64ToDecimalRat(v); ok {
				actualRat = new(big.Rat).Mul(vRat, discountRat)
				actualUnit, _ = actualRat.Float64()
			} else {
				d, _ := discountRat.Float64()
				actualUnit = v * d
			}
		}
		if costUnit, ok := plan.Cost[k]; ok {
			belowCost := false
			if actualRat != nil {
				if costRat, ok := float64ToDecimalRat(costUnit); ok {
					belowCost = actualRat.Cmp(costRat) < 0
				} else {
					belowCost = actualUnit < costUnit
				}
			} else {
				belowCost = actualUnit < costUnit
			}
			if belowCost {
				actualUnit = costUnit
				costFloorApplied = true
			}
		}
		actualSale[k] = actualUnit
		params["sale_"+k] = actualUnit
	}

	for k, v := range plan.Official {
		params["official_"+k] = v
	}
	for k, v := range plan.Marked {
		params["marked_"+k] = v
	}

	if ctx != nil {
		if costFloorApplied {
			context_label.SetCostFloorApplied(ctx, true)
		}
		context_label.SetPriceCost(ctx, plan.Cost)
		context_label.SetPriceSale(ctx, actualSale)
		context_label.SetPriceOfficial(ctx, plan.Official)
		context_label.SetPriceMarked(ctx, plan.Marked)
		context_label.SetPriceUnit(ctx, matchedRule.billingMode)
		if matchedRule.costExpr != nil {
			context_label.SetNumExprCost(ctx, matchedRule.costExpr.NumExpr(params))
		}
		if matchedRule.saleExpr != nil {
			context_label.SetNumExprSale(ctx, matchedRule.saleExpr.NumExpr(params))
		}
	}
	return params, nil
}

// CalculateFromVariables 根据给定的参数变量字典与从 Redis 中读取的最新资源定价大 JSON，
// 执行高级规则链条的条件评估匹配，绑定价格并进行表达式最终计费计算。
func (c *Calculator) CalculateFromVariables(params map[string]interface{}, matchedRule *ProcessedRule) (*CalculateResult, error) {
	// 计算成本价
	costPrice, err := evaluateExpression(matchedRule.costExpr.Expr(), params)
	if err != nil {
		return nil, fmt.Errorf("evaluate cost_expression failed: %w", err)
	}

	// 计算销售价
	salePrice, err := evaluateExpression(matchedRule.saleExpr.Expr(), params)
	if err != nil {
		return nil, fmt.Errorf("evaluate sale_expression failed: %w", err)
	}

	// 6. 计算官方建议售价
	officialPrice := salePrice
	if matchedRule.officialExpr != nil {
		op, err := evaluateExpression(matchedRule.officialExpr.Expr(), params)
		if err == nil {
			officialPrice = op
		}
	}

	// 7. 计算标价
	markedPrice := salePrice
	if matchedRule.markedExpr != nil {
		mp, err := evaluateExpression(matchedRule.markedExpr.Expr(), params)
		if err == nil {
			markedPrice = mp
		}
	}

	return &CalculateResult{
		Cost:     costPrice,
		Sale:     salePrice,
		Official: officialPrice,
		Marked:   markedPrice,
	}, nil
}

// CalculateByRule 根据已知的规则 ID、提取出的变量字典与租户计费价格数据，直接计算出新金额结果。
func (c *Calculator) CalculateByRule(ctx eocontext.EoContext, pricingData *PricingData) (*CalculateResult, error) {
	if pricingData == nil {
		return nil, errors.New("pricing data is required but got nil")
	}
	vars := context_label.GetPriceVariables(ctx)

	matchedRuleVal := context_label.GetPriceMatchRule(ctx)
	matchedRule, ok := matchedRuleVal.(*ProcessedRule)
	if !ok {
		return nil, errors.New("matched rule is not of type *ProcessedRule")
	}

	params, err := c.generateParams(ctx, vars, pricingData, matchedRule)
	if err != nil {
		return nil, err
	}

	// 执行公式计算
	return c.CalculateFromVariables(params, matchedRule)
}

func (c *Calculator) Rules(ctx eocontext.EoContext) ([]*ProcessedRule, error) {
	if len(c.rules) == 0 {
		calculator := GetICalculator(ctx)
		if calculator == nil {
			return nil, fmt.Errorf("calculator is nil")
		}
		if calculator.ID() == c.id {
			return nil, fmt.Errorf("not found calculator for id: %s", c.id)
		}
		return calculator.Rules(ctx)
	}
	return c.rules, nil
}

// PreDeduct 计算预扣金额。返回预估扣款销售额与命中的规则 ID；命中免费策略或规则匹配失败时返回 0。
func (c *Calculator) PreDeduct(ctx eocontext.EoContext, pricingData *PricingData) (float64, string, error) {
	extractor := c.VariablesExtractor()
	if extractor == nil {
		calculator := GetICalculator(ctx)
		if calculator == nil {
			return 0, "", fmt.Errorf("calculator is nil")
		}
		if len(c.rules) == 0 {
			return calculator.PreDeduct(ctx, pricingData)
		}

		extractor = calculator.VariablesExtractor()
	}
	vars := make(map[string]interface{})
	if extractor != nil {
		tmp := extractor.ExtractAll(ctx)
		if tmp != nil {
			vars = tmp
		}
	}
	oldVar := context_label.GetPriceVariables(ctx)
	for k, v := range oldVar {
		if _, ok := vars[k]; ok {
			continue
		}
		vars[k] = v
	}
	context_label.SetPriceVariables(ctx, vars)

	if pricingData == nil {
		return 0, "", errors.New("redis pricing data is required but got nil")
	}

	matchedRule := c.rules[0]

	plan := pricingData.Strategy[matchedRule.id]
	if plan == nil {
		return 0, matchedRule.id, nil
	}

	switch matchedRule.billingMode {
	case BillingModePerCall:
		// 按次计费：直接取 per_call 销售价
		if v, ok := plan.Sale["per_call"]; ok {
			return v, matchedRule.id, nil
		}
		return 0, matchedRule.id, nil
	case BillingModePerSecond:
		// 按秒计费：预扣 PreDeductSecondsForPerSecond 秒的销售价
		if v, ok := plan.Sale["per_second"]; ok {
			return v * float64(PreDeductSecondsForPerSecond), matchedRule.id, nil
		}
		return 0, matchedRule.id, nil
	case BillingModeToken:
		// 按 token 计费：
		//   - 优先从上下文变量中读取 input_token 作为预估请求 token 数
		//   - 预扣 = input_token 成本 + 预估输出成本 * 安全系数
		//   - 预估输出成本：图片/视频模型固定按 1M token 单价扣除；
		//                  文本模型按 10K token 单价（即百万 token 单价 1%）
		//   - 单价表按百万 token 单价配置，实际扣款需除以 PriceTokenScale (1M)
		//   - 模型类型从上下文 label "model_type" 中读取，默认视为 text 模型
		inputPrice := plan.Sale["input_token"]
		outputPrice := plan.Sale["output_token"]

		// 读取上下文中的 input_token label / 变量作为预估请求 token 数
		var inputTokens float64
		if v, ok := vars[LabelInputToken]; ok {
			inputTokens = toFloat64(v)
		}
		if inputTokens <= 0 {
			if s := ctxLabel(ctx, LabelInputToken); s != "" {
				if f, err := strconv.ParseFloat(s, 64); err == nil {
					inputTokens = f
				}
			}
		}

		// 请求 token 成本
		inputCost := inputTokens * inputPrice / float64(PriceTokenScale)

		// 预估输出 token 数：根据上下文 label "model_type" 分配
		modelType := ctxLabel(ctx, LabelModelType)
		var estimatedOutputTokens float64
		switch modelType {
		case ModelTypeImage:
			estimatedOutputTokens = float64(PreDeductTokensImage)
		case ModelTypeVideo:
			estimatedOutputTokens = float64(PreDeductTokensVideo)
		default:
			// text 或未指定：按 10K token 计
			estimatedOutputTokens = float64(PreDeductOutputTokensText)
		}
		outputCost := estimatedOutputTokens * outputPrice / float64(PriceTokenScale)

		estimated := inputCost + outputCost*DefaultSafetyFactor
		return estimated, matchedRule.id, nil
	}
	return 0, matchedRule.id, nil
}

// toFloat64 尝试将任意常见的数值/字符串类型转为 float64，转换失败返回 0。
func toFloat64(v interface{}) float64 {
	switch t := v.(type) {
	case float64:
		return t
	case float32:
		return float64(t)
	case int:
		return float64(t)
	case int32:
		return float64(t)
	case int64:
		return float64(t)
	case string:
		if f, err := strconv.ParseFloat(t, 64); err == nil {
			return f
		}
	}
	return 0
}

// ctxLabel 尝试从 http_context 的 label 中读取字符串值，非 http 上下文返回空串。
func ctxLabel(ctx eocontext.EoContext, key string) string {
	httpCtx, err := http_context.Assert(ctx)
	if err != nil {
		return ""
	}
	return httpCtx.GetLabel(key)
}

// evaluateExpression 使用 govaluate 执行浮点数公式计算。
func evaluateExpression(expr *govaluate.EvaluableExpression, params map[string]interface{}) (float64, error) {
	if expr == nil {
		return 0, nil
	}
	for _, v := range expr.Vars() {
		if _, ok := params[v]; !ok {
			params[v] = 0
		}
	}
	result, err := expr.Evaluate(params)
	if err != nil {
		return 0, err
	}
	switch val := result.(type) {
	case float64:
		return val, nil
	case float32:
		return float64(val), nil
	case int:
		return float64(val), nil
	case int64:
		return float64(val), nil
	default:
		str := fmt.Sprintf("%v", result)
		f, err := strconv.ParseFloat(str, 64)
		if err != nil {
			return 0, fmt.Errorf("expression result is not a number: %v", result)
		}
		return f, nil
	}
}

// matchBasicRule 负责根据指定的逻辑类型，评估一个基础条件（BasicRule）是否在当前的 parameters 下成立。
func matchBasicRule(rule *BasicRule, params map[string]interface{}) bool {
	val, exists := params[rule.Key]
	if !exists {
		return false
	}

	switch rule.Type {
	case "array":
		var actual []interface{}
		switch v := val.(type) {
		case []interface{}:
			actual = v
		case []string:
			actual = make([]interface{}, len(v))
			for i, s := range v {
				actual[i] = s
			}
		case []int64:
			actual = make([]interface{}, len(v))
			for i, s := range v {
				actual[i] = s
			}
		case []float64:
			actual = make([]interface{}, len(v))
			for i, s := range v {
				actual[i] = s
			}
		default:
			// Treat single value as a single-element array
			actual = []interface{}{v}
		}

		// Helper to check if actual array contains a string representation of any expected value
		contains := func(expected string) bool {
			for _, item := range actual {
				if fmt.Sprintf("%v", item) == expected {
					return true
				}
			}
			return false
		}

		switch rule.Op {
		case "==", "in":
			// For "in" or "==", we split rule.Value by commas and check if any expected value is contained in the actual array
			parts := strings.Split(rule.Value, ",")
			for _, p := range parts {
				if contains(strings.TrimSpace(p)) {
					return true
				}
			}
			return false
		case "!=":
			parts := strings.Split(rule.Value, ",")
			for _, p := range parts {
				if contains(strings.TrimSpace(p)) {
					return false
				}
			}
			return true
		}
	case "integer":
		var actual int64
		switch v := val.(type) {
		case int:
			actual = int64(v)
		case int32:
			actual = int64(v)
		case int64:
			actual = v
		case float64:
			actual = int64(v)
		case float32:
			actual = int64(v)
		case string:
			i, err := strconv.ParseInt(v, 10, 64)
			if err != nil {
				return false
			}
			actual = i
		default:
			return false
		}

		switch rule.Op {
		case ">":
			expect, err := strconv.ParseInt(rule.Value, 10, 64)
			if err != nil {
				return false
			}
			return actual > expect
		case ">=":
			expect, err := strconv.ParseInt(rule.Value, 10, 64)
			if err != nil {
				return false
			}
			return actual >= expect
		case "==":
			expect, err := strconv.ParseInt(rule.Value, 10, 64)
			if err != nil {
				return false
			}
			return actual == expect
		case "<":
			expect, err := strconv.ParseInt(rule.Value, 10, 64)
			if err != nil {
				return false
			}
			return actual < expect
		case "<=":
			expect, err := strconv.ParseInt(rule.Value, 10, 64)
			if err != nil {
				return false
			}
			return actual <= expect
		case "!=":
			expect, err := strconv.ParseInt(rule.Value, 10, 64)
			if err != nil {
				return false
			}
			return actual != expect
		case "in":
			parts := strings.Split(rule.Value, ",")
			for _, p := range parts {
				if exp, err := strconv.ParseInt(strings.TrimSpace(p), 10, 64); err == nil && actual == exp {
					return true
				}
			}
			return false
		}
	case "float":
		var actual float64
		switch v := val.(type) {
		case float64:
			actual = v
		case float32:
			actual = float64(v)
		case int:
			actual = float64(v)
		case int64:
			actual = float64(v)
		case string:
			f, err := strconv.ParseFloat(v, 64)
			if err != nil {
				return false
			}
			actual = f
		default:
			return false
		}

		switch rule.Op {
		case ">":
			expect, err := strconv.ParseFloat(rule.Value, 64)
			if err != nil {
				return false
			}
			return actual > expect
		case ">=":
			expect, err := strconv.ParseFloat(rule.Value, 64)
			if err != nil {
				return false
			}
			return actual >= expect
		case "==":
			expect, err := strconv.ParseFloat(rule.Value, 64)
			if err != nil {
				return false
			}
			return actual == expect
		case "<":
			expect, err := strconv.ParseFloat(rule.Value, 64)
			if err != nil {
				return false
			}
			return actual < expect
		case "<=":
			expect, err := strconv.ParseFloat(rule.Value, 64)
			if err != nil {
				return false
			}
			return actual <= expect
		case "!=":
			expect, err := strconv.ParseFloat(rule.Value, 64)
			if err != nil {
				return false
			}
			return actual != expect
		}
	case "boolean":
		var actual bool
		switch v := val.(type) {
		case bool:
			actual = v
		case string:
			b, err := strconv.ParseBool(v)
			if err != nil {
				return false
			}
			actual = b
		default:
			return false
		}

		expect, err := strconv.ParseBool(rule.Value)
		if err != nil {
			return false
		}

		switch rule.Op {
		case "==":
			return actual == expect
		case "!=":
			return actual != expect
		}
	case "string":
		actual := fmt.Sprintf("%v", val)
		expect := rule.Value

		switch rule.Op {
		case "==":
			return actual == expect
		case "!=":
			return actual != expect
		case "in":
			parts := strings.Split(rule.Value, ",")
			for _, p := range parts {
				if actual == strings.TrimSpace(p) {
					return true
				}
			}
			return false
		}
	}
	return false
}

// matchCondition 驱动执行整个规则级条件系统的递归评估入口。
func matchCondition(cond *Condition, params map[string]interface{}) bool {
	if cond == nil {
		return true
	}
	// 优先评估 AllOf 条件群
	if len(cond.AllOf) > 0 {
		for _, allOf := range cond.AllOf {
			if !matchBasicRule(allOf, params) {
				return false
			}
		}
		return true
	}
	// 评估 Item 条件群
	if len(cond.OneOf) > 0 {
		for _, anyOf := range cond.OneOf {
			if matchBasicRule(anyOf, params) {
				return true
			}
		}
		return false
	}
	return true
}

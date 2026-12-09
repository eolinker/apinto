package price_calcular

import (
	"context"
	"testing"

	context_label "github.com/eolinker/apinto/common/context-label"
	http_context "github.com/eolinker/eosc/eocontext/http-context"
)

type mockResp struct {
	http_context.IResponse
	body []byte
}

func (m *mockResp) GetBody() []byte {
	return m.body
}

type mockContext struct {
	http_context.IHttpContext
	labels map[string]string
	values map[string]interface{}
	resp   *mockResp
}

func newMockContext(body []byte) *mockContext {
	return &mockContext{
		labels: make(map[string]string),
		values: make(map[string]interface{}),
		resp:   &mockResp{body: body},
	}
}

func (m *mockContext) Context() context.Context {
	return context.Background()
}

func (m *mockContext) Assert(i interface{}) error {
	if v, ok := i.(*http_context.IHttpContext); ok {
		*v = m
		return nil
	}
	return nil
}

func (m *mockContext) Value(key interface{}) interface{} {
	if k, ok := key.(string); ok {
		return m.values[k]
	}
	return nil
}

func (m *mockContext) WithValue(key, val interface{}) {
	if k, ok := key.(string); ok {
		m.values[k] = val
	}
}

func (m *mockContext) GetLabel(key string) string {
	return m.labels[key]
}

func (m *mockContext) SetLabel(key, val string) {
	m.labels[key] = val
}

func (m *mockContext) Response() http_context.IResponse {
	return m.resp
}

func TestCalculator_Calculate(t *testing.T) {
	variables := Variables{
		"input_token": {
			Source: "response_body",
			Path:   "usage.prompt_tokens",
			Type:   "integer",
		},
		"output_token": {
			Source: "response_body",
			Path:   "usage.completion_tokens",
			Type:   "integer",
		},
	}

	rules := []*Rule{
		{
			ID:                 "rule_001",
			Name:               "通用 token 计费规则",
			CostExpression:     "cost_input_token * input_token / 1000000 + cost_output_token * output_token / 1000000",
			SaleExpression:     "sale_input_token * input_token / 1000000 + sale_output_token * output_token / 1000000",
			OfficialExpression: "official_input_token * input_token / 1000000 + official_output_token * output_token / 1000000",
			MarkedExpression:   "marked_input_token * input_token / 1000000 + marked_output_token * output_token / 1000000",
		},
	}

	calc, err := NewCalculator("aa", "USD", variables, rules)
	if err != nil {
		t.Fatalf("NewCalculator failed: %v", err)
	}

	ruleList, err := calc.Rules(nil)
	if err != nil || len(ruleList) == 0 {
		t.Fatalf("calc.Rules failed: %v", err)
	}

	matchedRule := ruleList[0]

	params := map[string]interface{}{
		"input_token":           int64(1000000), // 1M tokens
		"output_token":          int64(500000),  // 0.5M tokens
		"cost_input_token":      1.0,
		"cost_output_token":     2.0,
		"sale_input_token":      2.0,
		"sale_output_token":     4.0,
		"official_input_token":  3.0,
		"official_output_token": 6.0,
		"marked_input_token":    5.0,
		"marked_output_token":   10.0,
	}

	res, err := calc.(*Calculator).CalculateFromVariables(params, matchedRule)
	if err != nil {
		t.Fatalf("CalculateFromVariables error: %v", err)
	}

	// Cost = 1.0 * 1M/1M + 2.0 * 0.5M/1M = 1.0 + 1.0 = 2.0
	expectedCost := 2.0
	// Sale = 2.0 * 1M/1M + 4.0 * 0.5M/1M = 2.0 + 2.0 = 4.0
	expectedSale := 4.0
	// Official = 3.0 * 1M/1M + 6.0 * 0.5M/1M = 3.0 + 3.0 = 6.0
	expectedOfficial := 6.0
	// Marked = 5.0 * 1M/1M + 10.0 * 0.5M/1M = 5.0 + 5.0 = 10.0
	expectedMarked := 10.0

	if res.Cost != expectedCost {
		t.Errorf("Cost got %f, want %f", res.Cost, expectedCost)
	}
	if res.Sale != expectedSale {
		t.Errorf("Sale got %f, want %f", res.Sale, expectedSale)
	}
	if res.Official != expectedOfficial {
		t.Errorf("Official got %f, want %f", res.Official, expectedOfficial)
	}
	if res.Marked != expectedMarked {
		t.Errorf("Marked got %f, want %f", res.Marked, expectedMarked)
	}
}

func TestCalculator_GeminiUsageBilling(t *testing.T) {
	variables := Variables{
		"input_token": {
			Source: "response_body",
			Path:   "$.usageMetadata.promptTokenCount",
			Type:   "integer",
		},
		"output_token": {
			Source: "response_body",
			Path:   "$.usageMetadata.candidatesTokenCount",
			Type:   "integer",
		},
		"cache_token": {
			Source: "response_body",
			Path:   "$.usageMetadata.cachedContentTokenCount",
			Type:   "integer",
		},
		"thoughts_token": {
			Source: "response_body",
			Path:   "$.usageMetadata.thoughtsTokenCount",
			Type:   "integer",
		},
		"output_text_token": {
			Source: "response_body",
			Path:   "$.usageMetadata.candidatesTokensDetails[?(@.modality=='TEXT')].tokenCount",
			Type:   "integer",
		},
		"output_image_token": {
			Source: "response_body",
			Path:   "$.usageMetadata.candidatesTokensDetails[?(@.modality=='IMAGE')].tokenCount",
			Type:   "integer",
		},
		"total_token": {
			Source: "response_body",
			Path:   "$.usageMetadata.totalTokenCount",
			Type:   "integer",
		},
	}

	rules := []*Rule{
		{
			ID:             "base",
			Name:           "基本计费规则",
			CostExpression: "(input_token * #cost.input_token + cache_token * #cost.cache_token + (output_text_token + thoughts_token) * #cost.output_text_token + output_image_token * #cost.output_image_token) / 1000000",
			SaleExpression: "(input_token * #sale.input_token + cache_token * #sale.cache_token + (output_text_token + thoughts_token) * #sale.output_text_token + output_image_token * #sale.output_image_token) / 1000000",
		},
	}

	calc, err := NewCalculator("gemini_calc", "USD", variables, rules)
	if err != nil {
		t.Fatalf("NewCalculator failed: %v", err)
	}

	rawResp := []byte(`{
  "usageMetadata": {
    "promptTokenCount": 41,
    "candidatesTokenCount": 1120,
    "totalTokenCount": 2040,
    "trafficType": "ON_DEMAND",
    "promptTokensDetails": [
      {
        "modality": "TEXT",
        "tokenCount": 41
      }
    ],
    "candidatesTokensDetails": [
      {
        "modality": "IMAGE",
        "tokenCount": 1120
      }
    ],
    "thoughtsTokenCount": 879
  }
}`)

	_ = calc
	ctx := newMockContext(rawResp)
	extractor := calc.VariablesExtractor()
	vars := extractor.ExtractAll(ctx)

	expectedVars := map[string]int64{
		"input_token":        41,
		"output_token":       1120,
		"cache_token":        0,
		"thoughts_token":     879,
		"output_text_token":  0,
		"output_image_token": 1120,
		"total_token":        2040,
	}

	for k, expected := range expectedVars {
		actual, ok := vars[k]
		if !ok {
			t.Errorf("missing variable %s", k)
			continue
		}
		if actual != expected {
			t.Errorf("variable %s got %v (%T), want %v", k, actual, actual, expected)
		}
	}

	pricingData := &PricingData{
		Strategy: map[string]*PricePlan{
			"base": {
				Cost: map[string]float64{
					"input_token":        1.0,
					"cache_token":        0.5,
					"output_text_token":  2.0,
					"output_image_token": 10.0,
				},
				Sale: map[string]float64{
					"input_token":        2.0,
					"cache_token":        1.0,
					"output_text_token":  4.0,
					"output_image_token": 20.0,
				},
			},
		},
	}

	res, err := calc.Calculate(ctx, true, pricingData)
	if err != nil {
		t.Fatalf("calc.Calculate failed: %v", err)
	}

	// Cost: (41 * 1.0 + 0 * 0.5 + (0 + 879) * 2.0 + 1120 * 10.0) / 1000000 = (41 + 1758 + 11200) / 1000000 = 0.012999
	expectedCost := 0.012999
	// Sale: (41 * 2.0 + 0 * 1.0 + (0 + 879) * 4.0 + 1120 * 20.0) / 1000000 = (82 + 3516 + 22400) / 1000000 = 0.025998
	expectedSale := 0.025998

	if res.Cost != expectedCost {
		t.Errorf("Cost got %f, want %f", res.Cost, expectedCost)
	}
	if res.Sale != expectedSale {
		t.Errorf("Sale got %f, want %f", res.Sale, expectedSale)
	}

	if gotUnit := context_label.GetPriceUnit(ctx); gotUnit != BillingModeToken {
		t.Errorf("price_unit got %q, want %q", gotUnit, BillingModeToken)
	}
	wantCostNumExpr := "(41 * 1 + 0 * 0.5 + (0 + 879) * 2 + 1120 * 10) / 1000000"
	if gotCostNumExpr := context_label.GetNumExprCost(ctx); gotCostNumExpr != wantCostNumExpr {
		t.Errorf("cost_num_expr got %q, want %q", gotCostNumExpr, wantCostNumExpr)
	}
	wantSaleNumExpr := "(41 * 2 + 0 * 1 + (0 + 879) * 4 + 1120 * 20) / 1000000"
	if gotSaleNumExpr := context_label.GetNumExprSale(ctx); gotSaleNumExpr != wantSaleNumExpr {
		t.Errorf("sale_num_expr got %q, want %q", gotSaleNumExpr, wantSaleNumExpr)
	}
}

func TestCalculator_PromptCacheTokensAndWrites(t *testing.T) {
	variables := Variables{
		"input_token": {
			Source: "response_body",
			Path:   "usage.prompt_tokens",
			Type:   "integer",
		},
		"output_token": {
			Source: "response_body",
			Path:   "usage.completion_tokens",
			Type:   "integer",
		},
		"cache_token": {
			Source: "response_body",
			Path:   "usage.prompt_tokens_details.cached_tokens",
			Type:   "integer",
		},
		"cache_writes": {
			Source: "response_body",
			Path:   "usage.cache_creation_input_tokens",
			Type:   "integer",
		},
	}

	rules := []*Rule{
		{
			ID:             "cache_rule",
			Name:           "Prompt Cache 计费规则",
			CostExpression: "(input_token * #cost.input_token + cache_token * #cost.cache_token + cache_writes * #cost.cache_writes + output_token * #cost.output_token) / 1000000",
			SaleExpression: "(input_token * #sale.input_token + cache_token * #sale.cache_token + cache_writes * #sale.cache_writes + output_token * #sale.output_token) / 1000000",
		},
	}

	calc, err := NewCalculator("cache_calc", "USD", variables, rules)
	if err != nil {
		t.Fatalf("NewCalculator failed: %v", err)
	}

	rawResp := []byte(`{
  "usage": {
    "prompt_tokens": 1000,
    "completion_tokens": 500,
    "prompt_tokens_details": {
      "cached_tokens": 800
    },
    "cache_creation_input_tokens": 200
  }
}`)

	ctx := newMockContext(rawResp)
	pricingData := &PricingData{
		Strategy: map[string]*PricePlan{
			"cache_rule": {
				Cost: map[string]float64{
					"input_token":  2.5,
					"cache_token":  1.25,
					"cache_writes": 3.75,
					"output_token": 10.0,
				},
				Sale: map[string]float64{
					"input_token":  5.0,
					"cache_token":  2.5,
					"cache_writes": 7.5,
					"output_token": 20.0,
				},
			},
		},
	}

	res, err := calc.Calculate(ctx, true, pricingData)
	if err != nil {
		t.Fatalf("calc.Calculate failed: %v", err)
	}

	// Cost: (1000*2.5 + 800*1.25 + 200*3.75 + 500*10.0) / 1000000 = (2500 + 1000 + 750 + 5000) / 1000000 = 9250 / 1000000 = 0.00925
	expectedCost := 0.00925
	// Sale: (1000*5.0 + 800*2.5 + 200*7.5 + 500*20.0) / 1000000 = (5000 + 2000 + 1500 + 10000) / 1000000 = 18500 / 1000000 = 0.0185
	expectedSale := 0.0185

	if res.Cost != expectedCost {
		t.Errorf("Cost got %f, want %f", res.Cost, expectedCost)
	}
	if res.Sale != expectedSale {
		t.Errorf("Sale got %f, want %f", res.Sale, expectedSale)
	}

	// 验证 context label 中是否同步了 cache_token 与 cache_writes
	if got := context_label.GetCacheToken(ctx); got != "800" {
		t.Errorf("context cache_token got %s, want 800", got)
	}
	if got := context_label.GetCacheWrites(ctx); got != "200" {
		t.Errorf("context cache_writes got %s, want 200", got)
	}
}

func TestCalculator_DiscountAndUnitPriceCostFloor(t *testing.T) {
	variables := Variables{
		"input_token": {
			Source: "response_body",
			Path:   "usage.prompt_tokens",
			Type:   "integer",
		},
		"output_token": {
			Source: "response_body",
			Path:   "usage.completion_tokens",
			Type:   "integer",
		},
	}

	rules := []*Rule{
		{
			ID:             "token_rule",
			Name:           "Token 计费规则",
			CostExpression: "(input_token * #cost.input_token + output_token * #cost.output_token) / 1000000",
			SaleExpression: "(input_token * #sale.input_token + output_token * #sale.output_token) / 1000000",
		},
	}

	calc, err := NewCalculator("discount_test", "USD", variables, rules)
	if err != nil {
		t.Fatalf("NewCalculator failed: %v", err)
	}

	rawResp := []byte(`{
		"usage": {
			"prompt_tokens": 1000000,
			"completion_tokens": 1000000
		}
	}`)
	ctx := newMockContext(rawResp)
	// 设置 6 折
	context_label.SetDiscount(ctx, "0.6")

	pricingData := &PricingData{
		Strategy: map[string]*PricePlan{
			"token_rule": {
				Cost: map[string]float64{
					"input_token":  1.0,
					"output_token": 2.0,
				},
				Sale: map[string]float64{
					"input_token":  2.0, // 2.0 * 0.6 = 1.2 > 1.0 (成本) => 1.2
					"output_token": 3.0, // 3.0 * 0.6 = 1.8 < 2.0 (成本) => 触发单价保底 2.0
				},
			},
		},
	}

	res, err := calc.Calculate(ctx, true, pricingData)
	if err != nil {
		t.Fatalf("calc.Calculate failed: %v", err)
	}

	expectedCost := 3.0 // (1M * 1.0 + 1M * 2.0) / 1M = 3.0
	expectedSale := 3.2 // (1M * 1.2 + 1M * 2.0) / 1M = 3.2

	if res.Cost != expectedCost {
		t.Errorf("Cost got %f, want %f", res.Cost, expectedCost)
	}
	if res.Sale != expectedSale {
		t.Errorf("Sale got %f, want %f", res.Sale, expectedSale)
	}

	if !context_label.GetCostFloorApplied(ctx) {
		t.Errorf("expected cost_floor_applied to be true")
	}

	wantSaleNumExpr := "(1000000 * 1.2 + 1000000 * 2) / 1000000"
	if got := context_label.GetNumExprSale(ctx); got != wantSaleNumExpr {
		t.Errorf("sale_num_expr got %q, want %q", got, wantSaleNumExpr)
	}
}

func TestCalculator_DiscountFloatPrecision(t *testing.T) {
	variables := Variables{
		"duration": {
			Source: "response_body",
			Path:   "duration",
			Type:   "integer",
		},
	}
	rules := []*Rule{
		{
			ID:             "per_second_rule",
			Name:           "按秒计费规则",
			CostExpression: "duration * #cost.per_second",
			SaleExpression: "duration * #sale.per_second",
		},
	}

	calc, err := NewCalculator("discount_precision", "USD", variables, rules)
	if err != nil {
		t.Fatalf("NewCalculator failed: %v", err)
	}

	for _, discountStr := range []string{"0.8", "80"} {
		ctx := newMockContext([]byte(`{"duration": 5}`))
		context_label.SetDiscount(ctx, discountStr)

		pricingData := &PricingData{
			Strategy: map[string]*PricePlan{
				"per_second_rule": {
					Cost: map[string]float64{"per_second": 0.04},
					Sale: map[string]float64{"per_second": 0.067},
				},
			},
		}

		res, err := calc.Calculate(ctx, true, pricingData)
		if err != nil {
			t.Fatalf("discount=%s calc.Calculate failed: %v", discountStr, err)
		}

		if res.Sale != 0.268 {
			t.Errorf("discount=%s Sale got %v, want 0.268", discountStr, res.Sale)
		}
		if got := context_label.GetNumExprSale(ctx); got != "5 * 0.0536" {
			t.Errorf("discount=%s sale_num_expr got %q, want %q", discountStr, got, "5 * 0.0536")
		}
		if saleMap, ok := context_label.GetPriceSale(ctx).(map[string]float64); !ok || saleMap["per_second"] != 0.0536 {
			t.Errorf("discount=%s price_sale got %#v, want per_second=0.0536", discountStr, context_label.GetPriceSale(ctx))
		}
	}

	// 验证单价保底精确比较：3.0 * 0.6 == 1.8，不应因浮点误差误触发成本保底
	ctxExact := newMockContext([]byte(`{"duration": 1}`))
	context_label.SetDiscount(ctxExact, "0.6")
	res, err := calc.Calculate(ctxExact, true, &PricingData{
		Strategy: map[string]*PricePlan{
			"per_second_rule": {
				Cost: map[string]float64{"per_second": 1.8},
				Sale: map[string]float64{"per_second": 3.0},
			},
		},
	})
	if err != nil {
		t.Fatalf("exact floor calc.Calculate failed: %v", err)
	}
	if context_label.GetCostFloorApplied(ctxExact) {
		t.Errorf("expected cost_floor_applied to be false when 3.0 * 0.6 == 1.8")
	}
	if res.Sale != 1.8 {
		t.Errorf("Sale got %v, want 1.8", res.Sale)
	}
	if got := context_label.GetNumExprSale(ctxExact); got != "1 * 1.8" {
		t.Errorf("sale_num_expr got %q, want %q", got, "1 * 1.8")
	}
}

func TestExpression_NumExprFloatPrecision(t *testing.T) {
	expr, err := NewExpression("duration * #sale.per_second + offset")
	if err != nil {
		t.Fatalf("NewExpression failed: %v", err)
	}

	got := expr.NumExpr(map[string]interface{}{
		"duration":        5,
		"sale_per_second": 0.067 * 0.8, // 0.05360000000000001
		"offset":          0.1 + 0.2,   // 0.30000000000000004
	})
	if got != "5 * 0.0536 + 0.3" {
		t.Errorf("NumExpr got %q, want %q", got, "5 * 0.0536 + 0.3")
	}

	gotTiny := expr.NumExpr(map[string]interface{}{
		"duration":        1000,
		"sale_per_second": 1e-7,
		"offset":          float32(0.067) * float32(0.8),
	})
	if gotTiny != "1000 * 0.0000001 + 0.0536" {
		t.Errorf("NumExpr tiny got %q, want %q", gotTiny, "1000 * 0.0000001 + 0.0536")
	}
}



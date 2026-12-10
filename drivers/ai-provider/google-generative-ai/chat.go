package google

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"time"

	ai_convert "github.com/eolinker/apinto/ai-convert"
	context_label "github.com/eolinker/apinto/common/context-label"
	"github.com/eolinker/apinto/encoder"
	"github.com/eolinker/eosc/eocontext"
	http_service "github.com/eolinker/eosc/eocontext/http-context"
	"github.com/eolinker/eosc/log"
)

var (
	generativeAIBase = "https://generativelanguage.googleapis.com/v1beta"
	generativeAIPath = "/models"
)

func init() {
	driverCreate.Set(ai_convert.ModelTypeChat, func(mt ai_convert.ModelType, c *Config) (ai_convert.IConverterDriver, error) {
		return NewChat(provider, c.APIKey, c.BaseUrl, mt, 10*time.Minute)
	})
}

func NewChat(provider string, apikey string, baseUrl string, modelType ai_convert.ModelType, timeout time.Duration) (ai_convert.IConverterDriver, error) {
	c := &Chat{
		provider:  provider,
		apikey:    apikey,
		modelType: modelType,
	}
	orgBase := generativeAIBase
	orgPath := generativeAIPath
	if baseUrl == "" {
		baseUrl = orgBase
	}

	balanceHandler, err := ai_convert.NewBalanceHandler(apikey, baseUrl, timeout)
	if err != nil {
		return nil, err
	}
	c.balanceHandler = balanceHandler
	u, err := url.Parse(baseUrl)
	if err != nil {
		return nil, err
	}
	if strings.TrimSuffix(u.Path, "/") == "" {
		c.path = "/v1beta" + orgPath
		//} else if strings.HasSuffix(u.Path, "/publishers/google") {
		//	c.path = fmt.Sprintf("%s%s", strings.TrimSuffix(u.Path, "/"), "/models")
		//} else if strings.HasSuffix(u.Path, "/publishers") {
		//	c.path = fmt.Sprintf("%s%s", strings.TrimSuffix(u.Path, "/"), "/google/models")
		//} else if strings.HasSuffix(u.Path, "/models") {
		//	c.path = fmt.Sprintf("%s%s", strings.TrimSuffix(u.Path, "/"), "")
	} else {
		c.path = fmt.Sprintf("%s%s", strings.TrimSuffix(u.Path, "/"), orgPath)
	}
	return c, nil
}

type Chat struct {
	apikey         string
	provider       string
	path           string
	checkErr       ai_convert.CheckError
	errorCallback  func(ctx http_service.IHttpContext, body []byte)
	balanceHandler eocontext.BalanceHandler
	modelType      ai_convert.ModelType
}

func (c *Chat) Provider() string {
	return c.provider
}

func (c *Chat) ModelType() ai_convert.ModelType {
	return c.modelType
}

func (c *Chat) RequestConvert(ctx eocontext.EoContext, extender map[string]interface{}) error {
	context_label.SetBillingMode(ctx, context_label.BillingModeImmediate)
	httpContext, err := http_service.Assert(ctx)
	if err != nil {
		return err
	}

	if c.apikey != "" {
		httpContext.Proxy().Header().SetHeader("x-goog-api-key", c.apikey)
		httpContext.Proxy().Header().DelHeader("Authorization")
	}
	if body, err := httpContext.Proxy().Body().RawBody(); err == nil && len(body) > 0 {
		if newBody, changed := normalizeGeminiNativeFunctionResponses(body); changed {
			httpContext.Proxy().Body().SetRaw("application/json", newBody)
		}
	}
	model := ai_convert.GetAIModel(ctx)
	requestPath := httpContext.Request().URI().Path()
	index := strings.Index(requestPath, ":")
	path := fmt.Sprintf("%s:generateContent", model)
	if index > 0 {
		path = fmt.Sprintf("%s/%s:%s", c.path, model, requestPath[index+1:])
	}
	if strings.Contains(requestPath, "generateContent") {
		context_label.SetDisableStream(ctx, true)
	}
	httpContext.Proxy().URI().SetPath(path)
	if c.balanceHandler != nil {
		ctx.SetBalance(c.balanceHandler)
	}
	//httpContext.Proxy().SetStreamBodyParse(StreamBodyParse)
	context_label.SetResponseChunkFunc(ctx, func(ctx eocontext.EoContext) ([]byte, error) {
		hCtx, err := http_service.Assert(ctx)
		if err != nil {
			return nil, err
		}
		body := hCtx.Response().GetBody()
		encoding := hCtx.Response().Headers().Get("content-encoding")
		if encoding != "utf-8" && encoding != "" {
			body, err = encoder.ToUTF8(encoding, body)
			if err != nil {
				log.Errorf("[dynamic-billing] failed to convert response body to UTF-8: %v", err)
			}
		}

		httpContext.Proxy().SetStreamBodyParse(StreamBodyParse)
		return body, nil
	})
	return nil
}

func (c *Chat) ResponseConvert(ctx eocontext.EoContext) error {
	httpContext, err := http_service.Assert(ctx)
	if err != nil {
		return err
	}
	ensureFailure(httpContext)
	return nil
}

// normalizeGeminiNativeFunctionResponses backfills empty or missing
// functionResponse.name / function_response.name fields in a native Gemini
// generateContent request by matching against the preceding model turn's
// functionCall / function_call parts in order.
func normalizeGeminiNativeFunctionResponses(body []byte) ([]byte, bool) {
	if len(body) == 0 ||
		(!bytes.Contains(body, []byte("functionResponse")) && !bytes.Contains(body, []byte("function_response"))) {
		return body, false
	}

	var root map[string]interface{}
	if err := json.Unmarshal(body, &root); err != nil {
		return body, false
	}
	contents, ok := root["contents"].([]interface{})
	if !ok || len(contents) == 0 {
		return body, false
	}

	var lastModelFuncNames []string
	respOffset := 0
	modified := false

	for _, item := range contents {
		contentMap, ok := item.(map[string]interface{})
		if !ok {
			continue
		}
		role, _ := contentMap["role"].(string)
		parts, ok := contentMap["parts"].([]interface{})
		if !ok {
			continue
		}

		if role == "model" {
			var modelNames []string
			for _, p := range parts {
				partMap, ok := p.(map[string]interface{})
				if !ok {
					continue
				}
				for _, fcKey := range []string{"functionCall", "function_call"} {
					if fcMap, ok := partMap[fcKey].(map[string]interface{}); ok {
						name, _ := fcMap["name"].(string)
						modelNames = append(modelNames, strings.TrimSpace(name))
						break
					}
				}
			}
			if len(modelNames) > 0 {
				lastModelFuncNames = modelNames
				respOffset = 0
			}
			continue
		}

		for _, p := range parts {
			partMap, ok := p.(map[string]interface{})
			if !ok {
				continue
			}
			for _, frKey := range []string{"functionResponse", "function_response"} {
				frMap, ok := partMap[frKey].(map[string]interface{})
				if !ok {
					continue
				}
				name, _ := frMap["name"].(string)
				if strings.TrimSpace(name) == "" {
					resolved := ""
					if respOffset < len(lastModelFuncNames) {
						resolved = lastModelFuncNames[respOffset]
					}
					if resolved == "" {
						for i := len(lastModelFuncNames) - 1; i >= 0; i-- {
							if lastModelFuncNames[i] != "" {
								resolved = lastModelFuncNames[i]
								break
							}
						}
					}
					if resolved == "" {
						resolved = "unknown_function"
					}
					frMap["name"] = resolved
					modified = true
				}
				respOffset++
				break
			}
		}
	}

	if !modified {
		return body, false
	}
	newBody, err := json.Marshal(root)
	if err != nil {
		return body, false
	}
	return newBody, true
}

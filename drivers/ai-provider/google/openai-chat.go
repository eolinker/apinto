package google

import (
	ai_convert "github.com/eolinker/apinto/ai-convert"
	"github.com/eolinker/eosc/eocontext"
	http_service "github.com/eolinker/eosc/eocontext/http-context"
)

func init() {
	driverCreate.Set(ai_convert.ModelTypeOpenAIChat, func(mt ai_convert.ModelType, c *Config) (ai_convert.IConverterDriver, error) {
		driver, err := ai_convert.NewOpenAIChat(provider, c.APIKey, c.BaseUrl, mt, 0, nil, errorCallback)
		if err != nil {
			return nil, err
		}
		return &googleOpenAIChat{IConverterDriver: driver}, nil
	})
}

type googleOpenAIChat struct {
	ai_convert.IConverterDriver
}

func (g *googleOpenAIChat) RequestConvert(ctx eocontext.EoContext, extender map[string]interface{}) error {
	if httpContext, err := http_service.Assert(ctx); err == nil {
		if body, err := httpContext.Proxy().Body().RawBody(); err == nil && len(body) > 0 {
			if newBody, changed := ai_convert.EnsureOpenAIToolMessageNames(body); changed {
				httpContext.Proxy().Body().SetRaw("application/json", newBody)
			}
		}
	}
	return g.IConverterDriver.RequestConvert(ctx, extender)
}

func errorCallback(ctx http_service.IHttpContext, body []byte) {
	switch ctx.Response().StatusCode() {
	case 400:
		// Handle the bad request error.
		ai_convert.SetAIStatusInvalidRequest(ctx)
	case 429:
		// Handle exceed
		ai_convert.SetAIStatusExceeded(ctx)
	case 401:
		// Handle authentication failure
		ai_convert.SetAIStatusInvalid(ctx)
	}
}

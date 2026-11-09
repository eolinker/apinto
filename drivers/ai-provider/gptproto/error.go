package gptptoto

import (
	ai_convert "github.com/eolinker/apinto/ai-convert"
	context_label "github.com/eolinker/apinto/common/context-label"
	http_service "github.com/eolinker/eosc/eocontext/http-context"
)

func ensureFailure(ctx http_service.IHttpContext) bool {
	// 0. 如果已经显式触发了超时，优先保留超时状态并视为失败
	if context_label.IsAITimeout(ctx) {
		context_label.SetAIFailure(ctx, true)
		ai_convert.SetAIStatusTimeout(ctx)
		ai_convert.SetAIProviderStatuses(ctx, ai_convert.StatusTimeout)
		return true
	}

	statusCode := ctx.Response().StatusCode()

	// 1. 200 OK 及 2xx 正常响应：不视为失败
	if statusCode >= 200 && statusCode < 300 {
		context_label.SetAIFailure(ctx, false)
		ai_convert.SetAIStatusNormal(ctx)
		return false
	}

	// 辅助判断是否属于认证、密钥、权限、服务未开通、欠费或订阅过期等基础设施错误
	isAuthOrPermissionError := func() bool {
		if statusCode == 401 || statusCode == 403 {
			return true
		}

		return false
	}

	// 2. 身份验证、密钥、权限、服务开通状态、欠费及订阅类错误：视为失败
	if isAuthOrPermissionError() {
		context_label.SetAIFailure(ctx, true)
		ai_convert.SetAIStatusInvalid(ctx)
		ai_convert.SetAIProviderStatuses(ctx, ai_convert.StatusInvalid)
		return true
	}

	// 4. 限流与配额用尽 (429 或含有 RateLimit/Quota/Throttling)：视为失败
	is429 := statusCode == 429

	if is429 {
		context_label.SetAIFailure(ctx, true)

		return true
	}

	// 5. 超时 (408 / 504 / RequestTimeOut / DeadlineExceeded / InternalError.Timeout)：视为失败
	if statusCode == 408 || statusCode == 504 {
		context_label.SetAIFailure(ctx, true)
		ai_convert.SetAIStatusTimeout(ctx)
		ai_convert.SetAIProviderStatuses(ctx, ai_convert.StatusTimeout)
		return true
	}

	// 6. 服务端内部错误与过载 (5xx 或 InternalError / SystemError / ModelUnavailable / ServerOverloaded)：视为失败
	if statusCode >= 500 && statusCode < 600 {
		context_label.SetAIFailure(ctx, true)
		ai_convert.SetAIStatus(ctx, "server error")
		ai_convert.SetAIProviderStatuses(ctx, "server error")
		return true
	}

	// 7. 参数相关与业务输入错误（不视为失败）：
	// 包含常规 400 参数缺失/不合法、OutofContextError、404 模型或资源不存在、413、415，
	// 以及内容安全审查拦截（SensitiveContentDetected、PolicyViolation、PrivacyInformation、DeepFake 等）。
	context_label.SetAIFailure(ctx, false)
	ai_convert.SetAIStatusInvalidRequest(ctx)
	ai_convert.SetAIProviderStatuses(ctx, ai_convert.StatusInvalidRequest)
	return false
}

package ai_convert

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/eolinker/apinto/common/context-label"
	"net/url"
	"strings"
	"time"

	"github.com/eolinker/eosc/log"

	http_service "github.com/eolinker/eosc/eocontext/http-context"

	"github.com/eolinker/apinto/encoder"
	"github.com/eolinker/eosc"
	eoscContext "github.com/eolinker/eosc/eocontext"
	openai "github.com/sashabaranov/go-openai"
)

const (
	OpenAIChatCompletePath = "/chat/completions"
)

type CheckError func(ctx http_service.IHttpContext, body []byte) bool

type OpenAIChat struct {
	provider       string
	apikey         string
	path           string
	modelType      ModelType
	checkErr       CheckError
	errorCallback  func(ctx http_service.IHttpContext, body []byte)
	balanceHandler eoscContext.BalanceHandler
}

func NewOpenAIChat(provider string, apikey string, baseUrl string, modelType ModelType, timeout time.Duration, checkErr CheckError, errorCallback func(ctx http_service.IHttpContext, body []byte)) (IConverterDriver, error) {
	c := &OpenAIChat{
		provider:      provider,
		apikey:        apikey,
		modelType:     modelType,
		checkErr:      checkErr,
		errorCallback: errorCallback,
	}
	if baseUrl != "" {
		balanceHandler, err := NewBalanceHandler(apikey, baseUrl, timeout)
		if err != nil {
			return nil, err
		}
		c.balanceHandler = balanceHandler
		u, err := url.Parse(baseUrl)
		if err != nil {
			return nil, err
		}
		if strings.TrimSuffix(u.Path, "/") == "" {
			u.Path = "/v1"
		}
		c.path = fmt.Sprintf("%s%s", strings.TrimSuffix(u.Path, "/"), OpenAIChatCompletePath)
	} else {
		c.path = fmt.Sprintf("/v1%s", OpenAIChatCompletePath)
	}
	return c, nil
}

func (o *OpenAIChat) Provider() string {
	return o.provider
}

func (o *OpenAIChat) ModelType() ModelType {
	return o.modelType
}

// IsOpenAIReasoningModel 判断模型是否属于 OpenAI 推理模型（如 o1, o3 系列，以及 gpt-6 系列如 gpt-6.1-sol 等）
func IsOpenAIReasoningModel(model string) bool {
	m := strings.ToLower(model)
	if idx := strings.LastIndex(m, "/"); idx >= 0 {
		m = m[idx+1:]
	}
	if strings.HasPrefix(m, "o1") || strings.HasPrefix(m, "o3") || strings.HasPrefix(m, "o4") {
		return true
	}
	if strings.HasPrefix(m, "gpt-6") || strings.HasPrefix(m, "gpt-5") {
		return true
	}
	if strings.Contains(m, "-sol") || strings.Contains(m, "-astra") || strings.Contains(m, "-terra") || strings.Contains(m, "-luna") {
		return true
	}
	return false
}

func (o *OpenAIChat) RequestConvert(ctx eoscContext.EoContext, extender map[string]interface{}) error {
	context_label.SetBillingMode(ctx, context_label.BillingModeImmediate)
	httpContext, err := http_service.Assert(ctx)
	if err != nil {
		return err
	}
	context_label.SetModelCompletionTag(ctx)
	body, err := httpContext.Proxy().Body().RawBody()
	if err != nil {
		return err
	}
	chatRequest := eosc.NewBase[openai.ChatCompletionRequest](extender)
	err = json.Unmarshal(body, chatRequest)
	if err != nil {
		return fmt.Errorf("unmarshal body error: %v, body: %s", err, string(body))
	}
	if chatRequest.Config.Model == "" {
		chatRequest.Config.Model = GetAIModel(ctx)
	}
	if IsOpenAIReasoningModel(chatRequest.Config.Model) {
		if chatRequest.Config.MaxCompletionTokens == 0 && chatRequest.Config.MaxTokens > 0 {
			chatRequest.Config.MaxCompletionTokens = chatRequest.Config.MaxTokens
		}
		chatRequest.Config.MaxTokens = 0
		chatRequest.Config.Temperature = 0
		chatRequest.Config.TopP = 0
	}
	if chatRequest.Config.Stream {
		chatRequest.Config.StreamOptions = &openai.StreamOptions{
			IncludeUsage: true,
		}
		httpContext.Proxy().SetStreamBodyParse(StreamBodyParse)
	} else {
		context_label.SetDisableStream(ctx, true)
	}
	totalMessageBuilder := strings.Builder{}
	for _, msg := range chatRequest.Config.Messages {
		totalMessageBuilder.WriteString(msg.Content)
	}
	promptToken := getTokens(totalMessageBuilder.String(), chatRequest.Config.Model)
	SetAIModelInputToken(httpContext, promptToken)
	if o.apikey != "" {
		httpContext.Proxy().Header().SetHeader("Authorization", "Bearer "+o.apikey)
	}
	httpContext.Proxy().URI().SetPath(o.path)
	body, _ = json.Marshal(chatRequest)
	httpContext.Proxy().Body().SetRaw("application/json", body)
	if o.balanceHandler != nil {
		ctx.SetBalance(o.balanceHandler)
	}

	//httpContext.Proxy().AppendBodyFinish(o.bodyFinish)

	return nil
}

func ResponseConvert(ctx eoscContext.EoContext, checkErr CheckError, errorCallback func(ctx http_service.IHttpContext, body []byte)) error {
	//httpContext, err := http_service.Assert(ctx)
	//if err != nil {
	//	return err
	//}
	//body := httpContext.Response().GetBody()
	//// Check the content encoding and convert to UTF-8 if necessary.
	//encoding := httpContext.Response().Headers().Get("content-encoding")
	//if encoding != "utf-8" && encoding != "" {
	//	body, err = encoder.ToUTF8(encoding, body)
	//	if err != nil {
	//		return err
	//	}
	//}
	//
	//if (checkErr != nil && !checkErr(httpContext, body)) || httpContext.Response().StatusCode() != 200 {
	//	if errorCallback != nil {
	//		errorCallback(httpContext, body)
	//	}
	//	status := GetAIStatus(ctx)
	//	if status == "" {
	//		status = StatusInvalid
	//	}
	//	SetAIProviderStatuses(httpContext, status)

	//var resp openai.ChatCompletionResponse
	//err = json.Unmarshal(body, &resp)
	//if err != nil {
	//	SetAIProviderStatuses(httpContext, StatusInvalid)
	//	log.Errorf("unmarshal body error: %v, body: %s", err, string(body))
	//	return err
	//}
	//
	//SetAIModelInputToken(httpContext, resp.Usage.PromptTokens)
	//SetAIModelOutputToken(httpContext, resp.Usage.CompletionTokens)
	//SetAIModelTotalToken(httpContext, resp.Usage.TotalTokens)
	//SetAIStatusNormal(ctx)
	//SetAIProviderStatuses(httpContext, GetAIStatus(ctx))
	//httpContext.Response().SetHeader("content-encoding", "utf-8")
	//httpContext.Response().SetBody(body)
	return nil
}

func (o *OpenAIChat) ResponseConvert(ctx eoscContext.EoContext) error {
	return ResponseConvert(ctx, o.checkErr, o.errorCallback)
}

func StreamBodyParse(ctx http_service.IHttpContext, body []byte) []byte {
	encoding := ctx.Response().Headers().Get("content-encoding")
	target := body
	if encoding != "utf-8" && encoding != "" {
		tmp, err := encoder.ToUTF8(encoding, body)
		if err != nil {
			log.Errorf("convert to utf-8 error: %v, body: %s", err, string(body))
			return body
		}
		target = tmp
	}
	builder := strings.Builder{}
	scanner := bufio.NewScanner(bytes.NewReader(target))
	for scanner.Scan() {
		line := scanner.Text()
		line = strings.TrimPrefix(line, "data:")
		if line == "" || strings.Trim(line, " ") == "[DONE]" {
			continue
		}
		builder.WriteString(line)
		builder.WriteString("\n")
	}
	return []byte(builder.String())
}

//
//func (o *OpenAIChat) bodyFinish(ctx http_service.IHttpContext) {
//	body := ctx.Response().GetBody()
//	defer func() {
//		SetAIProviderStatuses(ctx, GetAIStatus(ctx))
//	}()
//	if o.checkErr != nil && !o.checkErr(ctx, body) {
//		o.errorCallback(ctx, body)
//		return
//	}
//	encoding := ctx.Response().Headers().Get("content-encoding")
//	if encoding != "utf-8" && encoding != "" {
//		tmp, err := encoder.ToUTF8(encoding, body)
//		if err != nil {
//			log.Errorf("convert to utf-8 error: %v, body: %s", err, string(body))
//			return
//		}
//		body = tmp
//	}
//	if context_label.IsStreamRunning(ctx) {
//		usage, err := calculateStreamOutputToken(body, GetAIModel(ctx))
//		if err != nil {
//			log.Errorf("calculate stream output error: %v, body: %s", err, string(body))
//			return
//		}
//		input := usage.Input
//		if input == 0 {
//			input = GetAIModelInputToken(ctx)
//		}
//		output := usage.Output
//		total := usage.Total
//		if total == 0 {
//			total = input + output
//		}
//		SetAIModelInputToken(ctx, input)
//		SetAIModelOutputToken(ctx, output)
//		SetAIModelTotalToken(ctx, total)
//	} else {
//		var resp openai.ChatCompletionResponse
//		err := json.Unmarshal(body, &resp)
//		if err != nil {
//			log.Errorf("unmarshal body error: %v, body: %s", err, string(body))
//			return
//		}
//		SetAIModelInputToken(ctx, resp.Usage.PromptTokens)
//		SetAIModelOutputToken(ctx, resp.Usage.CompletionTokens)
//		SetAIModelTotalToken(ctx, resp.Usage.TotalTokens)
//	}
//	SetAIStatusNormal(ctx)
//}

type TokenUsage struct {
	Input  int
	Output int
	Total  int
}

func calculateStreamOutputToken(body []byte, model string) (*TokenUsage, error) {
	builder := strings.Builder{}
	scanner := bufio.NewScanner(bytes.NewReader(body))
	for scanner.Scan() {
		line := scanner.Text()
		line = strings.TrimPrefix(line, "data:")
		if line == "" || strings.Trim(line, " ") == "[DONE]" {
			continue
		}
		var resp openai.ChatCompletionStreamResponse
		err := json.Unmarshal([]byte(line), &resp)
		if err != nil {
			log.Errorf("unmarshal stream body error: %v, body: %s", err, string(body))
			continue
		}
		if len(resp.Choices) > 0 {
			builder.WriteString(resp.Choices[0].Delta.Content)

		}
		if resp.Usage != nil {
			return &TokenUsage{resp.Usage.PromptTokens, resp.Usage.CompletionTokens, resp.Usage.TotalTokens}, nil
		}
	}
	return &TokenUsage{0, getTokens(builder.String(), model), 0}, nil
}

// EnsureOpenAIToolMessageNames backfills missing or empty "name" fields on
// role="tool" messages in an OpenAI Chat Completions JSON payload using the
// matching assistant tool_calls entry (by tool_call_id, then positionally).
// Unknown fields on the request and messages are preserved verbatim.
func EnsureOpenAIToolMessageNames(body []byte) ([]byte, bool) {
	if len(body) == 0 || !bytes.Contains(body, []byte(`"tool"`)) {
		return body, false
	}

	var root map[string]json.RawMessage
	if err := json.Unmarshal(body, &root); err != nil {
		return body, false
	}
	rawMessages, ok := root["messages"]
	if !ok || len(rawMessages) == 0 {
		return body, false
	}

	var messages []map[string]json.RawMessage
	if err := json.Unmarshal(rawMessages, &messages); err != nil {
		return body, false
	}

	toolCallNamesByID := make(map[string]string)
	var lastAssistantToolNames []string
	toolRespOffset := 0
	modified := false

	for _, msg := range messages {
		var role string
		if rawRole, ok := msg["role"]; ok {
			_ = json.Unmarshal(rawRole, &role)
		}

		switch role {
		case "assistant":
			toolRespOffset = 0
			lastAssistantToolNames = nil
			if rawToolCalls, ok := msg["tool_calls"]; ok && len(rawToolCalls) > 0 {
				var toolCalls []struct {
					ID       string `json:"id"`
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				}
				if err := json.Unmarshal(rawToolCalls, &toolCalls); err == nil {
					for _, tc := range toolCalls {
						fnName := strings.TrimSpace(tc.Function.Name)
						lastAssistantToolNames = append(lastAssistantToolNames, fnName)
						if tc.ID != "" && fnName != "" {
							toolCallNamesByID[tc.ID] = fnName
						}
					}
				}
			}
		case "tool":
			var name string
			if rawName, ok := msg["name"]; ok {
				_ = json.Unmarshal(rawName, &name)
			}
			if strings.TrimSpace(name) == "" {
				var toolCallID string
				if rawID, ok := msg["tool_call_id"]; ok {
					_ = json.Unmarshal(rawID, &toolCallID)
				}
				resolved := ""
				if toolCallID != "" {
					resolved = toolCallNamesByID[toolCallID]
				}
				if resolved == "" && toolRespOffset < len(lastAssistantToolNames) {
					resolved = lastAssistantToolNames[toolRespOffset]
				}
				if resolved == "" {
					if trimmedID := strings.TrimSpace(toolCallID); trimmedID != "" {
						resolved = trimmedID
					} else {
						resolved = "unknown_function"
					}
				}
				if encoded, err := json.Marshal(resolved); err == nil {
					msg["name"] = encoded
					modified = true
				}
			}
			toolRespOffset++
		default:
			toolRespOffset = 0
		}
	}

	if !modified {
		return body, false
	}
	encodedMessages, err := json.Marshal(messages)
	if err != nil {
		return body, false
	}
	root["messages"] = encodedMessages
	newBody, err := json.Marshal(root)
	if err != nil {
		return body, false
	}
	return newBody, true
}

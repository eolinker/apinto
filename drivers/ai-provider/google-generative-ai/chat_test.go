package google

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"

	ai_convert "github.com/eolinker/apinto/ai-convert"
	http_service "github.com/eolinker/eosc/eocontext/http-context"
)

type chatMockURIReader struct {
	http_service.IURIReader
	path string
}

func (m *chatMockURIReader) Path() string {
	return m.path
}

type chatMockRequestReader struct {
	http_service.IRequestReader
	uri *chatMockURIReader
}

func (m *chatMockRequestReader) URI() http_service.IURIReader {
	return m.uri
}

type chatMockHttpContext struct {
	*mockHttpContext
	reqReader http_service.IRequestReader
}

func (m *chatMockHttpContext) Request() http_service.IRequestReader {
	return m.reqReader
}

func (m *chatMockHttpContext) Assert(i interface{}) error {
	if v, ok := i.(*http_service.IHttpContext); ok {
		*v = m
		return nil
	}
	return fmt.Errorf("not http context")
}

func TestNormalizeGeminiNativeFunctionResponses(t *testing.T) {
	rawReq := `{
		"contents": [
			{"role": "user", "parts": [{"text": "check 3 tools"}]},
			{"role": "model", "parts": [
				{"functionCall": {"name": "read", "args": {"path": "a.go"}}, "thoughtSignature": "sig1"},
				{"functionCall": {"name": "grep", "args": {"pattern": "foo"}}},
				{"functionCall": {"name": "bash", "args": {"cmd": "ls"}}}
			]},
			{"role": "user", "parts": [
				{"functionResponse": {"name": "", "response": {"content": "a"}}},
				{"functionResponse": {"response": {"content": "b"}}},
				{"function_response": {"name": "   ", "response": {"content": "c"}}}
			]}
		],
		"generationConfig": {"temperature": 0.2}
	}`

	chat, err := NewChat("google-generative-ai", "test-key", "", ai_convert.ModelTypeChat, 5*time.Second)
	if err != nil {
		t.Fatalf("NewChat failed: %v", err)
	}

	mCtx := &chatMockHttpContext{
		mockHttpContext: &mockHttpContext{
			proxy: &mockRequest{
				header: &mockHeader{},
				body:   &mockBody{body: []byte(rawReq)},
				uri:    &mockURI{},
			},
			requestId: "req-native-fr",
		},
		reqReader: &chatMockRequestReader{
			uri: &chatMockURIReader{path: "/v1beta/models/gemini-2.5-flash:generateContent"},
		},
	}
	ai_convert.SetAIModel(mCtx, "gemini-2.5-flash")

	if err := chat.RequestConvert(mCtx, map[string]interface{}{}); err != nil {
		t.Fatalf("RequestConvert failed: %v", err)
	}

	var converted struct {
		Contents []struct {
			Role  string `json:"role"`
			Parts []struct {
				FunctionResponse  *GeminiFunctionResponse `json:"functionResponse"`
				FunctionResponse2 *GeminiFunctionResponse `json:"function_response"`
			} `json:"parts"`
		} `json:"contents"`
		GenerationConfig map[string]interface{} `json:"generationConfig"`
	}
	if err := json.Unmarshal(mCtx.proxy.body.body, &converted); err != nil {
		t.Fatalf("unmarshal converted body failed: %v", err)
	}

	if len(converted.Contents) != 3 || len(converted.Contents[2].Parts) != 3 {
		t.Fatalf("unexpected contents structure: %+v", converted.Contents)
	}

	if converted.Contents[2].Parts[0].FunctionResponse == nil || converted.Contents[2].Parts[0].FunctionResponse.Name != "read" {
		t.Errorf("expected part 0 name 'read', got %+v", converted.Contents[2].Parts[0].FunctionResponse)
	}
	if converted.Contents[2].Parts[1].FunctionResponse == nil || converted.Contents[2].Parts[1].FunctionResponse.Name != "grep" {
		t.Errorf("expected part 1 name 'grep', got %+v", converted.Contents[2].Parts[1].FunctionResponse)
	}
	if converted.Contents[2].Parts[2].FunctionResponse2 == nil || converted.Contents[2].Parts[2].FunctionResponse2.Name != "bash" {
		t.Errorf("expected part 2 name 'bash', got %+v", converted.Contents[2].Parts[2].FunctionResponse2)
	}
	if converted.GenerationConfig["temperature"] != 0.2 {
		t.Errorf("expected generationConfig.temperature preserved, got %v", converted.GenerationConfig)
	}
}

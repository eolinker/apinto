package google

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	ai_convert "github.com/eolinker/apinto/ai-convert"
	"github.com/eolinker/eosc/eocontext"
	http_service "github.com/eolinker/eosc/eocontext/http-context"
	"github.com/sashabaranov/go-openai"
)

// --- 1. 私有纯函数测试 ---

func TestCanonicalJSON(t *testing.T) {
	tests := []struct {
		name     string
		input    interface{}
		expected string
	}{
		{
			name:     "string",
			input:    "hello",
			expected: `"hello"`,
		},
		{
			name:     "number",
			input:    123.45,
			expected: `123.45`,
		},
		{
			name:     "slice",
			input:    []interface{}{"b", "a", 1},
			expected: `["b","a",1]`,
		},
		{
			name: "map sorted",
			input: map[string]interface{}{
				"z": 1,
				"a": "hello",
				"m": []interface{}{2, 1},
			},
			expected: `{"a":"hello","m":[2,1],"z":1}`,
		},
		{
			name: "nested map",
			input: map[string]interface{}{
				"nested": map[string]interface{}{
					"y": "y",
					"x": "x",
				},
			},
			expected: `{"nested":{"x":"x","y":"y"}}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			actual := canonicalJSON(tt.input)
			if actual != tt.expected {
				t.Errorf("expected %s, got %s", tt.expected, actual)
			}
		})
	}
}

func TestThoughtSignatureKey(t *testing.T) {
	name := "my_func"
	args := map[string]interface{}{
		"b": 2,
		"a": 1,
	}
	key1 := thoughtSignatureKey(name, args)

	args2 := map[string]interface{}{
		"a": 1,
		"b": 2,
	}
	key2 := thoughtSignatureKey(name, args2)

	if key1 != key2 {
		t.Errorf("expected same key for identical but unsorted maps, got %s and %s", key1, key2)
	}

	if key1 == "" {
		t.Errorf("key should not be empty")
	}
}

func TestThoughtSignatureCache(t *testing.T) {
	name := "cached_func"
	args := map[string]interface{}{"p": "p"}
	sig := "test-signature-123"

	cacheThoughtSignature(name, args, sig)

	retrieved := lookupCachedThoughtSignature(name, args)
	if retrieved != sig {
		t.Errorf("expected signature %s, got %s", sig, retrieved)
	}

	emptySig := lookupCachedThoughtSignature("other_func", args)
	if emptySig != "" {
		t.Errorf("expected empty string, got %s", emptySig)
	}
}

func TestConvertSchemaToGemini(t *testing.T) {
	schema := map[string]interface{}{
		"$schema":              "https://json-schema.org/draft/2020-12/schema",
		"type":                 "object",
		"additionalProperties": false,
		"properties": map[string]interface{}{
			"name": map[string]interface{}{
				"type":             "string",
				"exclusiveMinimum": 1,
			},
			"items": map[string]interface{}{
				"type": "array",
				"items": map[string]interface{}{
					"type": "object",
					"properties": map[string]interface{}{
						"id": map[string]interface{}{
							"type": "integer",
						},
					},
				},
			},
		},
	}

	convertSchemaToGemini(schema)

	// 验证 Gemini 不支持的 schema 字段是否被移除
	if _, ok := schema["$schema"]; ok {
		t.Errorf("$schema should be removed")
	}
	if _, ok := schema["additionalProperties"]; ok {
		t.Errorf("additionalProperties should be removed")
	}

	// 验证 type 变为了大写
	if schema["type"] != "OBJECT" {
		t.Errorf("expected type to be OBJECT, got %v", schema["type"])
	}

	props := schema["properties"].(map[string]interface{})
	nameProp := props["name"].(map[string]interface{})
	if nameProp["type"] != "STRING" {
		t.Errorf("expected property type to be STRING, got %v", nameProp["type"])
	}
	if _, ok := nameProp["exclusiveMinimum"]; ok {
		t.Errorf("exclusiveMinimum should be removed")
	}

	itemsProp := props["items"].(map[string]interface{})
	if itemsProp["type"] != "ARRAY" {
		t.Errorf("expected items property type to be ARRAY, got %v", itemsProp["type"])
	}

	subItems := itemsProp["items"].(map[string]interface{})
	if subItems["type"] != "OBJECT" {
		t.Errorf("expected sub-items type to be OBJECT, got %v", subItems["type"])
	}
}

// TestConvertSchemaToGeminiAnyOf 验证 anyOf / allOf / oneOf 组合关键字内
// 嵌套的不被 Gemini 支持的字段（additionalProperties / propertyNames / const 等）
// 也会被递归移除。
func TestConvertSchemaToGeminiAnyOf(t *testing.T) {
	schema := map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"flex": map[string]interface{}{
				"anyOf": []interface{}{
					map[string]interface{}{
						"type":                 "object",
						"additionalProperties": false,
						"properties": map[string]interface{}{
							"k": map[string]interface{}{
								"type":  "string",
								"const": "fixed",
							},
						},
					},
					map[string]interface{}{
						"type":          "object",
						"propertyNames": map[string]interface{}{"pattern": "^[a-z]+$"},
					},
				},
			},
		},
	}

	convertSchemaToGemini(schema)

	flex := schema["properties"].(map[string]interface{})["flex"].(map[string]interface{})
	anyOf := flex["anyOf"].([]interface{})
	first := anyOf[0].(map[string]interface{})
	if _, ok := first["additionalProperties"]; ok {
		t.Errorf("additionalProperties inside anyOf[0] should be removed")
	}
	kProp := first["properties"].(map[string]interface{})["k"].(map[string]interface{})
	if _, ok := kProp["const"]; ok {
		t.Errorf("const inside anyOf[0].properties.k should be removed")
	}
	second := anyOf[1].(map[string]interface{})
	if _, ok := second["propertyNames"]; ok {
		t.Errorf("propertyNames inside anyOf[1] should be removed")
	}
	if first["type"] != "OBJECT" || second["type"] != "OBJECT" {
		t.Errorf("types inside anyOf should be uppercased")
	}
}

func TestConvertSchemaToGeminiRefAndEnum(t *testing.T) {
	// 测试 1: $defs 和 $ref 解引用展开
	schemaWithRef := map[string]interface{}{
		"$defs": map[string]interface{}{
			"__schema0": map[string]interface{}{
				"type": "object",
				"properties": map[string]interface{}{
					"id": map[string]interface{}{
						"$ref": "#/$defs/__schema1",
					},
					"mode": map[string]interface{}{
						"type": "string",
						"enum": []interface{}{"view", "edit"},
					},
				},
				"required": []interface{}{"id", "mode"},
			},
			"__schema1": map[string]interface{}{
				"type": "string",
			},
		},
		"type": "object",
		"properties": map[string]interface{}{
			"action": map[string]interface{}{
				"$ref": "#/$defs/__schema0",
			},
			// 测试 2: 布尔字段包含 enum: [true] 必须被清理，避免 Google API 报 TYPE_STRING 错误
			"allowAsync": map[string]interface{}{
				"type": "boolean",
				"enum": []interface{}{true},
			},
			// 测试 3: 整型/数值字段包含 enum 也被清理
			"count": map[string]interface{}{
				"type": "integer",
				"enum": []interface{}{1, 2, 3},
			},
			// 测试 4: 字符串字段包含非 string 元素被转换为 string
			"code": map[string]interface{}{
				"type": "string",
				"enum": []interface{}{200, 404, "500"},
			},
		},
	}

	convertSchemaToGemini(schemaWithRef)

	// 验证 $defs 被移除
	if _, ok := schemaWithRef["$defs"]; ok {
		t.Errorf("$defs should be removed from root")
	}

	props := schemaWithRef["properties"].(map[string]interface{})

	// 验证 action 节点中的 $ref 被解引用展开
	action := props["action"].(map[string]interface{})
	if _, ok := action["$ref"]; ok {
		t.Errorf("$ref should be removed after inlining")
	}
	if action["type"] != "OBJECT" {
		t.Errorf("expected action.type to be OBJECT, got %v", action["type"])
	}
	actionProps := action["properties"].(map[string]interface{})
	idProp := actionProps["id"].(map[string]interface{})
	if _, ok := idProp["$ref"]; ok {
		t.Errorf("nested $ref should be resolved")
	}
	if idProp["type"] != "STRING" {
		t.Errorf("expected id.type to be STRING, got %v", idProp["type"])
	}

	// 验证 allowAsync 的 enum 已被清除，且 type 为 BOOLEAN
	allowAsync := props["allowAsync"].(map[string]interface{})
	if allowAsync["type"] != "BOOLEAN" {
		t.Errorf("expected allowAsync.type to be BOOLEAN, got %v", allowAsync["type"])
	}
	if _, ok := allowAsync["enum"]; ok {
		t.Errorf("allowAsync.enum should be removed for non-string types")
	}

	// 验证 count 的 enum 已被清除，且 type 为 INTEGER
	count := props["count"].(map[string]interface{})
	if count["type"] != "INTEGER" {
		t.Errorf("expected count.type to be INTEGER, got %v", count["type"])
	}
	if _, ok := count["enum"]; ok {
		t.Errorf("count.enum should be removed for non-string types")
	}

	// 验证 code 的 enum 元素全部转换为 string
	code := props["code"].(map[string]interface{})
	if code["type"] != "STRING" {
		t.Errorf("expected code.type to be STRING, got %v", code["type"])
	}
	codeEnum, ok := code["enum"].([]interface{})
	if !ok {
		t.Fatalf("expected code.enum to be []interface{}")
	}
	expectedCodeEnum := []string{"200", "404", "500"}
	for i, v := range codeEnum {
		if v != expectedCodeEnum[i] {
			t.Errorf("expected code.enum[%d] = %s, got %v", i, expectedCodeEnum[i], v)
		}
	}
}

func TestConvertSchemaWithRealLogData(t *testing.T) {
	logFiles := []string{
		"ea63c326-32f6-4fa7-8d53-515b87f98bdf.log",
		"e429753c-71cf-4bea-8c93-2234aec0cc45.log",
	}

	for _, logPath := range logFiles {
		t.Run(logPath, func(t *testing.T) {
			data, err := os.ReadFile(logPath)
			if err != nil {
				t.Skipf("log file not found, skipping: %v", err)
			}

			var logEntry struct {
				RequestBody string `json:"request_body"`
			}
			if err := json.Unmarshal(data, &logEntry); err != nil {
				t.Fatalf("unmarshal log entry error: %v", err)
			}

			var req struct {
				Tools []struct {
					Type     string `json:"type"`
					Function struct {
						Name        string                 `json:"name"`
						Parameters  map[string]interface{} `json:"parameters"`
						Description string                 `json:"description"`
					} `json:"function"`
				} `json:"tools"`
			}
			if err := json.Unmarshal([]byte(logEntry.RequestBody), &req); err != nil {
				t.Fatalf("unmarshal request body error: %v", err)
			}

			if len(req.Tools) == 0 {
				t.Fatalf("no tools found in request body")
			}

			for i, tool := range req.Tools {
				if tool.Function.Parameters != nil {
					convertSchemaToGemini(tool.Function.Parameters)

					// 顶层 parameters schema 必须是 type OBJECT，且不能有 anyOf / oneOf
					if tool.Function.Parameters["type"] != "OBJECT" {
						t.Errorf("tool %d (%s) top-level type is %v, expected OBJECT", i, tool.Function.Name, tool.Function.Parameters["type"])
					}
					if _, hasAnyOf := tool.Function.Parameters["anyOf"]; hasAnyOf {
						t.Errorf("tool %d (%s) top-level schema has anyOf, which Gemini forbids", i, tool.Function.Name)
					}
					if _, hasOneOf := tool.Function.Parameters["oneOf"]; hasOneOf {
						t.Errorf("tool %d (%s) top-level schema has oneOf, which Gemini forbids", i, tool.Function.Name)
					}
					if _, hasProps := tool.Function.Parameters["properties"]; !hasProps {
						t.Errorf("tool %d (%s) top-level schema missing properties", i, tool.Function.Name)
					}

					// 检查转换后序列化成 json 字符串，绝不能包含 "$ref"
					bytes, err := json.Marshal(tool.Function.Parameters)
					if err != nil {
						t.Fatalf("marshal tool %d error: %v", i, err)
					}
					str := string(bytes)
					if strings.Contains(str, `"$ref"`) {
						t.Errorf("tool %d (%s) still contains $ref: %s", i, tool.Function.Name, str)
					}
					if strings.Contains(str, `"$defs"`) {
						t.Errorf("tool %d (%s) still contains $defs: %s", i, tool.Function.Name, str)
					}

					// 遍历检查所有 enum，必须只能是 string
					var checkEnums func(v interface{}, path string)
					checkEnums = func(v interface{}, path string) {
						switch val := v.(type) {
						case map[string]interface{}:
							if enumVal, ok := val["enum"]; ok {
								arr, isArr := enumVal.([]interface{})
								if !isArr {
									t.Errorf("enum at %s is not array: %v", path, enumVal)
								}
								for idx, item := range arr {
									if _, isStr := item.(string); !isStr {
										t.Errorf("enum element at %s[%d] is not string: %v (type %T)", path, idx, item, item)
									}
								}
							}
							for k, sub := range val {
								checkEnums(sub, path+"."+k)
							}
						case []interface{}:
							for idx, sub := range val {
								checkEnums(sub, fmt.Sprintf("%s[%d]", path, idx))
							}
						}
					}
					checkEnums(tool.Function.Parameters, fmt.Sprintf("tool[%d]", i))

					// 检查 anyOf 节点不能有任何兄弟字段（Google Vertex/Gemini 强约束）
					var checkAnyOfSiblings func(v interface{}, path string)
					checkAnyOfSiblings = func(v interface{}, path string) {
						switch val := v.(type) {
						case map[string]interface{}:
							if anyOfVal, ok := val["anyOf"]; ok {
								if _, isArr := anyOfVal.([]interface{}); isArr {
									if len(val) > 1 {
										var sibs []string
										for k := range val {
											if k != "anyOf" {
												sibs = append(sibs, k)
											}
										}
										t.Errorf("tool %d (%s) at %s has siblings alongside anyOf: %v", i, tool.Function.Name, path, sibs)
									}
								}
							}
							for k, sub := range val {
								checkAnyOfSiblings(sub, path+"."+k)
							}
						case []interface{}:
							for idx, sub := range val {
								checkAnyOfSiblings(sub, fmt.Sprintf("%s[%d]", path, idx))
							}
						}
					}
					checkAnyOfSiblings(tool.Function.Parameters, fmt.Sprintf("tool[%d]", i))
				}
			}
		})
	}
}

func TestExtractExtraContentSignatures(t *testing.T) {
	body := []byte(`{
		"messages": [
			{
				"role": "assistant",
				"tool_calls": [
					{
						"id": "tc-1",
						"extra_content": {
							"google": {
								"thought_signature": "sig-1"
							}
						}
					},
					{
						"id": "tc-2"
					}
				]
			},
			{
				"role": "user"
			}
		]
	}`)

	sigs := extractExtraContentSignatures(body)
	if sigs == nil {
		t.Fatalf("failed to extract signatures")
	}

	sig := lookupExtraSignature(sigs, 0, 0)
	if sig != "sig-1" {
		t.Errorf("expected sig-1, got %s", sig)
	}

	sigEmpty := lookupExtraSignature(sigs, 0, 1)
	if sigEmpty != "" {
		t.Errorf("expected empty signature, got %s", sigEmpty)
	}

	sigNotExist := lookupExtraSignature(sigs, 1, 0)
	if sigNotExist != "" {
		t.Errorf("expected empty signature for msg 1, got %s", sigNotExist)
	}

	// 测试无效 JSON
	invalidSigs := extractExtraContentSignatures([]byte("{invalid"))
	if invalidSigs != nil {
		t.Errorf("expected nil for invalid JSON, got %v", invalidSigs)
	}
}

func TestMimeTypeFromURL(t *testing.T) {
	tests := []struct {
		url      string
		expected string
	}{
		{"https://example.com/image.png", "image/png"},
		{"https://example.com/image.PNG", "image/png"},
		{"https://example.com/image.jpg?width=100#anchor", "image/jpeg"},
		{"https://example.com/image.jpeg", "image/jpeg"},
		{"https://example.com/image.gif", "image/gif"},
		{"https://example.com/image.webp", "image/webp"},
		{"https://game.cyxinglian.com/static/oss/scriptPm/file/2026-11-04/c9b2fe4242865a164906b9799a600880.mp4", "video/mp4"},
		{"`https://game.cyxinglian.com/static/oss/scriptPm/file/2026-11-04/c9b2fe4242865a164906b9799a600880.mp4`", "video/mp4"},
		{"https://example.com/video.m4v", "video/mp4"},
		{"https://example.com/video.mp4v", "video/mp4"},
		{"https://example.com/video.mpg4", "video/mp4"},
		{"https://example.com/video.mpeg", "video/mpeg"},
		{"https://example.com/video.mpg", "video/mpeg"},
		{"https://example.com/video.mpe", "video/mpeg"},
		{"https://example.com/video.vob", "video/mpeg"},
		{"https://example.com/video.mov?token=abc", "video/mov"},
		{"https://example.com/video.qt", "video/mov"},
		{"https://example.com/video.avi", "video/avi"},
		{"https://example.com/video.flv", "video/x-flv"},
		{"https://example.com/video.f4v", "video/x-flv"},
		{"https://example.com/video.webm", "video/webm"},
		{"https://example.com/video.wmv", "video/wmv"},
		{"https://example.com/video.asf", "video/wmv"},
		{"https://example.com/video.3gp", "video/3gpp"},
		{"https://example.com/video.3gpp", "video/3gpp"},
		{"https://example.com/video.3g2", "video/3gpp2"},
		{"https://example.com/video.mkv", "video/x-matroska"},
		{"https://example.com/video.ts", "video/mp2t"},
		{"https://example.com/video.mts", "video/mp2t"},
		{"https://example.com/video.m2ts", "video/mp2t"},
		{"https://example.com/video.ogv", "video/ogg"},
		{"https://example.com/video.rm", "application/vnd.rn-realmedia"},
		{"https://example.com/video.rmvb", "application/vnd.rn-realmedia-vbr"},
		{"https://example.com/video.m3u8", "application/x-mpegURL"},
		{"https://example.com/download?filename=clip.mkv", "video/x-matroska"},
		{"https://example.com/oss/object?response-content-type=video%2Fmp4", "video/mp4"},
		{"https://www.youtube.com/watch?v=dQw4w9WgXcQ", "video/mp4"},
		{"https://example.com/image.unknown", ""},
	}

	for _, tt := range tests {
		t.Run(tt.url, func(t *testing.T) {
			actual := mimeTypeFromURL(tt.url)
			if actual != tt.expected {
				t.Errorf("expected %s, got %s for %s", tt.expected, actual, tt.url)
			}
		})
	}
}

func TestConvertOpenAIFormatWithToolCalls(t *testing.T) {
	geminiResp := GeminiResponse{
		Candidates: []GeminiCandidate{
			{
				Index: 0,
				Content: GeminiContent{
					Role: "model",
					Parts: []GeminiPart{
						{
							FunctionCall: &GeminiFunctionCall{
								Name: "Write",
								Args: map[string]interface{}{"file_path": "/tmp/test.txt", "content": "hello"},
							},
							ThoughtSignature: "sig_abcdef123",
						},
					},
				},
				FinishReason: "STOP",
			},
		},
	}
	respBytes, _ := json.Marshal(geminiResp)

	mCtx := &mockHttpContext{
		requestId: "req-tc-123",
	}
	ai_convert.SetAIModel(mCtx, "gemini-2.5-flash")

	converted, err := convertOpenAIFormat(mCtx, respBytes)
	if err != nil {
		t.Fatalf("failed to convert: %v", err)
	}

	var rawMap map[string]interface{}
	if err := json.Unmarshal(converted, &rawMap); err != nil {
		t.Fatalf("failed to unmarshal: %v", err)
	}

	choices := rawMap["choices"].([]interface{})
	choice := choices[0].(map[string]interface{})
	message := choice["message"].(map[string]interface{})
	toolCalls := message["tool_calls"].([]interface{})
	tc := toolCalls[0].(map[string]interface{})

	// 验证 toolCall ID 编码了 thought_signature
	id := tc["id"].(string)
	if !strings.HasPrefix(id, "call_") || !strings.Contains(id, "_ts_sig_abcdef123") {
		t.Errorf("expected tool call id starting with call_ and containing _ts_sig_abcdef123, got %s", id)
	}

	// 验证没有非标准的 extra_content
	if _, ok := tc["extra_content"]; ok {
		t.Errorf("extra_content should not be present in OpenAI format response")
	}

	// 验证 finish_reason 为 tool_calls
	if choice["finish_reason"] != "tool_calls" {
		t.Errorf("expected finish_reason to be tool_calls, got %v", choice["finish_reason"])
	}

	// 验证 signature 已经写入 LRU 缓存
	cachedSig := lookupCachedThoughtSignature("Write", map[string]interface{}{"file_path": "/tmp/test.txt", "content": "hello"})
	if cachedSig != "sig_abcdef123" {
		t.Errorf("expected cached signature sig_abcdef123, got %s", cachedSig)
	}
}

// --- 2. NewOpenAIChat 构造测试 ---

func TestNewOpenAIChat(t *testing.T) {
	// 默认 BaseUrl 为空
	driver, err := NewOpenAIChat("google", "my-key", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	if err != nil {
		t.Fatalf("failed to create driver: %v", err)
	}

	chat, ok := driver.(*OpenAIChat)
	if !ok {
		t.Fatalf("driver is not *OpenAIChat")
	}

	if chat.apikey != "my-key" {
		t.Errorf("expected apikey my-key, got %s", chat.apikey)
	}
	if chat.provider != "google" {
		t.Errorf("expected provider google, got %s", chat.provider)
	}
	if chat.modelType != ai_convert.ModelTypeOpenAIChat {
		t.Errorf("expected modelType %v, got %v", ai_convert.ModelTypeOpenAIChat, chat.modelType)
	}
	if !strings.HasSuffix(chat.path, "/models") {
		t.Errorf("expected default path to end with /models, got %s", chat.path)
	}

	// 指定 BaseUrl 带有子路径
	driverWithUrl, err := NewOpenAIChat("google", "my-key", "https://proxy.example.com/custom-prefix", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	if err != nil {
		t.Fatalf("failed to create driver: %v", err)
	}
	chatWithUrl := driverWithUrl.(*OpenAIChat)
	if !strings.Contains(chatWithUrl.path, "/custom-prefix") {
		t.Errorf("expected path to contain custom-prefix, got %s", chatWithUrl.path)
	}

	// 无效 BaseUrl
	_, err = NewOpenAIChat("google", "my-key", "::invalid-url::", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	if err == nil {
		t.Errorf("expected error for invalid URL, got nil")
	}
}

// --- 3. Mock 结构体定义 ---

type mockHeader struct {
	http_service.IHeaderWriter
	headers map[string]string
}

func (m *mockHeader) SetHeader(key, value string) {
	if m.headers == nil {
		m.headers = make(map[string]string)
	}
	m.headers[key] = value
}

func (m *mockHeader) DelHeader(key string) {
	if m.headers != nil {
		delete(m.headers, key)
	}
}

func (m *mockHeader) Get(key string) string {
	if m.headers == nil {
		return ""
	}
	return m.headers[key]
}

type mockBody struct {
	http_service.IBodyDataWriter
	contentType string
	body        []byte
}

func (m *mockBody) RawBody() ([]byte, error) {
	return m.body, nil
}

func (m *mockBody) SetRaw(contentType string, body []byte) {
	m.contentType = contentType
	m.body = body
}

type mockURI struct {
	http_service.IURIWriter
	path  string
	query url.Values
}

func (m *mockURI) SetPath(path string) {
	m.path = path
}

func (m *mockURI) SetQuery(key, value string) {
	if m.query == nil {
		m.query = make(url.Values)
	}
	m.query.Set(key, value)
}

type mockRequest struct {
	http_service.IRequest
	header         *mockHeader
	body           *mockBody
	uri            *mockURI
	streamHandlers []http_service.StreamFunc
}

func (m *mockRequest) Header() http_service.IHeaderWriter {
	return m.header
}

func (m *mockRequest) Body() http_service.IBodyDataWriter {
	return m.body
}

func (m *mockRequest) URI() http_service.IURIWriter {
	return m.uri
}

func (m *mockRequest) AppendStreamBodyHandle(handler http_service.StreamFunc) {
	m.streamHandlers = append(m.streamHandlers, handler)
}

func (m *mockRequest) AppendBodyFinish(fn http_service.BodyFinishFunc) {
}

type mockResponse struct {
	http_service.IResponse
	statusCode int
	body       []byte
	headers    map[string]string
}

func (m *mockResponse) StatusCode() int {
	return m.statusCode
}

func (m *mockResponse) GetBody() []byte {
	return m.body
}

func (m *mockResponse) SetBody(body []byte) {
	m.body = body
}

func (m *mockResponse) Headers() http.Header {
	h := make(http.Header)
	for k, v := range m.headers {
		h.Set(k, v)
	}
	return h
}

type mockHttpContext struct {
	http_service.IHttpContext
	proxy          *mockRequest
	response       *mockResponse
	values         map[interface{}]interface{}
	labels         map[string]string
	requestId      string
	balanceHandler eocontext.BalanceHandler
}

func (m *mockHttpContext) Proxy() http_service.IRequest {
	return m.proxy
}

func (m *mockHttpContext) Response() http_service.IResponse {
	return m.response
}

func (m *mockHttpContext) Value(key interface{}) interface{} {
	if m.values == nil {
		return nil
	}
	return m.values[key]
}

func (m *mockHttpContext) WithValue(key, val interface{}) {
	if m.values == nil {
		m.values = make(map[interface{}]interface{})
	}
	m.values[key] = val
}

func (m *mockHttpContext) SetLabel(key, val string) {
	if m.labels == nil {
		m.labels = make(map[string]string)
	}
	m.labels[key] = val
}

func (m *mockHttpContext) GetLabel(key string) string {
	if m.labels == nil {
		return ""
	}
	return m.labels[key]
}

func (m *mockHttpContext) RequestId() string {
	return m.requestId
}

func (m *mockHttpContext) SetBalance(handler eocontext.BalanceHandler) {
	m.balanceHandler = handler
}

func (m *mockHttpContext) Assert(i interface{}) error {
	if v, ok := i.(*http_service.IHttpContext); ok {
		*v = m
		return nil
	}
	return fmt.Errorf("not http context")
}

// --- 4. RequestConvert / ResponseConvert 集成测试 ---

func TestRequestConvert(t *testing.T) {
	chat, err := NewOpenAIChat("google", "api-key-xyz", "https://api.generativeai.com", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	if err != nil {
		t.Fatalf("failed to create driver: %v", err)
	}

	// 构造 Mock 请求
	chatReq := openai.ChatCompletionRequest{
		Model: "gemini-1.5-pro",
		Messages: []openai.ChatCompletionMessage{
			{
				Role:    "system",
				Content: "You are an AI assistant.",
			},
			{
				Role:    "user",
				Content: "Hello!",
			},
		},
		Temperature: 0.7,
		MaxTokens:   150,
	}

	reqBytes, _ := json.Marshal(chatReq)

	mCtx := &mockHttpContext{
		proxy: &mockRequest{
			header: &mockHeader{},
			body: &mockBody{
				body: reqBytes,
			},
			uri: &mockURI{},
		},
		requestId: "req-123456",
	}

	// 设置 AI 模型标签，GetAIModel 会用到
	ai_convert.SetAIModel(mCtx, "gemini-1.5-pro")

	extender := map[string]interface{}{}
	err = chat.RequestConvert(mCtx, extender)
	if err != nil {
		t.Fatalf("RequestConvert failed: %v", err)
	}

	// 验证请求头是否正确设置
	apiKeyHeader := mCtx.proxy.header.Get("x-goog-api-key")
	if apiKeyHeader != "api-key-xyz" {
		t.Errorf("expected API key header api-key-xyz, got %s", apiKeyHeader)
	}

	// 验证代理的 Body 是否被转换为了 Gemini 格式
	var geminiReq GeminiRequest
	err = json.Unmarshal(mCtx.proxy.body.body, &geminiReq)
	if err != nil {
		t.Fatalf("failed to unmarshal converted body to GeminiRequest: %v", err)
	}

	if geminiReq.SystemInstruction == nil || len(geminiReq.SystemInstruction.Parts) != 1 || geminiReq.SystemInstruction.Parts[0].Text != "You are an AI assistant." {
		t.Errorf("system instruction mismatch: %v", geminiReq.SystemInstruction)
	}

	if len(geminiReq.Contents) != 1 || geminiReq.Contents[0].Role != "user" || geminiReq.Contents[0].Parts[0].Text != "Hello!" {
		t.Errorf("contents mismatch: %v", geminiReq.Contents)
	}

	if geminiReq.GenerationConfig == nil || *geminiReq.GenerationConfig.Temperature != 0.7 || *geminiReq.GenerationConfig.MaxOutputTokens != 150 {
		t.Errorf("generation config mismatch")
	}

	// 验证路径设置
	expectedPath := "/v1beta/publishers/google/models/gemini-1.5-pro:generateContent"
	if mCtx.proxy.uri.path != expectedPath {
		t.Errorf("expected path %s, got %s", expectedPath, mCtx.proxy.uri.path)
	}
}

func TestResponseConvert(t *testing.T) {
	chat, _ := NewOpenAIChat("google", "api-key-xyz", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)

	// 构造 Mock Gemini 响应
	geminiResp := GeminiResponse{
		Candidates: []GeminiCandidate{
			{
				Index: 0,
				Content: GeminiContent{
					Role: "model",
					Parts: []GeminiPart{
						{Text: "This is a response from Gemini."},
					},
				},
				FinishReason: "STOP",
			},
		},
		UsageMetadata: &GeminiUsageMetadata{
			PromptTokenCount:     10,
			CandidatesTokenCount: 20,
			TotalTokenCount:      30,
		},
	}
	respBytes, _ := json.Marshal(geminiResp)

	mCtx := &mockHttpContext{
		response: &mockResponse{
			statusCode: 200,
			body:       respBytes,
			headers:    map[string]string{"content-encoding": "utf-8"},
		},
		requestId: "req-123",
	}

	ai_convert.SetAIModel(mCtx, "gemini-1.5-pro")

	err := chat.ResponseConvert(mCtx)
	if err != nil {
		t.Fatalf("ResponseConvert failed: %v", err)
	}

	// 验证 Response 已经转为了 OpenAI 格式
	var openaiResp openai.ChatCompletionResponse
	err = json.Unmarshal(mCtx.response.body, &openaiResp)
	if err != nil {
		t.Fatalf("failed to unmarshal converted body to ChatCompletionResponse: %v", err)
	}

	if len(openaiResp.Choices) != 1 || openaiResp.Choices[0].Message.Content != "This is a response from Gemini." {
		t.Errorf("choices mismatch: %v", openaiResp.Choices)
	}

	if openaiResp.Choices[0].FinishReason != openai.FinishReasonStop {
		t.Errorf("expected finish reason to be stop, got %v", openaiResp.Choices[0].FinishReason)
	}

	if openaiResp.Usage.PromptTokens != 10 || openaiResp.Usage.CompletionTokens != 20 || openaiResp.Usage.TotalTokens != 30 {
		t.Errorf("usage mismatch")
	}

	// 验证上下文中的 Token 标签也被正确设置了
	if ai_convert.GetAIModelInputToken(mCtx) != 10 {
		t.Errorf("expected input token 10, got %d", ai_convert.GetAIModelInputToken(mCtx))
	}
	if ai_convert.GetAIModelOutputToken(mCtx) != 20 {
		t.Errorf("expected output token 20, got %d", ai_convert.GetAIModelOutputToken(mCtx))
	}
	if ai_convert.GetAIModelTotalToken(mCtx) != 30 {
		t.Errorf("expected total token 30, got %d", ai_convert.GetAIModelTotalToken(mCtx))
	}
}

func TestRequestConvert_MultiToolCallsMerging(t *testing.T) {
	chat, err := NewOpenAIChat("google", "api-key-xyz", "https://api.generativeai.com", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	if err != nil {
		t.Fatalf("failed to create driver: %v", err)
	}

	// 模拟一次包含多个并发 tool_calls 的交互轮次
	chatReq := openai.ChatCompletionRequest{
		Model: "gemini-2.5-flash",
		Messages: []openai.ChatCompletionMessage{
			{
				Role:    "user",
				Content: "Check weather for Shanghai and Beijing.",
			},
			{
				Role: "assistant",
				ToolCalls: []openai.ToolCall{
					{
						ID:   "call_shanghai_123",
						Type: openai.ToolTypeFunction,
						Function: openai.FunctionCall{
							Name:      "get_weather",
							Arguments: `{"city":"Shanghai"}`,
						},
					},
					{
						ID:   "call_beijing_456",
						Type: openai.ToolTypeFunction,
						Function: openai.FunctionCall{
							Name:      "get_weather",
							Arguments: `{"city":"Beijing"}`,
						},
					},
				},
			},
			{
				Role:       "tool",
				ToolCallID: "call_shanghai_123",
				Content:    `{"temperature": 22, "condition": "Sunny"}`,
			},
			{
				Role:       "tool",
				ToolCallID: "call_beijing_456",
				Content:    `{"temperature": 18, "condition": "Cloudy"}`,
			},
			{
				Role:    "user",
				Content: "Summarize the weather.",
			},
		},
	}

	reqBytes, _ := json.Marshal(chatReq)
	mCtx := &mockHttpContext{
		proxy: &mockRequest{
			header: &mockHeader{},
			body: &mockBody{
				body: reqBytes,
			},
			uri: &mockURI{},
		},
		requestId: "req-multi-tool",
	}

	ai_convert.SetAIModel(mCtx, "gemini-2.5-flash")

	extender := map[string]interface{}{}
	err = chat.RequestConvert(mCtx, extender)
	if err != nil {
		t.Fatalf("RequestConvert failed: %v", err)
	}

	var geminiReq GeminiRequest
	err = json.Unmarshal(mCtx.proxy.body.body, &geminiReq)
	if err != nil {
		t.Fatalf("failed to unmarshal converted proxy body: %v", err)
	}

	// 预期 Contents 结构：
	// Contents[0]: user -> "Check weather for Shanghai and Beijing."
	// Contents[1]: model -> 2 FunctionCalls
	// Contents[2]: user -> 2 FunctionResponses (两个 tool 消息合并为 1 个 user turn)
	// Contents[3]: user -> "Summarize the weather."
	if len(geminiReq.Contents) != 4 {
		t.Fatalf("expected 4 contents after merging tool responses, got %d", len(geminiReq.Contents))
	}

	// 校验 Contents[1] (model)
	modelContent := geminiReq.Contents[1]
	if modelContent.Role != "model" {
		t.Errorf("expected role model for content 1, got %s", modelContent.Role)
	}
	if len(modelContent.Parts) != 2 {
		t.Fatalf("expected 2 parts (function calls) in model content, got %d", len(modelContent.Parts))
	}
	if modelContent.Parts[0].FunctionCall == nil || modelContent.Parts[0].FunctionCall.Name != "get_weather" {
		t.Errorf("unexpected function call in part 0: %+v", modelContent.Parts[0].FunctionCall)
	}
	if modelContent.Parts[1].FunctionCall == nil || modelContent.Parts[1].FunctionCall.Name != "get_weather" {
		t.Errorf("unexpected function call in part 1: %+v", modelContent.Parts[1].FunctionCall)
	}

	// 校验 Contents[2] (merged tool responses)
	toolContent := geminiReq.Contents[2]
	if toolContent.Role != "user" {
		t.Errorf("expected role user for tool responses content 2, got %s", toolContent.Role)
	}
	if len(toolContent.Parts) != 2 {
		t.Fatalf("expected 2 merged function response parts, got %d", len(toolContent.Parts))
	}
	if toolContent.Parts[0].FunctionResponse == nil || toolContent.Parts[0].FunctionResponse.Name != "get_weather" {
		t.Errorf("unexpected function response in part 0: %+v", toolContent.Parts[0].FunctionResponse)
	}
	if toolContent.Parts[1].FunctionResponse == nil || toolContent.Parts[1].FunctionResponse.Name != "get_weather" {
		t.Errorf("unexpected function response in part 1: %+v", toolContent.Parts[1].FunctionResponse)
	}

	// 验证第一个响应解析出来的结果
	resp0 := toolContent.Parts[0].FunctionResponse.Response
	if temp, ok := resp0["temperature"].(float64); !ok || temp != 22 {
		t.Errorf("expected temperature 22 in response 0, got %v", resp0["temperature"])
	}

	// 验证第二个响应解析出来的结果
	resp1 := toolContent.Parts[1].FunctionResponse.Response
	if temp, ok := resp1["temperature"].(float64); !ok || temp != 18 {
		t.Errorf("expected temperature 18 in response 1, got %v", resp1["temperature"])
	}

	// 校验 Contents[3] (后续 user 消息)
	subsequentUserContent := geminiReq.Contents[3]
	if subsequentUserContent.Role != "user" {
		t.Errorf("expected role user for content 3, got %s", subsequentUserContent.Role)
	}
	if len(subsequentUserContent.Parts) != 1 || subsequentUserContent.Parts[0].Text != "Summarize the weather." {
		t.Errorf("unexpected part in content 3: %+v", subsequentUserContent.Parts)
	}
}

func TestConvertErrorResponse(t *testing.T) {
	chat, _ := NewOpenAIChat("google", "api-key", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)

	geminiErr := `{
		"error": {
			"code": 400,
			"message": "API key not valid",
			"status": "INVALID_ARGUMENT"
		}
	}`

	mCtx := &mockHttpContext{
		response: &mockResponse{
			statusCode: 400,
			body:       []byte(geminiErr),
		},
	}

	// 私有方法，通过 type assertion 获取实体并测试
	chatImpl := chat.(*OpenAIChat)
	chatImpl.convertErrorResponse(mCtx)

	var openaiErr struct {
		Error struct {
			Message string `json:"message"`
			Type    string `json:"type"`
			Code    int    `json:"code"`
		} `json:"error"`
	}

	err := json.Unmarshal(mCtx.response.body, &openaiErr)
	if err != nil {
		t.Fatalf("failed to unmarshal converted error body: %v", err)
	}

	if openaiErr.Error.Message != "API key not valid" || openaiErr.Error.Type != "INVALID_ARGUMENT" || openaiErr.Error.Code != 400 {
		t.Errorf("error converted format mismatch: %v", openaiErr.Error)
	}
}

// --- 5. Stream Handler 集成测试 ---

func TestStreamHandler(t *testing.T) {
	chat, _ := NewOpenAIChat("google", "api-key", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	chatImpl := chat.(*OpenAIChat)

	mCtx := &mockHttpContext{
		requestId: "req-stream-456",
		labels:    map[string]string{},
	}
	ai_convert.SetAIModel(mCtx, "gemini-1.5-pro")

	// 构造分片的 SSE 数据。我们通过两次输入流，分别传入一部分来测试 remain 缓存和拼接
	chunk1 := []byte("data: {\"candidates\":[{\"index\":0,\"content\":{\"parts\":[{\"text\":\"Hello \"}]},\"finishReason\":\"\"}]}\n")
	chunk2 := []byte("data: {\"candidates\":[{\"index\":0,\"content\":{\"parts\":[{\"text\":\"World\"}]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":5,\"candidatesTokenCount\":5,\"totalTokenCount\":10}}\n\n")

	// 测试第一段（不完整，故意去掉换行或直接发 chunk1）
	out1, err := chatImpl.streamHandler(mCtx, chunk1)
	if err != nil {
		t.Fatalf("streamHandler failed: %v", err)
	}

	if len(out1) == 0 {
		t.Errorf("expected out1 output, got empty")
	}

	// 校验 out1 的数据格式是否为 SSE "data: ..."
	if !strings.HasPrefix(string(out1), "data:") {
		t.Errorf("expected out1 to start with 'data:', got %s", string(out1))
	}

	var streamResp1 openai.ChatCompletionStreamResponse
	cleanData1 := strings.TrimPrefix(strings.TrimSuffix(string(out1), "\n\n"), "data: ")
	err = json.Unmarshal([]byte(cleanData1), &streamResp1)
	if err != nil {
		t.Fatalf("failed to unmarshal stream output1: %v, data: %s", err, cleanData1)
	}
	if streamResp1.Choices[0].Delta.Content != "Hello " {
		t.Errorf("expected content 'Hello ', got %s", streamResp1.Choices[0].Delta.Content)
	}

	// 输入第二段（含 STOP 状态和 usage）
	out2, err := chatImpl.streamHandler(mCtx, chunk2)
	if err != nil {
		t.Fatalf("streamHandler chunk2 failed: %v", err)
	}

	if !strings.Contains(string(out2), "data: [DONE]") {
		t.Errorf("expected out2 to contain data: [DONE]")
	}

	// 验证 token 计数也被正确解析
	if ai_convert.GetAIModelInputToken(mCtx) != 5 {
		t.Errorf("expected input tokens = 5, got %d", ai_convert.GetAIModelInputToken(mCtx))
	}
}

func TestStreamHandlerWithToolCalls(t *testing.T) {
	chat, _ := NewOpenAIChat("google", "api-key", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	chatImpl := chat.(*OpenAIChat)

	mCtx := &mockHttpContext{
		requestId: "req-stream-tc-789",
		labels:    map[string]string{},
	}
	ai_convert.SetAIModel(mCtx, "gemini-2.5-flash")

	// Chunk 1: 带工具调用和 thoughtSignature，finishReason 为空
	chunk1 := []byte("data: {\"candidates\":[{\"index\":0,\"content\":{\"parts\":[{\"functionCall\":{\"name\":\"Write\",\"args\":{\"file_path\":\"/test.txt\"}},\"thoughtSignature\":\"stream_sig_xyz\"}]},\"finishReason\":\"\"}]}\n\n")
	out1, err := chatImpl.streamHandler(mCtx, chunk1)
	if err != nil {
		t.Fatalf("streamHandler chunk1 failed: %v", err)
	}

	var streamResp1 openai.ChatCompletionStreamResponse
	cleanData1 := strings.TrimPrefix(strings.TrimSuffix(string(out1), "\n\n"), "data: ")
	err = json.Unmarshal([]byte(cleanData1), &streamResp1)
	if err != nil {
		t.Fatalf("failed to unmarshal chunk1: %v", err)
	}
	tc1 := streamResp1.Choices[0].Delta.ToolCalls[0]
	if !strings.HasPrefix(tc1.ID, "call_") || !strings.Contains(tc1.ID, "_ts_stream_sig_xyz") {
		t.Errorf("expected tool call id containing _ts_stream_sig_xyz, got %s", tc1.ID)
	}
	if streamResp1.Choices[0].FinishReason != "" {
		t.Errorf("expected empty finish reason for chunk 1, got %v", streamResp1.Choices[0].FinishReason)
	}

	// Chunk 2: 结束 chunk，finishReason 为 STOP
	chunk2 := []byte("data: {\"candidates\":[{\"index\":0,\"content\":{\"parts\":[]},\"finishReason\":\"STOP\"}],\"usageMetadata\":{\"promptTokenCount\":10,\"candidatesTokenCount\":20,\"totalTokenCount\":30}}\n\n")
	out2, err := chatImpl.streamHandler(mCtx, chunk2)
	if err != nil {
		t.Fatalf("streamHandler chunk2 failed: %v", err)
	}

	lines := strings.Split(strings.TrimSpace(string(out2)), "\n\n")
	if len(lines) < 2 {
		t.Fatalf("expected at least 2 events in out2, got %d", len(lines))
	}
	cleanData2 := strings.TrimPrefix(lines[0], "data: ")
	var streamResp2 openai.ChatCompletionStreamResponse
	err = json.Unmarshal([]byte(cleanData2), &streamResp2)
	if err != nil {
		t.Fatalf("failed to unmarshal chunk2: %v", err)
	}
	if streamResp2.Choices[0].FinishReason != openai.FinishReasonToolCalls {
		t.Errorf("expected finish_reason tool_calls on final chunk, got %v", streamResp2.Choices[0].FinishReason)
	}
	if !strings.Contains(string(out2), "data: [DONE]") {
		t.Errorf("expected data: [DONE] in stream")
	}
}

func TestConvertSchemaWithMultiTypeAndNull(t *testing.T) {
	schema := map[string]interface{}{
		"type": "object",
		"properties": map[string]interface{}{
			"skip": map[string]interface{}{
				"type": []interface{}{"number", "null"},
			},
			"multi": map[string]interface{}{
				"type": []interface{}{"string", "number"},
			},
			"outputSchema": map[string]interface{}{
				"anyOf": []interface{}{
					map[string]interface{}{"type": "object"},
					map[string]interface{}{"type": "null"},
				},
			},
			"oneOfField": map[string]interface{}{
				"oneOf": []interface{}{
					map[string]interface{}{"type": "string"},
					map[string]interface{}{"type": "number"},
				},
			},
			"minField": map[string]interface{}{
				"type":      "string",
				"minLength": 1,
				"maxLength": 100,
			},
		},
	}

	convertSchemaToGemini(schema)

	props := schema["properties"].(map[string]interface{})

	// 1. 验证 skip 字段转换：type 为 NUMBER，nullable 为 true
	skipProp := props["skip"].(map[string]interface{})
	if skipProp["type"] != "NUMBER" {
		t.Errorf("expected skip.type to be NUMBER, got %v", skipProp["type"])
	}
	if skipProp["nullable"] != true {
		t.Errorf("expected skip.nullable to be true, got %v", skipProp["nullable"])
	}

	// 2. 验证 multi 字段转换：被转成 anyOf
	multiProp := props["multi"].(map[string]interface{})
	if _, ok := multiProp["type"]; ok {
		t.Errorf("expected multi.type to be deleted, got %v", multiProp["type"])
	}
	if anyOf, ok := multiProp["anyOf"].([]interface{}); !ok || len(anyOf) != 2 {
		t.Errorf("expected multi.anyOf with 2 items, got %v", multiProp["anyOf"])
	}

	// 3. 验证 outputSchema 过滤 null 并解包单分支 anyOf，同时设置 nullable: true
	outSchema := props["outputSchema"].(map[string]interface{})
	if outSchema["nullable"] != true {
		t.Errorf("expected outputSchema.nullable to be true, got %v", outSchema["nullable"])
	}
	if _, hasAnyOf := outSchema["anyOf"]; hasAnyOf {
		t.Errorf("expected outputSchema.anyOf to be unwrapped to avoid anyOf with siblings")
	}
	if outSchema["type"] != "OBJECT" {
		t.Errorf("expected unwrapped outputSchema type to be OBJECT, got %v", outSchema["type"])
	}

	// 4. 验证 oneOf 转换为 anyOf
	oneOfProp := props["oneOfField"].(map[string]interface{})
	if _, ok := oneOfProp["oneOf"]; ok {
		t.Errorf("expected oneOf to be deleted")
	}
	if _, ok := oneOfProp["anyOf"]; !ok {
		t.Errorf("expected anyOf to be present")
	}

	// 5. 验证 minLength / maxLength 被删除
	minProp := props["minField"].(map[string]interface{})
	if _, ok := minProp["minLength"]; ok {
		t.Errorf("expected minLength to be deleted")
	}
	if _, ok := minProp["maxLength"]; ok {
		t.Errorf("expected maxLength to be deleted")
	}
}

func TestConvertOpenAIJsonFile(t *testing.T) {
	raw, err := os.ReadFile("openai.json")
	if err != nil {
		t.Skipf("openai.json not found: %v", err)
	}

	chat, err := NewOpenAIChat("google", "test-key", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	if err != nil {
		t.Fatalf("failed to create OpenAIChat: %v", err)
	}

	mCtx := &mockHttpContext{
		proxy: &mockRequest{
			header: &mockHeader{},
			body: &mockBody{
				body: raw,
			},
			uri: &mockURI{},
		},
		requestId: "req-openai-json",
	}
	ai_convert.SetAIModel(mCtx, "Google/gemini-3.7-flash")

	err = chat.RequestConvert(mCtx, map[string]interface{}{})
	if err != nil {
		t.Fatalf("RequestConvert failed: %v", err)
	}

	var geminiReq GeminiRequest
	err = json.Unmarshal(mCtx.proxy.body.body, &geminiReq)
	if err != nil {
		t.Fatalf("unmarshal converted GeminiRequest failed: %v", err)
	}

	if len(geminiReq.Tools) == 0 || len(geminiReq.Tools[0].FunctionDeclarations) == 0 {
		t.Fatalf("expected tools and function declarations to be converted")
	}

	// 验证 grep 工具的 skip 参数
	var grepDecl *GeminiFunctionDeclaration
	for _, decl := range geminiReq.Tools[0].FunctionDeclarations {
		if decl.Name == "grep" {
			grepDecl = &decl
			break
		}
	}
	if grepDecl == nil {
		t.Fatalf("grep tool declaration not found")
	}

	props := grepDecl.Parameters["properties"].(map[string]interface{})
	skipProp := props["skip"].(map[string]interface{})
	if skipProp["type"] != "NUMBER" {
		t.Errorf("expected grep.skip.type to be NUMBER, got %v", skipProp["type"])
	}
	if skipProp["nullable"] != true {
		t.Errorf("expected grep.skip.nullable to be true, got %v", skipProp["nullable"])
	}
}

func TestStreamHandlerPacketFragmentation(t *testing.T) {
	chat, _ := NewOpenAIChat("google", "api-key", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	chatImpl := chat.(*OpenAIChat)

	mCtx := &mockHttpContext{
		requestId: "req-frag-101",
		labels:    map[string]string{},
	}
	ai_convert.SetAIModel(mCtx, "gemini-2.5-flash")

	// 一个带有中文 thought 和跨 Part 工具调用的完整 SSE 行
	fullPayload := "data: {\"candidates\":[{\"index\":0,\"content\":{\"parts\":[{\"thought\":true,\"thoughtSignature\":\"split_sig_test_999\",\"text\":\"正在思考中，准备查询天气...\"},{\"functionCall\":{\"name\":\"get_weather\",\"args\":{\"city\":\"北京\"}}}]},\"finishReason\":\"\"}]}\n\n"

	rawBytes := []byte(fullPayload)
	// 将数据切成若干个碎片，包括在中文中间截断
	p1 := rawBytes[:30]
	p2 := rawBytes[30:75] // 中文字符中间
	p3 := rawBytes[75:]

	out1, err := chatImpl.streamHandler(mCtx, p1)
	if err != nil {
		t.Fatalf("streamHandler p1 failed: %v", err)
	}
	if len(out1) != 0 {
		t.Fatalf("expected empty out1 on incomplete line, got: %s", string(out1))
	}

	out2, err := chatImpl.streamHandler(mCtx, p2)
	if err != nil {
		t.Fatalf("streamHandler p2 failed: %v", err)
	}
	if len(out2) != 0 {
		t.Fatalf("expected empty out2 on incomplete line, got: %s", string(out2))
	}

	out3, err := chatImpl.streamHandler(mCtx, p3)
	if err != nil {
		t.Fatalf("streamHandler p3 failed: %v", err)
	}
	if len(out3) == 0 {
		t.Fatalf("expected out3 to produce output after full line received")
	}

	// 验证跨 Part 签名继承和缓存：functionCall 虽然没有自身的 thoughtSignature，但应继承思考 part 的签名
	cachedSig := lookupCachedThoughtSignature("get_weather", map[string]interface{}{"city": "北京"})
	if cachedSig != "split_sig_test_999" {
		t.Errorf("expected cached thoughtSignature 'split_sig_test_999', got '%s'", cachedSig)
	}

	// 测试 streamFinish 对未以换行符结尾的尾包的处理
	tailPayload := "data: {\"candidates\":[{\"index\":0,\"content\":{\"parts\":[{\"functionCall\":{\"name\":\"tail_call\",\"args\":{\"key\":\"val\"}},\"thoughtSignature\":\"tail_sig_888\"}]}}]}"
	_, err = chatImpl.streamHandler(mCtx, []byte(tailPayload))
	if err != nil {
		t.Fatalf("streamHandler tail failed: %v", err)
	}
	// 执行 streamFinish 刷新残余
	chatImpl.streamFinish(mCtx)
	tailSig := lookupCachedThoughtSignature("tail_call", map[string]interface{}{"key": "val"})
	if tailSig != "tail_sig_888" {
		t.Errorf("expected cached tail thoughtSignature 'tail_sig_888', got '%s'", tailSig)
	}
}

func TestStreamHandlerMultipleToolCallsIndex(t *testing.T) {
	chat, _ := NewOpenAIChat("google", "api-key", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	chatImpl := chat.(*OpenAIChat)

	mCtx := &mockHttpContext{
		requestId: "req-multi-tool-idx",
		labels:    map[string]string{},
	}
	ai_convert.SetAIModel(mCtx, "gemini-2.5-flash")

	// 模拟连续 3 个独立的 chunk，每个 chunk 各自携带一个 functionCall
	chunk1 := []byte("data: {\"candidates\":[{\"index\":0,\"content\":{\"parts\":[{\"functionCall\":{\"name\":\"pwsh\",\"args\":{\"command\":\"ls\"}}}]},\"finishReason\":\"\"}]}\n\n")
	chunk2 := []byte("data: {\"candidates\":[{\"index\":0,\"content\":{\"parts\":[{\"functionCall\":{\"name\":\"read\",\"args\":{\"file_path\":\"a.txt\"}}}]},\"finishReason\":\"\"}]}\n\n")
	chunk3 := []byte("data: {\"candidates\":[{\"index\":0,\"content\":{\"parts\":[{\"functionCall\":{\"name\":\"read\",\"args\":{\"file_path\":\"b.txt\"}}}]},\"finishReason\":\"\"}]}\n\n")

	out1, err := chatImpl.streamHandler(mCtx, chunk1)
	if err != nil {
		t.Fatalf("chunk1 failed: %v", err)
	}
	var resp1 openai.ChatCompletionStreamResponse
	clean1 := strings.TrimPrefix(strings.TrimSuffix(string(out1), "\n\n"), "data: ")
	if err := json.Unmarshal([]byte(clean1), &resp1); err != nil {
		t.Fatalf("unmarshal chunk1 failed: %v", err)
	}
	if len(resp1.Choices[0].Delta.ToolCalls) != 1 {
		t.Fatalf("expected 1 tool call in chunk1, got %d", len(resp1.Choices[0].Delta.ToolCalls))
	}
	if resp1.Choices[0].Delta.ToolCalls[0].Index == nil || *resp1.Choices[0].Delta.ToolCalls[0].Index != 0 {
		t.Errorf("expected tool_call[0].index to be 0, got %v", resp1.Choices[0].Delta.ToolCalls[0].Index)
	}

	out2, err := chatImpl.streamHandler(mCtx, chunk2)
	if err != nil {
		t.Fatalf("chunk2 failed: %v", err)
	}
	var resp2 openai.ChatCompletionStreamResponse
	clean2 := strings.TrimPrefix(strings.TrimSuffix(string(out2), "\n\n"), "data: ")
	if err := json.Unmarshal([]byte(clean2), &resp2); err != nil {
		t.Fatalf("unmarshal chunk2 failed: %v", err)
	}
	if len(resp2.Choices[0].Delta.ToolCalls) != 1 {
		t.Fatalf("expected 1 tool call in chunk2, got %d", len(resp2.Choices[0].Delta.ToolCalls))
	}
	if resp2.Choices[0].Delta.ToolCalls[0].Index == nil || *resp2.Choices[0].Delta.ToolCalls[0].Index != 1 {
		t.Errorf("expected tool_call[1].index to be 1, got %v", resp2.Choices[0].Delta.ToolCalls[0].Index)
	}

	out3, err := chatImpl.streamHandler(mCtx, chunk3)
	if err != nil {
		t.Fatalf("chunk3 failed: %v", err)
	}
	var resp3 openai.ChatCompletionStreamResponse
	clean3 := strings.TrimPrefix(strings.TrimSuffix(string(out3), "\n\n"), "data: ")
	if err := json.Unmarshal([]byte(clean3), &resp3); err != nil {
		t.Fatalf("unmarshal chunk3 failed: %v", err)
	}
	if len(resp3.Choices[0].Delta.ToolCalls) != 1 {
		t.Fatalf("expected 1 tool call in chunk3, got %d", len(resp3.Choices[0].Delta.ToolCalls))
	}
	if resp3.Choices[0].Delta.ToolCalls[0].Index == nil || *resp3.Choices[0].Delta.ToolCalls[0].Index != 2 {
		t.Errorf("expected tool_call[2].index to be 2, got %v", resp3.Choices[0].Delta.ToolCalls[0].Index)
	}
}

func TestThoughtSignatureFallbackWithSessionAndQueue(t *testing.T) {
	mCtx := &mockHttpContext{
		requestId: "req-fallback-1",
		labels:    map[string]string{"consumer": "test-consumer"},
	}

	toolName := "execute_command"
	originalArgs := map[string]interface{}{"cmd": "ls", "flags": "-la"}
	sig := "sig_session_queue_fallback_test"

	cacheThoughtSignatureWithContext(mCtx, toolName, originalArgs, sig)

	// 1. 精确匹配
	exact := lookupCachedThoughtSignatureWithContext(mCtx, toolName, originalArgs)
	if exact != sig {
		t.Fatalf("expected exact match %s, got %s", sig, exact)
	}

	// 2. 客户端修改了参数（如增加了默认参数或顺序/浮点数变化），导致精确 Hash 不匹配
	modifiedArgs := map[string]interface{}{"cmd": "ls", "flags": "-la", "timeout": 30}
	fallbackBySession := lookupCachedThoughtSignatureWithContext(mCtx, toolName, modifiedArgs)
	if fallbackBySession != sig {
		t.Fatalf("expected session fallback %s, got %s", sig, fallbackBySession)
	}

	// 3. 跨请求但在同一工具名队列中的回退（无 context）
	fallbackByToolQueue := lookupCachedThoughtSignatureWithContext(nil, toolName, map[string]interface{}{"random": "args"})
	if fallbackByToolQueue != sig {
		t.Fatalf("expected tool queue fallback %s, got %s", sig, fallbackByToolQueue)
	}
}

func TestRequestConvertToolCallIDWithSignature(t *testing.T) {
	chat, err := NewOpenAIChat("google", "test-key", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	if err != nil {
		t.Fatalf("failed to create OpenAIChat: %v", err)
	}

	injectedSig := "sig_from_encoded_id_999"
	toolCallID := "call_1700000000000_ts_" + injectedSig

	clientReq := openai.ChatCompletionRequest{
		Model: "gemini-2.5-flash",
		Messages: []openai.ChatCompletionMessage{
			{
				Role: "assistant",
				ToolCalls: []openai.ToolCall{
					{
						ID:   toolCallID,
						Type: openai.ToolTypeFunction,
						Function: openai.FunctionCall{
							Name:      "test_func_without_cache",
							Arguments: `{"arg":1}`,
						},
					},
				},
			},
		},
	}

	reqBytes, _ := json.Marshal(clientReq)
	mCtx := &mockHttpContext{
		proxy: &mockRequest{
			header: &mockHeader{},
			body: &mockBody{
				body: reqBytes,
			},
			uri: &mockURI{},
		},
		requestId: "req-id-decode-test",
	}
	ai_convert.SetAIModel(mCtx, "gemini-2.5-flash")

	err = chat.RequestConvert(mCtx, map[string]interface{}{})
	if err != nil {
		t.Fatalf("RequestConvert failed: %v", err)
	}

	var geminiReq GeminiRequest
	err = json.Unmarshal(mCtx.proxy.body.body, &geminiReq)
	if err != nil {
		t.Fatalf("failed to unmarshal GeminiRequest: %v", err)
	}

	if len(geminiReq.Contents) == 0 || len(geminiReq.Contents[0].Parts) == 0 {
		t.Fatalf("expected converted parts in GeminiRequest")
	}

	part := geminiReq.Contents[0].Parts[0]
	if part.FunctionCall == nil {
		t.Fatalf("expected FunctionCall in converted part")
	}
	if part.ThoughtSignature != injectedSig {
		t.Fatalf("expected thoughtSignature '%s' parsed directly from ToolCall ID, got '%s'", injectedSig, part.ThoughtSignature)
	}
}

func TestRequestConvertVideoContent(t *testing.T) {
	chat, err := NewOpenAIChat("google", "test-key", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	if err != nil {
		t.Fatalf("failed to create OpenAIChat: %v", err)
	}

	rawReq := []byte(`{
		"model": "gemini-2.5-flash",
		"messages": [
			{
				"role": "user",
				"content": [
					{
						"type": "text",
						"text": "解析这个视频"
					},
					{
						"type": "image_url",
						"image_url": {
							"url": "` + "`https://game.cyxinglian.com/static/oss/scriptPm/file/2026-11-04/c9b2fe4242865a164906b9799a600880.mp4`" + `"
						}
					},
					{
						"type": "video_url",
						"video_url": {
							"url": "https://example.com/demo.mov"
						}
					},
					{
						"type": "image_url",
						"image_url": {
							"url": "data:video/mp4;base64,AAAAIGZ0eXBpc29t"
						}
					}
				]
			}
		]
	}`)

	mCtx := &mockHttpContext{
		proxy: &mockRequest{
			header: &mockHeader{},
			body: &mockBody{
				body: rawReq,
			},
			uri: &mockURI{},
		},
		requestId: "req-video-convert-test",
	}
	ai_convert.SetAIModel(mCtx, "gemini-2.5-flash")

	if err := chat.RequestConvert(mCtx, map[string]interface{}{}); err != nil {
		t.Fatalf("RequestConvert failed: %v", err)
	}

	var geminiReq GeminiRequest
	if err := json.Unmarshal(mCtx.proxy.body.body, &geminiReq); err != nil {
		t.Fatalf("failed to unmarshal GeminiRequest: %v", err)
	}

	if len(geminiReq.Contents) != 1 || len(geminiReq.Contents[0].Parts) != 4 {
		t.Fatalf("expected 1 content with 4 parts, got %+v", geminiReq.Contents)
	}

	parts := geminiReq.Contents[0].Parts

	// Part 0: text
	if parts[0].Text != "解析这个视频" {
		t.Errorf("expected part[0] text '解析这个视频', got %q", parts[0].Text)
	}

	// Part 1: image_url carrying backtick-wrapped mp4 URL -> FileData with cleaned URI & video/mp4
	expectedURI := "https://game.cyxinglian.com/static/oss/scriptPm/file/2026-11-04/c9b2fe4242865a164906b9799a600880.mp4"
	if parts[1].FileData == nil {
		t.Fatalf("expected part[1] FileData to be non-nil")
	}
	if parts[1].FileData.FileURI != expectedURI {
		t.Errorf("expected part[1] FileURI %q, got %q", expectedURI, parts[1].FileData.FileURI)
	}
	if parts[1].FileData.MimeType != "video/mp4" {
		t.Errorf("expected part[1] MimeType 'video/mp4', got %q", parts[1].FileData.MimeType)
	}

	// Part 2: video_url carrying .mov URL -> FileData with video/mov
	if parts[2].FileData == nil {
		t.Fatalf("expected part[2] FileData to be non-nil")
	}
	if parts[2].FileData.FileURI != "https://example.com/demo.mov" || parts[2].FileData.MimeType != "video/mov" {
		t.Errorf("unexpected part[2] FileData: %+v", parts[2].FileData)
	}

	// Part 3: data:video/mp4;base64,... -> InlineData
	if parts[3].InlineData == nil {
		t.Fatalf("expected part[3] InlineData to be non-nil")
	}
	if parts[3].InlineData.MimeType != "video/mp4" || parts[3].InlineData.Data != "AAAAIGZ0eXBpc29t" {
		t.Errorf("unexpected part[3] InlineData: %+v", parts[3].InlineData)
	}
}

func TestRequestConvertAssistantMultiContentAndVideo(t *testing.T) {
	chat, err := NewOpenAIChat("google", "test-key", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	if err != nil {
		t.Fatalf("failed to create OpenAIChat: %v", err)
	}

	rawReq := []byte(`{"model":"Google\/gemini-4-argon","messages":[{"role":"user","content":[{"type":"text","text":"\u6d4b\u8bd5"}]},{"role":"assistant","content":[{"type":"text","text":"\u6d4b\u8bd5\u6210\u529f\uff01\u4f60\u597d\uff0c\u6211\u662f\u4eba\u5de5\u667a\u80fd\u52a9\u624b\uff0c\u8bf7\u95ee\u6709\u4ec0\u4e48\u6211\u53ef\u4ee5\u5e2e\u4f60\u7684\u5417\uff1f"}]},{"role":"user","content":[{"type":"text","text":"\u89e3\u6790\u89c6\u9891"},{"type":"image_url","image_url":{"url":"https:\/\/game.cyxinglian.com\/static\/oss\/scriptPm\/file\/2026-11-04\/7fee298ee9b0ff43c25ba6c9887fa98c.mp4"}},{"type":"image_url","image_url":{"url":"https:\/\/game.cyxinglian.com\/static\/oss\/scriptPm\/file\/2026-11-04\/13cb3538cbd1ab6dd2b32eae571a4baa.mp4"}}]}],"stream":false,"stream_options":{"include_usage":true},"temperature":0.7,"video_understanding_strength":"max"}`)

	mCtx := &mockHttpContext{
		proxy: &mockRequest{
			header: &mockHeader{},
			body: &mockBody{
				body: rawReq,
			},
			uri: &mockURI{},
		},
		requestId: "req-assistant-multicontent-test",
	}
	ai_convert.SetAIModel(mCtx, "Google/gemini-4-argon")

	if err := chat.RequestConvert(mCtx, map[string]interface{}{}); err != nil {
		t.Fatalf("RequestConvert failed: %v", err)
	}

	var geminiReq GeminiRequest
	if err := json.Unmarshal(mCtx.proxy.body.body, &geminiReq); err != nil {
		t.Fatalf("failed to unmarshal GeminiRequest: %v", err)
	}

	if len(geminiReq.Contents) != 3 {
		t.Fatalf("expected 3 contents (user, model, user), got %d: %+v", len(geminiReq.Contents), geminiReq.Contents)
	}

	if geminiReq.Contents[1].Role != "model" || len(geminiReq.Contents[1].Parts) != 1 || geminiReq.Contents[1].Parts[0].Text == "" {
		t.Errorf("expected assistant MultiContent to be preserved as model part, got %+v", geminiReq.Contents[1])
	}

	lastParts := geminiReq.Contents[2].Parts
	if len(lastParts) != 3 {
		t.Fatalf("expected 3 parts in last user message, got %d", len(lastParts))
	}
	if lastParts[1].FileData == nil || lastParts[1].FileData.MimeType != "video/mp4" {
		t.Errorf("expected video/mp4 FileData in part 1, got %+v", lastParts[1].FileData)
	}
	if lastParts[2].FileData == nil || lastParts[2].FileData.MimeType != "video/mp4" {
		t.Errorf("expected video/mp4 FileData in part 2, got %+v", lastParts[2].FileData)
	}
}

func TestThoughtSignatureValidationAndCrossModelTurns(t *testing.T) {
	// 1. 验证 isValidThoughtSignature 对伪造 UUID / Base64 UUID 的拦截
	forgedBase64UUID := "ZTI0ODMwYTctNWNkNi00MmZlLTk5OGItZWU1MzllNzJiOWMz" // e24830a7-5cd6-42fe-998b-ee539e72b9c3
	plainUUID := "e24830a7-5cd6-42fe-998b-ee539e72b9c3"
	validGoogleSig := "AY89a1xK6bfL182jT6fI8W1m9y0w=="

	if isValidThoughtSignature(forgedBase64UUID) {
		t.Errorf("expected forged Base64 UUID signature to be rejected")
	}
	if isValidThoughtSignature(plainUUID) {
		t.Errorf("expected plain UUID signature to be rejected")
	}
	if !isValidThoughtSignature(validGoogleSig) {
		t.Errorf("expected valid Google signature to be accepted")
	}

	// 2. 预先在全局工具队列中缓存一条 read_file 的签名，模拟跨轮次缓存污染场景
	mCtx := &mockHttpContext{
		requestId: "req-cross-model-turns",
		labels:    map[string]string{"consumer": "test-cross-model-consumer"},
	}
	cacheThoughtSignatureWithContext(mCtx, "read_file", map[string]interface{}{"path": "/other/file.go"}, validGoogleSig)

	chat, err := NewOpenAIChat("google", "test-key", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	if err != nil {
		t.Fatalf("failed to create OpenAIChat: %v", err)
	}

	// 构造多轮对话：
	// - 历史轮次 (Last user message 之前):
	//   * assistant 调用 toolu_01HistClaude (Claude 历史调用，参数与缓存不同 -> 不应被模糊缓存污染，签名应为空 "")
	//   * assistant 调用 call_hist_forged_ts_<Base64UUID> (伪造签名 -> 应被剥离，历史轮次无精确缓存时签名应为空 "")
	// - 当前轮次 (Last user message 之后):
	//   * Step 1: assistant 调用 call_curr_forged_ts_<Base64UUID> (空参数 "" -> args 序列化必须有 {}, 伪造签名被剥离后使用 skip_thought_signature_validator)
	//   * Step 2: assistant 并行调用两个 Claude toolu_ 工具 (第一个 part 必须为 skip_thought_signature_validator，第二个并行 part 必须为空 "")
	clientReq := openai.ChatCompletionRequest{
		Model: "gemini-3-flash",
		Messages: []openai.ChatCompletionMessage{
			{
				Role:    "user",
				Content: "Previous turn question",
			},
			{
				Role: "assistant",
				ToolCalls: []openai.ToolCall{
					{
						ID:   "toolu_01HistClaude",
						Type: openai.ToolTypeFunction,
						Function: openai.FunctionCall{
							Name:      "read_file",
							Arguments: `{"path":"/hist/claude.go"}`,
						},
					},
					{
						ID:   "call_hist_forged_ts_" + forgedBase64UUID,
						Type: openai.ToolTypeFunction,
						Function: openai.FunctionCall{
							Name:      "list_dir",
							Arguments: `{"path":"/hist"}`,
						},
					},
				},
			},
			{
				Role:       "tool",
				ToolCallID: "toolu_01HistClaude",
				Content:    `{"content":"package main"}`,
			},
			{
				Role:       "tool",
				ToolCallID: "call_hist_forged_ts_" + forgedBase64UUID,
				Content:    `{"files":["a.go"]}`,
			},
			{
				Role:    "user",
				Content: "Current turn question",
			},
			{
				Role: "assistant",
				ToolCalls: []openai.ToolCall{
					{
						ID:   "call_1794367270201202450_ts_" + forgedBase64UUID,
						Type: openai.ToolTypeFunction,
						Function: openai.FunctionCall{
							Name:      "update_todo_list",
							Arguments: `{}`,
						},
					},
				},
			},
			{
				Role:       "tool",
				ToolCallID: "call_1794367270201202450_ts_" + forgedBase64UUID,
				Content:    `{"status":"ok"}`,
			},
			{
				Role: "assistant",
				ToolCalls: []openai.ToolCall{
					{
						ID:   "toolu_01CurrClaude1",
						Type: openai.ToolTypeFunction,
						Function: openai.FunctionCall{
							Name:      "read_file",
							Arguments: `{"path":"/curr/file1.go"}`,
						},
					},
					{
						ID:   "toolu_01CurrClaude2",
						Type: openai.ToolTypeFunction,
						Function: openai.FunctionCall{
							Name:      "read_file",
							Arguments: `{"path":"/curr/file2.go"}`,
						},
					},
				},
			},
			{
				Role:       "tool",
				ToolCallID: "toolu_01CurrClaude1",
				Content:    `{"content":"file1"}`,
			},
			{
				Role:       "tool",
				ToolCallID: "toolu_01CurrClaude2",
				Content:    `{"content":"file2"}`,
			},
		},
	}

	reqBytes, _ := json.Marshal(clientReq)
	mCtx.proxy = &mockRequest{
		header: &mockHeader{},
		body: &mockBody{
			body: reqBytes,
		},
		uri: &mockURI{},
	}
	ai_convert.SetAIModel(mCtx, "gemini-3-flash")

	if err := chat.RequestConvert(mCtx, map[string]interface{}{}); err != nil {
		t.Fatalf("RequestConvert failed: %v", err)
	}

	var geminiReq GeminiRequest
	if err := json.Unmarshal(mCtx.proxy.body.body, &geminiReq); err != nil {
		t.Fatalf("failed to unmarshal GeminiRequest: %v", err)
	}

	// Contents[1] 是历史轮次的 model 消息
	histModel := geminiReq.Contents[1]
	if len(histModel.Parts) != 2 {
		t.Fatalf("expected 2 parts in historical model message, got %d", len(histModel.Parts))
	}
	if histModel.Parts[0].ThoughtSignature != "" {
		t.Errorf("expected empty thoughtSignature for historical toolu_ call, got %q", histModel.Parts[0].ThoughtSignature)
	}
	if histModel.Parts[1].ThoughtSignature != "" {
		t.Errorf("expected forged Base64 UUID signature in historical turn to be stripped to empty, got %q", histModel.Parts[1].ThoughtSignature)
	}

	// Contents[4] 是当前轮次 Step 1 (被剥离伪造签名的调用)
	currStep1 := geminiReq.Contents[4]
	if len(currStep1.Parts) != 1 {
		t.Fatalf("expected 1 part in current turn step 1, got %d", len(currStep1.Parts))
	}
	if currStep1.Parts[0].ThoughtSignature != "skip_thought_signature_validator" {
		t.Errorf("expected 'skip_thought_signature_validator' on current turn step 1 after forged signature stripped, got %q", currStep1.Parts[0].ThoughtSignature)
	}
	if currStep1.Parts[0].FunctionCall == nil || currStep1.Parts[0].FunctionCall.Args == nil {
		t.Errorf("expected non-nil FunctionCall.Args map for empty object arguments")
	}

	// Contents[6] 是当前轮次 Step 2 (并行两个 toolu_ 调用)
	currStep2 := geminiReq.Contents[6]
	if len(currStep2.Parts) != 2 {
		t.Fatalf("expected 2 parts in current turn step 2, got %d", len(currStep2.Parts))
	}
	if currStep2.Parts[0].ThoughtSignature != "skip_thought_signature_validator" {
		t.Errorf("expected 'skip_thought_signature_validator' on first parallel functionCall in current turn, got %q", currStep2.Parts[0].ThoughtSignature)
	}
	if currStep2.Parts[1].ThoughtSignature != "" {
		t.Errorf("expected empty thoughtSignature on second parallel functionCall in current turn, got %q", currStep2.Parts[1].ThoughtSignature)
	}
}

func TestConvertLogFile0379f134(t *testing.T) {
	rawLog, err := os.ReadFile("0379f134-a763-432a-92fb-a639d2ecf217.log")
	if err != nil {
		t.Skipf("log file not found: %v", err)
	}

	var logEntry struct {
		RequestBody string `json:"request_body"`
	}
	if err := json.Unmarshal(rawLog, &logEntry); err != nil {
		t.Fatalf("failed to unmarshal log file: %v", err)
	}

	chat, err := NewOpenAIChat("google", "test-key", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	if err != nil {
		t.Fatalf("failed to create OpenAIChat: %v", err)
	}

	mCtx := &mockHttpContext{
		proxy: &mockRequest{
			header: &mockHeader{},
			body: &mockBody{
				body: []byte(logEntry.RequestBody),
			},
			uri: &mockURI{},
		},
		requestId: "req-log-0379f134",
	}
	ai_convert.SetAIModel(mCtx, "gemini-3-flash")

	if err := chat.RequestConvert(mCtx, map[string]interface{}{}); err != nil {
		t.Fatalf("RequestConvert failed on log request_body: %v", err)
	}

	var geminiReq GeminiRequest
	if err := json.Unmarshal(mCtx.proxy.body.body, &geminiReq); err != nil {
		t.Fatalf("failed to unmarshal converted GeminiRequest: %v", err)
	}

	forgedSig := "ZTI0ODMwYTctNWNkNi00MmZlLTk5OGItZWU1MzllNzJiOWMz"
	for cIdx, content := range geminiReq.Contents {
		for pIdx, part := range content.Parts {
			if part.ThoughtSignature == forgedSig {
				t.Fatalf("found forged UUID Base64 signature at content[%d].parts[%d]", cIdx, pIdx)
			}
			if part.FunctionCall != nil && part.FunctionCall.Args == nil {
				t.Fatalf("found nil FunctionCall.Args at content[%d].parts[%d] (%s)", cIdx, pIdx, part.FunctionCall.Name)
			}
		}
	}
}

func TestRequestConvert_ToolNamePositionalFallbackAndMultiContent(t *testing.T) {
	chat, err := NewOpenAIChat("google", "api-key-xyz", "", ai_convert.ModelTypeOpenAIChat, 5*time.Second)
	if err != nil {
		t.Fatalf("NewOpenAIChat failed: %v", err)
	}

	rawReq := `{
		"model": "gemini-2.5-flash",
		"messages": [
			{"role": "user", "content": "run 3 tools"},
			{"role": "assistant", "tool_calls": [
				{"id": "call_1", "type": "function", "function": {"name": "read", "arguments": "{}"}},
				{"id": "call_2", "type": "function", "function": {"name": "grep", "arguments": "{}"}},
				{"id": "call_3", "type": "function", "function": {"name": "bash", "arguments": "{}"}}
			]},
			{"role": "tool", "name": "   ", "tool_call_id": "mismatched_1", "content": "ok1"},
			{"role": "tool", "content": [{"type": "text", "text": "{\"status\":\"ok2\"}"}]},
			{"role": "tool", "tool_call_id": "call_3", "content": "ok3"}
		]
	}`

	mCtx := &mockHttpContext{
		proxy: &mockRequest{
			header: &mockHeader{},
			body:   &mockBody{body: []byte(rawReq)},
			uri:    &mockURI{},
		},
		requestId: "req-tool-fallback",
	}
	ai_convert.SetAIModel(mCtx, "gemini-2.5-flash")

	if err := chat.RequestConvert(mCtx, map[string]interface{}{}); err != nil {
		t.Fatalf("RequestConvert failed: %v", err)
	}

	var geminiReq GeminiRequest
	if err := json.Unmarshal(mCtx.proxy.body.body, &geminiReq); err != nil {
		t.Fatalf("unmarshal failed: %v", err)
	}
	if len(geminiReq.Contents) != 3 || len(geminiReq.Contents[2].Parts) != 3 {
		t.Fatalf("expected 3 contents and 3 merged functionResponse parts, got %+v", geminiReq.Contents)
	}
	parts := geminiReq.Contents[2].Parts
	if parts[0].FunctionResponse == nil || parts[0].FunctionResponse.Name != "read" {
		t.Errorf("expected part 0 name 'read', got %+v", parts[0].FunctionResponse)
	}
	if parts[1].FunctionResponse == nil || parts[1].FunctionResponse.Name != "grep" || parts[1].FunctionResponse.Response["status"] != "ok2" {
		t.Errorf("expected part 1 name 'grep' with status 'ok2', got %+v", parts[1].FunctionResponse)
	}
	if parts[2].FunctionResponse == nil || parts[2].FunctionResponse.Name != "bash" {
		t.Errorf("expected part 2 name 'bash', got %+v", parts[2].FunctionResponse)
	}
}

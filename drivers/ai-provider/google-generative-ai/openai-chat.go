package google

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"path"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	context_label2 "github.com/eolinker/apinto/common/context-label"

	ai_convert "github.com/eolinker/apinto/ai-convert"
	"github.com/eolinker/eosc"
	"github.com/eolinker/eosc/eocontext"
	http_service "github.com/eolinker/eosc/eocontext/http-context"
	"github.com/eolinker/eosc/log"
	lru "github.com/hashicorp/golang-lru"
	"github.com/sashabaranov/go-openai"
)

func init() {
	driverCreate.Set(ai_convert.ModelTypeOpenAIChat, func(mt ai_convert.ModelType, c *Config) (ai_convert.IConverterDriver, error) {
		return NewOpenAIChat(provider, c.APIKey, c.BaseUrl, mt, 10*time.Minute)
	})
}

// thoughtSignatureCache stores Gemini thought signatures keyed by function
// name + canonical arguments. Some OpenAI-compatible clients drop the signature
// on round-trip (neither extra_content nor the _ts_ ID survive), which triggers
// a 400 from Gemini 3 on multi-turn function calling. The gateway caches the
// signature from the response and re-injects it when the same function call is
// sent back, so we don't depend on the client echoing it.
var (
	thoughtSignatureCache *lru.Cache
	sigFallbackMu         sync.RWMutex
	toolSignaturesQueue   map[string][]string
)

func init() {
	thoughtSignatureCache, _ = lru.New(8192)
	toolSignaturesQueue = make(map[string][]string)
}

func formatToolCallID(signature string) string {
	id := "call_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if signature != "" {
		id += "_ts_" + signature
	}
	return id
}

func getSessionOrConsumerKey(ctx http_service.IHttpContext) (key string) {
	if ctx == nil {
		return ""
	}
	defer func() {
		if r := recover(); r != nil {
			if reqID := ctx.RequestId(); reqID != "" {
				key = "r:" + reqID
			}
		}
	}()
	if consumer := ctx.GetLabel("consumer"); consumer != "" {
		return "c:" + consumer
	}
	if req := ctx.Request(); req != nil && req.Header() != nil {
		header := req.Header()
		if sess := header.GetHeader("x-session-id"); sess != "" {
			return "s:" + sess
		}
		if sess := header.GetHeader("session-id"); sess != "" {
			return "s:" + sess
		}
		if sess := header.GetHeader("session_id"); sess != "" {
			return "s:" + sess
		}
		if auth := header.GetHeader("Authorization"); auth != "" {
			h := sha256.Sum256([]byte(auth))
			return "a:" + hex.EncodeToString(h[:8])
		}
	}
	if reqID := ctx.RequestId(); reqID != "" {
		return "r:" + reqID
	}
	return ""
}

// thoughtSignatureKey builds a stable cache key from a function name and its
// arguments. Arguments are serialized canonically (sorted keys) so the request
// side (parsed from the client's raw arguments string) and the response side
// (parsed from Gemini's args map) produce the same key.
func thoughtSignatureKey(name string, args map[string]interface{}) string {
	canonical := canonicalJSON(args)
	sum := sha256.Sum256([]byte(name + "|" + canonical))
	return hex.EncodeToString(sum[:])
}

// canonicalJSON serializes a value with map keys sorted recursively.
func canonicalJSON(v interface{}) string {
	var b strings.Builder
	writeCanonical(&b, v)
	return b.String()
}

func writeCanonical(b *strings.Builder, v interface{}) {
	switch val := v.(type) {
	case map[string]interface{}:
		keys := make([]string, 0, len(val))
		for k := range val {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		b.WriteByte('{')
		for i, k := range keys {
			if i > 0 {
				b.WriteByte(',')
			}
			kb, _ := json.Marshal(k)
			b.Write(kb)
			b.WriteByte(':')
			writeCanonical(b, val[k])
		}
		b.WriteByte('}')
	case []interface{}:
		b.WriteByte('[')
		for i, item := range val {
			if i > 0 {
				b.WriteByte(',')
			}
			writeCanonical(b, item)
		}
		b.WriteByte(']')
	default:
		vb, _ := json.Marshal(val)
		b.Write(vb)
	}
}

// isUUIDString checks whether s matches the standard 36-char UUID format (8-4-4-4-12 hex).
func isUUIDString(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
				return false
			}
		}
	}
	return true
}

// isValidThoughtSignature validates a candidate thoughtSignature string and rejects
// forged signatures (such as plain UUIDs or Base64-encoded UUIDs injected by
// third-party relays into _ts_) that cause Google Gemini API to return 400 INVALID_ARGUMENT.
func isValidThoughtSignature(sig string) bool {
	sig = strings.TrimSpace(sig)
	if sig == "" {
		return false
	}
	if isUUIDString(sig) {
		return false
	}
	if decoded, err := base64.StdEncoding.DecodeString(sig); err == nil {
		if isUUIDString(string(decoded)) {
			return false
		}
	} else if decoded, err := base64.RawStdEncoding.DecodeString(sig); err == nil {
		if isUUIDString(string(decoded)) {
			return false
		}
	}
	return true
}

// cacheThoughtSignature stores a signature for a function call.
func cacheThoughtSignature(name string, args map[string]interface{}, signature string) {
	cacheThoughtSignatureWithContext(nil, name, args, signature)
}

func cacheThoughtSignatureWithContext(ctx http_service.IHttpContext, name string, args map[string]interface{}, signature string) {
	if !isValidThoughtSignature(signature) || thoughtSignatureCache == nil {
		return
	}
	// 1. 严格参数 JSON Hash 缓存
	thoughtSignatureCache.Add(thoughtSignatureKey(name, args), signature)

	// 2. 按工具名缓存最近签名
	if name != "" {
		thoughtSignatureCache.Add("tool:"+name, signature)
	}

	// 3. 按会话/消费者/请求缓存
	if sessKey := getSessionOrConsumerKey(ctx); sessKey != "" {
		thoughtSignatureCache.Add("sess:"+sessKey, signature)
		if name != "" {
			thoughtSignatureCache.Add("sess_tool:"+sessKey+":"+name, signature)
		}
	}

	// 4. 更新内存中的工具回退队列
	if name != "" {
		sigFallbackMu.Lock()
		q := toolSignaturesQueue[name]
		if len(q) == 0 || q[len(q)-1] != signature {
			if len(q) >= 16 {
				q = q[1:]
			}
			toolSignaturesQueue[name] = append(q, signature)
		}
		sigFallbackMu.Unlock()
	}
}

// lookupExactCachedThoughtSignature retrieves a cached signature only when the
// function name and canonical JSON arguments match exactly.
func lookupExactCachedThoughtSignature(name string, args map[string]interface{}) string {
	if thoughtSignatureCache == nil {
		return ""
	}
	if v, ok := thoughtSignatureCache.Get(thoughtSignatureKey(name, args)); ok {
		if s, ok := v.(string); ok && isValidThoughtSignature(s) {
			return s
		}
	}
	return ""
}

// lookupCachedThoughtSignature retrieves a cached signature for a function call.
func lookupCachedThoughtSignature(name string, args map[string]interface{}) string {
	return lookupCachedThoughtSignatureWithContext(nil, name, args)
}

func lookupCachedThoughtSignatureWithContext(ctx http_service.IHttpContext, name string, args map[string]interface{}) string {
	if thoughtSignatureCache == nil {
		return ""
	}

	// 1. 优先精确匹配：工具名 + canonical JSON 参数
	if v, ok := thoughtSignatureCache.Get(thoughtSignatureKey(name, args)); ok {
		if s, ok := v.(string); ok && s != "" {
			return s
		}
	}

	sessKey := getSessionOrConsumerKey(ctx)
	if sessKey != "" {
		// 2. 匹配该会话/消费者的指定工具名签名
		if name != "" {
			if v, ok := thoughtSignatureCache.Get("sess_tool:" + sessKey + ":" + name); ok {
				if s, ok := v.(string); ok && s != "" {
					return s
				}
			}
		}
		// 3. 匹配该会话/消费者最近一次发出的任何签名
		if v, ok := thoughtSignatureCache.Get("sess:" + sessKey); ok {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
	}

	// 4. 回退按工具名查找最近的签名（优先查 LRU，再查 toolSignaturesQueue）
	if name != "" {
		if v, ok := thoughtSignatureCache.Get("tool:" + name); ok {
			if s, ok := v.(string); ok && s != "" {
				return s
			}
		}
		sigFallbackMu.RLock()
		if q, ok := toolSignaturesQueue[name]; ok && len(q) > 0 {
			sig := q[len(q)-1]
			sigFallbackMu.RUnlock()
			return sig
		}
		sigFallbackMu.RUnlock()
	}

	return ""
}

// labelStreamRemain holds the incomplete tail of the previous stream chunk.
const (
	labelStreamRemain      = "google_stream_remain"
	labelStreamHasToolCall = "google_stream_has_tool_call"
)

type openAIStreamState struct {
	buffer               []byte
	lastThoughtSignature string
	hasToolCall          bool
	candidateToolCallIdx map[int]int
}

const openAIStreamStateKey = "google_openai_stream_state"

func getOpenAIStreamState(ctx http_service.IHttpContext) *openAIStreamState {
	if val := ctx.Value(openAIStreamStateKey); val != nil {
		if state, ok := val.(*openAIStreamState); ok {
			return state
		}
	}
	state := &openAIStreamState{
		candidateToolCallIdx: make(map[int]int),
	}
	ctx.WithValue(openAIStreamStateKey, state)
	return state
}

func NewOpenAIChat(provider string, apikey string, baseUrl string, modelType ai_convert.ModelType, timeout time.Duration) (ai_convert.IConverterDriver, error) {
	c := &OpenAIChat{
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

type OpenAIChat struct {
	apikey         string
	provider       string
	path           string
	checkErr       ai_convert.CheckError
	errorCallback  func(ctx http_service.IHttpContext, body []byte)
	balanceHandler eocontext.BalanceHandler
	modelType      ai_convert.ModelType
}

func (o *OpenAIChat) Provider() string {
	return o.provider
}

func (o *OpenAIChat) ModelType() ai_convert.ModelType {
	return o.modelType
}

// Gemini API Request and Response structures
type GeminiRequest struct {
	Contents          []GeminiContent         `json:"contents"`
	SystemInstruction *GeminiContent          `json:"systemInstruction,omitempty"`
	Tools             []GeminiTool            `json:"tools,omitempty"`
	ToolConfig        *GeminiToolConfig       `json:"toolConfig,omitempty"`
	GenerationConfig  *GeminiGenerationConfig `json:"generationConfig,omitempty"`
}

type GeminiContent struct {
	Role  string       `json:"role,omitempty"` // "user" or "model"
	Parts []GeminiPart `json:"parts"`
}

type GeminiPart struct {
	Text             string                  `json:"text,omitempty"`
	FunctionCall     *GeminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *GeminiFunctionResponse `json:"functionResponse,omitempty"`
	InlineData       *GeminiInlineData       `json:"inlineData,omitempty"`
	FileData         *GeminiFileData         `json:"fileData,omitempty"`
	ThoughtSignature string                  `json:"thoughtSignature,omitempty"`
}

type GeminiInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type GeminiFileData struct {
	MimeType string `json:"mimeType,omitempty"`
	FileURI  string `json:"fileUri"`
}

type GeminiFunctionCall struct {
	Name string                 `json:"name"`
	Args map[string]interface{} `json:"args"`
}

type GeminiFunctionResponse struct {
	Name     string                 `json:"name"`
	Response map[string]interface{} `json:"response"`
}

type GeminiTool struct {
	FunctionDeclarations []GeminiFunctionDeclaration `json:"functionDeclarations,omitempty"`
}

type GeminiFunctionDeclaration struct {
	Name        string                 `json:"name"`
	Description string                 `json:"description,omitempty"`
	Parameters  map[string]interface{} `json:"parameters,omitempty"`
}

type GeminiToolConfig struct {
	FunctionCallingConfig *GeminiFunctionCallingConfig `json:"functionCallingConfig,omitempty"`
}

type GeminiFunctionCallingConfig struct {
	Mode                 string   `json:"mode,omitempty"` // "AUTO", "ANY", "NONE"
	AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
}

type GeminiGenerationConfig struct {
	Temperature      *float32               `json:"temperature,omitempty"`
	TopP             *float32               `json:"topP,omitempty"`
	TopK             *int                   `json:"topK,omitempty"`
	MaxOutputTokens  *int                   `json:"maxOutputTokens,omitempty"`
	CandidateCount   *int                   `json:"candidateCount,omitempty"`
	StopSequences    []string               `json:"stopSequences,omitempty"`
	ResponseMimeType string                 `json:"responseMimeType,omitempty"`
	ResponseSchema   map[string]interface{} `json:"responseSchema,omitempty"`
	FrequencyPenalty *float32               `json:"frequencyPenalty,omitempty"`
	PresencePenalty  *float32               `json:"presencePenalty,omitempty"`
	Seed             *int                   `json:"seed,omitempty"`
}

type GeminiResponse struct {
	Candidates    []GeminiCandidate    `json:"candidates"`
	UsageMetadata *GeminiUsageMetadata `json:"usageMetadata,omitempty"`
}

type GeminiCandidate struct {
	Content      GeminiContent `json:"content"`
	FinishReason string        `json:"finishReason"`
	Index        int           `json:"index"`
}

type GeminiUsageMetadata struct {
	PromptTokenCount     int `json:"promptTokenCount"`
	CandidatesTokenCount int `json:"candidatesTokenCount"`
	ThoughtsTokenCount   int `json:"thoughtsTokenCount"`
	TotalTokenCount      int `json:"totalTokenCount"`
}

// resolveJSONPointer resolves a JSON pointer string like "#/$defs/xxx" or "#/definitions/xxx"
// against the root schema map.
func resolveJSONPointer(root interface{}, ref string) interface{} {
	if ref == "#" || ref == "" {
		return root
	}
	ref = strings.TrimPrefix(ref, "#")
	if strings.HasPrefix(ref, "/") {
		ref = ref[1:]
	} else {
		// If ref does not start with "/", check if it directly matches a definition in $defs or definitions
		if rootMap, ok := root.(map[string]interface{}); ok {
			for _, defKey := range []string{"$defs", "definitions"} {
				if defs, ok := rootMap[defKey].(map[string]interface{}); ok {
					if val, ok := defs[ref]; ok {
						return val
					}
				}
			}
		}
	}
	tokens := strings.Split(ref, "/")
	curr := root
	for _, token := range tokens {
		token = strings.ReplaceAll(token, "~1", "/")
		token = strings.ReplaceAll(token, "~0", "~")

		switch c := curr.(type) {
		case map[string]interface{}:
			val, ok := c[token]
			if !ok {
				return nil
			}
			curr = val
		default:
			return nil
		}
	}
	return curr
}

func deepCopyMap(src map[string]interface{}) map[string]interface{} {
	if src == nil {
		return nil
	}
	out := make(map[string]interface{}, len(src))
	for k, v := range src {
		out[k] = deepCopyValue(v)
	}
	return out
}

func deepCopyValue(v interface{}) interface{} {
	switch val := v.(type) {
	case map[string]interface{}:
		return deepCopyMap(val)
	case []interface{}:
		out := make([]interface{}, len(val))
		for i, item := range val {
			out[i] = deepCopyValue(item)
		}
		return out
	default:
		return val
	}
}

// dereferenceSchema recursively inlines $ref pointers found in the schema using definitions from the root.
func dereferenceSchema(curr interface{}, root interface{}, visited map[string]bool) {
	if visited == nil {
		visited = make(map[string]bool)
	}

	switch node := curr.(type) {
	case map[string]interface{}:
		if refVal, ok := node["$ref"].(string); ok && refVal != "" {
			if visited[refVal] {
				// Circular reference detected, remove $ref to avoid infinite recursion
				delete(node, "$ref")
				if _, hasType := node["type"]; !hasType {
					node["type"] = "object"
				}
				return
			}

			target := resolveJSONPointer(root, refVal)
			if targetMap, ok := target.(map[string]interface{}); ok {
				targetCopy := deepCopyMap(targetMap)
				newVisited := make(map[string]bool, len(visited)+1)
				for k, v := range visited {
					newVisited[k] = v
				}
				newVisited[refVal] = true

				dereferenceSchema(targetCopy, root, newVisited)

				delete(node, "$ref")
				for k, v := range targetCopy {
					if _, exists := node[k]; !exists {
						node[k] = v
					}
				}
			} else {
				// Cannot resolve reference, remove $ref to avoid sending unsupported field to Gemini
				delete(node, "$ref")
			}
		}

		for _, v := range node {
			dereferenceSchema(v, root, visited)
		}

	case []interface{}:
		for _, item := range node {
			dereferenceSchema(item, root, visited)
		}
	}
}

// mergeSchemaProperties merges source properties into target properties map
func mergeSchemaProperties(target, source map[string]interface{}) {
	for k, v := range source {
		existing, exists := target[k]
		if !exists {
			if vMap, ok := v.(map[string]interface{}); ok {
				target[k] = deepCopyMap(vMap)
			} else {
				target[k] = v
			}
			continue
		}

		existingMap, ok1 := existing.(map[string]interface{})
		newMap, ok2 := v.(map[string]interface{})
		if ok1 && ok2 {
			// Merge enum if both have enum
			existingEnum, hasExistingEnum := existingMap["enum"].([]interface{})
			newEnum, hasNewEnum := newMap["enum"].([]interface{})
			if hasExistingEnum && hasNewEnum {
				enumSet := make(map[string]bool)
				var combinedEnum []interface{}
				for _, item := range existingEnum {
					s := fmt.Sprintf("%v", item)
					if !enumSet[s] {
						enumSet[s] = true
						combinedEnum = append(combinedEnum, item)
					}
				}
				for _, item := range newEnum {
					s := fmt.Sprintf("%v", item)
					if !enumSet[s] {
						enumSet[s] = true
						combinedEnum = append(combinedEnum, item)
					}
				}
				existingMap["enum"] = combinedEnum
			} else if !hasExistingEnum && hasNewEnum {
				delete(existingMap, "enum")
			}

			// Preserve / merge description
			if desc, ok := existingMap["description"].(string); !ok || desc == "" {
				if newDesc, ok := newMap["description"].(string); ok && newDesc != "" {
					existingMap["description"] = newDesc
				}
			}

			// Merge nullable
			if n, ok := newMap["nullable"].(bool); ok && n {
				existingMap["nullable"] = true
			}
		}
	}
}

// flattenAndMergeTopLevelUnion flattens and merges top-level oneOf/anyOf schemas into a single OBJECT schema.
// Google Gemini requires functionDeclaration parameters to be of type OBJECT and rejects schemas with top-level anyOf/oneOf.
func flattenAndMergeTopLevelUnion(schema map[string]interface{}) {
	hasUnion := false
	if _, ok := schema["oneOf"]; ok {
		hasUnion = true
	} else if _, ok := schema["anyOf"]; ok {
		hasUnion = true
	}
	if !hasUnion {
		return
	}

	mergedProps := make(map[string]interface{})
	if existingProps, ok := schema["properties"].(map[string]interface{}); ok {
		mergeSchemaProperties(mergedProps, existingProps)
	}

	var branches []map[string]interface{}
	var collect func(node interface{})
	collect = func(node interface{}) {
		m, ok := node.(map[string]interface{})
		if !ok {
			return
		}

		if props, ok := m["properties"].(map[string]interface{}); ok && len(props) > 0 {
			mergeSchemaProperties(mergedProps, props)
		}

		hasSubUnion := false
		if oneOfList, ok := m["oneOf"].([]interface{}); ok && len(oneOfList) > 0 {
			hasSubUnion = true
			for _, sub := range oneOfList {
				collect(sub)
			}
		}
		if anyOfList, ok := m["anyOf"].([]interface{}); ok && len(anyOfList) > 0 {
			hasSubUnion = true
			for _, sub := range anyOfList {
				collect(sub)
			}
		}

		if !hasSubUnion {
			branches = append(branches, m)
		}
	}

	if oneOfList, ok := schema["oneOf"].([]interface{}); ok {
		for _, sub := range oneOfList {
			collect(sub)
		}
	}
	if anyOfList, ok := schema["anyOf"].([]interface{}); ok {
		for _, sub := range anyOfList {
			collect(sub)
		}
	}

	delete(schema, "oneOf")
	delete(schema, "anyOf")

	// Calculate common required fields across all leaf branches
	var commonRequired []interface{}
	if len(branches) > 0 {
		var branchRequiredSets []map[string]bool
		for _, b := range branches {
			bReqList, _ := b["required"].([]interface{})
			bReqSet := make(map[string]bool)
			for _, r := range bReqList {
				if rStr, ok := r.(string); ok {
					bReqSet[rStr] = true
				}
			}
			branchRequiredSets = append(branchRequiredSets, bReqSet)
		}

		b0ReqList, _ := branches[0]["required"].([]interface{})
		for _, r := range b0ReqList {
			candidate, ok := r.(string)
			if !ok {
				continue
			}
			inAll := true
			for _, otherSet := range branchRequiredSets[1:] {
				if !otherSet[candidate] {
					inAll = false
					break
				}
			}
			if inAll {
				if _, ok := mergedProps[candidate]; ok {
					commonRequired = append(commonRequired, candidate)
				}
			}
		}
	}

	// Keep any top-level required fields that exist in mergedProps
	if topReq, ok := schema["required"].([]interface{}); ok {
		for _, r := range topReq {
			if rStr, ok := r.(string); ok {
				if _, exists := mergedProps[rStr]; exists {
					already := false
					for _, cr := range commonRequired {
						if cr == rStr {
							already = true
							break
						}
					}
					if !already {
						commonRequired = append(commonRequired, rStr)
					}
				}
			}
		}
	}

	schema["type"] = "OBJECT"
	schema["properties"] = mergedProps

	if len(commonRequired) > 0 {
		schema["required"] = commonRequired
	} else {
		delete(schema, "required")
	}
}

// convertSchemaToGemini recursively changes lowercase parameter types (like "string", "object") to Gemini uppercase (like "STRING", "OBJECT"),
// inlines $ref schemas, normalizes multi-types / nullables (like ["number", "null"]), normalizes enums, and removes JSON Schema fields not supported by Gemini.
func convertSchemaToGemini(schema map[string]interface{}) {
	if schema == nil {
		return
	}

	// 0. Dereference any $ref references before definitions are stripped
	dereferenceSchema(schema, schema, nil)

	// 0.1 Flatten and merge top-level union schemas (oneOf / anyOf) into a single OBJECT schema,
	// because Gemini functionDeclaration parameters must be of type OBJECT and cannot have top-level anyOf/oneOf.
	flattenAndMergeTopLevelUnion(schema)

	convertSchemaInternal(schema)

	// Ensure top-level schema is always type OBJECT and has properties
	schema["type"] = "OBJECT"
	if _, ok := schema["properties"].(map[string]interface{}); !ok {
		schema["properties"] = make(map[string]interface{})
	}
	delete(schema, "anyOf")
	delete(schema, "oneOf")
}

func convertSchemaInternal(schema map[string]interface{}) {
	if schema == nil {
		return
	}

	// 1. Remove unsupported JSON Schema keywords for Gemini
	unsupportedKeys := []string{
		"$schema", "$id", "$comment", "$defs", "definitions", "$ref",
		"title",
		"additionalProperties", "patternProperties", "propertyNames",
		"dependencies", "dependentRequired", "dependentSchemas",
		"minProperties", "maxProperties", "unevaluatedProperties",
		"exclusiveMinimum", "exclusiveMaximum", "minimum", "maximum", "multipleOf",
		"minLength", "maxLength", "pattern",
		"uniqueItems", "minContains", "maxContains", "contains", "unevaluatedItems",
		"const", "not",
	}
	for _, key := range unsupportedKeys {
		delete(schema, key)
	}

	// Convert oneOf to anyOf since Gemini only supports anyOf
	if oneOf, ok := schema["oneOf"]; ok {
		if _, hasAnyOf := schema["anyOf"]; !hasAnyOf {
			schema["anyOf"] = oneOf
		}
		delete(schema, "oneOf")
	}

	// 2. Handle type field (can be string or array of strings, e.g. ["number", "null"])
	switch t := schema["type"].(type) {
	case string:
		if strings.EqualFold(t, "null") {
			schema["nullable"] = true
			delete(schema, "type")
		} else {
			schema["type"] = strings.ToUpper(t)
		}
	case []interface{}:
		hasNull := false
		var nonNullTypes []string
		for _, item := range t {
			if str, ok := item.(string); ok {
				if strings.EqualFold(str, "null") {
					hasNull = true
				} else {
					nonNullTypes = append(nonNullTypes, str)
				}
			}
		}
		if hasNull {
			schema["nullable"] = true
		}
		if len(nonNullTypes) == 1 {
			schema["type"] = strings.ToUpper(nonNullTypes[0])
		} else if len(nonNullTypes) > 1 {
			delete(schema, "type")
			var anyOfList []interface{}
			for _, tp := range nonNullTypes {
				anyOfList = append(anyOfList, map[string]interface{}{
					"type": strings.ToUpper(tp),
				})
			}
			if existingAnyOf, ok := schema["anyOf"].([]interface{}); ok {
				schema["anyOf"] = append(existingAnyOf, anyOfList...)
			} else {
				schema["anyOf"] = anyOfList
			}
		} else {
			delete(schema, "type")
		}
	}

	// 3. Handle enum normalization for Gemini
	if enumRaw, ok := schema["enum"]; ok {
		currentType, _ := schema["type"].(string)
		currentTypeUpper := strings.ToUpper(currentType)

		// Gemini only supports enum for STRING type.
		// If type is explicitly non-STRING (e.g. BOOLEAN, INTEGER, NUMBER, OBJECT, ARRAY), remove enum.
		if currentTypeUpper != "" && currentTypeUpper != "STRING" {
			delete(schema, "enum")
		} else {
			if enumArr, ok := enumRaw.([]interface{}); ok {
				var stringEnums []interface{}
				for _, item := range enumArr {
					if item != nil {
						stringEnums = append(stringEnums, fmt.Sprintf("%v", item))
					}
				}
				if len(stringEnums) > 0 {
					schema["enum"] = stringEnums
					if currentTypeUpper == "" {
						schema["type"] = "STRING"
					}
				} else {
					delete(schema, "enum")
				}
			} else {
				delete(schema, "enum")
			}
		}
	}

	// 4. Recurse into properties
	if props, ok := schema["properties"].(map[string]interface{}); ok {
		for _, prop := range props {
			if propMap, ok := prop.(map[string]interface{}); ok {
				convertSchemaInternal(propMap)
			}
		}
	}

	// 5. Recurse into items
	if items, ok := schema["items"].(map[string]interface{}); ok {
		convertSchemaInternal(items)
	} else if itemsArr, ok := schema["items"].([]interface{}); ok {
		for _, item := range itemsArr {
			if itemMap, ok := item.(map[string]interface{}); ok {
				convertSchemaInternal(itemMap)
			}
		}
	}

	// 6. Recurse into anyOf and clean null branches
	if arr, ok := schema["anyOf"].([]interface{}); ok {
		var newArr []interface{}
		for _, elem := range arr {
			if elemMap, ok := elem.(map[string]interface{}); ok {
				convertSchemaInternal(elemMap)
				// If the branch is just a null type, hoist nullable=true and filter it out
				t, hasType := elemMap["type"].(string)
				isPureNull := (hasType && strings.EqualFold(t, "null")) || (!hasType && len(elemMap) == 0) || (elemMap["nullable"] == true && len(elemMap) == 1)
				if isPureNull {
					schema["nullable"] = true
					continue
				}
				newArr = append(newArr, elemMap)
			} else {
				newArr = append(newArr, elem)
			}
		}
		if len(newArr) == 0 {
			delete(schema, "anyOf")
		} else {
			schema["anyOf"] = newArr
		}
	}

	// Handle allOf by merging its properties and required into schema, as Gemini does not support allOf
	if allOf, ok := schema["allOf"].([]interface{}); ok {
		delete(schema, "allOf")
		for _, elem := range allOf {
			if elemMap, ok := elem.(map[string]interface{}); ok {
				convertSchemaInternal(elemMap)
				if p, ok := elemMap["properties"].(map[string]interface{}); ok {
					if existingP, ok := schema["properties"].(map[string]interface{}); ok {
						for pk, pv := range p {
							if _, exists := existingP[pk]; !exists {
								existingP[pk] = pv
							}
						}
					} else {
						schema["properties"] = p
					}
				}
				if r, ok := elemMap["required"].([]interface{}); ok {
					if existingR, ok := schema["required"].([]interface{}); ok {
						schema["required"] = append(existingR, r...)
					} else {
						schema["required"] = r
					}
				}
			}
		}
	}

	// 7. Sanitize anyOf for Gemini / Vertex AI constraint:
	// "When using any_of, it must be the only field set."
	//
	// Case A: While anyOf has exactly 1 element, unwrap it into the schema.
	// This collapses shapes like anyOf: [{"type": "STRING"}] + nullable: true into a clean single schema.
	for {
		anyOfArr, ok := schema["anyOf"].([]interface{})
		if !ok || len(anyOfArr) != 1 {
			break
		}
		single, ok := anyOfArr[0].(map[string]interface{})
		if !ok {
			break
		}
		delete(schema, "anyOf")
		for k, v := range single {
			if k == "description" {
				if _, has := schema["description"]; has {
					continue
				}
			}
			if k == "nullable" {
				if n, ok := schema["nullable"].(bool); ok && n {
					continue
				}
			}
			schema[k] = v
		}
		if t, ok := schema["type"].(string); ok && t != "OBJECT" {
			delete(schema, "properties")
			delete(schema, "required")
		}
	}

	// Case B: If anyOf has > 1 elements, it is a multi-branch union.
	// Gemini requires: "When using any_of, it must be the only field set."
	// Therefore, propagate metadata (description, nullable) to branches if missing,
	// and delete all other sibling keys on this node so anyOf is the only field.
	if anyOfArr, ok := schema["anyOf"].([]interface{}); ok && len(anyOfArr) > 1 {
		if desc, ok := schema["description"].(string); ok && desc != "" {
			for _, item := range anyOfArr {
				if itemMap, ok := item.(map[string]interface{}); ok {
					if _, hasDesc := itemMap["description"]; !hasDesc {
						itemMap["description"] = desc
					}
				}
			}
		}
		if nullable, ok := schema["nullable"].(bool); ok && nullable {
			for _, item := range anyOfArr {
				if itemMap, ok := item.(map[string]interface{}); ok {
					if _, hasNullable := itemMap["nullable"]; !hasNullable {
						itemMap["nullable"] = true
					}
				}
			}
		}
		for k := range schema {
			if k != "anyOf" {
				delete(schema, k)
			}
		}
	}
}

// sanitizeFunctionResponse recursively walks a function-response object and removes
// any key whose name starts with "$" (e.g. "$ref", "$schema"). Gemini treats these
// as JSON Schema references inside functionResponse.response and tries to resolve
// them against parts carrying a matching display_name. When no such part exists
// (the common case for tool results that happen to contain "$ref"), the API
// rejects the request with a 400. Stripping these keys (or converting the whole
// sub-object to its JSON string when it only contains $-keys) keeps the response
// shape intact for the model while avoiding the reference-resolution path.
func sanitizeFunctionResponse(v interface{}) interface{} {
	switch val := v.(type) {
	case map[string]interface{}:
		// Check if every key in this map starts with "$". If so, this entire
		// object is a schema fragment (like {"$ref": "#/foo"}) and the safest
		// representation is its JSON string, which Gemini will treat as plain
		// text rather than trying to resolve references.
		allDollar := len(val) > 0
		hasDollar := false
		for k := range val {
			if !strings.HasPrefix(k, "$") {
				allDollar = false
			} else {
				hasDollar = true
			}
		}
		if allDollar {
			b, _ := json.Marshal(val)
			return string(b)
		}
		result := make(map[string]interface{}, len(val))
		for k, sub := range val {
			if strings.HasPrefix(k, "$") {
				// Drop $-prefixed keys entirely; they are schema metadata that
				// Gemini cannot resolve inside a function response.
				continue
			}
			result[k] = sanitizeFunctionResponse(sub)
		}
		// If sanitization left us with nothing (e.g. input was {"$ref": "..."}),
		// fall back to the original JSON string so the model still sees the data.
		if len(result) == 0 && hasDollar {
			b, _ := json.Marshal(val)
			return string(b)
		}
		return result
	case []interface{}:
		for i, item := range val {
			val[i] = sanitizeFunctionResponse(item)
		}
		return val
	default:
		return v
	}
}

// extractExtraContentSignatures parses the raw request body and extracts thought
// signatures carried by the client via tool_calls[].extra_content.google.thought_signature.
// It returns a map: message index -> (tool_call index -> signature).
func extractExtraContentSignatures(body []byte) map[int]map[int]string {
	var raw struct {
		Messages []struct {
			ToolCalls []struct {
				ExtraContent *struct {
					Google *struct {
						ThoughtSignature string `json:"thought_signature"`
					} `json:"google"`
				} `json:"extra_content"`
			} `json:"tool_calls"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil
	}
	result := make(map[int]map[int]string)
	for msgIdx, msg := range raw.Messages {
		for tcIdx, tc := range msg.ToolCalls {
			if tc.ExtraContent != nil && tc.ExtraContent.Google != nil && tc.ExtraContent.Google.ThoughtSignature != "" {
				if result[msgIdx] == nil {
					result[msgIdx] = make(map[int]string)
				}
				result[msgIdx][tcIdx] = tc.ExtraContent.Google.ThoughtSignature
			}
		}
	}
	return result
}

// lookupExtraSignature returns the signature for the given message/tool_call position, if any.
func lookupExtraSignature(sigs map[int]map[int]string, msgIdx, tcIdx int) string {
	if sigs == nil {
		return ""
	}
	if m, ok := sigs[msgIdx]; ok {
		return m[tcIdx]
	}
	return ""
}

// cleanMediaURL trims surrounding whitespace and backticks from a media URL.
func cleanMediaURL(u string) string {
	return strings.Trim(u, " \t\n\r`")
}

// mimeTypeByExt maps lowercase file extensions to their corresponding MIME types.
var mimeTypeByExt = map[string]string{
	// Image formats
	".png":  "image/png",
	".gif":  "image/gif",
	".webp": "image/webp",
	".jpg":  "image/jpeg",
	".jpeg": "image/jpeg",
	".jpe":  "image/jpeg",
	".jfif": "image/jpeg",
	".heic": "image/heic",
	".heif": "image/heif",
	".bmp":  "image/bmp",
	".svg":  "image/svg+xml",
	".ico":  "image/x-icon",
	".tif":  "image/tiff",
	".tiff": "image/tiff",
	".avif": "image/avif",

	// Video formats
	".mp4":    "video/mp4",
	".m4v":    "video/mp4",
	".mp4v":   "video/mp4",
	".mpg4":   "video/mp4",
	".mpeg":   "video/mpeg",
	".mpg":    "video/mpeg",
	".mpe":    "video/mpeg",
	".m1v":    "video/mpeg",
	".m2v":    "video/mpeg",
	".mp2v":   "video/mpeg",
	".mpv2":   "video/mpeg",
	".mpegps": "video/mpeg",
	".vob":    "video/mpeg",
	".mov":    "video/mov",
	".qt":     "video/mov",
	".avi":    "video/avi",
	".flv":    "video/x-flv",
	".f4v":    "video/x-flv",
	".webm":   "video/webm",
	".wmv":    "video/wmv",
	".asf":    "video/wmv",
	".3gp":    "video/3gpp",
	".3gpp":   "video/3gpp",
	".3g2":    "video/3gpp2",
	".3gp2":   "video/3gpp2",
	".mkv":    "video/x-matroska",
	".mk3d":   "video/x-matroska",
	".mks":    "video/x-matroska",
	".ts":     "video/mp2t",
	".mts":    "video/mp2t",
	".m2ts":   "video/mp2t",
	".ogv":    "video/ogg",
	".ogm":    "video/ogg",
	".rm":     "application/vnd.rn-realmedia",
	".rmvb":   "application/vnd.rn-realmedia-vbr",
	".m3u8":   "application/x-mpegURL",

	// Audio formats
	".wav":  "audio/wav",
	".mp3":  "audio/mp3",
	".aac":  "audio/aac",
	".ogg":  "audio/ogg",
	".oga":  "audio/ogg",
	".opus": "audio/ogg",
	".flac": "audio/flac",
	".m4a":  "audio/mp4",
	".mp4a": "audio/mp4",
	".wma":  "audio/x-ms-wma",
	".amr":  "audio/amr",
	".aiff": "audio/aiff",
	".aif":  "audio/aiff",

	// Document formats
	".pdf": "application/pdf",
}

// mimeTypeFromURL infers the media MIME type from the URL extension, query parameters, or host.
// Returns empty string when unknown, letting Gemini infer it.
func mimeTypeFromURL(u string) string {
	cleaned := cleanMediaURL(u)
	lower := strings.ToLower(cleaned)
	if strings.Contains(lower, "youtube.com/watch") || strings.Contains(lower, "youtu.be/") || strings.Contains(lower, "youtube.com/shorts/") {
		return "video/mp4"
	}
	pathPart := lower
	if idx := strings.IndexAny(pathPart, "?#"); idx != -1 {
		pathPart = pathPart[:idx]
	}
	if ext := path.Ext(pathPart); ext != "" {
		if mimeType, ok := mimeTypeByExt[ext]; ok {
			return mimeType
		}
	}
	// Fallback: inspect query parameters for embedded filenames or explicit content-type
	// (e.g., OSS/S3 signed URLs with response-content-type or ?filename=xxx.mov).
	if parsed, err := url.Parse(cleaned); err == nil && parsed.RawQuery != "" {
		q := parsed.Query()
		for _, ctKey := range []string{"response-content-type", "content-type", "mime", "mimetype"} {
			if ct := strings.TrimSpace(q.Get(ctKey)); ct != "" {
				if semi := strings.Index(ct, ";"); semi != -1 {
					ct = strings.TrimSpace(ct[:semi])
				}
				return strings.ToLower(ct)
			}
		}
		for _, vals := range q {
			for _, v := range vals {
				if ext := path.Ext(strings.ToLower(v)); ext != "" {
					if mimeType, ok := mimeTypeByExt[ext]; ok {
						return mimeType
					}
				}
			}
		}
	}
	return ""
}

// convertMediaURLToGeminiPart converts a data URI or remote URL into a GeminiPart.
func convertMediaURLToGeminiPart(rawURL string, defaultMimeType string) (GeminiPart, bool) {
	u := cleanMediaURL(rawURL)
	if u == "" {
		return GeminiPart{}, false
	}
	if strings.HasPrefix(u, "data:") {
		commaIdx := strings.Index(u, ",")
		if commaIdx == -1 {
			return GeminiPart{}, false
		}
		meta := u[:commaIdx]
		data := u[commaIdx+1:]
		// meta format: data:<mimeType>;base64
		mimeType := defaultMimeType
		if mimeType == "" {
			mimeType = "image/jpeg"
		}
		if semiIdx := strings.Index(meta, ";"); semiIdx > len("data:") {
			mimeType = meta[len("data:"):semiIdx]
		} else if len(meta) > len("data:") {
			mimeType = meta[len("data:"):]
		}
		return GeminiPart{
			InlineData: &GeminiInlineData{
				MimeType: mimeType,
				Data:     data,
			},
		}, true
	}

	mimeType := mimeTypeFromURL(u)
	if mimeType == "" && defaultMimeType == "video/mp4" {
		mimeType = "video/mp4"
	}
	return GeminiPart{
		FileData: &GeminiFileData{
			MimeType: mimeType,
			FileURI:  u,
		},
	}, true
}

// extractExtraVideoURLs extracts video URLs from non-standard OpenAI multimodal content parts
// (such as {"type": "video_url", "video_url": {"url": "..."}} or {"type": "video_url", "video_url": "..."})
// that go-openai's ChatMessagePart does not natively deserialize.
// Returns a map: message index -> (part index -> url).
func extractExtraVideoURLs(body []byte) map[int]map[int]string {
	var raw struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil
	}
	var result map[int]map[int]string
	for msgIdx, msg := range raw.Messages {
		if len(msg.Content) == 0 || msg.Content[0] != '[' {
			continue
		}
		var parts []struct {
			Type     string          `json:"type"`
			VideoURL json.RawMessage `json:"video_url"`
		}
		if err := json.Unmarshal(msg.Content, &parts); err != nil {
			continue
		}
		for partIdx, p := range parts {
			if len(p.VideoURL) == 0 {
				continue
			}
			var extractedURL string
			if p.VideoURL[0] == '"' {
				_ = json.Unmarshal(p.VideoURL, &extractedURL)
			} else if p.VideoURL[0] == '{' {
				var obj struct {
					URL string `json:"url"`
				}
				if err := json.Unmarshal(p.VideoURL, &obj); err == nil {
					extractedURL = obj.URL
				}
			}
			if extractedURL != "" {
				if result == nil {
					result = make(map[int]map[int]string)
				}
				if result[msgIdx] == nil {
					result[msgIdx] = make(map[int]string)
				}
				result[msgIdx][partIdx] = extractedURL
			}
		}
	}
	return result
}

func (o *OpenAIChat) RequestConvert(ctx eocontext.EoContext, extender map[string]interface{}) error {
	context_label2.SetBillingMode(ctx, context_label2.BillingModeImmediate)
	httpContext, err := http_service.Assert(ctx)
	if err != nil {
		return err
	}
	if o.apikey != "" {
		httpContext.Proxy().Header().SetHeader("x-goog-api-key", o.apikey)
		httpContext.Proxy().Header().DelHeader("authorization")
	}
	model := ai_convert.GetAIModel(ctx)
	body, err := httpContext.Proxy().Body().RawBody()
	if err != nil {
		return err
	}
	chatRequest := eosc.NewBase[openai.ChatCompletionRequest](extender)
	err = json.Unmarshal(body, chatRequest)
	if err != nil {
		return fmt.Errorf("unmarshal body error: %v, body: %s", err, string(body))
	}

	// Extract thought signatures carried by the client via
	// tool_calls[].extra_content.google.thought_signature. This is the standard
	// round-trip format for Gemini's OpenAI-compatible layer and survives clients
	// that rewrite tool_call IDs. Indexed by message position -> tool_call position.
	extraSignatures := extractExtraContentSignatures(body)
	extraVideoURLs := extractExtraVideoURLs(body)

	// Transform request to Gemini format
	geminiReq := &GeminiRequest{}

	// 1. Convert messages
	// Identify the start of the current turn (the last standard user message).
	// Google Gemini enforces thoughtSignature validation on the first functionCall part
	// of each step in the current turn, while previous turns do not require thoughtSignature
	// if omitted (and will fail with 400 INVALID_ARGUMENT if given a mismatched/forged signature).
	lastUserMsgIdx := -1
	for i := len(chatRequest.Config.Messages) - 1; i >= 0; i-- {
		if chatRequest.Config.Messages[i].Role == "user" {
			lastUserMsgIdx = i
			break
		}
	}

	var systemParts []GeminiPart
	for msgIdx, msg := range chatRequest.Config.Messages {
		if msg.Role == "system" || msg.Role == "developer" {
			if len(msg.MultiContent) > 0 {
				for _, part := range msg.MultiContent {
					if part.Type == openai.ChatMessagePartTypeText && part.Text != "" {
						systemParts = append(systemParts, GeminiPart{Text: part.Text})
					}
				}
			} else if msg.Content != "" {
				systemParts = append(systemParts, GeminiPart{Text: msg.Content})
			}
			continue
		}

		content := GeminiContent{}
		switch msg.Role {
		case "user":
			content.Role = "user"
			if len(msg.MultiContent) > 0 {
				for partIdx, part := range msg.MultiContent {
					if part.Type == openai.ChatMessagePartTypeText {
						content.Parts = append(content.Parts, GeminiPart{Text: part.Text})
					} else if part.Type == openai.ChatMessagePartTypeImageURL && part.ImageURL != nil {
						if geminiPart, ok := convertMediaURLToGeminiPart(part.ImageURL.URL, "image/jpeg"); ok {
							content.Parts = append(content.Parts, geminiPart)
						}
					} else if videoURL := lookupExtraSignature(extraVideoURLs, msgIdx, partIdx); videoURL != "" {
						if geminiPart, ok := convertMediaURLToGeminiPart(videoURL, "video/mp4"); ok {
							content.Parts = append(content.Parts, geminiPart)
						}
					}
				}
			} else {
				content.Parts = append(content.Parts, GeminiPart{Text: msg.Content})
			}

		case "assistant":
			content.Role = "model"
			if len(msg.MultiContent) > 0 {
				for _, part := range msg.MultiContent {
					if part.Type == openai.ChatMessagePartTypeText && part.Text != "" {
						content.Parts = append(content.Parts, GeminiPart{Text: part.Text})
					} else if part.Type == openai.ChatMessagePartTypeImageURL && part.ImageURL != nil {
						if geminiPart, ok := convertMediaURLToGeminiPart(part.ImageURL.URL, "image/jpeg"); ok {
							content.Parts = append(content.Parts, geminiPart)
						}
					}
				}
			} else if msg.Content != "" {
				content.Parts = append(content.Parts, GeminiPart{Text: msg.Content})
			}
			inCurrentTurn := msgIdx > lastUserMsgIdx
			for tcIdx, toolCall := range msg.ToolCalls {
				var args map[string]interface{}
				if toolCall.Function.Arguments != "" {
					_ = json.Unmarshal([]byte(toolCall.Function.Arguments), &args)
				}
				if args == nil {
					args = map[string]interface{}{}
				}
				// Prefer the signature carried via extra_content (survives ID rewrites);
				// fall back to the signature encoded in the tool_call ID; finally fall
				// back to the gateway-side cache keyed by function name + args, for
				// clients that drop the signature entirely.
				rawTS := lookupExtraSignature(extraSignatures, msgIdx, tcIdx)
				if rawTS == "" && strings.Contains(toolCall.ID, "_ts_") {
					parts := strings.SplitN(toolCall.ID, "_ts_", 2)
					if len(parts) == 2 {
						rawTS = parts[1]
					}
				}
				hadForgedSig := rawTS != "" && !isValidThoughtSignature(rawTS)
				ts := ""
				if !hadForgedSig {
					ts = rawTS
				}
				isForeignToolID := strings.HasPrefix(toolCall.ID, "toolu_")
				if ts == "" && !hadForgedSig && !isForeignToolID {
					if inCurrentTurn && tcIdx == 0 {
						ts = lookupCachedThoughtSignatureWithContext(httpContext, toolCall.Function.Name, args)
					} else {
						ts = lookupExactCachedThoughtSignature(toolCall.Function.Name, args)
					}
				}
				// In the current turn, Gemini requires the first functionCall part of each
				// step to carry a thoughtSignature. When migrating history from another model
				// (e.g., Anthropic toolu_ IDs) or when a forged signature was stripped and no
				// cached signature exists, use Google's documented bypass token.
				if ts == "" && inCurrentTurn && tcIdx == 0 {
					ts = "skip_thought_signature_validator"
				}
				content.Parts = append(content.Parts, GeminiPart{
					FunctionCall: &GeminiFunctionCall{
						Name: toolCall.Function.Name,
						Args: args,
					},
					ThoughtSignature: ts,
				})
			}

		case "tool":
			content.Role = "user"
			rawContent := msg.Content
			if rawContent == "" && len(msg.MultiContent) > 0 {
				var sb strings.Builder
				for _, p := range msg.MultiContent {
					if p.Type == openai.ChatMessagePartTypeText && p.Text != "" {
						sb.WriteString(p.Text)
					}
				}
				rawContent = sb.String()
			}
			var responseObj map[string]interface{}
			err := json.Unmarshal([]byte(rawContent), &responseObj)
			if err != nil {
				responseObj = map[string]interface{}{"result": rawContent}
			}

			// Sanitize $-prefixed keys (e.g. "$ref") from the response. Gemini
			// interprets these as JSON Schema references inside functionResponse
			// and rejects the request with a 400 when the reference target is
			// not found among the parts. See sanitizeFunctionResponse for details.
			sanitized := make(map[string]interface{}, len(responseObj))
			for k, v := range responseObj {
				if strings.HasPrefix(k, "$") {
					continue
				}
				sanitized[k] = sanitizeFunctionResponse(v)
			}
			if len(sanitized) == 0 && len(responseObj) > 0 {
				// All keys were $-prefixed; preserve the raw content as a string
				// so the model still sees the data.
				sanitized["result"] = rawContent
			}
			responseObj = sanitized

			funcName := strings.TrimSpace(msg.Name)
			if funcName == "" && msg.ToolCallID != "" {
				// Search backward from the current message to find the tool call name by ToolCallID
				for i := msgIdx - 1; i >= 0; i-- {
					prevMsg := chatRequest.Config.Messages[i]
					if prevMsg.Role == "assistant" {
						for _, tc := range prevMsg.ToolCalls {
							if tc.ID == msg.ToolCallID && strings.TrimSpace(tc.Function.Name) != "" {
								funcName = strings.TrimSpace(tc.Function.Name)
								break
							}
						}
					}
					if funcName != "" {
						break
					}
				}
			}

			// Positional fallback against the nearest preceding assistant tool_calls
			// when ToolCallID is missing or rewritten.
			if funcName == "" {
				toolOffset := 0
				for i := msgIdx - 1; i >= 0; i-- {
					prevMsg := chatRequest.Config.Messages[i]
					if prevMsg.Role == "tool" {
						toolOffset++
						continue
					}
					if prevMsg.Role == "assistant" && len(prevMsg.ToolCalls) > 0 {
						if toolOffset < len(prevMsg.ToolCalls) {
							funcName = strings.TrimSpace(prevMsg.ToolCalls[toolOffset].Function.Name)
						}
						break
					}
					if prevMsg.Role == "user" {
						break
					}
				}
			}

			// Fallback to avoid empty name rejection from Gemini API
			if funcName == "" {
				if trimmedID := strings.TrimSpace(msg.ToolCallID); trimmedID != "" {
					funcName = trimmedID
				} else {
					funcName = "unknown_function"
				}
			}

			part := GeminiPart{
				FunctionResponse: &GeminiFunctionResponse{
					Name:     funcName,
					Response: responseObj,
				},
			}

			// Gemini requires that all function responses for a multi-tool-call turn
			// be included in the same user content turn (len(functionResponse) == len(functionCall)).
			// If the previous content in geminiReq.Contents is a user turn ending with a FunctionResponse,
			// merge this response into that turn instead of creating a new one.
			if n := len(geminiReq.Contents); n > 0 && geminiReq.Contents[n-1].Role == "user" &&
				len(geminiReq.Contents[n-1].Parts) > 0 &&
				geminiReq.Contents[n-1].Parts[len(geminiReq.Contents[n-1].Parts)-1].FunctionResponse != nil {
				geminiReq.Contents[n-1].Parts = append(geminiReq.Contents[n-1].Parts, part)
				continue
			}

			content.Parts = append(content.Parts, part)
		}

		if len(content.Parts) > 0 {
			geminiReq.Contents = append(geminiReq.Contents, content)
		}
	}

	if len(systemParts) > 0 {
		geminiReq.SystemInstruction = &GeminiContent{
			Role:  "user",
			Parts: systemParts,
		}
	}

	// 2. Convert tools
	if len(chatRequest.Config.Tools) > 0 {
		var declarations []GeminiFunctionDeclaration
		for _, tool := range chatRequest.Config.Tools {
			if tool.Type == openai.ToolTypeFunction && tool.Function != nil {
				decl := GeminiFunctionDeclaration{
					Name:        tool.Function.Name,
					Description: tool.Function.Description,
				}
				if tool.Function.Parameters != nil {
					if paramBytes, err := json.Marshal(tool.Function.Parameters); err == nil {
						var paramMap map[string]interface{}
						if err := json.Unmarshal(paramBytes, &paramMap); err == nil {
							convertSchemaToGemini(paramMap)
							decl.Parameters = paramMap
						}
					}
				}
				declarations = append(declarations, decl)
			}
		}
		if len(declarations) > 0 {
			geminiReq.Tools = []GeminiTool{{FunctionDeclarations: declarations}}
		}
	}

	// 3. Convert tool choice
	if chatRequest.Config.ToolChoice != nil {
		config := &GeminiToolConfig{
			FunctionCallingConfig: &GeminiFunctionCallingConfig{},
		}
		// Try string first
		var toolChoiceStr string
		if bytes, err := json.Marshal(chatRequest.Config.ToolChoice); err == nil {
			if err := json.Unmarshal(bytes, &toolChoiceStr); err == nil {
				switch toolChoiceStr {
				case "none":
					config.FunctionCallingConfig.Mode = "NONE"
				case "auto":
					config.FunctionCallingConfig.Mode = "AUTO"
				case "required":
					config.FunctionCallingConfig.Mode = "ANY"
				}
			} else {
				// Object type tool choice
				var toolChoiceObj struct {
					Type     string `json:"type"`
					Function struct {
						Name string `json:"name"`
					} `json:"function"`
				}
				if err := json.Unmarshal(bytes, &toolChoiceObj); err == nil {
					if toolChoiceObj.Function.Name != "" {
						config.FunctionCallingConfig.Mode = "ANY"
						config.FunctionCallingConfig.AllowedFunctionNames = []string{toolChoiceObj.Function.Name}
					}
				}
			}
		}
		if config.FunctionCallingConfig.Mode != "" {
			geminiReq.ToolConfig = config
		}
	}

	// 4. Convert generation parameters
	genConfig := &GeminiGenerationConfig{}
	if chatRequest.Config.Temperature != 0 {
		temp := chatRequest.Config.Temperature
		genConfig.Temperature = &temp
	}
	if chatRequest.Config.TopP != 0 {
		topp := chatRequest.Config.TopP
		genConfig.TopP = &topp
	}
	maxTokens := chatRequest.Config.MaxTokens
	if chatRequest.Config.MaxCompletionTokens > 0 {
		maxTokens = chatRequest.Config.MaxCompletionTokens
	}
	if maxTokens > 0 {
		genConfig.MaxOutputTokens = &maxTokens
	}
	if len(chatRequest.Config.Stop) > 0 {
		genConfig.StopSequences = chatRequest.Config.Stop
	}
	if chatRequest.Config.N > 1 {
		genConfig.CandidateCount = &chatRequest.Config.N
	}
	if chatRequest.Config.FrequencyPenalty != 0 {
		fp := chatRequest.Config.FrequencyPenalty
		genConfig.FrequencyPenalty = &fp
	}
	if chatRequest.Config.PresencePenalty != 0 {
		pp := chatRequest.Config.PresencePenalty
		genConfig.PresencePenalty = &pp
	}
	if chatRequest.Config.Seed != nil {
		genConfig.Seed = chatRequest.Config.Seed
	}
	if chatRequest.Config.ResponseFormat != nil {
		switch strings.ToLower(string(chatRequest.Config.ResponseFormat.Type)) {
		case "json_object":
			genConfig.ResponseMimeType = "application/json"
		case "json_schema":
			genConfig.ResponseMimeType = "application/json"
			if js := chatRequest.Config.ResponseFormat.JSONSchema; js != nil && js.Schema != nil {
				if schemaBytes, err := js.Schema.MarshalJSON(); err == nil {
					var schemaMap map[string]interface{}
					if err := json.Unmarshal(schemaBytes, &schemaMap); err == nil {
						convertSchemaToGemini(schemaMap)
						genConfig.ResponseSchema = schemaMap
					}
				}
			}
		}
	}
	geminiReq.GenerationConfig = genConfig

	newBody, err := json.Marshal(geminiReq)
	if err != nil {
		return fmt.Errorf("marshal gemini request error: %v", err)
	}
	httpContext.Proxy().Body().SetRaw("application/json", newBody)

	// Set URL and Stream handling
	path := fmt.Sprintf("%s:generateContent", model)
	if chatRequest.Config.Stream {
		path = fmt.Sprintf("%s/%s:%s", o.path, model, "streamGenerateContent")
		httpContext.Proxy().URI().SetQuery("alt", "sse")
		httpContext.Proxy().AppendStreamBodyHandle(o.streamHandler)
		httpContext.Proxy().AppendBodyFinish(o.streamFinish)
		context_label2.SetModelCompletionStreamTag(ctx)
	} else {
		path = fmt.Sprintf("%s/%s:%s", o.path, model, "generateContent")
		context_label2.SetDisableStream(ctx, true)
		context_label2.SetModelCompletionTag(ctx)
	}

	httpContext.Proxy().URI().SetPath(path)

	if o.balanceHandler != nil {
		ctx.SetBalance(o.balanceHandler)
	}

	return nil
}

func convertOpenAIFormat(ctx http_service.IHttpContext, body []byte) ([]byte, error) {
	var geminiResp GeminiResponse
	err := json.Unmarshal(body, &geminiResp)
	if err != nil {
		return nil, fmt.Errorf("unmarshal gemini response error: %v", err)
	}

	// Map to OpenAI Response
	openaiResp := openai.ChatCompletionResponse{
		ID:      "chatcmpl-" + ctx.RequestId(),
		Object:  "chat.completion",
		Created: time.Now().Unix(),
		Model:   ai_convert.GetAIModel(ctx),
	}

	if geminiResp.UsageMetadata != nil {
		outputToken := geminiResp.UsageMetadata.CandidatesTokenCount + geminiResp.UsageMetadata.ThoughtsTokenCount
		openaiResp.Usage = openai.Usage{
			PromptTokens:     geminiResp.UsageMetadata.PromptTokenCount,
			CompletionTokens: outputToken,
			TotalTokens:      geminiResp.UsageMetadata.TotalTokenCount,
		}
		ai_convert.SetAIModelInputToken(ctx, geminiResp.UsageMetadata.PromptTokenCount)
		ai_convert.SetAIModelOutputToken(ctx, outputToken)
		ai_convert.SetAIModelTotalToken(ctx, geminiResp.UsageMetadata.TotalTokenCount)
	}

	for _, candidate := range geminiResp.Candidates {
		choice := openai.ChatCompletionChoice{
			Index: candidate.Index,
			Message: openai.ChatCompletionMessage{
				Role: "assistant",
			},
		}

		switch candidate.FinishReason {
		case "STOP":
			choice.FinishReason = openai.FinishReasonStop
		case "MAX_TOKENS":
			choice.FinishReason = openai.FinishReasonLength
		case "SAFETY", "RECITATION":
			choice.FinishReason = openai.FinishReasonContentFilter
		default:
			choice.FinishReason = openai.FinishReasonStop
		}

		var toolCalls []openai.ToolCall
		lastSig := ""
		for _, part := range candidate.Content.Parts {
			if part.ThoughtSignature != "" {
				lastSig = part.ThoughtSignature
			}
		}
		for _, part := range candidate.Content.Parts {
			if part.Text != "" {
				choice.Message.Content += part.Text
			}
			if part.FunctionCall != nil {
				argsBytes, _ := json.Marshal(part.FunctionCall.Args)
				sig := part.ThoughtSignature
				if sig == "" {
					sig = lastSig
				}
				toolCallID := formatToolCallID(sig)
				if sig != "" {
					// Cache so we can re-inject even if the client drops it.
					cacheThoughtSignatureWithContext(ctx, part.FunctionCall.Name, part.FunctionCall.Args, sig)
				}
				toolCalls = append(toolCalls, openai.ToolCall{
					ID:   toolCallID,
					Type: openai.ToolTypeFunction,
					Function: openai.FunctionCall{
						Name:      part.FunctionCall.Name,
						Arguments: string(argsBytes),
					},
				})
			}
		}

		if len(toolCalls) > 0 {
			choice.Message.ToolCalls = toolCalls
			choice.FinishReason = openai.FinishReasonToolCalls
		}

		openaiResp.Choices = append(openaiResp.Choices, choice)
	}

	newBody, err := json.Marshal(openaiResp)
	if err != nil {
		return nil, err
	}
	return newBody, nil
}

func (o *OpenAIChat) ResponseConvert(ctx eocontext.EoContext) error {
	httpContext, err := http_service.Assert(ctx)
	if err != nil {
		return err
	}
	ensureFailure(httpContext)
	if httpContext.Response().StatusCode() != 200 {
		o.convertErrorResponse(httpContext)
		return nil
	}
	body := httpContext.Response().GetBody()
	newBody, err := convertOpenAIFormat(httpContext, body)
	if err != nil {
		log.Errorf("[dynamic-billing] failed to convert Gemini response to OpenAI format: %v", err)
		o.convertErrorResponse(httpContext)
		return err

	}
	httpContext.Response().SetBody(newBody)
	return nil
}

// convertErrorResponse converts a Gemini error body into the OpenAI error format
// so that OpenAI-compatible clients can parse the error consistently.
func (o *OpenAIChat) convertErrorResponse(httpContext http_service.IHttpContext) {
	body := httpContext.Response().GetBody()
	var geminiErr struct {
		Error struct {
			Code    int    `json:"code"`
			Message string `json:"message"`
			Status  string `json:"status"`
		} `json:"error"`
	}
	if err := json.Unmarshal(body, &geminiErr); err != nil || geminiErr.Error.Message == "" {
		// Not a recognizable Gemini error, leave the body untouched.
		return
	}

	openaiErr := map[string]interface{}{
		"error": map[string]interface{}{
			"message": geminiErr.Error.Message,
			"type":    geminiErr.Error.Status,
			"code":    geminiErr.Error.Code,
		},
	}
	newBody, err := json.Marshal(openaiErr)
	if err != nil {
		return
	}
	httpContext.Response().SetBody(newBody)
}

func (o *OpenAIChat) streamFinish(ctx http_service.IHttpContext) {
	state := getOpenAIStreamState(ctx)
	if len(state.buffer) == 0 {
		return
	}
	remaining := bytes.TrimSpace(state.buffer)
	state.buffer = nil
	if len(remaining) == 0 {
		return
	}

	lines := bytes.Split(remaining, []byte("\n"))
	for _, lineBytes := range lines {
		lineBytes = bytes.TrimSpace(lineBytes)
		if len(lineBytes) == 0 || !bytes.HasPrefix(lineBytes, []byte("data:")) {
			continue
		}
		dataBytes := bytes.TrimSpace(bytes.TrimPrefix(lineBytes, []byte("data:")))
		if len(dataBytes) == 0 || bytes.Equal(dataBytes, []byte("[DONE]")) {
			continue
		}
		var geminiResp GeminiResponse
		if err := json.Unmarshal(dataBytes, &geminiResp); err != nil {
			continue
		}
		for _, candidate := range geminiResp.Candidates {
			for _, part := range candidate.Content.Parts {
				if part.ThoughtSignature != "" {
					state.lastThoughtSignature = part.ThoughtSignature
				}
			}
			for _, part := range candidate.Content.Parts {
				if part.FunctionCall != nil {
					sig := part.ThoughtSignature
					if sig == "" {
						sig = state.lastThoughtSignature
					}
					if sig != "" {
						cacheThoughtSignatureWithContext(ctx, part.FunctionCall.Name, part.FunctionCall.Args, sig)
					}
				}
			}
		}
	}
}

func (o *OpenAIChat) streamHandler(ctx http_service.IHttpContext, p []byte) ([]byte, error) {
	var sseBuffer bytes.Buffer
	requestID := "chatcmpl-" + ctx.RequestId()
	model := ai_convert.GetAIModel(ctx)

	state := getOpenAIStreamState(ctx)
	// 拼接到请求级流式缓冲区，保持原始字节避免 UTF-8 截断损坏
	state.buffer = append(state.buffer, p...)

	// 查找最后一个换行符
	lastNL := bytes.LastIndexByte(state.buffer, '\n')
	if lastNL == -1 {
		// 尚未接收到完整的行，等待下一个 Chunk
		return []byte{}, nil
	}

	// 截取所有完整行，残余未结束的部分留待下一个 Chunk 拼接
	completeData := state.buffer[:lastNL]
	state.buffer = append([]byte(nil), state.buffer[lastNL+1:]...)

	lines := bytes.Split(completeData, []byte("\n"))
	for _, lineBytes := range lines {
		lineBytes = bytes.TrimSpace(lineBytes)
		if len(lineBytes) == 0 {
			continue
		}
		if !bytes.HasPrefix(lineBytes, []byte("data:")) {
			continue
		}
		dataBytes := bytes.TrimSpace(bytes.TrimPrefix(lineBytes, []byte("data:")))
		if len(dataBytes) == 0 {
			continue
		}
		if bytes.Equal(dataBytes, []byte("[DONE]")) {
			continue
		}

		var geminiResp GeminiResponse
		err := json.Unmarshal(dataBytes, &geminiResp)
		if err != nil {
			log.Errorf("unmarshal gemini stream chunk error: %v, data: %s", err, string(dataBytes))
			continue
		}

		if geminiResp.UsageMetadata != nil {
			ai_convert.SetAIModelInputToken(ctx, geminiResp.UsageMetadata.PromptTokenCount)
			ai_convert.SetAIModelOutputToken(ctx, geminiResp.UsageMetadata.CandidatesTokenCount+geminiResp.UsageMetadata.ThoughtsTokenCount)
			ai_convert.SetAIModelTotalToken(ctx, geminiResp.UsageMetadata.TotalTokenCount)
		}

		for _, candidate := range geminiResp.Candidates {
			// 先遍历当前 candidate 的所有 parts，提取并刷新最新的 thoughtSignature
			for _, part := range candidate.Content.Parts {
				if part.ThoughtSignature != "" {
					state.lastThoughtSignature = part.ThoughtSignature
				}
			}

			streamResp := openai.ChatCompletionStreamResponse{
				ID:      requestID,
				Object:  "chat.completion.chunk",
				Created: time.Now().Unix(),
				Model:   model,
			}

			// isFinal marks the terminating chunk from Gemini (finishReason set).
			isFinal := candidate.FinishReason != ""

			var finishReason openai.FinishReason
			switch candidate.FinishReason {
			case "":
				// Not a terminating chunk.
			case "STOP":
				finishReason = openai.FinishReasonStop
			case "MAX_TOKENS":
				finishReason = openai.FinishReasonLength
			case "SAFETY", "RECITATION":
				finishReason = openai.FinishReasonContentFilter
			default:
				// Unmapped terminating reason (e.g. OTHER, MALFORMED_FUNCTION_CALL):
				// fall back to stop so the stream still ends properly.
				finishReason = openai.FinishReasonStop
			}

			var delta openai.ChatCompletionStreamChoiceDelta
			delta.Role = "assistant"

			var toolCalls []openai.ToolCall
			for _, part := range candidate.Content.Parts {
				if part.Text != "" {
					delta.Content = part.Text
				}
				if part.FunctionCall != nil {
					argsBytes, _ := json.Marshal(part.FunctionCall.Args)
					if state.candidateToolCallIdx == nil {
						state.candidateToolCallIdx = make(map[int]int)
					}
					toolCallIdx := state.candidateToolCallIdx[candidate.Index]
					state.candidateToolCallIdx[candidate.Index]++
					sig := part.ThoughtSignature
					if sig == "" {
						sig = state.lastThoughtSignature
					}
					toolCallID := formatToolCallID(sig)
					if sig != "" {
						cacheThoughtSignatureWithContext(ctx, part.FunctionCall.Name, part.FunctionCall.Args, sig)
					}
					toolCalls = append(toolCalls, openai.ToolCall{
						Index: &toolCallIdx,
						ID:    toolCallID,
						Type:  openai.ToolTypeFunction,
						Function: openai.FunctionCall{
							Name:      part.FunctionCall.Name,
							Arguments: string(argsBytes),
						},
					})
				}
			}

			if len(toolCalls) > 0 {
				delta.ToolCalls = toolCalls
				state.hasToolCall = true
				ctx.SetLabel(labelStreamHasToolCall, "true")
			}
			if isFinal && (state.hasToolCall || ctx.GetLabel(labelStreamHasToolCall) == "true" || len(toolCalls) > 0) {
				finishReason = openai.FinishReasonToolCalls
			}

			// Attach usage on the final chunk so token stats are always
			// forwarded, regardless of stream_options.include_usage. Only the
			// terminating chunk carries it to avoid repeating usage per chunk.
			if isFinal && geminiResp.UsageMetadata != nil {
				streamResp.Usage = &openai.Usage{
					PromptTokens:     geminiResp.UsageMetadata.PromptTokenCount,
					CompletionTokens: geminiResp.UsageMetadata.CandidatesTokenCount + geminiResp.UsageMetadata.ThoughtsTokenCount,
					TotalTokens:      geminiResp.UsageMetadata.TotalTokenCount,
				}
			}

			choice := openai.ChatCompletionStreamChoice{
				Index:        candidate.Index,
				Delta:        delta,
				FinishReason: finishReason,
			}
			streamResp.Choices = []openai.ChatCompletionStreamChoice{choice}

			content, _ := json.Marshal(streamResp)
			sseBuffer.WriteString(fmt.Sprintf("data: %s\n\n", string(content)))

			if isFinal {
				sseBuffer.WriteString("data: [DONE]\n\n")
			}
		}
	}

	return sseBuffer.Bytes(), nil
}

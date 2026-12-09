package ai_convert

import (
	"encoding/json"
	"testing"
)

func TestEnsureOpenAIToolMessageNames(t *testing.T) {
	raw := `{
		"model": "gemini-2.5-flash",
		"stream": true,
		"messages": [
			{"role": "user", "content": "run 3 tools"},
			{"role": "assistant", "tool_calls": [
				{"id": "call_1", "type": "function", "function": {"name": "read", "arguments": "{}"}},
				{"id": "call_2", "type": "function", "function": {"name": "grep", "arguments": "{}"}},
				{"id": "call_3", "type": "function", "function": {"name": "bash", "arguments": "{}"}}
			]},
			{"role": "tool", "tool_call_id": "call_1", "content": "ok1"},
			{"role": "tool", "tool_call_id": "rewritten_id", "content": "ok2"},
			{"role": "tool", "name": "already_named", "tool_call_id": "call_3", "content": "ok3"}
		]
	}`

	updated, changed := EnsureOpenAIToolMessageNames([]byte(raw))
	if !changed {
		t.Fatalf("expected payload to be modified")
	}

	var parsed struct {
		Model    string `json:"model"`
		Stream   bool   `json:"stream"`
		Messages []struct {
			Role       string `json:"role"`
			Name       string `json:"name"`
			ToolCallID string `json:"tool_call_id"`
		} `json:"messages"`
	}
	if err := json.Unmarshal(updated, &parsed); err != nil {
		t.Fatalf("unmarshal updated failed: %v", err)
	}

	if parsed.Model != "gemini-2.5-flash" || !parsed.Stream {
		t.Errorf("top-level fields lost: %+v", parsed)
	}
	if parsed.Messages[2].Name != "read" {
		t.Errorf("expected messages[2].name='read', got %q", parsed.Messages[2].Name)
	}
	if parsed.Messages[3].Name != "grep" {
		t.Errorf("expected positional fallback messages[3].name='grep', got %q", parsed.Messages[3].Name)
	}
	if parsed.Messages[4].Name != "already_named" {
		t.Errorf("expected messages[4].name preserved as 'already_named', got %q", parsed.Messages[4].Name)
	}
}

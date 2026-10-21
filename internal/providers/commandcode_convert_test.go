package providers

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func mustDecode(t *testing.T, body string, model string, allowImages bool) *ccRequestInput {
	t.Helper()
	in, err := decodeChatRequest([]byte(body), model, allowImages)
	if err != nil {
		t.Fatalf("decodeChatRequest: %v", err)
	}
	return in
}

func asJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("re-parse: %v", err)
	}
	return m
}

func TestDecodeBasics(t *testing.T) {
	in := mustDecode(t, `{
		"model":"m","max_tokens":100,"temperature":0.5,
		"messages":[
			{"role":"system","content":"sys"},
			{"role":"user","content":[{"type":"text","text":"a"},{"type":"text","text":"b"}]},
			{"role":"assistant","content":"prev","reasoning_content":"thought",
			 "tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}]},
			{"role":"tool","tool_call_id":"c1","content":"out"}
		]}`, "m", false)
	if in.System != "sys" || in.MaxTokens != 100 || *in.Temperature != 0.5 {
		t.Fatalf("decoded = %+v", in)
	}
	if len(in.Messages) != 3 {
		t.Fatalf("messages = %v", in.Messages)
	}
	user := in.Messages[0]
	if len(user.Content) != 2 || user.Content[0].Text != "a" {
		t.Fatalf("user parts = %v", user.Content)
	}
	asst := in.Messages[1]
	var sawReasoning, sawCall bool
	for _, p := range asst.Content {
		if p.Type == "reasoning" && p.Text == "thought" {
			sawReasoning = true
		}
		if p.Type == "tool-call" && p.ToolCallID == "c1" && p.ToolName == "f" {
			sawCall = true
		}
	}
	if !sawReasoning || !sawCall {
		t.Fatalf("assistant parts = %v", asst.Content)
	}
	tool := in.Messages[2]
	if tool.Content[0].Type != "tool-result" || tool.Content[0].Output != "out" {
		t.Fatalf("tool msg = %v", tool.Content)
	}
}

func TestDecodeImageRules(t *testing.T) {
	imgBody := func(url string) string {
		return `{"model":"m","messages":[{"role":"user","content":[
			{"type":"text","text":"look"},
			{"type":"image_url","image_url":{"url":"` + url + `"}}]}]}`
	}
	// data: URL accepted only on image-capable models.
	in, err := decodeChatRequest([]byte(imgBody("data:image/png;base64,iVBOR")), "m", true)
	if err != nil {
		t.Fatalf("data url image: %v", err)
	}
	p := in.Messages[0].Content[1]
	if p.Type != "image" || p.MediaType != "image/png" {
		t.Fatalf("image part = %+v", p)
	}
	// Text-only model rejects image content.
	_, err = decodeChatRequest([]byte(imgBody("data:image/png;base64,iVBOR")), "m", false)
	var ee *ExecError
	if !errors.As(err, &ee) || ee.Code != "invalid_request" {
		t.Fatalf("text-model image err = %v", err)
	}
	// Remote URLs are never fetched.
	_, err = decodeChatRequest([]byte(imgBody("https://evil.test/x.png")), "m", true)
	if !errors.As(err, &ee) || ee.Code != "invalid_request" || !strings.Contains(ee.Message, "remote image") {
		t.Fatalf("remote url err = %v", err)
	}
	// Non-image media type rejected.
	_, err = decodeChatRequest([]byte(imgBody("data:text/html;base64,PGI+")), "m", true)
	if !errors.As(err, &ee) || ee.Code != "invalid_request" {
		t.Fatalf("non-image err = %v", err)
	}
	// Malformed request bodies are invalid_request, not panics.
	_, err = decodeChatRequest([]byte(`{nope`), "m", false)
	if !errors.As(err, &ee) || ee.HTTPStatus != 400 {
		t.Fatalf("bad json err = %v", err)
	}
}

func TestBuildOpenAIBody(t *testing.T) {
	in := mustDecode(t, `{
		"model":"deepseek/deepseek-v4-pro","max_tokens":70000,"temperature":0.2,
		"reasoning_effort":"low",
		"tools":[{"type":"function","function":{"name":"f","description":"d","parameters":{"type":"object","properties":{"x":{"type":"string"}}}}}],
		"messages":[
			{"role":"system","content":"sys"},
			{"role":"user","content":"hi"},
			{"role":"assistant","content":"prev","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{}"}}]},
			{"role":"tool","tool_call_id":"c1","content":"result"},
			{"role":"assistant","content":"orphan","tool_calls":[{"id":"c9","type":"function","function":{"name":"g","arguments":"{}"}}]}
		]}`, "deepseek/deepseek-v4-pro", false)
	body := asJSON(t, ccBuildOpenAIBody(in, "deepseek/deepseek-v4-pro"))

	if body["model"] != "deepseek/deepseek-v4-pro" || body["stream"] != true {
		t.Fatalf("body = %v", body)
	}
	if body["max_tokens"] != float64(ccMaxTokensCap) {
		t.Fatalf("max_tokens cap = %v", body["max_tokens"])
	}
	if body["temperature"] != 0.2 {
		t.Fatalf("temperature = %v", body["temperature"])
	}
	// "low" snaps to the nearest advertised level on {high,max} -> "high".
	if body["reasoning_effort"] != "high" {
		t.Fatalf("reasoning_effort = %v", body["reasoning_effort"])
	}
	opts, _ := body["stream_options"].(map[string]any)
	if opts["include_usage"] != true {
		t.Fatalf("stream_options = %v", body["stream_options"])
	}
	msgs, _ := body["messages"].([]any)
	// system folded in as a system message, then user/assistant/tool/assistant.
	if len(msgs) != 5 {
		t.Fatalf("messages = %v", msgs)
	}
	sys := msgs[0].(map[string]any)
	if sys["role"] != "system" || sys["content"] != "sys" {
		t.Fatalf("system msg = %v", sys)
	}
	asst := msgs[2].(map[string]any)
	calls, _ := asst["tool_calls"].([]any)
	if len(calls) != 1 || calls[0].(map[string]any)["id"] != "c1" {
		t.Fatalf("assistant tool_calls = %v", asst)
	}
	toolMsg := msgs[3].(map[string]any)
	if toolMsg["role"] != "tool" || toolMsg["tool_call_id"] != "c1" {
		t.Fatalf("tool msg = %v", toolMsg)
	}
	orphan := msgs[4].(map[string]any)
	if _, has := orphan["tool_calls"]; has {
		t.Fatalf("unpaired tool call not dropped: %v", orphan)
	}
	tools, _ := body["tools"].([]any)
	fn := tools[0].(map[string]any)["function"].(map[string]any)
	if fn["name"] != "f" {
		t.Fatalf("tools = %v", tools)
	}
}

func TestBuildAnthropicBody(t *testing.T) {
	in := mustDecode(t, `{
		"model":"claude-test","max_tokens":50,
		"tools":[{"type":"function","function":{"name":"f","description":"d","parameters":{"type":"object"}}}],
		"messages":[
			{"role":"system","content":"sys"},
			{"role":"user","content":"hi"},
			{"role":"assistant","content":"prev","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}]},
			{"role":"tool","tool_call_id":"c1","content":"result"}
		]}`, "claude-test", false)
	body := asJSON(t, ccBuildAnthropicBody(in, "claude-test"))

	if body["model"] != "claude-test" || body["stream"] != true || body["max_tokens"] != float64(50) {
		t.Fatalf("body = %v", body)
	}
	sys, _ := body["system"].([]any)
	if len(sys) != 1 || sys[0].(map[string]any)["text"] != "sys" {
		t.Fatalf("system = %v", body["system"])
	}
	cc, _ := sys[0].(map[string]any)["cache_control"].(map[string]any)
	if cc["type"] != "ephemeral" {
		t.Fatalf("system cache_control = %v", sys)
	}
	msgs, _ := body["messages"].([]any)
	// user, assistant(tool_use), user(tool_result)
	if len(msgs) != 3 {
		t.Fatalf("messages = %v", msgs)
	}
	asst := msgs[1].(map[string]any)
	content, _ := asst["content"].([]any)
	var toolUse map[string]any
	for _, c := range content {
		cm := c.(map[string]any)
		if cm["type"] == "tool_use" {
			toolUse = cm
		}
	}
	if toolUse == nil || toolUse["id"] != "c1" || toolUse["name"] != "f" {
		t.Fatalf("tool_use = %v", content)
	}
	toolMsg := msgs[2].(map[string]any)
	if toolMsg["role"] != "user" {
		t.Fatalf("tool result role = %v", toolMsg)
	}
	tr := toolMsg["content"].([]any)[0].(map[string]any)
	if tr["type"] != "tool_result" || tr["tool_use_id"] != "c1" {
		t.Fatalf("tool_result = %v", tr)
	}
	tools, _ := body["tools"].([]any)
	t0 := tools[0].(map[string]any)
	if t0["name"] != "f" || t0["input_schema"] == nil {
		t.Fatalf("tools = %v", tools)
	}
}

func TestBuildLegacyBody(t *testing.T) {
	in := mustDecode(t, `{
		"model":"m",
		"tools":[{"type":"function","function":{"name":"f","description":"d","parameters":{"kind":"string"}}}],
		"messages":[
			{"role":"system","content":"sys"},
			{"role":"user","content":"hi"},
			{"role":"assistant","content":"prev","tool_calls":[{"id":"c1","type":"function","function":{"name":"f","arguments":"{\"x\":1}"}}]},
			{"role":"tool","tool_call_id":"c1","content":"result"}
		]}`, "m", false)
	raw, err := json.Marshal(ccBuildLegacyBody(in, "m"))
	if err != nil {
		t.Fatal(err)
	}
	var body map[string]any
	if err := json.Unmarshal(raw, &body); err != nil {
		t.Fatal(err)
	}
	params, _ := body["params"].(map[string]any)
	if params["model"] != "m" || params["stream"] != true {
		t.Fatalf("params = %v", params)
	}
	if params["system"] != "sys" {
		t.Fatalf("system = %v", params["system"])
	}
	// No client temperature -> the CLI's 0.3 default.
	if params["temperature"] != 0.3 {
		t.Fatalf("temperature = %v", params["temperature"])
	}
	if params["max_tokens"] != float64(ccMaxTokensCap) {
		t.Fatalf("max_tokens = %v", params["max_tokens"])
	}
	if body["threadId"] == "" {
		t.Fatal("threadId missing")
	}
	if _, ok := body["config"].(map[string]any); !ok {
		t.Fatal("config envelope missing")
	}
	msgs, _ := params["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("legacy messages = %v", msgs)
	}
	asst := msgs[1].(map[string]any)
	parts, _ := asst["content"].([]any)
	var call map[string]any
	for _, p := range parts {
		pm := p.(map[string]any)
		if pm["type"] == "tool-call" {
			call = pm
		}
	}
	if call == nil || call["toolCallId"] != "c1" || call["toolName"] != "f" {
		t.Fatalf("legacy tool call = %v", parts)
	}
	toolMsg := msgs[2].(map[string]any)
	res := toolMsg["content"].([]any)[0].(map[string]any)
	if res["type"] != "tool-result" || res["toolCallId"] != "c1" {
		t.Fatalf("legacy tool result = %v", res)
	}
	tools, _ := params["tools"].([]any)
	t0 := tools[0].(map[string]any)
	if t0["type"] != "function" || t0["name"] != "f" || t0["input_schema"] == nil {
		t.Fatalf("legacy tools = %v", tools)
	}
	// Legacy schema kind normalized to a JSON Schema type.
	schema := t0["input_schema"].(map[string]any)
	if schema["type"] != "string" {
		t.Fatalf("normalized schema = %v", schema)
	}
}

// --- toCCJSONSchema (reference json-schema.ts port) --------------------------

func TestCCSchemaNormalize(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want any
	}{
		{"legacy kind string", `{"kind":"string"}`, map[string]any{"type": "string"}},
		{"legacy object optional props", `{"kind":"object","properties":{"a":{"kind":"string"},"b":{"kind":"number","optional":true}}}`,
			map[string]any{"type": "object", "properties": map[string]any{"a": map[string]any{"type": "string"}, "b": map[string]any{"type": "number"}}, "required": []any{"a"}}},
		{"legacy union", `{"kind":"union","variants":[{"kind":"string"},{"kind":"number"}]}`,
			map[string]any{"anyOf": []any{map[string]any{"type": "string"}, map[string]any{"type": "number"}}}},
		{"optional wraps inner", `{"kind":"optional","wrapped":{"kind":"string"}}`, map[string]any{"type": "string"}},
		{"nullable adds null", `{"kind":"nullable","wrapped":{"kind":"string"}}`,
			map[string]any{"type": []any{"string", "null"}}},
		{"array element", `{"kind":"array","element":{"kind":"integer"}}`,
			map[string]any{"type": "array", "items": map[string]any{"type": "integer"}}},
		{"garbage shape", `{"frobnicate":42}`, map[string]any{}},
		{"boolean passthrough", `true`, true},
		{"json schema untouched", `{"type":"object","properties":{"x":{"type":"string"}},"required":["x"]}`,
			map[string]any{"type": "object", "properties": map[string]any{"x": map[string]any{"type": "string"}}, "required": []any{"x"}}},
	}
	for _, c := range cases {
		var v any
		if err := json.Unmarshal([]byte(c.in), &v); err != nil {
			t.Fatalf("%s: unmarshal %v", c.name, err)
		}
		got := toCCJSONSchema(v)
		gj, _ := json.Marshal(got)
		wj, _ := json.Marshal(c.want)
		if string(gj) != string(wj) {
			t.Errorf("%s: got %s want %s", c.name, gj, wj)
		}
	}
}

// --- reasoning effort snap ---------------------------------------------------

func TestCCReasoningEffortSnap(t *testing.T) {
	cases := []struct{ model, req, want string }{
		{"deepseek/deepseek-v4-pro", "low", "high"},  // snap up to nearest advertised
		{"deepseek/deepseek-v4-pro", "high", "high"}, // direct hit
		{"deepseek/deepseek-v4-pro", "xhigh", "max"}, // snap up
		{"deepseek/deepseek-v4-pro", "off", ""},      // off -> omitted
		{"deepseek/deepseek-v4-pro", "", ""},         // empty -> omitted
		{"moonshotai/Kimi-K2.7-Code", "high", ""},    // capable but no advertised levels
		{"unknown-model", "high", ""},                // non-reasoning model
	}
	for _, c := range cases {
		if got := ccMappedReasoningEffort(c.model, c.req); got != c.want {
			t.Errorf("%s/%s: got %q want %q", c.model, c.req, got, c.want)
		}
	}
}

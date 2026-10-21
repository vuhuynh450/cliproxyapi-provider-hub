// Command Code request conversion (port of reference converters.ts +
// resume.ts). The client-facing contract is OpenAI chat completions; the
// driver's first step normalizes it into the internal prompt shape the
// three body builders consume (the shapes the reference's AI-SDK prompt
// carries: system text, user text/image parts, assistant text/reasoning/
// tool-call parts, tool results).
package providers

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// --- internal prompt model --------------------------------------------------

// ccContentPart is one piece of message content in the internal prompt.
type ccContentPart struct {
	Type       string // "text" | "image" | "tool-call" | "tool-result" | "reasoning"
	Text       string
	MediaType  string // image: declared mime
	Data       string // image: base64 or data: URL
	ToolCallID string // tool-call / tool-result
	ToolName   string
	Input      json.RawMessage // tool-call arguments (JSON text)
	Output     string          // tool-result text
	IsError    bool
	// Signature/RedactedData ride reasoning parts for Anthropic replays.
	Signature    string
	RedactedData string
}

// ccMessage is one prompt message in the internal shape.
type ccMessage struct {
	Role    string // "system" | "user" | "assistant" | "tool"
	Content []ccContentPart
}

// ccRequestInput is the decoded, normalized client request the body
// builders consume.
type ccRequestInput struct {
	Model           string
	Messages        []ccMessage
	System          string           // explicit system text (from system messages)
	Tools           []map[string]any // OpenAI function tool docs
	MaxTokens       int64
	Temperature     *float64
	ReasoningEffort string
	Extra           map[string]any // top-level fields kept for legacy passthrough decisions
	AllowImages     bool
}

// --- client body → internal prompt -----------------------------------------

// decodeChatRequest parses the client's OpenAI chat-completions JSON (post
// model rewrite) into ccRequestInput.
func decodeChatRequest(body []byte, model string, allowImages bool) (*ccRequestInput, error) {
	var doc map[string]any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, &ExecError{Code: "invalid_request", Message: fmt.Sprintf("provider-hub: request body is not JSON: %v", err), HTTPStatus: 400}
	}
	in := &ccRequestInput{Model: model, AllowImages: allowImages, Extra: doc}

	if v, ok := doc["max_tokens"].(float64); ok {
		in.MaxTokens = int64(v)
	} else if v, ok := doc["max_completion_tokens"].(float64); ok {
		in.MaxTokens = int64(v)
	}
	if v, ok := doc["temperature"].(float64); ok {
		t := v
		in.Temperature = &t
	}
	in.ReasoningEffort = stringField(doc["reasoning_effort"])
	if in.ReasoningEffort == "" {
		// OpenCode-style providerOptions namespaces pass through too.
		if po, ok := doc["providerOptions"].(map[string]any); ok {
			in.ReasoningEffort = stringField(po["reasoning"])
			if in.ReasoningEffort == "" {
				in.ReasoningEffort = stringField(po["reasoningEffort"])
			}
		}
	}

	msgs, ok := doc["messages"].([]any)
	if !ok && doc["messages"] != nil {
		return nil, &ExecError{Code: "invalid_request", Message: "provider-hub: messages must be an array", HTTPStatus: 400}
	}
	var systemParts []string
	for _, m := range msgs {
		mm, ok := m.(map[string]any)
		if !ok {
			continue
		}
		role := stringField(mm["role"])
		switch role {
		case "system", "developer":
			if s := openAIContentToText(mm["content"]); s != "" {
				systemParts = append(systemParts, s)
			}
		case "user":
			parts, err := ccUserParts(mm["content"], allowImages, "user messages")
			if err != nil {
				return nil, err
			}
			in.Messages = append(in.Messages, ccMessage{Role: "user", Content: parts})
		case "assistant":
			in.Messages = append(in.Messages, ccMessage{Role: "assistant", Content: ccAssistantParts(mm)})
		case "tool":
			in.Messages = append(in.Messages, ccMessage{
				Role: "tool",
				Content: []ccContentPart{{
					Type:       "tool-result",
					ToolCallID: stringField(mm["tool_call_id"]),
					Output:     openAIContentToText(mm["content"]),
				}},
			})
		}
	}
	in.System = strings.Join(systemParts, "\n")

	if tools, ok := doc["tools"].([]any); ok {
		for _, t := range tools {
			tm, ok := t.(map[string]any)
			if !ok {
				continue
			}
			// Accept both {type:"function",function:{name,...}} and bare
			// {name, description, parameters} shapes.
			fn, _ := tm["function"].(map[string]any)
			if fn == nil {
				fn = tm
			}
			entry := map[string]any{
				"name":        stringField(fn["name"]),
				"description": stringField(fn["description"]),
			}
			params := fn["parameters"]
			if params == nil {
				params = fn["input_schema"]
			}
			if params == nil {
				params = fn["inputSchema"]
			}
			entry["parameters"] = params
			in.Tools = append(in.Tools, entry)
		}
	}
	return in, nil
}

// openAIContentToText flattens OpenAI string-or-parts content to text.
func openAIContentToText(content any) string {
	switch c := content.(type) {
	case string:
		return c
	case []any:
		var parts []string
		for _, p := range c {
			pm, ok := p.(map[string]any)
			if !ok {
				continue
			}
			if pm["type"] == "text" || pm["type"] == "input_text" {
				parts = append(parts, stringField(pm["text"]))
			}
		}
		return strings.Join(parts, "\n")
	}
	return ""
}

// ccUserParts converts OpenAI user content (string or parts array) to
// internal parts; image_url parts become internal image parts (data-URL
// only — remote URLs are rejected, reference never fetches).
func ccUserParts(content any, allowImages bool, role string) ([]ccContentPart, error) {
	if s, ok := content.(string); ok {
		return []ccContentPart{{Type: "text", Text: s}}, nil
	}
	arr, _ := content.([]any)
	var out []ccContentPart
	for _, p := range arr {
		pm, ok := p.(map[string]any)
		if !ok {
			continue
		}
		switch pm["type"] {
		case "text", "input_text":
			out = append(out, ccContentPart{Type: "text", Text: stringField(pm["text"])})
		case "image_url", "image", "file":
			img, err := ccImageFromPart(pm, role)
			if err != nil {
				return nil, err
			}
			if !allowImages {
				return nil, imageContentError(role)
			}
			out = append(out, *img)
		}
	}
	return out, nil
}

// ccImageFromPart reads an OpenAI image part into the internal image part.
// Only data: URLs (or raw base64 with a media type) are accepted; remote
// http(s) URLs and non-image media types are invalid_request errors.
func ccImageFromPart(pm map[string]any, role string) (*ccContentPart, error) {
	var raw, mime string
	switch pm["type"] {
	case "image_url":
		if iu, ok := pm["image_url"].(map[string]any); ok {
			raw = stringField(iu["url"])
		} else {
			raw = stringField(pm["image_url"])
		}
		mime = stringField(pm["mediaType"])
	default: // "image"/"file" SDK-style spellings
		raw = stringField(pm["image"])
		if raw == "" {
			raw = stringField(pm["data"])
		}
		mime = firstNonEmpty(stringField(pm["mediaType"]), stringField(pm["mimeType"]))
	}
	if raw == "" {
		return nil, &ExecError{Code: "invalid_request", HTTPStatus: 400,
			Message: fmt.Sprintf("provider-hub: invalid image content in %s: expected a base64 data URL", role)}
	}
	if strings.HasPrefix(raw, "data:") {
		// data:<mime>;base64,<payload> — prefer the URL's declared mime.
		head := raw[5:]
		if i := strings.Index(head, ";"); i >= 0 {
			if m := head[:i]; m != "" {
				mime = m
			}
		}
	} else if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return nil, &ExecError{Code: "invalid_request", HTTPStatus: 400,
			Message: fmt.Sprintf("provider-hub: remote image URLs are not supported in %s (send a base64 data URL)", role)}
	} else {
		// Raw base64 payload — re-wrap with the declared (or fallback) mime.
		if _, err := base64.StdEncoding.DecodeString(raw); err != nil {
			// Not strict: some gateways accept unpadded/urlsafe forms;
			// forward with the declared mime rather than rejecting.
		}
		raw = fmt.Sprintf("data:%s;base64,%s", orDefault(mime, "application/octet-stream"), raw)
	}
	if mime == "" {
		mime = "application/octet-stream"
	}
	if !strings.HasPrefix(strings.ToLower(mime), "image/") {
		return nil, &ExecError{Code: "invalid_request", HTTPStatus: 400,
			Message: fmt.Sprintf("provider-hub: Command Code accepts text and images only; %s carried %q", role, mime)}
	}
	return &ccContentPart{Type: "image", MediaType: mime, Data: raw}, nil
}

// ccAssistantParts converts an OpenAI assistant message to internal parts:
// text content, reasoning_content, and tool_calls.
func ccAssistantParts(mm map[string]any) []ccContentPart {
	var out []ccContentPart
	if r := stringField(mm["reasoning_content"]); r != "" {
		out = append(out, ccContentPart{Type: "reasoning", Text: r})
	}
	if s := openAIContentToText(mm["content"]); s != "" {
		out = append(out, ccContentPart{Type: "text", Text: s})
	}
	if calls, ok := mm["tool_calls"].([]any); ok {
		for _, c := range calls {
			cm, ok := c.(map[string]any)
			if !ok {
				continue
			}
			fn, _ := cm["function"].(map[string]any)
			input := stringField(fn["arguments"])
			part := ccContentPart{
				Type:       "tool-call",
				ToolCallID: stringField(cm["id"]),
				ToolName:   stringField(fn["name"]),
				Input:      json.RawMessage(input),
			}
			out = append(out, part)
		}
	}
	return out
}

func imageContentError(role string) *ExecError {
	return &ExecError{Code: "invalid_request", HTTPStatus: 400,
		Message: fmt.Sprintf("provider-hub: selected Command Code model does not support image content in %s", role)}
}

// --- tool-call pairing (reference completeToolCallIds) ----------------------

// ccPairedToolCallIDs returns the tool-call ids that have BOTH a call in an
// assistant message and a result in a tool message; unpaired halves are
// dropped from the wire (reference behaviour — an unpaired call or orphan
// result confuses the provider).
func ccPairedToolCallIDs(messages []ccMessage) map[string]bool {
	calls := map[string]bool{}
	results := map[string]bool{}
	for _, m := range messages {
		for _, p := range m.Content {
			switch {
			case m.Role == "assistant" && p.Type == "tool-call" && p.ToolCallID != "":
				calls[p.ToolCallID] = true
			case m.Role == "tool" && p.ToolCallID != "":
				results[p.ToolCallID] = true
			}
		}
	}
	paired := map[string]bool{}
	for id := range calls {
		if results[id] {
			paired[id] = true
		}
	}
	return paired
}

// toolCallInputObject parses a tool-call's input (JSON text) into an
// object for dialects that send structured arguments.
func toolCallInputObject(raw json.RawMessage) map[string]any {
	var v any
	if err := json.Unmarshal(raw, &v); err == nil {
		if m, ok := v.(map[string]any); ok {
			return m
		}
	}
	return map[string]any{}
}

func toolCallInputText(raw json.RawMessage) string {
	if len(raw) == 0 {
		return "{}"
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s // arguments arrived as a JSON string literal
	}
	if json.Valid(raw) {
		return string(raw)
	}
	return string(raw)
}

// --- Provider API: OpenAI dialect (reference buildOpenAIBody) ---------------

func ccBuildOpenAIBody(in *ccRequestInput, model string) map[string]any {
	messages := ccPromptToOpenAI(in, model)
	body := map[string]any{
		"model":    model,
		"stream":   true,
		"messages": messages,
	}
	if len(in.Tools) > 0 {
		var tools []map[string]any
		for _, t := range in.Tools {
			tools = append(tools, map[string]any{
				"type": "function",
				"function": map[string]any{
					"name":        t["name"],
					"description": t["description"],
					"parameters":  toCCJSONSchema(t["parameters"]),
				},
			})
		}
		body["tools"] = tools
	}
	body["max_tokens"] = ccCappedMaxTokens(in.MaxTokens)
	if in.Temperature != nil {
		body["temperature"] = *in.Temperature
	}
	if effort := ccMappedReasoningEffort(model, in.ReasoningEffort); effort != "" {
		body["reasoning_effort"] = effort
	}
	body["stream_options"] = map[string]any{"include_usage": true}
	return body
}

// ccPromptToOpenAI is promptToOpenAIMessages: system is folded into the
// message list, assistant reasoning is replayed for reasoning-capable
// models, tool calls/results are paired.
func ccPromptToOpenAI(in *ccRequestInput, model string) []map[string]any {
	var out []map[string]any
	if in.System != "" {
		out = append(out, map[string]any{"role": "system", "content": in.System})
	}
	paired := ccPairedToolCallIDs(in.Messages)
	preserveReasoning := ccIsReasoningModel(model)

	for _, m := range in.Messages {
		switch m.Role {
		case "user":
			out = append(out, map[string]any{"role": "user", "content": ccOpenAIUserContent(m.Content)})
		case "assistant":
			var texts, reasoning []string
			var toolCalls []map[string]any
			for _, p := range m.Content {
				switch p.Type {
				case "text":
					if p.Text != "" {
						texts = append(texts, p.Text)
					}
				case "reasoning":
					if preserveReasoning && p.Text != "" {
						reasoning = append(reasoning, p.Text)
					}
				case "tool-call":
					if !paired[p.ToolCallID] {
						continue
					}
					toolCalls = append(toolCalls, map[string]any{
						"id":   p.ToolCallID,
						"type": "function",
						"function": map[string]any{
							"name":      p.ToolName,
							"arguments": toolCallInputText(p.Input),
						},
					})
				}
			}
			reasoningText := strings.Join(reasoning, "")
			switch {
			case len(toolCalls) > 0:
				msg := map[string]any{"role": "assistant", "tool_calls": toolCalls}
				if reasoningText != "" {
					msg["reasoning_content"] = reasoningText
				}
				if len(texts) > 0 {
					msg["content"] = strings.Join(texts, "\n")
				} else {
					msg["content"] = nil
				}
				out = append(out, msg)
			case reasoningText != "" && len(texts) > 0:
				out = append(out, map[string]any{
					"role": "assistant", "reasoning_content": reasoningText,
					"content": strings.Join(texts, "\n"),
				})
			case len(texts) > 0:
				out = append(out, map[string]any{"role": "assistant", "content": strings.Join(texts, "\n")})
			}
		case "tool":
			for _, p := range m.Content {
				if p.Type != "tool-result" || !paired[p.ToolCallID] {
					continue
				}
				out = append(out, map[string]any{
					"role": "tool", "tool_call_id": p.ToolCallID, "content": p.Output,
				})
			}
		}
	}
	return out
}

// ccOpenAIUserContent mirrors openAIUserContent: plain text joins to a
// string; with images the content array form is used.
func ccOpenAIUserContent(parts []ccContentPart) any {
	hasImages := false
	for _, p := range parts {
		if p.Type == "image" {
			hasImages = true
		}
	}
	if !hasImages {
		var texts []string
		allText := true
		for _, p := range parts {
			if p.Type == "text" {
				texts = append(texts, p.Text)
			} else {
				allText = false
			}
		}
		if allText {
			return strings.Join(texts, "\n")
		}
		if len(texts) == 0 {
			return ""
		}
		var out []map[string]any
		for _, p := range parts {
			if p.Type == "text" {
				out = append(out, map[string]any{"type": "text", "text": p.Text})
			}
		}
		return out
	}
	var out []map[string]any
	for _, p := range parts {
		switch p.Type {
		case "text":
			out = append(out, map[string]any{"type": "text", "text": p.Text})
		case "image":
			out = append(out, map[string]any{
				"type": "image_url", "image_url": map[string]any{"url": p.Data},
			})
		}
	}
	return out
}

// --- Provider API: Anthropic dialect (reference buildAnthropicBody) ---------

func ccBuildAnthropicBody(in *ccRequestInput, model string) map[string]any {
	body := map[string]any{
		"model":    model,
		"stream":   true,
		"messages": ccPromptToAnthropic(in),
	}
	if in.System != "" {
		// One ephemeral cache breakpoint on the stable system prefix
		// (reference issue #177, CLI's toWireSystem).
		body["system"] = []map[string]any{{
			"type": "text", "text": in.System,
			"cache_control": map[string]any{"type": "ephemeral"},
		}}
	}
	if len(in.Tools) > 0 {
		var tools []map[string]any
		for _, t := range in.Tools {
			tools = append(tools, map[string]any{
				"name":         t["name"],
				"description":  t["description"],
				"input_schema": toCCJSONSchema(t["parameters"]),
			})
		}
		body["tools"] = tools
	}
	body["max_tokens"] = ccCappedMaxTokens(in.MaxTokens)
	if in.Temperature != nil {
		body["temperature"] = *in.Temperature
	}
	if effort := ccMappedReasoningEffort(model, in.ReasoningEffort); effort != "" {
		body["reasoning_effort"] = effort
	}
	return body
}

func ccPromptToAnthropic(in *ccRequestInput) []map[string]any {
	var out []map[string]any
	paired := ccPairedToolCallIDs(in.Messages)
	for _, m := range in.Messages {
		switch m.Role {
		case "user":
			out = append(out, map[string]any{"role": "user", "content": ccAnthropicUserContent(m.Content)})
		case "assistant":
			var content []map[string]any
			for _, p := range m.Content {
				switch p.Type {
				case "text":
					if p.Text != "" {
						content = append(content, map[string]any{"type": "text", "text": p.Text})
					}
				case "tool-call":
					if !paired[p.ToolCallID] {
						continue
					}
					content = append(content, map[string]any{
						"type": "tool_use", "id": p.ToolCallID,
						"name": p.ToolName, "input": toolCallInputObject(p.Input),
					})
				}
			}
			if len(content) > 0 {
				out = append(out, map[string]any{"role": "assistant", "content": content})
			}
		case "tool":
			for _, p := range m.Content {
				if p.Type != "tool-result" || !paired[p.ToolCallID] {
					continue
				}
				out = append(out, map[string]any{
					"role": "user",
					"content": []map[string]any{{
						"type": "tool_result", "tool_use_id": p.ToolCallID,
						"content": p.Output,
					}},
				})
			}
		}
	}
	return out
}

func ccAnthropicUserContent(parts []ccContentPart) any {
	hasImages := false
	for _, p := range parts {
		if p.Type == "image" {
			hasImages = true
		}
	}
	if !hasImages {
		var texts []string
		for _, p := range parts {
			if p.Type == "text" {
				texts = append(texts, p.Text)
			}
		}
		if len(texts) == 1 {
			return texts[0]
		}
	}
	var out []map[string]any
	for _, p := range parts {
		switch p.Type {
		case "text":
			out = append(out, map[string]any{"type": "text", "text": p.Text})
		case "image":
			if src, ok := anthropicImageSource(p.Data); ok {
				out = append(out, map[string]any{"type": "image", "source": src})
			}
		}
	}
	return out
}

// anthropicImageSource splits a data: URL into the base64 source shape the
// Anthropic wire takes.
func anthropicImageSource(dataURL string) (map[string]any, bool) {
	if !strings.HasPrefix(dataURL, "data:") {
		return nil, false
	}
	rest := dataURL[5:]
	i := strings.Index(rest, ";base64,")
	if i < 0 {
		return nil, false
	}
	mime := rest[:i]
	data := rest[i+len(";base64,"):]
	if mime == "" {
		mime = "image/png"
	}
	return map[string]any{"type": "base64", "media_type": mime, "data": data}, true
}

// --- Legacy /alpha/generate body (reference bodyFor) ------------------------

// ccBuildLegacyBody produces the frozen legacy envelope. It is built once
// per call (threadId and date included) so a pause_turn continuation can
// re-POST it byte-identically — upstream's own behaviour on this endpoint.
func ccBuildLegacyBody(in *ccRequestInput, model string) map[string]any {
	params := map[string]any{
		"model":      model,
		"messages":   ccMessagesToLegacy(in),
		"tools":      ccLegacyTools(in.Tools),
		"system":     in.System,
		"max_tokens": ccCappedMaxTokens(in.MaxTokens),
		"stream":     true,
	}
	if in.Temperature != nil {
		params["temperature"] = *in.Temperature
	} else {
		params["temperature"] = ccLegacyDefaultTemperature
	}
	if effort := ccMappedReasoningEffort(model, in.ReasoningEffort); effort != "" {
		params["reasoning_effort"] = effort
	}
	return map[string]any{
		"config": map[string]any{
			"workingDir":    "",
			"date":          "",
			"environment":   "unknown",
			"structure":     []any{},
			"isGitRepo":     false,
			"currentBranch": "",
			"mainBranch":    "",
			"gitStatus":     "",
			"recentCommits": []any{},
		},
		"memory": nil, "taste": nil, "skills": nil,
		"params":   params,
		"threadId": newUUID(),
	}
}

// ccMessagesToLegacy is messagesToCC: user content as string-or-parts
// (images only when the model allows them — the gate already ran), assistant
// parts as {type:"text"|"tool-call"} blocks, tool results as dedicated
// messages.
func ccMessagesToLegacy(in *ccRequestInput) []map[string]any {
	var out []map[string]any
	paired := ccPairedToolCallIDs(in.Messages)
	for _, m := range in.Messages {
		switch m.Role {
		case "user":
			content := ccLegacyUserContent(m.Content)
			out = append(out, map[string]any{"role": "user", "content": content})
		case "assistant":
			var parts []map[string]any
			for _, p := range m.Content {
				switch p.Type {
				case "text":
					parts = append(parts, map[string]any{"type": "text", "text": p.Text})
				case "tool-call":
					if !paired[p.ToolCallID] {
						continue
					}
					parts = append(parts, map[string]any{
						"type": "tool-call", "toolCallId": p.ToolCallID,
						"toolName": p.ToolName, "input": toolCallInputObject(p.Input),
					})
				}
			}
			if len(parts) > 0 {
				out = append(out, map[string]any{"role": "assistant", "content": parts})
			}
		case "tool":
			for _, p := range m.Content {
				if p.Type != "tool-result" || !paired[p.ToolCallID] {
					continue
				}
				outType := "text"
				if p.IsError {
					outType = "error-text"
				}
				out = append(out, map[string]any{
					"role": "tool",
					"content": []map[string]any{{
						"type": "tool-result", "toolCallId": p.ToolCallID,
						"toolName": p.ToolName,
						"output":   map[string]any{"type": outType, "value": p.Output},
					}},
				})
			}
		}
	}
	return out
}

func ccLegacyUserContent(parts []ccContentPart) any {
	if len(parts) == 1 && parts[0].Type == "text" {
		return parts[0].Text
	}
	var out []map[string]any
	for _, p := range parts {
		switch p.Type {
		case "text":
			out = append(out, map[string]any{"type": "text", "text": p.Text})
		case "image":
			out = append(out, map[string]any{
				"type": "image", "image": p.Data, "mimeType": p.MediaType,
			})
		}
	}
	return out
}

// ccLegacyTools shapes tools as [{type:"function", name, description,
// input_schema}] (reference toolsToJson).
func ccLegacyTools(tools []map[string]any) []map[string]any {
	out := make([]map[string]any, 0, len(tools))
	for _, t := range tools {
		out = append(out, map[string]any{
			"type":         "function",
			"name":         t["name"],
			"description":  t["description"],
			"input_schema": toCCJSONSchema(t["parameters"]),
		})
	}
	return out
}

// --- shared helpers ---------------------------------------------------------

func ccCappedMaxTokens(v int64) int64 {
	if v <= 0 || v > ccMaxTokensCap {
		return ccMaxTokensCap
	}
	return v
}

// ccIsReasoningModel mirrors isReasoningModel: an explicit efforts entry OR
// the upstream capability flag.
func ccIsReasoningModel(modelID string) bool {
	for _, e := range commandCodeCatalog {
		if e.id == modelID {
			return len(e.efforts) > 0 || ccReasoningCapability[e.id]
		}
	}
	return ccReasoningCapability[modelID]
}

// ccMappedReasoningEffort mirrors mappedReasoningEffort: the requested level
// maps through the model's advertised levels, snapping to the nearest
// advertised level (ties upward); "off"/empty/unknown → no field.
var ccThinkingLevels = []string{"off", "minimal", "low", "medium", "high", "xhigh", "max"}

func ccMappedReasoningEffort(modelID, requested string) string {
	if requested == "" || requested == "off" || !ccIsReasoningModel(modelID) {
		return ""
	}
	var efforts []string
	for _, e := range commandCodeCatalog {
		if e.id == modelID {
			efforts = e.efforts
			break
		}
	}
	if len(efforts) == 0 {
		// Reasoning-capable without advertised levels: Command Code picks.
		return ""
	}
	advertised := map[string]bool{}
	for _, e := range efforts {
		if e == requested {
			return e // direct hit
		}
		advertised[e] = true
	}
	// Snap to the nearest advertised level on the ladder (ties upward).
	reqIdx := indexOf(ccThinkingLevels, requested)
	if reqIdx < 0 {
		return ""
	}
	best, bestDist := "", -1
	for _, cand := range ccThinkingLevels[1:] { // skip "off"
		if !advertised[cand] {
			continue
		}
		d := absInt(indexOf(ccThinkingLevels, cand) - reqIdx)
		// Ties snap upward: prefer the deeper level on equal distance.
		if best == "" || d < bestDist || (d == bestDist && indexOf(ccThinkingLevels, cand) > indexOf(ccThinkingLevels, best)) {
			best, bestDist = cand, d
		}
	}
	return best
}

func indexOf(list []string, v string) int {
	for i, s := range list {
		if s == v {
			return i
		}
	}
	return -1
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func orDefault(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

func stringField(v any) string {
	s, _ := v.(string)
	return s
}

// --- paused-turn resume (reference resume.ts) --------------------------------

// ccResumedBlock is one content block of the paused assistant turn, in the
// order the response streamed it.
type ccResumedBlock struct {
	kind string // "text" | "reasoning" | "tool-call"
	text string
	// reasoning block metadata (Anthropic signature / redacted payload).
	signature    string
	redactedData string
	hasMeta      bool
	id, name     string
	input        string // tool-call arguments JSON text
}

// ccCollectResumeBlocks reads the turn's content blocks off its emitted
// parts. Block lifecycles delimit blocks; ids may be reused across
// continuations, so blocks never merge. Unknown part shapes fail the resume
// (a resume that silently loses part of the turn is worse than a visible
// failure — reference issue #188).
func ccCollectResumeBlocks(parts []ccPart) ([]ccResumedBlock, error) {
	var blocks []ccResumedBlock
	openByID := map[string]int{}

	reasoningFor := func(id string) int {
		if i, ok := openByID[id]; ok && blocks[i].kind == "reasoning" {
			return i
		}
		blocks = append(blocks, ccResumedBlock{kind: "reasoning"})
		openByID[id] = len(blocks) - 1
		return len(blocks) - 1
	}
	textFor := func(id string) int {
		if i, ok := openByID[id]; ok && blocks[i].kind == "text" {
			return i
		}
		blocks = append(blocks, ccResumedBlock{kind: "text"})
		openByID[id] = len(blocks) - 1
		return len(blocks) - 1
	}
	recordMeta := func(id string, p ccPart) {
		if p.Signature == "" && p.RedactedData == "" {
			return
		}
		i := reasoningFor(id)
		if p.Signature != "" {
			blocks[i].signature = p.Signature
		}
		if p.RedactedData != "" {
			blocks[i].redactedData = p.RedactedData
		}
		blocks[i].hasMeta = true
	}

	for _, p := range parts {
		switch p.Kind {
		case ccPartTextStart, ccPartToolInputStart, ccPartToolInputDelta, ccPartToolInputEnd:
			// scaffolding
		case ccPartTextDelta:
			i := textFor(p.ID)
			blocks[i].text += p.Delta
		case ccPartTextEnd:
			delete(openByID, p.ID)
		case ccPartReasoningStart:
			recordMeta(p.ID, p)
		case ccPartReasoningDelta:
			i := reasoningFor(p.ID)
			blocks[i].text += p.Delta
		case ccPartReasoningEnd:
			recordMeta(p.ID, p)
			delete(openByID, p.ID)
		case ccPartToolCall:
			blocks = append(blocks, ccResumedBlock{
				kind: "tool-call", id: p.ToolCallID, name: p.ToolName, input: p.Input,
			})
		default:
			return nil, ccResumeError(fmt.Sprintf("a %s block", p.Kind))
		}
	}
	var kept []ccResumedBlock
	for _, b := range blocks {
		if b.kind == "text" && b.text == "" {
			continue // an empty text block carries nothing to replay
		}
		kept = append(kept, b)
	}
	return kept, nil
}

// ccResumedAssistantMessage builds the assistant message a continuation
// appends to the request the paused turn was sent with. nil when the turn
// produced no content at all (the request is then re-sent as it was).
func ccResumedAssistantMessage(parts []ccPart, anthropic bool) (map[string]any, error) {
	blocks, err := ccCollectResumeBlocks(parts)
	if err != nil {
		return nil, err
	}
	if len(blocks) == 0 {
		return nil, nil
	}
	if anthropic {
		return ccResumeAnthropic(blocks)
	}
	return ccResumeOpenAI(blocks)
}

func ccResumeAnthropic(blocks []ccResumedBlock) (map[string]any, error) {
	var content []map[string]any
	for _, b := range blocks {
		switch b.kind {
		case "text":
			content = append(content, map[string]any{"type": "text", "text": b.text})
		case "reasoning":
			if b.redactedData != "" {
				// The payload is the block — replayed byte for byte.
				content = append(content, map[string]any{"type": "redacted_thinking", "data": b.redactedData})
			} else if b.signature == "" {
				return nil, ccResumeError("unsigned reasoning")
			} else {
				content = append(content, map[string]any{
					"type": "thinking", "thinking": b.text, "signature": b.signature,
				})
			}
		case "tool-call":
			call, err := ccEncodedToolCall(b)
			if err != nil {
				return nil, err
			}
			input := toolCallInputObject(json.RawMessage(call.input))
			if len(input) == 0 && strings.TrimSpace(call.input) != "{}" && strings.TrimSpace(call.input) != "null" {
				return nil, ccResumeError("a tool call whose arguments are not a JSON object")
			}
			content = append(content, map[string]any{
				"type": "tool_use", "id": call.id, "name": call.name, "input": input,
			})
		}
	}
	return map[string]any{"role": "assistant", "content": content}, nil
}

func ccResumeOpenAI(blocks []ccResumedBlock) (map[string]any, error) {
	var texts, reasoning []string
	var toolCalls []map[string]any
	for _, b := range blocks {
		switch b.kind {
		case "text":
			texts = append(texts, b.text)
		case "reasoning":
			if b.redactedData != "" {
				return nil, ccResumeError("encrypted reasoning this dialect cannot carry")
			}
			reasoning = append(reasoning, b.text)
		case "tool-call":
			call, err := ccEncodedToolCall(b)
			if err != nil {
				return nil, err
			}
			toolCalls = append(toolCalls, map[string]any{
				"id": call.id, "type": "function",
				"function": map[string]any{"name": call.name, "arguments": call.input},
			})
		}
	}
	msg := map[string]any{"role": "assistant"}
	if len(texts) > 0 {
		msg["content"] = strings.Join(texts, "")
	} else {
		msg["content"] = nil
	}
	if len(reasoning) > 0 {
		msg["reasoning_content"] = strings.Join(reasoning, "")
	}
	if len(toolCalls) > 0 {
		msg["tool_calls"] = toolCalls
	}
	return msg, nil
}

func ccEncodedToolCall(b ccResumedBlock) (ccResumedBlock, error) {
	if b.id == "" || b.name == "" {
		return b, ccResumeError("a tool call without an id or name")
	}
	if !json.Valid([]byte(b.input)) {
		return b, ccResumeError("a tool call whose arguments are not JSON")
	}
	return b, nil
}

// ccWithResumedTurn appends the resumed assistant turn to a provider body.
// A body without a messages array is a bug in our own encoder.
func ccWithResumedTurn(body map[string]any, parts []ccPart, anthropic bool) (map[string]any, error) {
	resumed, err := ccResumedAssistantMessage(parts, anthropic)
	if err != nil {
		return nil, err
	}
	if resumed == nil {
		return body, nil
	}
	messages, ok := body["messages"].([]map[string]any)
	if !ok {
		return nil, &ccTransportError{
			message: "provider-hub: Command Code request body has no messages array to append the resumed assistant turn to",
			failure: ccFailureResumeUnsupported,
		}
	}
	out := make(map[string]any, len(body))
	for k, v := range body {
		out[k] = v
	}
	out["messages"] = append(append([]map[string]any{}, messages...), resumed)
	return out, nil
}

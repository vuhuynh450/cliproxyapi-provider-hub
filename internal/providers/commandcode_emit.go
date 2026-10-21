// Command Code client-facing emitters. The hub's client protocol is
// OpenAI chat completions, so this file owns the last mile of both Drive
// paths: chunkEmitter turns the transport's internal stream parts into
// chat.completion.chunk frames (bare JSON or "data: "-prefixed per
// DriverInput.SSEPrefix), and assembleCompletion folds the collected
// parts of a non-streaming turn into one chat.completion document.
package providers

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// newUUID is the random-UUID source for the legacy body's threadId and
// the emitted chunk/response ids (reference: crypto.randomUUID).
func newUUID() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Effectively unreachable; a timestamp id is still unique enough
		// for a thread id.
		return fmt.Sprintf("cc-%d", time.Now().UnixNano())
	}
	b[6] = b[6]&0x0f | 0x40 // version 4
	b[8] = b[8]&0x3f | 0x80 // variant 10xx
	var buf [36]byte
	hex.Encode(buf[0:8], b[0:4])
	buf[8] = '-'
	hex.Encode(buf[9:13], b[4:6])
	buf[13] = '-'
	hex.Encode(buf[14:18], b[6:8])
	buf[18] = '-'
	hex.Encode(buf[19:23], b[8:10])
	buf[23] = '-'
	hex.Encode(buf[24:36], b[10:16])
	return string(buf[:])
}

// ccOpenAIFinishReason maps the unified finish vocabulary to the OpenAI
// finish_reason field (stop | length | tool_calls | content_filter).
// "error"/"other" cannot reach a client frame — an errored turn ends the
// stream with an error document instead.
func ccOpenAIFinishReason(unified string) string {
	switch unified {
	case "tool-calls":
		return "tool_calls"
	case "length":
		return "length"
	default:
		return "stop"
	}
}

// ccOpenAIUsage renders the cache-inclusive turn usage as the OpenAI
// usage object (cached input rides prompt_tokens_details.cached_tokens;
// the reasoning share rides completion_tokens_details.reasoning_tokens).
func ccOpenAIUsage(u ccUsage) map[string]any {
	usage := map[string]any{
		"prompt_tokens":     u.InputTotal,
		"completion_tokens": u.OutputTotal,
		"total_tokens":      u.InputTotal + u.OutputTotal,
	}
	if u.InputCacheRead > 0 {
		usage["prompt_tokens_details"] = map[string]any{"cached_tokens": u.InputCacheRead}
	}
	if u.InputCacheWrite > 0 {
		usage["prompt_cache_creation_tokens"] = u.InputCacheWrite
	}
	if u.OutputReasoning > 0 {
		usage["completion_tokens_details"] = map[string]any{"reasoning_tokens": u.OutputReasoning}
	}
	return usage
}

// chunkEmitter adapts the transport's part consumer to a ChunkSink. It is
// the streaming counterpart of executor.pump's OpenAI chunk forwarding —
// except the frames are synthesized here, because two of the three
// upstream codecs are not OpenAI-shaped. One emitter owns one response's
// id/created stamp and the tool-call index assignment.
type chunkEmitter struct {
	in        DriverInput
	sink      ChunkSink
	ssePrefix bool
	id        string
	created   int64
	toolIdx   map[string]int
	nTool     int
	failed    bool // an error document already went out
}

func newChunkEmitter(in DriverInput, sink ChunkSink) *chunkEmitter {
	return &chunkEmitter{
		in:        in,
		sink:      sink,
		ssePrefix: in.SSEPrefix,
		id:        "chatcmpl-" + newUUID(),
		created:   time.Now().Unix(),
		toolIdx:   map[string]int{},
	}
}

// frame writes one data frame to the sink. A false return means the
// consumer is gone — the transport unwinds quietly from there.
func (e *chunkEmitter) frame(data string) bool {
	if e.ssePrefix {
		data = "data: " + data
	}
	return e.sink.Emit([]byte(data)) == nil
}

func (e *chunkEmitter) send(doc map[string]any) bool {
	raw, err := json.Marshal(doc)
	if err != nil {
		return true // a frame we cannot encode is skipped, never fatal
	}
	return e.frame(string(raw))
}

// chunk emits one choices[0] delta frame; finishReason set marks the
// terminal choice.
func (e *chunkEmitter) chunk(delta map[string]any, finishReason string) bool {
	choice := map[string]any{"index": 0, "delta": delta}
	if finishReason != "" {
		choice["finish_reason"] = finishReason
	}
	return e.send(map[string]any{
		"id": e.id, "object": "chat.completion.chunk",
		"created": e.created, "model": e.in.PublicModel,
		"choices": []any{choice},
	})
}

func (e *chunkEmitter) toolIndex(id string) int {
	if i, ok := e.toolIdx[id]; ok {
		return i
	}
	i := e.nTool
	e.toolIdx[id] = i
	e.nTool++
	return i
}

// emit is the ccSession consumer: one internal part in, the matching
// OpenAI chunk(s) out. Start/end scaffolding carries no client frame —
// OpenAI chunks have no lifecycle events.
func (e *chunkEmitter) emit(p ccPart) bool {
	switch p.Kind {
	case ccPartTextDelta:
		if p.Delta == "" {
			return true
		}
		return e.chunk(map[string]any{"content": p.Delta}, "")
	case ccPartReasoningDelta:
		if p.Delta == "" {
			return true
		}
		return e.chunk(map[string]any{"reasoning_content": p.Delta}, "")
	case ccPartToolInputStart:
		i := e.toolIndex(p.ID)
		return e.chunk(map[string]any{"tool_calls": []any{map[string]any{
			"index": i, "id": p.ID, "type": "function",
			"function": map[string]any{"name": p.ToolName, "arguments": ""},
		}}}, "")
	case ccPartToolInputDelta:
		if p.Delta == "" {
			return true
		}
		i := e.toolIndex(p.ID)
		return e.chunk(map[string]any{"tool_calls": []any{map[string]any{
			"index":    i,
			"function": map[string]any{"arguments": p.Delta},
		}}}, "")
	case ccPartToolCall:
		// The tool-input-* lifecycle already streamed this call's
		// arguments. A bare tool-call part (no input stream seen) still
		// produces one complete chunk so nothing is dropped.
		if _, streamed := e.toolIdx[p.ToolCallID]; streamed {
			return true
		}
		i := e.toolIndex(p.ToolCallID)
		return e.chunk(map[string]any{"tool_calls": []any{map[string]any{
			"index": i, "id": p.ToolCallID, "type": "function",
			"function": map[string]any{"name": p.ToolName, "arguments": p.Input},
		}}}, "")
	case ccPartFinish:
		return e.emitFinish(p.Finish)
	case ccPartError:
		if p.Err == nil {
			return true
		}
		return e.emitErrorDoc(ccToExecError(p.Err, &e.in).Message)
	}
	return true
}

// emitFinish emits the terminal choice chunk plus (when the wire reported
// usage) the trailing usage-only chunk, matching the
// stream_options.include_usage contract the client bodies already use.
func (e *chunkEmitter) emitFinish(f ccFinish) bool {
	if !e.chunk(map[string]any{}, ccOpenAIFinishReason(f.Unified)) {
		return false
	}
	if f.SynthesizedUsage {
		return true
	}
	return e.send(map[string]any{
		"id": e.id, "object": "chat.completion.chunk",
		"created": e.created, "model": e.in.PublicModel,
		"choices": []any{},
		"usage":   ccOpenAIUsage(f.Usage),
	})
}

// emitErrorDoc makes a terminal failure visible as a data frame — SSE
// clients only see what arrives as data (mirrors executor.pump's
// synthesized upstream error document).
func (e *chunkEmitter) emitErrorDoc(msg string) bool {
	e.failed = true
	doc, _ := json.Marshal(map[string]any{"error": map[string]any{
		"message": msg,
		"type":    "upstream_error",
	}})
	return e.frame(string(doc))
}

// finish ends the stream: [DONE] + clean close on success; on failure a
// synthesized error doc (unless the transport's error part already sent
// one) + an error close carrying the classified wording.
func (e *chunkEmitter) finish(err error) {
	if err == nil {
		e.frame("[DONE]")
		e.sink.Close("")
		return
	}
	ee := ccToExecError(err, &e.in)
	if !e.failed {
		e.emitErrorDoc(ee.Message)
	}
	e.sink.Close(ee.Message)
}

// assembleCompletion folds a non-streaming turn's parts into the
// chat.completion document the client receives. runTurn surfaces a failed
// turn as an error before this runs, so the parts here describe a
// completed turn.
func assembleCompletion(in DriverInput, parts []ccPart) ([]byte, error) {
	var texts, reasoning []string
	var calls []map[string]any
	var fin *ccFinish
	for _, p := range parts {
		switch p.Kind {
		case ccPartTextDelta:
			texts = append(texts, p.Delta)
		case ccPartReasoningDelta:
			reasoning = append(reasoning, p.Delta)
		case ccPartToolCall:
			calls = append(calls, map[string]any{
				"id": p.ToolCallID, "type": "function",
				"function": map[string]any{"name": p.ToolName, "arguments": p.Input},
			})
		case ccPartFinish:
			f := p.Finish
			fin = &f
		case ccPartError:
			if p.Err != nil {
				return nil, ccToExecError(p.Err, &in)
			}
		}
	}
	message := map[string]any{"role": "assistant"}
	if len(texts) > 0 {
		message["content"] = strings.Join(texts, "")
	} else {
		message["content"] = nil
	}
	if len(reasoning) > 0 {
		message["reasoning_content"] = strings.Join(reasoning, "")
	}
	if len(calls) > 0 {
		message["tool_calls"] = calls
	}
	finishReason := "stop"
	var usage any
	if fin != nil {
		finishReason = ccOpenAIFinishReason(fin.Unified)
		usage = ccOpenAIUsage(fin.Usage)
	}
	doc := map[string]any{
		"id":      "chatcmpl-" + newUUID(),
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   in.PublicModel,
		"choices": []any{map[string]any{
			"index": 0, "message": message, "finish_reason": finishReason,
		}},
		"usage": usage,
	}
	return json.Marshal(doc)
}

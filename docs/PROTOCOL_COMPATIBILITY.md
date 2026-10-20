# PROTOCOL COMPATIBILITY — provider-hub qua CLIProxyAPI v8.0.35

Ngày chạy: 2026-10-20 · Host: CLIProxyAPI v8.0.35 (`ae3ee3be`) · Plugin: `provider-hub-v0.1.0.so`
Harness: `bash poc/tests/protocol_compat.sh` → **28 PASS / 0 FAIL / 0 SKIP** (+ ghi chú)
Re-verified độc lập trên production build `provider-hub-v0.1.0.so` (run đầu ghi nhầm `v0.0.0-poc` do healer song song restart host bằng POC plugin trong cửa sổ test).

> ⚠️ Sửa baseline: `PHASE2_BASELINE.md` (và T13c SKIP reason) ghi "host không expose
> `/v1/responses`, `/v1/messages`" — điều này **đã lỗi thời/sai với v8.0.35**. Verify-by-run
> chứng minh cả `/v1/messages`, `/v1/responses`, `/v1/completions`, `/v1beta/*` đều được
> đăng ký trong `server_routes.go` và phục vụ được plugin executor end-to-end.

## Cơ chế (vì sao nó hoạt động)

Plugin khai báo `executor_input/output_formats = ["chat-completions"]` → chuẩn hoá `FormatOpenAI`.

```
client protocol ──host translator──> openai request ──executor RPC──> plugin
openai response ──host translator──> client protocol response
```

- Request: host dịch `claude` / `openai-response` / `gemini` → `openai` trước khi gọi
  `executor.Execute` (`internal/translator/*` đăng ký transformer cho các cặp đó).
- Response: plugin trả stream OpenAI chunks; host dịch ngược sang format của client.
- `NeedsSSEPrefix` (poc/plugin + `internal/core/executor/stream.go`): plugin thêm
  `data: ` prefix cho mọi path NGOÀI `*/chat/completions`/`*/completions` — bắt buộc
  để translator claude/responses parse SSE đúng. Đã verify end-to-end (PC4b/PC6b).
- `ExecRequest` không mang trường `Format`/`SourceFormat` của client — chỉ có
  `metadata.request_path` (gin FullPath) phân biệt protocol phía client.
  `ExecutorRequest.SourceFormat` = format input của plugin (`"openai"`), KHÔNG phải
  format client.

## Route inventory (server_routes.go, v8.0.35)

| Route | Đăng ký | Probe | Ghi chú |
|---|---|---|---|
| `POST /v1/chat/completions` | ✅ | 200 | native — không translate |
| `POST /v1/completions` | ✅ | 200 | handler shim prompt↔chat |
| `POST /v1/messages` | ✅ | 200 | Anthropic; không bắt buộc `anthropic-version` |
| `POST /v1/messages/count_tokens` | ✅ | 200 | qua `executor.count_tokens` RPC |
| `POST /v1/responses` | ✅ | 200 | OpenAI Responses |
| `POST /v1/responses/compact` | ✅ | 200 | registered |
| `GET  /v1/responses` (websocket) | ✅ | — | chưa probe |
| `POST /v1/images/generations` | ✅ | 400 | model-gated: host từ chối model không phải image |
| `POST /v1/audio/speech` | ✅ | 400 | model-gated: TTS model only |
| `POST /v1/embeddings` | ❌ | 404 | **không có route trong v8.0.35** |
| `POST /v1beta/models/:model:generateContent` | ✅ | 200 | Gemini; cần URL-encode model id có `/` |
| `POST /v1beta/models/:model:streamGenerateContent` | ✅ | 200 | `?alt=sse` |
| `POST /v1beta/interactions` | ✅ | 200 | secondary Gemini surface |
| `GET  /v1/models` | ✅ | 200 | id `ollama-cloud/m1` hiện trực tiếp |
| `GET  /v1beta/models` | ✅ | 200 | |
| `POST /v1/realtime/client_secrets` | ✅ | 200 | registered (không probe sâu) |
| `/v1/videos*`, `/v1/tts`, `/v1/alpha/*`, `/v1/live*`, `/v1/realtime*`, `/backend-api/codex/*`, `/openai/v1/videos*` | ✅ | — | registered; ngoài scope probe |

## Ma trận quan sát (mock upstream :9901, model `ollama-cloud/m1`)

| Surface | Non-stream | Stream | Tools | Ghi chú |
|---|---|---|---|---|
| `/v1/chat/completions` | ✅ shape+usage, model echo public id | ✅ `data:`+`[DONE]`, model rewrite | ✅ `tool_calls` string-args; `role:tool` đến upstream verbatim | finish_reason: xem NOTE-1 |
| `/v1/completions` | ✅ `text_completion` + usage | ✅ text_completion chunks | — | prompt→messages[] đến upstream; finish_reason: xem NOTE-1 |
| `/v1/messages` | ✅ Anthropic message (`stop_reason=end_turn`, `usage.input_tokens`) | ✅ `message_start`/`content_block_delta`/`message_stop`, `message_delta` có `stop_reason` | ✅ `tool_use` block (`stop_reason=tool_use`) + `input_json_delta` | `anthropic-version` optional (200 không header) |
| `/v1/messages/count_tokens` | ✅ 200 `{"input_tokens":0,"output_tokens":0}` | n/a | n/a | envelope host; estimate qua `executor.count_tokens` |
| `/v1/responses` | ✅ `object=response`, `status=completed`, usage đầy đủ | ✅ `response.created`→`response.completed` + `output_text.delta` | ✅ `function_call` item + `function_call_arguments.delta` | reasoning fields mock không sinh → chưa đo |
| `/v1beta/*:generateContent` | ✅ `candidates[0].content.parts[0].text`, `usageMetadata` | ✅ SSE candidates | ✅ `functionCall` part (args object) | model id phải `%2F`-encode |
| `/v1beta/interactions` | ✅ registered, trả interactions object | — | — | secondary surface |
| `/v1/embeddings` | n/a (route không tồn tại) | — | — | — |
| `/v1/images/*`, `/v1/audio/speech` | 400 model-gated | — | — | N/A cho model completion |

## NOTE-1: stream finish_reason / trailing error frame (mock artifact)

Host `handleStreamResult`/`CloseError` bắt buộc một chunk cuối mang
`finish_reason`. Mock upstream KHÔNG đặt `finish_reason` trên delta chunks
(chỉ trên chunk tools và non-stream). Hệ quả quan sát thật:

```
data: {"choices":[{"delta":{...}}], ...}
data: {"choices":[],"usage":{...}}
data: [DONE]
data: {"error":{"message":"upstream stream closed before any chunk carried
      finish_reason","type":"server_error",...}}
```

- Chỉ ảnh hưởng `/v1/chat/completions` + `/v1/completions` (format openai
  không qua translator; các surface khác do host tự dựng events).
- Upstream thật (Ollama Cloud/OpenAI-compatible) emit `finish_reason` trên
  chunk cuối → không sinh frame lỗi. **Phase C harness (C3) phải assert
  `finish_reason` xuất hiện TRƯỚC `[DONE]`** để phân biệt artifact vs lỗi thật.
- Client SSE strict có thể đọc frame lỗi sau `[DONE]` — risk tài liệu hoá,
  không phải bug plugin.

## NOTE-2: upstream payload luôn là chat-completions

Mock `__debug/requests` xác nhận: plugin POST `POST {base}/v1/chat/completions`
với `model` đã strip prefix (`m1`), `stream_options.include_usage:true` do
`ollamacloud.PrepareChatRequest` inject, `tools[]` truyền nguyên vẹn.
Mọi translation client↔openai nằm ở host, không ở plugin.

## NOTE-3: chênh lệch nhỏ quan sát được

- `GET /v1/models` (OpenAI) trả id thật `ollama-cloud/m1`; còn Anthropic
  `/v1/models` cloak id (`claude-*/…/duolc-amallo`, `display_name`=id thật) —
  dùng id OpenAI trong request body.
- `/v1/messages` không enforce `anthropic-version` header (200 cả khi thiếu).
- Model id chứa `/` trong path Gemini phải URL-encode (`ollama-cloud%2Fm1`).
- `ExecRequest` bỏ `Format`/`SourceFormat` của client — plugin phân biệt
  protocol qua `metadata.request_path` (suffix-match trong `NeedsSSEPrefix`).

## Reproduce

```bash
# stack đang chạy (--keep-up): host :18317, mocks :9901/:9902
bash poc/tests/protocol_compat.sh
# Kết quả tham chiếu: 28 PASS / 0 FAIL / 0 SKIP, các NOTE như trên.
```

Lưu ý vận hành: các lane khác cùng dùng host POC này — auth files, catalog
mock và cooldown có thể bị reset bất cứ lúc nào. Harness đã có
`reset_all_cooldowns` + retry gate (PC0d); nếu PC0d SKIP do host/auth bị
sibling lane xoá, restart stack rồi chạy lại.

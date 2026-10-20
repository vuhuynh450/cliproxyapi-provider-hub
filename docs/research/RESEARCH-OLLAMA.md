# Ollama Cloud API — Research cho provider `ollama-cloud`

Ngày nghiên cứu: 2026-10-20.
Mục tiêu: xác minh hợp đồng API để viết LLM provider plugin cho CLIProxyAPI (auth Bearer, model discovery `GET /api/tags`, chat `POST /v1/chat/completions` non-stream + stream + tool calling).

Nguồn chính: `https://docs.ollama.com` (site redirect mọi trang về `llms-full.txt` — bản đầy đủ đã lưu tại tool-output). Các trang `/api-reference/*` riêng lẻ trả 404; schema endpoint chỉ có dạng stub trỏ `openapi.yaml` (không fetch được — đường dẫn cũng redirect về llms-full.txt). Khi docs thiếu schema, đã bổ sung bằng `docs/api.md` trong repo `ollama/ollama` trên GitHub và một lần GET public (không auth) vào `https://ollama.com/api/tags`.

Ký hiệu trạng thái mỗi claim: **[docs]** = có trong docs chính thức; **[observed]** = quan sát từ response thật (public, không cần key); **[repo]** = từ docs/api.md của repo ollama/ollama (áp dụng cho Ollama nói chung, không riêng cloud); **[unverified]** = docs không nói rõ, cần test bằng key thật.

---

## 1. Base URLs

Nguồn: https://docs.ollama.com/api/introduction ("Base URLs")

| API | Direct cloud access | Local server |
|---|---|---|
| Ollama native API | `https://ollama.com/api` | `http://localhost:11434/api` |
| OpenAI compatibility | `https://ollama.com/v1` | `http://localhost:11434/v1` |
| Anthropic client base URL | `https://ollama.com` | `http://localhost:11434` |

- Cloud dùng chính `ollama.com`, **không** có `api.ollama.com` nào được nhắc trong docs. **[docs]**
- OpenAI client: `base_url="https://ollama.com/v1"`. **[docs]** (https://docs.ollama.com/api/openai-compatibility)
- Anthropic client: base URL `https://ollama.com`, client tự append `/v1/messages`. **[docs]**
- "Creating or deleting models requires a local Ollama server." — tức `/api/create`, `/api/delete`, `/api/copy`, `/api/pull`, `/api/push` là local-only; cloud không cần pull. **[docs]**

## 2. Authentication

Nguồn: https://docs.ollama.com/api/authentication, https://docs.ollama.com/cloud

- Tạo API key tại `https://ollama.com/settings/keys` (cần tài khoản Ollama). **[docs]**
- Header: `Authorization: Bearer <key>` — bắt buộc cho mọi direct cloud call (`/api/*`, `/v1/*`, kể cả `/v1/messages`; `x-api-key` đơn độc **không** được chấp nhận ở hosted endpoint). **[docs]**
- "API keys do not expire." Revoke trong settings. **[docs]**
- Scope/quota per-key: **không thấy docs nói**. Rate limit được mô tả "per user, shared across API keys and devices" (cho `/api/balance`, `/api/usage`); breakdown usage theo API key được liệt vào "Coming soon" trên trang cloud-usage → hiện tại key không có scope riêng theo tài liệu. **[docs + unverified]**
- Cách khác (không áp dụng cho provider này): `ollama signin` để local server tự auth khi chạy model `*-cloud`. **[docs]**

## 3. `GET https://ollama.com/api/tags` — model discovery

Nguồn: https://docs.ollama.com/cloud ("list them with the API: `curl https://ollama.com/api/tags`"), https://docs.ollama.com/api/tags (stub), repo `docs/api.md`, và GET thật (public).

- Endpoint tồn tại trên cloud, docs ví dụ gọi **không kèm Authorization**; thực tế GET không auth trả 200 JSON. **[docs + observed]**
- Response shape (quan sát thật, 2026-10-20):

```json
{"models":[{
  "name":"gemma4:31b",
  "model":"gemma4:31b",
  "modified_at":"2026-04-02T09:00:00-08:00",
  "size":62546177752,
  "digest":"221b330d11a8",
  "details":{"parent_model":"","format":"","family":"","families":null,"parameter_size":"","quantization_level":""},
  "capabilities":["completion","thinking","tools","vision"]
}]}
```

- Fields mỗi entry: `name`, `model` (giống nhau), `modified_at` (RFC3339), `size` (bytes; **một số model cloud = 0**), `digest` (ngắn 12 hex, không phải sha256 dài như local), `details` (object đúng shape local nhưng **toàn giá trị rỗng**), `capabilities` (array string — field này **không có** trong response local /api/tags). **[observed + repo]**
- `capabilities` giá trị đã thấy: `"completion"`, `"tools"`, `"thinking"`, `"vision"`, `"decision"` (model `clef:27b` có `["decision","vision"]`, không có completion → không chat được kiểu thường). **[observed]**
- **Không có** field cloud-only flag (mọi entry trong response đều là cloud model), **không có** context length, parameter_size, quantization trong response cloud. Context length phải lấy từ `/api/show` (`model_info.<arch>.context_length`) — xem §8. **[observed + repo]**
- Danh sách model đã thấy: gemma4:31b, mistral-large-3:675b, nemotron-3-ultra/-super/-nano:30b, muse-spark-open, kimi-k2.6, kimi-k2.7-code, kimi-k3, deepseek-v4.1-flash(:1017), deepseek-v4-pro:0813, gpt-oss:20b/120b, minimax-m3.1-flash/-m3/-m2.7, glm-5.3(-flash)/5.2, clef:27b, beam, mistral-large-4. **[observed]**

## 4. Model naming — khác biệt CLI vs direct API

Nguồn: https://docs.ollama.com/cloud, https://docs.ollama.com/api/openai-compatibility ("Models"), https://docs.ollama.com/api/anthropic-compatibility ("Cloud models"), https://docs.ollama.com/api/authentication

- **Direct cloud API request**: dùng đúng `name`/`model` trả về từ `/api/tags`, vd `gemma4:31b`, `gpt-oss:120b`, `deepseek-v4.1-flash`. "For API requests to ollama.com, use the name returned by this list, such as `gemma4:31b`." **[docs]**
- **Qua Ollama CLI/app hoặc local server đã signin**: dùng tên cloud kiểu `gemma4:cloud` hoặc suffix `-cloud` (vd `gpt-oss:120b-cloud` trong `ollama run`, `curl localhost:11434/api/generate`). **[docs]**
- ⇒ Suffix `-cloud`/`:cloud` là quy ước của **local server proxying**, KHÔNG dùng khi gọi trực tiếp ollama.com. Provider plugin phải expose tên dạng `model:tag` như trong `/api/tags`. **[docs]**

## 5. `POST https://ollama.com/v1/chat/completions` (OpenAI-compat)

Nguồn: https://docs.ollama.com/api/openai-compatibility, https://docs.ollama.com/quickstart

- Endpoint xác nhận hoạt động trên cloud với Bearer key; ví dụ chính thức `curl https://ollama.com/v1/chat/completions -H "Authorization: Bearer ..."`. **[docs]**
- Request fields được hỗ trợ **[docs]**:
  - `model`, `messages` (text content, array-of-parts, image content **base64 only — image URL không hỗ trợ**)
  - `frequency_penalty`, `presence_penalty`, `response_format`, `seed`, `stop`, `stream`, `stream_options.include_usage`, `temperature`, `top_p`, `max_tokens`, `tools`
  - `reasoning_effort`, `reasoning.effort` (named levels theo model + compat aliases; `"minimal"→"low"`, `"xhigh"/"ultra"→"max"`; GPT-OSS: `"xhigh"/"ultra"→"high"`, `"none"` = tắt thinking)
  - **Không hỗ trợ**: `tool_choice`, `logit_bias`, `user`, `n`, logprobs.
- Features: chat completions, streaming, JSON mode, reproducible outputs (seed), vision, tools, reasoning/thinking control. **[docs]**
- Stream format: OpenAI SSE (chuẩn client openai hoạt động); `stream_options.include_usage` được hỗ trợ → usage có trong chunk cuối khi bật. Docs không show raw SSE chunk cho cloud; giả định schema OpenAI chuẩn vì docs nói "supports a subset of the OpenAI API". **[docs + unverified-raw-chunk]**
- Response/usage: docs không in ví dụ JSON response của `/v1/chat/completions` trên cloud. Fields `prompt_tokens`/`completion_tokens`/`total_tokens` có mặt theo OpenAI schema — cần verify bằng call thật. Native `/api/chat` trả `prompt_eval_count`/`eval_count` (see §8). **[unverified]**
- finish_reason: không được docs nêu rõ; OpenAI-compat thường `stop`/`length`/`tool_calls`. **[unverified]**

## 6. Tool calling

Nguồn: https://docs.ollama.com/capabilities/tool-calling, https://docs.ollama.com/api/openai-compatibility, https://docs.ollama.com/api/anthropic-compatibility

- Có hỗ trợ trên cloud: OpenAI-compat liệt `tools` là supported field; Anthropic-compat liệt Tools + Tool results; `/api/tags` trả `capabilities` chứa `"tools"` cho hầu hết model. **[docs + observed]**
- Format tools request (native `/api/chat` và OpenAI-compat giống nhau về shape): `[{"type":"function","function":{"name","description","parameters":{JSON Schema}}}]`. **[docs]**
- Assistant tool_calls trong message: `{"type":"function","function":{"index":0,"name":"...","arguments":{...object...}}}` — lưu ý `arguments` là **object** trong native API (khác OpenAI là JSON string; với /v1 OpenAI-compat cần verify dạng trả về). **[docs + unverified-/v1]**
- Tool result message: `{"role":"tool","tool_name":"<name>","content":"..."}` (native; không thấy `tool_call_id` trong ví dụ native). Với /v1 OpenAI-compat dùng format OpenAI chuẩn — cần verify. **[docs + unverified-/v1]**
- Parallel tool calls: có (ví dụ multi-turn agent loop). **[docs]**
- `tool_choice` KHÔNG hỗ trợ ở cả OpenAI-compat lẫn Anthropic-compat. **[docs]**
- Streaming tool calls: chunks trả `message.tool_calls` tích lũy được (native); /v1 SSE deltas — theo OpenAI chuẩn, cần verify thực tế. **[docs + unverified-/v1]**
- Models hỗ trợ: xem `capabilities` trong `/api/tags` (đa số có `"tools"`; ngoại lệ `clef:27b`). **[observed]**

## 7. Thinking / reasoning

Nguồn: https://docs.ollama.com/capabilities/thinking, https://docs.ollama.com/api/openai-compatibility

- Native API: request field `think` = `true|false|null|string-level`; response tách `message.thinking` (trace) khỏi `message.content`. Streaming: chunks có `chunk.message.thinking` trước rồi `content`. **[docs]**
- `/api/show` trả `thinking: {"values":[...], "default":"..."}` để discover levels (vd `["low","medium","high"]`). **[docs]**
- OpenAI-compat: dùng `reasoning_effort` hoặc `reasoning.effort`; Responses API hỗ trợ "reasoning summaries". **[docs]**
- Trường thinking trong response `/v1/chat/completions` (vd `reasoning_content`?) — docs không nêu tên field output. **[unverified]**

## 8. Endpoint khác

| Endpoint | Cloud? | Ghi chú | Nguồn |
|---|---|---|---|
| `POST /api/chat` | ✅ | Native chat; request: `model`, `messages` (`role`,`content`,`thinking`,`images`,`tool_calls`,`tool_name`), `tools`, `think`, `format`, `options`, `stream` (default true), `keep_alive`. Response non-stream: `{model,created_at,message:{role,content,thinking?,tool_calls?},done,done_reason,total_duration,load_duration,prompt_eval_count,prompt_eval_duration,eval_count,eval_duration}`; stream = `application/x-ndjson`, mỗi dòng 1 object, final chunk `done:true` kèm usage + `done_reason`. Mid-stream error = dòng `{"error":"..."}`. | docs /api/chat, /api/streaming, /api/usage, /api/errors; repo docs/api.md |
| `POST /api/generate` | ✅ | Completion thô (prompt, suffix, system, template, raw, images, think...). | docs |
| `GET /api/tags` | ✅ | §3. | docs+observed |
| `POST /api/show` | ✅ (docs nói "Use /api/show to discover thinking values"; không giới hạn local) | Response: `modelfile`, `parameters`, `template`, `details`, `model_info` (chứa `*.context_length`), `capabilities`, `thinking`. `verbose=true` để có thêm tokenizer fields. | docs /capabilities/thinking; repo docs/api.md |
| `GET /v1/models`, `GET /v1/models/{model}` | ✅ | `created` = modified; `owned_by` = ollama username, default `"library"`. | docs openai-compatibility |
| `POST /v1/chat/completions`, `/v1/completions` | ✅ | §5. `/v1/completions`: `prompt` chỉ nhận string; hỗ trợ `suffix`. | docs |
| `POST /v1/embeddings` | ✅? (docs không giới hạn local; nhưng catalog cloud chưa thấy embedding model) | `model`, `input` (string hoặc array of strings), `encoding_format`, `dimensions`. | docs |
| `POST /api/embed` | ✅? | Stub openapi. | docs |
| `POST /v1/responses` | ✅ stateless only | §9. | docs |
| `POST /v1/messages` | ✅ | Anthropic-compat; cần header `anthropic-version: 2023-06-01` + Bearer. §10. | docs |
| `POST /v1/systemone` | ✅ | Decision/scoring endpoint, cloud cần paid plan/credits, context 65 536 token. | docs /api/systemone |
| `POST /api/web_search` | ✅ | Cloud-only, `query` + `max_results` (default 5, max 10) → `results:[{title,url,content}]`. | docs /capabilities/web-search |
| `POST /api/web_fetch` | ✅ | Cloud-only, `url` → `{title,content,links}`. | docs |
| `GET /api/balance` | ✅ | Số dư credits: `{included:{balance_usd,allowance_usd,period{from,until}},purchased:{balance_usd}}`; legacy plans có `session`/`weekly` `{remaining_percent,resets_at}`. Rate limit 10 req/min/user. | docs /api/balance |
| `GET /api/usage` | ✅ | `?range=24h|7d|30d&group_by=model&scope=self|team` → totals/buckets `{request_count,usage_usd,input_tokens,cached_input_tokens,output_tokens}`; 10 req/min. | docs /api/cloud-usage |
| `GET /api/version`, `GET /api/ps` | ❓ | Stub; `/api/ps` (running models) gần như chắc local-only vì cloud không "load" model. **[unverified]** | docs |
| `POST /api/pull`, `/api/push`, `/api/create`, `/api/copy`, `DELETE /api/delete` | ❌ local-only | "Creating or deleting models requires a local Ollama server." | docs /api/introduction |
| `api.ollama.com` | ❌ | Không tồn tại trong docs. | — |

## 9. OpenAI Responses API (`POST /v1/responses`)

Nguồn: https://docs.ollama.com/api/openai-compatibility#responses-api, /quickstart

- Có trên cloud, **chỉ stateless**: không `previous_response_id`, không `conversation`, không `truncation`; không built-in web search qua `/v1/responses`; không "custom/freeform tool-call replay" trên cloud.
- Hỗ trợ: streaming, tools (function calling), reasoning summaries, fields `model`,`input`,`instructions`,`tools`,`stream`,`temperature`,`top_p`,`max_output_tokens`,`reasoning.effort`,`think` (extension). **[docs]**

## 10. Anthropic Messages (`POST /v1/messages`)

Nguồn: https://docs.ollama.com/api/anthropic-compatibility

- Có trên cloud; bắt buộc `Authorization: Bearer` + `anthropic-version: 2023-06-01` (version cũ hơn bị reject); `x-api-key` alone không đủ.
- Hỗ trợ: messages, streaming (SSE events chuẩn Anthropic), system, multi-turn, vision (base64 only), tools + tool_result, thinking blocks, `output_config.effort`; response `stop_reason` ∈ `end_turn|max_tokens|tool_use`, `usage.{input_tokens,output_tokens}`.
- Không hỗ trợ: `tool_choice`, `metadata`, count_tokens, prompt caching, batches, citations, PDF, server-sent `error` events (lỗi trả HTTP status).
- Partial: `thinking.budget_tokens` chấp nhận nhưng không enforce. **[docs]**

## 11. Errors, status codes, rate limits

Nguồn: https://docs.ollama.com/api/errors, /api/balance, /api/cloud-usage

- Error body: `Content-Type: application/json`, `{"error": "<message>"}`. **[docs]**
- Status codes liệt trong docs: `200`, `400` (bad request), `404` (model không tồn tại), `429` (rate limit), `500`, `502` ("when a cloud model cannot be reached"). **[docs]**
- **401/403 không được liệt** — chưa xác minh được status khi key sai/thiếu/hết quota. **[unverified]**
- Mid-stream error (native API): object `{"error":"..."}` trong stream `application/x-ndjson`, HTTP status không đổi. Với `/v1` SSE — Anthropic-compat nói rõ "errors return HTTP status" (không gửi error event); OpenAI-compat không nói. **[docs + unverified-/v1]**
- `Retry-After`: được công bố cho 429 của `/api/balance` và `/api/usage` (số giây). Cho inference endpoints — docs không nói. **[docs + unverified]**
- Rate limits đã công bố: chỉ `/api/balance` và `/api/usage` = 10 req/min **per user** (share giữa các key). **Không thấy rate limit công bố cho inference endpoints**; giới hạn thực tế phụ thuộc plan (pricing page) + hệ thống "usage credits" (balance_usd). Free tier / quotas chi tiết: xem `ollama.com/pricing` (ngoài docs). **[docs + unverified]**

## 12. Giới hạn Cloud so với local

- Không pull/push/create/copy/delete model — cloud model không cần download, không quản lý được. **[docs]**
- Context length: "Cloud models are set to their maximum context length by default." Không rõ `options.num_ctx` có được chấp nhận/override trên cloud hay bị ignore. **[docs + unverified]**
- `keep_alive`, `load_duration` — có thể vô nghĩa với cloud (không load model). **[unverified]**
- Image input: base64 only ở cả hai compat APIs (URL images không hỗ trợ). **[docs]**
- `tool_choice`, `n>1`, `logit_bias`, `user`, logprobs — không hỗ trợ. **[docs]**
- `/v1/responses`: stateless only; không web_search built-in; không custom/freeform tool-call replay. **[docs]**
- Token counts "are approximations based on the underlying model's tokenizer" (Anthropic-compat note). **[docs]**
- `/api/tags` cloud trả `details` rỗng → không lấy được family/quantization/param size/context từ đây; phải `/api/show`. **[observed]**

## 13. Danh sách CHƯA xác minh được — cần API key thật để test

1. `/v1/chat/completions` response JSON đầy đủ trên cloud: `usage` fields (prompt/completion/total_tokens), `finish_reason` values, `system_fingerprint`, `created`, `id` format.
2. SSE chunk shape của `/v1/chat/completions` stream (delta.tool_calls index/id; include_usage chunk cuối có `choices:[]`?).
3. `tool_calls.function.arguments` trên `/v1` là JSON string (chuẩn OpenAI) hay object (kiểu native).
4. Tool result message format đúng trên `/v1` (`tool_call_id` vs `tool_name`).
5. HTTP status khi: thiếu/sai key (401?), hết quota/free-limit (403/429?), model không tồn tại trên cloud (404?), payload xấu (400), model retired.
6. `Retry-After` và rate limit thật của inference endpoints.
7. `/api/show` trên cloud có trả đủ `model_info` (context_length), `thinking.values`, `capabilities` không; có cần auth không.
8. `options` (num_ctx, top_k, mirostat...) trên `/api/chat` cloud — được chấp nhận hay ignore.
9. Thinking output field name trong response `/v1` (content? `reasoning_content`? reasoning summaries?).
10. `/v1/models` trên cloud: shape list (có trả cùng danh sách như `/api/tags` không), `owned_by` giá trị thực.
11. `keep_alive` có ý nghĩa gì trên cloud không.
12. `/v1/embeddings`/`/api/embed` có model embedding nào trên cloud không.

## 14. Gợi ý cho thiết kế provider

- Base URL config: `https://ollama.com` (ghép `/api/tags`, `/api/chat`, `/v1/chat/completions`, `/v1/models`, `/v1/responses`, `/v1/messages`, `/api/balance`).
- Auth: `Authorization: Bearer <key>` cho mọi endpoint ngoại trừ `/api/tags` (public nhưng gửi kèm cũng không sai — cần verify).
- Discovery: parse `models[]`; lọc `capabilities` chứa `"completion"` cho chat; `"tools"`→ tool-capable, `"thinking"`→ reasoning, `"vision"`→ vision; bỏ qua model chỉ có `"decision"`. Context length cần `/api/show` per model (cache lại).
- Model name gửi lên = `name` từ `/api/tags` (KHÔNG thêm `-cloud`).
- Chat path chính: `/v1/chat/completions` (OpenAI-compat) — cẩn thận: không `tool_choice`, không `n`, image base64 only, `stream_options.include_usage` được hỗ trợ.
- Fallback native `/api/chat` nếu cần `thinking` field rõ ràng hoặc `format` JSON schema; stream là NDJSON không phải SSE — khác parser.
- Error handling: parse `{"error":...}` cả ở response lỗi lẫn mid-stream; honor `Retry-After` khi 429.

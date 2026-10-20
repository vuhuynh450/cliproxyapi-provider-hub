# OLLAMA CLOUD LIVE TESTS — Phase C

Trạng thái: **DONE (live-verified)** — chạy ngày 2026-10-20 với key thật,
`--model beam:cloud` (override auto-pick) + instance `live-ollama` qua plugin
stack trên host v8.0.35. Key cung cấp qua env, mask `d80a***A` trong log,
không ghi file tracked, cleanup sau test.

## Cách chạy

```bash
OLLAMA_API_KEY=sk-... bash poc/tests/live_ollama.sh --yes [--model <name>]
OLLAMA_API_KEY=oc-key-1 bash poc/tests/live_ollama.sh --yes --base-url http://127.0.0.1:9901  # mock
```

Flags: `--base-url`, `--max-requests N` (mặc định 15), `--timeout <s>`,
`--model <name>` / `OLLAMA_MODEL` (override auto-pick), `--dry-run`, `--yes`.

## Kết quả LIVE — direct harness (2026-10-20)

**`pass=11 fail=0 skip=0 notes=5`, 13/15 billable requests, 0 retries.**

| ID | Check | Live result |
|---|---|---|
| C0 | Preflight `https://ollama.com` | ✅ 200 |
| C1a | Valid key | NOTE — auth OK (`/api/tags` 200); `_auto_` model 404 expected |
| C1b | Missing key | ✅ 401 |
| C1c | Invalid key | ✅ 401 |
| C2a | `/api/tags` | ✅ 200, **23 models** |
| C2b | `/api/show` | ✅ 200 + `capabilities` + `model_info` |
| C3a | Chat non-stream | ✅ 200 + `message.content` + usage (67 tok) |
| C3b | Chat stream | ✅ SSE `data:` + `[DONE]` |
| C3c | finish_reason before `[DONE]` | ✅ **upstream emits đúng — không artifact** (xem NOTE-1 PROTOCOL_COMPATIBILITY) |
| C3d | System + multi-turn | ✅ accepted |
| C4a | Tool calling | NOTE — model chọn trả text (`finish_reason=length`), không gọi tool trong run này; round-trip verified qua plugin (dưới) |
| C4b | `role:tool` message | ✅ accepted |
| C5a | Unknown model | ✅ 404 |
| C5b | Short timeout | NOTE — completed fast |
| C5c | Rate-limit probe | NOTE — probe model 404; 429 path chưa verify trên live (không spam upstream) |

## Kết quả LIVE — qua plugin stack (host v8.0.35 + provider-hub v0.1.1)

Instance `live-ollama` (adapter `ollamacloud`, `base-url=https://ollama.com`,
key masked `d80a***A`) thêm qua `POST /v0/management/plugins/provider-hub/instances`.

| Check | Kết quả |
|---|---|
| Auth mint qua management | ✅ `provider-hub-live-ollama-2c0605cfdb.json` (0600) |
| Dynamic discovery `/api/tags` | ✅ **22 models** `live-ollama/*` publish trong `/v1/models` |
| Chat non-stream `live-ollama/beam` | ✅ 200, `model` echo public id, usage thật |
| `think:false`, `reasoning_effort` pass-through | ✅ cả hai accepted (beam=thinking default `max`) |
| Streaming | ✅ chunks `model: live-ollama/beam`, `finish_reason:stop`, **usage chunk present** (`include_usage` inject hoạt động live) |
| `delta.reasoning` (thinking) | ✅ **field thật là `reasoning`** trên cả delta lẫn `message.reasoning` (trước unverified — RESEARCH §8 cập nhật) |
| Tool calling end-to-end | ✅ `finish_reason:"tool_calls"`, `tool_calls[0].function.arguments` là **JSON string** `"{\"location\":\"Hanoi\"}"`, `id` dạng `call_*` |
| Vision `deepseek-v4.1-flash:1017` + base64 image | ✅ 200 (thấy `reasoning` phân tích ảnh); 1 transient 500 upstream lúc cold-start — retry OK, không phải bug plugin (payload đã verify forward nguyên vẹn qua mock dump) |
| `quota.fetch` → `/api/balance` | ✅ `included_session_remaining_percent=100`, `included_weekly_remaining_percent=100`, `purchased_balance_usd=0` — **shape thật khác mock**: không `included_balance_usd` |
| `/status` quota per-auth masked | ✅ key `d80a***A`, không leak |
| Disable/enable/delete instance | ✅ deleted → auth file retract + models biến mất khỏi `/v1/models` |

## Findings mới từ live (cập nhật RESEARCH-OLLAMA §8–13)

1. **`tool_calls.function.arguments` = `string`** (đúng spec OpenAI) — pass-through hiện tại đúng.
2. **`finish_reason` trên final stream chunk: CÓ** (`stop`) — host `CloseError` KHÔNG phải append artifact error frame trên upstream thật. Risk NOTE-1 chỉ còn là mock artifact.
3. **Thinking field = `message.reasoning` / `delta.reasoning`** (không phải `reasoning_content`) — chuẩn để parse nếu sau này cần.
4. **`/api/tags` KHÔNG liệt kê alias `-cloud`/`:cloud`**: request `beam:cloud` upstream chấp nhận và serve, nhưng tags chỉ có `beam`. Tương tự `deepseek-v4.1-flash:1017-cloud` vs `…:1017`. Hệ quả: **model dạng alias không thể publish qua discovery** — chỉ tên canonical trong tags. Include-list `models:` intersect với discovery nên cũng không cứu được alias (include chỉ là filter). Nếu user cần alias → hiện chưa hỗ trợ (documented).
5. **`/api/balance` shape thật**: `{"included":{"session":{"remaining_percent","resets_at"},"weekly":{…}},"purchased":{"balance_usd"}}` — `quota.fetch` mapping trả đúng labels `included_session_remaining_percent`/`included_weekly_remaining_percent`/`purchased_balance_usd`.
6. **Bug production phát hiện qua live**: `reconcileAuths` keeper index theo raw key → **hai instance dùng chung một upstream key thì instance thứ hai không bao giờ được mint auth** (silent: `/status` vẫn hiển thị expected file, models publish phía plugin nhưng host không có auth → "unknown provider"). Đã fix: keeper key = `instance \x00 key` + regression `TestSharedKeyAcrossInstancesMintsEach`. **P1 → FIXED.**
7. Cold-start: lần đầu gọi một model cloud mới có thể 500 transient — client nên retry (native cooldown/retry của host đã cover phần lớn).

## Guardrails đã giữ

- Fail-closed (`--yes` + env), budget 15 requests, `max_tokens ≤ 16` trong
  harness (live probe qua plugin dùng ≤300 vì beam là thinking model —
  thinking tokens tính vào completion budget).
- Không spam rate-limit; 1 probe mỗi check; key mask `d80a***A` mọi nơi.
- Key KHÔNG nằm trong file tracked (overlay/auth trong `poc/runtime/` gitignored);
  env file `/tmp/opencode/ollama_key.env` 0600, đã xóa sau test.
- Instance live đã DELETE; sweep `grep -rl '<key>' poc/ docs/` sạch.

## Alternate client surfaces — `poc/tests/live_protocol.sh` (v0.1.2)

Script riêng, fail-closed (`OLLAMA_API_KEY` + `--yes`), budget cứng **3 billable
requests** (`max_tokens ≤ 64`), tự tạo/xóa instance `live-ollama` qua management
API nếu chưa có (dùng sẵn nếu đã tồn tại):

```bash
OLLAMA_API_KEY=sk-... bash poc/tests/live_protocol.sh --yes [--model beam]
bash poc/tests/live_protocol.sh --dry-run   # plan only
```

- L1 `POST /v1/messages` stream → Anthropic SSE (`message_start` +
  `content_block_delta` + `message_stop`); thinking blocks record, không judge.
- L2 `POST /v1/responses` non-stream → `object=response`.
- L3 `POST /v1/responses` stream → `response.created` + `*.delta` + terminal
  `response.completed|incomplete` (chấp nhận `incomplete` vì thinking model có
  thể tiêu hết output budget vào reasoning — không `output_text.delta`).

Trạng thái: **script sẵn sàng, chưa chạy live trong session này** (không có key).
Mock-path tương đương đã PASS qua T13c1–c4 (`integration.sh`).

## Còn lại (không verify được trên live run này)

- 429/`Retry-After` thật (không chủ động kích hoạt — tránh lạm dụng).
- Multi-key round-robin trên cùng live account (1 key được cung cấp).
- `/v1/responses`/`/v1/messages` qua translator với upstream thật — mock-path
  PASS (T13c); script `live_protocol.sh` ở trên đóng góp phần này khi có key.

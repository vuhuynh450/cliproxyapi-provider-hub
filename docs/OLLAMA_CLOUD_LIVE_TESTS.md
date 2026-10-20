# OLLAMA CLOUD LIVE TESTS — Phase C

Trạng thái: **BLOCKED** — `OLLAMA_API_KEY` không có trong env, không thể chạy
calls thật tới `https://ollama.com`. Harness đã xây xong và verify được logic
trên mock upstream; chỉ còn chờ key để chạy live.

## Cách chạy

```bash
# Live (calls thật — fail-closed, cần cả key lẫn --yes)
OLLAMA_API_KEY=sk-... bash poc/tests/live_ollama.sh --yes

# Dry run — in plan, không gọi gì
bash poc/tests/live_ollama.sh --dry-run

# Verify harness logic trên mock (không cần key thật)
OLLAMA_API_KEY=oc-key-1 bash poc/tests/live_ollama.sh --yes \
    --base-url http://127.0.0.1:9901
```

Flags: `--base-url <url>` (mặc định `https://ollama.com`), `--max-requests N`
(mặc định 15), `--timeout <s>` (mặc định 30), `--dry-run`, `--yes` (bắt buộc).

## Guardrails

- **Fail-closed**: từ chối chạy nếu thiếu `OLLAMA_API_KEY` hoặc `--yes`.
- **Budget cứng**: mọi request đếm vào `REQS`; vượt `--max-requests` → abort
  trước khi gửi (mặc định 15, một mock-verified run dùng 13–14).
- `max_tokens ≤ 16` trên mọi completion request; model nhỏ nhất có
  capability `completion` được auto-pick từ `/api/tags`.
- Rate-limit probe: đúng 1 request (`m-429`), không retry billable calls.
- Timeout probe dùng `--max-time 1` riêng — không tốn timeout pool.
- Key luôn bị mask trong log (`oc-k***1`).

## Ma trận test × trạng thái

| ID | Check | Mock-verified | Live status |
|---|---|---|---|
| C0 | Preflight HEAD `base-url` reachable | ✅ PASS | PENDING |
| C1a | Valid key được chấp nhận (không 401/403) | ✅ NOTE (auth OK, `_auto_` model → 404 expected) | PENDING |
| C1b | Missing key → 401/403 | ✅ PASS (401) | PENDING |
| C1c | Invalid key → 401/403 | ✅ PASS (401) | PENDING |
| C2a | `GET /api/tags` → `models[]` + auto-pick smallest completion model | ✅ PASS (picked `m1`) | PENDING |
| C2b | `POST /api/show` → `capabilities`/`model_info` | ✅ PASS | PENDING |
| C3a | Chat non-stream: `choices[0].message.content` + `usage` | ✅ PASS (6 tok) | PENDING |
| C3b | Chat stream: SSE `data:` + `[DONE]` | ✅ PASS | PENDING |
| C3c | **finish_reason BEFORE `[DONE]`** — phân biệt artifact mock vs lỗi thật của host CloseError | ✅ NOTE (mock thiếu finish_reason → expected artifact) | PENDING — check quan trọng |
| C3d | System + multi-turn messages | ✅ PASS | PENDING |
| C4a | Tools: `tool_calls.function.name` + **arguments type recorded** (string vs object — RESEARCH §8 unverified) | ✅ PASS (arguments=`string`) | PENDING — GHI THẬT |
| C4b | Tool-result round-trip (`role:tool` message) | ✅ PASS | PENDING |
| C5a | Unknown model → 4xx | ✅ PASS (404) | PENDING |
| C5b | Short timeout surfaced (không hang) | ✅ NOTE (mock trả nhanh) | PENDING |
| C5c | Rate-limit probe → 429 + `Retry-After` | ✅ PASS khi còn budget / NOTE nếu model thiếu | PENDING |

## Kết quả mock-verified run (tham chiếu)

```
pass=11-12 fail=0 skip=0 notes=5-6  billable-requests=13/15
```

(3 runs liên tiếp trên mock :9901; C5c PASS/NOTE phụ thuộc mock đã fire
one-shot 429 cho key đó hay chưa — cả hai đều hợp lệ.)

## Cần ghi lại khi chạy live (RESEARCH-OLLAMA §8–13 unverified)

1. `tool_calls.function.arguments`: `string` hay `object` trên Ollama Cloud
   (spec OpenAI nói string; nếu object → adapter phải serialize).
2. `finish_reason` trên stream chunk cuối: nếu Ollama Cloud không emit → host
   `CloseError` sẽ append error frame sau `[DONE]` (xem
   `docs/PROTOCOL_COMPATIBILITY.md` NOTE-1) — cần biết để đánh giá risk thật.
3. Error envelope của 401/404/429 trên `ollama.com` (shape `{"error":...}` hay
   khác) — cập nhật contract error mapping.
4. `/api/show` có trả `capabilities` cho cloud models (tools/thinking) —
   quyết định có auto-skip tools trên live.
5. Retry-After header trên 429 thật.

## Khi nào unblock

`OLLAMA_API_KEY` hợp lệ → chạy lệnh đầu tiên ở trên, điền kết quả vào cột
Live status, cập nhật `docs/research/RESEARCH-OLLAMA.md` §8–13.

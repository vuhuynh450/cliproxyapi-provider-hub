# PHASE 2 — Milestone 4: Reliability & Concurrency (Lane E) + Quota/CountTokens (Lane F)

Test matrix E1–E17 chạy trên **production `.so`** (`provider-hub-v0.1.0.so`) qua
`poc/tests/stability.sh`, cùng các regression test ở unit level cho quota/balance
và stream/error semantics.

## Environment

- Go 1.27.3 (`~/.local/go`), CGO enabled, linux/amd64.
- CLIProxyAPI v8.0.35 (`/tmp/opencode/cliproxy-8.0.35/cli-proxy-api`).
- Stack: `run_poc.sh -so provider-hub-v0.1.0.so --no-tests --keep-up`
  (host :18317, mocks :9901 mock-ollama-cloud / :9902 mock-provider-b).
- Fixture failure models publish qua unsigned auth-file drop
  `provider-hub-stabfx.json` (instance=ollama-cloud, key oc-key-3,
  `models[]` widening — cùng cơ chế T7/T13b).

## Kết quả verify

| Check | Result |
|---|---|
| `bash -n poc/tests/stability.sh` | ✅ |
| `poc/tests/stability.sh` (live stack) | ✅ **32 PASS / 0 FAIL / 1 SKIP** |
| `go test -race -count=2 ./...` | ✅ 9 packages PASS |
| `run_poc.sh -so` (files mode, clean) | ✅ **70 PASS / 0 FAIL / 2 SKIP** |

> Lưu ý: một run `run_poc.sh -so` trước đó cho 67/3/2 — 3 FAIL (T4, T5b, T5c)
> đều do `provider-hub-fixtures.json` leftover từ manual smoke còn trong
> `runtime/auth/` (thêm credential oc-key-3 vào routing pool, lệch round-robin
> và cooldown assertions). Sau khi xóa file (kèm `DELETE auth-files`) và chạy
> lại với auth-dir sạch: 70/0/2 — không phải regression.

SKIP duy nhất: **E17c** (deleted-instance revival) — đã cover ở T15e/e2/e3/e4
trong `integration.sh`, không lặp lại trong stability suite.

## Matrix E1–E17

| # | Hạng mục | Kết quả | Evidence |
|---|---|---|---|
| E1 | 50 concurrent requests, mixed instances | PASS | 50×200, 0×5xx/timeout, p50=16.0ms max=29.9ms |
| E1b | Không cross-leak giữa instances | PASS | A=25 req chỉ oc/on-keys, B=25 chỉ pb-keys |
| E2 | 10 concurrent SSE streams | PASS | `data: [DONE]` ×10 |
| E2b | Upstream stream leak sau burst | PASS | `open_streams` → 0 trong ≤8s |
| E3 | Client abort mid-stream | PASS | 5 clients abort → upstream conn giải phóng ≤5s |
| E4 | Slow upstream (300ms/chunk) | PASS | 10 chunks SLOW_* + [DONE] trong ~3.0s, không batch |
| E5 | Hung non-stream upstream | PASS | client timeout rc=28, conn released, host vẫn serve m1=200 |
| E5b | Hung SSE stream (headers only) | PASS | abort → upstream conn released ≤8s |
| E6a | Single-key 429 → failover | PASS | oc-key-1 pinned 429, 8/8 retried, upstream429s=1, keys=[oc-k***1,2,3] |
| E6b | Mọi key 429 → exhausted | PASS | error envelope http=429 trong 12ms, không hang |
| E7a | Single-key 503 → retry | PASS | 8/8 succeed qua key healthy, upstream503s≥1 |
| E7b | Mọi key 503 → sanitized envelope | PASS | http=503, `provider-hub:` prefix, không leak key/raw body |
| E7c | Stream-open 502 | PASS | http=502 envelope error, không data chunks |
| E8 | TCP RST mid-stream | PASS | partial chunk + error frame, không [DONE], ~9ms |
| E8b | Conn released sau RST | PASS | `open_streams` → 0 ≤8s |
| E9 | Malformed SSE frame | PASS | verbatim + error close, 0 panic, host healthy |
| E10 | Truncated SSE EOF | PASS | fragment + `truncated mid-frame` error ~13ms |
| E11 | 200 + empty body | PASS | 502 `upstream_error` (không fake success) |
| E11b | Host sau empty-body error | PASS | m1 → 200 |
| E12 | Duplicate upstream model name | PASS | m1 ở 2 instance route đúng từng mock, không key leak |
| E13 | DELETE instance mid-stream | PASS | stream error-close sau 10 chunks, request mới → 400 |
| E14 | PUT keys rotation mid-burst | PASS | 16/16 ok, auths=[rot-***1→rot-***2], không leak |
| E15 | 20× catalog add/remove + refresh trong burst | PASS | refresh_fails=0, 12/12 ok, catalog nhất quán |
| E16 | PATCH config mid-burst | PASS | `configured_at` đổi, 12/12 requests pass |
| E17a | Restart: managed instance + minted creds | PASS | `ui-keep/m1` vẫn serve sau restart |
| E17b | Restart: disabled instance persist | PASS | models retracted, `disabled:true` giữ qua restart |
| E17c | Deleted instance revival | SKIP | covered by T15e family (integration.sh) |
| S-final | Panic sweep | PASS | 0 panic line mới trong host.log |

## Bugs đã tìm và fix (production code)

### BUG-E1 — 2xx + empty body forwarded as success
`internal/core/executor/executor.go`: upstream trả `200` với body rỗng được
forward nguyên trạng cho client — một "success" giả. Fix: body rỗng →
`502 upstream_error` không retryable, kèm base-url + model id.
Regression: `executor_test.go::TestExecuteEmptyBodyIsBadGateway`, E11.

### BUG-E2 — malformed/truncated SSE closed như success
`internal/core/executor/stream.go`: data frame không phải `[DONE]` và không
parse được JSON trước đây bị nuốt → stream đóng sạch như thành công; leftover
fragment ở clean EOF cũng bị drop. Fix: forward fragment verbatim (observability)
rồi emit error doc + `finish(error)` — không bao giờ silent-success cho dữ liệu
hỏng. Regression: `executor_test.go` (truncated EOF, unterminated [DONE],
malformed frame), E8/E9/E10.

### BUG-E3 — scalar `/api/balance` doc được chấp nhận
`internal/providers/ollamacloud.go`: `fetchBalance` chỉ check `json.Unmarshal`
không lỗi → `"error"`/`42` cũng "hợp lệ" và được embed vào `/status.quota` như
balance thật. Fix: probe phải là JSON object/array (document), scalar → error.
Regression: `balance_test.go::TestBalanceFailureModes`, `service_test.go::
TestFetchQuotaFailureModes` (scalar/malformed/empty/4xx/5xx → 502).

## Bug trong test harness (không phải production)

- `stability.sh` `stream_once` default `extra="${3:-'{"stream":true}'}"`: bash
  strip quote trong `${var:-word}` → `'{stream:true}'` → `jq --argjson` fail →
  payload rỗng → host trả `unknown provider for model ""` (E2/E7c/E8/E9/E10
  fail thật; E7c/E13 "PASS" là false-positive vì envelope lỗi khớp assertion
  lỏng). Sửa thành `${3:-{}}` + `stream:true` nằm sẵn trong payload template.
- `grep -c PAT … || echo 0` in `"0\n0"` khi 0 match (grep đã in `0` và exit 1)
  → vỡ arithmetic/`$((PANICS - PANICS_0))`. Thêm helper `gcount` dùng cho mọi
  counter.
- `timeout 8 curl …` trả rc=124 (timeout kill) thay vì 28 (curl --max-time) →
  E5 assertion sai; đổi sang `curl --max-time 8`.
- `oc-key-1` throttle + 1 request: round-robin có thể chọn ngay key lành →
  failover không được exercise (E6a). Burst 8 requests cho certainty.
- `on-key-1` không được pre-seed trên mock A (khác `oc-key-*`): E15 request
  `ollama-native/m1` → 401 nếu không `__debug/add_key` trước (cùng prerequisite
  T11).
- E14 PUT-rotate: reconcile mints file đồng bộ trong PUT, nhưng auth-index
  swap phía host là async — probe ngay sau PUT 200 có thể race lên credential
  cũ. Poll tới khi `rot-***2` thực sự serve (≤15s).
- Mock `m-status-N` trước chỉ áp cho non-stream; stream-open cũng là contract
  violation tương tự — mở rộng fixture cho `body.Stream` (E7c mới thực sự
  exercise upstream 502 tại stream-open).
- `TestInstanceQuotaPerKeyNoDoubling` (catalog): adapter `ollamaCloud` là
  registry singleton, cache balance per (url,key) TTL 1 phút → run thứ 2 của
  `-count=2` hit cache, `seen()` rỗng. Sửa bằng key suffix unique per run.

## Lane F — Quota & CountTokens semantics

| # | Hạng mục | Kết quả | Evidence |
|---|---|---|---|
| F1 | Per-key balance fetch, không doubling | PASS | `TestInstanceQuotaPerKeyNoDoubling`: 2 keys → 2 upstream calls riêng, entry per key chứa đúng doc của key đó; live: `__debug/balance_calls` không tăng khi đọc `/status` lần 2 trong TTL |
| F2 | Failure → per-entry error, không fabricate | PASS | `TestInstanceQuotaFailureReportsPerEntry`: 500 → `error` trên entry, không balance; `TestFetchQuotaFailureModes`: mọi mode → 502 `upstream_error` |
| F3 | Cache TTL | PASS | `TestBalanceErrorCacheAndTTL`: error cũng cache trong TTL (rate-limit endpoint 10 req/min); entry được re-fetch sau TTL |
| F4 | `/status` quota = verbatim upstream doc | PASS (note) | `quota.<masked>.balance` là raw doc của `/api/balance` — không estimate/aggregate; UI (ui.go) không render quota → không có trường hợp hiển thị sai |
| F5 | `CountTokens` là ước lượng | PASS (note) | `len(payload)/4`, `{input_tokens,total_tokens}` cùng giá trị — đã ghi trong `LIMITATIONS.md`, không phải tokenizer thật |

## File thay đổi (write-scope)

- `poc/tests/stability.sh` (mới — suite E1–E17 chính)
- `poc/mocks/main.go` — fixture `m-status-N` áp cho stream path; throttle per-key; per-key `key_balance_usd`; `__debug/balance_calls`
- `internal/core/executor/executor.go` — BUG-E1
- `internal/core/executor/stream.go` — BUG-E2
- `internal/providers/ollamacloud.go` — BUG-E3
- `internal/providers/balance_test.go` (mới — F1/F2/F3)
- `internal/core/catalog/dynamic_test.go` — InstanceQuota per-key + failure entry + key-suffix fix
- `internal/core/service_test.go` — FetchQuota failure modes → 502
- `internal/core/credsec_test.go` — `TestRotateSecretMidRequestBurst`
- `internal/core/executor/executor_test.go` — EOF/stream regression cho BUG-E2

## Còn lại / ghi nhận

- Không có panic nào trong suốt suite (panic sweep sạch).
- `CountTokens` estimate và `quota` verbatim doc là by-design — đã phản ánh
  trong `LIMITATIONS.md`; không cần thêm code change.
- DNS-rebinding caveat ở `ValidateUpstreamURL` và `.so` image-never-unload vẫn
  là limitation đã biết, không phát sinh thêm trong lane này.

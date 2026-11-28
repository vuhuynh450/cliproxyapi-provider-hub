# TESTING — provider-hub

## Lệnh chính

| Lệnh | Chạy gì |
|---|---|
| `make test` | `go test -race ./...` — unit tests (config, auth, catalog, executor, management, providers, cliproxy) |
| `make vet` | `go vet ./...` |
| `make integration` | build `.so` + `bash poc/run_poc.sh -so <root>/provider-hub.so -mode files` — full-stack trên host thật |
| `make integration MODE=save` | như trên với mode `save` (credential mint qua `host.auth.save` thay vì seed file) |
| `make smoke` | build `bin/hub-smoke` + chạy (cần mock upstream sẵn trên :9901) |
| `bash scripts/smoke_direct.sh` | tự build mock + hub-smoke, chạy non-stream + stream out-of-host |
| `make poc` | `bash poc/run_poc.sh` — harness với `.so` POC mặc định (xem `poc/README.md`) |
| `make build` | `CGO_ENABLED=1 go build -buildmode=c-shared -o provider-hub.so` |

Yêu cầu: Go ≥ 1.26 (`~/.local/go/bin` được `run_poc.sh` prepend vào PATH),
host binary `/tmp/opencode/cliproxy-8.0.35/cli-proxy-api` (override:
`CLIPROXY_BIN`).

## Unit tests

- `internal/core/config` — parse, kebab/snake alias, clamp, SSRF table
  (mocked resolver).
- `internal/core/auth` — sig/verify ring, secret file load/write (hex
  multi-line + raw 32-byte), file-name fingerprint, mask.
- `internal/core` — service: classify, reconcile (minted/prune/keeper),
  overlay merge + survive reconfigure, stale prune instance dropped,
  disabled sync, catalog push.
- `internal/core/catalog` — publishSet intersect/exclude/fallback,
  Dynamic sync/refresh/stale/OnChange.
- `internal/core/executor` — Prepare (instance resolve, trust check,
  model mismatch), RewriteModel, `NeedsSSEPrefix` path table, error
  mapping + Retry-After, stream pump (model rewrite, error doc, cancel).
- `internal/core/upstream` — HostHTTP envelopes (fake caller).
- `internal/management` — routes dispatch, `?id=`/`id` resolution,
  64KB cap, DisallowUnknownFields, redaction.
- `internal/providers` — adapters discovery/preparer/balancer qua
  `httptest` + `upstream.NewDirect`.
- `internal/cliproxy` — wire envelopes, dispatch methods.

## Integration — `poc/tests/integration.sh`

**Kết quả hiện tại: 62 PASS / 0 FAIL / 2 SKIP** (T13c, T13d — unit-covered;
xem `poc/RESULTS.md`).

Nhóm check (tên = `ok "Tx…"` trong script):

| Nhóm | Nội dung |
|---|---|
| T0 | sanity: mocks + host healthz (3) |
| T1 | `/v1/models` chứa `ollama-cloud/m1,m2` + `provider-b/m1` |
| T2 | routing `ollama-cloud/m1` → :9901; không cross-leak :9902 (a,b,c) |
| T3 | routing `provider-b/m1` → :9902; không cross-leak :9901 (a,b,c) |
| T4 | round-robin 2 key (4 request → 2×`oc-key-1` + 2×`oc-key-2`) |
| T5 | 429 → cooldown/failover key khác; per-(auth,model) cooldown (a,b,c) |
| T6 | SSE streaming `data:` + `[DONE]`; upstream thấy stream (a,b) |
| T7 | runtime auth-file drop → `m3` publish ~1s + callable (a,b) |
| T8 | `/status` 200 JSON; không leak raw key; `/ui` public HTML (a,b,c) |
| T9 | key bound instance khác không bao giờ chạm upstream đó |
| T10 | dynamic discovery: include-list filter, add `m4`, `catalog_rev` push, retract, removed→400 (a0,a,a2,b,c,c2) |
| T11 | ollamacloud: `/api/tags` publish, tools pass, role:tool, `include_usage` inject, `/api/show` enrich, `/api/balance` quota (a0,a,b,c,d,e,f) |
| T12 | Provider Manager: GET /instances, 401 unauthed, SSRF rejects (×3), masking, add→publish→call, disable/enable (kể cả config-owned), delete (a0,f,e1,e2,e3,g,a,a2,a3,b,c,h,h2,d) |
| T13 | stream model rewrite; mid-stream error frame (không `[DONE]` giả); SKIP: `/v1/responses`+`/v1/messages` path, host reload giữ UI-instances (a,b,b2,c,d) |
| T14 | concurrency 24 req (0 cross-leak, cả 2 key), client-abort → upstream close, `plugin.reconfigure` thật qua PATCH config, invalid reconfigure → retract+restore, `count_tokens`, `quota.fetch` (a,a2,a3,b,c,c2,d,d2,e,f) |
| T18 | usage analytics: status healthy, non-stream 3/3/6, stream count-once, fallback 1req/2att/1missing, CSV headers/BOM/no-secrets, validation 400/404-or-405 (a–f) |

Kết quả gần nhất (v0.8.0, host 8.1.4 PoC): `integration.sh` **106 pass /
2 fail / 1 skip** — 2 fail là flake fixture `cc-pause` stateful (T17m1,
T17e — documented, mock :9903 giữ state giữa các run; T17e cũng có thể
fail do mock plan giữ `pro` từ run trước), skip T13d có chủ đích.
`staging.sh` **12/12** (S1–S7 + S-final no panic).

Harness env: `HOST_PORT=18317`, `MOCK_A/B`, `CLIENT_KEY=poc-client-key`,
`MGMT_KEY=poc-mgmt-key`, `AUTH_DIR`, `RUNTIME_DIR`, `RUNTIME_POLL=60`,
`PLUGIN_WAIT=30`.

### Usage analytics tests (v0.8.0)

- Unit: `go test ./internal/core/usage` (normalize/store/query/collector/
  csv/concurrency; `-race` cho 50-goroutine).
- Router: `go test ./internal/core/router -run Usage` (scenarios A–H:
  single, fallback, both-attempts, cached+reasoning, stream
  usage-only/cumulative/fragmented/missing/cancel/error/duplicate,
  snapshot identity, nil observer).
- Management: `go test ./internal/management -run 'Usage'` (7 route,
  filter/timezone/cursor validation, CSV headers/too-large, backend
  unavailable).
- UI helpers: `node poc/tests/ui_usage.mjs` (45 cases: token format,
  range params, color hash, CSV filename, payload shapes).
- Embedded layout: `node poc/tests/ui_layout_shell.mjs` (412 checks —
  framed shell giả lập CPAMC, scroll owner/chrome band/full-width/no
  overflow trên 6 viewport, framed+standalone, light+dark; cần Playwright
  và PoC host :18317).
- Canonical model IDs: `node poc/tests/ui_canonical_ids.mjs` (Routing
  Card chỉ 1 canonical `smart/<alias>` + Copy, không legacy section/count;
  usage tab không còn text `<inst>/smart/`; cần Playwright + PoC host).
- Integration: `T18a–f` trong `poc/tests/integration.sh` chạy trên host
  PoC + mocks (yêu cầu plugin v0.8.0+). Chạy **tuần tự** — không chạy 2
  `go test` cùng lúc (`TestConnectCallbackErrorBody` bind `:5959` có
  thể flake, retry xanh).

## `poc/run_poc.sh` modes

```sh
bash poc/run_poc.sh                        # files mode + POC .so mặc định
bash poc/run_poc.sh -mode save             # auth-dir trống → plugin phải tự mint
bash poc/run_poc.sh -so ./provider-hub.so  # dùng .so chỉ định (= make integration)
bash poc/run_poc.sh --no-tests --keep-up   # stack còn chạy để debug tay
```

- `files`: seed 3 auth file trước khi host start (watcher→`auth.parse`).
- `save`: auth-dir trống; plugin mint qua `host.auth.save`.
- `.so` mặc định = `poc/plugin/provider-hub.so` (POC artifact read-only —
  T10–T14 sẽ SKIP vì nó thiếu discovery/management). Production test luôn
  qua `make integration`.

## Mock upstreams (`poc/mocks`)

`mock-upstream -name mock-ollama-cloud -port 9901 -keys oc-key-1,oc-key-2,oc-key-3 -models m1,m2,m3`
và `mock-provider-b :9902 -keys pb-key-1 -models m1`.

Debug endpoints (không auth — chỉ loopback test):

| Endpoint | Tác dụng |
|---|---|
| `GET /__debug/requests` | log request đã thấy: `{path, auth (masked), status, body}` |
| `POST /__debug/reset` | xóa request log + counter 429 |
| `POST /__debug/add_model {"name","capabilities"[],"hidden"}` | thêm model (hidden = servable nhưng không quảng cáo) |
| `POST /__debug/remove_model {"name"}` | xóa |
| `POST /__debug/add_key {"key"}` | thêm key hợp lệ runtime |
| `GET /__debug/open_streams` | `{open_streams: n}` — SSE handler đang sống |
| `GET /healthz` | liveness |

Fixture triggers: `__force429__`, `__force429_key__:<key>` trong
message content → 429 một lần/key; `m-429` model; `m-stream-err` (error
giữa stream), `m-stream-hang`, `m-stream-slow` (20 chunk × 500ms).

## Smoke out-of-host — `cmd/hub-smoke`

```sh
make smoke ARGS='-base-url http://127.0.0.1:9901 -key oc-key-1 -model m1'
bin/hub-smoke -stream   # stream path
```

`hub-smoke` dựng `core.Service` với `upstream.NewDirect` (net/http thật,
không qua host). Trong process `.so` thật có thể ép cùng transport bằng
`PROVIDER_HUB_TRANSPORT=direct` (chỉ dùng để debug — production đi qua
`host.http.*`).

## Thêm test mới

- **Unit**: file `*_test.go` cạnh code; dùng `httptest` /
  `upstream.NewDirect` cho adapter, fake `Host`/`Deps` cho service.
  Helpers đã có trong các test hiện tại — copy pattern gần nhất.
- **Integration**: thêm block `T*` trong `poc/tests/integration.sh` theo
  pattern `ok "Txx …"` / `bad "Txx" "lý do"` / `skip "Txx" "điều kiện"`;
  dùng helpers `chat`, `chat_headers`, `models_list`, `json_has_model`,
  `dcount/dkeys/dstatuses/dreset`, poll `seq 1 $RUNTIME_POLL` thay vì
  sleep cố định cho async paths.
- ⚠️ **Xóa auth file đúng cách**: host re-materialize file đã đăng ký sau
  `rm` thuần → phải `DELETE /v0/management/auth-files?name=<file>` (helper
  `del_auth_file`) rồi mới `rm`.

# Smart Model Routing — Nghiên cứu tính khả thi trên CLIProxyAPI Plugin SDK

Ngày: 2026-11-26
Baseline nghiên cứu: `router-for-me/CLIProxyAPI` tag **v8.0.35** (commit `ae3ee3be`, checkout `/tmp/opencode/research/sdk/CLIProxyAPI`)
Đối chiếu production: **v8.1.4** (commit `38fe929`, checkout `/tmp/opencode/research/sdk/CLIProxyAPI-v8.1.4`)
Tài liệu nền: `docs/research/RESEARCH-SDK.md` (schema, lifecycle, capability tổng quan — không lặp lại ở đây)

---

## 1. Kết luận

**GO cho Phase 1 PoC**, với kiến trúc bắt buộc là **plugin executor riêng nhận virtual models qua `model.route → self`** (hoặc đăng ký per-auth qua `model.for_auth`). KHÔNG thể gộp vào provider-hub hiện tại trên host production v8.1.4 (xem §7 — regression scope gate).

Bốn trụ cột SDK đã verify trực tiếp từ source:

| Trụ cột | Trạng thái | Evidence |
|---|---|---|
| `host.model.execute` / `execute_stream` + `stream_read`/`stream_close` đi qua conductor (auth selection, cooldown, retry) | ✅ Đầy đủ | `internal/pluginhost/host_callbacks.go:407-433`, `host_model_stream_callbacks.go:11-56`, `sdk/api/handlers/handlers_execution.go:47-120` |
| `model.route` với `TargetKind=self`/`executor`/`provider`, model rewrite `TargetModel` | ✅ Đầy đủ | `sdk/pluginapi/types.go:632-660`, `internal/pluginhost/model_router.go:51-75`, `executor_route.go:22-60` |
| Đăng ký model vào `/v1/models` (`model.static` hoặc `model.for_auth`) | ✅ Có 2 đường | `internal/pluginhost/adapters.go:232-301` (static), `:337+` (for_auth), `adapters_executors.go:196-201` |
| Chặn đệ quy (plugin tự gọi lại chính nó) | ✅ Có sẵn | `host_callbacks.go:~415-425` (`SkipInterceptorPluginID` + `SkipRouterPluginID`), `sdk/api/handlers/handlers_context.go:103-112` |

Blocker chính (chi tiết §8):

1. **v8.1.4 thắt scope gate**: plugin có `auth_provider` chỉ đăng ký static models khi `executor_model_scope=static` thuần → provider-hub (auth_provider + `scope=oauth`) **không thể** vừa giữ OAuth models vừa làm route target `self`/`executor` trên host production. Bắt buộc plugin thứ hai, hoặc dùng đường `model.for_auth`.
2. **`retry_after` không tồn tại** trong error envelope; stream error bị flatten thành string.
3. Cancellation của `host.model.execute_stream` **bị detach** khỏi ctx của plugin — plugin phải tự quản `stream_close`.
4. Virtual model **không được đăng ký trong registry** mà route qua `TargetKind=self` thì vẫn hoạt động (router chạy trước provider resolution), nhưng không có trong `/v1/models` — phải kết hợp `model.static`/`model.for_auth` để hiển thị.

---

## 2. Wire schema: `host.model.execute*` (plugin → host)

Toàn bộ struct: `sdk/pluginapi/types.go`. Method names: `sdk/pluginabi/types.go:101-104`.

### 2.1 `host.model.execute` — non-streaming

Request `HostModelExecutionRequest` (`types.go:680-706`):

```json
{
  "entry_protocol":   "openai",          // format client gửi vào
  "exit_protocol":    "gemini",          // format provider đích (host translate)
  "model":            "gemini-3-pro",    // model THẬT — phải resolve được provider
  "stream":           false,             // BẮT BUỘC false cho execute
  "body":             "<raw JSON bytes>",
  "headers":          {"k": ["v"]},
  "query":            {"k": ["v"]},
  "alt":              "",
  "forced_provider":  "gemini",          // pin provider, bỏ qua resolve từ model
  "auth_id":          "auth-file-id",    // pin credential cụ thể (WithPinnedAuthID)
  "proxy_url":        "",
  "path":             ""
}
```

Response `HostModelExecutionResponse` (`types.go:709-716`): `{status_code, headers, body}` — body là response đã translate sang `entry_protocol`.

Host-side impl `callHostModelExecute` (`host_callbacks.go:407-433`):

- Reject nếu `req.Stream == true` (phải dùng `execute_stream`).
- Resolve `HostCallbackID` → pluginID của caller → set `SkipInterceptorPluginID` + `SkipRouterPluginID` trên nested request → **router/interceptor của chính plugin đó không chạy lại** (chống đệ quy). Các plugin router *khác* vẫn được hỏi (`RouteModelExcept`, `handlers_routing.go:334`).
- Gọi `executor.ExecuteModel` = `BaseAPIHandler` (wired qua `SetModelExecutor`, `internal/api/server.go:203`).

Đường đi bên trong (`executeWithAuthManagerFormats`, `handlers_execution.go:47-120`):

```
applyModelRouter (skip caller) → providersForExecution → AuthManager.Execute (conductor:
auth selection, eligibility, cooldown check, retry) → executor thật → translate response
```

→ `forced_provider` pin provider (`handlers_routing.go` providersForExecution), `auth_id` → `WithPinnedAuthID` (`model_execution.go:118`, `handlers.go:276-277` → `PinnedAuthMetadataKey`, `conductor_execution.go:1706`).

### 2.2 `host.model.execute_stream` + `stream_read` + `stream_close` — pull model

`callHostModelExecuteStream` (`host_model_stream_callbacks.go:11-56`):

- Yêu cầu `req.Stream == true`.
- **Detach cancellation**: `context.WithoutCancel(callbackCtx)` — client/outer-RPC cancel KHÔNG cancel upstream stream. Stream sống theo lifetime của callback context; plugin phải `stream_close` khi xong hoặc khi client ngắt.
- Trả `HostModelStreamResponse` (`types.go:719-730`): `{status_code, headers, stream_id}`.

`host.model.stream_read` request `{stream_id}` → response `HostModelStreamReadResponse` (`types.go:733-748`):

```json
{"payload": "<bytes>", "error": "<string>", "done": true}
```

`host.model.stream_close` request `{stream_id}` → close + cancel upstream.

Cơ chế callback ID (`rpc_client.go:398-403`, `rpc_client_stream.go:17-42`): mọi RPC host→plugin (executor.execute*, model.route, interceptors, management, quota…) đều mở `host_callback_id` context. Với `executor.execute_stream` context **giữ mở tới khi stream kết thúc** (`cleanupWhenStreamDone`) → plugin có thể gọi `host.model.execute_stream` + `stream_read` + `host.stream.emit` trong suốt RPC stream của mình. v8.1.4 thêm kiểm tra ownership (callback ID phải thuộc đúng plugin/instance đang gọi — `host_model_stream_callbacks.go` diff) → không ảnh hưởng use-case này.

Field `host_callback_id` nằm trên request envelope của mọi RPC (`internal/pluginhost/rpc_schema.go:62-138` — executor, model.route, interceptors, auth.login…). Provider-hub cần đọc field này và echo lại trong mọi `host.*` outbound call (xem `internal/cliproxy/bridge.go` hiện tại).

### 2.3 Error envelope

`Envelope` (`sdk/pluginabi/types.go:~120-130`):

```json
{"ok": false, "result": null,
 "error": {"code": "string", "message": "string", "retryable": true, "http_status": 429}}
```

- **Không có `retry_after`/`Retry-After` field nào** trong envelope (`grep retry_after` trên `sdk/pluginabi` + `sdk/pluginapi` → chỉ có `HostAuthFileEntry.next_retry_after` ở `types.go:797-798`).
- HTTP-status error từ `ExecuteModel` map qua `clienterror.HTTPStatusFromError` (`internal/clienterror/client_error.go:40-68`; `context.Canceled` → 499) → `http_status` + `retryable` (429/5xx).
- Stream error qua `stream_read` chỉ còn `error: "<string>"` — `ModelExecutionStreamError` (status_code/headers) bị **flatten thành string** trước khi qua ABI → không parse được cấu trúc.
- Muốn biết `retry_after` của upstream: đọc header `Retry-After` trong `HostModelStreamResponse.headers` / `HostModelExecutionResponse.headers`, hoặc `HostAuthFileEntry.next_retry_after` qua `host.auth.list`.

### 2.4 Các host callback phụ trợ

| Method | Schema | Host impl | Ghi chú |
|---|---|---|---|
| `host.auth.list` | → `{files: [HostAuthFileEntry]}` | `auth_callbacks.go` | Entry: `auth_index/id/provider/label/disabled/unavailable/next_retry_after` (`types.go:760-821`) — quota awareness ở mức auth |
| `host.auth.get` | `{auth_index}` → `{auth_index,name,path,json}` | `auth_callbacks.go:29-34` | Đọc file auth thô |
| `host.auth.get_runtime` / `host.auth.save` | `types.go:824-861` | `auth_callbacks.go` | Runtime state + persist |
| `host.affinity.lookup` | `types.go:871-893` | `host_callbacks.go` | Session affinity |
| `host.routing.reset_cooldown` | `{auth_index}` → `{auth_index, models[]}` | `routing_callbacks.go:16-48` | Gọi `manager.ResetQuota(WithSkipPersist, auth.ID)` — clear quota + cooldown routing state của 1 auth |
| `host.stream.emit` / `host.stream.close` | `{stream_id, chunk}` | `host_callbacks.go:~140-165` | Push chunk ra client trong `executor.execute_stream` |
| `host.http.do` / `do_stream` / `stream_read` / `stream_close` / `operation_open` / `cancel` | `types.go` | `host_callbacks.go` | HTTP bridging qua host transport |
| `host.log` | `{level, message, fields}` | `host_callbacks.go` | Log vào host logger |

---

## 3. `model.route` semantics

`RouteModelExcept` (`model_router.go:~30-75`): host gọi `RouteModel` của mọi plugin có `model_router` capability theo priority, **skip `SkipRouterPluginID`** (caller của nested `host.model.execute`). Router đầu tiên trả `Handled=true` + target hợp lệ thắng.

`ModelRouteResponse` (`types.go:648-660`):

| Field | Ý nghĩa |
|---|---|
| `Handled` | false → host thử router tiếp theo |
| `TargetKind` | `self` (executor của chính router), `executor` (plugin khác), `provider` (built-in conductor path) |
| `Target` | pluginID (self/executor) hoặc provider key |
| `TargetModel` | rewrite model khi `provider` — đường "dumb rewrite" không cần executor |
| `Reason` | diagnostic |

Validation (`model_router.go:56-72`):

- `provider` → `HasBuiltinProvider(Target)` → `providersForExecution` dùng provider đó + `TargetModel` (conductor đầy đủ: auth, cooldown, retry).
- `self`/`executor` → `executorPluginReady` (`executor_route.go:22-60`) kiểm tra: có executor cap, provider resolve được, **`executorScopeAllowsStaticModels`**, format tương thích (`supportsExecutorFormats`). Fail → treated unhandled → router priority thấp hơn.
- Execution: `executeWithPluginExecutor` (`handlers_execution.go:56-57`) → `ExecutePluginExecutor(WithAttribution)` — **auth=nil, bypass conductor hoàn toàn** (`executor_route.go` "executes a request … without changing the requested model"). Plugin executor nhận `ExecutorRequest` với `Model` = tên virtual gốc.

Timing: `applyModelRouter` chạy **trước** `providersForExecution` (`handlers_execution.go:51` vs `:59`) → router claim được cả model chưa đăng ký registry (nhưng model đó không có trong `/v1/models`).

---

## 4. Đăng ký model vào `/v1/models` — 2 đường

Registry (`internal/registry/model_registry.go`): `RegisterClient(clientID, provider, models)` → `GetAvailableModels(handlerType)` gom mọi clientModels → `/v1/models` (và các format endpoint tương ứng).

### 4.1 `model.static` (ModelProvider.StaticModels / ModelRegistrar)

`Host.RegisterModels` (`adapters.go:232-301`): chỉ gọi `model.static`/`model.register` khi `executorScopeAllowsStaticModels(caps)` → gom models vào `modelRegistrations` → `RegisterClient(clientID=plugin-provider-key, provider, models)` (`adapters_executors.go:196-201`).

Model đăng ký static **không gắn auth** → khi request tới trực tiếp (không qua router), conductor `pickNext`/`pickNextMixed` đòi auth của provider đó → `auth_not_found` (`conductor_selection.go:2176-2214`). ⇒ **Bắt buộc kèm `model.route` → self** để claim request trước khi tới conductor.

### 4.2 `model.for_auth` (ModelProvider.ModelsForAuth)

`adapters.go:337+`: gọi `model.for_auth` cho từng auth bound tới plugin (chỉ khi `executorScopeAllowsOAuthModels`) → models đăng ký dưới `clientID=auth.ID` → request trực tiếp đi conductor bình thường: auth đó được chọn, executor adapter gọi `executor.execute` về plugin kèm auth. Đây là đường provider-hub đang dùng (scope `oauth`).

### 4.3 Scope gate — v8.0.35 vs v8.1.4 (QUAN TRỌNG)

v8.0.35 (`adapters.go:36-61`):

```go
normalizedExecutorModelScope: empty → Both
executorScopeAllowsStaticModels: scope ∈ {static, both}
executorScopeAllowsOAuthModels:  scope ∈ {oauth, both}
```

v8.1.4 (`adapters.go:38-70` + `auth_provider.go:150-158` + comment `sdk/pluginapi/types.go:113-118`):

```go
executorScopeAllowsStaticModels:
    if hasAuthProviderCap(caps): return scope == Static   // "both" KHÔNG còn đủ!
    return scope ∈ {static, both}
executorScopeAllowsOAuthModels: scope ∈ {oauth, both}     // "static" loại OAuth
```

=> Trên v8.1.4, plugin có `auth_provider`/`auth_providers` **không thể** vừa có static catalog vừa có OAuth models: `static` mất OAuth, `both`/`oauth` mất static + mất tư cách `model.route` target self/executor (`executorPluginReady` dùng cùng gate). Đây là **regression cố ý** (comment: "only ExecutorModelScopeStatic registers an unauthenticated static model client").

Schema drift khác v8.0.35 → v8.1.4 (`sdk/pluginabi/types.go` diff):

- `SchemaVersion` 6 → ≥10: v7 interceptor omit-body, v8 `request.patch_body_*` raw-byte patching, v9 multi-provider catalogs trong 1 response, v10 `executor_auth_providers` (Home-path: host-selected auth đưa vào plugin executor — chỉ khi `Manager.HomeEnabled()`, xem `executor_route.go:125-160`, `conductor_selection.go` `pickNextViaHome`).
- Method mới: `request.patch_body_before/after`, `scheduler.continuity`.
- `handlers_routing.go`: `RegisteredModelProviders` (exact route ưu tiên base-model inference); `host_model_stream_callbacks.go`: callback-ID ownership check; `model_stream_bridge`/`rpc_client` chuyển `encoding/json` → `MoeForge/moego/json` (không đổi wire).

---

## 5. Conductor path khi nested `host.model.execute`

`AuthManager.Execute` (`conductor_execution.go:122+`): normalize providers → (Home path nếu bật) → vòng `executeMixedOnce` với scheduler chọn auth (`pickNextMixed*`, `conductor_selection.go:2100-2360`):

- Auth eligibility: `disabled`, cooldown (`availableAuthsForSelector`), `authSupportsRouteModel` (model phải đăng ký cho auth đó — ngoại lệ có đường fallback), `pinnedAuthID` (từ `auth_id`), eligibility theo request.
- Provider key của auth: `executorKeyFromAuth` (`conductor_execution.go:1802+`) — auth provider-hub map thẳng về provider key của plugin executor → conductor dispatch RPC `executor.execute` về đúng plugin sở hữu credential.
- Không có auth nào cho provider → `Error{Code: "auth_not_found"}`; không có executor → `executor_not_found`; không provider → `provider_not_found` (400-style qua clienterror).

Nested-execution guard (`handlers_context.go:23-66, 103-112`): `markNestedExecution`/`withNestedExecutionTracker` tránh usage-report lặp; `preparedModelRouteFromContext` bỏ qua outer route khi skip set.

---

## 6. Feasibility theo yêu cầu Smart Routing

| Yêu cầu | Khả thi | Cơ chế | Caveat |
|---|---|---|---|
| Virtual model trong `/v1/models` | ✅ | `model.static` (cần router claim) hoặc `model.for_auth` (đi conductor) | static-only kèm `auth_not_found` nếu router miss; for_auth gắn model vào auth mượn |
| Forward tới model thật, mọi provider | ✅ | `host.model.execute` / `execute_stream` + `forced_provider`/`auth_id` | `model` phải là model THẬT resolve được — map virtual→real trong plugin |
| Streaming end-to-end | ✅ | `host.model.execute_stream` → poll `stream_read` → `host.stream.emit` | Pull model; cancel detached → phải `stream_close` chủ động; thêm 1 hop JSON-RPC mỗi chunk |
| Cross-protocol (openai in → gemini out) | ✅ | `entry_protocol`/`exit_protocol` — host translate cả 2 chiều | Plugin phải khai `executor_input/output_formats` khớp |
| Retry/fallback nội bộ plugin | ✅ | Loop `host.model.execute*` trên nhiều auth/provider; lỗi structured (`http_status`, `retryable`) cho non-stream | Stream error là string — fallback sau khi stream đã emit chunk là không an toàn (đã gửi client) |
| Reasoning/thinking override | ✅ | Plugin sửa `body` raw JSON trước khi forward (host không expose knob riêng) | Payload edit thủ công trong plugin executor |
| Quota/cooldown awareness | ⚠️ Một phần | `host.auth.list` (disabled/unavailable/next_retry_after) + `auth_id` pin + `host.routing.reset_cooldown` | Không có API "pick best auth" — plugin tự implement selection hoặc để conductor chọn (bỏ `auth_id`) |
| Tránh đệ quy | ✅ | Host tự set `SkipRouterPluginID`/`SkipInterceptorPluginID` | Chỉ skip plugin GỌI; router khác vẫn chạy (by design) |
| Hot-reload catalog | ✅ | `plugin.reconfigure` + `model.static`/`for_auth` re-publish (epoch-fenced registry) | — |

---

## 7. Kiến trúc đề xuất

### Phương án A — plugin router riêng (khuyến nghị cho host v8.1.4)

Plugin `.so` mới `cliproxy-smart-router`, capabilities:

```yaml
executor: {}                      # ProviderExecutor
executor_model_scope: both        # không auth_provider → both OK cả 2 version
model_provider: {}                # model.static → catalog virtual models
model_router: {}                  # model.route → self cho mọi smart-*
```

Luồng: `smart-sonnet` trong `/v1/models` (static, provider=smart-router) → client request → `model.route` trả `{handled, target_kind: self}` → `executeWithPluginExecutor` (auth=nil) → `executor.execute` RPC → plugin map `smart-sonnet` → chiến lược → `host.model.execute*` (model thật, forced_provider/auth_id tùy chọn) → conductor → provider-hub executor (cho custom providers) hoặc built-in executor.

Ưu: không đụng provider-hub, đúng semantics (không mượn auth), chịu được scope gate v8.1.4.
Nhược: process/binary thứ hai; stream qua 2 lớp RPC.

### Phương án B — `model.for_auth` trong provider-hub (không cần plugin mới, ít thay đổi nhất)

`model.for_auth` trả thêm `smart-*` cho mỗi auth → request đi conductor bình thường với auth đó → `executor.execute` phân nhánh theo prefix `smart-`.

Ưu: zero capability change, chạy được cả v8.0.35 lẫn v8.1.4.
Nhược: model "mượn" auth — cooldown/usage của `smart-*` dính vào auth thật; auth bị disable → model biến mất; auth_selected metadata sai lệch; KHÔNG có lớp route sạch.

### Phương án C — `model.route` + `TargetModel` rewrite (chỉ cho dumb alias)

Router trả `{handled, target_kind: provider, target: "gemini", target_model: "gemini-3-pro"}` → conductor xử lý. Không qua executor → không có fallback/stream logic riêng. Chỉ đáng dùng nếu Phase 1 chỉ cần alias tĩnh.

### Không khả thi trên v8.1.4

- Provider-hub tự route `self`/`executor` + giữ OAuth providers: `executorPluginReady` fail ở mọi scope (`static` mất OAuth models; `oauth`/`both` mất static readiness). Chỉ dùng được trên v8.0.35 với `scope=both`.

---

## 8. Blockers & risks

| # | Vấn đề | Mức | Mitigation |
|---|---|---|---|
| B1 | v8.1.4 scope gate loại `both` khỏi static khi có auth_provider | Cao, chắc chắn | Phương án A (plugin riêng) hoặc B (for_auth) |
| B2 | Envelope không có `retry_after`; stream error flatten string | Trung | Parse `Retry-After` header; `host.auth.list.next_retry_after`; coi stream-error là fatal tới client |
| B3 | `execute_stream` detach cancel | Trung | Plugin quản lifecycle stream_id; close khi client cancel (host `request.complete`/stream end) |
| B4 | Static model không có auth → `auth_not_found` nếu router miss/disable | Trung | Router phải claim mọi `smart-*`; trả `Handled=false` chỉ khi chắc host resolve được |
| B5 | Mỗi nested execute = full RPC + conductor retry lồng retry plugin | Thấp-Trung | Plugin retry thận trọng (idempotent), tránh nhân số attempt |
| B6 | `host.model.execute` trên model của plugin khác → router plugin đó vẫn được hỏi | Thấp | Chỉ forward tới model thật đã đăng ký provider thường |
| B7 | `SchemaVersion` host v8.1.4 (≥10) vs plugin khai 6 — forward-compat OK, nhưng `ExecutorAuthProviders`/multi-catalog chỉ có khi nâng schema | Thấp | Giữ schema 6 cho PoC; đánh giá nâng khi cần v9/v10 |
| B8 | PoC binary v8.0.35 đã xóa (`/tmp/opencode/cliproxy-8.0.35/cli-proxy-api`) | Thấp | `poc/host/start_host.sh` hỗ trợ `CLIPROXY_BIN`; rebuild từ checkout `/tmp/opencode/research/sdk/CLIProxyAPI` hoặc dùng binary v8.1.4 |

---

## 9. Checklist PoC Phase 1 (Phương án A)

1. Plugin mới `cliproxy-smart-router`: `plugin.register` khai `executor` + `model_provider` + `model_router`, `executor_model_scope: "both"`, `schema_version: 6`, `executor_input_formats`/`output_formats` = entry protocol hỗ trợ.
2. `model.static` trả `[{id: "smart-sonnet", owned_by: "smart-router", ...}]`.
3. `model.route`: `model` prefix `smart-` → `{handled: true, target_kind: "self"}`; ngược lại `handled: false`.
4. `executor.execute` (req.Model=`smart-sonnet`, có `host_callback_id`): map strategy → gọi `host.model.execute` `{model: <real>, forced_provider?, entry_protocol/exit_protocol từ request, body đã chỉnh}`. Parse envelope → trả `ExecutorResponse`.
5. `executor.execute_stream`: `host.model.execute_stream` → vòng `stream_read` → `host.stream.emit` từng chunk → `stream_close` trong defer.
6. Verify: `GET /v1/models` có `smart-sonnet`; `POST /v1/chat/completions` `model=smart-sonnet` trả completion thật; stream SSE hoạt động; tắt auth đích → fallback credential khác; log `reason`/attempt.
7. Config host: thêm `plugins:` entry thứ hai trỏ tới `.so` mới trong `/opt/docker/cliproxyapi/config.yaml`.

## 10. Câu hỏi mở

- `ExecutorAuthProviders` (schema v10, Home path) có thay thế được Phương án A trên v8.1.4 không — cần kiểm chứng `Manager.HomeEnabled()` trên deployment thật (mặc định?).
- Khi plugin executor nhận request qua route `self`, `ExecutorRequest` mang những metadata nào (headers, session) — kiểm chứng trong PoC.
- Overhead latency của 2-hop RPC streaming (host→router→host→provider-hub) — đo trong PoC trước khi GO Phase 2.

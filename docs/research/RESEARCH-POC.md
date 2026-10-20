# RESEARCH-POC — provider-hub: 1 `.so`, nhiều upstream, conductor native

Repo: `/tmp/opencode/research/sdk/CLIProxyAPI` @ tag **v8.0.35** (commit `ae3ee3be`).
Mẫu: `cliproxyapi-ollama-plugin` @ `deec399`, `opencode-go-cliproxyapi` @ `e8d3e36`.

Legend: **[V]** verified-src (file:line) · **[I]** inferred (suy luận từ code, chưa thấy đường dẫn trực tiếp) · **[U]** unverified.

---

## Q1 — Auth ingestion

### a) `auth.parse` được gọi khi nào [V]

`auth.parse` (RPC `auth.parse`) chỉ có **1 entry point duy nhất: file `.json` trong `auth-dir`**.

- Scan: `FileTokenStore` walk `auth-dir`, chỉ file `*.json` (`sdk/auth/filestore.go:184-194` — `filepath.WalkDir` + `strings.HasSuffix(name, ".json")`).
- Với **mọi file** parse được, host trích `metadata["type"]` làm provider rồi gọi plugin parser (`filestore.go:250-267`):
  ```go
  provider, _ := metadata["type"].(string)
  auths, handled, errParse := parsePluginAuthFile(parser, pluginapi.AuthParseRequest{
      Provider: provider, Path: path, FileName: s.idFor(path, baseDir), RawJSON: data})
  ```
- Request fields: `AuthParseRequest{Provider, Path, FileName, RawJSON}` (`sdk/pluginapi/types.go:255-265`).
- Dispatch plugin: nếu `req.Provider` non-empty → chỉ plugin có `auth.identifier == provider` được gọi (`internal/pluginhost/auth_provider.go:194-204`); nếu empty → thử lần lượt mọi plugin auth_provider (`:205-212`). `req.Provider` rỗng được fill = identifier plugin trước khi gọi (`callParseAuths` `auth_provider.go:239-241`).
- **Watch**: fsnotify watcher trên `authDir`, ops Create/Write/Remove/Rename (`internal/watcher/events.go:36,74`); file mới/đổi → re-parse → `auth.parse` chạy lại (`internal/watcher/auth_file_snapshot.go:22`, `dispatcher.go:148` dùng `w.pluginAuthParser`). Remove/Rename → `AuthUpdateActionDelete` → `applyCoreAuthRemoval` (`service_auth.go:200-236` → `:634-650`).
- `host.auth.save` cũng đi qua cùng pipeline parse (xem b).
- Không có "gọi lại định kỳ" ngoài watcher + `auth.refresh` (refresh token path, khác với parse).

Post-parse host tự áp dụng trên mỗi auth trả về (`filestore.go:267-310`): `disabled`, `proxy_url`, `prefix`, weight (`ApplyAuthWeightMetadata`), priority (`ApplyAuthPriorityMetadata`), custom headers (`ApplyCustomHeadersFromMetadata`); set `Attributes[path|source|source_backend=file]`; `MarkPluginVirtualAuth` khi `Auths` > 1.

### b) `host.auth.*` [V]

Signature (dispatch `internal/pluginhost/host_callbacks.go:169-185`; impl `auth_callbacks.go`):

| Method | Request | Response | Ghi chú |
|---|---|---|---|
| `host.auth.list` | `{}` | `{"files": [HostAuthFileEntry]}` — entry: `id, auth_index, name, provider/type, label, status, disabled, unavailable, runtime_only, success, failed, recent_requests, email, project_id, priority, note, base_url, websockets, path, size, mod_time, last_refresh, next_retry_after` (`buildHostAuthFileEntry` `auth_callbacks.go:469-575`) | Từ `manager.List()` khi manager có; fallback đọc disk |
| `host.auth.get` | `{"auth_index": "..."}` | `{auth_index, name, path, json}` | `auth_index` = `auth.Index` (EnsureIndex); trả **raw JSON file vật lý** — auth không có file → lỗi (`authPhysicalJSONByIndex` `:219-252`) |
| `host.auth.get_runtime` | `{"auth_index": "..."}` | `{"auth": HostAuthFileEntry}` | runtime info, kể cả runtime_only |
| `host.auth.save` | `{name, json}` | `{name, path}` | **BẮT BUỘC ghi file `.json` vào auth-dir** (`validateHostAuthSaveRequest` `:272-295`: tên phải kết thúc `.json`, không chứa `/\`) → `saveAuthFile` `:297-313` = `os.WriteFile(0600)` + `upsertAuthRecordsForPath` |
| `host.auth.delete` | — | — | **KHÔNG TỒN TẠI** (không có trong dispatch `host_callbacks.go:147-188`) |

- `host.auth.save` **không tạo runtime-only auth**: luôn ghi file; auth trùng path bị sweep-remove (`upsertAuthRecordsForPath` `:434-466`: các auth file-backed khác cùng path nhưng không có trong `keepIDs` bị `manager.Remove` + `UnregisterClient`). Attribute `runtime_only` chỉ là flag hiển thị (`isRuntimeOnlyAuth` `:593`), được skip khỏi sweep xóa — plugin **có thể** set `Attributes["runtime_only"]="true"` qua parse/save, nhưng file vẫn được ghi.
- Auth tạo bằng save: `manager.Register/Update` **synchronous trong call** (`:452-459`) → auth vào `m.auths` + `scheduler.upsertAuth` ngay (`conductor_lifecycle.go:142-162`), `OnAuthRegistered` hook. **Nhưng** scheduler entry lúc này có `supportedModelSet` rỗng → **invisible với request có model** cho tới khi `ModelsForAuth` chạy (xem Q2e).
- Persist: file thật → tồn tại qua restart.

### c) Struct `Auth` + kiểm soát field [V]

`Auth` đầy đủ `sdk/cliproxy/auth/types.go:52-132`: `ID, RegistrationEpoch, CredentialVersion, Generation, Index, Provider, Prefix, FileName, Storage, Label, Status, StatusMessage, Disabled, Unavailable, ProxyURL, Attributes map[string]string, Metadata map[string]any, Quota, LastError, CreatedAt, UpdatedAt, LastRefreshedAt, NextRefreshAfter, NextRetryAfter, ModelStates, Runtime, RejectedAccessToken, Success/Failed`.

Plugin kiểm soát qua `AuthData` (`types.go:229-252`): `Provider, ID, FileName, Label, Prefix, ProxyURL, Disabled, StorageJSON, Metadata, Attributes, NextRefreshAfter` — tức **Provider, Attributes, Metadata, StorageJSON đều do plugin set**. `Status/Quota/ModelStates/Unavailable` do conductor quản (cooldown), plugin không set được qua parse.

Truyền lại executor (`buildExecutorRequest` `adapters_executors.go:1058-1077`):
- `StorageJSON` ← `auth.Storage.(RawJSON)` nếu storage là `pluginTokenStorage` (`auth_provider.go:488-523`), fallback `json.Marshal(auth.Metadata)` (`:1079-1094`).
- `AuthMetadata` ← `auth.Metadata`; `AuthAttributes` ← `auth.Attributes`; `AuthID`/`AuthProvider` ← `auth.ID`/`auth.Provider`.

---

## Q2 — Model ↔ auth scoping

### d) Candidate build + predicate [V]

Đường request: `getRequestDetailsWithOptions` (`sdk/api/handlers/handlers_routing.go:162-221`) → `util.GetProviderName(model)` (`internal/util/provider.go:46-74`) → **`registry.GetGlobalRegistry().GetModelProviders(modelID)`** (`internal/registry/model_registry.go:1649`) — provider list lấy từ registry models (được publish bởi per-auth registration hoặc static plugin models gắn vào auth).

Conductor `Execute` (`conductor_execution.go:121-167`) → `executeMixedOnce` → `pickSingleWithStrategy` (`scheduler.go:401-429`):
```go
providerState := s.providers[providerKey]              // bucket theo executorKeyFromAuth
shard := providerState.ensureModelLocked(modelKey, ...) // lazy build từ p.auths
picked := shard.pickReadyLocked(...)                    // predicate: eligibility, tried, pinned
```
`ensureModelLocked` (`scheduler.go:1164-1186`): chỉ add auth vào shard khi `meta.supportsModel(modelKey)`. `supportsModel` (`:1189-1199`): `modelKey==""` → true; **`supportedModelSet` rỗng → false**; ngược lại `set[modelKey]`.

`supportedModelSet` = `registry.GetModelsForClient(authID)` (`scheduler.go:1065-1084`) — **chính là list model auth đó publish qua `registerResolvedModelsForAuthFenced`/`registerModelsForAuth`**.

Provider bucket của auth = `executorKeyFromAuth(auth)` (`conductor_execution.go:1802-1832`): `Attributes["provider_key"]` → nếu có `compat_name` → `OpenAICompatibleProviderKey`; Provider=="openai-compatibility" → theo label; mặc định `auth.Provider` (kimi.com→kimi, kimi.ai→kimi-ai).

**⇒ Request `provider-hub`/`m2` chỉ pick auth thuộc bucket `provider-hub` VÀ `supportedModelSet` chứa `m2`.**
Với 2 auths cùng Provider=`provider-hub`: auth1 publish `m1`, auth2 publish `m2` (qua `ModelsForAuth`) ⇒ request `provider-hub/m2` **không thể** nhận auth1. [V] — **YES, per-auth model scoping ngăn cross-credential**, miễn là `ModelsForAuth` trả đúng tập model của từng auth.

Edge: auth `provider-hub` chưa chạy `ModelsForAuth` (set rỗng) → invisible cho mọi model. [V]

### e) `ModelsForAuth` trigger & lưu trữ [V]

Gọi từ `registerModelsForAuthWithConfigAndCache` (`service_models.go:31-84` → `tryRegisterPluginModelsForAuth*` `service_executors.go:541-660`), tức trong `completeModelRegistrationForAuth` (`service_auth.go:583-632`), chạy khi:
- auth Add/Modify qua watcher queue (`handleAuthUpdates` `service_auth.go:97-200`); bao gồm file mới trên auth-dir, `host.auth.save` (fsnotify event), `PostAuthHook` → `handleAuthUpdate` (`builder.go:308-337`), config reload.
- Plugin match: `authModelProviderMatches` (`adapters.go:318-334`) — cần `ModelProvider` cap + scope oauth|both + (`auth.identifier == auth.Provider`) hoặc (không có AuthProvider cap: `modelProvider(pluginID)`/`executor.identifier` == auth.Provider).

Kết quả → `registerResolvedModelsForAuthFenced` → `registry.RegisterClient(authID, providerKey, models)` (`service_executors.go:452-479` + `model_registration_fence`) → sau đó `RefreshSchedulerEntry(authID)` rebuild `supportedModelSet` (`service_auth.go:626-630`).

`AuthModelRequest` fields: `Plugin, AuthID, AuthProvider, StorageJSON, Metadata, Attributes, Host, HTTPClient` (`types.go:415-433`).

### f) `ExecutorModelScope` [V]

`normalizedExecutorModelScope` + gates (`adapters.go:36-61`):
- `static`: chỉ `model.static` chạy; `model.for_auth` bị skip (`executorScopeAllowsOAuthModels` false → `ModelsForAuth` không gọi record đó).
- `oauth`: `model.static` skip; chỉ `ModelsForAuth`.
- `both`: cả hai.

**Model chỉ đăng ký per-auth (không nằm trong static) vẫn route được tới executor**: registry `GetModelProviders` thấy model từ `RegisterClient(authID, "provider-hub", models)` → provider `provider-hub` vào candidate list → executor của provider-hub chạy. `static` models của plugin chỉ bổ sung thêm (`appendPluginModels` `service_executors.go:505-538` — append plugin static models vào **mọi** auth registration của provider đó). [V]

⚠️ Scope `static`: nếu plugin chỉ khai `model_provider` static (như ollama-plugin), auths của provider vẫn được conductor xử lý — `registerModelsForAuth*` rơi vào `appendPluginModels(providerKey, ...)` (`service_models.go:325-335`) gắn toàn bộ static catalog vào mọi auth → **không có per-auth scoping**. Muốn scoping phải scope `oauth`/`both`. [V]

### g) Executor được gọi với auth đã chọn — không cần model_router [V]

Route `provider` (hoặc không có router): `providersForExecution` → `[]string{provider}` → `coreManager.Execute` → conductor pick auth → `executor.Execute(ctx, auth, req, opts)` (`conductor_execution.go:592`). Executor resolve theo `executorKeyFromAuth(auth)` = bucket auth vừa được pick ⇒ luôn là executor provider-hub. [V]

`model.route` khác biệt (`handlers_routing.go:362-385` + `executor_route.go`):
- `TargetKind=provider`: `decision.Provider` → conductor bình thường (có auth). Có thể đổi `TargetModel`.
- `TargetKind=self`/`executor`: `decision.ExecutorPluginID` → `executeWithPluginExecutor` → `ExecutePluginExecutor(pluginID, ...)` → `adapter.Execute(ctx, nil, ...)` (**auth = nil**, `executor_route.go:86-92`) — bypass conductor: không scheduler, không cooldown, không usage reporter (`adapters_executors.go:685-691` chỉ tạo reporter khi `auth != nil`).

---

## Q3 — Retry / cooldown / usage

### h) `MarkResult` với error executor [V]

Conductor gọi `MarkResult` sau mỗi execute (`conductor_execution.go:551,647,668` non-stream; `:765,865,886,1120` stream path tương tự).

- Error mapping: `resultErrorFromError` (`conductor_cooldown.go:1883-1922`) — envelope `error.code`/`message`/`http_status` → `Error{Code, Message, HTTPStatus}`; **`retryable` bị bỏ qua** (`rpcError` không expose, `rpc_client.go:45-60`, `decodeEnvelopeResult` `:358-376`).
- `http_status` quyết định cooldown per **(auth, modelKey)** — `state := ensureModelState(auth, modelKey)`, `modelKey` = model đã execute (không phải route model):
  - `model_not_supported`-class (400/422/404 + message patterns) hoặc explicit model_not_found → `RetryAfter` nếu plugin gửi được (không — xem dưới) else **12h** (`:1028-1037`);
  - `invalid_grant` → 30m (`:1044-1050`); `401/402/403` → 30m (`:1055-1059`); `404` → 12h (`:1060-1068`);
  - `429` → `RetryAfter` (tối thiểu `minQuotaCooldownFloor`) hoặc `quotaCooldownAfterFailure` backoff; **không có cách plugin đánh dấu credential-scope** vì `isCredentialScopedError` cần interface `IsCredentialScoped()` trên error type — `rpcError` không implement (`:2205-2215`). ⇒ **mọi 429 từ plugin = cooldown per-auth+model, không bao giờ wrap cả credential.** [V]
  - `408/500/502/503/504/520-526` → `recoverableFailureRetryAfterWithHint` (transient; `SetTransientErrorCooldownSeconds` từ config `transient-error-cooldown-seconds`, `service_auth.go:660-667`, `conductor_cooldown.go:37-38`);
  - default khác → `recoverableFailureRetryAfter` (transient default).
  - `request_scoped`/connection-lifecycle/transient-transport → **không cooldown** (`shouldSkipCredentialCooldown` `:1924-1932`).
  - Plugin có thể gửi `error.code = "force_cooldown"` (`ErrorCodeForceCooldown`, `errors.go:31`) để ép cooldown transient ngay cả khi message không map status.
- **Retry-After propagation**: `Result.RetryAfter` chỉ set khi error implement `RetryAfter() *time.Duration` (`retryAfterFromError` `:2186-2203`) — `rpcError` **không implement** ⇒ plugin **không truyền được Retry-After** qua envelope. [V]
- Retry sang auth khác: có — vòng `for` trong `executeMixedOnce`/`Execute` gọi lại pick với `tried` map chứa auth đã fail (`conductor_execution.go:122-167`, predicate `tried` trong `pickSingleWithStrategy` `scheduler.go:424-428`). Auth đang cooldown bị loại khỏi `readyByPriority` (blocked queue `scheduler.go:80-96`).
- 401 → `tryRefreshAfterUnauthorized` cố refresh cùng auth (plugin `auth.refresh`) trước khi fallback auth khác (`conductor_execution.go:599-614`).

### i) Usage / quota [V]

- Usage per-auth ghi bởi `helps.NewExecutorUsageReporter(ctx, a, modelName, auth)` — **chỉ khi `auth != nil`** (`adapters_executors.go:685-691`, `:743-749`): parse usage từ response payload theo outputFormat (`ParsePluginExecutorResponseUsage`) + stream observation (`ObservePluginExecutorStreamUsage`), publish vào usage manager gắn auth. Conductor-path có sẵn, **không cần capability `usage`**.
- `usage` capability (`usage.handle`) là hook nhận usage events — optional, chỉ cần nếu plugin muốn *quan sát* usage.
- `quota_provider` **không bắt buộc** cho cooldown (cooldown hoàn toàn do conductor). Nó phục vụ management UI: `quota.fetch` nhận `QuotaFetchRequest{AuthIndex, AuthID, Provider, StorageJSON, Metadata, Attributes, Host, HTTPClient}` (`types.go:1611-1629`) → **map được tới từng auth** (AuthID + Attributes). Provider match: `quotaProviderRecord` — identifier / plugin ID / auth.identifier / `SupportedProviders` (`quota_provider.go:116-172,298-315`). `quota.describe` trả `supported_providers` để claim provider key.

---

## Q4 — Dynamic config

### j) Add auth runtime → model registration [V]

`host.auth.save`:
1. Validate → `os.WriteFile` vào auth-dir (`auth_callbacks.go:297-313`).
2. `buildAuthsFromFileData` → **gọi `auth.parse` của plugin ngay trong call** (`:316-432`).
3. `upsertAuthRecordsForPath` → `manager.Register` → auth vào `m.auths` + `scheduler.upsertAuth` **đồng bộ** (`:434-466`).
4. `ModelsForAuth` **không** được gọi đồng bộ trong `save` — mà qua **fsnotify event** do file mới → `handleAuthUpdate` → `completeModelRegistrationForAuth` → `tryRegisterPluginModelsForAuth` (`service_auth.go:101-200`, `service_models.go:31-84`). ⇒ eventual-consistency: auth schedulable ngay nhưng **vô hình** (`supportedModelSet` rỗng → `supportsModel(m)` false, `scheduler.go:1190-1198`) cho tới watcher round hoàn tất. [V, nhịp async ~ms; nếu watcher off thì sao — xem unverified]
   - Lưu ý còn `PostAuthHook` → `handleAuthUpdate` đồng bộ hóa phần này cho một số path (`builder.go:308-337`); path `host.auth.save` đi qua `manager.Register` trực tiếp — `OnAuthRegistered` hook mặc định `NoopHook` (`conductor.go:252-253`; `NewManager(..., nil)` `builder.go:265`) ⇒ **chỉ fsnotify là trigger**. [V: hook=nil; I: giả định watcher luôn chạy trong deployment thường]
- Không có host callback để xin re-run `model.static`/`model.for_auth`. `model.register` (ModelRegistrar capability) chỉ là hướng **host → plugin** gọi 1 lần khi `model_provider` vắng mặt (`adapters.go:249-259` — `modelProvider==nil && registrar!=nil`), cho catalog-only plugin; không phải cơ chế plugin xin refresh.
- Plugin tự chủ được 1 điều: ghi lại file (save cùng name + json mới) → watcher → re-parse + `ModelsForAuth` re-run cho auth đó (update path). [V]

### k) Remove/disable runtime [V]

- **Không có `host.auth.delete`**, cũng không có `host.model.*` remove. Registry hỗ trợ `UnregisterClient` nhưng plugin không gọi trực tiếp.
- Đường xóa hợp lệ: **plugin tự `os.Remove(file)` trong auth-dir** (lấy path qua `host.auth.list`/`get`) → fsnotify Remove → `AuthUpdateActionDelete` → `applyCoreAuthRemoval` (`service_auth.go:200-236` → `:634-650`: `coreManager.Remove` + `UnregisterClient` + cancel probes). [V — plugin là Go code tự do, auth-dir path có từ `HostConfigSummary`/`host.auth.*` path fields]
- Disable: save file với `"disabled": true` → parse lại → `auth.Disabled` → update path unregister models (`service_models.go:43-51`: disabled → `unregisterModelsForAuthFenced`; `isSchedulableAuth` loại khỏi scheduler `scheduler.go:193-199`). [V]
- Model ngừng nhận request ngay sau khi auth remove/disable — selection chỉ nhìn scheduler+registry live. [V]

### l) `plugin.reconfigure` [V]

- Host gọi `plugin.reconfigure` thay `plugin.register` khi plugin đã registered (`host.go:1106-1122`: `lp.registered == true` → method = `MethodPluginReconfigure`, payload `{"config_yaml": <bytes>, "schema_version": 6}` — `rpc_client.go:64-72`).
- Response phải lại là **full registration** (`rpcRegistration`): `schema_version`, `metadata`, `capabilities` — được validate `validPlugin` (metadata đủ Name/Version/Author/GitHubRepository + ≥1 capability, `host.go:1187` vùng).
- **Reject**: trả error envelope → `callRegister` trả `ok=false` → plugin **không vào `records` của snapshot mới** (`host.go:367-371` skip `continue`) → mọi capability bị gỡ khỏi active map trong apply này (`rebuildActivePluginMapsLocked` `host.go:397-407`). `lp.registered` vẫn true → **apply sau sẽ gọi lại `plugin.reconfigure`** — plugin tự hồi phục khi config hợp lệ. [V]
- Pattern khuyến nghị (ollama-plugin): không fail reconfigure — validate config trong plugin, giữ config cũ, log + surface qua `management` diagnostics.

---

## Q5 — `ExecutorRequest` thực tế [V]

Host build (`buildExecutorRequest` `adapters_executors.go:1058-1077`) + RPC wrapper (`rpc_schema.go:80-86`):

| Field | Conductor path (auth≠nil) | Self/executor route (auth=nil) |
|---|---|---|
| `AuthID` | `auth.ID` | `""` |
| `AuthProvider` | `auth.Provider` | `""` |
| `Model` | upstream model (đã alias/map) | requested model |
| `Format` | **outputFormat** executor khai (req.Format bị set = output) | cùng cơ chế |
| `Stream` | bool | bool |
| `Alt` | opts.Alt | opts.Alt |
| `Headers`/`Query` | client headers/query | có |
| `OriginalRequest` | raw client body | có |
| `SourceFormat` | **inputFormat** đã chọn cho executor (`prepareExecutorCall` `adapters_executors.go:412-445` → `nativeOpts.SourceFormat = inputFormat`) — KHÔNG phải client format gốc | như trái |
| `Payload` | body đã translate sang `inputFormat` | như trái |
| `Metadata` | merge `req.Metadata` + `opts.Metadata`; chứa `request_path` (`RequestPathMetadataKey = "request_path"`, `sdk/cliproxy/executor/types.go:16` — set trong `adapters_interceptors.go:135` và handler exec options), `canonical_session_id`, `selected_auth_index`, thinking/alias keys… | có, thiếu `selected_auth_index` |
| `StorageJSON` | `auth.Storage.RawJSON()` hoặc marshal(Metadata) | `nil` |
| `AuthMetadata` | `auth.Metadata` | `nil` |
| `AuthAttributes` | `auth.Attributes` (gồm `path`, `source`, `provider_key`?…) | `nil` |
| `HTTPClient` | host HTTP client (auth-bound, proxy theo auth) | client không auth (chỉ proxy theo request) |
| `stream_id` (RPC) | host-generated (`streamBridge.open` `stream_bridge.go:183-207`) | có |
| `host_callback_id` (RPC) | callback context id | có |

⚠️ `SourceFormat`/`Format` mô tả **format payload sau translate**, không nói client format → phân biệt client protocol bằng `Metadata["request_path"]` (`/v1/chat/completions`, `/v1/messages`, `/v1/responses`…). (Khớp design.md ollama-plugin.)

---

## Q6 — Streaming [V]

- `stream_id`: host tạo `strconv.FormatUint(b.next.Add(1),10)` trong `streamBridge.open` (`stream_bridge.go:183-207`), gửi trong request field `stream_id` (`rpc_client_stream.go:12-27`).
- Selection giống non-stream: `ExecuteStream` (`conductor_execution.go:235-310`) → `executeStreamMixedOnce` (`:915+`) cùng `pick` path + `MarkResult` + retry tương đương.
- Client disconnect: `ctx.Done()` → (1) streamBridge abort stream → `host.stream.emit` bắt đầu fail (`stream_bridge.go:200-205`, `emit` `:209-228` trả `stream %s is not open`); (2) `host.http.cancel`/`operation_open` bound vào `host_callback_id` được host cancel (`host_callbacks.go:160-188`, callback context đóng khi request kết thúc — `callback_contexts.go:34-150`). Plugin nên: emit fail → đóng upstream stream ngay (ollama-plugin pattern).
- `data:` prefix: nếu client format == outputFormat → payload passthrough nguyên (`translateExecutorStreamPayload` `adapters_executors.go:613-620`), handler OpenAI tự wrap `data: %s\n\n` (`openai_handlers.go:570-581,804-831`) ⇒ plugin emit **bare JSON**. Nếu cần translate (`outputFormat != requestedFormat`) → `sdktranslator.TranslateStream` xử lý, và translator kỳ vọng input là **SSE lines `data: {...}`** (`claude_openai_response.go:102,347` — `dataTag`), và host append tail `data: [DONE]` (`adapters_executors.go:664-667`). ⇒ chunk format phụ thuộc client; phân biệt bằng `Metadata["request_path"]` như Q5.

---

## Q7 — Skeleton từ repo mẫu [V]

### cliproxyapi-ollama-plugin (`cmd/cliproxyapi-ollama/`)

Register response (`dispatch.go:153-172`):
```go
{schema_version: pluginabi.SchemaVersion, // = 6
 metadata: {Name:"Ollama provider", Version, Author:"moutansos",
           GitHubRepository:"https://github.com/moutansos/cliproxyapi-ollama-plugin",
           ConfigFields: [...]},
 capabilities: {model_provider: true, model_router: true, executor: true,
   executor_model_scope: "static",
   executor_input_formats:  ["chat-completions"],
   executor_output_formats: ["chat-completions"],
   response_interceptor: true, management_api: true}}
```
Dispatch switch (`dispatch.go:87-148`): `plugin.register|reconfigure` (đọc `config_yaml` → `svc.Configure`), `plugin.quiesce|shutdown`, `model.static`, `model.route`, `executor.identifier`, `executor.execute`, `executor.execute_stream` (đọc `stream_id`+`host_callback_id`, trả `{headers}`), `executor.count_tokens` (501), `executor.http_request` (501), `response.intercept_after`, `management.register/handle`.

Host callbacks dùng (`host.go:114-220`): `host.http.operation_open`, `host.http.cancel`, `host.http.do`, `host.http.do_stream`, `host.http.stream_read`, `host.http.stream_close`, `host.stream.emit`, `host.stream.close`, `host.log`. Request fields snake_case (`host_callback_id`, `operation_id`, `stream_id`, `method`, `url`, `headers`, `body`); response `host.http.do` trả **PascalCase** `{StatusCode, Headers, Body}`, `host.http.do_stream` trả snake_case `{status_code, headers, stream_id}`.

### opencode-go-cliproxyapi (`internal/plugin/`)

Register (`plugin.go:173-268`): capabilities `{model_provider, auth_provider, executor, executor_model_scope:"oauth", input/output formats:["openai","claude","openai-response"], quota_provider, management_api}`.

`auth.parse` (`auth.go:20-48`): đọc `RawJSON` {type, provider, id, label, api_key}; reject khi `req.Provider` hoặc `raw.Type/Provider` != `ProviderID`; trả `Handled:true, Auth{Provider, ID, FileName:req.FileName, Label, StorageJSON:req.RawJSON, Attributes:{"api_key":...}}`.

Callbacks ngoài ollama-set: `host.auth.list`, `host.auth.save` (per grep plugin.go/…).

---

## Verdicts cho kiến trúc provider-hub

**(i) Per-auth model scoping ngăn cross-provider credential? — YES [V]**
Với scope `oauth|both` + `ModelsForAuth` trả đúng model theo `AuthAttributes`: request `provider-hub/<m>` chỉ pick auth có `<m>` trong `supportedModelSet` (`scheduler.go:1189-1199` + `ensureModelLocked`). Cross-credential chỉ xảy ra nếu hai auth đăng ký **cùng model ID** — khi đó đó là hành vi load-balance chính đáng, và executor vẫn biết upstream thật qua `AuthAttributes`/`AuthMetadata`.

⚠️ Điều kiện tiên quyết: **mọi auth phải có `Provider == "provider-hub"`** (hoặc `Attributes["provider_key"]="provider-hub"`) để nằm đúng bucket; và plugin **không nên** để static `model.static` trả model mà không auth nào support — static models được append cho *mọi* auth (`appendPluginModels` `service_executors.go:508-538`) sẽ phá scoping. Khuyến nghị scope **`oauth`** thuần + `model.static` trả danh sách *catalog* (chỉ để registry/model-list) nhưng chú ý `appendPluginModels` merge chúng vào mọi auth — **kiểm chứng bằng POC** xem static list có làm auth "thấy" model không sở hữu không. [Cần POC]

**(ii) Runtime add/remove auth+model? — YES [V]**
Add: `host.auth.save` → file + `manager.Register` đồng bộ; `ModelsForAuth` chạy qua watcher (async, ~instant). Disable: save `"disabled":true`. Remove: plugin `os.Remove` file (không có `host.auth.delete`). Model ngừng serve khi auth cuối cùng publish nó bị unregister.

**(iii) Cần `model_router`/self-route? — NO [V]**
Conductor path đủ: `model.for_auth` + auths `Provider=provider-hub`. Router chỉ cần nếu muốn prefix-claim sống (`hub/<name>` động chưa publish) hoặc bypass auth hoàn toàn (khi đó mất cooldown/quota/usage per-auth — `ExecutePluginExecutor` truyền auth=nil, `executor_route.go:86-92`).

**(iv) Chưa xác minh được từ source — cần POC:**

1. **[I→POC]** `supportsModel("")` cho request không-model (count_tokens?): shard `""` tách riêng — cần test `executor.count_tokens` với auth per-auth-scoped.
2. **[I→POC]** `appendPluginModels` merge static catalog vào mọi auth: nếu `model.static` trả catalog tổng của nhiều upstream, auth của upstream-A sẽ "thấy" model upstream-B trong registry (và có thể trong shard). Cần POC verify `GetModelsForClient` sau registration, hoặc khai `executor_model_scope:"oauth"` và **không** khai `model_provider` static cùng lúc? — scope oauth vẫn cho phép `model.static`? Không: `executorScopeAllowsStaticModels` false → `RegisterModels` skip static call (`adapters.go:247-253`) ⇒ catalog static không publish → model chỉ đến từ `ModelsForAuth` ✓ nhưng `/v1/models` (OpenAI list) lấy từ registry per-client → vẫn đủ. [I, đáng test]
3. **[U]** Watcher bắt buộc cho path `host.auth.save` → `ModelsForAuth`: nếu `--watch`/watcher disabled trong config cụ thể, auth mới save có thể không bao giờ được ModelsForAuth → invisible. Cần check config `watcher` disable option trong deployment.
4. **[I→POC]** `plugin.reconfigure` trả capabilities khác lần trước (vd tắt `auth_provider`): host nhận (full re-registration) — nhưng auths đã mint cho provider không còn auth-provider-match sẽ rơi khỏi `ModelsForAuth`. Behavior cần test.
5. **[U]** `host.auth.save` ghi file `0600` vào auth-dir — plugin chạy cùng UID với host process ⇒ write được; nhưng nếu auth-dir read-only mount thì fail. Deployment check.
6. **[I→POC]** Hai auth `provider-hub` cùng model → selection round-robin per strategy; `auth.Attributes["priority"]`/`weight` (set qua parse metadata) ảnh hưởng bucket/priority tiers — cần test weight path.
7. **[U]** `host_callback_id` + `host.http.operation_open` cho **non-request background** (discovery loop): ollama-plugin dùng `host.http.operation_open` với callbackID rỗng/ngữ cảnh khác — cần check `acquireHostHTTPOperation` chấp nhận callbackID ngoài request scope (host_callbacks.go:199-224): `operation_open` không yêu cầu callbackID hợp lệ? — đọc thêm khi implement.
8. **[I→POC]** `Auth.Index` (`auth_index`) format — dùng cho `host.auth.get/get_runtime` và `quota.fetch`; đảm bảo plugin thu thập được index của auth vừa save (qua `host.auth.list` sau save).

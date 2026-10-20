# Nghiên cứu cơ chế native plugin của CLIProxyAPI

Mục tiêu: hiểu ABI, lifecycle, capability, callback và các ràng buộc để viết Go plugin `ollama-cloud` (`-buildmode=c-shared`) cho CLIProxyAPI.

## Phiên bản khảo sát

| Repo | Ref | Commit |
|---|---|---|
| `router-for-me/CLIProxyAPI` | tag **v8.0.35** (mới nhất, = HEAD `main`; `dev` tách riêng) | `ae3ee3be` |
| `moutansos/cliproxyapi-ollama-plugin` | `main` (plugin mẫu cho v8.0.11) | `deec3996` |
| `router-for-me/opencode-go-cliproxyapi` | `main` (tag v0.2.2, plugin mẫu auth_provider) | `e8d3e36` |

Module path: `github.com/router-for-me/CLIProxyAPI/v8`; `go 1.26.0`.

Mọi trích dẫn `file:line` trỏ vào checkout `/tmp/opencode/research/sdk/CLIProxyAPI` @ v8.0.35 trừ khi ghi chú khác.

---

## (a) Cơ chế load native plugin

- Loader chỉ build với build tag `cgo && (linux || darwin || freebsd)`; Windows có loader riêng (`internal/pluginhost/loader_unix.go:1-3`, `support_cgo.go`, `loader_unsupported.go`).
- `dlopen(path, RTLD_NOW | RTLD_LOCAL)` → lấy symbol **`cliproxy_plugin_init`** (`loader_unix.go` — hàm `loadLibrary`/`lookupInit`). Plugin là `.so` c-shared; symbol init trả về con trỏ `cliproxy_plugin_api` { abi_version, call, free_buffer, shutdown }.
- Host truyền `cliproxy_host_api` { abi_version, host_ctx, call, free_buffer } cho plugin; mọi RPC host↔plugin đi qua 2 function pointer này, payload = JSON.
- Plugin ID = **tên file** (không phần mở rộng); suffix `-v<semver>` được strip khi resolve ID (`platform.go` — `pluginIDFromFileName`, cho phép file đặt tên `cliproxyapi-ollama-v0.2.0.so` như store dùng).
- Thư mục quét: `<plugins.dir>` và `<plugins.dir>/<GOOS>/<GOARCH>` — **không** có `<GOOS>-<variant>` như docs nói (`platform.go:308-312` vùng `pluginDirs`/`candidatePluginPaths`).
- Image `.so` **không bao giờ dlclose** — `plugin.shutdown` chỉ báo cho plugin; update file thay thế cần restart (README ollama-plugin:88-92; loader không có hàm unload image). "UnloadPlugin"/quiesce chỉ gỡ capability, không gỡ image.
- Quét/load diễn ra trong `ApplyConfig` theo `plugins.enabled` + `plugins.configs.<id>`; `.so` mới copy vào được nạp **không cần restart** khi config reload (shadow copy: `shadow.go` — host copy `.so` sang file tạm rồi dlopen, tránh ETXTBSY và cho phép ghi đè file gốc).

## (b) ABI & handshake

- `ABIVersion = 1` (`sdk/pluginabi/types.go:7`). Bảng hàm plugin: `call(method, req) → response buffer`, `free_buffer`, `shutdown`.
- `SchemaVersion = 6` (`pluginabi/types.go:20`); host reject plugin trả `schema_version > 6`, version thiếu = contract cũ (`rpc_client.go:71-87`). Các mốc: v2 lifecycle completion/termination; v3 bỏ request body trên stream-chunk interceptor; v4 websocket event; v5 bỏ HistoryChunks; v6 raw JSON management response (không HTML-escape).
- Handshake: sau dlopen host gọi `plugin.register` với `{"host_version", "capabilities"}` của host; plugin trả `{"schema_version", "metadata", "capabilities"}` (`rpc_client.go` `callPluginRegister`, `rpc_schema.go`).
- **Metadata bắt buộc**: `Name`, `Version`, `Author`, `GitHubRepository` non-empty — `validPlugin` `host.go:1187`. Register/reconfigure trả error → record bị drop.
- Envelope: `{"ok": bool, "result": json.RawMessage, "error": {"code","message","retryable","http_status"}}` (`pluginabi/types.go:117-131`). `http_status ≥ 500` bị host serialize thành `server_error` giữ nguyên message (design.md ollama-plugin).

## (c) Danh sách interface/capability (Go-level `pluginapi.Plugin.Capabilities`)

Định nghĩa tại `sdk/pluginapi/types.go`; capability name ↔ RPC method mapping tại `internal/pluginhost/rpc_client.go` + `rpc_schema.go`.

| Capability (JSON key) | Interface Go | RPC methods | pluginapi/types.go |
|---|---|---|---|
| `model_provider` | `ModelProvider` (StaticModels, ModelsForAuth) | `model.static`, `model.for_auth` | :402 |
| `model_registrar` | `ModelRegistrar` | `model.register` | ~:430 |
| `auth_provider` | `AuthProvider` (Identifier, Parse, LoginStart/Poll, Refresh) | `auth.identifier`, `auth.parse`, `auth.login.*`, `auth.refresh` | :279 |
| `frontend_auth` | `FrontendAuthProvider` | `frontend_auth.*` | — |
| `scheduler` | `Scheduler.Pick` | `scheduler.pick` | :483 |
| `model_router` | `ModelRouter.Route` | `model.route` | :489 |
| `executor` | `ProviderExecutor` | `executor.identifier/execute/execute_stream/count_tokens/http_request` | :663 |
| `request_translator/normalizer/interceptor`, `request_lifecycle` | RequestTranslator… | `request.translate/normalize/intercept_*/complete` | — |
| `response_translator/normalizer/interceptor`, `websocket_observer` | ResponseTranslator… | `response.*`, `websocket.response_event` | — |
| `thinking` | `ThinkingProvider` | `thinking.identifier/apply` | — |
| `usage` | `UsagePlugin` | `usage.handle` | — |
| `command_line` | `CommandLineProvider` | `command_line.register/execute` | — |
| `management` | `ManagementAPI` | `management.register/handle` | — |
| `quota_provider` | `QuotaProvider` | `quota.identifier/describe/fetch/reset` | — |
| `response_interceptor` | `ResponseInterceptor` | (dùng `response.intercept_after`) | `rpc_client.go:148` |

Struct request/response đầy đủ: `ExecutorRequest` `types.go:996-1029` (AuthID, AuthProvider, Model, Format, Stream, Alt, Headers, Query, OriginalRequest, **SourceFormat**, Payload, Metadata, **StorageJSON**, AuthMetadata, AuthAttributes, HTTPClient); `ExecutorResponse/ExecutorStreamResponse/ExecutorStreamChunk` `types.go:1031-1055`.

## (d) Executor ↔ provider binding; scheduler; credential/cooldown

- Executor claim provider qua `executor.identifier` (RPC) hoặc provider do `model.static` trả (`ModelResponse.Provider`). Binding: `adapters_executors.go:69-99` (đăng ký executor vào `coreManager` theo provider key) và `:120-123`.
- Auth selection/execution đi qua `sdk/cliproxy/auth.Manager` (conductor): `Selector` interface `conductor.go:102`, mặc định `RoundRobinSelector` (`conductor.go:250`); có `WeightedRoundRobinSelector`, `FillFirstSelector`, `SessionAffinitySelector` (`conductor_selection.go:73-75`).
- **Plugin scheduler**: `Host` implement `PluginScheduler` (`internal/pluginhost/scheduler.go:11`), gắn qua `coreManager.SetPluginScheduler` (`service_plugins.go:119`, `builder.go:273`). Chỉ **1** plugin scheduler được dùng (`schedulerRecord()` lấy record đầu theo priority, `scheduler.go:45-56`). Plugin nhận `SchedulerPickRequest{Provider, Providers, Model, Stream, Options, Candidates}` (`conductor_selection.go:983-1002`), có thể trả `AuthID`, `Reject`, hoặc `DelegateBuiltin` ∈ {`round-robin`, `fill-first`} (`scheduler.go:124-128`).
- **Multi-key/cooldown/quota: native, áp dụng cho auths do plugin tạo.** Plugin auths vào cùng `coreManager` như auth native → cùng selector, cùng cooldown path. `MarkResult` (`conductor_cooldown.go:871`) được conductor gọi sau mỗi lần execute (`conductor_execution.go:551,647,668,765,865,886,1120`), ghi quota watermark + cooldown per auth/model; `Result{RetryAfter, CredentialScope, Error}` `conductor.go:66-99`. Cooldown có persistence (`CooldownStateStore`, `RestoreCooldownStates` `conductor_cooldown.go:299`) và config override per-provider (`providerCoolingOverrideForAuth` `:74`), transient 408/5xx cooldown (`SetTransientErrorCooldownSeconds` `:37`). Plugin auths cũng đi qua `ModelsForAuth` + `RefreshSchedulerEntry` như auth thường.
- Executor route trực tiếp (ModelRouter → `TargetKind=self/executor`): `executor_route.go:91,100` — **`auth=nil`**, bypass conductor → không cooldown/scheduler áp dụng (plugin tự xử lý).

## (e) Streaming

Hai mô hình (cả hai đều qua `executor.execute_stream`):

1. **Sync**: trả `{"headers", "chunks":[{payload_b64, err}]}` ngay trong response envelope (channel `ExecutorStreamChunk` được adapter drain — `adapters_executors.go`, `rpc_client_stream.go`).
2. **Async (khuyến nghị cho upstream streaming)**: `execute_stream` trả headers + chunks rỗng, plugin emit qua host callback **`host.stream.emit`** / **`host.stream.close`** với `stream_id` host cấp trong request (rpc request có `StreamID`; `rpc_client_stream.go`, `stream_bridge.go`). Design.md ollama-plugin xác nhận pattern này + khi `host.stream.emit` fail thì đóng upstream ngay.
- Cancel: request executor mang `host_callback_id` (`host_callbacks.go:23,65,…`); host cancel upstream HTTP khi client ngắt (`callHostHTTPCancel` `host_callbacks.go:171`).
- Format chunk phụ thuộc client: client OpenAI chat → host tự thêm `data: ` nên plugin emit bare JSON; client khác → plugin phải emit SSE `data: {...}` (design.md; host translator `internal/translator`/`sdk/translator`). Plugin phân biệt bằng `request_path` trong `Metadata` (ExecutorRequest không truyền client format).

## (f) HTTP ra ngoài

- **`host.http.do`**, **`host.http.do_stream`**, `host.http.stream_read`, `host.http.stream_close`, **`host.http.operation_open`** + **`host.http.cancel`** (background HTTP có timeout tự quản) — dispatch `host_callbacks.go:147-188`, transport `http_bridge.go`. Đi qua transport policy của host: proxy chain, WireProfile, request logging.
- `HostHTTPClient` interface được truyền trong `ExecutorRequest.HTTPClient` (`types.go:1027-1028`, :674) — bản Go-level; bản RPC là các method `host.http.*` trên.
- `host.model.execute*` = call lại provider khác qua host (host-model-callback example); `host.auth.{list,get,get_runtime,save}` (`auth_callbacks.go`); `host.affinity.lookup`; `host.routing.reset_cooldown`; `host.log`.
- Request fields gửi tới host: snake_case; response fields host trả: PascalCase (mẫu marshal trong `host.go` của ollama-plugin).

## (g) Model discovery & refresh

- `model.static` (`StaticModels`) chỉ được gọi trong `Host.RegisterModels` (`adapters.go:233-298`) từ `Service.syncPluginModelRuntime` (`service_plugins.go:140-160`), chạy khi: startup (`service_lifecycle.go:140`), plugin runtime sync (`:229`), config apply (`service_config.go:245`). **Không có timer refresh plugin static models.**
- Periodic `registry.SetModelRefreshCallback` (ticker `ModelsRefreshInterval = 3h`, `internal/registry/model_updater.go:17`, `catalog_sources.go:57`) chỉ cover catalog `models.json` built-in → re-register models của **provider có auth bị thay đổi trong catalog** (`service_plugins.go:350-415`). Plugin provider không nằm trong catalog nên không được refresh theo cơ chế này.
- `model.for_auth` (`ModelsForAuth`) gọi trong `registerModelsForAuthBatch` khi auth registration/refresh (`service_plugins.go:167-199`) và `tryRegisterPluginModelsForAuth*` (`service_executors.go:541-…`).
- Executor scope gate: `ExecutorModelScope` ∈ `static | oauth | both` (`adapters.go:36-61`); scope `oauth` thì `model.static` bị skip, `static` thì `model.for_auth` bị skip.
- Hệ quả (khớp design.md ollama-plugin): muốn routing/model list "live" theo upstream, plugin phải tự refresh (loop riêng) và claim route bằng `model.route` hoặc rewrite `/v1/models` bằng `response_interceptor`; `model.static` chỉ là catalog cho registry views (có thể stale tới lần config reload kế).

## (h) Config & lifecycle

- `plugins.enabled` (global gate) + `plugins.configs.<id>` per-plugin (`PluginInstanceConfig`, `internal/config/config_types.go`).
- **`plugins.configs.<id>.enabled` mặc định `false`** (`config_types.go:54-57` UnmarshalYAML + `config.go:72-79` filter) — **mâu thuẫn docs** (docs nói mặc định enabled). `.so` copy vào không đủ; phải set `enabled: true`.
- `plugins.configs.<id>.config_yaml` (hoặc fields tương đương trong management API) được truyền vào `plugin.register` lần đầu và `plugin.reconfigure` mỗi lần config reload (CPAMC hoặc file edit — `host.go` ApplyConfig/reconfigure path). Reconfigure trả error → record drop (ollama-plugin chọn cách reject config, giữ config cũ, log lỗi).
- Hot reload flow: reconfigure → `model.static` re-run → `RegisterExecutors` → `registerModelsForAuthBatch` (`service_config.go:245` + `service_plugins.go:140-160`).
- Thay `.so`: quiesce plugin cũ + shadow-copy file mới + register (`shadow.go`, `host.go` quiesce); image cũ map mãi trong process (memory leak nhẹ mỗi lần update — chấp nhận được).
- Panic trong bất kỳ call nào → plugin bị **fuse** (mọi capability của nó bị vô hiệu tới khi unload; `adapters_usage_translation.go:96` pattern `h.fusePlugin(...)` lặp khắp adapters).
- Management API của plugin: capability `management` → `management.register` trả routes; host mount dưới **`/v0/management/...`** (yêu cầu management key) và **`/v0/resource/plugins/<id>/...`** (menu/resources cho CPAMC) — `management.go:17-22,45-98`. Route conflict với route reserved/existing → skip + warn (`management.go:74-77`).
- `Metadata.ConfigFields` render form config trong CPAMC: string, number, integer, boolean, enum, array, object (design.md; `internal/api/handlers/management/plugins.go`).

## (i) 1 .so = 1 plugin ID; có serve nhiều provider không?

- **1 file `.so` = đúng 1 plugin ID** (từ filename). Không có cơ chế 1 file đăng ký nhiều instance — muốn nhiều instance phải copy file đổi tên (`ollama-cloud-foo.so` → id `ollama-cloud-foo`).
- Executor binding theo **1 provider key**/plugin (`adapters_executors.go:69-99,120-123`; `ModelRegistrationResponse.Provider` 1 string). ModelRouter có thể route nhiều model/prefix khác nhau về cùng executor của plugin đó.
- **Ngoại lệ phía auth**: `auth.parse`/`auth.refresh` trả `Auths[]`/`Auth` với `Provider` tùy ý — host **không validate** provider khớp plugin (`auth_provider.go:255-269` vùng build `coreauth.Auth`). Plugin có thể mint credential cho provider key khác (vd. `openai-compatibility` family) — đây là đường opencode-go-cliproxyapi dùng.
- `ModelRouter` trả `TargetKind ∈ {self, executor, provider}` (`executor_route.go`); `self/executor` bypass auth selection (`auth=nil`), `provider` đi qua conductor bình thường.
- Kết luận cho `ollama-cloud`: 1 provider key (vd `ollama-cloud`) cho executor + model.static; nếu muốn tận dụng quota/cooldown/scheduler native cho nhiều key, phải phát hành auth files qua `auth_provider` (auth.parse) hoặc `host.auth.save`, vì direct executor route không có credential.

## (j) Translator / định dạng

- `sdk/translator`: `formats.go` (format name constants), `registry.go` (đăng ký translator), `builtin.go` (chat-completions ↔ claude/responses/gemini…). Plugin executor khai `InputFormat`/`OutputFormat` (vd `chat-completions`); host tự translate client format → executor format và ngược lại (`adapters_executors.go` `prepareExecutorCall`).
- Plugin cũng có thể khai capability `request_translator`/`response_translator`/`protocol-format` riêng (examples `protocol-format`, `request-translator`, `response-translator`).
- `ExecutorRequest` có đủ `OriginalRequest` + `SourceFormat` + `Payload` (đã translate) + `Format`.

## (k) Go toolchain / module

- `go.mod`: `module github.com/router-for-me/CLIProxyAPI/v8`, `go 1.26.0`.
- Plugin thực tế **không cần import repo** — chỉ cần `cliproxy_plugin_init` cgo export + JSON-RPC dispatch (cả 2 repo mẫu đều self-contained, không dependency vào CLIProxyAPI).
- ⚠️ `examples/plugin/*/go/go.mod` khai báo module `/v7` + `replace` — **stale** trên v8.0.35; copy skeleton thì bỏ go.mod hoặc sửa sang `/v8`.
- Build: `CGO_ENABLED=1 go build -buildmode=c-shared -o <name>.so` (`examples/plugin/Makefile`; ollama-plugin `Makefile:27`).
- Plugin Go build trên glibc: ollama-plugin dùng manylinux2014 (glibc 2.17 baseline khớp release binary host).
- **darwin/amd64 không dùng được**: Go c-shared và Go host chia sẻ TLS slot `%gs:0x30` → plugin crash host ngay call đầu (golang/go#38692; ollama-plugin README + design.md "Known limitations"). linux/amd64, linux/arm64, darwin/arm64, windows/amd64 OK.

## (l) Repo mẫu

### `moutansos/cliproxyapi-ollama-plugin` @ deec399 (cho v8.0.11)

- `cmd/cliproxyapi-ollama`: cgo exports `cliproxy_plugin_init` + `cliproxyPluginCall/Free/Shutdown`, RPC dispatch (`dispatch.go`), host-callback bridge (`host.go` — marshal snake_case request / PascalCase response).
- Capabilities: `model_provider` (static scope), `executor`, `model_router`, `response_interceptor`, `management`.
- Provider = `ollama`; model id `ollama/<name:tag>` (config `model_prefix`).
- Pattern chính đáng copy: catalog snapshot `atomic.Pointer` (route + list + executor đọc chung 1 snapshot immutable); discovery loop riêng (`refresh_interval_seconds`); executor stream async qua `host.stream.emit/close`; `host.http.operation_open/cancel` cho background HTTP có timeout riêng; management routes `/v0/management/plugins/<id>/{status,refresh}`.
- Distribution: versioned filename `cliproxyapi-ollama-v<ver>.so` + `checksums.txt` + store install (CI verify theo store rules).

### `router-for-me/opencode-go-cliproxyapi` @ e8d3e36

- `main.go` + `internal/…`; `ProviderID="opencode-go"`; capabilities `auth_provider` + `quota_provider`.
- `auth.parse` mint auth `Provider` riêng → credential vào conductor native → được scheduler/cooldown/quota đầy đủ.
- Xác nhận lần 2: pattern c-shared + `cliproxy_plugin_init` + host bridge giống hệt ollama-plugin.

---

## Rủi ro / điểm cần nhớ khi viết `ollama-cloud`

1. **Plugin default-disabled**: phải set `plugins.enabled: true` + `plugins.configs.ollama-cloud.enabled: true` — docs nói ngược lại.
2. **`api-keys.<provider>` không áp dụng**: `v8KeyFamilies` chỉ 8 provider cố định (`internal/config/config_v8.go:64-70`) → credential cho plugin provider chỉ qua auth-dir files + `auth.parse`/`auth.login.*`, hoặc plugin config (`api_key` trong config_yaml như ollama-plugin).
3. **`model.static` không auto-refresh**: muốn live catalog phải tự loop + `model.route`/`response_interceptor` (design.md ollama-plugin là blueprint).
4. **Direct route `auth=nil`**: nếu `ollama-cloud` cần key per-request, chọn một trong hai: (a) `auth_provider` mint auths (được conductor: multi-key RR, cooldown, quota) hoặc (b) self-route + tự quản credential (`host.auth.*`).
5. **Panic = fuse toàn plugin**: bọc recover trong mọi handler trước khi về ABI boundary.
6. **Streaming format phụ thuộc client**: check `request_path` metadata; sai `data:` prefix → stream vỡ với client non-OpenAI.
7. **Image không unload**: mỗi update `.so` = +1 image map vĩnh viễn; versioned filename tránh cache nhầm nhưng restart vẫn cần để giải phóng.
8. **darwin/amd64 unsupported** (TLS collision) — nếu target Mac Intel thì c-shared Go là đường cụt.
9. **Examples go.mod stale `/v7`**: không copy go.mod từ examples; plugin không cần dependency repo.
10. **schema_version**: examples trả `1` vẫn được; trả `≤6`. Khai `6` nếu dùng management route trả raw JSON.
11. **Envelope `http_status`**: ≥500 → `server_error`; dùng `http_status` để map đúng lỗi upstream (400/404/429/502…).
12. **1 file = 1 ID**: muốn nhiều instance profile (vd nhiều endpoint cloud) → nhiều filename hoặc multi-instance trong 1 plugin (ollama-plugin design: `config.Instance` có `ID`, dự phòng nhiều instance sau này).

## Câu chưa xác minh được

- Không còn câu nào trong (a)–(l) thiếu bằng chứng. Chi tiết wire schema từng RPC (field-level) tra tại `internal/pluginhost/rpc_schema.go` + `sdk/pluginapi/types.go` khi implement.

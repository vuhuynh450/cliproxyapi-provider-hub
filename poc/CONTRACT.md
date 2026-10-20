# POC Contract — provider-hub.so (Phase 1B)

Source of truth cho POC "Single Plugin Multi-Provider Hub". Mọi lane phải tuân thủ tài liệu này. Tham chiếu source CLIProxyAPI: `/tmp/opencode/research/sdk/CLIProxyAPI` @ v8.0.35; báo cáo: `RESEARCH-SDK.md`, `RESEARCH-POC.md`, `RESEARCH-MGMT-UI.md` (cùng thư mục). Plugin mẫu: `/tmp/opencode/research/sdk/cliproxyapi-ollama-plugin` (blueprint chính) và `/tmp/opencode/research/sdk/opencode-go-cliproxyapi` (mẫu auth_provider + oauth scope).

Toolchain: `export PATH=$HOME/.local/go/bin:$PATH` (Go 1.27.3). Binary host: `/tmp/opencode/cliproxy-8.0.35/cli-proxy-api` (v8.0.35).

## 1. Plugin identity

- File: `provider-hub.so` → plugin ID `provider-hub`, provider key `provider-hub`.
- Build: `CGO_ENABLED=1 go build -buildmode=c-shared -o provider-hub.so ./cmd/provider-hub` (module riêng `poc/plugin/go.mod`, KHÔNG import module CLIProxyAPI — plugin tự chứa).
- cgo export `cliproxy_plugin_init` trả `cliproxy_plugin_api` {abi_version=1, call, free_buffer, shutdown}; host truyền `cliproxy_host_api` {abi_version, host_ctx, call, free_buffer}; mọi RPC là JSON envelope `{ok,result,error:{code,message,retryable,http_status}}`.
- `plugin.register` response: `schema_version: 6` (bắt buộc — management JSON raw), `metadata` {name:"provider-hub", version:"0.0.0-poc", author, github_repository}, `capabilities` + `executor_model_scope: "oauth"` (XÁC MINH tên field tại `internal/pluginhost/rpc_schema.go` — ngăn model.static launder model sang mọi auth).
- Recover panic ở mọi RPC handler (panic = fuse toàn plugin).

## 2. Public model ID

`<instance-id>/<upstream-model>` — ví dụ `ollama-cloud/m1`, `provider-b/m1`.

Executor resolve instance qua **credential đã chọn**, không qua string model: mỗi auth mang `Metadata["instance"]` (và `instance`/`instance_id` ở nơi auth record tương ứng — xác minh field metadata nào của Auth được truyền lại executor qua `ExecutorRequest.AuthMetadata`/`AuthAttributes`; chọn field chắc chắn được host echo nguyên trạng).

## 3. Plugin config_yaml (vùng `plugins.configs.provider-hub.*`, trừ enabled/priority)

```yaml
configs:
  provider-hub:
    enabled: true
    priority: 10
    instances:
      ollama-cloud:
        adapter: openai-chat          # POC: một adapter OpenAI-compatible chung
        base-url: "http://127.0.0.1:9901"
        keys: ["oc-key-1", "oc-key-2"]
        models: ["m1", "m2"]
      provider-b:
        adapter: openai-chat
        base-url: "http://127.0.0.1:9902"
        keys: ["pb-key-1"]
        models: ["m1"]
```

Mỗi key → một auth record. Auth name convention: `provider-hub-<instance>-<short-key-suffix>.json`.

## 4. Capabilities & RPC handlers

- `auth_provider`: `auth.identifier` → "provider-hub"; `auth.parse` parse file JSON `{kind:"provider-hub", instance, upstream_key, name?, disabled?}` → Auth{Provider:"provider-hub", Label, Metadata:{instance, key_id}, Attributes, Storage/StorageJSON}. POC cũng test `host.auth.save` để mint auth runtime.
- `model_provider` (scope oauth): `model.static` → rỗng hoặc catalog tổng (xác minh không launder); `model.for_auth` → chỉ models của `Metadata.instance` → `[{id:"<instance>/<model>", provider:"provider-hub"}]`.
- `executor`: `executor.identifier` → "provider-hub"; `executor.execute` + `executor.execute_stream` (async qua `host.stream.emit`/`host.stream.close` theo `stream_id`; OpenAI client path = bare JSON chunks — host thêm `data:`; path khác phải tự prefix — đọc `request_path` trong Metadata). Upstream call: POC cho phép `net/http` trực tiếp (note debt: production dùng `host.http.*` để đi qua transport policy).
- `management`: `management.register` → `routes` [{GET `/status`, auth}] + `resources` [{GET `/ui` hoặc index.html, public}] + `menus` [{label:"Provider Hub", path resource}] (xác minh schema `menus`/`resources` tại `management.go` + `RESEARCH-MGMT-UI.md`); `management.handle` trả `{StatusCode, Headers, Body(base64)}`. `/status` trả JSON instances (keys redacted — chỉ trả prefix/suffix hoặc label). `/ui` trả HTML stub inline.
- `plugin.reconfigure`: parse config mới, reject invalid (giữ config cũ), trả completion theo schema v2.

## 5. Mock upstreams (port cố định)

| Port | Upstream | Keys hợp lệ | Models |
|---|---|---|---|
| 9901 | mock-ollama-cloud | `oc-key-1`, `oc-key-2` | `m1`, `m2` |
| 9902 | mock-provider-b | `pb-key-1` | `m1` |

Behavior:
- `POST /v1/chat/completions`: header `Authorization: Bearer <key>`; key sai → 401 `{"error":...}`; body `{key_prefix:"fail429"}` hoặc model `m-429` → 429 một lần rồi OK (stateful counter) để test cooldown; `stream:true` → SSE `data: {chunk}\n\n` … `data: [DONE]\n\n`; response JSON có `choices[].message.content` chứa marker `UPSTREAM=<name> KEY=<key>` để test đọc routing; `usage` đầy đủ.
- `GET /__debug/requests` → JSON array {ts, path, auth, body} — dùng assert credential isolation/round-robin; `POST /__debug/reset`.
- `GET /api/tags` (9901) trả `{models:[{name:"m1",...capabilities:["completion","tools"]}]}`; `GET /v1/models` tương đương.

## 6. Host config POC (v8 layout — fixer B sinh file)

```yaml
server: {port: 18317}
management: {secret-key: "poc-mgmt-key"}
access: {api-keys: ["poc-client-key"]}
oauth: {auth-dir: "<poc>/runtime/auth"}
plugins:
  enabled: true
  dir: "<poc>/runtime/plugins"
  configs:
    provider-hub: {enabled: true, priority: 10, instances: {… như §3}}
```

Cần xác minh: `plugins.configs.<id>` fields tùy ý có pass nguyên vào `config_yaml` không (`PluginInstanceConfig`), auth-dir watcher có bật mặc định không.

## 7. Acceptance tests (assertion → cách check)

1. Build `.so`, host load thành công (log + GET `/v1/models` có `ollama-cloud/m1`, `ollama-cloud/m2`, `provider-b/m1`).
2. Chat `ollama-cloud/m1` → upstream 9901, key ∈ {oc-key-1, oc-key-2} (đọc `__debug/requests`).
3. Chat `provider-b/m1` → 9901 KHÔNG nhận request nào; key = pb-key-1. (cross-leak test)
4. 2 key ollama-cloud → round-robin xen kẽ qua N request.
5. Một key bị 429 → request retry/rr sang key kia; key lỗi cooldown (đếm số hit trong cửa sổ).
6. `stream:true` → client nhận SSE đúng định dạng.
7. Runtime: `host.auth.save` key mới (qua management stub hoặc file drop) → model `ollama-cloud/m3` xuất hiện và callable mà không restart. Nếu `model.static`/registry không refresh được → ghi rõ phải `model.for_auth` hay cần interceptor.
8. GET `/v0/management/plugins/provider-hub/status` với `Authorization: Bearer poc-mgmt-key` → JSON; `/v0/resource/plugins/provider-hub/ui` public → HTML; response không chứa key đầy đủ.
9. Sai instance key (sửa file auth, đổi instance) → request provider-b không dùng key đó (defense-in-depth).

## 8. Ngoài phạm vi POC

- `host.http.*` transport, auth.login OAuth, response_interceptor, quota_provider, UI đầy đủ.
- Persistence config qua `host.auth.save` + watcher: xác minh visibility delay.

# ARCHITECTURE — provider-hub v0.1.0

> Trạng thái: kiến trúc đã được POC chứng minh trên CLIProxyAPI v8.0.35 (`docs/POC_RESULTS.md`). Tài liệu này mô tả kiến trúc **mục tiêu v0.1.0**; `poc/` là bản chứng minh tối thiểu.

## 1. Tổng quan

```
                        CLIProxyAPI v8.0.35 host
   ┌──────────────────────────────────────────────────────────────┐
   │  client routes ─ conductor (auth.Manager: RR/cooldown/quota)  │
   │         ▲                            │                        │
   │  registry/models (per-auth scoping)  ▼                        │
   └─────────│────────────────── provider-hub.so ──────────────────┤
             │  JSON-RPC ABI  (cliproxy_plugin_init / call / …)    │
   ┌─────────▼─────────────────────────────────────────────────────┐
   │ provider-hub plugin                                           │
   │  ┌─────────────────┐   ┌──────────────────────────────────┐   │
   │  │ ABI glue (wire) │──▶│ Hub core                         │   │
   │  │ dispatch, host  │   │  ├ registry: instances atomic ptr │   │
   │  │ bridge, recover │   │  ├ auth: mint/parse/bind/sign     │   │
   │  └─────────────────┘   │  ├ catalog: per-auth model lists  │   │
   │                        │  ├ executor: route+proxy+stream   │   │
   │  capabilities:         │  ├ protocols: openai/anthropic/…  │   │
   │   auth_provider        │  ├ mgmt api + embedded UI         │   │
   │   model_provider(oauth)│  └ adapters: ollamacloud, openai- │   │
   │   executor             │     compat, (future)             │   │
   │   management           └──────────────────────────────────┘   │
   └──────────────────────────────────────────────────────────────┘
             │ HTTPS                     │ HTTPS
        ollama.com/api+…            openrouter.ai/…   (v0.2+)
```

## 2. Danh tính & namespace

| Khái niệm | Ví dụ | Chủ sở hữu |
|---|---|---|
| Plugin ID | `provider-hub` (= filename `.so`) | host |
| Provider key (conductor) | `provider-hub` | plugin (`auth.identifier`, `executor.identifier`) |
| Instance ID (internal upstream) | `ollama-cloud`, `openrouter`, `my-corp-llm` | plugin config / UI |
| Public model ID | `ollama-cloud/gemma4:31b` | plugin `model.for_auth` |
| Credential ID | auth file name `provider-hub-<inst>-<hash>.json` | plugin mint |

Quy tắc: executor **không** resolve upstream từ model string; resolve từ credential (`instance` trong auth metadata). Model string chỉ để strip prefix → upstream model.

## 3. Credential lifecycle

1. Config/UI → instance{keys[]} → plugin mint auth file qua `host.auth.save`:
   `{type:"provider-hub", kind:"provider-hub", instance, upstream_key, label, sig=HMAC(secret, instance‖key)}`
2. Watcher auth-dir → host `auth.parse` → plugin trả Auth{Provider:"provider-hub", Metadata:{instance,label}, StorageJSON:file}.
3. `model.for_auth` per auth → model list của instance → registry shard `(provider-hub, model)` → conductor.
4. Request → conductor chọn auth theo model → `ExecutorRequest` (AuthID, StorageJSON, Metadata, HTTPClient…).
5. Executor `classifyCredential` (signed/configured/adhoc/foreign) → forward `<base-url>` của instance.
6. `MarkResult` → cooldown/quota per-(auth,model) — native.

Xóa instance/key → plugin `os.Remove` auth file → watcher → auth unregister → model biến mất.

## 4. Components v0.1.0

| Package | Trách nhiệm | Trạng thái |
|---|---|---|
| `internal/abi` (từ `poc/plugin/cmd/provider-hub`) | cgo exports, envelope, RPC dispatch, host bridge, recover | POC ✓ → productionize |
| `internal/core/config` | parse/validate `config_yaml`, snapshot atomic | POC ✓ → mở rộng |
| `internal/core/registry` | instance registry, adapter lookup | POC ✓ (đơn giản) |
| `internal/core/auth` | mint/parse/bind/classify/sign | POC ✓ → harden |
| `internal/core/catalog` | per-instance model discovery + cache + `model.for_auth` | POC static → **dynamic `/api/tags`** |
| `internal/core/executor` | upstream call, error normalize, stream pump | POC ✓ → `host.http.*` |
| `internal/core/streaming` | SSE/NDJSON pump, format theo `request_path`, cancel | POC ✓ SSE → +NDJSON |
| `internal/protocols/openai` | chat completions adapter chung (Ollama Cloud + generic) | POC inline → tách |
| `internal/providers/ollamacloud` | base-url/tags/show/balance specifics | v0.1.0 |
| `internal/management` | routes + resources + UI assets embed | POC stub → UI MVP |

## 5. Streaming & errors

- Stream: `execute_stream` → headers ngay; goroutine đọc upstream SSE → `host.stream.emit` (payload base64, bare JSON cho `/v1/chat/completions`, `data:` prefix cho path khác) → `host.stream.close`. Emit fail → đóng upstream.
- Cancel: client disconnect → host cancel (`host_callback_id`) + emit fail; production dùng `host.http.do_stream` để host quản cancel upstream.
- Errors: upstream `{"error":msg}` + status → envelope `{http_status, code}`: 400→invalid_request, 401/403→invalid_api_key, 404→model_not_found, 429→quota_exceeded (+`force_cooldown` khi cần), 5xx→retryable. Không leak key/URL nội bộ.

## 6. Management UI (MVP v0.1.0)

- `resources[]`: `GET /v0/resource/plugins/provider-hub/` → single-file HTML app (embed, inline JS, CSP header).
- `routes[]` (management key): `GET /status`, `GET/POST/PUT/DELETE /instances`, `POST /instances/disable|enable|refresh`, `GET /instances/models`, `POST/DELETE /instances/keys` (v0.1.4+; append/remove theo `?id=`+`index`, last-key → 409). Instance id luôn qua `?id=`/body — host match exact-path.
- Browser → `fetch('/v0/management/plugins/provider-hub/…', {headers:{Authorization:'Bearer '+key}})` — key giữ trong sessionStorage của tab. Nguồn key (v0.1.3+): (a) auto-connect — decode `localStorage["cli-proxy-auth"]` (`enc::v2::` base64+XOR salt `cli-proxy-api-webui::secure-storage|host`; legacy `enc::v1::` salt thêm `|UA`) của CPAMC khi chạy same-origin trong iframe, chỉ với phiên có "Remember password"; watcher 3s phát hiện logout (CPAMC xoá keys) → disconnect; (b) nút "Import from CPAMC session" cùng cơ chế, có chủ đích; (c) nhập tay. Chỉ 2 keys được đọc (`cli-proxy-auth`, `isLoggedIn`), không enumerate storage, không postMessage, key không vào URL/log. Mutations chỉ qua routes; resources chỉ GET static.
- Security: never serialize raw key (mask `pre***suffix`), SSRF guard khi nhập base-url (default chỉ HTTPS public; flag `allow_private_upstream` rõ ràng), payload size cap, validation schema per adapter.

## 7. Thêm provider mới

- **Config-only** (generic OpenAI-compat): UI "Add provider" → adapter `openai-compat` + base-url + keys + (auto-discover `/v1/models`) — không cần rebuild. v0.1.0 ship adapter này tối thiểu để chứng minh.
- **Adapter mới** (protocol/auth khác): viết package `internal/providers/<name>` implement `Adapter` interface → rebuild `.so`. Interface segregation: mỗi adapter khai `DiscoverModels`, `ChatEndpoint`, `MapError`, `SupportsTools`…

## 8. Usage analytics subsystem (v0.8.0)

Smart Routing usage analytics là một **observer độc lập** bên trong
plugin — không nằm trên quyết định routing:

```
Router.Execute / ExecuteStream
   └─ usageTracker (per-request, nil-safe)
        ├─ RequestStarted(request_id, virtual snapshot)
        ├─ per target: beginAttempt → host.model.execute[_stream]
        │    └─ AttemptFinished(attempt_id=request_id:index, counters)
        └─ RequestFinished(status, selected, fallback_reason)
              │  (bounded channel, non-blocking send)
              ▼
   usage.Collector ── worker batch tx ──► SQLite
   <auth-dir>/provider-hub.usage.db     (WAL, busy_timeout)
              │  lazy open + retry; markInterrupted on start;
              │  retention job mỗi 6h
              ▼
   Querier/Exporter ──► GET /v0/management/plugins/provider-hub/usage/*
                          └── UI tab "Sử dụng token"
```

Quyết định kiến trúc chính (chi tiết `docs/USAGE_ANALYTICS_RESEARCH.md`):

- **Nguồn usage = response của từng attempt** tại router — non-stream
  parse body, stream sniff từng `host.model.stream_read` chunk trong
  pump (read-only, không đổi bytes emit). Native `usage.handle` của SDK
  8.1.4 **không** được đăng ký: host suppress record cho nested
  plugin-executor calls, nên không có record nào cho smart path.
- **`attempt_id = request_id + ":" + index`** → ghi idempotent
  (`INSERT OR IGNORE`); `request_id` random 128-bit hex, không chứa
  credential/model.
- **Canonical total = input + output**; cached ⊆ input, reasoning ⊆
  output — không bao giờ cộng lần hai. `reported_total_tokens` giữ riêng
  để audit.
- **Failure isolation**: `Options.Usage` nil → zero overhead; channel
  bounded + `select default` drop; panic/DB lỗi không lan vào inference;
  crash → `in_progress` → `interrupted`.
- **Snapshot identity**: alias/display/target/reasoning lấy tại attempt
  start — đổi config không viết đè lịch sử; `virtual_model_id` là model
  ID client gọi.
- **Persistence**: SQLite pure-Go (`modernc.org/sqlite`) trong auth-dir
  (non-`.json` → host watcher bỏ qua); host không cấp storage API.
- **Read path**: management `usage.go` validate filter/timezone/cursor;
  SQL parameterized; CSV export guard formula-injection + cap 50k rows.

## 9. Deployment & hạn chế nền tảng

- `.so` versioned: `provider-hub-v0.1.0.so` → plugin ID `provider-hub` (suffix `-v<semver>` strip).
- Update `.so`: shadow copy + re-register khi config reload; image cũ map mãi (restart để giải phóng).
- Platform: linux/amd64, linux/arm64, darwin/arm64, windows/amd64. **darwin/amd64 không hỗ trợ** (golang/go#38692).
- Secret store: `<auth-dir>/.provider-hub-secret` (0600) — single-node; multi-node cần cơ chế shared secret (O3).

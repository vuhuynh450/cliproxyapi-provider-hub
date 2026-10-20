# provider-hub

`provider-hub.so` — plugin native cho [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) biến một file `.so` duy nhất thành **provider hub nhiều upstream**: mỗi provider instance (Ollama Cloud, OpenAI-compatible tùy ý) được cấu hình một lần, plugin tự mint credential vào `auth-dir` và để **conductor native** của host lo scheduling (round-robin, cooldown, failover) — không cần model router riêng.

- **Một `.so` = n provider instances** — không cần plugin per provider.
- **Runtime Provider Manager UI** — thêm/tắt/xóa instance không restart, nhúng trong CPAMC.
- **Model discovery động** — `/api/tags` (ollamacloud) hoặc `/v1/models` (openai-compat), publish `<instance>/<model>` vào `/v1/models` của host.
- **Credential isolation** — một auth file per key, per-auth model scoping của host: key của instance A không bao giờ phục vụ model của instance B.

```
client ──POST /v1/chat/completions {model: "ollama-cloud/gemma4:31b"}
        │
CLIProxyAPI v8.0.35
        │   conductor (auth.Manager): RR giữa các auth file của instance
        ▼
provider-hub.so  ── executor: resolve instance từ credential, rewrite model,
        │             strip prefix → POST <base-url>/v1/chat/completions
        ▼
https://ollama.com  (hoặc upstream openai-compat khác)
```

## Yêu cầu

- **CLIProxyAPI v8.0.35** (đã verify trên binary thật, commit `ae3ee3be`).
- Build từ source: Go ≥ 1.26 + CGO (`gcc` hoặc tương đương).
- OS/arch: linux/amd64, linux/arm64, darwin/arm64, windows/amd64.
  **darwin/amd64 không được hỗ trợ** (golang/go#38692 — c-shared + TLS).
  Chi tiết: `docs/LIMITATIONS.md`.

## Quickstart

### 1. Build

```sh
make build      # → provider-hub.so (+ provider-hub.h)
```

### 2. Cài vào host

Copy `.so` vào thư mục `plugins.dir` của host. Tên file **là** plugin ID —
giữ nguyên `provider-hub.so` (versioned name `provider-hub-v0.1.0.so` vẫn
resolve về `provider-hub`).

### 3. Config tối thiểu (`config.yaml` của host)

```yaml
plugins:
  enabled: true          # (a) master switch của host — default false
  dir: "plugins"
  configs:
    provider-hub:
      enabled: true      # (b) bắt buộc — plugins.configs.<id>.enabled
                         #     mặc định FALSE: copy .so vào không đủ
      priority: 10
      instances:
        ollama-cloud:                       # instance id → prefix model
          adapter: ollamacloud
          # base-url mặc định https://ollama.com — không cần khai
          keys: ["sk-ollama-key-1"]         # tạo tại ollama.com/settings/keys
```

⚠️ **Gotcha phổ biến nhất**: quên `plugins.enabled` hoặc
`plugins.configs.provider-hub.enabled` → host không load plugin, không có
gì trong `/v1/models` và không có log lỗi rõ ràng. Kiểm tra cả hai cờ.

### 4. Verify

```sh
curl -s http://127.0.0.1:8317/v1/models \
  -H "Authorization: Bearer <access.api-key>"
# → "ollama-cloud/<model>" xuất hiện sau khi discovery đầu tiên hoàn tất
```

### 5. Chat đầu tiên

```sh
curl -s http://127.0.0.1:8317/v1/chat/completions \
  -H "Authorization: Bearer <access.api-key>" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "ollama-cloud/gemma4:31b",
    "messages": [{"role": "user", "content": "hi"}]
  }'
```

Stream: thêm `"stream": true` — plugin tự inject
`stream_options.include_usage` để client vẫn nhận usage chunk cuối.

## Provider Manager UI

- UI: `GET /v0/resource/plugins/provider-hub/ui` (public — chỉ HTML shell,
  không chứa dữ liệu/secret; mọi dữ liệu đi qua API authed bên dưới).
- **Auto-connect (v0.1.3+)**: mở từ menu "Provider Hub" trong CPAMC → UI
  tự tái sử dụng phiên quản trị đã persist (login có "Remember password")
  — không cần nhập key hay nhấn Connect. Logout CPAMC → UI tự disconnect.
  Standalone/không-remember: form nhập key + "Import from CPAMC session"
  vẫn còn như fallback. Cơ chế: decode `localStorage["cli-proxy-auth"]`
  (`enc::v1::`) cùng-origin — chỉ đọc đúng 2 keys, không enumerate storage.
- API: `GET/POST/PUT/DELETE /v0/management/plugins/provider-hub/instances`,
  `/status`, `/instances/disable|enable|refresh|models|keys|quota` — cần
  `Authorization: Bearer <management.secret-key>` (hoặc `X-Management-Key`).
  `/instances/keys` nhận POST `{keys:[…]}` (append+dedupe) và DELETE
  `?index=N` (last-key → 409); `/instances/quota` POST `?id=` force-refresh
  balance (v0.1.5+).
- Instance id truyền qua `?id=` hoặc `"id"` trong body (host match route
  exact-path, không có path params).
- Instance tạo qua UI persist trong `<auth-dir>/provider-hub.overlay` —
  sống sót restart và host config reload.

Chi tiết: `docs/PROVIDER_GUIDE.md`.

## Capabilities đã verify (host v8.0.35)

| Capability | Trạng thái |
|---|---|
| `auth_provider` | ✅ auth.parse + mint qua `host.auth.save`, sig HMAC |
| `model_provider` | ✅ `model.for_auth` per-auth (`executor_model_scope: "oauth"`) |
| `executor` (chat-completions) | ✅ non-stream + SSE stream + cancel propagation |
| `executor.count_tokens` | ✅ ước lượng `len(payload)/4` (không phải tokenizer thật) |
| `management` | ✅ 9 routes authed + 1 resource route (`/ui`) |
| `quota_provider` | ✅ `quota.fetch` → `/api/balance` (ollamacloud); `quota.reset` → 501 |
| `executor.http_request` | ❌ 501 `not_supported` (không implement) |
| `model_router` | — không khai: cố ý để conductor native điều phối |

Kết quả integration đầy đủ: 62 PASS / 0 FAIL / 2 SKIP —
`poc/RESULTS.md` (regenerate mỗi run), `docs/TESTING.md`.

## Docs

| File | Nội dung |
|---|---|
| `docs/OLLAMA_CLOUD.md` | Setup Ollama Cloud: API key, config, discovery, tools, quota, errors |
| `docs/PROVIDER_GUIDE.md` | Thêm instance qua UI/API; viết adapter mới |
| `docs/TESTING.md` | Unit test, integration harness, mock debug endpoints |
| `docs/LIMITATIONS.md` | Giới hạn đã biết (platform, secrets, SSRF, …) |
| `docs/ARCHITECTURE.md` | Kiến trúc & luồng dữ liệu |
| `docs/DECISIONS.md` | Quyết định thiết kế D1–D24 |
| `docs/RESEARCH.md` (+ `research/`) | Research host internals & Ollama Cloud API |
| `examples/` | `config.example.yaml`, `.env.example`, `curl-examples.sh` |
| `poc/README.md` | POC harness (`run_poc.sh`, mocks, integration tests) |

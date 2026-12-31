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

## Cài đặt

### Qua CLIProxyAPI Plugin Store (khuyến nghị)

CLIProxyAPI ≥ **8.0.35** hỗ trợ Plugin Store cho nguồn bên thứ ba (đã verify
store API + cài trực tiếp trên v8.0.35; registry `github-release` khớp
implementation v8.1.4).

1. Mở Management Center của host.
2. Mở mục **Third-party Plugin Sources**.
3. Thêm URL registry:

   ```
   https://raw.githubusercontent.com/vuhuynh450/cliproxyapi-provider-hub/main/registry.json
   ```

4. Vào tab **Store**, tìm **Provider Hub** → **Install**. Host tự chọn đúng
   artifact cho `GOOS/GOARCH`, kiểm SHA256 rồi giải nén vào
   `plugins/<goos>/<goarch>/`.

Tương đương bằng `config.yaml`:

```yaml
plugins:
  enabled: true
  store-sources:
    - "https://raw.githubusercontent.com/vuhuynh450/cliproxyapi-provider-hub/main/registry.json"
```

Cài qua Store tự bật `plugins.configs.provider-hub.enabled`. Nguồn HTTPS
không cần `store-auth`; nguồn HTTP nội bộ phải thêm rule
`allow-insecure: true` (xem `docs/PLUGIN_STORE_RELEASE.md`).

### Cài thủ công

Copy `.so` vào `plugins.dir` của host (xem **Quickstart** bên dưới).

### Update

Cài version mới từ Store; file `plugins/<goos>/<goarch>/provider-hub-v<ver>.<ext>`
mới được ghi cạnh bản cũ, host hot-reload sang bản mới (desired version lưu
trong `plugins.configs.provider-hub.store.version`). `plugins.configs` (kể cả
`instances`) và auth files giữ nguyên.

### Rollback

- Qua Store: gọi install kèm `?version=<bản cũ>` (UI: chọn version cũ nếu
  host hiển thị), hoặc
- Thủ công: tải release ZIP cũ từ GitHub Releases, giải nén lên
  `plugins/<goos>/<goarch>/`, sửa `plugins.configs.provider-hub.store.version`
  về bản cũ, restart host nếu không có hot reload.

Config không bị thay đổi trong quá trình rollback. Đã verify update
0.8.0→0.9.0 và rollback 0.9.0→0.8.0 trên staging v8.0.35.

Khi rollback từ 0.9.0 về trước: **ưu tiên khôi phục bản cấu hình tương thích
đã sao lưu trước khi nâng cấp** (config.yaml + overlay) rồi downgrade `.so`.
Nếu không có backup: xóa `reasoning-mode`/`fixed-effort` khỏi config/overlay
trước khi downgrade — parser 0.8.0 có thể bỏ qua field lạ nhưng hành vi đó
chưa chứng minh trên mọi đường nạp cấu hình. Chi tiết: `docs/SMART_ROUTING.md`
mục Migration/Rollback.

### Troubleshooting

- **Không thấy plugin trong Store:** kiểm tra `GET /v0/management/plugin-store`
  (`sources`, `source_errors`); nguồn HTTP nội bộ thiếu `allow-insecure`.
- **`plugin_install_failed`**: sai checksum hoặc artifact không khớp nền
  tảng (`<id>_<version>_<goos>_<goarch>.zip` bắt buộc).
- **Host không load plugin:** kiểm tra cả `plugins.enabled` và
  `plugins.configs.provider-hub.enabled`.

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
- **Tab `Sử dụng token` (v0.8.0+)**: token thực tế per virtual model và
  per target cho smart routing (input/output/cached/reasoning, request/
  attempt/fallback, coverage), chart theo thời gian, breakdown virtual ↔
  actual, lịch sử request + attempts, filter dùng chung và export CSV.
  API read-only: `GET /v0/management/plugins/provider-hub/usage/{status,
  summary,timeseries,virtual-models,models,requests,export}`. Dữ liệu lưu
  SQLite trong auth-dir (`provider-hub.usage.db`), retention mặc định 90
  ngày; xem `docs/USAGE_ANALYTICS.md`.

Chi tiết: `docs/PROVIDER_GUIDE.md`.

## Smart Routing — virtual model aliases

Virtual model alias `smart/<alias>` publish trên `/v1/models` như model thật;
request đi theo chuỗi target theo thứ tự ưu tiên qua conductor native của host
(fallback trước khi output đầu tiên commit; cooldown/quota per `(provider|model)`
shared giữa mọi alias). Chi tiết đầy đủ: `docs/SMART_ROUTING.md`.

- **Reasoning modes (v0.9.0+)**: mỗi alias có `reasoning-mode` —
  - `auto` (mặc định): với alias có giao đã xác minh,
    `capabilities.reasoning_levels` công bố **giao các mức reasoning thật của
    mọi target đang bật** (nguồn: metadata runtime đã verify hoặc spec catalog
    phù hợp — không phải mọi model đều có trường này; thiếu nguồn →
    `missing_data`). Client gửi effort trong giao → forward cùng mức sau chuẩn
    hóa (trim/lowercase) qua mọi lần thử/fallback, ngoài giao → 400
    `invalid_reasoning_effort` trước upstream.
  - `fixed`: alias áp một mức cố định — catalog chỉ công bố đúng mức hợp lệ
    duy nhất đó. Alias đang bật mà mức không verify được → save bị chặn 400
    `invalid_fixed_effort` (bản nháp `enabled: false` vẫn lưu được), runtime
    trả 409 `fixed_effort_invalid` (tự phục hồi khi metadata hợp lệ trở lại,
    config không bị xóa). Mã lỗi nội bộ có thể không xuất hiện nguyên dạng
    qua error translation của host — client thấy message/type.
  - legacy (suy ra): alias cũ có `reasoning` override per-target giữ hành vi
    nguyên vẹn, không validate client effort và không cho client chọn mức
    theo giao (không quảng bá `reasoning_levels`).
  - Target disabled không tính vào giao; target cooldown vẫn tính (không làm
    capability nhấp nháy). Thiếu metadata (`missing_data`): auto + client gửi
    effort → 400; client bỏ trống vẫn chạy mặc định upstream.
- **Context metadata trên `/v1/models` (v0.9.0+)**: client discovery thấy
  `context_length`/`context_window` và `max_completion_tokens`/`max_output_tokens`
  thật của virtual models thay vì window mặc định.
- **Export OpenCode (v0.9.0+)**: drawer export có field API key optional — khi
  điền, config export ghi `settings.apiKey` thay env-var reference.
  ⚠️ **File export chứa key là secret thật**: không commit, không share, xóa
  hoặc bảo vệ quyền truy cập sau khi dùng; key không bao giờ gửi lên management
  API hay lưu trong plugin.
- **Independent mode — experimental, mặc định OFF (v0.10.0+)**: cờ
  `routing.independent` trong **config gốc của host** (section plugin,
  không phải section `routing:` top-level của conductor):

  ```yaml
  plugins:
    configs:
      provider-hub:
        routing:
          enabled: true
          independent: true        # experimental, mặc định OFF (vắng = false)
  ```

  Khi ON, alias `smart/*` publish qua canonical routing record
  `provider-hub.routing.json` trong auth-dir (plugin sở hữu, ký HMAC) —
  hỗ trợ **0 custom instance** với auth native hợp lệ, không cần thêm
  instance trùng. File record không xác minh được ownership **không bao
  giờ bị plugin ghi đè/xóa** — báo conflict và chờ operator (quy trình
  khôi phục: backup → move file xung đột → sync mint lại → verify trước
  khi mở traffic). Overlay cũ trên đĩa có thể còn key `independent` —
  giá trị đó bị bỏ qua, cờ chỉ lấy từ YAML gốc và key bị loại khỏi
  overlay khi plugin lưu lại. Cold start: metadata catalog có thể mất
  khoảng 4 phút sau boot (TTL cadence, có spec fallback trong khoảng
  chờ). ⚠️ **Upgrade/rollback**: khôi phục backup cũ có thể làm sống
  lại quyền đã bị thu hồi sau backup — đối soát và áp lại thu hồi
  trước khi mở traffic; hạ về v0.9.1 mất khả năng publish alias khi
  0 custom instance. Chi tiết vận hành:
  [docs/SMART_ROUTING_OPERATIONS.md](docs/SMART_ROUTING_OPERATIONS.md);
  giới hạn: [docs/LIMITATIONS.md](docs/LIMITATIONS.md) §Smart routing;
  mẫu OMP (Oh My Pi):
  [examples/models-omp-provider-hub.yml](examples/models-omp-provider-hub.yml).
- API (dưới `/v0/management/plugins/provider-hub`, cần management key):
  - `GET /routing` — đọc trạng thái routing (alias, target, reasoning state,
    context policy); `PUT /routing` — bật/tắt routing.
  - `GET /routing/status` — trạng thái đồng bộ record slim cho polling UI
    (v0.10.0+).
  - `POST /routing/aliases` — tạo alias; `PUT /routing/aliases` — sửa;
    `DELETE /routing/aliases` — xóa.
  - `POST /routing/aliases/preview` — xem trước validation/intersection không lưu.
  - `GET /routing/models` — model khả dụng làm target; `GET /routing/opencode`
    — xuất cấu hình OpenCode.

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
| `docs/USAGE_ANALYTICS.md` | Tab `Sử dụng token`: token accounting, DB, API, CSV, config, retention |
| `docs/USAGE_ANALYTICS_PLAN.md` | Plan kiến trúc/schema/API/UI/test của release 0.8.0 |
| `docs/USAGE_ANALYTICS_RESEARCH.md` | Evidence PoC (usage trong response vs native `usage.handle`, SQLite path) |
| `docs/USAGE_ANALYTICS_TEST_REPORT.md` | Kết quả unit/integration/staging/E2E + scenarios A–K |
| `docs/USAGE_ANALYTICS_FINAL_REPORT.md` | Báo cáo tổng v0.8.0 RC: kiến trúc, verify, overhead, trạng thái |
| `docs/UI_EMBED_LAYOUT.md` | Sửa layout nhúng CPAMC: scroll owner, host-chrome offset, full-width; verify thật trên 8317 |
| `docs/LEGACY_VIRTUAL_MODEL_REMOVAL.md` | Bỏ legacy `<inst>/smart/<alias>`: canonical-only model IDs, migration client, normalize usage history |
| `docs/SMART_ROUTING.md` | Virtual model aliases: reasoning modes auto/fixed/legacy, intersection, cooldown/quota, migration & rollback 0.9.0 |
| `docs/SMART_ROUTING_OPERATIONS.md` | Vận hành independent mode: bật/tắt, bootstrap, cold start, recovery conflict, rollback, ownership/ACL |
| `docs/SMART_ROUTING_REASONING_CLOSEOUT_RESULTS.md` | Evidence nghiệm thu reasoning: unit/race/host-level/browser + giới hạn |
| `docs/PROVIDER_GUIDE.md` | Thêm instance qua UI/API; viết adapter mới |
| `docs/PLUGIN_STORE_RELEASE.md` | Phân phối public qua GitHub Plugin Store, release pipeline, rollback, security audit |
| `docs/TESTING.md` | Unit test, integration harness, mock debug endpoints |
| `docs/LIMITATIONS.md` | Giới hạn đã biết (platform, secrets, SSRF, …) |
| `docs/ARCHITECTURE.md` | Kiến trúc & luồng dữ liệu |
| `docs/DECISIONS.md` | Quyết định thiết kế D1–D24 |
| `docs/RESEARCH.md` (+ `research/`) | Research host internals & Ollama Cloud API |
| `examples/` | `config.example.yaml`, `.env.example`, `curl-examples.sh`, `models-omp-provider-hub.yml` (mẫu OMP cho smart aliases) |
| `poc/README.md` | POC harness (`run_poc.sh`, mocks, integration tests) |

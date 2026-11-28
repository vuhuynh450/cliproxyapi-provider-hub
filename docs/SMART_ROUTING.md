# Smart Model Routing — Virtual Model Aliases (v0.3.0)

Một plugin duy nhất. Virtual model alias (`smart/<alias>` — ID canonical
độc lập với instance, không còn prefix `<instance>`) được publish trên
`/v1/models` như model thật; mỗi request tới alias đi theo danh
sách target **theo thứ tự ưu tiên** qua `host.model.execute{,_stream}` — tức
đi qua conductor native của CLIProxyAPI (credential selection, per-auth
cooldown, quota) thay vì tự gọi upstream.

## Khái niệm

- **Alias**: tên kebab-case (`coding-auto`). Public id: `smart/<alias>`
  (canonical, một ID duy nhất). ID đó được **mọi** credential provider-hub
  đăng ký → borrowed-auth SPOF giảm (outer hop mượn một auth bất kỳ đang
  healthy). Legacy `<instance>/smart/<alias>` đã bị xóa ở v0.8.0 — xem
  `docs/LEGACY_VIRTUAL_MODEL_REMOVAL.md`.
- **Targets**: danh sách có thứ tự của model id thật, **giữ nguyên
  instance prefix** (vd `devin/swe-2-1`,
  `commandcode/deepseek/deepseek-v4.1-flash`). Không round-robin, không giới
  hạn số lượng; thêm `provider` để pin `forced_provider` khi model id trùng
  trên nhiều provider.
- **Fallback**: chỉ xảy ra *trước khi output đầu tiên commit ra client*
  (non-stream: luôn; stream: trước chunk đầu — kể cả khi upstream trả 200 rồi
  chunk đầu là error document hoặc stream rỗng). Sau commit: stream đóng sạch
  với lỗi, **không replay**.
- **Cooldown + failback**: per `(provider|model)` shared giữa mọi alias
  (429/quota là tín hiệu upstream-level). Backoff `max(retry_after,
  min(30s << failures, 300s))`. Sau cooldown: **1 request thật đầu tiên** làm
  probe (CAS single-flight — 20 concurrent agents chỉ tạo 1 probe), success →
  HEALTHY + reset failures, fail → backoff bậc kế.
- **Quota gate**: tại cooldown-expiry, `host.auth.list` (single-flight ≥5s)
  kiểm tra auth còn `unavailable`/`next_retry_after` → giữ probe lại tới mốc
  reset thay vì bắn probe chắc chắn chết. Fail-open khi không xác định được.
- **Reasoning**: `targets[].reasoning` → `reasoning_effort` trong payload
  trước khi forward. Catalog khai `Thinking{Levels:[none…max],DynamicAllowed}`
  cho alias (bắt buộc — host strip `reasoning_effort` nếu model không khai
  Thinking; verified trên v8.1.4). Chỉ verify trên openai-compat targets.

## Cấu hình (config.yaml → plugins.configs.provider-hub)

```yaml
routing:
  enabled: true                      # false → alias không resolve (404)
  virtual-models:
    coding-auto:
      display-name: "Coding Auto"    # optional
      enabled: true                  # optional, default true
      targets:
        - model: "devin/swe-2-1"     # model id như trên /v1/models
          provider: "devin"          # optional → forced_provider
          reasoning: "high"          # optional → reasoning_effort
          enabled: true
        - model: "commandcode/deepseek/deepseek-v4.1-flash"
          reasoning: "high"
```

Validation (reject toàn config khi sai): alias kebab `[a-z0-9][a-z0-9-]*`
≤128; trùng instance id/model đã publish; target rỗng/self/nested `smart/`
alias; reasoning ≤32 ký tự. Targets trùng → warning + dedupe.

## Management API (`/v0/management/plugins/provider-hub`, Bearer secret-key)

| Method | Path | Body | Kết quả |
|---|---|---|---|
| GET | `/routing` | — | `{enabled, virtual_models:[…targets+live state+recent_events], recent, stream_reads}` |
| PUT | `/routing` | `{enabled}` | toggle toàn section |
| POST | `/routing/aliases` | `{alias, display_name?, enabled?, targets[]}` | 201 · 409 `alias_exists` · 400 `invalid_target` |
| PUT | `/routing/aliases` | `{alias, display_name?, enabled?, targets?}` | partial; targets present = replace toàn bộ |
| DELETE | `/routing/aliases` | `{alias}` hoặc `?alias=` | 200 · 404 `alias_not_found` |

Mọi mutation → validate → overlay persist (`auths/provider-hub.overlay`
`routing:`) → reapply → `catalog_rev` push → alias publish/retract trên
`/v1/models` **không cần restart** (~2s). Overlay thay toàn bộ section nên
config-owned alias cũng sửa/xóa được.

## Management UI

Tab **Routing** ở hub-level (cạnh tab Providers) của embedded UI
(`/v0/resource/plugins/provider-hub/ui`): toggle, alias cards với live state
(cooldown countdown / probing / failures) poll 5s, targets editor
add/remove/reorder, recent events.

## OpenCode / client config

Model id = id trên `/v1/models` của host (đã gồm prefix). Ví dụ `opencode.json`:

```jsonc
{
  "provider": {
    "cliproxy": {
      "options": { "baseURL": "http://<host>:8317/v1", "apiKey": "..." },
      "models": {
        "smart/coding-auto": { "id": "smart/coding-auto" }
      }
    }
  }
}
```

→ dùng `cliproxy/smart/coding-auto` trong OpenCode. Publish id luôn là
canonical `smart/<alias>` (một ID duy nhất cho mỗi virtual model); xem
`GET /v1/models` trên host để lấy id chính xác.

## Deploy production (host v8.1.4, docker eceasy/cli-proxy-api)

1. Build: `make build VERSION=0.3.0` → `provider-hub-v0.3.0.so` (không ghi đè
   bản đang chạy; host load .so theo tên file — swap cần restart container).
2. Targets gợi ý cho `coding-auto` (đã verify tồn tại trên /v1/models prod):
   `devin/swe-2-1` → `devin/deepseek-v4-1-flash-1017`
   (`commandcode/deepseek/deepseek-v4.1-flash` hỗ trợ efforts low/high/max).
3. Routing có thể tạo/sửa hoàn toàn qua UI/API sau khi plugin mới đã chạy —
   không cần sửa config.yaml gốc.

## Giới hạn đã biết

- Envelope lỗi host không forward `Retry-After` → cooldown floor 30s; lấy
  `next_retry_after` từ `host.auth.list` khi có.
- `reasoning_effort` trên target **native** (không openai-compat) chưa verify.
- Alias target là provider-hub model khác → nested re-entry executor (OK,
  đã test); alias → alias bị cấm ở validation.
- Deferred: `auth_id` pinning, per-target `exit_protocol`, bodies non-openai,
  `reset_cooldown` admin endpoint, persistent history.

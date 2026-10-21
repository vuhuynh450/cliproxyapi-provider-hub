# PROVIDER GUIDE — thêm provider vào provider-hub

Hai cách:

1. **Config-only** — dùng adapter có sẵn (`openai-compat`, `ollamacloud`) qua
   YAML hoặc Provider Manager UI/API. Không rebuild.
2. **Adapter mới** — upstream khác giao thức discovery/chat: viết Go code,
   rebuild `.so`.

## 1. Thêm instance — qua UI / Management API

### UI

`GET /v0/resource/plugins/provider-hub/ui` (public, chỉ HTML shell) → nhập
management key (lưu sessionStorage) → form "Add provider instance" →
Add. Bên dưới UI gọi đúng các API dưới đây.

### Management API

Base: `/v0/management/plugins/provider-hub` — auth bằng
`Authorization: Bearer <management.secret-key>` (hoặc `X-Management-Key`;
`MANAGEMENT_PASSWORD` env cũng được chấp nhận bởi host).
Payload tối đa 64KB; JSON unknown-field bị reject (`DisallowUnknownFields`).

| Route | Method | Body / query | Ghi chú |
|---|---|---|---|
| `/status` | GET | — | version, enabled, issues, adapters, quota, catalog |
| `/instances` | GET | — | list redacted (keys masked `abcd***z`) |
| `/instances` | POST | `InstanceSpec` | → 201 + view redacted |
| `/instances` | PUT | `InstancePatch` + `?id=` | nil field giữ nguyên; `adapter` immutable |
| `/instances` | DELETE | `?id=` | chỉ UI-managed (config-owned → 409 `config_owned`) |
| `/instances/disable` | POST | `?id=` | retract credential + models |
| `/instances/enable` | POST | `?id=` | khôi phục |
| `/instances/refresh` | POST | `?id=` | ép discovery ngay |
| `/instances/models` | GET | `?id=` | published set + catalog status |
| `/instances/keys` | POST | `{keys:[…]}` + `?id=` | append + dedupe; → view (v0.1.4+) |
| `/instances/keys` | DELETE | `?id=&index=N` | remove theo index; last-key → 409 `last_key` (v0.1.4+) |
| `/instances/quota` | POST | `?id=` | invalidate balance cache → fetch lại; → view (v0.1.5+; disabled OK) |

> Host match route **exact-path** → instance id luôn qua `?id=` hoặc
> `"id"` trong body, KHÔNG có `/instances/{id}`.

`InstanceSpec` (snake_case **hoặc** kebab-case đều được):

```json
{
  "id": "my-corp",
  "adapter": "openai-compat",
  "base_url": "https://llm.corp.example",       // hoặc "base-url"
  "keys": ["sk-corp-1", "sk-corp-2"],
  "models": ["corp-70b"],                        // include-list; rỗng = publish discovery
  "exclude": ["deprecated-1"],
  "refresh_interval": "5m",                      // hoặc "refresh-interval" / giây
  "allow_private_upstream": true,                // hoặc "allow-private-upstream"
  "disabled": false
}
```

`InstancePatch`: subset `{id, base_url|base-url, keys, models, exclude,
refresh_interval|refresh-interval, allow_private_upstream|allow-private-upstream}`;
`null` = giữ nguyên; `[]` = xóa sạch danh sách.

### Quy tắc SSRF (`ValidateUpstreamURL`)

- Mặc định (`allow-private-upstream` không bật): **chỉ `https`**, host
  phải là public IP — literal hoặc resolve. Reject: loopback, RFC1918,
  link-local (gồm `169.254.0.0/16` metadata endpoints), CGNAT
  `100.64.0.0/10`, benchmark `198.18.0.0/15`, TEST-NET, multicast,
  reserved, IPv6 ngoài `2000::/3`.
- `allow-private-upstream: true` → cho phép `http` + mọi dải IP
  (dev/on-prem). Chỉ bật khi bạn kiểm soát host.
- Luôn reject: `file://`, `gopher://`, userinfo trong URL
  (`https://user@host`), query/fragment.
- Độ chặt khác nhau theo đường vào:
  - **Config YAML** (local admin): DNS resolve fail hoặc resolve ra IP
    private → chỉ ghi `issues` trong `/status`, instance vẫn chạy
    (hostname nội bộ hợp lệ mà validation-time không resolve được).
  - **Management API/UI** (remote caller): cùng tình huống → **400 reject**
    — không cho plugin thành SSRF probe.
- DNS chỉ resolve **một lần lúc validate**; hostname đổi answers sau đó
  (rebinding) không được re-check — request path resolve lại qua host
  transport. Best-effort, không phải sandbox.

### Overlay — persistence của instance tạo qua UI

- File: `<auth-dir>/provider-hub.overlay` (0600, KHÔNG phải `*.json` nên
  watcher bỏ qua). Entry:
  - `spec != null` → instance UI-managed, **thay thế hoàn toàn** entry
    cùng-id trong YAML (UI authoritative cho managed instance).
  - `spec == null` → tombstone `disabled` trên instance config-owned.
- Merge: `effective = YAML base + overlay` ở mọi lần `plugin.register` /
  `plugin.reconfigure` → UI instances + tombstones sống sót restart và
  host config reload (verify T12, T14c).
- ⚠️ `keys` trong overlay lưu **cleartext** (giống auth files) — bảo vệ
  auth-dir như chứa secrets.
- Xóa instance config-owned: không được qua API (409) — disable, hoặc sửa
  YAML. Instance YAML mà user PUT qua UI sẽ "chuyển ownership" sang
  managed (overlay seed từ spec hiện tại).

### Ví dụ openai-compat

```sh
curl -X POST "$HOST/v0/management/plugins/provider-hub/instances" \
  -H "Authorization: Bearer $MGMT_KEY" -H "Content-Type: application/json" \
  -d '{
    "id": "openrouter",
    "adapter": "openai-compat",
    "base-url": "https://openrouter.ai/api",
    "keys": ["sk-or-..."],
    "refresh-interval": "10m"
  }'
```

`openai-compat`: discovery `GET <base-url>/v1/models` (OpenAI list shape),
publish mọi `data[].id`. Không field-strip (generic upstreams khác nhau);
`stream_options.include_usage` được inject (upstream không hỗ trợ thì
bỏ qua lặng lẽ).

## 2. Viết adapter mới

### Interfaces (`internal/providers/providers.go`)

```go
type Adapter interface {
    DiscoverModels(ctx context.Context, up upstream.Upstream, inst *Instance) ([]Model, error)
}

// Tùy chọn — rewrite payload /v1/chat/completions sau khi model đã rewrite:
type RequestPreparer interface {
    PrepareChatRequest(body []byte, stream bool) (out []byte, warnings []string)
}

// Tùy chọn — đọc số dư/quota per key:
type Balancer interface {
    Balance(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error)
}

// Tùy chọn — invalidate cache balance+usage của instance (v0.1.5+):
type BalanceInvalidator interface {
    InvalidateBalance(inst *Instance)
}

// Tùy chọn — map raw balance doc → normalized UI DTO (v0.1.6+):
type BalanceNormalizer interface {
    NormalizeBalance(raw json.RawMessage) *NormalizedBalance
}

// Tùy chọn — usage stats account-scoped per credential (v0.1.6+):
type UsageReporter interface {
    Usage(ctx context.Context, up upstream.Upstream, inst *Instance, key string) (json.RawMessage, error)
}
```

- `upstream.Upstream` = transport của plugin (`Do`, `DoStream`) —
  production đi qua `host.http.*` (proxy/log/host transport policy áp
  dụng); test dùng `upstream.NewDirect(&http.Client{})`.
- `providers.Model`: `{ID, DisplayName, Capabilities{Tools,Thinking,Vision},
  ContextLength, ThinkingLevels, Raw}` → map sang `catalog.ModelInfo`:
  `Tools`→`SupportedParameters:["tools"]`, `Vision`→`SupportedInputModalities:["text","image"]`,
  `Thinking`→`Thinking{ZeroAllowed:true, DynamicAllowed:true, Levels}`.
- `DiscoverModels`: trả error → discovery loop giữ last-known-good
  (snapshot `stale`), không crash instance. Timeout chuẩn:
  `discoveryTimeout = 30s` (list), `callTimeout = 8s` (aux calls như
  `/api/show`, balance).
- `PrepareChatRequest`: **không bao giờ fail** — strip field không hỗ trợ
  + trả warnings (log qua `host.log`). Non-JSON body → passthrough.
  Gọi helper `ensureStreamUsage(doc, stream)` nếu upstream hỗ trợ
  `stream_options.include_usage`.
- `Balance`: cache phía adapter (upstream thường rate-limit balance
  endpoints). Lỗi được cache và surface per-entry, không fail cả call.
- Helpers sẵn có: `providers.BaseURL(inst)`, `get`, `post`, `keyHeader`
  (Bearer key đầu tiên hoặc key chỉ định), `trimName`, `capSet`.

### Đăng ký

1. `internal/core/config/config.go`:
   - thêm const `AdapterX = "x"` và nhánh trong `NormalizeAdapter`;
   - nếu có endpoint public canonical → thêm `config.DefaultBaseURLs[x]`
     (nếu không, `base-url` bắt buộc).
2. `internal/providers/providers.go` → `registry`:
   `config.AdapterX: newX()`.
3. `adapter: x` dùng được ngay trong YAML và API (validation qua
   `NormalizeAdapter`).

### Test pattern (theo `providers_test.go`)

- `httptest.NewServer` làm upstream giả + `upstream.NewDirect(nil)` làm
  transport → không cần host.
- Bắt buộc cover: discovery OK (sort, dedupe, bỏ entry thiếu tên), error
  upstream surfaced, `nil` transport → error, `Lookup(id)` round-trip,
  `Adapters()` chứa id mới.
- `PrepareChatRequest`: field-strip, `include_usage` injection (stream +
  non-stream), non-JSON passthrough.
- `Balancer`: cache TTL, lỗi cache, response shape.
- Chạy `go test -race ./internal/providers/`.

### Checklist adapter mới

- [ ] `internal/providers/<name>.go` implement `Adapter` (+ hooks).
- [ ] `config.Adapter*` + `NormalizeAdapter` + `DefaultBaseURLs` (nếu có).
- [ ] Entry trong `registry` (`providers.go`).
- [ ] Unit tests (`<name>_test.go`) theo pattern trên; `make test` xanh.
- [ ] Docs: bảng adapter trong `docs/PROVIDER_GUIDE.md` §1 /
      `docs/OLLAMA_CLOUD.md`-style doc nếu provider lớn.
- [ ] Nếu discovery endpoint khác shape → vẫn trả `[]Model` chuẩn;
      capability map vào `Capabilities`.
- [ ] Không log/serialize raw key; balance/quota phải qua masked labels.

## 3. Tham khảo

- `internal/providers/openaicompat.go` — adapter tối thiểu (~60 dòng).
- `internal/providers/ollamacloud.go` — adapter đầy đủ: enrich, preparer,
  balancer, caches.
- `internal/core/executor/executor.go` — nơi `PrepareChatRequest` được gọi.
- `internal/core/catalog/dynamic.go` — refresh loop + `OnChange` push.

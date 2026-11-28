# Bỏ Legacy Virtual Model ID (v0.8.0)

Từ v0.8.0, mỗi virtual model chỉ có **một** public model ID canonical,
độc lập với provider instance:

| | Trước v0.8.0 | Từ v0.8.0 |
|---|---|---|
| Public API (`/v1/models`) | `<instance>/smart/<alias>` | `smart/<alias>` |
| OpenCode model ID | `cliproxy/<alias>` (config cũ) | `cliproxy/smart/<alias>` |
| Canonical ID nội bộ | `smart/<alias>` (không publish) | `smart/<alias>` |

Legacy `<instance>/smart/<alias>` **không còn resolve** virtual model.
Request tới ID đó là request tới một model upstream thường (và fail nếu
upstream không có model tên `smart/<alias>`). Không còn alias generation,
alias resolution, legacy publication hay field `legacy_ids` trong
management API.

## Migration client (bắt buộc trước khi deploy)

Thay mọi virtual model ID dạng `<instance>/smart/<alias>` bằng
`smart/<alias>`.

OpenCode (`opencode.json`):

```json
{
  "provider": {
    "cliproxy": {
      "models": {
        "smart/vhcoding": { "id": "smart/vhcoding" }
      }
    }
  }
}
```

- `Copy Model ID` trong Routing Card → `smart/<alias>`.
- `Copy Model Config` / `Copy Full OpenCode Config` → chỉ canonical
  (`modelID`, key trong `models`, `qualified_model_id`
  `cliproxy/smart/<alias>`).
- Request một alias bằng legacy ID trên host v0.8.0 trả
  `400 model_not_found` (host biết ID đó là model thường nhưng không có
  provider/upstream model tương ứng), không fallback sang virtual model.

## Phạm vi đã xóa

- `config.VirtualModelID` (helper tạo ID legacy).
- Publish `<inst>/smart/<alias>` trong `model.for_auth`.
- Nhánh resolve ID có instance prefix trong router (`splitVirtual` /
  `resolve`), gồm `model_instance_mismatch` cho virtual ID.
- `legacy_ids` và `public_ids` legacy trong `GET /routing` và response
  CRUD alias; legacy section/count/copy trong Routing Card UI.
- Interceptor allowlist entries cho legacy ID.
- Dead code/validation chỉ phục vụ legacy virtual ID.

Không đổi: Smart Routing engine, fallback/failback, cooldown/quota,
Adaptive Context, Context Policy, capability metadata, reasoning
override, canonical registration semantics, usage collector/token
accounting, streaming, auth.

## Actual upstream model IDs

Instance namespace của upstream models **giữ nguyên**:

- `devin/swe-2-1`
- `commandcode/deepseek/deepseek-v4.1-flash`

Chỉ virtual model mất instance prefix. Một upstream model thật tên
`smart/foo` vẫn gọi được qua `<instance>/smart/foo` (đây là model
thường, không phải virtual alias).

## Usage Analytics với dữ liệu lịch sử

DB usage **không bị migrate/xóa**. Query layer normalize khi đọc:

- `smart/<alias>` giữ nguyên.
- `<instance>/smart/<alias>` → `smart/<alias>` **chỉ khi** `<alias>`
  khớp chính xác alias đang có trong config (kể cả alias đang disabled).
- Row canonical + legacy của cùng alias được gộp group, token/attempt/
  request cộng đúng một lần — không double count.
- Filter `virtual_model=smart/<alias>` match cả row canonical lẫn legacy.
- Requests table và CSV export hiển thị canonical; dữ liệu gốc trong DB
  giữ nguyên.
- Upstream model thật dạng `dept/smart/<other>` (không phải alias) giữ
  nguyên ID.

Alias đã bị xóa khỏi config không còn nhận diện được legacy history của
nó (không thể chứng minh chính xác cùng virtual model) — row giữ raw ID.

## Verification (2026-11-28)

- `go build ./...`, `go vet ./...`: sạch.
- `go test ./... -count=1`, `go test -race ./... -count=1`: toàn xanh.
- `go test ./internal/core/catalog -run 'Canonical|Dedupes'`: PASS (3
  catalog canonical tests trước đây `t.Skip` đã bật và pass; chỉ còn
  `TestVirtualMetaModalities` skip vì capability lane chưa xong).
- PoC host 18317: `/v1/models` chỉ có `smart/coding-auto`,
  `smart/pinned`, `smart/stream-guard`; 0 ID `<inst>/smart/`;
  `smart/coding-auto` route thành công; `ollama-cloud/smart/coding-auto`
  → `400 model_not_found`; `ollama-cloud/m1` + `provider-b/m1` vẫn 200;
  `GET /routing` không còn `legacy_ids`; OpenCode export chỉ canonical.
- Integration `poc/tests/integration.sh`: 109 pass / 2 fail / 1 skip —
  2 fail là flake fixture `cc-pause` (T17m1/T17e) đã documented, không
  liên quan legacy; T18a–f usage pass.
- Docker test host 8317 (CPAMC embed thật): `/v1/models` chỉ
  `smart/vhcoding`; legacy → `400 model_not_found`; canonical request
  thật thành công (74 tok); Routing Card chỉ còn `smart/vhcoding` +
  Copy, không section legacy; usage API gộp row lịch sử legacy + row
  canonical mới thành `smart/vhcoding` (2 request, 195 token — đúng
  tổng, không double count).
- UI layout regression: `poc/tests/ui_layout_shell.mjs` **412/412**.

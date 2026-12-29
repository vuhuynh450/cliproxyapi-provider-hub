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
  trên nhiều provider. Pin trùng đúng phân đoạn đầu của model id (vd
  provider `devin` trên `devin/swe-2-1` — UI tự điền khi model chỉ có một
  provider) là **no-op**: metadata reasoning/context resolve y hệt target
  không pin, vì prefix đó là instance tự nêu tên chứ không phải một phần
  của upstream name. Pin khác provider (foreign) giữ nguyên toàn bộ model
  id làm upstream name khi tra metadata.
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
- **Reasoning**: mỗi alias có `reasoning_mode` — `auto` (mặc định),
  `fixed` hoặc legacy suy ra (xem mục Reasoning modes bên dưới). Catalog
  khai `Thinking{Levels,DynamicAllowed}` theo mode: auto = **giao các
  mức reasoning thật của mọi target đang bật** (không phải tập 7 mức
  tổng hợp); fixed = đúng một mức cố định; legacy = 7 mức tương thích
  host như trước (host strip `reasoning_effort` nếu model không khai
  Thinking; verified trên v8.1.4).

## Cấu hình (config.yaml → plugins.configs.provider-hub)

```yaml
routing:
  enabled: true                      # false → alias không resolve (404)
  virtual-models:
    coding-auto:
      display-name: "Coding Auto"    # optional
      enabled: true                  # optional, default true
      reasoning-mode: "auto"         # optional: "auto" | "fixed" (mặc định suy ra, xem dưới)
      # fixed-effort: "high"         # bắt buộc khi reasoning-mode = fixed
      targets:
        - model: "devin/swe-2-1"     # model id như trên /v1/models
          provider: "devin"          # optional → forced_provider
          reasoning: "high"          # optional → per-target override (chỉ còn tác dụng ở legacy mode)
          enabled: true
        - model: "commandcode/deepseek/deepseek-v4.1-flash"
          reasoning: "high"
```

Validation (reject toàn config khi sai): alias kebab `[a-z0-9][a-z0-9-]*`
≤128; trùng instance id/model đã publish; target rỗng/self/nested `smart/`
alias; reasoning ≤32 ký tự; `reasoning-mode` chỉ nhận `auto`/`fixed`;
`fixed-effort` bắt buộc khi mode fixed và bị cấm ở mode khác. Targets
trùng → warning + dedupe. Mode auto/fixed mà target còn `reasoning`
override → warning "override inert" (không reject, không tự xóa).

## Reasoning modes (giao mức reasoning của chain)

**Tập mức quảng bá** của một alias là giao (intersection) các mức
reasoning thật — do provider công bố qua discovery/spec, không suy đoán
theo tên — của **mọi target đang bật**, kể cả target dự phòng. Tính lại
mỗi lần thêm/xóa/sửa/bật/tắt target hoặc refresh metadata; không lưu
như cấu hình tĩnh. Cooldown/quota/context-fit KHÔNG ảnh hưởng: target
đang cooldown vẫn tính vào giao (nó sẽ hết cooldown). Ví dụ chuẩn:

| Target | Mức hỗ trợ | Giao tích lũy |
| --- | --- | --- |
| deepseek-v4.1-flash | low, high, max | low, high, max |
| + minimax-m3.1-flash | low, medium, high, xhigh, max | low, high, max |
| + MiniMax-M3 | low, medium, high | low, high |

Tắt target thứ ba → giao khôi phục `low, high, max`.

- **`auto`** (mặc định cho alias mới): client gửi `reasoning_effort`
  (hoặc `reasoning.effort`) thuộc giao → forward đúng mức đó qua mọi
  lần thử/fallback. Không gửi → upstream dùng mặc định, plugin không
  tự chèn. Mức không thuộc giao → **HTTP 400 `invalid_reasoning_effort`**
  kèm danh sách mức hợp lệ, trước lần gọi upstream đầu tiên (0 upstream
  call), không retry. `reasoning_effort` và `reasoning.effort` mâu thuẫn
  → 400 `reasoning_effort_conflict`. Giá trị hiện diện nhưng không hợp
  lệ về mặt hình thức (non-string, whitespace) → 400
  `invalid_reasoning_effort` ngay tại plugin. Khi metadata chưa đủ
  (missing_data) plugin không validate được → **client bỏ trống vẫn chạy
  theo mặc định upstream; client gửi effort quan sát được → 400
  `invalid_reasoning_effort`** nêu chưa xác minh được mức và hướng dẫn bỏ
  trường `reasoning_effort`/`reasoning.effort` — KHÔNG còn passthrough mù
  (xem mục Rollback về thay đổi tương thích).
- **`fixed`**: chỉ công bố đúng một mức (`fixed-effort`); client bỏ
  trống → áp mức đó; client gửi mức khác → 400. Chỉ lưu/công bố/chạy
  khi reasoning state của alias là `ok` và `fixed-effort` thuộc giao —
  mọi state khác (`missing_data`, `unsupported`, `empty_intersection`,
  no targets) đều bị chặn:
  - **Runtime**: request tới alias fixed ở mọi state khác `ok` (kể cả
    `missing_data` — ví dụ discovery chưa xong) → **409
    `fixed_effort_invalid` trước upstream kể cả khi client bỏ trống**;
    không stamp mức cấu hình. Tự phục hồi khi metadata hợp lệ trở lại
    (state `ok` + mức thuộc giao); giá trị cấu hình đã lưu KHÔNG bị xóa
    — admin tự sửa khi cần.
  - **Lưu (create/update, kể cả enable alias cũ)**: state khác `ok` hoặc
    mức không thuộc giao → **400 `invalid_fixed_effort`**, không thay
    đổi cấu hình lưu hay runtime. Ngoại lệ: alias đang `enabled: false`
    (bản nháp) được phép lưu để soạn trước — khi enable lại mà state
    chưa hợp lệ sẽ bị chặn như trên.
  - **Catalog/intercept**: không công bố `reasoning_levels` của mức
    fixed khi cấu hình không còn hợp lệ (target refresh làm mất mức
    hoặc metadata chưa xác minh) — cơ chế xóa capability khi mức biến
    mất mô tả ở đoạn client `/v1/models` bên dưới.
  - **Validate membership lúc lưu** qua management API: 400
    `invalid_fixed_effort` khi state hiện tại không phải `ok` hoặc giao
    không chứa mức đó (preview trả `fixed_effort_valid: false` cùng
    `valid: false` — nhất quán giữa preview và save).
- **legacy** (suy ra, không nhập được): `reasoning_mode` để trống và có
  ít nhất một target với `reasoning` override → hành vi cũ nguyên vẹn
  (override stamp per-target, client effort không validate). Alias
  legacy không quảng bá mức nào client không điều khiển được
  (`capabilities.reasoning_levels` vắng mặt); management view hiển thị
  cảnh báo override. Khi chuyển sang auto/fixed nên xóa override —
  backend cảnh báo "inert" nhưng không tự sửa YAML/overlay.
- **Không có mức nào được công bố** trong 4 trạng thái: không có target
  enabled, thiếu metadata (missing_data), có target xác nhận không hỗ
  trợ chọn mức (unsupported), hoặc giao rỗng (empty_intersection).
  `/v1/models` khi đó không có `capabilities.reasoning_levels` — và khi
  mức biến mất, `capabilities.reasoning` cùng `reasoning_levels` của
  alias **bị xóa khỏi output kể cả khi entry đầu vào đã chứa chúng từ
  lần intercept trước** (các capability khác giữ nguyên); alias vẫn
  khai `Thinking{DynamicAllowed}` như khai báo tương thích host —
  KHÔNG phải bằng chứng model hỗ trợ. Lý do + target liên quan xem trong
  management API (`reasoning.state`, `reasoning.reason`, per-target
  `reasoning_state`).

Client đọc mức hợp lệ từ `/v1/models`:
`capabilities.reasoning = true` + `capabilities.reasoning_levels = [...]`
(trên entry `smart/<alias>`; foreign entries byte-identical). Khi giao
biến mất (metadata refresh, target đổi) hai key này bị **xóa** khỏi output
— kể cả khi entry đầu vào đã mang chúng từ lần intercept trước; các
capability khác của entry giữ nguyên. Client phải đọc lại thay vì cache
cũ.

**Khai báo Thinking trên target model**: mọi target enabled của mọi
alias (mọi mode) được đảm bảo khai `Thinking` trên `/v1/models` — nếu
discovery chưa công bố, plugin khai levels thật đã verify (spec/runtime),
hoặc fallback 7 mức `DynamicAllowed` như khai báo tương thích host. Đây
là countermeasure bắt buộc: host v8.1.4 strip `reasoning_effort` của
model không khai Thinking trên đường nested execute — nếu thiếu, effort
auto/fixed sẽ bị strip âm thầm trước khi tới upstream. Khai báo này
KHÔNG phải bằng chứng model hỗ trợ mức cụ thể; bằng chứng hỗ trợ chỉ đến
từ metadata thật như mô tả ở trên.

Phân biệt hai trường hợp target chưa có metadata thật:

- **Unknown** (chưa xác minh được hỗ trợ hay không): vẫn khai fallback
  7 mức `DynamicAllowed` — đường routed cần khai báo này để host không
  strip effort khi request đi qua alias.
- **Confirmed unsupported** (target xác nhận không hỗ trợ chọn mức):
  KHÔNG khai fallback 7 mức.

Giới hạn: host không tách được request đi đường direct (model thật gọi
trực tiếp) với đường routed (qua alias), nên khai báo này áp cho cả
hai. Request direct tới model thật không đổi payload — chỉ có khai báo
`Thinking` trên `/v1/models` là khác biệt quan sát được.

## Management API (`/v0/management/plugins/provider-hub`, Bearer secret-key)

| Method | Path | Body | Kết quả |
|---|---|---|---|
| GET | `/routing` | — | `{enabled, virtual_models:[…targets+live state+reasoning], recent, stream_reads}` |
| PUT | `/routing` | `{enabled}` | toggle toàn section |
| POST | `/routing/aliases` | `{alias, display_name?, enabled?, targets[], reasoning_mode?, fixed_effort?}` | 201 · 409 `alias_exists` · 400 `invalid_target`/`invalid_fixed_effort` |
| PUT | `/routing/aliases` | `{alias, display_name?, enabled?, targets?, reasoning_mode?, fixed_effort?}` | partial; targets present = replace toàn bộ |
| DELETE | `/routing/aliases` | `{alias}` hoặc `?alias=` | 200 · 404 `alias_not_found` |
| POST | `/routing/aliases/preview` | như PUT; thêm `?alias=` để preview dạng update | dry-run, không persist: `{valid, errors[], warnings[], reasoning{mode,state,levels,reason,targets[]}, fixed_effort_valid?}` |

Mỗi alias trong GET `/routing` có thêm `reasoning_mode` (effective:
`auto`/`fixed`/`legacy`), `reasoning_mode_configured` (raw), `fixed_effort`,
`reasoning{state,levels,reason,targets[]}` và `reasoning_warnings`; mỗi
target có `reasoning_state` (`ok`/`missing_data`/`unsupported`),
`reasoning_levels`, `reasoning_levels_source`. Preview dùng cùng engine
intersection với catalog/runtime — dùng nó để xem ngay mức nào mất vì
target nào trước khi lưu.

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

## Quay lại cấu hình trước (rollback)

Không có migration dữ liệu: `reasoning_mode`/`fixed_effort` là field mới,
cấu hình cũ không đổi ngữ nghĩa (alias có override → legacy effective,
hành vi y hệt trước). Để quay lại hoàn toàn hành vi cũ trên alias không
có override: xóa `reasoning_mode`/`fixed_effort` khỏi config/overlay và
thêm `reasoning` override cho target nếu muốn force mức (hoặc để alias
ở auto — client tự chọn mức trong giao). Plugin cũ (< version có
intersection) đọc config có field lạ sẽ lỗi validate — xóa 2 field đó
trước khi downgrade `.so`.

**Thay đổi tương thích có chủ đích** so với bản đầu của tính năng:
- Auto + `missing_data`: bản đầu passthrough mù (effort client gửi đi
  nguyên văn). Bản hiện tại trả **400 `invalid_reasoning_effort`** khi
  client gửi effort trong khi metadata chưa xác minh; client bỏ trống
  vẫn chạy mặc định upstream như cũ. Client đã gửi effort trong giai
  đoạn metadata chưa sẵn sàng sẽ thấy lỗi mới — retry sau khi discovery
  hoàn tất hoặc bỏ trường effort.
- Fixed ở state khác `ok` (gồm `missing_data`): trước đây request có thể
  đi qua, nay chặn **409 `fixed_effort_invalid`** trước upstream kể cả
  client bỏ trống; giá trị cấu hình đã lưu được giữ để admin sửa, không
  tự xóa. Alias fixed khai `enabled: false` (bản nháp) vẫn lưu được để
  soạn trước.
- Save fixed ở mọi state khác `ok` hoặc mức ngoài giao → 400
  `invalid_fixed_effort`; ngoại lệ duy nhất là bản nháp disabled.

## Giới hạn đã biết

- Chuyển alias từ auto/fixed về legacy (unset mode) không dọn các key
  `capabilities.reasoning`/`reasoning_levels` đã inject trước đó: legacy
  không "sở hữu" hai key này nên eviction không áp dụng. Trên thực tế
  host build response `/v1/models` mới mỗi lần nên entry chỉ mang key cũ
  khi client/cache tái sử dụng body đã intercept — rủi ro lý thuyết.
- Adapter commandcode snap effort về mức gần nhất được model quảng bá
  (`ccMappedReasoningEffort`, mirror hành vi reference CLI). Với auto/fixed
  mức đã validate thuộc intersection nên đi thẳng verbatim; với auto +
  `missing_data` client gửi effort đã bị chặn 400 trước adapter, còn
  legacy override vẫn qua snap ở ranh giới adapter — "passthrough nguyên
  văn" vì thế chỉ đảm bảo tới adapter.
- Preview và save dùng chung một resolver phía UI: lựa chọn mode unset
  (create lẫn edit) gửi `""` — backend derive legacy/auto từ override
  rows, nên edit một alias legacy rồi lưu **không** chuyển nó sang auto:
  override per-target vẫn sống (PROMPT §4; alias stored-fixed không đi
  đường này vì form khởi tạo select là `fixed`). API thô vẫn giữ
  semantics riêng: preview coi `reasoning_mode` rỗng là "giữ giá trị đã
  lưu", còn PUT coi pointer-to-"" là clear explicit — client gọi API
  trực tiếp cần tự phân biệt hai trường hợp này.
- Envelope lỗi host không forward `Retry-After` → cooldown floor 30s; lấy
  `next_retry_after` từ `host.auth.list` khi có.
- `reasoning_effort` trên target **native** (không openai-compat) chưa verify.
- Alias target là provider-hub model khác → nested re-entry executor (OK,
  đã test); alias → alias bị cấm ở validation.
- Deferred: `auth_id` pinning, per-target `exit_protocol`, bodies non-openai,
  `reset_cooldown` admin endpoint, persistent history.

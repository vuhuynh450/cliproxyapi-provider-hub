# OLLAMA_QUOTA_DEBUG — root cause "Không có dữ liệu hạn mức"

Ngày: 2026-10-21 · Build bị ảnh hưởng: v0.1.5 (và mọi v0.1.x có quota tab).

## Tóm tắt

Fetch quota **không hỏng**. `/api/balance` trả 200 với dữ liệu thật; lỗi
nằm ở **normalization gap giữa response thật và parser phía UI**: UI
render theo key phẳng (`session_remaining_pct`, `weekly_remaining_pct`,
`balance_amount`) trong khi upstream trả document lồng nhau
(`included.session.remaining_percent`, `purchased.balance_usd`).
Không field nào match → `drawn=false` → fallback `quota.noKeys`
("Không có dữ liệu hạn mức."). Đây là UI parse bug, không phải lỗi mạng,
auth hay credential.

## Evidence — reproduction end-to-end (POC host :18317, cùng code v0.1.5)

1. Key thật (file local, đã mask) — gọi trực tiếp:

```
GET https://ollama.com/api/balance  → 200, ~0.4s
{"included":{"session":{"remaining_percent":100,"resets_at":"2026-10-21T07:00:00Z"},
             "weekly":{"remaining_percent":100,"resets_at":"2026-10-26T00:00:00Z"}},
 "purchased":{"balance_usd":0}}
```

2. Tạo instance probe trên POC (adapter `ollamacloud`, base
`https://ollama.com`, key thật) → `POST /instances` → **201**; view trả:

```
quota: {"d80a***A": {"balance": {<đúng nested doc như trên>}}}
```

→ Backend fetch + cache + masking hoạt động đúng; `BalanceInvalidator`/
`POST /instances/quota` cũng đúng. Probe đã xóa (`DELETE` → 200).

3. UI (`internal/management/assets/app.js` `renderBalance` ~L2387):

```js
["session_remaining_pct","weekly_remaining_pct"].forEach(...)  // flat keys
// generic loop chỉ nhận scalar top-level — 'included'/'purchased' là object → skip
if (!drawn) → t("quota.noKeys")  // "Không có dữ liệu hạn mức."
```

Top-level của balance thật = `{"included":{…}, "purchased":{…}}` — cả
hai là object → vòng scalar bỏ qua → `drawn` vẫn false.

## Secondary defect cùng phát hiện

- Thanh progress hiện tô `remaining_percent` như "đã dùng" (width =
  remaining) — ngược semantics spec; và `v>1 ? v : v*100` giả định input
  0–1 — sửa trong normalized DTO (remaining giữ nguyên, UI tự tính used =
  100 − remaining).

## Câu trả lời cho checklist Phase 1

| # | Câu hỏi | Trả lời |
|---|---|---|
| 1 | `quota.fetch` hoạt động qua gì? | Host RPC → `Service.FetchQuota` → resolve credential → `Balancer.Balance` → `quotaMetrics` flatten → `[]QuotaMetric` (đúng, không hỏng) |
| 2 | Host gọi thế nào? | Qua `quota_provider` capability khi CPAMC Quota Management fetch credential của plugin |
| 3 | Mgmt API refresh quota? | `POST /instances/quota?id=` (v0.1.5) — invalidate balance cache → view mới |
| 4 | Nút "Làm mới hạn mức" gọi gì? | Đúng endpoint trên; 404 → fallback `GET /instances` |
| 5 | Endpoint trả dữ liệu thật? | **Có** — `quota.<masked>.balance` = raw doc thật |
| 6 | UI đọc sai JSON? | **Đúng — root cause.** Expect flat keys, upstream trả nested |
| 7 | Credential mapping đúng? | Đúng (masked key `d80a***A` trùng key đã test) |
| 8 | Fetch OK nhưng snapshot rỗng? | **Đúng — chính trường hợp này** |
| 9 | Race refresh/reload? | Không (có draft/busy guards từ v2.1) |
| 10 | Lỗi bị nuốt? | Error path render đúng (`qerror`); case này không có error — là parse-miss → `noKeys` |

## Upstream schema đã xác minh (live + docs chính thức)

Nguồn: docs.ollama.com (`/api/balance`, `/api/cloud-usage`), PR
ollama/ollama#18829, live probe 2026-10-21.

### `GET https://ollama.com/api/balance` — Bearer, không query param

`included` là `oneOf`:

- **Legacy plan** (account hiện tại):
  `{"session":{"remaining_percent":N,"resets_at":RFC3339},
    "weekly":{"remaining_percent":N,"resets_at":RFC3339}}`
- **Credits plan**:
  `{"balance_usd":N,"allowance_usd":N,"period":{"from":RFC3339,"until":RFC3339}}`

`purchased`: `{"balance_usd":N}` (credits chưa expire; **0 là giá trị thật**).

- `remaining_percent` = **còn lại** (0–100, có thể float) — KHÔNG phải used.
- Rate limit: 10 req/phút/**user**, share qua mọi key+device; 429 kèm
  `Retry-After` (giây). Errors: 400/401/403/429/503.
- Teams share chung balances; fields mới có thể xuất hiện bất cứ lúc nào
  (proxy pass-through) → parser phải tolerant.

### `GET https://ollama.com/api/usage` — Bearer

Params: `range=24h|7d|30d` (default 7d; 24h→hourly buckets), `group_by=model`
(duy nhất documented), `scope=self|team` (team cần admin).
Response: `{range,scope,granularity,from,until,totals,buckets[]}`.
`totals`/`bucket`/`group` = `request_count` + optional `usage_usd`,
`input_tokens`, `cached_input_tokens`, `output_tokens` — **legacy plans
chỉ có request_count** (token/cost fields omitted). `group_by=model` →
`totals.groups[]` tối đa 10, rank theo usage_usd (hoặc request_count nếu
legacy) + `remainder` ngoài top-10. Live verify:

```
GET /api/usage?range=7d&group_by=model → 200
totals: {"request_count":115,"groups":[{"model":"deepseek-v4.1-flash","request_count":94},
  {"model":"beam","request_count":18},{"model":"deepseek-v4.1-flash:1017","request_count":3}]}
```

`?granularity=`, `?days=` → 400 "unsupported or repeated parameter".
Scope = **account**, không có per-API-key scope (docs: coming soon) →
nhiều keys cùng account trả cùng usage doc — KHÔNG cộng dồn.
Rate limit giống balance: 10/phút/user, `Retry-After`.

## Phương án sửa (đã chọn)

- Backend normalize ở adapter (không đẩy parse cho UI):
  `BalanceNormalizer.NormalizeBalance(raw) → normalized` đưa vào
  `QuotaEntry` cạnh `balance` raw (backward-compat); `UsageReporter`
  optional interface thêm `usage`/`usage_error` vào cùng entry; cache
  usage chung TTL 1 phút + `InvalidateBalance` xóa cả hai.
- UI render theo `normalized` (percent windows → used bar, reset
  countdown từ `resets_at`; credits → used/allowance; purchased → $) +
  `usage` (totals + per-model groups + daily buckets). Raw `balance` giữ
  lại cho diagnostics.
- 429/`Retry-After` tôn trọng trong adapter error-cache.
- Không hardcode bất kỳ giá trị nào; absent field → không render, không
  suy diễn 0; `balance_usd: 0` hiển thị `$0.00` đúng nghĩa.

## Addendum 2026-10-21 — weekly window & countdown (v0.1.7)

- **Countdown bug**: `Math.round(m/1440)` làm 4d20h → "~5 ngày"; fixed bằng
  floor + compound units + `served_at` (server clock) thay client clock.
- **Weekly window semantics**: upstream chỉ document `resets_at` = "next
  reset". Anchor Monday 00:00 UTC suy ra từ: docs example
  `"resets_at":"2026-10-05T00:00:00Z"` (Monday), live value
  `2026-10-26T00:00:00Z` (Monday), payload công khai `2026-06-01`
  (Monday), HA community "Monday 00:00 UTC". Confidence medium-high,
  undocumented → window đánh dấu `assumed_start`/`approximate`.
- **`beam` = model thật** (Reflection Beam, ollama.com/blog/reflection-beam)
  — không phải nhãn tool usage. Live: 18 reqs in-window + :1017 3 = 21.
  Dashboard Ollama hiển thị "3" cho :1017 = phần in-window đúng của model
  đó; không ép khớp tổng khi không chứng minh được beam bị loại khỏi
  quota-week của dashboard.
- Session window length **undocumented** (5h theo nhiều nguồn bên thứ ba,
  1 counter-report 6h — không derive gì từ nó).

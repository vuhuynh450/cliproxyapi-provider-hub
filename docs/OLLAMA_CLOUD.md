# Ollama Cloud (`adapter: ollamacloud`)

Provider tham chiếu của provider-hub. Adapter `ollamacloud` đi qua
`https://ollama.com` với OpenAI-compat endpoint cho chat và native
`/api/*` endpoints cho discovery/enrich/quota.

> Nguồn contract: `research/RESEARCH-OLLAMA.md` (verify 2026-10-20).
> Các claim chưa có bằng chứng trong code/docs được đánh dấu `[chưa verify]`.

## 1. Lấy API key

1. Đăng nhập `https://ollama.com` → tạo key tại
   **`https://ollama.com/settings/keys`** [docs].
2. Key không hết hạn; revoke trong cùng trang settings [docs].
3. Plugin gửi `Authorization: Bearer <key>` cho **mọi** upstream call —
   `x-api-key` đơn độc không được cloud chấp nhận [docs].
4. Mỗi entry trong `keys[]` mint **một** credential (`auth file`) riêng →
   host conductor round-robin + failover giữa các key. Nhiều key = HA.

## 2. Instance config

```yaml
plugins:
  enabled: true
  dir: "plugins"
  configs:
    provider-hub:
      enabled: true
      priority: 10
      instances:
        ollama-cloud:                  # ← instance id = prefix model public
          adapter: ollamacloud
          # base-url: https://ollama.com      # default — không cần khai
          keys:
            - "ollama-key-1"           # plaintext; file minted chứa key ở 0600
            - "ollama-key-2"           # nhiều key → nhiều credential, RR
          # models: ["gemma4:31b"]     # include-list (tùy chọn)
          # exclude: ["clef:27b"]      # loại khỏi publish (tùy chọn)
          refresh-interval: "5m"       # chu kỳ discovery (clamp 30s–1h)
          # allow-private-upstream: false    # chỉ bật cho dev/on-prem http+private IP
          # disabled: false            # true = rút credential/models, giữ config
```

| Field | Bắt buộc | Ý nghĩa |
|---|---|---|
| `adapter` | ✅ | `ollamacloud` (canonical). Alias hợp lệ khác: `openai-compat`, `openai-chat` (legacy), rỗng → `openai-compat`. |
| `base-url` | — | Default `https://ollama.com` (duy nhất adapter có default). Thiếu scheme → prepend `http://`; query/fragment/userinfo bị reject. |
| `keys` | ✅* | Danh sách key upstream; rỗng → instance không phục vụ được (issue trong `/status`). |
| `models` | — | **Include-list**: publish = `discovery ∩ models`; rỗng → publish toàn bộ catalog discovery. Đồng thời là danh sách bootstrap trước khi discovery đầu tiên hoàn tất. |
| `exclude` | — | Loại model khỏi published set (áp sau discovery và config fallback). |
| `refresh-interval` | — | `"30s"`, `"5m"`, hoặc số giây. Default `5m`, clamp `[30s, 1h]` — giá trị ngoài khoảng bị clamp + ghi issue. |
| `allow-private-upstream` | — | `false` mặc định: `base-url` phải là **https + public IP**. `true` cho phép http/private/loopback (chỉ cho dev — SSRF guard tắt cho instance này). |
| `disabled` | — | `true`: rút toàn bộ credential + models của instance mà không xóa config (tương đương `POST /instances/disable?id=`). |

## 3. Model naming

- Public model id: **`<instance-id>/<upstream-name>`** — vd
  `ollama-cloud/gemma4:31b`.
- Upstream name = `name` trả về từ `/api/tags` (vd `gemma4:31b`,
  `gpt-oss:120b`) — **KHÔNG** thêm suffix `-cloud`/`:cloud` (đó là quy ước
  của local Ollama server proxying, không dùng khi gọi trực tiếp
  ollama.com) [docs].
- Credential `models[]` trong auth file được merge vào danh sách publish
  của instance (runtime-drop credential có thể widen models).

## 4. Discovery & enrich

| Bước | Endpoint | Chi tiết |
|---|---|---|
| List | `GET /api/tags` | Mỗi `refresh-interval`; lọc `capabilities` chứa `completion` (model chỉ có `decision`/`vision` — vd `clef` — không publish vì không chat được). |
| Enrich | `POST /api/show {"model":...}` | Best-effort: lấy `model_info.<arch>.context_length` → `ContextLength`, `thinking.values` → levels, merge `capabilities`. Cache theo `(name, digest)`; tối đa **12 call/lần discovery pass** và **256 call** suốt đời adapter. Lỗi enrich chỉ mất metadata, không mất model. |
| Push | re-save auth file | Khi published set đổi → plugin re-save credential với `catalog_rev` mới → host re-run `model.for_auth` → `/v1/models` cập nhật (T10: ~30s với refresh tối thiểu). |

- Published set = `discovery ∩ models (nếu khai) − exclude`; trước fetch
  đầu tiên → fallback `models` trong config.
- Force refresh: `POST /v0/management/plugins/provider-hub/instances/refresh?id=ollama-cloud`.
- Trạng thái discovery (`fetched_at`, `stale`, `error`, `discovered_count`,
  `context_lengths`) trong `GET .../status` → `instances[].catalog`.
- Lỗi discovery giữ **last-known-good** (snapshot stale), không retract
  models đang chạy.

## 5. Chat (`POST <base-url>/v1/chat/completions`)

- `model` trong payload được rewrite: `<instance>/<name>` → upstream name
  khi gửi lên; ngược lại public id khi trả về (cả response body lẫn mọi
  stream chunk).
- **Field bị strip + warn** (cloud reject/ignore [docs]):
  `tool_choice`, `n`, `logit_bias`, `user`, `logprobs`, `top_logprobs`.
  Warning đi qua `host.log` — request không fail.
- **`tools` pass-through** — function tools đi nguyên xi lên upstream
  (verify integration T11b trên mock; response shape `tool_calls` của /v1
  trên cloud thật `[chưa verify]` — RESEARCH-OLLAMA §13.3).
- **`role:"tool"`** messages pass-through (T11c).
- **Image input**: chỉ base64 data URI. Remote `http(s)://` image URL →
  warn "unsupported on ollamacloud" nhưng vẫn forward (upstream sẽ lỗi)
  [docs].
- `reasoning_effort` / `reasoning.effort` pass-through; thinking levels
  khả dụng publish qua `ModelInfo.Thinking.Levels` (từ `/api/show`).

## 6. Streaming

- SSE `/v1/chat/completions`: plugin pump `data:` frames, rewrite
  `model` mỗi chunk thành public id.
- `stream_options.include_usage: true` được **inject tự động** nếu
  request không có → client luôn nhận usage chunk cuối (cloud hỗ trợ
  [docs]; nếu client tự gửi `stream_options` thì giữ nguyên, chỉ thêm
  `include_usage` khi thiếu).
- Upstream `{"error": ...}` giữa stream → forward verbatim như data frame
  cuối + đóng stream **với error** (không `[DONE]` giả) — T13b.
- Client disconnect → host cancel → upstream stream đóng ≤ ~5s (T14b).

## 7. Quota (`/api/balance`) & Usage (`/api/usage`)

- Adapter implement `Balancer`: `GET /api/balance` per key, **cache 60s**
  (endpoint giới hạn 10 req/min/user [docs]); 429 kèm `Retry-After`
  (giây) → error-cache TTL nới theo header (cap 5m).
- Response `/api/balance` có **hai shape** (`included` là oneOf — verify
  live + docs.ollama.com 2026-10-21):
  - Legacy plan: `included.{session,weekly}.{remaining_percent,resets_at}`
    (`remaining_percent` = **còn lại**, 0–100 float).
  - Credits plan: `included.{balance_usd,allowance_usd,period{from,until}}`.
  `purchased.balance_usd` luôn có thể có (0 là giá trị thật).
- `BalanceNormalizer` (optional iface) map raw → `NormalizedBalance`
  (`session/weekly{remaining_percent,used_percent,resets_at}`,
  `credits{allowance_usd,balance_usd,used_usd,period_*}`,
  `purchased{balance_usd}`); absent → không serialize (không fabricate 0).
- `UsageReporter` (optional iface): `GET /api/usage?range=7d&group_by=model`
  per key — scope **account** (không có per-key); `totals.request_count`
  + `groups[]{model,request_count,usage_usd?}` (≤10, legacy chỉ có
  request_count — token/usd omitted) + `buckets[]` ngày. Cache chung TTL
  với balance; `InvalidateBalance` xóa cả hai.
- Surface 1: `GET .../instances`/`/status` → `instances[].quota` —
  `{ "<masked-key>": {"balance": <raw>, "normalized": {...}, "usage": {...},
  "error"|"usage_error": "..."} }`; `POST /instances/quota?id=` =
  force-refresh (invalidate → view mới).
- Surface 2: `quota.fetch` (capability `quota_provider`) → host
  `/v0/management/quota/fetch` → flatten document thành metrics:
  `included_balance_usd`, `included_allowance_usd`, `purchased_balance_usd`,
  … (`*_usd` → `format:currency` USD). `quota.reset` → 501 `not_supported`.
- Root cause + verify đầy đủ của lỗi "Không có dữ liệu hạn mức"
  (nested-vs-flat parser gap): `docs/OLLAMA_QUOTA_DEBUG.md`.

## 8. Error mapping

Upstream non-2xx → envelope `{http_status, code, message, retryable}`:

| Upstream | code | retryable |
|---|---|---|
| 400 | `invalid_request` | — |
| 401/403 | `invalid_api_key` | — (conductor đánh dấu credential fail) |
| 404 | `model_not_found` | — |
| 429 | `quota_exceeded` | ✅ host retry key khác (T5) |
| 408/502/503/504, transport error | `upstream_unavailable` | ✅ |
| 5xx khác | `upstream_error` | ✅ |

- Body `{"error": msg}` của upstream trích vào message (tối đa 4KB); key
  không bao giờ lộ.
- `Retry-After` header → append vào message text (`(retry-after: Ns)`);
  envelope không có trường structural cho nó — cooldown host vẫn áp theo
  status [code + POC §3].

## 9. Rate limits

- Công bố chính thức [docs]: `/api/balance` và `/api/usage` =
  10 req/min/user (share giữa các key của cùng user).
- Inference endpoints: không có limit công bố — phụ thuộc plan/credits
  `[chưa verify]`. Plugin ứng xử: 429 → `quota_exceeded` retryable →
  conductor cooldown per-(auth,model) + failover key khác (T5 verify).
- Adapter tự giới hạn `/api/show` (12/pass, 256 lifetime) để catalog lớn
  không hammer upstream.

## 10. Ngoài phạm vi adapter này

- Native `/api/chat` (NDJSON stream) — plugin chỉ nói SSE OpenAI-compat.
- `/v1/responses`, `/v1/messages`, `/v1/embeddings`, `/api/web_search`,
  `/api/web_fetch`, `/api/systemone` — không qua adapter; client route
  tương đương của host chưa được test end-to-end qua plugin (T13c SKIP).
- Model management (`/api/pull|push|create|delete`) — local-only [docs].

[docs]: xem `research/RESEARCH-OLLAMA.md` cho trạng thái từng claim.

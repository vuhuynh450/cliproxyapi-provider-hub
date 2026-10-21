# Task 2.2-backend report — normalized quota + usage stats (Ollama Cloud)

Status: **DONE** · Date: 2026-10-21

## Commits

| Hash | Unit |
|---|---|
| `e053b0b` | providers: normalized balance DTO + account usage reporter (ollamacloud) |
| `b400283` | catalog: QuotaEntry normalized+usage enrichment |
| `bdf409a` | poc mocks: real nested /api/balance shape + /api/usage endpoint (+ OLLAMA_QUOTA_DEBUG.md) |

## What changed

### `internal/providers/providers.go`
- `NormalizedBalance`/`QuotaWindow`/`CreditsQuota`/`MoneyQuota`/`UsageStats`/`UsageModelStat`/`UsageBucket` — the UI-facing DTOs per brief §1, verbatim (optional fields absent, not zero).
- `BalanceNormalizer` + `UsageReporter` optional adapter interfaces.

### `internal/providers/ollamacloud.go`
- `NormalizeBalance`: tolerant parse of both verified `included` shapes — legacy `{session,weekly:{remaining_percent,resets_at}}` and credits `{balance_usd,allowance_usd,period}` — plus `purchased.balance_usd`. Remaining clamped 0..100 verbatim; `used_percent = 100−remaining` clamped + rounded 1dp; `used_usd = allowance−balance` rounded to cents. Pointer fields detect presence (`balance_usd: 0` renders). Invalid input → nil.
- `Usage` (UsageReporter): `GET /api/usage?range=7d&group_by=model`, same timeout/headers as balance, per-`BaseURL+\x00+key` cache with shared `balanceTTL` (1m).
- Shared `auxCached`/`auxGet`/`entryFresh` machinery for both fetchers; per-entry `ttl` override: on HTTP 429, `Retry-After` seconds extend the cached error TTL (cap 5m, `retryAfterTTL`). `InvalidateBalance` clears BOTH caches.
- Errors carry status codes (`/api/usage: status %d`).

### `internal/core/catalog/dynamic.go`
- `QuotaEntry` + `Normalized`, `Usage`, `UsageError` (Balance/Error kept).
- `InstanceQuota`: Balance → optional NormalizeBalance → optional Usage+`parseUsageStats` (totals→request_count/usage_usd/tokens as pointers, `totals.groups`→Groups model+request_count+usage_usd, buckets→from+request_count). Usage failure → `UsageError` only, never `Error`.
- `internal/core/manage.go`: **unchanged** — the view serializes `QuotaEntry` as-is. `internal/core/quota.go`: **unchanged** (host RPC path).

### `poc/mocks/main.go`
- `/api/balance` now emits the real verified nested shape (legacy windows, per-key `remaining_percent` from key's last digit, `purchased.balance_usd:0`); removed invented `key_balance_usd`/`key` fields.
- New `/api/usage`: honors `range` (24h→hour/4h buckets, 7d/30d→day buckets), `group_by=model` → deterministic groups m1=84/m5=31 of 115; unsupported params → 400 like upstream. Legacy-plan shape (no token/cost fields).

### `poc/tests/integration.sh`
- T11f: asserts `balance.included.session.remaining_percent` + `normalized.session.remaining_percent` + `usage.request_count`.
- T14f grep: `remaining_percent|purchased_balance_usd|summary` (real flattened metric keys).

## Verify

- `gofmt -w` clean; `go vet ./...` clean.
- `go test -race -count=1 ./internal/...` — **all packages ok**.
- `bash poc/run_poc.sh -so provider-hub-v0.1.5.so` — **pass=80 fail=0 skip=1** (T11f, T14f, S8 all PASS).

## Test coverage map (brief §5)

- legacy shape (session=100→used=0, weekly=25/25.5→used), credits shape (incl. used_usd), purchased=0 rendered, missing session/weekly/purchased/empty objects, invalid JSON→nil, clamps+rounding → `TestNormalizeBalance*` (providers/quota_test.go).
- 401/500/timeout → existing `TestBalanceFailureModes` (unchanged, still green); usage 500/nil-transport → `TestUsageFailureModes`.
- 429+Retry-After TTL extension (balance+usage) → `TestBalance429RetryAfterTTL`, `TestUsage429RetryAfterTTL`; header parse/cap → `TestRetryAfterTTLHeader`.
- multi-key same-account identical docs, no aggregation → `TestUsageAccountScopedNoAggregation` + `TestInstanceQuotaNormalizedAndUsage`.
- usage parse (groups/buckets, absent vs present token/cost fields, tolerant extras, garbage→nil) → `TestParseUsageStats`.
- usage error isolation → `TestInstanceQuotaUsageErrorKeepsBalance`.
- InvalidateBalance clears both caches → `TestInvalidateBalanceClearsBothCaches`.
- InstanceQuota view JSON contains normalized+usage → `TestInstanceQuotaNormalizedAndUsage` (marshalled entry keys).

## Concerns

- Uncommitted WIP exists under `internal/management/assets/app.{js,css}` (frontend session) — left untouched per scope.
- Mock `/api/usage` enforces strict param validation (400 on unknown params) mirroring upstream docs; if a test later needs `scope=team` support, extend `handleUsage`.

## Review fix pass

Review `.superpowers/sdd/ui-v2/review-22-backend.md` → APPROVE_WITH_NOTES (6 Minor).

**Fixed:**

- **#1** `resetOllamaCloud` now clears `a.usage` (`59186b7`) — prevents stale usage entries leaking between `-count=N` runs.

**Skipped (with justification):**

- **#2** per-key usage doubles upstream calls: spec-conformant — usage is account-scoped but keys may belong to different accounts; 1m cache + Retry-After honor + graceful `usage_error` already cover the 429 risk (document-only).
- **#3** strict-type drop on malformed doc: verified upstream schema always sends correct types; atomic per-entry drop is safe.
- **#4** `balance_usd:0`/`used_usd` omitempty artifacts: brief-specified tags; upstream always sends both fields.
- **#5** HTTP-date Retry-After: upstream documents seconds only; unparseable falls back to default TTL (safe direction).
- **#6** mock scope/throttle parity: POC fixture limitation only, no production impact.

Verify: gofmt clean, `go vet ./...` clean, `go test -race -count=1 ./internal/...` all ok.

# Task 2.3-backend report — weekly-window usage derivation + served_at

Status: DONE. All facts per `.superpowers/sdd/ui-v2/task-23-backend-brief.md`;
no semantics re-guessed.

## Implemented

### 1. `internal/providers/providers.go`

- `UsageBucket.Groups []UsageModelStat` — verbatim per-bucket model
  breakdown (`model`, `request_count`, optional `usage_usd`).
- `UsageWindow` (new): `{from, until, assumed_start, approximate,
  request_count, groups}` — derived quota-week view `[resets_at−7d,
  resets_at)`.
- `UsageStats.Weekly *UsageWindow` — absent unless a parseable
  `weekly.resets_at` accompanied the report.

### 2. `internal/core/catalog/dynamic.go`

- `usageDoc.Buckets[].groups` parsed; `parseUsageStats` maps them into
  `UsageBucket.Groups` (nameless models skipped, same as totals.groups).
- `deriveWeeklyWindow(stats, resetsAt)`:
  - `time.Parse(RFC3339)` failure or empty input → `nil` (no Monday
    guessing — only the upstream timestamp is truth).
  - `start = end − 168h`; bucket included when `from ∈ [start, end)`
    (upper bound added defensively — brief only mandated `from >= start`;
    with a 7d report range they are equivalent).
  - `RequestCount` = Σ included bucket `request_count` (honest total even
    when groups omit remainder models).
  - `Groups` = Σ per-model across included buckets, sorted
    count-desc/name-asc for deterministic output.
  - `Approximate` = true when `resets_at` is not exactly 00:00:00 UTC —
    the straddling day bucket's start falls outside the window and its
    in-window share cannot be split out (undercount).
- `InstanceQuota` wires it after `parseUsageStats`, anchoring on
  `entry.Normalized.Weekly.ResetsAt` (balance doc is the anchor source).

### 3. `internal/core/manage.go`

- `instanceViewWith` emits `served_at` (`time.Now().UTC().Format(RFC3339)`)
  per entry — server clock for UI reset countdowns.

### 4. `poc/mocks/main.go`

- `handleUsage` emits per-bucket `groups` when `group_by=model`; totals
  groups now derived from bucket groups (fixture internally consistent).
- 7d/30d fixture spans the week: daily buckets Oct 14/15/16/19/20 with
  counts 55/60/9/8/4 (total 136, was 115). With mock balance weekly
  `resets_at` 2026-10-27 → derived window [10-20, 10-27) contains the
  Oct-20 bucket (4 req: m1=1, m5=3). `totals.request_count` now computed
  from buckets (was hardcoded 115).

### 5. Tests

- `dynamic_test.go`: `balanceUpstream` usage fixture gained a third
  bucket inside the weekly window + per-bucket groups;
  `TestInstanceQuotaNormalizedAndUsage` asserts the derived window
  end-to-end (bounds, count 21, merged groups, wire keys
  `"weekly"`/`"assumed_start"`); `TestParseUsageStats` covers per-bucket
  group parsing (incl. nameless-skip, usage_usd); new
  `TestDeriveWeeklyWindow` covers Monday-00:00 reset (approximate=false,
  boundary-inclusive), mid-range Wednesday reset (earlier buckets drop),
  13:37 reset (approximate=true, straddler excluded), empty/invalid
  resets → nil, nil stats, unparseable bucket, remainder counting
  (totals > Σgroups), bucketless report → empty window.
- `manage_test.go`: `TestMgmtServedAt` — every view entry carries a
  parseable RFC3339 `served_at` within a minute of now.
- No test hardcodes live values (3/115); all expectations come from
  fixture numbers.

## Files changed

- `internal/providers/providers.go`
- `internal/core/catalog/dynamic.go`
- `internal/core/catalog/dynamic_test.go`
- `internal/core/manage.go`
- `internal/core/manage_test.go`
- `poc/mocks/main.go`
- (pre-existing dirty `internal/management/assets/app.{css,js}` left
  untouched — outside write set)

## Verify

- `gofmt -l` clean on `internal` + `poc`.
- `go vet ./internal/...` + `go vet .` (poc/mocks) clean.
- `go test -race -count=1 ./internal/...` — all packages pass.
- POC: `bash poc/run_poc.sh -so poc/plugin/provider-hub.so` (fresh .so
  built from this tree) → **pass=80 fail=0 skip=1**.

## Concerns

- Window start remains an ASSUMPTION (undocumented upstream): if Ollama
  ever uses non-7d or non-aligned weeks the derived numbers mislead —
  `assumed_start`/`approximate` flags are the contract for the UI to
  label this. Mitigated by anchoring strictly on upstream `resets_at`.
- A non-midnight reset loses the whole straddling day bucket
  (undercount, flagged `approximate`); splitting it would require
  sub-day granularity upstream does not guarantee.

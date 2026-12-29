# UI Reasoning (Smart Routing) — Browser Verification Results

Date: 2026-12-29 (updated after repo fixes; rounds 1–2 same day)
Scope: CLOSEOUT §4.4 — Smart Routing reasoning-mode UI (`/ui` → Routing tab).
Harness: `poc/tests/ui_reasoning_server.mjs` (mock backend, real
`index.html`+`app.css`+`app.js` composed exactly like `ui.go init()`)
+ `poc/tests/ui_reasoning.mjs` (Playwright/Chromium).

## Run

```sh
cd poc/tests
PLAYWRIGHT_DIR=/home/vuhuynh450/projects/webmisa node ui_reasoning.mjs
# or: PLAYWRIGHT_BROWSERS_PATH=~/.cache/ms-playwright node ui_reasoning.mjs
```

Exit code is non-zero when any check FAILs. Failure screenshots land in
`/tmp/opencode/ui-shots/`.

**Latest run: 33 PASS / 0 FAIL — exit code 0.** All cases run against the
unmodified repo UI (no serve-time patching).

## Mock backend

- `startServer(opts)` → `{ url, port, state, reset, setFlags, close }`,
  default port **18211** (odd), no external deps.
- Serves `/ui` as the composed single HTML page (css/js markers replaced
  with function replacements — `String.replace` with a string would
  corrupt `app.js` content containing `$&`).
- In-memory state for `/v0/management/plugins/provider-hub/` endpoints
  (auth, status, routing GET/PUT, models, aliases preview/save/delete)
  plus the host endpoint
  `/v8/management/routing/model-definitions/<channel>`.
- Preview computes the REAL level intersection in JS, mirroring
  `modelmeta.IntersectLevels`/`manage.go`; `?pdelay=1` alternates ~450 ms
  delays so stale responses can be exercised. POST/PUT/DELETE aliases
  mutate state so save→reload round-trips.
- Closeout-contract save gate (mirrors `manage.go`): an ENABLED alias in
  `fixed` mode saves only when reasoning `state=ok` AND `fixed_effort` is
  in the shared intersection — every other state (unsupported /
  missing_data / empty_intersection) rejects with `invalid_fixed_effort`.
  Disabled drafts are exempt. Preview mirrors it: `valid:false` +
  `errors[]` entry for enabled-fixed-invalid, `fixed_effort_valid:false`
  for unprovable efforts.
- Model fixtures: A=`low/high/max`, B=`low/medium/high/xhigh/max`,
  C=`low/medium/high`, D=missing metadata, E=unsupported (no levels).
  Seeded aliases: `auto-chain` (A+B+C, auto), `legacy-ovr` (legacy +
  per-target overrides), `missing-d` (A+D), `unsupported-e` (A+E).

## Results

| # | Check | Result | Evidence |
|---|-------|--------|----------|
| 0 | `aliasCard` renders on unpatched UI (BUG-1 regression) | PASS | `pageerror(filter)=false`, `rt-cards=4` |
| a | Auto card badge + shared chips | PASS | badges `Auto — shared levels`; chips `{low,high}` (A∩B∩C) |
| b | Preview after disabling target C | PASS | shared chips become `{low,high,max}` (A∩B) |
| c | Stale preview cannot repaint | PASS | out-of-order responses (`pdelay`); final chips `{high,low,max}`, preview seqs `[1,2*]` |
| d | Fixed mode preview + effort options | PASS | preview chips `{low,high,max}`; `#rFixedEffort` options exactly `[low,high,max]` |
| d2 | Fixed disabled on missing metadata | PASS | select disabled, first option `No shared level yet — fix the targets below.`, preview shows `missing metadata on 1 target(s)` + `?` chip |
| e | Legacy alias | PASS | badges `Legacy (no context gate)`/`Legacy`/`per-target overrides`; warning text rendered; partial chips `{high,low,max}` |
| e2 | Legacy-unset edit-save preserves overrides (B1 regression) | PASS (8/8) | see below |
| f | Save → reload persistence | PASS (9/9) | see below |
| g | Narrow viewport 375 px | PASS | `scrollWidth=375=innerWidth`, chips wrap to 2 rows |
| h | Missing/unsupported targets | PASS | `missing metadata on 1 target(s) — … model-d` badge + `?` chip; `unsupported — confirmed no effort-level support: model-e` badge |

### Case e2 detail — legacy-unset edit-save (oracle blocker B1, FIXED)

Regression for the bug where editing+saving a legacy-unset alias sent
the *effective* mode `"auto"`, silently converting the alias to
explicit-auto and killing its per-target overrides.

- `e2.form-prefill-unset` — edit form opens with mode select `""`
  (unset) and the stored override `reasoning:"high"` prefilled.
- `e2.warn-box-hidden-legacy` — `#rtReasonWarn` stays hidden: overrides
  are live under the resolved legacy mode, so no "inert override"
  warning is shown.
- `e2.put-reasoning-mode-empty` — PUT body carries
  `reasoning_mode:""` + `fixed_effort:""` (NOT `"auto"`).
- `e2.stored-mode-unset-override-kept` — mock state after save:
  `reasoning_mode===""` (derives legacy), `targets[0].reasoning==="high"`.
- `e2.reload-legacy-badge` — after reload the card still shows the
  `Legacy` badges incl. `per-target overrides`.
- `e2.reload-form-unset-and-overrides` — reopened form: mode still `""`,
  override selects `["high",""]`.
- `e2.reload-warn-box-hidden` — warn box still hidden post-reload.

### Case f detail (all PASS)

- `f.fixed-effort-settled` — after preview settles, `#rFixedEffort`
  holds `high` (helper re-picks if a late preview resets it — see note).
- `f.edit-saved-fixed-chip` — alias card shows fixed-effort chip `high`.
- `f.create-preview-shared` / `f.created-alias-levels` — new alias
  `uitest-save` (model-a@prov-a + model-b@prov-b) previews and stores
  `{low,high,max}` — **max IS shared** (B has `xhigh`+`max`).
- `f.reload-mode` / `f.reload-targets` / `f.reload-target-enabled` —
  mode `auto`, providers round-trip, disabled target stays disabled.
- **`f.reload-fixed` PASS** — reopening the edit form restores
  `reasoning_mode=fixed` AND `fixed_effort=high` (BUG-2 fix verified).
- `f.delete-alias` — DELETE removes the alias (0 cards remain).

## UI bugs — found earlier, FIXED in repo, now verified

### BUG-1 — `aliasCard` used `targets` before declaration (crash) — FIXED

Was: `var nEnabled = targets.filter(...)` at ~L5669 ran before
`var targets = …` at ~L5675 → `TypeError` → zero `.rt-card` rendered.
Now `var targets` is hoisted above first use (app.js ~L5669). Case 0
asserts the unpatched UI renders 4 cards with no `filter` pageerror.

### BUG-2 — stored `fixed_effort` lost on edit-form open — FIXED

Was: `openRouteForm` assigned `fe.value` while the select had zero
options (preview `state=loading`), so the stored effort was dropped and
the first `rtSyncFixedEffort` reset to `levels[0]`. Now the stored value
is parked in module var `rtFixedEffortPreferred` (app.js ~L6776) and
claimed by `rtSyncFixedEffort` when it repopulates options (~L6798,
set at ~L7131). Verified by `f.reload-fixed` (effort=`high` after
reload) plus the unchanged save path (`f.edit-saved-fixed-chip`).

### BUG-3 — legacy-unset edit-save converted alias to explicit auto — FIXED

Was: `rtReasonSaveMode` resolved an unset selection on EDIT to the
effective mode, so saving `legacy-ovr` (unset + per-target overrides)
sent `reasoning_mode:"auto"` — the backend stored explicit auto, the
overrides became inert, and the alias lost its legacy semantics
(oracle blocker B1, PROMPT §4 violation). Now `rtReasonSaveMode` returns
`{mode:"",fixed:""}` for unset on both create and edit (app.js ~L6656);
the save sends `reasoning_mode:""` and the backend clear-to-unset →
derives `legacy` from the override rows. Verified end-to-end by case e2
(wire body, stored spec, reload, badges, form prefill, warn box).

The serve-time `page.route("**/ui**")` patch workaround has been removed
from the suite — all cases exercise the real repo file.

## Harness notes / non-bugs

- `rtSyncFixedEffort` still rebuilds `#rFixedEffort` on every preview
  response and resets the value to `levels[0]` when the current pick is
  not in the new set — a `selectOption` immediately followed by submit
  can race a late preview. `settleFixedEffort` waits for the preview
  chips to settle, picks the effort, then polls until the value survives
  a settle window before submitting.
- Intersection math: A∩B = `{low,high,max}` (max is in both A and B);
  A∩B∩C = `{low,high}`.
- Selector scoping used throughout: alias-level chips under
  `.rt-card-main > .rt-cmeta`, preview shared chips under
  `#rtReasonPreview .rt-rprev-lvls` (per-target rows are siblings and do
  not leak).
- `node --check` passes on both `.mjs` files.

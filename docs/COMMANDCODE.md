# Command Code adapter (`commandcode`)

Provider Hub adapter for **Command Code** (`commandcode.ai`,
`api.commandcode.ai`). Behavior ported from the verified
`rashidrazak/opencode-cmd-provider` OpenCode plugin (MIT). Deep
integration notes: `docs/COMMANDCODE_INTEGRATION_RESEARCH.md`.

## Credential

API key `user_...` (Bearer). No OAuth/refresh — the browser "Đăng nhập"
flow is a key-delivery UX, not an OAuth grant.

- **Browser connect** (UI → Tài khoản → Đăng nhập): Hub spins a one-shot
  loopback listener `127.0.0.1:5959`(+10), opens
  `commandcode.ai/studio/auth/cli?callback=…&state=…`; the studio POSTs
  the key back; saved as an ad-hoc credential (`auth.Credential`,
  TrustAdHoc channel), models published via `model.for_auth`.
  Requires the browser to run on the **same host** as the plugin.
- **Manual**: paste the `user_...` key in the create form's API-key
  field (or instance `keys`) — always available, also on remote deploys.
- Disconnect removes only ad-hoc credentials owned by the instance;
  config-listed keys are never deleted.

## Transports

| | Endpoint | When |
|---|---|---|
| Provider API | `POST /provider/v1/messages` (claude-*) / `/provider/v1/chat/completions` | default |
| Legacy gateway | `POST /alpha/generate` | `plan:"go"` instance pin, or sticky flip after 403 `upgrade_required` |

- Legacy 403 = version-gate → fatal, never flips back.
- `pause_turn` finish → auto-continuation, max 5 (legacy re-POSTs the
  same body; Provider API appends the paused assistant turn).
- `x-command-code-version`/`x-cli-environment` headers are sent on the
  legacy transport only, pinned to `ccCompatVersion` (= catalog version,
  currently `1.86.3`) in `internal/providers/commandcode_catalog.go`.
  Regen: `scripts/cccatalog/refresh.sh`.
- `zdr: true` on the instance adds `x-cmd-zdr: 1` (Provider API only).

## Models

96 models embedded from `command-code@1.86.3` `models.md` (membership
authority) — public IDs `commandcode/<upstream-id>`. Capabilities
(reasoning efforts, image input, context length, cost) ship with the
catalog; account-level availability is enforced by upstream (plan gate),
not by hiding models.

## Quota (Balancer)

`whoami?limits=1` → `billing/subscriptions` + `billing/credits` +
`usage/summary` (orgId-scoped when an org is active). Maps to the shared
`NormalizedBalance` (`Session`/`Weekly`/`Credits`/`Purchased`) so the
existing quota tab renders it unchanged; force-refresh via the refresh
button (`BalanceInvalidator`). `inst.account.plan` comes from
`subscriptions` normalization.

## Instance config extras

`{"adapter":"commandcode", "plan":"go", "zdr":false, "base_url":…}` —
`plan:"go"` pins legacy transport (no probe round-trip); omit for
auto (Provider API with flip fallback).

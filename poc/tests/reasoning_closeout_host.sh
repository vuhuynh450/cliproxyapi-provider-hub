#!/usr/bin/env bash
# reasoning_closeout_host.sh — CLOSEOUT §4.3 host-level verification for
# smart-routing reasoning on an ISOLATED host + mock upstreams.
#
# Usage:
#   CLIPROXY_BIN=<host-binary> PROD_SO=<provider-hub.so> \
#       bash poc/tests/reasoning_closeout_host.sh [--keep-up]
#
# Inputs (both REQUIRED, checked before anything is touched):
#   CLIPROXY_BIN  host binary, default /tmp/opencode/cliproxy-8.0.35/cli-proxy-api
#   PROD_SO       production plugin .so, default
#                 /tmp/opencode/provider-hub-closeout.so — build it from a
#                 temp copy of the tree with /tmp/opencode/build-prod-so.sh
#                 (the default deliberately lives OUTSIDE any directory the
#                 script creates or removes).
#
# Isolation contract:
#   - own ports (host 18417, mocks 9913/9911 — override via HOST_PORT /
#     MOCKCC_PORT / MOCKGN_PORT); a busy port aborts BEFORE anything is
#     started or written (exit 3), never touching whatever listens there.
#   - a fresh per-run directory poc/runtime-closeout/run-<ts>-<pid>
#     (mode 700) holds config/auth/plugin copy/logs; pidfiles are per-run
#     so no signal can ever reach a process from another session. Earlier
#     run dirs are never deleted.
#   - cleanup kills only the child PIDs this very run started (tracked in
#     shell variables, not files) and waits for them. KEEP_UP=1 leaves the
#     stack running and prints the exact safe-stop command.
#
# Exit codes: 0 = all required cases passed; 1 = assertion failures or
# missing required cases; 2 = missing/invalid inputs; 3 = environment
# (busy port, mock build failure, host failed to start); 4 = staging
# failure (plugin copy).
set -uo pipefail

HERE="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
POC_ROOT="$(cd "$HERE/.." && pwd)"
RUNS_ROOT="$POC_ROOT/runtime-closeout"
HOST_PORT="${HOST_PORT:-18417}"
MOCKCC_PORT="${MOCKCC_PORT:-9913}"
MOCKGN_PORT="${MOCKGN_PORT:-9911}"
HOST="http://127.0.0.1:${HOST_PORT}"
MOCKCC="http://127.0.0.1:${MOCKCC_PORT}"
MOCKGN="http://127.0.0.1:${MOCKGN_PORT}"
HOST_BIN="${CLIPROXY_BIN:-/tmp/opencode/cliproxy-8.0.35/cli-proxy-api}"
PROD_SO="${PROD_SO:-/tmp/opencode/provider-hub-closeout.so}"
CLIENT_KEY="closeout-client-key"
MGMT_KEY="closeout-mgmt-key"
KEEP_UP="${KEEP_UP:-0}"
[ "${1:-}" = "--keep-up" ] && KEEP_UP=1

PASS=0; FAIL=0; SKIP=0
SEEN=""
ok()   { PASS=$((PASS+1)); SEEN="$SEEN ${1%% *}"; echo "PASS  $1"; }
bad()  { FAIL=$((FAIL+1)); SEEN="$SEEN ${1%% *}"; echo "FAIL  $1${2:+ — $2}"; }
skip() { SKIP=$((SKIP+1)); SEEN="$SEEN ${1%% *}"; echo "SKIP  $1${2:+ — $2}"; }
info() { echo "INFO  $1"; } # interpretation notes — never counted as PASS
say()  { echo "[closeout] $*"; }

# Child PIDs this run started — shell variables only, never re-read from
# files, so a stale pidfile from another session can never be signalled.
HOST_PID=""; MOCKCC_PID=""; MOCKGN_PID=""

cleanup() {
	[ -n "$HOST_PID$MOCKCC_PID$MOCKGN_PID" ] && say "cleanup: stopping this run's children"
	for pid in $HOST_PID $MOCKCC_PID $MOCKGN_PID; do
		[ -n "$pid" ] && kill "$pid" 2>/dev/null || true
	done
	for pid in $HOST_PID $MOCKCC_PID $MOCKGN_PID; do
		[ -n "$pid" ] && wait "$pid" 2>/dev/null || true
	done
}
# KEEP_UP arms no cleanup: the printed safe-stop command is the only way
# down, and it names only this run's own child pids.
if [ "$KEEP_UP" != 1 ]; then
	trap cleanup EXIT
fi

# ---- preflight: validate ALL inputs before touching anything ----------------
[ -x "$HOST_BIN" ] || { echo "input error: host binary missing/not executable: $HOST_BIN" >&2; exit 2; }
[ -f "$PROD_SO" ] || { echo "input error: production .so missing: $PROD_SO — build it first (see header)" >&2; exit 2; }
[ -r "$PROD_SO" ] || { echo "input error: production .so not readable: $PROD_SO" >&2; exit 2; }

port_busy() { # probe only — never connects data, never disturbs the listener
	(exec 3<>"/dev/tcp/127.0.0.1/$1") 2>/dev/null && { exec 3>&- 3<&-; return 0; } || return 1
}
for spec in "HOST_PORT:$HOST_PORT" "MOCKCC_PORT:$MOCKCC_PORT" "MOCKGN_PORT:$MOCKGN_PORT"; do
	p="${spec#*:}"
	if port_busy "$p"; then
		echo "environment error: port $p (${spec%%:*}) is already in use — refusing to start the test stack." >&2
		echo "  Override with ${spec%%:*}=<free-port> or free the port yourself; this script never touches existing services." >&2
		exit 3
	fi
done

# ---- build mocks ------------------------------------------------------------
export PATH="$HOME/.local/go/bin:$PATH"
if [ ! -x "$POC_ROOT/mocks/bin/mock-upstream" ]; then
	(cd "$POC_ROOT/mocks" && go build -o bin/mock-upstream .) || { echo "environment error: mock build failed" >&2; exit 3; }
fi

# ---- per-run directory (restricted), nothing pre-existing is removed --------
RT="$(mktemp -d "$RUNS_ROOT/run-$(date +%Y%m%d-%H%M%S)-$$.XXXXXX")" \
	|| { echo "environment error: cannot create run dir under $RUNS_ROOT" >&2; exit 3; }
chmod 700 "$RT"
mkdir -p "$RT/auth" "$RT/plugins"
cp -f "$PROD_SO" "$RT/plugins/provider-hub.so" \
	|| { echo "staging error: failed to copy $PROD_SO into the run dir" >&2; exit 4; }
[ -f "$RT/plugins/provider-hub.so" ] || { echo "staging error: plugin copy missing after cp" >&2; exit 4; }
say "run dir: $RT"

# ---- host config -------------------------------------------------------------
# Instances:
#   cc   — commandcode adapter, mock :9913 (embedded catalog drives metadata)
#   cc2  — commandcode mirror on the same mock, independent credential: H3
#          throttles cc-key-1 only so the chain falls back across instances.
#   gn   — openai-compat generic, mock :9911 (no capability surface at all)
# Aliases:
#   cc-auto      (auto)  A=glm-5.3-flash [low high max] (cc/key-1),
#                        B=minimax-m3.1-flash [low medium high xhigh max] (cc2/key-2)
#                        → intersection [low high max]
#   cc-fixed     (fixed) deepseek only, effort=high (valid)
#   cc-fixed-bad (fixed) Kimi-K2.7-Code only (confirmed unsupported): file
#                        config validation is syntactic, so this loads and
#                        must fail at RUNTIME with 409.
#   gn-legacy    legacy (mode unset + per-target override) onto gn/g1 — the
#                shim-causation probe: gn/g1 is an UNKNOWN target so the
#                shim must declare levels; without the declaration the
#                host's thinking pass would strip the stamped effort.
cat > "$RT/config.yaml" <<EOF
config-version: 8
server:
  host: "127.0.0.1"
  port: ${HOST_PORT}
management:
  allow-remote: false
  secret-key: "${MGMT_KEY}"
  disable-control-panel: true
access:
  api-keys:
    - "${CLIENT_KEY}"
oauth:
  auth-dir: "$RT/auth"
routing:
  strategy: "round-robin"
  session-affinity: false
observability:
  logs:
    debug: true
plugins:
  enabled: true
  dir: "$RT/plugins"
  configs:
    provider-hub:
      enabled: true
      priority: 10
      instances:
        cc:
          adapter: commandcode
          base-url: "http://127.0.0.1:${MOCKCC_PORT}"
          allow-private-upstream: true
          keys: ["cc-key-1"]
          refresh-interval: "30s"
        cc2:
          adapter: commandcode
          base-url: "http://127.0.0.1:${MOCKCC_PORT}"
          allow-private-upstream: true
          keys: ["cc-key-2"]
          refresh-interval: "30s"
        gn:
          adapter: openai-compat
          base-url: "http://127.0.0.1:${MOCKGN_PORT}"
          allow-private-upstream: true
          keys: ["gn-key-1"]
          refresh-interval: "30s"
      routing:
        enabled: true
        virtual-models:
          cc-auto:
            display-name: "CC Auto"
            reasoning-mode: "auto"
            targets:
              - {model: "cc/z-ai/glm-5.3-flash", enabled: true}
              - {model: "cc2/minimax/minimax-m3.1-flash", enabled: true}
          cc-fixed:
            display-name: "CC Fixed"
            reasoning-mode: "fixed"
            fixed-effort: "high"
            targets:
              - {model: "cc/deepseek/deepseek-v4.1-flash", enabled: true}
          cc-fixed-bad:
            display-name: "CC Fixed Bad"
            reasoning-mode: "fixed"
            fixed-effort: "high"
            targets:
              - {model: "cc/moonshotai/Kimi-K2.7-Code", enabled: true}
          gn-legacy:
            display-name: "GN Legacy"
            targets:
              - {model: "gn/g1", enabled: true, reasoning: "high"}
EOF

# ---- start mocks -------------------------------------------------------------
# The commandcode adapter's execution driver sends the bare catalog id
# upstream — the mock must allow every id the scenarios exercise.
"$POC_ROOT/mocks/bin/mock-upstream" -name mock-commandcode -port "$MOCKCC_PORT" \
	-keys cc-key-1,cc-key-2 -models "deepseek/deepseek-v4.1-flash,minimax/minimax-m3.1-flash,moonshotai/Kimi-K2.7-Code,z-ai/glm-5.3-flash" > "$RT/mockcc.log" 2>&1 &
MOCKCC_PID=$!
echo "$MOCKCC_PID" > "$RT/mockcc.pid"
"$POC_ROOT/mocks/bin/mock-upstream" -name mock-generic -port "$MOCKGN_PORT" \
	-keys gn-key-1 -models g1 > "$RT/mockgn.log" 2>&1 &
MOCKGN_PID=$!
echo "$MOCKGN_PID" > "$RT/mockgn.pid"
sleep 0.6
for u in "$MOCKCC" "$MOCKGN"; do
	curl -fsS --max-time 3 "$u/healthz" >/dev/null 2>&1 || { echo "environment error: mock $u failed to start" >&2; exit 3; }
done
say "mocks up (pids $MOCKCC_PID $MOCKGN_PID)"

# ---- start host --------------------------------------------------------------
"$HOST_BIN" -config "$RT/config.yaml" -local-model > "$RT/host.log" 2>&1 &
HOST_PID=$!
echo "$HOST_PID" > "$RT/host.pid"
up=0
for i in $(seq 1 150); do
	if curl -fsS -o /dev/null "http://127.0.0.1:${HOST_PORT}/healthz" 2>/dev/null; then up=1; break; fi
	kill -0 "$HOST_PID" 2>/dev/null || { echo "environment error: host died"; tail -20 "$RT/host.log"; exit 3; }
	sleep 0.2
done
[ "$up" = 1 ] || { echo "environment error: host not healthy"; tail -20 "$RT/host.log"; exit 3; }
say "host up (pid $HOST_PID): $("$HOST_BIN" -h 2>&1 | head -1)"

if [ "$KEEP_UP" = 1 ]; then
	say "KEEP_UP: the stack stays up after the run. Stop it safely with:"
	say "  kill $HOST_PID $MOCKCC_PID $MOCKGN_PID   # children of THIS run only"
fi

# ---- helpers ------------------------------------------------------------------
chat() { # chat <model> [extra-json] [content] → $CHAT_STATUS/$CHAT_BODY
	local model="$1" extra="${2:-}" content="${3:-hi}"
	local payload
	payload=$(jq -cn --arg m "$model" --arg e "$extra" --arg c "$content" \
		'{model:$m, messages:[{role:"user",content:$c}]} + (if $e=="" then {} else ($e|fromjson) end)')
	local out
	out=$(curl -sS -w $'\n%{http_code}' --max-time 30 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H "Content-Type: application/json" \
		-d "$payload" 2>/dev/null) || { CHAT_STATUS=000; CHAT_BODY="curl failed"; return; }
	CHAT_STATUS="${out##*$'\n'}"
	CHAT_BODY="${out%$'\n'*}"
}

mgmt() { # mgmt <method> <path> [body] → $MGMT_STATUS/$MGMT_BODY
	local method="$1" path="$2" body="${3:-}"
	local out
	if [ -n "$body" ]; then
		out=$(curl -sS -w $'\n%{http_code}' --max-time 15 -X "$method" "$HOST$path" \
			-H "Authorization: Bearer $MGMT_KEY" -H "Content-Type: application/json" -d "$body" 2>/dev/null)
	else
		out=$(curl -sS -w $'\n%{http_code}' --max-time 15 -X "$method" "$HOST$path" \
			-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
	fi
	MGMT_STATUS="${out##*$'\n'}"
	MGMT_BODY="${out%$'\n'*}"
}

mock_bodies() { # <mock-base> → newline-separated bodies of chat-ish calls
	curl -fsS --max-time 5 "$1/__debug/requests" 2>/dev/null \
		| jq -r '[.[] | select(.path|test("completions|generate|messages"))] | .[] | .body' 2>/dev/null
}

mock_count() { # <mock-base>
	curl -fsS --max-time 5 "$1/__debug/requests" 2>/dev/null \
		| jq '[.[] | select(.path|test("completions|generate|messages"))] | length' 2>/dev/null
}

# Wait for the plugin to publish routing aliases (discovery + catalog push).
say "waiting for alias publication"
models=""
for i in $(seq 1 60); do
	models=$(curl -fsS --max-time 5 "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" 2>/dev/null || echo '{}')
	if echo "$models" | jq -e '[.data[]|select(.id=="smart/cc-auto")]|length==1' >/dev/null 2>&1; then break; fi
	sleep 0.5
done

echo
echo "== H1: public metadata = intersection =="
if echo "$models" | jq -e '[.data[]|select(.id=="smart/cc-auto")]|length==1' >/dev/null 2>&1; then
	ok "H1a smart/cc-auto published"
else
	bad "H1a smart/cc-auto published" "$(echo "$models" | jq -c '[.data[].id]' 2>/dev/null | head -c 300)"
fi
LV=$(echo "$models" | jq -c '.data[]|select(.id=="smart/cc-auto")|.capabilities.reasoning_levels // empty' 2>/dev/null)
if [ "$LV" = '["low","high","max"]' ]; then
	ok "H1b reasoning_levels = [low high max]"
else
	bad "H1b reasoning_levels = [low high max]" "got: $LV"
fi

echo
echo "== H2: valid effort passes; invalid rejected before upstream =="
C0=$(mock_count "$MOCKCC")
chat "smart/cc-auto" '{"reasoning_effort":"high"}'
if [ "$CHAT_STATUS" = 200 ]; then ok "H2a valid effort → 200"; else bad "H2a valid effort → 200" "status=$CHAT_STATUS body=$(echo "$CHAT_BODY" | head -c 200)"; fi
sleep 0.3
B=$(mock_bodies "$MOCKCC" | tail -1)
EFF=$(echo "$B" | jq -r '.params.reasoning_effort // .reasoning_effort // empty' 2>/dev/null)
if [ "$EFF" = "high" ]; then
	ok "H2b upstream received reasoning_effort=high"
else
	bad "H2b upstream received reasoning_effort=high" "upstream body: $(echo "$B" | head -c 300)"
fi
C1=$(mock_count "$MOCKCC")
chat "smart/cc-auto" '{"reasoning_effort":"xhigh"}'
C2=$(mock_count "$MOCKCC")
if [ "$CHAT_STATUS" = 400 ] && [ "$C2" = "$C1" ]; then
	ok "H2c xhigh (not in intersection) → 400, 0 upstream"
else
	bad "H2c xhigh → 400, 0 upstream" "status=$CHAT_STATUS upstream before=$C1 after=$C2 body=$(echo "$CHAT_BODY" | head -c 200)"
fi
if echo "$CHAT_BODY" | grep -q "max"; then
	ok "H2d error message names valid levels"
else
	bad "H2d error message names valid levels" "$(echo "$CHAT_BODY" | head -c 200)"
fi

echo
echo "== H3: effort preserved across fallback =="
# Pin target-1's credential on 429 (cc-key-1 → glm via instance cc). The
# mock applies the debug throttle on the /alpha/generate auth path, so the
# chain MUST fall back to target-2 (minimax via instance cc2/cc-key-2).
# Both attempts are logged upstream: assert each carries the SAME effort.
curl -fsS --max-time 5 -X POST "$MOCKCC/__debug/reset" >/dev/null 2>&1
curl -fsS --max-time 5 -X POST "$MOCKCC/__debug/throttle" -H "Content-Type: application/json" \
	-d '{"key":"cc-key-1","status":429}' >/dev/null 2>&1
chat "smart/cc-auto" '{"reasoning_effort":"low"}'
sleep 0.3
NB=$(mock_count "$MOCKCC")
BODS=$(mock_bodies "$MOCKCC")
if [ "$CHAT_STATUS" = 200 ] && [ "${NB:-0}" -ge 2 ] 2>/dev/null; then
	ALLEFF=$(echo "$BODS" | jq -r '.params.reasoning_effort // .reasoning_effort // "MISSING"' 2>/dev/null | sort -u | tr '\n' ' ')
	T2MODEL=$(echo "$BODS" | jq -r '.params.model // empty' 2>/dev/null | grep -c "minimax" || true)
	if [ "$ALLEFF" = "low " ]; then
		ok "H3a effort=low preserved on every chain attempt ($NB upstream calls incl. fallback)"
	else
		bad "H3a effort=low preserved across fallback" "distinct efforts: '$ALLEFF' over $NB calls; bodies: $(echo "$BODS" | head -c 300)"
	fi
	if [ "${T2MODEL:-0}" -ge 1 ]; then
		ok "H3b fallback actually reached target-2 (minimax)"
	else
		bad "H3b fallback actually reached target-2" "upstream models: $(echo "$BODS" | jq -r '.params.model // empty' 2>/dev/null | tr '\n' ' ')"
	fi
elif [ "$CHAT_STATUS" = 200 ]; then
	bad "H3 fallback chain" "only $NB upstream call(s) — no fallback observed; bodies: $(echo "$BODS" | head -c 200)"
else
	bad "H3 fallback succeeds" "status=$CHAT_STATUS upstream_calls=$NB body=$(echo "$CHAT_BODY" | head -c 200)"
fi
# Unpin and clear the recorded log for later cases. The host pins
# credentials auth-wide after a 429 (separate layer from the plugin's
# per-target cooldown, exponential backoff >=30s). Cases after H3
# exercise cc-key-1 paths, so poll for the auth recovery signal: the
# alias reappears on /v1/models once every serving auth is available.
curl -fsS --max-time 5 -X POST "$MOCKCC/__debug/throttle" -H "Content-Type: application/json" \
	-d '{"key":"cc-key-1","status":0}' >/dev/null 2>&1
curl -fsS --max-time 5 -X POST "$MOCKCC/__debug/reset" >/dev/null 2>&1
say "waiting for host auth recovery after the H3 pin"
RECWAIT=0
for i in $(seq 1 90); do
	RECWAIT=$i
	M=$(curl -fsS --max-time 5 "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" 2>/dev/null || echo '{}')
	if echo "$M" | jq -e '[.data[]|select(.id=="smart/cc-auto")]|length==1' >/dev/null 2>&1; then break; fi
	sleep 1
done
say "auth recovery waited ${RECWAIT}s"
if [ "$RECWAIT" -ge 90 ]; then
	bad "H3c host auth recovered within 90s" "smart/cc-auto still missing from /v1/models — subsequent cases unreliable"
fi

echo
echo "== H4: does the host strip/mutate effort before the plugin? =="
# INTERPRETATION of evidence gathered in other cases — no unconditional
# pass is awarded here:
#   - H2b/H3/H5a: validated efforts arrive at upstream byte-identical on
#     the nested execute path.
#   - H2c/H5b: out-of-set efforts are rejected by the PLUGIN first, so
#     host behavior for invalid input is unobservable by design.
#   - Host source (ae3ee3be, internal/thinking/apply.go): a model whose
#     registry entry carries no Thinking declaration gets thinking config
#     STRIPPED on the execution path — hence the plugin publishes
#     declarations; the strip/mutate question is answered through the
#     declared-metadata mechanism, not bypassed.
info "H4 interpretation: validated effort reaches upstream unchanged (H2b evidence); invalid effort never reaches the host layer (H2c); host strips only when no Thinking is declared (source-verified) — see H8 causation probe"

echo
echo "== H5: fixed mode end-to-end =="
chat "smart/cc-fixed"
if [ "$CHAT_STATUS" = 200 ]; then
	sleep 0.3
	B=$(mock_bodies "$MOCKCC" | tail -1)
	EFF=$(echo "$B" | jq -r '.params.reasoning_effort // .reasoning_effort // empty' 2>/dev/null)
	if [ "$EFF" = "high" ]; then ok "H5a fixed absent → stamped high at upstream"; else bad "H5a fixed absent → stamped high" "body: $(echo "$B" | head -c 200)"; fi
else
	bad "H5a fixed request 200" "status=$CHAT_STATUS body=$(echo "$CHAT_BODY" | head -c 200)"
fi
C1=$(mock_count "$MOCKCC")
chat "smart/cc-fixed" '{"reasoning_effort":"low"}'
C2=$(mock_count "$MOCKCC")
if [ "$CHAT_STATUS" = 400 ] && [ "$C2" = "$C1" ]; then
	ok "H5b fixed mismatch → 400, 0 upstream"
else
	bad "H5b fixed mismatch → 400, 0 upstream" "status=$CHAT_STATUS delta=$((C2-C1))"
fi

echo
echo "== H6: fixed invalid — save rejection and runtime 409 =="
mgmt PUT "/v0/management/plugins/provider-hub/routing/aliases" \
	'{"alias":"cc-fixed","targets":[{"model":"cc/moonshotai/Kimi-K2.7-Code","enabled":true}]}'
if [ "$MGMT_STATUS" = 400 ] && echo "$MGMT_BODY" | grep -q "invalid_fixed_effort"; then
	ok "H6a save fixed onto unsupported target → 400 invalid_fixed_effort"
else
	bad "H6a save fixed onto unsupported target → 400 invalid_fixed_effort" "status=$MGMT_STATUS body=$(echo "$MGMT_BODY" | head -c 250)"
fi
chat "smart/cc-fixed"
if [ "$CHAT_STATUS" = 200 ]; then
	ok "H6b rejected save left runtime untouched (cc-fixed still serves)"
else
	bad "H6b rejected save left runtime untouched" "status=$CHAT_STATUS body=$(echo "$CHAT_BODY" | head -c 200)"
fi
C1=$(mock_count "$MOCKCC")
chat "smart/cc-fixed-bad"
C2=$(mock_count "$MOCKCC")
if [ "$CHAT_STATUS" = 409 ] && [ "$C2" = "$C1" ]; then
	ok "H6c fixed invalid at runtime → 409, 0 upstream (client omitted effort)"
else
	bad "H6c fixed invalid at runtime → 409, 0 upstream" "status=$CHAT_STATUS delta=$((C2-C1)) body=$(echo "$CHAT_BODY" | head -c 250)"
fi
if echo "$CHAT_BODY" | grep -qi "fixed reasoning effort"; then
	ok "H6d 409 body explains the fixed effort is no longer supported"
else
	bad "H6d 409 body explains fixed effort loss" "$(echo "$CHAT_BODY" | head -c 250)"
fi
info "H6 note: the host error translation serializes message/type only — the internal code fixed_effort_invalid never reaches the client body (verified on the wire)"

echo
echo "== H7: direct calls to real models unaffected =="
chat "cc/deepseek/deepseek-v4.1-flash"
if [ "$CHAT_STATUS" = 200 ]; then ok "H7a direct cc model call works"; else bad "H7a direct cc model call works" "status=$CHAT_STATUS $(echo "$CHAT_BODY" | head -c 150)"; fi
sleep 0.3
B=$(mock_bodies "$MOCKCC" | tail -1)
if echo "$B" | jq -e '.params.reasoning_effort // .reasoning_effort' >/dev/null 2>&1; then
	bad "H7b direct call without effort stays clean" "body has reasoning_effort: $(echo "$B" | head -c 200)"
else
	ok "H7b direct call without effort stays clean"
fi
# Direct call WITH an in-set effort: the plugin must not interfere with
# direct traffic — the client-chosen effort passes verbatim.
chat "cc/deepseek/deepseek-v4.1-flash" '{"reasoning_effort":"max"}'
sleep 0.3
B=$(mock_bodies "$MOCKCC" | tail -1)
EFF=$(echo "$B" | jq -r '.params.reasoning_effort // .reasoning_effort // empty' 2>/dev/null)
if [ "$CHAT_STATUS" = 200 ] && [ "$EFF" = "max" ]; then
	ok "H7c direct call with in-set effort passes verbatim (max)"
else
	bad "H7c direct call with in-set effort passes verbatim" "status=$CHAT_STATUS effort='$EFF'"
fi
info "H7 scope: direct calls are verified for absent + in-set effort on cc/deepseek only; out-of-set direct efforts are host-validation territory outside the plugin contract, and other models/adapters are not probed here"

echo
echo "== H8: unknown target keeps routed effort (shim active) =="
# gn/g1 is an openai-compat model: discovery declares NO Thinking, so the
# 7-level host-compatibility shim is the only thinking declaration it can
# carry (it is a routing target of gn-legacy). If the shim were absent,
# the host's applyThinking would strip the stamped override before the
# upstream call. Probe: legacy alias stamps reasoning=high onto gn/g1 —
# the upstream body must carry it. NOTE (evidence discipline): there is
# no shim-disabled control run, so this proves the system behaves
# correctly WITH the shim active; it does not by itself prove the shim
# is the sole cause of the outcome (contrast with H4's interpretation
# note).
G0=$(mock_count "$MOCKGN")
chat "smart/gn-legacy"
sleep 0.3
G1=$(mock_count "$MOCKGN")
GB=$(mock_bodies "$MOCKGN" | tail -1)
GEFF=$(echo "$GB" | jq -r '.params.reasoning_effort // .reasoning_effort // empty' 2>/dev/null)
if [ "$CHAT_STATUS" = 200 ] && [ "$GEFF" = "high" ]; then
	ok "H8a legacy override reached upstream on unknown target — host did NOT strip with shim active"
elif [ "$CHAT_STATUS" = 200 ] && [ "${G1:-0}" -gt "${G0:-0}" ] && [ -z "$GEFF" ]; then
	bad "H8a shim causation" "upstream reached but effort MISSING — the host stripped the stamped override, shim ineffective or absent: $(echo "$GB" | head -c 200)"
else
	bad "H8a legacy override reached upstream on unknown target" "status=$CHAT_STATUS effort='$GEFF' gn-calls $G0→$G1 body=$(echo "$GB" | head -c 200)"
fi
# The shim is a REGISTRY property, not wire-visible: the host's /v1/models
# serializer emits only id/object/created/owned_by for every model
# (verified in the host source: openai_handlers.go filters to 4 fields) —
# so H8a is the only possible black-box evidence, and its negative space
# (effort missing) is exactly what a broken shim would produce.
info "H8 note: /v1/models never serializes thinking for any model (host design) — the shim is observable only through H8a's upstream behavior"

echo
echo "== H9: generic (missing metadata) target in auto chain =="
mgmt PUT "/v0/management/plugins/provider-hub/routing/aliases" \
	'{"alias":"cc-auto","targets":[{"model":"cc/z-ai/glm-5.3-flash","enabled":true},{"model":"cc2/minimax/minimax-m3.1-flash","enabled":true},{"model":"gn/g1","enabled":true}]}'
say "H9a add gn/g1 status=$MGMT_STATUS"
sleep 1
C1=$(mock_count "$MOCKCC"); G1=$(mock_count "$MOCKGN")
chat "smart/cc-auto" '{"reasoning_effort":"high"}'
C2=$(mock_count "$MOCKCC"); G2=$(mock_count "$MOCKGN")
if [ "$CHAT_STATUS" = 400 ] && [ "$C2" = "$C1" ] && [ "$G2" = "$G1" ]; then
	ok "H9b missing_data + client effort → 400, 0 upstream"
else
	bad "H9b missing_data + client effort → 400, 0 upstream" "status=$CHAT_STATUS cc=$((C2-C1)) gn=$((G2-G1)) body=$(echo "$CHAT_BODY" | head -c 200)"
fi
chat "smart/cc-auto"
if [ "$CHAT_STATUS" = 200 ]; then
	ok "H9c missing_data + absent effort still routes (upstream default)"
else
	bad "H9c missing_data + absent effort still routes" "status=$CHAT_STATUS $(echo "$CHAT_BODY" | head -c 200)"
fi

# ---- completeness + summary ---------------------------------------------------
# Every required case must have emitted a verdict: a missing one means
# the harness itself broke (logic error, early skip chain) — fail loudly
# instead of reporting a partial green.
echo
REQUIRED="H1a H1b H2a H2b H2c H2d H3a H3b H5a H5b H6a H6b H6c H6d H7a H7b H7c H8a H9b H9c"
MISSING=""
for req in $REQUIRED; do
	case " $SEEN " in
		*" $req "*) ;;
		*) MISSING="$MISSING $req" ;;
	esac
done
echo "SUMMARY: pass=$PASS fail=$FAIL skip=$SKIP (INFO lines are interpretation, never counted)"
if [ -n "$MISSING" ]; then
	echo "INCOMPLETE: required cases never ran:$MISSING" >&2
	exit 1
fi
[ "$FAIL" = 0 ] || exit 1
exit 0

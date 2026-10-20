#!/usr/bin/env bash
# live_protocol.sh — Phase C live probe for the ALTERNATE client surfaces
# (Anthropic /v1/messages + OpenAI /v1/responses) against the REAL
# Ollama Cloud upstream, routed through the host translator + provider-hub
# plugin (instance "live-ollama").
#
# Complements live_ollama.sh: that harness verifies the upstream contract
# directly; this one verifies the host translators shape real upstream
# traffic correctly on the two surfaces integration.sh T13c only
# exercises against the mock.
#
# USAGE
#   OLLAMA_API_KEY=xxx bash poc/tests/live_protocol.sh --yes   # real live run
#   bash poc/tests/live_protocol.sh --dry-run                  # plan only
#
# Requires: curl, jq, RUNNING host + plugin stack (run_poc.sh --keep-up or
# the staging stack). If the "live-ollama" instance does not exist the
# script creates it via the management API (adapter ollamacloud,
# base-url https://ollama.com, the provided key) and deletes it at the end;
# a pre-existing live-ollama instance is used as-is and left untouched.
#
# GUARDRAILS (fail-closed)
#   - Refuses to run without BOTH OLLAMA_API_KEY and --yes.
#   - Hard billable budget: 3 upstream requests total, counted on a
#     fail-closed counter — the run aborts before a 4th call is made.
#     Management/discovery calls against the local host do not count.
#   - max_tokens <= 64 on every request; single probe per surface, no
#     retries of billable calls.
#
# What it verifies
#   L1  POST /v1/messages stream=true  -> Anthropic SSE (message_start/
#       content_block_delta/message_stop; reasoning may show as
#       thinking_delta — recorded, not judged)
#   L2  POST /v1/responses non-stream  -> object=response envelope
#   L3  POST /v1/responses stream=true -> response.created + *.delta +
#       terminal response.completed|incomplete
#
# Exit: 0 if no FAIL (NOTE/SKIP allowed), 1 on any FAIL, 2 on usage/guardrail.

set -euo pipefail

POC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOST_PORT="${HOST_PORT:-18317}"
HOST="http://127.0.0.1:${HOST_PORT}"
CLIENT_KEY="${CLIENT_KEY:-poc-client-key}"
MGMT_KEY="${MGMT_KEY:-poc-mgmt-key}"
AUTH_DIR="${AUTH_DIR:-$POC_ROOT/runtime/auth}"
MGMT="$HOST/v0/management/plugins/provider-hub"
RUNTIME_DIR="${RUNTIME_DIR:-$POC_ROOT/runtime}"
RUNTIME_POLL="${RUNTIME_POLL:-60}"

INSTANCE="live-ollama"
UPSTREAM_BASE="https://ollama.com"
API_KEY="${OLLAMA_API_KEY:-}"
MODEL="${OLLAMA_MODEL:-beam}"
MAX_TOKENS=64
BUDGET=3
TIMEOUT=60
YES=0; DRY=0

while [ $# -gt 0 ]; do
	case "$1" in
		--yes)        YES=1; shift ;;
		--dry-run)    DRY=1; shift ;;
		--model)      MODEL="$2"; shift 2 ;;
		--model=*)    MODEL="${1#*=}"; shift ;;
		--timeout)    TIMEOUT="$2"; shift 2 ;;
		--timeout=*)  TIMEOUT="${1#*=}"; shift ;;
		-h|--help)    sed -n '2,45p' "$0"; exit 0 ;;
		*) echo "unknown arg: $1" >&2; exit 2 ;;
	esac
done

PASS=0; FAIL=0; SKIP=0; NOTES=0
declare -a RESULTS=()
ok()   { PASS=$((PASS+1)); RESULTS+=("PASS  $1"); echo "PASS  $1"; }
bad()  { FAIL=$((FAIL+1)); RESULTS+=("FAIL  $1${2:+ — $2}"); echo "FAIL  $1${2:+ — $2}"; }
skip() { SKIP=$((SKIP+1)); RESULTS+=("SKIP  $1${2:+ — $2}"); echo "SKIP  $1${2:+ — $2}"; }
note() { NOTES=$((NOTES+1)); RESULTS+=("NOTE  $1"); echo "NOTE  $1"; }

mask() { local k="$1"; [ ${#k} -gt 6 ] && echo "${k:0:4}***${k: -1}" || echo "***"; }

# ---- fail-closed guardrails ---------------------------------------------------
if [ "$DRY" = 1 ]; then
	cat <<EOF
(dry-run) would run L1..L3 through $HOST with instance "$INSTANCE" model "$MODEL":
  L1 /v1/messages  stream  -> Anthropic SSE events
  L2 /v1/responses body    -> object=response
  L3 /v1/responses stream  -> response.created + delta + completed
budget=$BUDGET billable requests, max_tokens=$MAX_TOKENS, key=$(mask "$API_KEY")
EOF
	exit 0
fi
if [ -z "$API_KEY" ]; then
	echo "REFUSED: OLLAMA_API_KEY is not set. Live calls need a real key." >&2
	echo "         OLLAMA_API_KEY=xxx bash $0 --yes" >&2
	exit 2
fi
if [ "$YES" != 1 ]; then
	echo "REFUSED: pass --yes to confirm live (potentially billable) calls via $HOST." >&2
	exit 2
fi

REQS=0  # billable upstream request counter — fail-closed
spend() { # spend <label> — abort the run when the budget is exhausted
	REQS=$((REQS+1))
	if [ "$REQS" -gt "$BUDGET" ]; then
		echo "!! billable budget exceeded ($BUDGET) at $1 — aborting" >&2
		exit 1
	fi
}

models_list() { curl -sS --max-time 10 "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" 2>/dev/null; }
json_has_model() {
	echo "$1" | jq -e --arg m "$2" '[.. | objects | select(has("id")) | .id] | index($m) != null' >/dev/null 2>&1
}

CREATED_INSTANCE=0
cleanup() {
	# Only remove what this script created; never touch a pre-existing
	# live-ollama instance or foreign auth files.
	if [ "$CREATED_INSTANCE" = 1 ]; then
		curl -sS --max-time 10 -o /dev/null -X DELETE \
			"$MGMT/instances?id=$INSTANCE" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null || true
		for f in "$AUTH_DIR"/provider-hub-"$INSTANCE"-*.json; do
			[ -e "$f" ] || continue
			curl -sS --max-time 10 -o /dev/null -X DELETE \
				"$HOST/v0/management/auth-files?name=$(basename "$f")" \
				-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null || true
			rm -f "$f"
		done
	fi
}
trap cleanup EXIT

echo "=================================================================="
echo " live protocol — host=$HOST instance=$INSTANCE model=$MODEL"
echo " key=$(mask "$API_KEY") budget=$BUDGET max_tokens=$MAX_TOKENS timeout=${TIMEOUT}s"
echo "=================================================================="

# ---- preflight -----------------------------------------------------------------
if ! curl -fsS -o /dev/null --max-time 5 "$HOST/healthz" 2>/dev/null; then
	bad "P0 host" "$HOST unreachable — start the stack first (run_poc.sh --keep-up)"
	printf '%s\n' "${RESULTS[@]}"; exit 1
fi
MGMT_CODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
	"$MGMT/status" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
if [ "$MGMT_CODE" != "200" ]; then
	bad "P0 management API" "GET /status -> $MGMT_CODE (production plugin required)"
	printf '%s\n' "${RESULTS[@]}"; exit 1
fi
ok "P0 host + management API live"

# ---- instance setup -------------------------------------------------------------
HAVE_INSTANCE=0
curl -sS --max-time 10 "$MGMT/status" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null \
	| jq -e --arg i "$INSTANCE" '[.instances[]? | select(.id==$i and .adapter=="ollamacloud")] | length == 1' \
	>/dev/null 2>&1 && HAVE_INSTANCE=1

if [ "$HAVE_INSTANCE" = 1 ]; then
	note "using pre-existing instance $INSTANCE (left untouched at exit)"
else
	CI=$(curl -sS -o /tmp/opencode/live-protocol-create.json -w '%{http_code}' --max-time 15 \
		-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
		-H 'Content-Type: application/json' \
		-d "{\"id\":\"$INSTANCE\",\"adapter\":\"ollamacloud\",\"base-url\":\"$UPSTREAM_BASE\",\"keys\":[\"$API_KEY\"],\"refresh-interval\":\"5m\"}" 2>/dev/null)
	if [ "$CI" != "201" ]; then
		bad "P1 create $INSTANCE" "http=$CI body=$(head -c 160 /tmp/opencode/live-protocol-create.json 2>/dev/null)"
		printf '%s\n' "${RESULTS[@]}"; exit 1
	fi
	CREATED_INSTANCE=1
	if grep -q "$API_KEY" /tmp/opencode/live-protocol-create.json 2>/dev/null; then
		bad "P1 create response masking" "raw upstream key leaked in create response"
	else
		ok "P1 instance $INSTANCE created (key masked)"
	fi
	rm -f /tmp/opencode/live-protocol-create.json
fi

# Force discovery, then poll for the public model id.
curl -sS --max-time 30 -o /dev/null -X POST "$MGMT/instances/refresh?id=$INSTANCE" \
	-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null || true
PUB=0
for _ in $(seq 1 "$RUNTIME_POLL"); do
	if json_has_model "$(models_list)" "$INSTANCE/$MODEL"; then PUB=1; break; fi
	sleep 1
done
if [ "$PUB" != 1 ]; then
	bad "P2 model publish" "$INSTANCE/$MODEL absent after ${RUNTIME_POLL}s — pass --model <name> for a different upstream model"
	printf '%s\n' "${RESULTS[@]}"; exit 1
fi
ok "P2 $INSTANCE/$MODEL published in /v1/models"

# ---- L1 /v1/messages stream (billable #1) ----------------------------------------
spend L1
R_STREAM=$(curl -sS -N --max-time "$TIMEOUT" -X POST "$HOST/v1/messages" \
	-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
	-H 'anthropic-version: 2023-06-01' \
	-d "{\"model\":\"$INSTANCE/$MODEL\",\"max_tokens\":$MAX_TOKENS,\"stream\":true,\"messages\":[{\"role\":\"user\",\"content\":\"Reply with exactly: ok\"}]}" 2>/dev/null || true)
if echo "$R_STREAM" | grep -q 'event: message_start' \
	&& echo "$R_STREAM" | grep -q 'content_block_delta' \
	&& echo "$R_STREAM" | grep -q 'event: message_stop'; then
	ok "L1 /v1/messages stream -> Anthropic SSE (message_start + content_block_delta + message_stop)"
else
	bad "L1 /v1/messages stream" "$(echo "$R_STREAM" | head -c 200)"
fi
# Record (not judged): thinking models surface reasoning as thinking_delta /
# reasoning_delta on the Anthropic surface — confirms the translator forwards
# the upstream's reasoning field instead of dropping it.
if echo "$R_STREAM" | grep -qE 'thinking|reasoning'; then
	note "L1 reasoning blocks observed ($(echo "$R_STREAM" | grep -oE '"type": ?"[a-z_]+"' | sort -u | tr '\n' ' ' | head -c 120))"
else
	note "L1 no thinking/reasoning blocks — model may not be a thinking variant (recorded)"
fi

# ---- L2 /v1/responses non-stream (billable #2) -----------------------------------
spend L2
R_BODY=$(curl -sS --max-time "$TIMEOUT" -X POST "$HOST/v1/responses" \
	-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
	-d "{\"model\":\"$INSTANCE/$MODEL\",\"input\":\"Reply with exactly: ok\",\"max_output_tokens\":$MAX_TOKENS}" 2>/dev/null || true)
if echo "$R_BODY" | jq -e '.object=="response"' >/dev/null 2>&1; then
	ok "L2 /v1/responses non-stream -> object=response (status=$(echo "$R_BODY" | jq -r '.status' 2>/dev/null))"
else
	bad "L2 /v1/responses non-stream" "$(echo "$R_BODY" | head -c 200)"
fi

# ---- L3 /v1/responses stream (billable #3) ----------------------------------------
spend L3
R_STREAM=$(curl -sS -N --max-time "$TIMEOUT" -X POST "$HOST/v1/responses" \
	-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
	-d "{\"model\":\"$INSTANCE/$MODEL\",\"input\":\"Reply with exactly: ok\",\"max_output_tokens\":$MAX_TOKENS,\"stream\":true}" 2>/dev/null || true)
# A thinking model can spend the whole output budget on reasoning and emit no
# output_text.delta — accept any *.delta plus lifecycle, completed|incomplete.
if echo "$R_STREAM" | grep -q 'response.created' \
	&& echo "$R_STREAM" | grep -q 'delta' \
	&& echo "$R_STREAM" | grep -qE 'response\.(completed|incomplete)'; then
	ok "L3 /v1/responses stream -> response.created + delta events + terminal $(echo "$R_STREAM" | grep -oE 'response\.(completed|incomplete)' | head -1)"
else
	bad "L3 /v1/responses stream" "$(echo "$R_STREAM" | head -c 200)"
fi
echo "$R_STREAM" | grep -q 'response.output_text.delta' \
	&& note "L3 output_text.delta present" \
	|| note "L3 no output_text.delta (thinking spent the budget) — reasoning events: $(echo "$R_STREAM" | grep -oE 'response\.[a-z_.]+' | sort -u | tr '\n' ' ' | head -c 140)"

# ---- summary ----------------------------------------------------------------------
echo
echo "============================== SUMMARY ============================"
printf '%s\n' "${RESULTS[@]}"
echo "-------------------------------------------------------------------"
echo "pass=$PASS fail=$FAIL skip=$SKIP notes=$NOTES  billable-requests=$REQS/$BUDGET"
[ "$FAIL" -eq 0 ]

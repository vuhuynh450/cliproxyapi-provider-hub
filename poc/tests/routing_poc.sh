#!/usr/bin/env bash
# routing_poc.sh — Phase-1 smart-routing acceptance tests (SMART_ROUTING_PLAN
# gate P1). Requires the POC stack up (run_poc.sh or routing_poc_run.sh):
# host on :18317, mocks on :9901 (ollama-cloud) / :9902 (provider-b), and the
# production provider-hub .so loaded with the `routing:` config block.
#
# Env: HOST_PORT (18317), MOCK_A (9901 base), MOCK_B (9902 base),
#      CLIENT_KEY (poc-client-key).
#
# Scenarios: alias publication, happy path + reasoning override, 429
# fallback + cooldown pinning + recovery, streaming fallback, unknown
# alias, all-down 503.
set -uo pipefail

POC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOST_PORT="${HOST_PORT:-18317}"
HOST="http://127.0.0.1:${HOST_PORT}"
MOCK_A="${MOCK_A:-http://127.0.0.1:9901}"
MOCK_B="${MOCK_B:-http://127.0.0.1:9902}"
CLIENT_KEY="${CLIENT_KEY:-poc-client-key}"
MGMT_KEY="${MGMT_KEY:-poc-mgmt-key}"

# Canonical public identity (advertised on /v1/models once). The old
# instance-scoped form is no longer registered or routed.
ALIAS_MODEL="smart/coding-auto"
QUALIFIED_MODEL="ollama-cloud/smart/coding-auto"

PASS=0; FAIL=0; SKIP=0
declare -a RESULTS=()
ok()   { PASS=$((PASS+1)); RESULTS+=("PASS  $1"); echo "PASS  $1"; }
bad()  { FAIL=$((FAIL+1)); RESULTS+=("FAIL  $1${2:+ — $2}"); echo "FAIL  $1${2:+ — $2}"; }
skip() { SKIP=$((SKIP+1)); RESULTS+=("SKIP  $1${2:+ — $2}"); echo "SKIP  $1${2:+ — $2}"; }

# chat <model> [extra-json] -> echoes the HTTP status + body to stdout files
chat() { # chat <model> [extra] ; sets $CHAT_STATUS / $CHAT_BODY
	local model="$1" extra="${2:-}"
	local payload
	payload=$(jq -cn --arg m "$model" --arg e "$extra" \
		'{model:$m, messages:[{role:"user",content:"hi"}]} + (if $e=="" then {} else ($e|fromjson) end)')
	local out
	out=$(curl -sS -w $'\n%{http_code}' --max-time 30 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H "Content-Type: application/json" \
		-d "$payload" 2>/dev/null) || { CHAT_STATUS=000; CHAT_BODY="curl failed"; return; }
	CHAT_STATUS="${out##*$'\n'}"
	CHAT_BODY="${out%$'\n'*}"
}

# stream <model> -> raw SSE body (first ~40 lines, bounded read)
stream() { # stream <model> ; sets $STREAM_STATUS / $STREAM_BODY
	local model="$1"
	local payload
	payload=$(jq -cn --arg m "$model" '{model:$m, stream:true, messages:[{role:"user",content:"hi"}]}')
	local out
	out=$(curl -sS -N -w $'\n%{http_code}' --max-time 30 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H "Content-Type: application/json" \
		-d "$payload" 2>/dev/null) || { STREAM_STATUS=000; STREAM_BODY="curl failed"; return; }
	STREAM_STATUS="${out##*$'\n'}"
	STREAM_BODY="${out%$'\n'*}"
}

# last_upstream_body <mock-base> [model] -> last recorded request body at mock
last_upstream_body() { # <base> [needle]
	local base="$1" needle="${2:-}"
	curl -fsS --max-time 5 "$base/__debug/requests" 2>/dev/null \
		| jq -r --arg n "$needle" '[.[] | select(.path|test("chat/completions")) | select(.body|test($n))] | last | .body // empty'
}

throttle() { # <mock-base> <key> <status>
	curl -fsS --max-time 5 -X POST "$1/__debug/throttle" \
		-H "Content-Type: application/json" \
		-d "{\"key\":\"$2\",\"status\":$3}" >/dev/null 2>&1
}

cleanup_throttles() {
	throttle "$MOCK_B" pb-key-1 0
	throttle "$MOCK_A" oc-key-1 0
	throttle "$MOCK_A" oc-key-2 0
	throttle "$MOCK_A" all 0
}
trap cleanup_throttles EXIT

# The host marks a credential "unavailable" after a forced 429 and only
# releases it on an explicit quota reset or a successful use — the
# quota-aware gate (Phase-2) keeps holding the target in between, so a
# recovery assert must clear host quota state first (same as routing_phase2).
reset_all_cooldowns() {
	local idxs idx
	idxs=$(curl -sS --max-time 10 "$HOST/v0/management/auth-files" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null \
		| jq -r '[.. | objects | .auth_index? // empty] | .[]' 2>/dev/null)
	for idx in $idxs; do
		curl -sS --max-time 10 -o /dev/null -X POST "$HOST/v0/management/reset-quota" \
			-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' \
			-d "{\"auth_index\":\"$idx\"}" 2>/dev/null || true
	done
}

# ---- sanity -----------------------------------------------------------------
if ! curl -fsS -o /dev/null --max-time 3 "$HOST/healthz" 2>/dev/null; then
	skip "ALL" "host not running on $HOST"
	echo; echo "SUMMARY: pass=$PASS fail=$FAIL skip=$SKIP"; exit 0
fi
if ! curl -fsS -o /dev/null --max-time 3 "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" 2>/dev/null; then
	skip "ALL" "host /v1/models unreachable"
	echo; echo "SUMMARY: pass=$PASS fail=$FAIL skip=$SKIP"; exit 0
fi

MODELS_JSON=$(curl -fsS --max-time 5 "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" 2>/dev/null || echo '{}')
if ! echo "$MODELS_JSON" | jq -e '.data|length>0' >/dev/null 2>&1; then
	skip "ALL" "no models registered (plugin not loaded?)"
	echo; echo "SUMMARY: pass=$PASS fail=$FAIL skip=$SKIP"; exit 0
fi

# ---- R1: canonical identity on /v1/models; no qualified ids ------------------
# The canonical "smart/<alias>" identity must appear EXACTLY once on
# /v1/models even though every instance's auth publishes it (host registry
# dedupes). The instance-scoped "<inst>/smart/<alias>" form is gone: not
# listed, not registered, not routed.
CANON_COUNT=$(echo "$MODELS_JSON" | jq '[.data[]|select(.id=="smart/coding-auto")]|length' 2>/dev/null || echo 0)
if [ "$CANON_COUNT" = "1" ]; then
	ok "R1a canonical smart/coding-auto published exactly once"
else
	bad "R1a canonical smart/coding-auto published exactly once" "count=$CANON_COUNT"
fi
QUALIFIED_COUNT=$(echo "$MODELS_JSON" | jq '[.data[]|select(.id|test("/smart/coding-auto$"))]|length' 2>/dev/null || echo 0)
if [ "$QUALIFIED_COUNT" = "0" ]; then
	ok "R1b no <inst>/smart/coding-auto on /v1/models"
else
	bad "R1b no <inst>/smart/coding-auto on /v1/models" "still listed: $QUALIFIED_COUNT"
fi
chat "$QUALIFIED_MODEL"
if [ "$CHAT_STATUS" != 200 ]; then
	ok "R1c instance-qualified id rejected (status=$CHAT_STATUS)"
else
	bad "R1c instance-qualified id rejected" "unexpected 200: $(echo "$CHAT_BODY" | head -c 200)"
fi

# ---- R2: non-stream happy path -> first target --------------------------------
chat "$ALIAS_MODEL"
if [ "$CHAT_STATUS" = 200 ] && echo "$CHAT_BODY" | grep -q "UPSTREAM=mock-provider-b"; then
	ok "R2 happy path routes to provider-b/m1"
else
	bad "R2 happy path routes to provider-b/m1" "status=$CHAT_STATUS body=$(echo "$CHAT_BODY" | head -c 200)"
fi
# response model echoes the alias, not the target
if echo "$CHAT_BODY" | jq -e --arg m "$ALIAS_MODEL" '.model==$m' >/dev/null 2>&1; then
	ok "R2b response model is the public alias"
else
	bad "R2b response model is the public alias" "model=$(echo "$CHAT_BODY" | jq -r .model 2>/dev/null)"
fi

# ---- R3: reasoning override reached the upstream body -------------------------
sleep 0.3
BODY_B=$(last_upstream_body "$MOCK_B" '"model":"m1"')
if echo "$BODY_B" | jq -e '.reasoning_effort=="low" and .model=="m1"' >/dev/null 2>&1; then
	ok "R3 reasoning_effort=low forwarded to provider-b"
else
	bad "R3 reasoning_effort=low forwarded to provider-b" "body=$BODY_B"
fi

# ---- R4: 429 on target 1 -> fallback to target 2 ------------------------------
throttle "$MOCK_B" pb-key-1 429
chat "$ALIAS_MODEL"
if [ "$CHAT_STATUS" = 200 ] && echo "$CHAT_BODY" | grep -q "UPSTREAM=mock-ollama-cloud"; then
	ok "R4 429 on provider-b falls back to ollama-cloud/m2"
else
	bad "R4 429 on provider-b falls back to ollama-cloud/m2" "status=$CHAT_STATUS body=$(echo "$CHAT_BODY" | head -c 200)"
fi
BODY_A=$(last_upstream_body "$MOCK_A" '"model":"m2"')
if echo "$BODY_A" | jq -e '.reasoning_effort=="high" and .model=="m2"' >/dev/null 2>&1; then
	ok "R4b fallback target carries reasoning_effort=high"
else
	bad "R4b fallback target carries reasoning_effort=high" "body=$BODY_A"
fi

# ---- R5: cooldown pins the failed target (still throttled) --------------------
COUNT_B_BEFORE=$(curl -fsS --max-time 5 "$MOCK_B/__debug/requests" | jq 'length')
chat "$ALIAS_MODEL"
COUNT_B_AFTER=$(curl -fsS --max-time 5 "$MOCK_B/__debug/requests" | jq 'length')
if [ "$CHAT_STATUS" = 200 ] && echo "$CHAT_BODY" | grep -q "UPSTREAM=mock-ollama-cloud" \
	&& [ "$COUNT_B_AFTER" = "$COUNT_B_BEFORE" ]; then
	ok "R5 cooldown skips provider-b entirely"
else
	bad "R5 cooldown skips provider-b entirely" \
		"status=$CHAT_STATUS before=$COUNT_B_BEFORE after=$COUNT_B_AFTER"
fi

# ---- R6: cooldown keeps target down even after upstream recovers --------------
throttle "$MOCK_B" pb-key-1 0   # upstream healthy again; cooldown (30s) still active
sleep 0.5
COUNT_B_BEFORE=$(curl -fsS --max-time 5 "$MOCK_B/__debug/requests" | jq 'length')
chat "$ALIAS_MODEL"
COUNT_B_AFTER=$(curl -fsS --max-time 5 "$MOCK_B/__debug/requests" | jq 'length')
if [ "$CHAT_STATUS" = 200 ] && echo "$CHAT_BODY" | grep -q "UPSTREAM=mock-ollama-cloud" \
	&& [ "$COUNT_B_AFTER" = "$COUNT_B_BEFORE" ]; then
	ok "R6 cooldown persists past upstream recovery (<30s)"
else
	bad "R6 cooldown persists past upstream recovery (<30s)" \
		"status=$CHAT_STATUS before=$COUNT_B_BEFORE after=$COUNT_B_AFTER"
fi

# ---- R7: cooldown expiry -> target resumes ------------------------------------
# Clear the host-side quota/cooldown state recorded by R4's forced 429;
# without this the Phase-2 quota gate legitimately keeps the target held
# even though the plugin's own 30s backoff expired.
say_wait() { echo "  waiting ${1}s for cooldown expiry..."; }
say_wait 33
sleep 33
reset_all_cooldowns
sleep 2
chat "$ALIAS_MODEL"
if [ "$CHAT_STATUS" = 200 ] && echo "$CHAT_BODY" | grep -q "UPSTREAM=mock-provider-b"; then
	ok "R7 cooldown expiry returns traffic to provider-b"
else
	bad "R7 cooldown expiry returns traffic to provider-b" "status=$CHAT_STATUS"
fi

# ---- R8: streaming happy path --------------------------------------------------
stream "$ALIAS_MODEL"
if [ "$STREAM_STATUS" = 200 ] && echo "$STREAM_BODY" | grep -q "chat.completion.chunk" \
	&& echo "$STREAM_BODY" | grep -q "UPSTREAM=mock-provider-b"; then
	ok "R8 streaming via alias returns chunks"
else
	bad "R8 streaming via alias returns chunks" "status=$STREAM_STATUS body=$(echo "$STREAM_BODY" | head -c 200)"
fi

# ---- R9: streaming fallback (open-time 429) ------------------------------------
throttle "$MOCK_B" pb-key-1 429
stream "$ALIAS_MODEL"
if [ "$STREAM_STATUS" = 200 ] && echo "$STREAM_BODY" | grep -q "UPSTREAM=mock-ollama-cloud"; then
	ok "R9 stream open 429 falls back to ollama-cloud/m2"
else
	bad "R9 stream open 429 falls back to ollama-cloud/m2" "status=$STREAM_STATUS body=$(echo "$STREAM_BODY" | head -c 200)"
fi

# ---- R10: all targets down -> 503 all_targets_unavailable ----------------------
throttle "$MOCK_A" all 429   # pin both ollama-cloud keys too
chat "$ALIAS_MODEL"
if [ "$CHAT_STATUS" = 503 ] || echo "$CHAT_BODY" | grep -qi "all_targets_unavailable\|no available target"; then
	ok "R10 all targets down -> retryable 503"
else
	bad "R10 all targets down -> retryable 503" "status=$CHAT_STATUS body=$(echo "$CHAT_BODY" | head -c 200)"
fi
throttle "$MOCK_A" all 0
throttle "$MOCK_B" pb-key-1 0

# ---- R11: unknown alias -> not found (canonical + qualified) -------------------
chat "smart/nonexistent"
if [ "$CHAT_STATUS" != 200 ]; then
	ok "R11a unknown canonical alias rejected (status=$CHAT_STATUS)"
else
	bad "R11a unknown canonical alias rejected" "unexpected 200"
fi
chat "ollama-cloud/smart/nonexistent"
if [ "$CHAT_STATUS" != 200 ]; then
	ok "R11b qualified smart id rejected (status=$CHAT_STATUS)"
else
	bad "R11b qualified smart id rejected" "unexpected 200"
fi

# ---- R12: nested target through our own executor (self-hosted target) ----------
# coding-auto's second hop lands on ollama-cloud/m2 — a provider-hub model —
# which re-enters our executor via host.model.execute: recursion check.
if echo "$STREAM_BODY" | grep -q "UPSTREAM=mock-ollama-cloud" \
	&& curl -fsS --max-time 5 "$MOCK_A/__debug/requests" | jq -e '[.[]|select(.body|test("\\\"model\\\":\\\"m2\\\""))]|length>0' >/dev/null; then
	ok "R12 nested host.model.execute re-enters provider-hub executor cleanly"
else
	bad "R12 nested host.model.execute re-enters provider-hub executor cleanly"
fi

echo
echo "=== routing PoC summary ==="
for r in "${RESULTS[@]}"; do echo "$r"; done
echo "pass=$PASS fail=$FAIL skip=$SKIP"
[ "$FAIL" = 0 ]

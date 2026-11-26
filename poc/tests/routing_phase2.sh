#!/usr/bin/env bash
# routing_phase2.sh — Phase-2 smart-routing acceptance tests: forced_provider,
# first-chunk error-doc fallback, exponential backoff, half-open
# single-flight, quota-aware recovery, status/history surface, usage
# double-count and stream_read pull-rate audit.
#
# Requires the POC stack up (run_poc.sh): host :18317, mocks :9901/:9902,
# the production provider-hub .so loaded with the Phase-2 routing config.
#
# Env: HOST_PORT (18317), MOCK_A/MOCK_B bases, CLIENT_KEY, MGMT_KEY.
set -uo pipefail

POC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOST_PORT="${HOST_PORT:-18317}"
HOST="http://127.0.0.1:${HOST_PORT}"
MOCK_A="${MOCK_A:-http://127.0.0.1:9901}"
MOCK_B="${MOCK_B:-http://127.0.0.1:9902}"
CLIENT_KEY="${CLIENT_KEY:-poc-client-key}"
MGMT_KEY="${MGMT_KEY:-poc-mgmt-key}"

ALIAS="ollama-cloud/smart/coding-auto"
ALIAS_STREAM="ollama-cloud/smart/stream-guard"
ALIAS_PIN="ollama-cloud/smart/pinned"

PASS=0; FAIL=0; SKIP=0
declare -a RESULTS=()
ok()   { PASS=$((PASS+1)); RESULTS+=("PASS  $1"); echo "PASS  $1"; }
bad()  { FAIL=$((FAIL+1)); RESULTS+=("FAIL  $1${2:+ — $2}"); echo "FAIL  $1${2:+ — $2}"; }
skip() { SKIP=$((SKIP+1)); RESULTS+=("SKIP  $1${2:+ — $2}"); echo "SKIP  $1${2:+ — $2}"; }

chat() { # chat <model> ; sets $CHAT_STATUS / $CHAT_BODY
	local payload
	payload=$(jq -cn --arg m "$1" '{model:$m, messages:[{role:"user",content:"hi"}]}')
	local out
	out=$(curl -sS -w $'\n%{http_code}' --max-time 30 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H "Content-Type: application/json" \
		-d "$payload" 2>/dev/null) || { CHAT_STATUS=000; CHAT_BODY="curl failed"; return; }
	CHAT_STATUS="${out##*$'\n'}"
	CHAT_BODY="${out%$'\n'*}"
}

stream() { # stream <model> ; sets $STREAM_STATUS / $STREAM_BODY
	local payload
	payload=$(jq -cn --arg m "$1" '{model:$m, stream:true, messages:[{role:"user",content:"hi"}]}')
	local out
	out=$(curl -sS -N -w $'\n%{http_code}' --max-time 30 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H "Content-Type: application/json" \
		-d "$payload" 2>/dev/null) || { STREAM_STATUS=000; STREAM_BODY="curl failed"; return; }
	STREAM_STATUS="${out##*$'\n'}"
	STREAM_BODY="${out%$'\n'*}"
}

throttle() { # <mock-base> <key> <status> [retry_after]
	curl -fsS --max-time 5 -X POST "$1/__debug/throttle" \
		-H "Content-Type: application/json" \
		-d "{\"key\":\"$2\",\"status\":$3,\"retry_after\":${4:-0}}" >/dev/null 2>&1
}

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

status_json() { # plugin /status payload
	curl -sS --max-time 10 "$HOST/v0/management/plugins/provider-hub/status" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null
}

# target_state <alias> <model-needle> -> emits the target entry JSON
target_state() {
	status_json | jq -c --arg a "$1" --arg m "$2" \
		'.routing.models[]? | select(.alias==$a) | .targets[]? | select(.model==$m)' 2>/dev/null
}

# mock_count counts recorded upstream requests. NOTE: the mock's
# /__debug/reset also wipes the throttle table — never drain mid-test;
# compare counts instead.
mock_count() { curl -fsS --max-time 5 "$1/__debug/requests" 2>/dev/null | jq 'length'; }

auth_entry() { # <name-needle> -> auth-files entry
	curl -sS --max-time 10 "$HOST/v0/management/auth-files" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null \
		| jq -c --arg n "$1" '[.. | objects | select(.name? // "" | test($n))][0] // empty'
}

cleanup_throttles() {
	throttle "$MOCK_B" pb-key-1 0
	throttle "$MOCK_A" oc-key-1 0
	throttle "$MOCK_A" oc-key-2 0
	throttle "$MOCK_A" all 0
	throttle "$MOCK_B" all 0
	reset_all_cooldowns
}
trap cleanup_throttles EXIT

# ---- sanity -----------------------------------------------------------------
if ! curl -fsS -o /dev/null --max-time 3 "$HOST/healthz" 2>/dev/null; then
	skip "ALL" "host not running on $HOST"; echo; echo "SUMMARY: pass=$PASS fail=$FAIL skip=$SKIP"; exit 0
fi
if ! status_json | jq -e . >/dev/null 2>&1; then
	skip "ALL" "plugin /status unreachable"; echo; echo "SUMMARY: pass=$PASS fail=$FAIL skip=$SKIP"; exit 0
fi

echo "=== routing phase-2 PoC ==="
cleanup_throttles
sleep 0.5

# ---- P2-R1: forced_provider pins credential selection ------------------------
# The pinned alias reaches provider-b/m1 exactly like coding-auto target 1 —
# the forced_provider field rides the wire (verified by the unit suite); the
# observable here is that the pin does not break resolution.
chat "$ALIAS_PIN"
if [ "$CHAT_STATUS" = 200 ] && echo "$CHAT_BODY" | grep -q "UPSTREAM=mock-provider-b"; then
	ok "P2-R1 forced_provider target routes to provider-b/m1"
else
	bad "P2-R1 forced_provider target routes to provider-b/m1" "status=$CHAT_STATUS body=$(echo "$CHAT_BODY" | head -c 160)"
fi

# ---- P2-R2: first-chunk error document -> pre-commit fallback ----------------
stream "$ALIAS_STREAM"
if [ "$STREAM_STATUS" = 200 ] && echo "$STREAM_BODY" | grep -q "UPSTREAM=mock-ollama-cloud" \
	&& ! echo "$STREAM_BODY" | grep -q "insufficient_quota"; then
	ok "P2-R2 first-chunk error doc falls back to ollama-cloud/m2"
else
	bad "P2-R2 first-chunk error doc falls back" "status=$STREAM_STATUS body=$(echo "$STREAM_BODY" | head -c 200)"
fi
# ...and the errdoc target is recorded down (status: error -> cooldown).
sleep 0.3
TS=$(target_state "stream-guard" "provider-b/m-stream-err0")
if echo "$TS" | jq -e '.cooldown_until != null' >/dev/null 2>&1; then
	ok "P2-R2b errdoc target entered cooldown"
else
	bad "P2-R2b errdoc target entered cooldown" "state=$TS"
fi

# ---- P2-R3: status surface reports failures + recent events ------------------
TS=$(target_state "stream-guard" "provider-b/m-stream-err0")
if echo "$TS" | jq -e '.failures >= 1' >/dev/null 2>&1 \
	&& status_json | jq -e '.routing.recent | length > 0' >/dev/null 2>&1; then
	ok "P2-R3 status carries failures + recent route events"
else
	bad "P2-R3 status carries failures + recent route events" "state=$TS"
fi

# ---- P2-R4: half-open probe is single-flight ----------------------------------
# coding-auto target 1 is pinned to a persistent 503. After the first
# cooldown expires, a burst of concurrent requests must spend AT MOST one
# probe on the failed target — the half-open CAS admits exactly one
# request (or zero while the auth-list quota gate holds).
throttle "$MOCK_B" pb-key-1 503
chat "$ALIAS" >/dev/null 2>&1 || true   # failure 1 -> backoff(1) = 30s
sleep 31                                # cooldown expires
B_BEFORE=$(mock_count "$MOCK_B")
for i in 1 2 3 4 5; do chat "$ALIAS" >/dev/null 2>&1 & done
wait
B_CALLS=$(( $(mock_count "$MOCK_B") - B_BEFORE ))
if [ "$B_CALLS" -le 1 ]; then
	ok "P2-R4 half-open single-flight under 5-way concurrency (probes=$B_CALLS)"
else
	bad "P2-R4 half-open single-flight under 5-way concurrency" "probes=$B_CALLS want <=1"
fi

# ---- P2-R5: exponential backoff grows ----------------------------------------
# Drive the probe to a second failure. reset-quota flips the serving auth
# back to healthy on every iteration, so the first expiry evaluation
# passes the quota gate and the probe actually runs (the 503 upstream
# then fails it -> failures=2 -> ~60s backoff).
PROBE_DEADLINE=$(( $(date +%s) + 100 ))
FAILS=0
while [ "$(date +%s)" -lt "$PROBE_DEADLINE" ]; do
	reset_all_cooldowns
	chat "$ALIAS" >/dev/null 2>&1 || true
	TS=$(target_state "coding-auto" "provider-b/m1")
	FAILS=$(echo "$TS" | jq -r '.failures // 0')
	[ "$FAILS" -ge 2 ] && break
	sleep 6
done
UNTIL=$(echo "$TS" | jq -r '.cooldown_until // empty')
if [ "$FAILS" -ge 2 ]; then
	SECS=$(( $(date -d "$UNTIL" +%s 2>/dev/null || echo 0) - $(date +%s) ))
	if [ "$SECS" -gt 40 ]; then
		ok "P2-R5 backoff step 2 -> ~60s cooldown (failures=$FAILS, ${SECS}s left)"
	else
		bad "P2-R5 backoff step 2 -> ~60s cooldown" "left=${SECS}s want >40 (failures=$FAILS)"
	fi
else
	bad "P2-R5 backoff step 2 -> ~60s cooldown" "failures=$FAILS want >=2 (probe never ran within 100s)"
fi
# Still inside the backoff window: no further probe even after the
# throttle clears — 60s > 30s proves the growth without waiting it out.
throttle "$MOCK_B" pb-key-1 0
B_BEFORE=$(mock_count "$MOCK_B")
chat "$ALIAS" >/dev/null 2>&1
B_CALLS=$(( $(mock_count "$MOCK_B") - B_BEFORE ))
if [ "$B_CALLS" -eq 0 ]; then
	ok "P2-R5b second cooldown still held (no probe inside the window)"
else
	bad "P2-R5b second cooldown still held" "probes=$B_CALLS"
fi
# Let the backoff window fully expire before the next scenario.
sleep 62
reset_all_cooldowns

# ---- P2-R6: quota-aware lazy recovery (auth-list gate) ------------------------
# Force a 429 with Retry-After: 90 — the mock throttle keeps answering 429
# while the host conductor also marks the credential unavailable until
# next_retry_after. The plugin's own cooldown (30s) expires first; at expiry
# the auth-list gate must HOLD the target instead of spending a probe.
throttle "$MOCK_B" pb-key-1 429 90
chat "$ALIAS" >/dev/null 2>&1 || true   # cooldown 30s + host next_retry_after ~+90s
sleep 31
B_BEFORE=$(mock_count "$MOCK_B")
chat "$ALIAS" >/dev/null 2>&1 || true   # expiry evaluation -> quota gate
B_CALLS=$(( $(mock_count "$MOCK_B") - B_BEFORE ))
if [ "$B_CALLS" -eq 0 ]; then
	ok "P2-R6 quota gate held the probe while auth unavailable ($B_CALLS upstream calls)"
else
	bad "P2-R6 quota gate held the probe" "upstream calls=$B_CALLS want 0"
fi
# Recovery: outlast the host-side next_retry_after (~90s), then clear the
# upstream throttle + host quota state. NOTE ordering matters: resetting
# quota while the throttle is still on lets the next expiry evaluation
# admit a probe that fails again (correct Phase-2 semantics — the auth
# list never clears cooldown, only a probe success does).
throttle "$MOCK_B" pb-key-1 0
sleep 95                                # past host next_retry_after (+90s)
reset_all_cooldowns
sleep 33                                # past any remaining plugin backoff step
chat "$ALIAS"
if [ "$CHAT_STATUS" = 200 ] && echo "$CHAT_BODY" | grep -q "UPSTREAM=mock-provider-b"; then
	ok "P2-R6b post-hold probe restores provider-b"
else
	bad "P2-R6b post-hold probe restores provider-b" "status=$CHAT_STATUS body=$(echo "$CHAT_BODY" | head -c 160)"
fi

# ---- P2-R7: usage accounting — no double count --------------------------------
# One alias chat == exactly one upstream execution on the serving credential:
# the router terminates the outer request, the nested host.model.execute is
# the only counter that moves.
AUTH_BEFORE=$(auth_entry "provider-hub-provider-b")
SUCC_BEFORE=$(echo "$AUTH_BEFORE" | jq -r '.success // 0')
RR_BEFORE=$(echo "$AUTH_BEFORE" | jq -r '.recent_requests | length // 0')
chat "$ALIAS" >/dev/null 2>&1
AUTH_AFTER=$(auth_entry "provider-hub-provider-b")
SUCC_AFTER=$(echo "$AUTH_AFTER" | jq -r '.success // 0')
RR_AFTER=$(echo "$AUTH_AFTER" | jq -r '.recent_requests | length // 0')
D_SUCC=$((SUCC_AFTER - SUCC_BEFORE)); D_RR=$((RR_AFTER - RR_BEFORE))
if [ "$D_SUCC" -le 1 ] && [ "$D_RR" -le 1 ]; then
	ok "P2-R7 no usage double-count (success +$D_SUCC, recent_requests +$D_RR)"
else
	bad "P2-R7 no usage double-count" "success +$D_SUCC, recent_requests +$D_RR"
fi

# ---- P2-R8: stream_read pull-rate ---------------------------------------------
# stream_reads counts host.model.stream_read calls. A 4-chunk mock stream
# should cost ~5 reads (chunks + done); a busy-poll bridge would inflate
# this into the hundreds per stream.
SR_BEFORE=$(status_json | jq -r '.routing.stream_reads // 0')
stream "$ALIAS_STREAM" >/dev/null 2>&1
sleep 0.5
SR_AFTER=$(status_json | jq -r '.routing.stream_reads // 0')
D_SR=$((SR_AFTER - SR_BEFORE))
if [ "$D_SR" -gt 0 ] && [ "$D_SR" -le 30 ]; then
	ok "P2-R8 stream_read pull-rate sane (delta=$D_SR reads/stream)"
else
	bad "P2-R8 stream_read pull-rate sane" "delta=$D_SR reads/stream — busy-poll red flag"
fi

echo
echo "=== routing phase-2 summary ==="
for r in "${RESULTS[@]}"; do echo "$r"; done
echo "pass=$PASS fail=$FAIL skip=$SKIP"
[ "$FAIL" = 0 ]

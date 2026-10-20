#!/usr/bin/env bash
# stability.sh — Phase-2 Milestone-4 reliability & concurrency matrix (E1–E17)
# for the provider-hub production plugin.
#
# Requires: curl, jq, a RUNNING stack left up by run_poc.sh --keep-up:
#   host :18317 + mocks :9901/:9902, production provider-hub .so staged.
# Env: HOST_PORT (18317), MOCK_A/MOCK_B, CLIENT_KEY, MGMT_KEY, AUTH_DIR,
#      RUNTIME_DIR, RUNTIME_POLL (60), STABILITY_STOP_STACK (default 0 —
#      test-state cleanup always runs; set 1 to also stop host+mocks).
#
# The script has its own cleanup (trap EXIT): fixture auth files, debug
# throttles, UI-created instances and host cooldowns are always removed —
# it never leaves test state behind even on failure/interrupt.
set -uo pipefail

POC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOST_PORT="${HOST_PORT:-18317}"
HOST="http://127.0.0.1:${HOST_PORT}"
MOCK_A="${MOCK_A:-http://127.0.0.1:9901}"
MOCK_B="${MOCK_B:-http://127.0.0.1:9902}"
CLIENT_KEY="${CLIENT_KEY:-poc-client-key}"
MGMT_KEY="${MGMT_KEY:-poc-mgmt-key}"
AUTH_DIR="${AUTH_DIR:-$POC_ROOT/runtime/auth}"
RUNTIME_DIR="${RUNTIME_DIR:-$POC_ROOT/runtime}"
RUNTIME_POLL="${RUNTIME_POLL:-60}"
MGMT="$HOST/v0/management/plugins/provider-hub"
WORK="${WORK_DIR:-/tmp/opencode/poc-stability}"
FIXTURE_FILE="provider-hub-stabfx.json"

PASS=0; FAIL=0; SKIP=0
declare -a RESULTS=()
ok()   { PASS=$((PASS+1));  RESULTS+=("PASS  $1"); echo "PASS  $1"; }
bad()  { FAIL=$((FAIL+1));  RESULTS+=("FAIL  $1${2:+ — $2}"); echo "FAIL  $1${2:+ — $2}"; }
skip() { SKIP=$((SKIP+1));  RESULTS+=("SKIP  $1${2:+ — $2}"); echo "SKIP  $1${2:+ — $2}"; }

# gcount is grep -c with a guaranteed plain numeric result: `grep -c ||
# echo 0` prints "0" twice when there are no matches (grep already prints
# 0 and exits 1), which breaks arithmetic contexts under `set -u`.
gcount() { local n; n=$(grep -c "$@" 2>/dev/null) || n=0; echo "${n:-0}"; }

# ---------- helpers -----------------------------------------------------------

# chat_once <model> <out-file> [extra-json] -> prints http code; body to file.
chat_once() {
	local model="$1" out="$2" extra="${3:-}"
	local payload
	[ -z "$extra" ] && extra='{}'
	payload=$(jq -nc --arg m "$model" --argjson e "$extra" \
		'{model:$m,messages:[{role:"user",content:"hi"}]} + $e')
	curl -sS -o "$out" -w '%{http_code}' --max-time 45 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
		-d "$payload" 2>/dev/null || echo "000"
}

# stream_once <model> <out-file> [extra-json] -> prints http code (-N, SSE).
stream_once() {
	local model="$1" out="$2" extra="${3:-{}}"
	local payload
	payload=$(jq -nc --arg m "$model" --argjson e "$extra" \
		'{model:$m,messages:[{role:"user",content:"hi"}],stream:true} + $e')
	curl -sS -N -o "$out" -w '%{http_code}' --max-time 45 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
		-d "$payload" 2>/dev/null || echo "000"
}

dcount()    { curl -fsS --max-time 5 "$1/__debug/requests" 2>/dev/null | jq 'length' 2>/dev/null || echo 0; }
dreset()    { curl -fsS --max-time 5 -X POST "$1/__debug/reset" >/dev/null 2>&1 || true; }
dkeys()     { curl -fsS --max-time 5 "$1/__debug/requests" 2>/dev/null | jq -r '.[].auth' 2>/dev/null; }
dstatuses() { curl -fsS --max-time 5 "$1/__debug/requests" 2>/dev/null | jq -r '.[].status' 2>/dev/null; }
models_list() { curl -sS --max-time 10 "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" 2>/dev/null; }
open_streams() { curl -fsS --max-time 5 "$1/__debug/open_streams" 2>/dev/null | jq -r '.open_streams // 9' 2>/dev/null || echo 9; }
throttle()  { curl -fsS --max-time 5 -X POST "$1/__debug/throttle" -H 'Content-Type: application/json' \
	-d "{\"key\":\"$2\",\"status\":$3}" >/dev/null 2>&1 || true; }

json_has_model() {
	echo "$1" | jq -e --arg m "$2" '[.. | objects | select(has("id")) | .id] + [.data[]?.name // empty] | index($m) != null' >/dev/null 2>&1
}

# wait_open_streams <mock> <limit-s>: poll until open_streams==0.
wait_open_streams() {
	local mock="$1" limit="$2" o=9
	for _ in $(seq 1 "$limit"); do
		o=$(open_streams "$mock")
		[ "$o" = 0 ] && return 0
		sleep 1
	done
	echo "$o" > "$WORK/.last-open"
	return 1
}

# del_auth_file unregisters + removes a credential file (plain rm alone is
# re-materialized by the host — same trick as integration.sh).
del_auth_file() {
	curl -sS --max-time 10 -o /dev/null -X DELETE \
		"$HOST/v0/management/auth-files?name=$1" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null || true
	rm -f "$AUTH_DIR/$1"
}

# reset_all_cooldowns clears per-auth quota/cooldown state left by forced
# 429/5xx fixtures so later tests start clean.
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

mgmt_del_instance() { # best-effort instance delete
	curl -sS --max-time 10 -o /dev/null -X DELETE "$MGMT/instances?id=$1" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null || true
}

panics() { local n; n=$(grep -ci 'panic' "$RUNTIME_DIR/host.log" 2>/dev/null) || n=0; echo "${n:-0}"; }

cleanup() {
	echo "[stability] cleanup: fixtures/throttles/instances/cooldowns"
	for id in ui-added ui-rot ui-keep ssrf-t15; do mgmt_del_instance "$id"; done
	for f in "$FIXTURE_FILE" provider-hub-streamslow.json provider-hub-streamerr.json \
		provider-hub-ollama-cloud-key-3.json; do
		del_auth_file "$f"
	done
	throttle "$MOCK_A" all 0; throttle "$MOCK_B" all 0
	for k in oc-key-1 oc-key-2 oc-key-3 pb-key-1 on-key-1 ui-key-1 rot-key-1 rot-key-2 ui-keep-1; do
		throttle "$MOCK_A" "$k" 0; throttle "$MOCK_B" "$k" 0
	done
	for m in m-flap; do
		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/remove_model" \
			-H 'Content-Type: application/json' -d "{\"name\":\"$m\"}" >/dev/null 2>&1 || true
		curl -fsS --max-time 5 -X POST "$MOCK_B/__debug/remove_model" \
			-H 'Content-Type: application/json' -d "{\"name\":\"$m\"}" >/dev/null 2>&1 || true
	done
	curl -fsS --max-time 5 -X POST "$MOCK_B/__debug/remove_model" \
		-H 'Content-Type: application/json' -d '{"name":"m-slow"}' >/dev/null 2>&1 || true
	reset_all_cooldowns
	[ "${STABILITY_STOP_STACK:-0}" = 1 ] && {
		"$POC_ROOT/host/start_host.sh" stop >/dev/null 2>&1 || true
		pkill -x mock-upstream 2>/dev/null || true
	}
}
trap cleanup EXIT

mkdir -p "$WORK"; rm -f "$WORK"/*.json "$WORK"/*.code "$WORK"/*.ms 2>/dev/null || true

echo "=================================================================="
echo " provider-hub STABILITY (Milestone 4) — host=$HOST mocks=$MOCK_A,$MOCK_B"
echo "=================================================================="

# ---------- S0 gate ------------------------------------------------------------

if ! curl -fsS --max-time 5 "$MOCK_A/healthz" >/dev/null 2>&1 \
	|| ! curl -fsS --max-time 5 "$MOCK_B/healthz" >/dev/null 2>&1; then
	bad "S0 mocks" "mock upstreams unreachable — start stack with run_poc.sh --keep-up"
	printf '%s\n' "${RESULTS[@]}"; exit 1
fi
if ! curl -fsS --max-time 5 -o /dev/null "$HOST/healthz" 2>/dev/null; then
	bad "S0 host" "host :$HOST_PORT unreachable — aborting"
	printf '%s\n' "${RESULTS[@]}"; exit 1
fi
ok "S0 host + mocks healthy"

# Plugin loaded? Poll for hub models.
PLUGIN_OK=0; MODELS_JSON=""
for _ in $(seq 1 30); do
	MODELS_JSON=$(models_list)
	if json_has_model "$MODELS_JSON" "ollama-cloud/m1" && json_has_model "$MODELS_JSON" "provider-b/m1"; then
		PLUGIN_OK=1; break
	fi
	[ ! -f "$RUNTIME_DIR/plugins/provider-hub.so" ] && break
	sleep 1
done
if [ "$PLUGIN_OK" != 1 ]; then
	bad "S0 plugin models" "provider-hub models absent — aborting (is the production .so staged?)"
	printf '%s\n' "${RESULTS[@]}"; exit 1
fi
ok "S0 production plugin serving ollama-cloud + provider-b models"

# Management API gate (all E13-E17 need it).
MGMT_CODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
	"$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
[ "$MGMT_CODE" = "200" ] && ok "S0 management API live" || { skip "S0 management API" "GET /instances -> $MGMT_CODE"; }

# Fixture credential: oc-key-3 carries every failure-fixture model (file-drop
# widening, same mechanism T7/T13b use). All fixture names bypass the mock's
# model gate.
cat > "$AUTH_DIR/$FIXTURE_FILE" <<'EOF'
{"kind":"provider-hub","type":"provider-hub","instance":"ollama-cloud","upstream_key":"oc-key-3","name":"stab-fx","models":["m-stream-slow","m-slow","m-hang","m-empty","m-stream-hang0","m-stream-invalid","m-stream-partial","m-stream-disconnect","m-status-500","m-status-502","m-status-503","m-429"]}
EOF
FXOK=0
for _ in $(seq 1 "$RUNTIME_POLL"); do
	MODELS_JSON=$(models_list)
	if json_has_model "$MODELS_JSON" "ollama-cloud/m-stream-partial"; then FXOK=1; break; fi
	sleep 1
done
if [ "$FXOK" = 1 ]; then
	ok "S0 fixture credential published failure models"
else
	bad "S0 fixture credential" "fixture models never published — aborting E4-E11"
fi

reset_all_cooldowns
PANICS_0=$(panics)

# ---------- E1 50 concurrent requests -----------------------------------------

dreset "$MOCK_A"; dreset "$MOCK_B"
mkdir -p "$WORK/e1"
for i in $(seq 1 50); do
	if [ $((i % 2)) -eq 0 ]; then M="provider-b/m1"; else M="ollama-cloud/m1"; fi
	(curl -sS -o "$WORK/e1/body-$i.json" -w '%{http_code} %{time_total}' --max-time 45 \
		-X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
		-d "{\"model\":\"$M\",\"messages\":[{\"role\":\"user\",\"content\":\"hi $i\"}]}" \
		> "$WORK/e1/out-$i" 2>/dev/null) &
done
wait
C200=$(grep -l '^200 ' "$WORK"/e1/out-* 2>/dev/null | wc -l)
C5XX=$(grep -lE '^5[0-9][0-9] ' "$WORK"/e1/out-* 2>/dev/null | wc -l)
C000=$(grep -l '^000 ' "$WORK"/e1/out-* 2>/dev/null | wc -l)
awk '{print $2*1000}' "$WORK"/e1/out-* 2>/dev/null | sort -n > "$WORK/e1/ms"
P50=$(awk 'NR==int((NR*0+25))' "$WORK/e1/ms" 2>/dev/null); P50=$(sed -n '25p' "$WORK/e1/ms")
PMAX=$(tail -1 "$WORK/e1/ms")
CROSS=0
for i in $(seq 1 50); do
	if [ $((i % 2)) -eq 0 ]; then
		grep -q 'UPSTREAM=mock-provider-b' "$WORK/e1/body-$i.json" 2>/dev/null || CROSS=$((CROSS+1))
	else
		grep -q 'UPSTREAM=mock-ollama-cloud' "$WORK/e1/body-$i.json" 2>/dev/null || CROSS=$((CROSS+1))
	fi
done
sleep 0.5
NA=$(dcount "$MOCK_A"); NB=$(dcount "$MOCK_B")
KEYA_PB=$(dkeys "$MOCK_A" | grep -c 'pb-' 2>/dev/null || true); KEYA_PB=${KEYA_PB:-0}
KEYB_OC=$(dkeys "$MOCK_B" | grep -cE 'oc-|on-|ui-|rot-' 2>/dev/null || true); KEYB_OC=${KEYB_OC:-0}
if [ "$C200" = 50 ] && [ "$C5XX" = 0 ] && [ "$C000" = 0 ]; then
	ok "E1 50 concurrent -> all 200, zero 5xx/timeout (p50=${P50}ms max=${PMAX}ms)"
else
	bad "E1 concurrency" "200=$C200 5xx=$C5XX 000=$C000 of 50 (p50=${P50}ms max=${PMAX}ms)"
fi
if [ "$CROSS" = 0 ] && [ "$KEYA_PB" = 0 ] && [ "$KEYB_OC" = 0 ] && [ "$NA" -ge 20 ] && [ "$NB" -ge 20 ]; then
	ok "E1b no cross-leak (A=$NA oc/on-keys only, B=$NB pb-keys only)"
else
	bad "E1b cross-leak" "mismatched-bodies=$CROSS pb-on-A=$KEYA_PB oc-on-B=$KEYB_OC A=$NA B=$NB"
fi

# ---------- E2 10 concurrent streams ------------------------------------------

mkdir -p "$WORK/e2"
for i in $(seq 1 10); do
	(stream_once "ollama-cloud/m1" "$WORK/e2/s-$i.sse" > "$WORK/e2/code-$i") &
done
wait
DONE_N=$(grep -l 'data: \[DONE\]' "$WORK"/e2/s-*.sse 2>/dev/null | wc -l)
wait_open_streams "$MOCK_A" 8 && DRAINED=1 || DRAINED=0
if [ "$DONE_N" = 10 ]; then
	ok "E2 10 concurrent streams all completed ([DONE] x10)"
else
	bad "E2 concurrent streams" "only $DONE_N/10 saw [DONE]"
fi
if [ "$DRAINED" = 1 ]; then
	ok "E2b mock open_streams drained to 0 after 10 streams"
else
	bad "E2b stream leak" "open_streams=$(cat "$WORK/.last-open") after 8s"
fi

# ---------- E3 client disconnect mid-stream ------------------------------------

for i in $(seq 1 5); do
	(timeout 2 curl -sS -N -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
		-d '{"model":"ollama-cloud/m-stream-slow","stream":true,"messages":[{"role":"user","content":"abort"}]}' \
		> "$WORK/e3-abort-$i.out" 2>/dev/null || true) &
done
wait
wait_open_streams "$MOCK_A" 5 && DRAINED=1 || DRAINED=0
if [ "$DRAINED" = 1 ]; then
	ok "E3 5 aborted clients -> upstream streams closed <=5s"
else
	bad "E3 abort drain" "open_streams=$(cat "$WORK/.last-open") 5s after abort"
fi

# ---------- E4 slow upstream ----------------------------------------------------

START=$(date +%s%N)
RESP=$(stream_once "ollama-cloud/m-slow" "$WORK/e4.sse")
ELAPSED=$(( ($(date +%s%N) - START) / 1000000 ))
CHUNKS=$(gcount 'SLOW_' "$WORK/e4.sse")
if [ "$CHUNKS" -ge 9 ] && grep -q 'data: \[DONE\]' "$WORK/e4.sse"; then
	ok "E4 slow upstream (300ms/chunk) -> $CHUNKS chunks + [DONE] in ${ELAPSED}ms (http=$RESP)"
else
	bad "E4 slow upstream" "chunks=$CHUNKS elapsed=${ELAPSED}ms http=$RESP"
fi

# ---------- E5 hung upstream ----------------------------------------------------

curl -sS -o /dev/null --max-time 8 -X POST "$HOST/v1/chat/completions" \
	-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
	-d '{"model":"ollama-cloud/m-hang","messages":[{"role":"user","content":"hi"}]}' 2>/dev/null
HANG_RC=$?
wait_open_streams "$MOCK_A" 8 && DRAINED=1 || DRAINED=0
C=$(chat_once "ollama-cloud/m1" "$WORK/e5-after.json")
STILL=$(gcount 'MARKER_OK' "$WORK/e5-after.json")
if [ "$HANG_RC" = 28 ] && [ "$DRAINED" = 1 ] && [ "$C" = 200 ] && [ "$STILL" -ge 1 ]; then
	ok "E5 hung upstream: client timed out (rc=28), conn released, host still serves (m1 -> $C)"
else
	bad "E5 hung upstream" "curl_rc=$HANG_RC (want 28) drained=$DRAINED after-call=$C marker=$STILL"
fi
# Stream-path hung: silent stream open, client abort releases it.
timeout 2 curl -sS -N -X POST "$HOST/v1/chat/completions" \
	-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
	-d '{"model":"ollama-cloud/m-stream-hang0","stream":true,"messages":[{"role":"user","content":"hi"}]}' \
	> "$WORK/e5b.out" 2>/dev/null || true
wait_open_streams "$MOCK_A" 8 && DRAINED=1 || DRAINED=0
if [ "$DRAINED" = 1 ]; then
	ok "E5b hung SSE stream: abort releases upstream conn"
else
	bad "E5b hung stream" "open_streams=$(cat "$WORK/.last-open") 8s after abort"
fi

# ---------- E6 upstream 429 ----------------------------------------------------

# E6a (T5 regression): one key pinned to 429 -> the host cools it down
# and retries on the remaining credentials. A burst of 8 makes a
# round-robin hit on the throttled key certain, unlike a single call.
dreset "$MOCK_A"
throttle "$MOCK_A" oc-key-1 429
for i in $(seq 1 8); do chat_once "ollama-cloud/m1" "$WORK/e6a-$i.json" > /dev/null; done
throttle "$MOCK_A" oc-key-1 0
sleep 0.3
ALL200=1
for i in $(seq 1 8); do
	grep -q 'MARKER_OK' "$WORK/e6a-$i.json" 2>/dev/null || ALL200=0
done
S429=$(dstatuses "$MOCK_A" | grep -c '^429' 2>/dev/null || true); S429=${S429:-0}
SEEN_KEYS=$(dkeys "$MOCK_A" | sort -u | tr '\n' ' ')
NKEYS=$(echo "$SEEN_KEYS" | tr ' ' '\n' | grep -c . || true); NKEYS=${NKEYS:-0}
if [ "$ALL200" = 1 ] && [ "$S429" -ge 1 ] && [ "$NKEYS" -ge 2 ]; then
	ok "E6a pinned 429 on oc-key-1 -> all 8 retried to other credentials (upstream429s=$S429 keys=[$SEEN_KEYS])"
else
	bad "E6a 429 failover" "all200=$ALL200 s429=$S429 keys=[$SEEN_KEYS]"
fi
reset_all_cooldowns

# E6b: BOTH keys throttled -> conductor exhausted -> clean client error.
dreset "$MOCK_A"
throttle "$MOCK_A" all 429
START=$(date +%s%N)
C=$(chat_once "ollama-cloud/m1" "$WORK/e6b.json")
ELAPSED=$(( ($(date +%s%N) - START) / 1000000 ))
throttle "$MOCK_A" all 0
BODY=$(cat "$WORK/e6b.json" 2>/dev/null)
if [ "$C" != "200" ] && [ "$C" != "000" ] && [ "$ELAPSED" -lt 20000 ] \
	&& echo "$BODY" | grep -q '"error"'; then
	ok "E6b both keys 429 -> exhausted error http=$C in ${ELAPSED}ms (no hang)"
else
	bad "E6b exhausted" "http=$C elapsed=${ELAPSED}ms body=$(echo "$BODY" | head -c 120)"
fi
reset_all_cooldowns

# ---------- E7 upstream 5xx ----------------------------------------------------

# E7a: one key pinned to 503 -> retries succeed on the other key.
dreset "$MOCK_A"
throttle "$MOCK_A" oc-key-1 503
for i in $(seq 1 8); do chat_once "ollama-cloud/m1" "$WORK/e7a-$i.json" > /dev/null; done
throttle "$MOCK_A" oc-key-1 0
sleep 0.3
ALL200=1
for i in $(seq 1 8); do
	grep -q 'MARKER_OK' "$WORK/e7a-$i.json" 2>/dev/null || ALL200=0
done
S503=$(dstatuses "$MOCK_A" | grep -c '^503' 2>/dev/null || true); S503=${S503:-0}
if [ "$ALL200" = 1 ] && [ "$S503" -ge 1 ]; then
	ok "E7a pinned 503 on oc-key-1 -> all 8 retried to healthy key (upstream 503s=$S503)"
else
	bad "E7a 503 retry" "all200=$ALL200 upstream503s=$S503 keys=[$(dkeys "$MOCK_A" | sort -u | tr '\n' ' ')]"
fi
reset_all_cooldowns

# E7b: every key 503 -> clean error envelope, no raw upstream body.
dreset "$MOCK_A"
throttle "$MOCK_A" all 503
START=$(date +%s%N)
C=$(chat_once "ollama-cloud/m1" "$WORK/e7b.json")
ELAPSED=$(( ($(date +%s%N) - START) / 1000000 ))
throttle "$MOCK_A" all 0
BODY=$(cat "$WORK/e7b.json" 2>/dev/null)
# Envelope must be ours (provider-hub prefix, upstream status surfaced);
# upstream error.message may be quoted back by sanitizeUpstreamError —
# that is by design. What must never leak is credential material or
# non-JSON upstream internals (HTML dumps, etc).
if [ "$C" = "503" ] && [ "$ELAPSED" -lt 20000 ] && echo "$BODY" | grep -q 'provider-hub:' \
	&& echo "$BODY" | grep -q '503' \
	&& ! echo "$BODY" | grep -qE 'oc-key|pb-key|on-key|Bearer|<html'; then
	ok "E7b all keys 503 -> sanitized error envelope http=$C in ${ELAPSED}ms (no key/raw-body leak)"
else
	bad "E7b 503 exhausted" "http=$C elapsed=${ELAPSED}ms body=$(echo "$BODY" | head -c 140)"
fi
S503=$(dstatuses "$MOCK_A" | grep -c '^503' 2>/dev/null || true); S503=${S503:-0}
reset_all_cooldowns

# E7c: stream-open 502 maps to an error envelope (no body chunks emitted).
C=$(stream_once "ollama-cloud/m-status-502" "$WORK/e7c.sse")
if [ "$C" != "200" ] && [ "$C" != "000" ]; then
	ok "E7c stream-open 502 -> http=$C envelope error"
else
	bad "E7c stream 502" "http=$C"
fi
reset_all_cooldowns

# ---------- E8 abrupt disconnect mid-stream -------------------------------------

START=$(date +%s%N)
stream_once "ollama-cloud/m-stream-disconnect" "$WORK/e8.sse" >/dev/null
ELAPSED=$(( ($(date +%s%N) - START) / 1000000 ))
OUT=$(cat "$WORK/e8.sse" 2>/dev/null)
if echo "$OUT" | grep -q 'PARTIAL_OK' && echo "$OUT" | grep -q '"error"' \
	&& ! echo "$OUT" | grep -q 'data: \[DONE\]'; then
	ok "E8 abrupt disconnect -> partial chunk + error frame, no [DONE] (${ELAPSED}ms)"
else
	bad "E8 disconnect" "out=$(echo "$OUT" | tr '\n' ' ' | head -c 160)"
fi
wait_open_streams "$MOCK_A" 8 && ok "E8b upstream conn released" \
	|| bad "E8b stream leak" "open_streams=$(cat "$WORK/.last-open")"

# ---------- E9 invalid SSE frame ------------------------------------------------

PANICS_PRE=$(panics)
stream_once "ollama-cloud/m-stream-invalid" "$WORK/e9.sse" >/dev/null
OUT=$(cat "$WORK/e9.sse" 2>/dev/null)
C2=$(chat_once "ollama-cloud/m1" "$WORK/e9-after.json")
if echo "$OUT" | grep -q 'malformed data frame' && ! echo "$OUT" | grep -q 'data: \[DONE\]' \
	&& [ "$(panics)" = "$PANICS_PRE" ] && [ "$C2" = "200" ]; then
	ok "E9 malformed SSE frame -> verbatim + error close, no panic, host healthy"
else
	bad "E9 invalid frame" "out=$(echo "$OUT" | tr '\n' ' ' | head -c 140) panics=$(panics) after=$C2"
fi

# ---------- E10 partial SSE -----------------------------------------------------

START=$(date +%s%N)
stream_once "ollama-cloud/m-stream-partial" "$WORK/e10.sse" >/dev/null
ELAPSED=$(( ($(date +%s%N) - START) / 1000000 ))
OUT=$(cat "$WORK/e10.sse" 2>/dev/null)
if echo "$OUT" | grep -q 'truncated mid-frame' && ! echo "$OUT" | grep -q 'data: \[DONE\]' \
	&& [ "$ELAPSED" -lt 10000 ]; then
	ok "E10 truncated SSE EOF -> fragment + error close in ${ELAPSED}ms (no hang)"
else
	bad "E10 partial frame" "elapsed=${ELAPSED}ms out=$(echo "$OUT" | tr '\n' ' ' | head -c 140)"
fi

# ---------- E11 empty upstream body ----------------------------------------------

C=$(chat_once "ollama-cloud/m-empty" "$WORK/e11.json")
BODY=$(cat "$WORK/e11.json" 2>/dev/null)
if [ "$C" = "502" ] && echo "$BODY" | grep -q 'empty body'; then
	ok "E11 empty 200 body -> 502 upstream_error (no fake success)"
else
	bad "E11 empty body" "http=$C body=$(echo "$BODY" | head -c 140)"
fi
C=$(chat_once "ollama-cloud/m1" "$WORK/e11-after.json")
[ "$C" = "200" ] && ok "E11b host still serves after empty-body error" \
	|| bad "E11b host degraded" "m1 -> $C"

# ---------- E12 duplicate upstream model names ----------------------------------

dreset "$MOCK_A"; dreset "$MOCK_B"
A_OK=$(chat_once "ollama-cloud/m1" "$WORK/e12a.json")
B_OK=$(chat_once "provider-b/m1" "$WORK/e12b.json")
sleep 0.3
if grep -q 'UPSTREAM=mock-ollama-cloud' "$WORK/e12a.json" \
	&& grep -q 'UPSTREAM=mock-provider-b' "$WORK/e12b.json" \
	&& ! dkeys "$MOCK_A" | grep -q 'pb-' && ! dkeys "$MOCK_B" | grep -q 'oc-'; then
	ok "E12 duplicate upstream name m1 routed per-instance (A=$A_OK B=$B_OK, no key leak)"
else
	bad "E12 dup model names" "A=$A_OK B=$B_OK keysA=[$(dkeys "$MOCK_A" | sort -u | tr '\n' ' ')] keysB=[$(dkeys "$MOCK_B" | sort -u | tr '\n' ' ')]"
fi

# ---------- E13 provider removal during active stream --------------------------

if [ "$MGMT_CODE" = "200" ]; then
	curl -fsS --max-time 5 -X POST "$MOCK_B/__debug/add_key" \
		-H 'Content-Type: application/json' -d '{"key":"ui-key-1"}' >/dev/null 2>&1
	curl -fsS --max-time 5 -X POST "$MOCK_B/__debug/remove_model" \
		-H 'Content-Type: application/json' -d '{"name":"m-slow"}' >/dev/null 2>&1
	curl -fsS --max-time 5 -X POST "$MOCK_B/__debug/add_model" \
		-H 'Content-Type: application/json' -d '{"name":"m-slow"}' >/dev/null 2>&1
	CI=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 15 \
		-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
		-H 'Content-Type: application/json' \
		-d '{"id":"ui-added","adapter":"openai-compat","base-url":"http://127.0.0.1:9902","keys":["ui-key-1"],"models":["m-slow"],"allow-private-upstream":true,"refresh-interval":"30s"}' 2>/dev/null)
	if [ "$CI" != "201" ]; then
		bad "E13 create ui-added" "http=$CI"
	else
		PUB=0
		for _ in $(seq 1 "$RUNTIME_POLL"); do
			if json_has_model "$(models_list)" "ui-added/m-slow"; then PUB=1; break; fi
			sleep 1
		done
		if [ "$PUB" != 1 ]; then
			bad "E13 publish" "ui-added/m-slow never published"
		else
			(stream_once "ui-added/m-slow" "$WORK/e13.sse" > "$WORK/e13.code") &
			CURL_PID=$!
			# Wait until the stream is actually mid-flight.
			for _ in 1 2 3 4 5 6 7 8 9 10; do
				grep -q 'SLOW_0' "$WORK/e13.sse" 2>/dev/null && break
				sleep 0.4
			done
			DC=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
				-X DELETE "$MGMT/instances?id=ui-added" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
			wait "$CURL_PID" 2>/dev/null
			OUT=$(cat "$WORK/e13.sse" 2>/dev/null)
			TERM=0
			echo "$OUT" | grep -q 'data: \[DONE\]' && TERM=1
			echo "$OUT" | grep -q '"error"' && TERM=1
			if [ "$DC" = "200" ] && [ "$TERM" = 1 ]; then
				WHAT="completed"
				echo "$OUT" | grep -q '"error"' && WHAT="error-close"
				ok "E13 DELETE during stream -> stream ended ($WHAT); observed $(echo "$OUT" | gcount 'SLOW_') chunks"
			else
				bad "E13 delete+stream" "delete=$DC terminated=$TERM out=$(echo "$OUT" | tr '\n' ' ' | head -c 120)"
			fi
			# New request must fail (instance gone).
			GONE=0
			for _ in $(seq 1 20); do
				C=$(chat_once "ui-added/m-slow" "$WORK/e13-after.json")
				[ "$C" != "200" ] && { GONE=1; break; }
				sleep 1
			done
			[ "$GONE" = 1 ] && ok "E13b post-delete request rejected (http=$C)" \
				|| bad "E13b deleted instance still serving" "http=200"
		fi
	fi
	mgmt_del_instance ui-added
else
	skip "E13 provider removal during stream" "no management API"
fi

# ---------- E14 credential rotation during requests -----------------------------

if [ "$MGMT_CODE" = "200" ]; then
	for k in rot-key-1 rot-key-2; do
		curl -fsS --max-time 5 -X POST "$MOCK_B/__debug/add_key" \
			-H 'Content-Type: application/json' -d "{\"key\":\"$k\"}" >/dev/null 2>&1
	done
	mgmt_del_instance ui-rot
	CI=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 15 \
		-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
		-H 'Content-Type: application/json' \
		-d '{"id":"ui-rot","adapter":"openai-compat","base-url":"http://127.0.0.1:9902","keys":["rot-key-1"],"models":["m1"],"allow-private-upstream":true,"refresh-interval":"30s"}' 2>/dev/null)
	if [ "$CI" != "201" ]; then
		bad "E14 create ui-rot" "http=$CI"
	else
		PUB=0
		for _ in $(seq 1 "$RUNTIME_POLL"); do
			if json_has_model "$(models_list)" "ui-rot/m1"; then PUB=1; break; fi
			sleep 1
		done
		if [ "$PUB" != 1 ]; then
			bad "E14 publish" "ui-rot/m1 never published"
		else
			dreset "$MOCK_B"
			mkdir -p "$WORK/e14"
			for i in $(seq 1 16); do
				(chat_once "ui-rot/m1" "$WORK/e14/b-$i.json" > "$WORK/e14/c-$i") &
			done
			# Rotate the keyset mid-burst: rot-key-1 -> rot-key-2.
			PU=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
				-X PUT "$MGMT/instances?id=ui-rot" -H "Authorization: Bearer $MGMT_KEY" \
				-H 'Content-Type: application/json' -d '{"keys":["rot-key-2"]}' 2>/dev/null)
			wait
			# Poll until the rotated key actually serves: PUT returns as
			# soon as reconcile mints the new file, but the host's auth
			# index swap is asynchronous — a single immediate probe can
			# race it and land on the old (already pruned) credential.
			NEW_SEEN=0
			for _ in $(seq 1 15); do
				chat_once "ui-rot/m1" "$WORK/e14/post.json" > /dev/null
				if jq -r '.choices[0].message.content // ""' "$WORK/e14/post.json" 2>/dev/null | grep -q 'KEY=rot-\*\*\*2'; then
					NEW_SEEN=1; break
				fi
				sleep 1
			done
			sleep 0.3
			AUTHS=$(dkeys "$MOCK_B" | sort -u | tr '\n' ' ')
			OKS=$(grep -l 'MARKER_OK' "$WORK"/e14/b-*.json 2>/dev/null | wc -l)
			LEAK=0
			# maskKey renders "rot-key-1" as "rot-***1" — any other masked
			# name on this mock means credential material crossed instances.
			echo "$AUTHS" | tr ' ' '\n' | grep -vE '^(rot-\*\*\*[12]|pb-k\*\*\*1|ui-k\*\*\*1|$)' >/dev/null && LEAK=1
			if [ "$PU" = "200" ] && [ "$LEAK" = 0 ] && [ "$NEW_SEEN" = 1 ] && [ "$OKS" -ge 1 ]; then
				ok "E14 key rotation mid-burst: $OKS/16 ok, auths=[$AUTHS], new key serving (isolated to ui-rot)"
			else
				bad "E14 rotation" "put=$PU ok=$OKS auths=[$AUTHS] new_seen=$NEW_SEEN leak=$LEAK"
			fi
		fi
		mgmt_del_instance ui-rot
	fi
else
	skip "E14 credential rotation" "no management API"
fi

# ---------- E15 catalog refresh during execution --------------------------------

if [ "$MGMT_CODE" = "200" ]; then
	# on-key-1 is not pre-seeded on mock A (same T11 prerequisite) —
	# without it every ollama-native request is a 401 at upstream.
	curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/add_key" \
		-H 'Content-Type: application/json' -d '{"key":"on-key-1"}' >/dev/null 2>&1
	mkdir -p "$WORK/e15"
	for i in $(seq 1 12); do
		(chat_once "ollama-native/m1" "$WORK/e15/b-$i.json" > "$WORK/e15/c-$i") &
	done
	RFAIL=0
	for i in $(seq 1 20); do
		if [ $((i % 2)) -eq 0 ]; then ACT=add_model; else ACT=remove_model; fi
		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/$ACT" \
			-H 'Content-Type: application/json' -d '{"name":"m-flap"}' >/dev/null 2>&1
		RC=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 15 \
			-X POST "$MGMT/instances/refresh?id=ollama-native" \
			-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null)
		[ "$RC" = "200" ] || RFAIL=$((RFAIL+1))
	done
	wait
	OKS=$(grep -l 'MARKER_OK' "$WORK"/e15/b-*.json 2>/dev/null | wc -l)
	C2=$(chat_once "ollama-native/m1" "$WORK/e15-after.json")
	if [ "$RFAIL" = 0 ] && [ "$OKS" = 12 ] && [ "$C2" = "200" ]; then
		ok "E15 20 add/remove + refresh during 12 parallel requests: all 200, catalog consistent"
	else
		bad "E15 refresh during exec" "refresh_fails=$RFAIL ok=$OKS/12 after=$C2"
	fi
	curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/remove_model" \
		-H 'Content-Type: application/json' -d '{"name":"m-flap"}' >/dev/null 2>&1
	curl -sS --max-time 15 -o /dev/null -X POST "$MGMT/instances/refresh?id=ollama-native" \
		-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null || true
else
	skip "E15 catalog refresh during exec" "no management API"
fi

# ---------- E16 config reload during burst ----------------------------------------

if [ "$MGMT_CODE" = "200" ]; then
	SAVED_CFG=$(curl -sS --max-time 10 "$HOST/v0/management/plugins/provider-hub/config" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
	CFG_AT0=$(curl -sS --max-time 10 "$MGMT/status" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null \
		| jq -r '.configured_at // ""' 2>/dev/null)
	NEW_CFG=$(echo "$SAVED_CFG" | jq '.instances["ollama-cloud"]["refresh-interval"]="45s"' 2>/dev/null)
	PCODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
		-X PATCH "$HOST/v0/management/plugins/provider-hub/config" \
		-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' \
		-d "$NEW_CFG" 2>/dev/null)
	mkdir -p "$WORK/e16"
	for i in $(seq 1 12); do
		(chat_once "ollama-cloud/m1" "$WORK/e16/b-$i.json" > "$WORK/e16/c-$i") &
	done
	wait
	RECONF=0
	for _ in $(seq 1 20); do
		CFG_AT=$(curl -sS --max-time 10 "$MGMT/status" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null \
			| jq -r '.configured_at // ""' 2>/dev/null)
		[ -n "$CFG_AT" ] && [ "$CFG_AT" != "$CFG_AT0" ] && { RECONF=1; break; }
		sleep 1
	done
	OKS=$(grep -l 'MARKER_OK' "$WORK"/e16/b-*.json 2>/dev/null | wc -l)
	if [ "$PCODE" = "200" ] && [ "$RECONF" = 1 ] && [ "$OKS" = 12 ]; then
		ok "E16 config reload mid-burst: reconfigured, 12/12 requests passed"
	else
		bad "E16 reload mid-burst" "patch=$PCODE reconfigured=$RECONF ok=$OKS/12"
	fi
	# Restore the saved config.
	curl -sS --max-time 10 -o /dev/null -X PATCH "$HOST/v0/management/plugins/provider-hub/config" \
		-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' \
		-d "$SAVED_CFG" 2>/dev/null
else
	skip "E16 config reload" "no management API"
fi

# ---------- E17 restart scenarios -------------------------------------------------

if [ "$MGMT_CODE" = "200" ]; then
	# Prepare a managed instance + a disabled config-owned instance.
	for k in ui-keep-1; do
		curl -fsS --max-time 5 -X POST "$MOCK_B/__debug/add_key" \
			-H 'Content-Type: application/json' -d "{\"key\":\"$k\"}" >/dev/null 2>&1
	done
	mgmt_del_instance ui-keep
	CI=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 15 \
		-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
		-H 'Content-Type: application/json' \
		-d '{"id":"ui-keep","adapter":"openai-compat","base-url":"http://127.0.0.1:9902","keys":["ui-keep-1"],"models":["m1"],"allow-private-upstream":true,"refresh-interval":"30s"}' 2>/dev/null)
	PUB=0
	if [ "$CI" = "201" ]; then
		for _ in $(seq 1 "$RUNTIME_POLL"); do
			if json_has_model "$(models_list)" "ui-keep/m1"; then PUB=1; break; fi
			sleep 1
		done
	fi
	DIS=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
		-X POST "$MGMT/instances/disable?id=provider-b" -H "Authorization: Bearer $MGMT_KEY" \
		-H 'Content-Type: application/json' -d '{}' 2>/dev/null)
	if [ "$CI" != "201" ] || [ "$PUB" != 1 ] || [ "$DIS" != "200" ]; then
		bad "E17 setup" "create=$CI published=$PUB disable=$DIS"
	else
		# Restart the host mid-suite.
		"$POC_ROOT/host/start_host.sh" stop >/dev/null 2>&1
		if "$POC_ROOT/host/start_host.sh" -mode files -so "$RUNTIME_DIR/plugins/provider-hub.so" >/dev/null 2>&1; then
			BACK=0
			for _ in $(seq 1 "$RUNTIME_POLL"); do
				if json_has_model "$(models_list)" "ollama-cloud/m1"; then BACK=1; break; fi
				sleep 1
			done
			sleep 4  # let reconcile + managed-instance mint settle
			if [ "$BACK" != 1 ]; then
				bad "E17 restart" "plugin models absent after restart"
			else
				# (a) managed instance + minted creds still serve.
				CK=$(chat_once "ui-keep/m1" "$WORK/e17a.json")
				if [ "$CK" = "200" ] && grep -q 'MARKER_OK' "$WORK/e17a.json"; then
					ok "E17a restart: persisted managed instance + minted credential still serve"
				else
					bad "E17a restart managed serve" "http=$CK"
				fi
				# (b) disabled instance stays disabled across restart.
				PB_GONE=1
				json_has_model "$(models_list)" "provider-b/m1" && PB_GONE=0
				STILL_DISABLED=$(curl -sS --max-time 10 "$MGMT/instances" \
					-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null \
					| jq -r '[.instances[]? | select(.id=="provider-b") | .disabled] | .[0]' 2>/dev/null)
				if [ "$PB_GONE" = 1 ] && [ "$STILL_DISABLED" = "true" ]; then
					ok "E17b restart: disabled instance stays disabled (models retracted)"
				else
					bad "E17b disabled persistence" "models_gone=$PB_GONE disabled=$STILL_DISABLED"
				fi
				# Re-enable so later state is clean.
				curl -sS --max-time 10 -o /dev/null -X POST "$MGMT/instances/enable?id=provider-b" \
					-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null
			fi
		else
			bad "E17 restart" "start_host.sh failed"
		fi
		mgmt_del_instance ui-keep
	fi
	skip "E17c deleted instance revival" "covered by T15e family (integration.sh)"
else
	skip "E17 restart scenarios" "no management API"
fi

# ---------- panic sweep + summary -------------------------------------------------

PANICS_N=$(($(panics) - PANICS_0))
if [ "$PANICS_N" = 0 ]; then
	ok "S-final no plugin/host panic lines during suite"
else
	bad "S-final panics" "$PANICS_N new panic line(s) in host.log"
fi

echo
echo "============================== SUMMARY ============================"
printf '%s\n' "${RESULTS[@]}"
echo "-------------------------------------------------------------------"
echo "pass=$PASS fail=$FAIL skip=$SKIP"
[ "$FAIL" = 0 ]

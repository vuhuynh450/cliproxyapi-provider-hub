#!/usr/bin/env bash
# capability_routing.sh — Capability-aware routing E2E (adaptive/safe
# capability gate). Requires the POC stack up (run_poc.sh): host :18317,
# mocks :9901 (ollama-cloud + ollama-native) / :9902 (provider-b) and
# provider-hub .so >= 0.6.0 (mgmt target capability overrides).
#
# Env: HOST_PORT, MOCK_A (9901), MOCK_B (9902), CLIENT_KEY, MGMT_KEY.
#
# IMPORTANT — mock fixture note: the mock's /api/show unconditionally
# reports ["completion","tools","thinking","vision"] for every model, so a
# tags-level known-negative is flattened back to vision:true by the
# adapter's enrich pass (providers.ollamacloud: models[i].Capabilities.
# Vision |= caps["vision"]). The deterministic text-only target therefore
# pins an explicit RouteTarget override `vision:false` (SourceOverride —
# a known-negative), which exercises the same gate branch as a
# runtime-verified false. The /api/show fixture must be corrected before
# the tags-known-negative path can be tested end to end.
#
# Aliases (all created/deleted via the mgmt API):
#   e2e-cap       adaptive ctx+cap: T1 ollama-native/m-text vision:false
#                 (text-only), T2 provider-b/m1 vision:true.
#   e2e-cap-fail  adaptive cap, single text-only target -> 400.
#   e2e-cap-safe  safe cap: T1 provider-b/m1 (caps Unknown under
#                 openai-compat), T2 ollama-cloud/m2 vision:true.
#   coding-auto   config-owned legacy alias (no policies -> no gate).

set -uo pipefail

POC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOST_PORT="${HOST_PORT:-18317}"
HOST="http://127.0.0.1:${HOST_PORT}"
MGMT="$HOST/v0/management/plugins/provider-hub"
MOCK_A="${MOCK_A:-http://127.0.0.1:9901}"   # ollama-cloud + ollama-native
MOCK_B="${MOCK_B:-http://127.0.0.1:9902}"   # provider-b
CLIENT_KEY="${CLIENT_KEY:-poc-client-key}"
MGMT_KEY="${MGMT_KEY:-poc-mgmt-key}"

ALIAS="e2e-cap"
ALIAS_FAIL="e2e-cap-fail"
ALIAS_SAFE="e2e-cap-safe"
CANON="smart/$ALIAS"
QUALIFIED="ollama-cloud/smart/$ALIAS"

# 1x1 PNG as data URI — small enough to keep the token estimate tiny.
IMG_URI="data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

PASS=0; FAIL=0; SKIP=0
declare -a RESULTS=()
ok()   { PASS=$((PASS+1)); RESULTS+=("PASS  $1"); echo "PASS  $1"; }
bad()  { FAIL=$((FAIL+1)); RESULTS+=("FAIL  $1${2:+ — $2}"); echo "FAIL  $1${2:+ — $2}"; }
skip() { SKIP=$((SKIP+1)); RESULTS+=("SKIP  $1${2:+ — $2}"); echo "SKIP  $1${2:+ — $2}"; }

mgmt() { # mgmt <method> <path> [body]
	local method="$1" path="$2" body="${3:-}" out
	local args=(-sS -w $'\n%{http_code}' --max-time 15 -X "$method"
		"$MGMT$path" -H "Authorization: Bearer $MGMT_KEY")
	[ -n "$body" ] && args+=(-H "Content-Type: application/json" -d "$body")
	out=$(curl "${args[@]}" 2>/dev/null) || { M_STATUS=000; M_BODY="curl failed"; return; }
	M_STATUS="${out##*$'\n'}"
	M_BODY="${out%$'\n'*}"
}

chat() { # chat <model> [extra-json] ; sets $CHAT_STATUS / $CHAT_BODY
	local model="$1" extra="${2:-}" payload out
	payload=$(jq -cn --arg m "$model" --arg e "$extra" \
		'{model:$m, messages:[{role:"user",content:"hi"}]} + (if $e=="" then {} else ($e|fromjson) end)')
	out=$(curl -sS -w $'\n%{http_code}' --max-time 30 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H "Content-Type: application/json" \
		-d "$payload" 2>/dev/null) || { CHAT_STATUS=000; CHAT_BODY="curl failed"; return; }
	CHAT_STATUS="${out##*$'\n'}"
	CHAT_BODY="${out%$'\n'*}"
}

chat_img() { # chat_img <model> [stream?] ; sets $CHAT_STATUS / $CHAT_BODY
	local model="$1" extra="${2:-}" payload out
	payload=$(jq -cn --arg m "$model" --arg u "$IMG_URI" --arg e "$extra" \
		'{model:$m, messages:[{role:"user",content:[
			{type:"text",text:"what is in this image?"},
			{type:"image_url",image_url:{url:$u}}]}]}
		 + (if $e=="" then {} else ($e|fromjson) end)')
	out=$(curl -sS -w $'\n%{http_code}' --max-time 30 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H "Content-Type: application/json" \
		-d "$payload" 2>/dev/null) || { CHAT_STATUS=000; CHAT_BODY="curl failed"; return; }
	CHAT_STATUS="${out##*$'\n'}"
	CHAT_BODY="${out%$'\n'*}"
}

stream_img() { # stream_img <model> ; sets $STREAM_STATUS / $STREAM_BODY
	local model="$1" payload out
	payload=$(jq -cn --arg m "$model" --arg u "$IMG_URI" \
		'{model:$m, stream:true, messages:[{role:"user",content:[
			{type:"text",text:"what is in this image?"},
			{type:"image_url",image_url:{url:$u}}]}]}')
	out=$(curl -sS -N -w $'\n%{http_code}' --max-time 30 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H "Content-Type: application/json" \
		-d "$payload" 2>/dev/null) || { STREAM_STATUS=000; STREAM_BODY="curl failed"; return; }
	STREAM_STATUS="${out##*$'\n'}"
	STREAM_BODY="${out%$'\n'*}"
}

# req_count <mock-base> <body-regex> — recorded upstream chat requests.
req_count() {
	curl -fsS --max-time 5 "$1/__debug/requests" 2>/dev/null \
		| jq --arg n "$2" '[.[] | select(.path|test("chat/completions")) | select(.body|test($n))] | length'
}

mock_reset() { curl -fsS --max-time 5 -X POST "$1/__debug/reset" >/dev/null 2>&1; }
mock_add_key()   { curl -fsS --max-time 5 -X POST "$1/__debug/add_key" -H 'Content-Type: application/json' -d "{\"key\":\"$2\"}" >/dev/null 2>&1; }
mock_add_model() { curl -fsS --max-time 5 -X POST "$1/__debug/add_model" -H 'Content-Type: application/json' -d "$2" >/dev/null 2>&1; }
mock_del_model() { curl -fsS --max-time 5 -X POST "$1/__debug/remove_model" -H 'Content-Type: application/json' -d "{\"name\":\"$2\"}" >/dev/null 2>&1; }

models_list() { curl -fsS --max-time 10 "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" 2>/dev/null || echo '{}'; }
models_has()  { models_list | jq -e --arg m "$1" '[.data[]?.id] | index($m) != null' >/dev/null 2>&1; }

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

alias_event_field() { # last matching event field on an alias
	curl -sS --max-time 10 "$MGMT/routing" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null \
		| jq -r --arg a "$1" --arg e "$2" --arg f "$3" \
			'[.virtual_models[] | select(.alias==$a) | .recent_events[]? | select(.event==$e)] | last | .[$f] // ""'
}

cleanup() {
	for a in "$ALIAS" "$ALIAS_FAIL" "$ALIAS_SAFE" e2e-cap-legacy; do
		mgmt DELETE "/routing/aliases" "{\"alias\":\"$a\"}" >/dev/null 2>&1 || true
	done
	mock_del_model "$MOCK_A" m-text
	mock_del_model "$MOCK_A" m-vision
	mgmt PUT "/routing" '{"enabled":true}' >/dev/null 2>&1 || true
	reset_all_cooldowns >/dev/null 2>&1 || true
}
trap cleanup EXIT

# ---- sanity -----------------------------------------------------------------
if ! curl -fsS -o /dev/null --max-time 3 "$HOST/healthz" 2>/dev/null; then
	skip "ALL" "host not running on $HOST"; echo; echo "SUMMARY pass=$PASS fail=$FAIL skip=$SKIP"; exit 0
fi
mgmt GET "/status"
if ! echo "$M_BODY" | jq -e . >/dev/null 2>&1; then
	skip "ALL" "plugin /status unreachable"; echo; echo "SUMMARY pass=$PASS fail=$FAIL skip=$SKIP"; exit 0
fi

echo "=== capability-aware routing E2E ==="
reset_all_cooldowns
cleanup
mock_reset "$MOCK_A"; mock_reset "$MOCK_B"

# ---- C0 fixtures: on-key-1 + m-text/m-vision on the shared mock :9901 ---------
# ollama-native (hub-adapter ollamacloud) discovers the same mock catalog via
# /v1/models and maps capabilities from /api/tags.
mock_add_key "$MOCK_A" on-key-1
mock_add_model "$MOCK_A" '{"name":"m-text","capabilities":["completion","tools"]}'
mock_add_model "$MOCK_A" '{"name":"m-vision","capabilities":["completion","tools","vision"]}'
mgmt POST "/instances/refresh?id=ollama-native" '{}' >/dev/null
FIX_OK=0
for _ in $(seq 1 45); do
	if models_has "ollama-native/m-text" && models_has "ollama-native/m-vision"; then FIX_OK=1; break; fi
	sleep 1
done
if [ "$FIX_OK" = 1 ]; then
	ok "C0 fixture: ollama-native/m-text + m-vision discovered"
else
	skip "ALL" "fixture models absent from /v1/models after 45s"
	cleanup; echo; echo "SUMMARY pass=$PASS fail=$FAIL skip=$SKIP"; exit 0
fi

# ---- C1: create adaptive alias + discovery metadata ---------------------------
mgmt POST "/routing/aliases" "$(cat <<JSON
{"alias":"$ALIAS","display_name":"E2E Capability","context_policy":"adaptive",
 "targets":[
  {"model":"ollama-native/m-text","context_window":131072,"max_output":64000,"vision":false},
  {"model":"provider-b/m1","context_window":131072,"max_output":64000,"vision":true}
 ]}
JSON
)"
if [ "$M_STATUS" = 201 ] || [ "$M_STATUS" = 200 ]; then
	ok "C1a create $ALIAS (capability overrides accepted, $M_STATUS)"
else
	bad "C1a create $ALIAS" "status=$M_STATUS body=$(echo "$M_BODY" | head -c 200)"
fi
mgmt POST "/routing/aliases" '{"alias":"e2e-cap-fail","capability_policy":"adaptive","targets":[{"model":"ollama-native/m-text","vision":false}]}' >/dev/null
mgmt POST "/routing/aliases" '{"alias":"e2e-cap-safe","capability_policy":"safe","targets":[{"model":"provider-b/m1"},{"model":"ollama-cloud/m2","vision":true}]}' >/dev/null
sleep 2

MODELS_JSON=$(models_list)
CANON_COUNT=$(echo "$MODELS_JSON" | jq '[.data[]|select(.id=="'"$CANON"'")]|length' 2>/dev/null || echo 0)
QUALIFIED_COUNT=$(echo "$MODELS_JSON" | jq '[.data[]|select(.id|test("/smart/'"$ALIAS"'$"))]|length' 2>/dev/null || echo 0)
if [ "$CANON_COUNT" = 1 ] && [ "$QUALIFIED_COUNT" = 0 ]; then
	ok "C1b canonical $CANON once; no qualified ids on /v1/models"
else
	bad "C1b canonical/qualified listing" "canon=$CANON_COUNT qualified=$QUALIFIED_COUNT"
fi
ENTRY=$(echo "$MODELS_JSON" | jq --arg id "$CANON" '.data[]|select(.id==$id)')
if echo "$ENTRY" | jq -e '.context_window==131072 and .max_completion_tokens==64000
	and (.modalities.input | index("image") != null)' >/dev/null 2>&1; then
	ok "C1c canonical enriched: modalities=text,image + ctx 131072/out 64000"
else
	bad "C1c canonical enrichment" "entry=$(echo "$ENTRY" | head -c 300)"
fi
chat "$QUALIFIED"
if [ "$CHAT_STATUS" != 200 ]; then
	ok "C1d qualified $QUALIFIED not routed (status=$CHAT_STATUS)"
else
	bad "C1d qualified $QUALIFIED not routed" "unexpected 200: $(echo "$CHAT_BODY" | head -c 160)"
fi

# ---- C2: text request -> T1 (both eligible) ------------------------------------
A0=$(req_count "$MOCK_A" '"model":"m-text"')
chat "$CANON"
if [ "$CHAT_STATUS" = 200 ] && echo "$CHAT_BODY" | grep -q "UPSTREAM=mock-ollama-cloud" \
	&& [ "$(req_count "$MOCK_A" '"model":"m-text"')" = $((A0+1)) ]; then
	ok "C2 text request routes to T1 ollama-native/m-text"
else
	bad "C2 text -> T1" "status=$CHAT_STATUS upstreamA_delta=$(( $(req_count "$MOCK_A" '"model":"m-text"') - A0 ))"
fi

# ---- C3: image request -> T1 cap_skip (no upstream call), T2 vision serves -----
A0=$(req_count "$MOCK_A" '"model":"m-text"')
chat_img "$CANON"
if [ "$CHAT_STATUS" = 200 ] && echo "$CHAT_BODY" | grep -q "UPSTREAM=mock-provider-b"; then
	A_DELTA=$(( $(req_count "$MOCK_A" '"model":"m-text"') - A0 ))
	if [ "$A_DELTA" = 0 ]; then
		ok "C3 image request skips text-only T1 -> T2 provider-b/m1 (no T1 call)"
	else
		bad "C3 image request skips T1" "m-text still called ($A_DELTA new reqs)"
	fi
else
	bad "C3 image -> T2" "status=$CHAT_STATUS body=$(echo "$CHAT_BODY" | head -c 200)"
fi
sleep 1
CAP_REASON=$(alias_event_field "$ALIAS" "cap_skip" "skip_reason")
if [ "$CAP_REASON" = "vision" ]; then
	ok "C3b cap_skip event recorded with skip_reason=vision"
else
	bad "C3b cap_skip event" "skip_reason=$CAP_REASON"
fi

# ---- C4: only-capability-fail chain -> 400 capability_unsupported --------------
chat_img "smart/$ALIAS_FAIL"
if [ "$CHAT_STATUS" = 400 ] \
	&& echo "$CHAT_BODY" | jq -e '.error.code=="capability_unsupported" and .error.param=="vision"' >/dev/null 2>&1; then
	ok "C4 all-capability-fail -> 400 capability_unsupported (param=vision)"
else
	bad "C4 all-capability-fail -> 400" "status=$CHAT_STATUS body=$(echo "$CHAT_BODY" | head -c 200)"
fi

# ---- C5: cap_skip leaves no cooldown — T1 still serves plain text --------------
chat "$CANON"
if [ "$CHAT_STATUS" = 200 ] && echo "$CHAT_BODY" | grep -q "UPSTREAM=mock-ollama-cloud"; then
	ok "C5 cap_skip leaves no cooldown (T1 tried again on text)"
else
	bad "C5 cap_skip leaves no cooldown" "status=$CHAT_STATUS"
fi
# and the text-only target of e2e-cap-fail still answers text directly.
chat "smart/$ALIAS_FAIL"
if [ "$CHAT_STATUS" = 200 ]; then
	ok "C5b $ALIAS_FAIL text request still routes (no cooldown from image)"
else
	bad "C5b $ALIAS_FAIL text request" "status=$CHAT_STATUS"
fi

# ---- C6: safe policy — caps-unknown target ineligible for image ----------------
# e2e-cap-safe: T1 provider-b/m1 caps Unknown (openai-compat), T2
# ollama-cloud/m2 vision:true override. Safe treats Unknown as ineligible.
chat_img "smart/$ALIAS_SAFE"
if [ "$CHAT_STATUS" = 200 ] \
	&& [ "$(req_count "$MOCK_A" '"model":"m2"')" -gt 0 ] \
	&& ! echo "$CHAT_BODY" | grep -q "UPSTREAM=mock-provider-b"; then
	ok "C6 safe policy: image skips caps-unknown T1 -> vision-override T2 (m2)"
else
	bad "C6 safe policy image -> vision target" "status=$CHAT_STATUS body=$(echo "$CHAT_BODY" | head -c 160)"
fi
# A plain text request under safe still uses T1 (no capability needed).
chat "smart/$ALIAS_SAFE"
if [ "$CHAT_STATUS" = 200 ] && echo "$CHAT_BODY" | grep -q "UPSTREAM=mock-provider-b"; then
	ok "C6b safe policy: text request still routes to T1"
else
	bad "C6b safe policy text -> T1" "status=$CHAT_STATUS"
fi

# ---- C7: streaming image -> pre-commit fallback to vision target ---------------
A0=$(req_count "$MOCK_A" '"model":"m-text"')
stream_img "$CANON"
A_DELTA=$(( $(req_count "$MOCK_A" '"model":"m-text"') - A0 ))
if [ "$STREAM_STATUS" = 200 ] && echo "$STREAM_BODY" | grep -q "chat.completion.chunk" \
	&& echo "$STREAM_BODY" | grep -q "UPSTREAM=mock-provider-b" && [ "$A_DELTA" = 0 ]; then
	ok "C7 streaming image falls back before first chunk -> vision target"
else
	bad "C7 streaming image fallback" "status=$STREAM_STATUS mtext_calls=$A_DELTA"
fi

# ---- C8: legacy alias (no policies) has no capability gate ---------------------
# coding-auto is the config-owned pre-policy alias: T1 provider-b/m1 serves
# the image request without any gate evaluation.
chat_img "smart/coding-auto"
if [ "$CHAT_STATUS" = 200 ] && echo "$CHAT_BODY" | grep -q "UPSTREAM=mock-provider-b"; then
	ok "C8 legacy alias has no capability gate (image -> T1)"
else
	bad "C8 legacy alias no gate" "status=$CHAT_STATUS body=$(echo "$CHAT_BODY" | head -c 160)"
fi

# ---- cleanup ------------------------------------------------------------------
cleanup

echo
echo "=== capability routing summary ==="
for r in "${RESULTS[@]}"; do echo "$r"; done
echo "pass=$PASS fail=$FAIL skip=$SKIP"
[ "$FAIL" -eq 0 ]

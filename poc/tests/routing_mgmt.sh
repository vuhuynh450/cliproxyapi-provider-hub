#!/usr/bin/env bash
# routing_mgmt.sh — Phase-3 routing management API acceptance tests:
# alias CRUD over /v0/management/plugins/provider-hub/routing*, overlay
# persistence and the catalog_rev model push (create/delete publishes or
# retracts the canonical "smart/<alias>" discovery ID on /v1/models
# without a restart). Instance-scoped "<inst>/smart/<alias>" ids no longer
# exist: not listed, not registered, not routed.
#
# Requires the POC stack up (run_poc.sh --keep-up): host :18317, mocks
# :9901/:9902, the production provider-hub .so with the Phase-3 routes.
#
# Env: HOST_PORT (18317), CLIENT_KEY, MGMT_KEY.
set -uo pipefail

POC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOST_PORT="${HOST_PORT:-18317}"
HOST="http://127.0.0.1:${HOST_PORT}"
CLIENT_KEY="${CLIENT_KEY:-poc-client-key}"
MGMT_KEY="${MGMT_KEY:-poc-mgmt-key}"
MGMT="$HOST/v0/management/plugins/provider-hub"

PASS=0; FAIL=0; SKIP=0
declare -a RESULTS=()
ok()   { PASS=$((PASS+1)); RESULTS+=("PASS  $1"); echo "PASS  $1"; }
bad()  { FAIL=$((FAIL+1)); RESULTS+=("FAIL  $1${2:+ — $2}"); echo "FAIL  $1${2:+ — $2}"; }
skip() { SKIP=$((SKIP+1)); RESULTS+=("SKIP  $1${2:+ — $2}"); echo "SKIP  $1${2:+ — $2}"; }

mgmt() { # mgmt <method> <path> [body] ; sets $M_STATUS / $M_BODY
	local method="$1" path="$2" body="${3:-}" out
	local args=(-sS -w $'\n%{http_code}' --max-time 15 -X "$method"
		"$MGMT$path" -H "Authorization: Bearer $MGMT_KEY")
	[ -n "$body" ] && args+=(-H "Content-Type: application/json" -d "$body")
	out=$(curl "${args[@]}" 2>/dev/null) || { M_STATUS=000; M_BODY="curl failed"; return; }
	M_STATUS="${out##*$'\n'}"
	M_BODY="${out%$'\n'*}"
}

models_has() { # models_has <model-id> — polls /v1/models once
	curl -sS --max-time 10 "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" 2>/dev/null \
		| jq -e --arg m "$1" '[.data[]?.id] | index($m) != null' >/dev/null 2>&1
}

wait_models() { # wait_models <want:1|0> <model-id> [secs] — poll until present/absent
	local want="$1" id="$2" secs="${3:-15}" i
	for i in $(seq 1 "$secs"); do
		if [ "$want" = 1 ]; then models_has "$id" && return 0;
		else ! models_has "$id" && return 0; fi
		sleep 1
	done
	return 1
}

chat_model() { # chat_model <model-id> ; sets $CHAT_STATUS / $CHAT_BODY
	local out
	out=$(curl -sS -w $'\n%{http_code}' --max-time 30 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H "Content-Type: application/json" \
		-d "{\"model\":\"$1\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}" 2>/dev/null) \
		|| { CHAT_STATUS=000; CHAT_BODY="curl failed"; return; }
	CHAT_STATUS="${out##*$'\n'}"
	CHAT_BODY="${out%$'\n'*}"
}

cleanup() {
	# Idempotent teardown: drop the test alias and re-enable routing.
	mgmt DELETE "/routing/aliases" '{"alias":"api-auto"}' >/dev/null 2>&1 || true
	mgmt PUT "/routing" '{"enabled":true}' >/dev/null 2>&1 || true
}
trap cleanup EXIT

# ---- sanity -----------------------------------------------------------------
if ! curl -fsS -o /dev/null --max-time 3 "$HOST/healthz" 2>/dev/null; then
	skip "ALL" "host not running on $HOST"; echo; echo "SUMMARY: pass=$PASS fail=$FAIL skip=$SKIP"; exit 0
fi
mgmt GET "/status"
if ! echo "$M_BODY" | jq -e . >/dev/null 2>&1; then
	skip "ALL" "plugin /status unreachable"; echo; echo "SUMMARY: pass=$PASS fail=$FAIL skip=$SKIP"; exit 0
fi

echo "=== routing management API PoC ==="
cleanup
sleep 0.3

# ---- P3-M1: POST /routing/aliases creates + publishes --------------------------
CANON="smart/api-auto"
QUALIFIED="ollama-cloud/smart/api-auto"
mgmt POST "/routing/aliases" '{"alias":"api-auto","display_name":"API Auto","targets":[{"model":"provider-b/m1"},{"model":"ollama-cloud/m2"}]}'
if [ "$M_STATUS" = 201 ] && echo "$M_BODY" | jq -e --arg c "$CANON" '.alias=="api-auto" and (.canonical_id==$c or (.public_ids | index($c) != null))' >/dev/null 2>&1; then
	ok "P3-M1 POST create alias api-auto -> 201 + canonical public id"
else
	bad "P3-M1 POST create alias api-auto" "status=$M_STATUS body=$(echo "$M_BODY" | head -c 200)"
fi

# The catalog push (catalog_rev re-save) re-runs model.for_auth — the alias
# must appear on /v1/models exactly once under the canonical id; no
# instance-qualified id may leak into the list.
if wait_models 1 "$CANON" 20; then
	MODELS_JSON=$(curl -sS --max-time 10 "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" 2>/dev/null || echo '{}')
	CANON_COUNT=$(echo "$MODELS_JSON" | jq '[.data[]|select(.id=="'"$CANON"'")]|length' 2>/dev/null || echo 0)
	QUALIFIED_COUNT=$(echo "$MODELS_JSON" | jq '[.data[]|select(.id|test("/smart/api-auto$"))]|length' 2>/dev/null || echo 0)
	if [ "$CANON_COUNT" = 1 ] && [ "$QUALIFIED_COUNT" = 0 ]; then
		ok "P3-M2 canonical $CANON published exactly once; no qualified ids"
	else
		bad "P3-M2 canonical $CANON once + no qualified ids" "canon=$CANON_COUNT qualified=$QUALIFIED_COUNT"
	fi
else
	bad "P3-M2 canonical $CANON published on /v1/models" "not visible after 20s"
fi

# Instance-scoped ids are not virtual aliases anymore: the qualified form
# is an ordinary model id that does not resolve to the target chain.
chat_model "$QUALIFIED"
if [ "$CHAT_STATUS" != 200 ]; then
	ok "P3-M2b qualified $QUALIFIED not routed (status=$CHAT_STATUS)"
else
	bad "P3-M2b qualified $QUALIFIED not routed" "unexpected 200: $(echo "$CHAT_BODY" | head -c 160)"
fi

# End-to-end: a chat through the canonical id resolves the first target.
OUT=$(curl -sS -w $'\n%{http_code}' --max-time 30 -X POST "$HOST/v1/chat/completions" \
	-H "Authorization: Bearer $CLIENT_KEY" -H "Content-Type: application/json" \
	-d "{\"model\":\"$CANON\",\"messages\":[{\"role\":\"user\",\"content\":\"hi\"}]}" 2>/dev/null)
ST="${OUT##*$'\n'}"; BODY="${OUT%$'\n'*}"
if [ "$ST" = 200 ] && echo "$BODY" | grep -q "UPSTREAM=mock-provider-b"; then
	ok "P3-M3 chat via canonical api-auto resolves provider-b/m1"
else
	bad "P3-M3 chat via canonical api-auto resolves provider-b/m1" "status=$ST body=$(echo "$BODY" | head -c 160)"
fi

# GET /routing merges config + live state.
mgmt GET "/routing"
if [ "$M_STATUS" = 200 ] && echo "$M_BODY" | jq -e '.enabled==true and ([.virtual_models[]? | select(.alias=="api-auto")] | length == 1)' >/dev/null 2>&1; then
	ok "P3-M4 GET /routing lists api-auto with state"
else
	bad "P3-M4 GET /routing lists api-auto" "status=$M_STATUS body=$(echo "$M_BODY" | head -c 200)"
fi

# ---- P3-M5: PUT alias disable -> unpublished, enable -> back ------------------
mgmt PUT "/routing/aliases" '{"alias":"api-auto","enabled":false}'
if [ "$M_STATUS" = 200 ] && echo "$M_BODY" | jq -e '.enabled==false' >/dev/null 2>&1; then
	ok "P3-M5a PUT alias enabled=false"
else
	bad "P3-M5a PUT alias enabled=false" "status=$M_STATUS body=$(echo "$M_BODY" | head -c 160)"
fi
if wait_models 0 "$CANON" 20; then
	ok "P3-M5b disabled alias retracts canonical from /v1/models"
else
	bad "P3-M5b disabled alias retracted" "still published after 20s"
fi
# Disabled alias: the registry retracts the id, so the qualified form
# errors out as an unknown model instead of routing.
chat_model "$QUALIFIED"
if [ "$CHAT_STATUS" != 200 ]; then
	ok "P3-M5b2 qualified call fails while disabled (status=$CHAT_STATUS)"
else
	bad "P3-M5b2 qualified call fails while disabled" "unexpected 200: $(echo "$CHAT_BODY" | head -c 160)"
fi
mgmt PUT "/routing/aliases" '{"alias":"api-auto","enabled":true}' >/dev/null
if wait_models 1 "$CANON" 15; then
	ok "P3-M5c re-enable republishes canonical alias"
else
	bad "P3-M5c re-enable republishes canonical alias" "not back after 15s"
fi
chat_model "$QUALIFIED"
if [ "$CHAT_STATUS" != 200 ]; then
	ok "P3-M5c2 qualified id stays unrouted after re-enable (status=$CHAT_STATUS)"
else
	bad "P3-M5c2 qualified id stays unrouted" "unexpected 200: $(echo "$CHAT_BODY" | head -c 160)"
fi

# ---- P3-M6: validation + conflict ---------------------------------------------
mgmt POST "/routing/aliases" '{"alias":"api-auto","targets":[{"model":"provider-b/m1"}]}'
[ "$M_STATUS" = 409 ] && ok "P3-M6a duplicate alias -> 409" || bad "P3-M6a duplicate alias -> 409" "status=$M_STATUS"
mgmt POST "/routing/aliases" '{"alias":"bad-alias","targets":[{"model":"ollama-cloud/smart/x"}]}'
echo "$M_BODY" | jq -e '.error.code=="invalid_target"' >/dev/null 2>&1 \
	&& ok "P3-M6b nested smart target rejected (invalid_target)" \
	|| bad "P3-M6b nested smart target rejected" "status=$M_STATUS body=$(echo "$M_BODY" | head -c 160)"
mgmt DELETE "/routing/aliases" '{"alias":"never-existed"}'
echo "$M_BODY" | jq -e '.error.code=="alias_not_found"' >/dev/null 2>&1 \
	&& ok "P3-M6c delete unknown -> 404 alias_not_found" \
	|| bad "P3-M6c delete unknown -> 404 alias_not_found" "status=$M_STATUS"

# ---- P3-M7: overlay persists under runtime/auth --------------------------------
OV="$POC_ROOT/runtime/auth/provider-hub.overlay"
if [ -f "$OV" ] && jq -e '.routing.virtual_models["api-auto"]' "$OV" >/dev/null 2>&1; then
	ok "P3-M7 alias persisted into provider-hub.overlay"
else
	bad "P3-M7 alias persisted into provider-hub.overlay" "file=$OV"
fi

# ---- P3-M8: DELETE retracts after catalog push ----------------------------------
mgmt DELETE "/routing/aliases" '{"alias":"api-auto"}'
if [ "$M_STATUS" = 200 ]; then ok "P3-M8a DELETE alias -> 200"; else bad "P3-M8a DELETE alias -> 200" "status=$M_STATUS"; fi
if wait_models 0 "$CANON" 20; then
	MODELS_JSON=$(curl -sS --max-time 10 "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" 2>/dev/null || echo '{}')
	QUALIFIED_COUNT=$(echo "$MODELS_JSON" | jq '[.data[]|select(.id|test("/smart/api-auto$"))]|length' 2>/dev/null || echo 0)
	if [ "$QUALIFIED_COUNT" = 0 ]; then
		ok "P3-M8b deleted alias retracts canonical + qualified ids"
	else
		bad "P3-M8b deleted alias retracts qualified ids" "qualified=$QUALIFIED_COUNT still listed"
	fi
else
	bad "P3-M8b deleted alias retracts canonical id" "still published after 20s"
fi
chat_model "$QUALIFIED"
if [ "$CHAT_STATUS" != 200 ]; then
	ok "P3-M8b2 qualified call fails after delete (status=$CHAT_STATUS)"
else
	bad "P3-M8b2 qualified call fails after delete" "unexpected 200: $(echo "$CHAT_BODY" | head -c 160)"
fi
# The config-owned aliases still publish (overlay keeps them) under the
# canonical id.
models_has "smart/coding-auto" \
	&& ok "P3-M8c config-owned coding-auto still published (canonical)" \
	|| bad "P3-M8c config-owned coding-auto still published" "missing canonical from /v1/models"

echo
echo "=== routing mgmt summary ==="
for r in "${RESULTS[@]}"; do echo "$r"; done
echo "pass=$PASS fail=$FAIL skip=$SKIP"
[ "$FAIL" = 0 ]

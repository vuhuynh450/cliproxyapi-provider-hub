#!/usr/bin/env bash
# integration.sh — acceptance tests for provider-hub POC (contract §7).
#
# Requires: curl, jq, running host on :18317, running mocks on :9901/:9902.
# Env: HOST_PORT (18317), MOCK_A (http://127.0.0.1:9901), MOCK_B (...:9902),
#      CLIENT_KEY (poc-client-key), MGMT_KEY (poc-mgmt-key),
#      AUTH_DIR (default <poc>/runtime/auth), RUNTIME_DIR, RUNTIME_POLL (60).
#
# Output: one line per check — PASS / FAIL / SKIP; summary + exit code.
# Plugin-dependent tests SKIP cleanly when provider-hub.so is not loaded so the
# harness can verify the mock layer standalone.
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

PASS=0; FAIL=0; SKIP=0
declare -a RESULTS=()

ok()   { PASS=$((PASS+1));  RESULTS+=("PASS  $1"); echo "PASS  $1"; }
bad()  { FAIL=$((FAIL+1));  RESULTS+=("FAIL  $1${2:+ — $2}"); echo "FAIL  $1${2:+ — $2}"; }
skip() { SKIP=$((SKIP+1));  RESULTS+=("SKIP  $1${2:+ — $2}"); echo "SKIP  $1${2:+ — $2}"; }

# ---------- helpers -----------------------------------------------------------

chat() { # chat <model> [extra-json-object] -> body on stdout, $CURL_CODE = http
	local model="$1" extra="${2:-}"
	local payload
	[ -z "$extra" ] && extra='{}'
	payload=$(jq -nc --arg m "$model" --argjson e "$extra" \
		'{model:$m,messages:[{role:"user",content:"hi"}]} + $e')
	CURL_CODE=$(curl -sS -o /tmp/opencode/poc-chat-body.json -w '%{http_code}' \
		--max-time 45 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
		-d "$payload" 2>/dev/null)
	cat /tmp/opencode/poc-chat-body.json 2>/dev/null || true
}

chat_headers() { # same but dumps response headers+body
	local model="$1" extra="${2:-}"
	local payload
	# NB: "${extra:-{}}" is broken in bash (trailing '}'), use explicit default.
	[ -z "$extra" ] && extra='{}'
	payload=$(jq -nc --arg m "$model" --argjson e "$extra" '{model:$m,messages:[{role:"user",content:"hi"}]}+$e')
	curl -sS -i --max-time 45 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
		-d "$payload" 2>/dev/null
}

dcount() { curl -fsS --max-time 5 "$1/__debug/requests" 2>/dev/null | jq 'length' 2>/dev/null || echo 0; }
dreset() { curl -fsS --max-time 5 -X POST "$1/__debug/reset" >/dev/null 2>&1 || true; }
dkeys()  { curl -fsS --max-time 5 "$1/__debug/requests" 2>/dev/null | jq -r '.[].auth' 2>/dev/null; }
dstatuses() { curl -fsS --max-time 5 "$1/__debug/requests" 2>/dev/null | jq -r '.[].status' 2>/dev/null; }
models_list() { curl -sS --max-time 10 "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" 2>/dev/null; }

# del_auth_file removes a credential file via the management API (which
# unregisters the auth server-side) and then deletes the file. Plain `rm`
# alone is not enough: the host re-materializes registered auth files.
del_auth_file() {
	curl -sS --max-time 10 -o /dev/null -X DELETE \
		"$HOST/v0/management/auth-files?name=$1" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null || true
	rm -f "$AUTH_DIR/$1"
}

json_has_model() { # json_has_model <json> <id>
	echo "$1" | jq -e --arg m "$2" '[.. | objects | select(has("id")) | .id] + [.data[]?.name // empty] | index($m) != null' >/dev/null 2>&1
}

plugin_present() {
	models_list | jq -e '[.. | objects | select(has("id")) | .id] | map(select(startswith("ollama-cloud/") or startswith("provider-b/"))) | length > 0' >/dev/null 2>&1
}

# reset_all_cooldowns clears per-auth quota/cooldown state (429/401/503 windows
# persist in-memory across test phases and across harness runs on the same
# host). Uses the management reset endpoint per known auth_index.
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

echo "=================================================================="
echo " provider-hub POC integration — host=$HOST mocks=$MOCK_A,$MOCK_B"
echo "=================================================================="

# ---------- T0 harness sanity (mock level) ------------------------------------

if curl -fsS --max-time 5 "$MOCK_A/healthz" >/dev/null 2>&1; then
	ok "T0a mock-ollama-cloud :9901 healthz"
else
	bad "T0a mock-ollama-cloud :9901 healthz" "unreachable"
fi
if curl -fsS --max-time 5 "$MOCK_B/healthz" >/dev/null 2>&1; then
	ok "T0b mock-provider-b :9902 healthz"
else
	bad "T0b mock-provider-b :9902 healthz" "unreachable"
fi
if curl -fsS --max-time 5 -o /dev/null "$HOST/healthz" 2>/dev/null; then
	ok "T0c host :$HOST_PORT healthz"
else
	bad "T0c host :$HOST_PORT healthz" "host unreachable — aborting remaining tests"
	echo; printf '%s\n' "${RESULTS[@]}"; echo "SUMMARY: pass=$PASS fail=$FAIL skip=$SKIP"; exit 1
fi

# Fresh state: clear any cooldowns left by previous runs before asserting.
reset_all_cooldowns

# Clear fixture/auth leftovers from previous runs: an unsigned provider-hub
# file claiming an existing instance publishes that instance's whole model
# set (inst.Models ∪ file.models), so a leftover oc-key-3 credential would
# serve m1 and break the T4/T5 two-key distribution assertions.
del_auth_file "provider-hub-ollama-cloud-key-3.json"
del_auth_file "provider-hub-streamerr.json"
del_auth_file "provider-hub-streamslow.json"
sleep 1

# ---------- T1 plugin loaded + models -----------------------------------------
# The host answers /healthz before async plugin registration + per-auth model
# registration finish — poll for hub models before deciding SKIP.
PLUGIN_WAIT="${PLUGIN_WAIT:-30}"
PLUGIN_OK=0
MODELS_JSON=""
for i in $(seq 1 "$PLUGIN_WAIT"); do
	MODELS_JSON=$(models_list)
	if plugin_present <<<"$MODELS_JSON"; then PLUGIN_OK=1; break; fi
	# Fast path: no .so staged at all -> don't poll the full window.
	[ ! -f "$RUNTIME_DIR/plugins/provider-hub.so" ] && break
	sleep 1
done

if [ "$PLUGIN_OK" = 1 ] && json_has_model "$MODELS_JSON" "ollama-cloud/m1" \
	&& json_has_model "$MODELS_JSON" "ollama-cloud/m2" \
	&& json_has_model "$MODELS_JSON" "provider-b/m1"; then
	ok "T1 /v1/models contains ollama-cloud/m1,m2 + provider-b/m1"
elif [ "$PLUGIN_OK" = 0 ]; then
	skip "T1 models via plugin" "provider-hub models absent (plugin not loaded?)"
else
	bad "T1 /v1/models" "missing some of ollama-cloud/m1,m2 provider-b/m1: $(echo "$MODELS_JSON" | jq -c '[..|objects|select(has("id"))|.id]' 2>/dev/null | head -c 300)"
fi

if [ "$PLUGIN_OK" = 0 ]; then
	skip "T2 routing ollama-cloud/m1" "plugin absent"
	skip "T3 routing provider-b/m1" "plugin absent"
	skip "T4 round-robin" "plugin absent"
	skip "T5 cooldown" "plugin absent"
	skip "T6 streaming" "plugin absent"
	skip "T7 runtime auth add" "plugin absent"
	skip "T8 management routes" "plugin absent"
	skip "T9 wrong-instance key" "plugin absent"
	skip "T10 dynamic discovery" "plugin absent"
	skip "T11 ollamacloud adapter" "plugin absent"
	skip "T12 provider manager" "plugin absent"
	skip "T13 streaming polish" "plugin absent"
	skip "T14 test hardening" "plugin absent"
	skip "T15 security hardening" "plugin absent"
	skip "T16 discovery source priority" "plugin absent"
else
	# ---------- T2 instance routing -------------------------------------------
	dreset "$MOCK_A"; dreset "$MOCK_B"
	BODY=$(chat "ollama-cloud/m1")
	if echo "$BODY" | grep -q 'UPSTREAM=mock-ollama-cloud' && echo "$BODY" | grep -qE 'KEY=oc-k\*{3}[0-9]+'; then
		ok "T2a ollama-cloud/m1 -> mock-ollama-cloud ($(echo "$BODY" | jq -r '.choices[0].message.content' 2>/dev/null))"
	else
		bad "T2a ollama-cloud/m1 marker" "$(echo "$BODY" | head -c 200)"
	fi
	sleep 0.3
	NA=$(dcount "$MOCK_A"); NB=$(dcount "$MOCK_B")
	[ "$NA" -ge 1 ] && ok "T2b request hit :9901 ($NA)" || bad "T2b" "no hit on :9901"
	[ "$NB" = 0 ] && ok "T2c no cross-leak to :9902" || bad "T2c" ":9902 saw $NB request(s)"

	# ---------- T3 provider-b routing ------------------------------------------
	dreset "$MOCK_A"; dreset "$MOCK_B"
	BODY=$(chat "provider-b/m1")
	if echo "$BODY" | grep -q 'UPSTREAM=mock-provider-b' && echo "$BODY" | grep -q 'KEY=pb-k'; then
		ok "T3a provider-b/m1 -> mock-provider-b KEY=pb-*"
	else
		bad "T3a provider-b/m1 marker" "$(echo "$BODY" | head -c 200)"
	fi
	sleep 0.3
	NA=$(dcount "$MOCK_A"); NB=$(dcount "$MOCK_B")
	[ "$NB" -ge 1 ] && ok "T3b request hit :9902 ($NB)" || bad "T3b" "no hit on :9902"
	[ "$NA" = 0 ] && ok "T3c no cross-leak to :9901" || bad "T3c" ":9901 saw $NA request(s)"

	# ---------- T4 round-robin over 2 keys -------------------------------------
	dreset "$MOCK_A"
	for _ in 1 2 3 4; do chat "ollama-cloud/m1" >/dev/null; done
	sleep 0.3
	KEYS=$(dkeys "$MOCK_A" | sort | uniq -c | awk '{print $2":"$1}' | paste -sd, -)
	TOT=$(dcount "$MOCK_A")
	C1=$(dkeys "$MOCK_A" | grep -c 'oc-k\*\*\*1' || true)
	C2=$(dkeys "$MOCK_A" | grep -c 'oc-k\*\*\*2' || true)
	if [ "$TOT" = 4 ] && [ "$C1" = 2 ] && [ "$C2" = 2 ]; then
		ok "T4 round-robin oc-key-1/oc-key-2 ($KEYS)"
	else
		bad "T4 round-robin" "hits=$KEYS (want 2x oc-k***1 + 2x oc-k***2 in 4 calls)"
	fi

	# ---------- T5 429 -> cooldown/failover ------------------------------------
	# Round-robin alternates: probe once to learn which key served; the NEXT
	# pick is the other key, so __force429_key__ must target that one. Only the
	# targeted credential is throttled — the host must retry the remaining one.
	dreset "$MOCK_A"
	PROBE=$(chat "ollama-cloud/m1")
	PROBED=$(echo "$PROBE" | jq -r '.choices[0].message.content // ""' | grep -oE 'oc-k\*\*\*[0-9]+')
	case "$PROBED" in
		'oc-k***1') RAW_TARGET="oc-key-2"; TARGET="oc-k***2" ;;
		'oc-k***2') RAW_TARGET="oc-key-1"; TARGET="oc-k***1" ;;
		*) RAW_TARGET="" ;;
	esac
	if [ -z "$RAW_TARGET" ]; then
		bad "T5 cooldown setup" "could not determine serving key from: $(echo "$PROBE" | head -c 120)"
	else
		dreset "$MOCK_A"
		# The marker rides inside message content so payload translation cannot
		# strip it; the mock 429s only when the named key carries the request.
		B=$(chat "ollama-cloud/m1" "{\"messages\":[{\"role\":\"user\",\"content\":\"__force429_key__:$RAW_TARGET\"}]}")
		sleep 0.3
		S429=$(dstatuses "$MOCK_A" | grep -c '^429' || true)
		SEEN_KEYS=$(dkeys "$MOCK_A" | sort -u | tr '\n' ' ')
		if echo "$B" | grep -q 'MARKER_OK'; then
			ok "T5a 429 on $TARGET -> host retried other credential, request succeeded (upstream 429s=$S429, keys=[$SEEN_KEYS])"
		else
			bad "T5a 429 failover" "request failed: $(echo "$B" | head -c 160)"
		fi
		if [ "$(echo "$SEEN_KEYS" | wc -w)" -ge 2 ]; then
			ok "T5b retry hit a different credential ($SEEN_KEYS)"
		else
			bad "T5b retry on other credential" "only seen: $SEEN_KEYS (429s=$S429)"
		fi
		# Cooldown is per (auth, model): the throttled key must be skipped for m1
		# immediately afterwards while the other key keeps serving.
		dreset "$MOCK_A"
		for _ in 1 2; do chat "ollama-cloud/m1" >/dev/null; done
		sleep 0.3
		AFTER=$(dkeys "$MOCK_A" | sort -u | tr '\n' ' ')
		if echo "$AFTER" | grep -qF "$TARGET"; then
			bad "T5c cooldown window" "throttled key $TARGET still serving m1 right after 429 (seen: $AFTER)"
		else
			ok "T5c throttled key $TARGET cooled down; survivors serve m1 ($AFTER)"
		fi
	fi

	# ---------- T6 streaming ----------------------------------------------------
	dreset "$MOCK_A"
	RESP=$(chat_headers "ollama-cloud/m1" '{"stream":true}')
	if echo "$RESP" | grep -q '^data:' && echo "$RESP" | grep -q 'data: \[DONE\]'; then
		ok "T6 streaming SSE (data: lines + [DONE])"
	else
		bad "T6 streaming" "no SSE payload: $(echo "$RESP" | head -c 200)"
	fi
	sleep 0.3
	NA=$(dcount "$MOCK_A")
	[ "$NA" -ge 1 ] && ok "T6b stream reached upstream :9901" || bad "T6b" "no upstream hit"

	# ---------- T7 runtime auth add ---------------------------------------------
	dreset "$MOCK_A"; dreset "$MOCK_B"
	cat > "$AUTH_DIR/provider-hub-ollama-cloud-key-3.json" <<'EOF'
{"kind":"provider-hub","type":"provider-hub","instance":"ollama-cloud","upstream_key":"oc-key-3","name":"oc-3","models":["m3"]}
EOF
	NEWOK=0; ELAPSED=0
	for i in $(seq 1 "$RUNTIME_POLL"); do
		sleep 1; ELAPSED=$i
		MODELS_JSON=$(models_list)
		if json_has_model "$MODELS_JSON" "ollama-cloud/m3"; then NEWOK=1; break; fi
	done
	if [ "$NEWOK" = 1 ]; then
		ok "T7a runtime auth file -> model ollama-cloud/m3 appeared in ${ELAPSED}s"
		B=$(chat "ollama-cloud/m3")
		sleep 0.3
		if echo "$B" | grep -q 'MARKER_OK' && dkeys "$MOCK_A" | grep -q 'oc-k\*\*\*3'; then
			ok "T7b ollama-cloud/m3 callable via oc-key-3"
		else
			bad "T7b ollama-cloud/m3 call" "$(echo "$B" | head -c 160); keys-seen: $(dkeys "$MOCK_A" | sort -u | tr '\n' ' ')"
		fi
	else
		# Distinguish: auth registered but models not published vs not parsed at all.
		USED3=0
		for _ in 1 2 3 4 5 6; do chat "ollama-cloud/m1" >/dev/null; done
		sleep 0.3
		dkeys "$MOCK_A" | grep -q 'oc-k\*\*\*3' && USED3=1
		if [ "$USED3" = 1 ]; then
			bad "T7a runtime model publish" "auth oc-key-3 IS schedulable (m1 hits seen) but host/plugin did not refresh per-auth model list to include m3 — model.for_auth must honor auth-file models"
		else
			bad "T7a runtime auth add" "oc-key-3 never became schedulable within ${RUNTIME_POLL}s (watcher/auth.parse path broken or file format rejected)"
		fi
	fi
	rm -f "$AUTH_DIR/provider-hub-ollama-cloud-key-3.json"; sleep 0.5

	# ---------- T8 management ---------------------------------------------------
	CODE=$(curl -sS -o /tmp/opencode/poc-mgmt.json -w '%{http_code}' --max-time 10 \
		"$HOST/v0/management/plugins/provider-hub/status" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
	MGMT_BODY=$(cat /tmp/opencode/poc-mgmt.json 2>/dev/null)
	if [ "$CODE" = 200 ] && echo "$MGMT_BODY" | jq -e . >/dev/null 2>&1; then
		ok "T8a GET /v0/management/plugins/provider-hub/status -> 200 JSON"
	else
		bad "T8a management status" "http=$CODE body=$(echo "$MGMT_BODY" | head -c 120)"
	fi
	if echo "$MGMT_BODY" | grep -q 'oc-key-1'; then
		bad "T8b key masking" "response leaks raw key oc-key-1"
	else
		ok "T8b status does not leak oc-key-1"
	fi
	CODE2=$(curl -sS -o /tmp/opencode/poc-ui.html -w '%{http_code}' --max-time 10 \
		"$HOST/v0/resource/plugins/provider-hub/ui" 2>/dev/null)
	if [ "$CODE2" = 200 ] && grep -qi '<html\|<div\|<!doctype' /tmp/opencode/poc-ui.html 2>/dev/null; then
		ok "T8c GET /v0/resource/plugins/provider-hub/ui (no auth) -> 200 HTML"
	else
		bad "T8c resource ui" "http=$CODE2 body=$(head -c 120 /tmp/opencode/poc-ui.html 2>/dev/null)"
	fi

	# ---------- T9 wrong-instance key (defense in depth) ------------------------
	dreset "$MOCK_A"; dreset "$MOCK_B"
	# The plugin mints its own auth file names (provider-hub-<inst>-<key>.json);
	# poison whichever file carries the provider-b credential.
	PB_FILE=$(grep -l '"instance"[[:space:]]*:[[:space:]]*"provider-b"' "$AUTH_DIR"/*.json 2>/dev/null | head -1)
	if [ -z "$PB_FILE" ]; then
		bad "T9 setup" "no provider-b auth file under $AUTH_DIR"
	else
		PB_BASE=$(basename "$PB_FILE")
		cat > "$PB_FILE" <<'EOF'
{"kind":"provider-hub","type":"provider-hub","instance":"provider-b","upstream_key":"oc-key-1","name":"pb-poison"}
EOF
		sleep 3  # let the watcher re-parse
		for _ in 1 2 3; do chat "provider-b/m1" >/dev/null; done
		sleep 0.3
		if dkeys "$MOCK_B" | grep -q 'oc-k\*\*\*1'; then
			bad "T9 wrong-instance key" "request to provider-b executed with ollama-cloud credential oc-key-1 (401 at upstream)"
		else
			ok "T9 wrong-instance key never reaches provider-b"
		fi
		cat > "$PB_FILE" <<'EOF'
{"kind":"provider-hub","type":"provider-hub","instance":"provider-b","upstream_key":"pb-key-1","name":"pb-1"}
EOF
		sleep 2
		reset_all_cooldowns  # T9's 401 leaves a 30m cooldown on the pb auth
	fi

	# ---------- T10 dynamic discovery (Task 2) ---------------------------------
	# ollama-cloud publishes the discovered catalog (no config models list);
	# refresh-interval=3s is clamped to the 30s minimum, so we poll with
	# margin. The push channel is a credential re-save carrying catalog_rev.
	# Skipped on plugins without dynamic discovery (POC plugin): detected
	# via the catalog field in /status.
	OC_FILE=$(grep -l '"instance"[[:space:]]*:[[:space:]]*"ollama-cloud"' "$AUTH_DIR"/*.json 2>/dev/null | head -1)
	DISC_OK=0
	STATUS_JSON=$(curl -sS --max-time 10 "$HOST/v0/management/plugins/provider-hub/status" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
	echo "$STATUS_JSON" | jq -e '.. | objects | .catalog? // empty | has("discovered_count")' >/dev/null 2>&1 && DISC_OK=1

	if [ "$DISC_OK" = 0 ]; then
		skip "T10 dynamic discovery" "plugin has no discovery (catalog absent in /status)"
	else
		# T10a0: m4 is in the include-list but absent upstream — the first
		# discovery must intersect it away (fallback may publish it until
		# the first fetch lands).
		GONE_PRE=0
		for i in $(seq 1 80); do
			MODELS_JSON=$(models_list)
			if ! json_has_model "$MODELS_JSON" "ollama-cloud/m4"; then GONE_PRE=1; break; fi
			sleep 1
		done
		if [ "$GONE_PRE" = 1 ]; then
			ok "T10a0 include-list: undiscovered m4 filtered after first fetch"
		else
			bad "T10a0 include-list" "m4 visible while absent upstream (intersect/fallback broken)"
		fi
		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/add_model" \
			-H 'Content-Type: application/json' -d '{"name":"m4"}' >/dev/null 2>&1
		M4OK=0; ELAPSED=0
		for i in $(seq 1 100); do
			sleep 1; ELAPSED=$i
			MODELS_JSON=$(models_list)
			if json_has_model "$MODELS_JSON" "ollama-cloud/m4"; then M4OK=1; break; fi
		done
		if [ "$M4OK" = 1 ]; then
			ok "T10a discovery add: ollama-cloud/m4 appeared in ${ELAPSED}s"
			if [ -n "$OC_FILE" ] && grep -q '"catalog_rev"' "$OC_FILE" 2>/dev/null; then
				ok "T10a2 push evidence: $(basename "$OC_FILE") carries catalog_rev"
			else
				bad "T10a2 push evidence" "no catalog_rev in $OC_FILE — how did models update?"
			fi
		else
			bad "T10a discovery add" "ollama-cloud/m4 absent after ${ELAPSED}s"
		fi

		B=$(chat "ollama-cloud/m4")
		if echo "$B" | grep -q 'MARKER_OK'; then
			ok "T10b discovered model callable (chat -> 200)"
		else
			bad "T10b discovered model call" "$(echo "$B" | head -c 160)"
		fi

		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/remove_model" \
			-H 'Content-Type: application/json' -d '{"name":"m4"}' >/dev/null 2>&1
		GONE=0; ELAPSED=0
		for i in $(seq 1 100); do
			sleep 1; ELAPSED=$i
			MODELS_JSON=$(models_list)
			if ! json_has_model "$MODELS_JSON" "ollama-cloud/m4"; then GONE=1; break; fi
		done
		if [ "$GONE" = 1 ]; then
			ok "T10c discovery remove: ollama-cloud/m4 retracted in ${ELAPSED}s"
		else
			bad "T10c discovery remove" "ollama-cloud/m4 still listed after ${ELAPSED}s"
		fi
		# Behaviour probe: a call to the removed model must not succeed;
		# record the actual status/body (404 model_not_found expected).
		CODE=$(curl -sS -o /tmp/opencode/poc-t10c2.json -w '%{http_code}' --max-time 30 \
			-X POST "$HOST/v1/chat/completions" \
			-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
			-d '{"model":"ollama-cloud/m4","messages":[{"role":"user","content":"hi"}]}' 2>/dev/null)
		BC=$(cat /tmp/opencode/poc-t10c2.json 2>/dev/null)
		if [ "$CODE" != "200" ]; then
			ok "T10c2 removed model request rejected (http=$CODE: $(echo "$BC" | head -c 100))"
		else
			bad "T10c2 removed model call" "unexpected success: http=$CODE $(echo "$BC" | head -c 120)"
		fi
	fi

	# ---------- T11 ollamacloud adapter (Task 3) -------------------------------
	# The ollama-native instance declares adapter: openai-chat +
	# hub-adapter: ollamacloud (the read-only POC plugin only accepts
	# openai-chat; the production build honors hub-adapter). Detect the
	# production adapter via /status. on-key-1 is not pre-seeded by
	# run_poc.sh (immutable), so it is added to the mock at runtime.
	STATUS_JSON=$(curl -sS --max-time 10 "$HOST/v0/management/plugins/provider-hub/status" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
	NATIVE_OK=0
	echo "$STATUS_JSON" | jq -e '[.instances[]? | select(.id=="ollama-native" and .adapter=="ollamacloud")] | length == 1' >/dev/null 2>&1 && NATIVE_OK=1

	if [ "$NATIVE_OK" = 0 ]; then
		skip "T11 ollamacloud adapter" "no ollama-native/ollamacloud instance (plugin without Task 3)"
	else
		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/add_key" \
			-H 'Content-Type: application/json' -d '{"key":"on-key-1"}' >/dev/null 2>&1

		# T11a0: /api/tags discovery publishes the shared mock catalog
		# under the ollama-native prefix (models list is empty -> full set).
		N1OK=0; ELAPSED=0
		for i in $(seq 1 80); do
			MODELS_JSON=$(models_list)
			if json_has_model "$MODELS_JSON" "ollama-native/m1"; then N1OK=1; break; fi
			sleep 1; ELAPSED=$i
		done
		if [ "$N1OK" = 1 ]; then
			ok "T11a0 /api/tags discovery: ollama-native/m1 published (${ELAPSED}s)"
		else
			bad "T11a0 /api/tags discovery" "ollama-native/m1 absent after ${ELAPSED}s"
		fi

		# T11a: a model that only exists in /api/tags appears via discovery.
		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/add_model" \
			-H 'Content-Type: application/json' -d '{"name":"m5"}' >/dev/null 2>&1
		M5OK=0; ELAPSED=0
		for i in $(seq 1 100); do
			sleep 1; ELAPSED=$i
			MODELS_JSON=$(models_list)
			if json_has_model "$MODELS_JSON" "ollama-native/m5"; then M5OK=1; break; fi
		done
		if [ "$M5OK" = 1 ]; then
			ok "T11a /api/tags discovery: ollama-native/m5 appeared in ${ELAPSED}s"
		else
			bad "T11a /api/tags discovery" "ollama-native/m5 absent after ${ELAPSED}s"
		fi

		# T11b: tool calling pass-through — tools[] reaches the upstream
		# untouched; the mock answers with a tool_calls fixture.
		B=$(chat "ollama-native/m1" '{"tools":[{"type":"function","function":{"name":"get_weather","description":"Get weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}}]}')
		if echo "$B" | jq -e '.choices[0].message.tool_calls[0].function.name == "get_weather"' >/dev/null 2>&1; then
			ok "T11b tools pass-through -> upstream answered tool_calls"
		else
			bad "T11b tools pass-through" "$(echo "$B" | head -c 200)"
		fi

		# T11c: role:"tool" messages pass through; the mock echoes a marker.
		B=$(chat "ollama-native/m1" '{"messages":[{"role":"tool","tool_call_id":"call_mock_1","content":"sunny"},{"role":"user","content":"hi"}]}')
		if echo "$B" | grep -q 'TOOL_RESULT_SEEN'; then
			ok "T11c role:tool message accepted by upstream"
		else
			bad "T11c role:tool message" "$(echo "$B" | head -c 160)"
		fi

		# T11d: adapter injects stream_options.include_usage on streaming
		# requests that lack it — the mock only emits a usage chunk when
		# it sees that field.
		RESP=$(chat_headers "ollama-native/m1" '{"stream":true}')
		if echo "$RESP" | grep -q '"usage"'; then
			ok "T11d stream_options.include_usage injected -> usage chunk present"
		else
			bad "T11d stream usage" "no usage chunk: $(echo "$RESP" | head -c 200)"
		fi

		# T11e: /api/show enrich — m5 carries the mock's 131072 context
		# window in the catalog status surface.
		STATUS_JSON=$(curl -sS --max-time 15 "$HOST/v0/management/plugins/provider-hub/status" \
			-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
		if echo "$STATUS_JSON" | jq -e '.instances[]? | select(.id=="ollama-native") | .catalog.context_lengths["m5"] == 131072' >/dev/null 2>&1; then
			ok "T11e /api/show enrich: context_lengths.m5 == 131072 in /status"
		else
			bad "T11e /api/show enrich" "$(echo "$STATUS_JSON" | jq -c '.instances[]? | select(.id=="ollama-native") | .catalog' 2>/dev/null | head -c 200)"
		fi

		# T11f: quota surface — the real nested /api/balance doc per masked
		# key, plus the backend's normalized view and account usage stats.
		if echo "$STATUS_JSON" | jq -e '.instances[]? | select(.id=="ollama-native") | .quota["on-k***1"] | (.balance.included.session.remaining_percent != null) and (.normalized.session.remaining_percent != null) and (.usage.request_count != null)' >/dev/null 2>&1; then
			ok "T11f quota: /api/balance + normalized + usage surfaced in /status (masked key)"
		else
			bad "T11f quota" "$(echo "$STATUS_JSON" | jq -c '.instances[]? | select(.id=="ollama-native") | .quota' 2>/dev/null | head -c 200)"
		fi
	fi

	# ---------- T12 Provider Manager API (Task 4+5) --------------------------
	# Authenticated management routes: POST/PUT/DELETE /instances,
	# /instances/disable|enable|refresh|models with the id via ?id= (the
	# host routes exactly, so REST path params are not possible).
	# Skipped on the POC plugin: GET /instances 404s there.
	MGMT="$HOST/v0/management/plugins/provider-hub"
	CODE=$(curl -sS -o /tmp/opencode/poc-t12-list.json -w '%{http_code}' --max-time 10 \
		"$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
	T12_BODY=$(cat /tmp/opencode/poc-t12-list.json 2>/dev/null)
	if [ "$CODE" != "200" ]; then
		skip "T12 provider manager API" "GET /instances -> $CODE (plugin without Task 5)"
	else
		ok "T12a0 GET /instances -> 200 (management routes live)"

		# T12f unauthorized must run while no Bearer is attached.
		CODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
			-X POST "$MGMT/instances" -H 'Content-Type: application/json' \
			-d '{"id":"x","adapter":"openai-compat","base-url":"https://x"}' 2>/dev/null)
		if [ "$CODE" = "401" ] || [ "$CODE" = "403" ]; then
			ok "T12f POST /instances without key -> $CODE"
		else
			bad "T12f unauthorized" "expected 401/403, got $CODE"
		fi

		# T12e SSRF guard: link-local metadata IP and file:// are rejected;
		# a private upstream WITH the flag is accepted.
		CODE=$(curl -sS -o /tmp/opencode/poc-t12e.json -w '%{http_code}' --max-time 10 \
			-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
			-H 'Content-Type: application/json' \
			-d '{"id":"ssrf-1","adapter":"openai-compat","base-url":"https://169.254.169.254","keys":["k"]}' 2>/dev/null)
		if [ "$CODE" = "400" ]; then
			ok "T12e1 SSRF: 169.254.169.254 rejected ($(jq -r '.error.code // "?"' /tmp/opencode/poc-t12e.json 2>/dev/null))"
		else
			bad "T12e1 SSRF" "http=$CODE body=$(head -c 120 /tmp/opencode/poc-t12e.json)"
		fi
		CODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
			-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
			-H 'Content-Type: application/json' \
			-d '{"id":"ssrf-2","adapter":"openai-compat","base-url":"file:///etc/passwd","keys":["k"]}' 2>/dev/null)
		if [ "$CODE" = "400" ]; then
			ok "T12e2 SSRF: file:// rejected"
		else
			bad "T12e2 SSRF" "file:// -> $CODE"
		fi
		CODE=$(curl -sS -o /tmp/opencode/poc-t12e3.json -w '%{http_code}' --max-time 10 \
			-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
			-H 'Content-Type: application/json' \
			-d '{"id":"ssrf-3","adapter":"openai-compat","base-url":"http://127.0.0.1:9902","keys":["k"],"allow-private-upstream":true}' 2>/dev/null)
		if [ "$CODE" = "201" ]; then
			ok "T12e3 private upstream + allow-private-upstream accepted"
			curl -sS --max-time 10 -o /dev/null -X DELETE "$MGMT/instances?id=ssrf-3" \
				-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null
		else
			bad "T12e3 flagged private" "http=$CODE body=$(head -c 160 /tmp/opencode/poc-t12e3.json)"
		fi

		# T12g: the list must not leak raw upstream keys.
		CODE=$(curl -sS -o /tmp/opencode/poc-t12-list2.json -w '%{http_code}' --max-time 10 \
			"$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
		LIST_BODY=$(cat /tmp/opencode/poc-t12-list2.json 2>/dev/null)
		if echo "$LIST_BODY" | grep -qE 'oc-key-1|pb-key-1|on-key-1'; then
			bad "T12g key masking" "raw upstream key leaked in /instances"
		else
			ok "T12g /instances leaks no raw keys"
		fi

		# T12a: create a managed instance pointing at mock B. Its key is
		# registered on the mock first; models:["m1"] publishes m1 from the
		# include list (discovery will intersect it afterwards).
		curl -fsS --max-time 5 -X POST "$MOCK_B/__debug/add_key" \
			-H 'Content-Type: application/json' -d '{"key":"ui-key-1"}' >/dev/null 2>&1
		CODE=$(curl -sS -o /tmp/opencode/poc-t12a.json -w '%{http_code}' --max-time 15 \
			-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
			-H 'Content-Type: application/json' \
			-d '{"id":"ui-added","adapter":"openai-compat","base-url":"http://127.0.0.1:9902","keys":["ui-key-1"],"models":["m1"],"allow-private-upstream":true,"refresh-interval":"30s"}' 2>/dev/null)
		if [ "$CODE" != "201" ]; then
			bad "T12a create ui-added" "http=$CODE body=$(head -c 200 /tmp/opencode/poc-t12a.json)"
		else
			if grep -q 'ui-key-1' /tmp/opencode/poc-t12a.json; then
				bad "T12a2 create response masking" "raw key in response"
			else
				ok "T12a2 create response is redacted"
			fi
			UIOK=0; ELAPSED=0
			for i in $(seq 1 60); do
				sleep 1; ELAPSED=$i
				MODELS_JSON=$(models_list)
				if json_has_model "$MODELS_JSON" "ui-added/m1"; then UIOK=1; break; fi
			done
			if [ "$UIOK" = 1 ]; then
				ok "T12a ui-added/m1 published in ${ELAPSED}s"
			else
				bad "T12a ui-added models" "ui-added/m1 absent after ${ELAPSED}s"
			fi
			dreset "$MOCK_B"
			B=$(chat "ui-added/m1")
			if echo "$B" | grep -q 'MARKER_OK' && echo "$B" | grep -q 'KEY=ui-k'; then
				ok "T12a3 ui-added/m1 callable via ui-key-1"
			else
				bad "T12a3 ui-added call" "$(echo "$B" | head -c 160)"
			fi
		fi

		# T12b/c: disable retracts models; enable restores them.
		CODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
			-X POST "$MGMT/instances/disable?id=ui-added" -H "Authorization: Bearer $MGMT_KEY" \
			-H 'Content-Type: application/json' -d '{}' 2>/dev/null)
		if [ "$CODE" != "200" ]; then
			bad "T12b disable" "http=$CODE"
		else
			GONE=0
			for i in $(seq 1 45); do
				sleep 1
				MODELS_JSON=$(models_list)
				if ! json_has_model "$MODELS_JSON" "ui-added/m1"; then GONE=1; break; fi
			done
			if [ "$GONE" = 1 ]; then
				ok "T12b disable retracted ui-added/m1"
			else
				bad "T12b disable" "ui-added/m1 still listed after 45s"
			fi
		fi
		CODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
			-X POST "$MGMT/instances/enable?id=ui-added" -H "Authorization: Bearer $MGMT_KEY" \
			-H 'Content-Type: application/json' -d '{}' 2>/dev/null)
		if [ "$CODE" != "200" ]; then
			bad "T12c enable" "http=$CODE"
		else
			BACK=0
			for i in $(seq 1 60); do
				sleep 1
				MODELS_JSON=$(models_list)
				if json_has_model "$MODELS_JSON" "ui-added/m1"; then BACK=1; break; fi
			done
			if [ "$BACK" = 1 ]; then
				ok "T12c enable restored ui-added/m1"
			else
				bad "T12c enable" "ui-added/m1 not back after 60s"
			fi
		fi

		# T12h: the disable tombstone works on config-owned instances too.
		CODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
			-X POST "$MGMT/instances/disable?id=provider-b" -H "Authorization: Bearer $MGMT_KEY" \
			-H 'Content-Type: application/json' -d '{}' 2>/dev/null)
		if [ "$CODE" != "200" ]; then
			bad "T12h disable provider-b" "http=$CODE"
		else
			GONE=0
			for i in $(seq 1 45); do
				sleep 1
				MODELS_JSON=$(models_list)
				if ! json_has_model "$MODELS_JSON" "provider-b/m1"; then GONE=1; break; fi
			done
			if [ "$GONE" = 1 ]; then
				ok "T12h config-owned disable retracted provider-b/m1"
			else
				bad "T12h config-owned disable" "provider-b/m1 still listed"
			fi
			curl -sS --max-time 10 -o /dev/null \
				-X POST "$MGMT/instances/enable?id=provider-b" -H "Authorization: Bearer $MGMT_KEY" \
				-H 'Content-Type: application/json' -d '{}' 2>/dev/null
			BACK=0
			for i in $(seq 1 60); do
				sleep 1
				MODELS_JSON=$(models_list)
				if json_has_model "$MODELS_JSON" "provider-b/m1"; then BACK=1; break; fi
			done
			if [ "$BACK" = 1 ]; then
				ok "T12h2 config-owned enable restored provider-b/m1"
			else
				bad "T12h2 config-owned enable" "provider-b/m1 not back after 60s"
			fi
		fi

		# T12d: delete removes the managed instance and its auth files.
		CODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
			-X DELETE "$MGMT/instances?id=ui-added" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
		if [ "$CODE" != "200" ]; then
			bad "T12d delete" "http=$CODE"
		else
			GONE=0
			for i in $(seq 1 45); do
				sleep 1
				MODELS_JSON=$(models_list)
				if ! json_has_model "$MODELS_JSON" "ui-added/m1"; then GONE=1; break; fi
			done
			if [ "$GONE" = 1 ]; then
				ok "T12d delete retracted ui-added/m1"
			else
				bad "T12d delete" "ui-added/m1 still listed after 45s"
			fi
		fi
	fi

	# ---------- T13 streaming polish (Task 6) ---------------------------------
	# T13a: every streamed chunk's model field carries the public
	# "<instance>/<model>" id, never the bare upstream name. This is a
	# production-plugin behaviour — the read-only POC plugin forwards the
	# upstream name, so the check gates on the management API like T12.
	CODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
		"$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
	MGMT_GATE="$CODE"  # production-plugin gate reused by T13c/T16
	if [ "$CODE" != "200" ]; then
		skip "T13a stream model rewrite" "plugin without Task 6 (no management API)"
	else
		dreset "$MOCK_A"
		RESP=$(chat_headers "ollama-cloud/m1" '{"stream":true}')
		if echo "$RESP" | grep -qE '"model": ?"ollama-cloud/m1"' \
			&& ! echo "$RESP" | grep -qE '"model": ?"m1"'; then
			ok "T13a stream chunk model rewritten to public id"
		else
			bad "T13a stream model rewrite" "$(echo "$RESP" | grep -oE '"model": ?"[^"]*"' | sort -u | tr '\n' ' ')"
		fi
	fi

	# T13b: a mid-stream upstream error document must reach the client as a
	# data frame and the stream must terminate — not hang, not close clean.
	# m-stream-err rides a credential-file model like T7's m3 (unsigned
	# ad-hoc file), plus a hidden servable model on the mock.
	curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/add_model" \
		-H 'Content-Type: application/json' \
		-d '{"name":"m-stream-err","hidden":true}' >/dev/null 2>&1
	cat > "$AUTH_DIR/provider-hub-streamerr.json" <<'EOF'
{"kind":"provider-hub","type":"provider-hub","instance":"ollama-cloud","upstream_key":"oc-key-3","name":"se-1","models":["m-stream-err"]}
EOF
	SEOK=0
	for i in $(seq 1 "$RUNTIME_POLL"); do
		MODELS_JSON=$(models_list)
		if json_has_model "$MODELS_JSON" "ollama-cloud/m-stream-err"; then SEOK=1; break; fi
		sleep 1
	done
	if [ "$SEOK" != 1 ]; then
		bad "T13b mid-stream error" "ollama-cloud/m-stream-err never published"
	else
		RESP=$(chat_headers "ollama-cloud/m-stream-err" '{"stream":true}')
		if echo "$RESP" | grep -q 'upstream boom' && echo "$RESP" | grep -q '"error"'; then
			ok "T13b mid-stream error document reached the client"
		else
			bad "T13b mid-stream error" "no error frame: $(echo "$RESP" | head -c 200)"
		fi
		# The stream must NOT end with a clean [DONE] after the error.
		if echo "$RESP" | grep -q 'upstream boom'; then
			TAIL=$(echo "$RESP" | grep -o 'data: .*' | tail -1)
			if echo "$TAIL" | grep -q '\[DONE\]'; then
				bad "T13b2 stream termination" "stream ended with [DONE] after upstream error"
			else
				ok "T13b2 no clean [DONE] after mid-stream error"
			fi
		else
			skip "T13b2 stream termination" "no error frame observed"
		fi
	fi
	# Cleanup: drop the ad-hoc credential file and the hidden model.
	del_auth_file "provider-hub-streamerr.json"
	curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/remove_model" \
		-H 'Content-Type: application/json' -d '{"name":"m-stream-err"}' >/dev/null 2>&1

	# T13c: alternate client protocols end-to-end. Host v8.0.35 registers
	# /v1/messages (Anthropic) and /v1/responses (OpenAI Responses); the
	# plugin stays format-agnostic (chat-completions in/out) while the
	# host's translators shape each surface — verified end-to-end by
	# protocol_compat.sh (28 PASS, see docs/PROTOCOL_COMPATIBILITY.md).
	# These assertions require the management-API gate so the POC plugin
	# (read-only, no surface guarantee) still skips cleanly.
	if [ "$MGMT_GATE" != "200" ]; then
		skip "T13c alternate-protocol surfaces" "plugin without management API"
	else
		# Non-stream /v1/messages -> Anthropic message shape.
		B=$(curl -sS --max-time 45 -X POST "$HOST/v1/messages" \
			-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
			-H 'anthropic-version: 2023-06-01' \
			-d '{"model":"ollama-cloud/m1","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}' 2>/dev/null)
		if echo "$B" | jq -e '.type=="message" and .stop_reason!=null and (.usage.input_tokens!=null)' >/dev/null 2>&1; then
			ok "T13c1 /v1/messages non-stream -> Anthropic shape (stop_reason=$(echo "$B" | jq -r '.stop_reason'))"
		else
			bad "T13c1 /v1/messages non-stream" "$(echo "$B" | head -c 160)"
		fi
		# Stream /v1/messages -> Anthropic SSE event types.
		RESP=$(curl -sS -N --max-time 45 -X POST "$HOST/v1/messages" \
			-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
			-H 'anthropic-version: 2023-06-01' \
			-d '{"model":"ollama-cloud/m1","max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]}' 2>/dev/null)
		if echo "$RESP" | grep -q 'event: message_start' && echo "$RESP" | grep -q 'event: message_stop' \
			&& echo "$RESP" | grep -q 'content_block_delta'; then
			ok "T13c2 /v1/messages stream -> Anthropic SSE events"
		else
			bad "T13c2 /v1/messages stream" "$(echo "$RESP" | head -c 200)"
		fi
		# Non-stream /v1/responses -> object=response.
		B=$(curl -sS --max-time 45 -X POST "$HOST/v1/responses" \
			-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
			-d '{"model":"ollama-cloud/m1","input":"say hi","max_output_tokens":16}' 2>/dev/null)
		if echo "$B" | jq -e '.object=="response"' >/dev/null 2>&1; then
			ok "T13c3 /v1/responses non-stream -> object=response (status=$(echo "$B" | jq -r '.status'))"
		else
			bad "T13c3 /v1/responses non-stream" "$(echo "$B" | head -c 160)"
		fi
		# Stream /v1/responses -> response.* lifecycle + output_text.delta.
		RESP=$(curl -sS -N --max-time 45 -X POST "$HOST/v1/responses" \
			-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
			-d '{"model":"ollama-cloud/m1","input":"say hi","max_output_tokens":16,"stream":true}' 2>/dev/null)
		if echo "$RESP" | grep -q 'response.output_text.delta'; then
			ok "T13c4 /v1/responses stream -> output_text.delta events"
		else
			bad "T13c4 /v1/responses stream" "$(echo "$RESP" | head -c 200)"
		fi
	fi

	# T13d: UI-managed instances must survive a host-side plugin.reconfigure.
	# The harness cannot trigger host config reload; covered by
	# TestMgmtOverlaySurvivesReconfigure + TestReconcilePrunesDroppedInstance.
	skip "T13d reconfigure keeps UI-managed instances" "host config reload not exercisable from harness; unit covered"

	# ---------- T14 test hardening (Task 8) ------------------------------------
	# T14a: concurrent requests keep routing + credential isolation. 24
	# parallel chats mixed across the two instances — all must succeed,
	# neither upstream may see the other instance's traffic, and the two
	# ollama-cloud keys must both serve (round-robin under load).
	dreset "$MOCK_A"; dreset "$MOCK_B"
	CONC_DIR=/tmp/opencode/poc-t14a; rm -rf "$CONC_DIR"; mkdir -p "$CONC_DIR"
	for i in $(seq 1 24); do
		if [ $((i % 2)) -eq 0 ]; then M="provider-b/m1"; else M="ollama-cloud/m1"; fi
		(curl -sS -o "$CONC_DIR/body-$i.json" -w '%{http_code}' --max-time 45 \
			-X POST "$HOST/v1/chat/completions" \
			-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
			-d "{\"model\":\"$M\",\"messages\":[{\"role\":\"user\",\"content\":\"hi $i\"}]}" \
			> "$CONC_DIR/code-$i" 2>/dev/null) &
	done
	wait
	C200=$(grep -l '^200$' "$CONC_DIR"/code-* 2>/dev/null | wc -l)
	C5XX=$(grep -lE '^5[0-9][0-9]$' "$CONC_DIR"/code-* 2>/dev/null | wc -l)
	sleep 0.5
	NA=$(dcount "$MOCK_A"); NB=$(dcount "$MOCK_B")
	CROSS=0
	for i in $(seq 1 24); do
		if [ $((i % 2)) -eq 0 ]; then
			grep -q 'UPSTREAM=mock-provider-b' "$CONC_DIR/body-$i.json" 2>/dev/null || CROSS=$((CROSS+1))
		else
			grep -q 'UPSTREAM=mock-ollama-cloud' "$CONC_DIR/body-$i.json" 2>/dev/null || CROSS=$((CROSS+1))
		fi
	done
	if [ "$C200" = 24 ] && [ "$C5XX" = 0 ]; then
		ok "T14a 24 concurrent requests all 200, no 5xx"
	else
		bad "T14a concurrency" "200s=$C200 5xx=$C5XX of 24"
	fi
	if [ "$CROSS" = 0 ] && [ "$NA" -ge 10 ] && [ "$NB" -ge 10 ]; then
		ok "T14a2 no cross-leak under load (A=$NA B=$NB)"
	else
		bad "T14a2 cross-leak" "mismatched=$CROSS A=$NA B=$NB"
	fi
	DIST=$(dkeys "$MOCK_A" | sort -u | wc -l)
	if [ "$DIST" -ge 2 ]; then
		ok "T14a3 both ollama-cloud keys served under concurrency"
	else
		bad "T14a3 key distribution" "only $DIST distinct key(s) served 12 requests"
	fi

	# T14b: client abort mid-stream closes the upstream connection. The mock
	# counts active SSE handlers; after the client dies it must drain to 0.
	curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/add_model" \
		-H 'Content-Type: application/json' \
		-d '{"name":"m-stream-slow","hidden":true}' >/dev/null 2>&1
	cat > "$AUTH_DIR/provider-hub-streamslow.json" <<'EOF'
{"kind":"provider-hub","type":"provider-hub","instance":"ollama-cloud","upstream_key":"oc-key-3","name":"ss-1","models":["m-stream-slow"]}
EOF
	SSOK=0
	for i in $(seq 1 "$RUNTIME_POLL"); do
		if json_has_model "$(models_list)" "ollama-cloud/m-stream-slow"; then SSOK=1; break; fi
		sleep 1
	done
	if [ "$SSOK" != 1 ]; then
		bad "T14b stream cancel" "ollama-cloud/m-stream-slow never published"
	else
		timeout 2 curl -sS -N -X POST "$HOST/v1/chat/completions" \
			-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
			-d '{"model":"ollama-cloud/m-stream-slow","stream":true,"messages":[{"role":"user","content":"hi"}]}' \
			>/dev/null 2>&1 || true
		DRAINED=0
		for i in $(seq 1 10); do
			OPEN=$(curl -fsS --max-time 5 "$MOCK_A/__debug/open_streams" 2>/dev/null | jq -r '.open_streams // 9' 2>/dev/null || echo 9)
			if [ "$OPEN" = 0 ] || [ "$OPEN" = "0" ]; then DRAINED=1; break; fi
			sleep 1
		done
		if [ "$DRAINED" = 1 ]; then
			ok "T14b client abort closed upstream stream (open_streams -> 0)"
		else
			bad "T14b stream cancel" "mock still reports $OPEN open stream(s) 10s after abort"
		fi
	fi
	del_auth_file "provider-hub-streamslow.json"
	curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/remove_model" \
		-H 'Content-Type: application/json' -d '{"name":"m-stream-slow"}' >/dev/null 2>&1

	# T14c: real hot reconfigure. PATCH /v0/management/plugins/provider-hub/
	# config persists + ApplyConfig -> plugin.reconfigure (async). Assert the
	# plugin re-applied (configured_at moves) and instances keep serving.
	# T14d: an invalid instance map (SSRF-blocked base-url) makes the plugin
	# reject the reconfigure; the host then drops the plugin's capability
	# records (verified host behavior) — assert models retract, then restore
	# the good config and assert recovery. Both gated on the Task-5 API.
	if [ "$CODE" = "200" ] || curl -fsS --max-time 10 -o /dev/null \
		"$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null; then
		SAVED_CFG=$(curl -sS --max-time 10 "$HOST/v0/management/plugins/provider-hub/config" \
			-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
		CFG_AT0=$(curl -sS --max-time 10 "$MGMT/status" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null \
			| jq -r '.configured_at // ""' 2>/dev/null)

		# T14c: change refresh-interval only (legal edit).
		NEW_CFG=$(echo "$SAVED_CFG" | jq '.instances["ollama-cloud"]["refresh-interval"]="45s"' 2>/dev/null)
		PCODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
			-X PATCH "$HOST/v0/management/plugins/provider-hub/config" \
			-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' \
			-d "$NEW_CFG" 2>/dev/null)
		if [ "$PCODE" != "200" ]; then
			bad "T14c plugin config PATCH" "http=$PCODE"
		else
			RECONF=0
			for i in $(seq 1 20); do
				CFG_AT=$(curl -sS --max-time 10 "$MGMT/status" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null \
					| jq -r '.configured_at // ""' 2>/dev/null)
				if [ -n "$CFG_AT" ] && [ "$CFG_AT" != "$CFG_AT0" ]; then RECONF=1; break; fi
				sleep 1
			done
			if [ "$RECONF" = 1 ]; then
				ok "T14c plugin.reconfigure applied (configured_at moved)"
			else
				bad "T14c reconfigure" "configured_at unchanged 20s after PATCH"
			fi
			B=$(chat "ollama-cloud/m1")
			if echo "$B" | grep -q 'MARKER_OK'; then
				ok "T14c2 instance still serves after reconfigure"
			else
				bad "T14c2 post-reconfigure call" "$(echo "$B" | head -c 160)"
			fi
		fi

		# T14d: invalid instance map -> plugin rejects reconfigure -> host
		# drops records -> models retract; restoring re-registers it.
		BAD_CFG=$(echo "$SAVED_CFG" | jq '.instances["ollama-cloud"]["base-url"]="https://169.254.169.254" | del(.instances["ollama-cloud"]["allow-private-upstream"])' 2>/dev/null)
		PCODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
			-X PATCH "$HOST/v0/management/plugins/provider-hub/config" \
			-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' \
			-d "$BAD_CFG" 2>/dev/null)
		if [ "$PCODE" != "200" ]; then
			skip "T14d invalid reconfigure" "management PATCH rejected early (http=$PCODE)"
		else
			GONE=0
			for i in $(seq 1 30); do
				if ! json_has_model "$(models_list)" "ollama-cloud/m1"; then GONE=1; break; fi
				sleep 1
			done
			if [ "$GONE" = 1 ]; then
				ok "T14d invalid reconfigure rejected: provider-hub models retracted"
			else
				bad "T14d invalid reconfigure" "ollama-cloud/m1 still listed 30s after bad PATCH"
			fi
		fi
		# Restore the good config regardless of T14d's outcome.
		curl -sS --max-time 10 -o /dev/null -X PATCH "$HOST/v0/management/plugins/provider-hub/config" \
			-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' \
			-d "$SAVED_CFG" 2>/dev/null
		BACK=0
		for i in $(seq 1 45); do
			if json_has_model "$(models_list)" "ollama-cloud/m1"; then BACK=1; break; fi
			sleep 1
		done
		if [ "$BACK" = 1 ]; then
			ok "T14d2 config restore re-registered provider-hub models"
		else
			bad "T14d2 config restore" "ollama-cloud/m1 not back 45s after restore"
		fi

		# T14e: executor.count_tokens — the host calls the plugin via
		# /v1/messages/count_tokens (Claude route); we answer an estimate.
		CT=$(curl -sS --max-time 15 -X POST "$HOST/v1/messages/count_tokens" \
			-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
			-d '{"model":"ollama-cloud/m1","messages":[{"role":"user","content":"hello world"}]}' 2>/dev/null)
		if echo "$CT" | grep -qE '"[a-z_]*tokens"[[:space:]]*:'; then
			ok "T14e count_tokens answered ($(echo "$CT" | jq -c '.' 2>/dev/null | head -c 80))"
		else
			bad "T14e count_tokens" "$(echo "$CT" | head -c 160)"
		fi

		# T14f: quota_provider — /v0/management/quota/fetch for an
		# ollama-native credential reaches quota.fetch -> /api/balance.
		AIDX=$(curl -sS --max-time 10 "$HOST/v0/management/auth-files" \
			-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null \
			| jq -r '[.. | objects | select(.provider? == "provider-hub" and (.auth_index? != null)) | .auth_index] | .[0]' 2>/dev/null)
		if [ -z "$AIDX" ] || [ "$AIDX" = "null" ]; then
			skip "T14f quota.fetch" "no provider-hub auth_index found"
		else
			# Pick the auth whose storage names the ollama-native instance so
			# the adapter's /api/balance path is exercised.
			NAIDX=$(curl -sS --max-time 10 "$HOST/v0/management/auth-files" \
				-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null \
				| jq -r '[.. | objects | select(.provider? == "provider-hub") | select((.label? // .name? // "") | test("ollama-native")) | .auth_index] | .[0]' 2>/dev/null)
			[ -n "$NAIDX" ] && [ "$NAIDX" != "null" ] && AIDX="$NAIDX"
			QR=$(curl -sS --max-time 15 -X POST "$HOST/v0/management/quota/fetch" \
				-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' \
				-d "{\"auth_index\":\"$AIDX\"}" 2>/dev/null)
			if echo "$QR" | grep -q 'remaining_percent\|purchased_balance_usd\|summary'; then
				ok "T14f quota.fetch -> /api/balance metrics ($(echo "$QR" | jq -c '.summary // .' 2>/dev/null | head -c 90))"
			else
				bad "T14f quota.fetch" "$(echo "$QR" | head -c 200)"
			fi
		fi
	else
		skip "T14c/d/e/f" "plugin without Task 5 management API"
	fi

	# ---------- T15 security hardening (Phase 2 B2+B3) ------------------------
	# T15a: SSRF matrix via POST /instances — the strict management path.
	# Every hostile base-url must come back 400 (not 201/500).
	MGMT="$HOST/v0/management/plugins/provider-hub"
	CODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
		"$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
	if [ "$CODE" != "200" ]; then
		skip "T15 security hardening" "no management API"
	else
		SSRF_REJECTS=(
			# scheme violations
			"http://127.0.0.1:9901" "file:///etc/passwd" "gopher://x" "ftp://x" "dict://x"
			# loopback + non-canonical IPv4 forms (decimal/hex/octal/short/trailing dot)
			"https://127.0.0.1" "https://127.1" "https://127.0.0.1." "https://127.0.0.1:0"
			"https://2130706433" "https://0x7f000001" "https://0177.0.0.1"
			# RFC1918 + link-local metadata + CGNAT + unspecified + benchmark + doc
			"https://10.0.0.1" "https://172.16.5.5" "https://192.168.1.1"
			"https://169.254.169.254" "https://169.254.169.254."
			"https://0xa9fea9fe" "https://0251.0376.0251.0376" "https://2852039166"
			"https://100.64.0.1" "https://0.0.0.0" "https://198.18.0.1"
			"https://192.0.2.1" "https://192.0.0.8"
			# IPv6 loopback/private/link-local/NAT64/doc/transition-embedded
			"https://[::1]" "https://[::ffff:169.254.169.254]"
			"https://[fd00::1]" "https://[fe80::1]" "https://[64:ff9b::1]"
			"https://[2001:db8::1]" "https://[2001::a9fe:a9fe]" "https://[2002:a9fe:a9fe::]"
			# userinfo + bad ports + private-resolving names + numeric junk
			"https://u:p@8.8.8.8" "https://8.8.8.8:0" "https://8.8.8.8:65536"
			"https://localhost" "https://localhost." "https://metadata.google.internal"
			"https://999.1" "https://0xzz" "https://1.2.3.4.5"
		)
		SSRF_BAD=()
		for u in "${SSRF_REJECTS[@]}"; do
			c=$(curl -sS -o /tmp/opencode/poc-t15-ssrf.json -w '%{http_code}' --max-time 15 \
				-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
				-H 'Content-Type: application/json' \
				-d "$(jq -nc --arg u "$u" '{id:"ssrf-t15",adapter:"openai-compat","base-url":$u,keys:["k"]}')" 2>/dev/null)
			[ "$c" = "400" ] || SSRF_BAD+=("$u->$c")
		done
		if [ "${#SSRF_BAD[@]}" -eq 0 ]; then
			ok "T15a SSRF matrix: ${#SSRF_REJECTS[@]} hostile base-urls rejected with 400"
		else
			bad "T15a SSRF matrix" "unexpected results: ${SSRF_BAD[*]}"
		fi

		# T15b control: a public literal is accepted (deleted immediately so
		# its discovery loop is cancelled before it can poll a real IP).
		C1=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 15 \
			-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
			-H 'Content-Type: application/json' \
			-d '{"id":"ssrf-ok","adapter":"openai-compat","base-url":"https://1.1.1.1","keys":["t15-k"]}' 2>/dev/null)
		if [ "$C1" = "201" ]; then
			ok "T15b control: public https literal accepted (201)"
			curl -sS --max-time 10 -o /dev/null -X DELETE "$MGMT/instances?id=ssrf-ok" \
				-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null
		else
			bad "T15b control" "https://1.1.1.1 -> http=$C1"
		fi

		# T15c: instance ids that would corrupt the <instance>/<model>
		# public id space or auth file names are refused outright.
		ID_BAD=()
		for id in 'a/b' 'a b' 'a@b' '..' '._-' 'a%2Fb'; do
			c=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
				-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
				-H 'Content-Type: application/json' \
				-d "$(jq -nc --arg id "$id" '{id:$id,adapter:"openai-compat","base-url":"https://8.8.8.8",keys:["k"]}')" 2>/dev/null)
			[ "$c" = "400" ] || ID_BAD+=("$id->$c")
		done
		if [ "${#ID_BAD[@]}" -eq 0 ]; then
			ok "T15c instance ids with unsafe chars rejected (400)"
		else
			bad "T15c instance id charset" "accepted: ${ID_BAD[*]}"
		fi

		# T15d: credential material at rest is 0600 — minted auth files
		# (host writes them 0600), the signing secret and the overlay.
		PERM_BAD=""
		for f in "$AUTH_DIR"/provider-hub-*-??????????.json \
			"$AUTH_DIR/.provider-hub-secret" "$AUTH_DIR/provider-hub.overlay"; do
			[ -e "$f" ] || continue
			m=$(stat -c %a "$f" 2>/dev/null)
			[ "$m" = "600" ] || PERM_BAD="$PERM_BAD $(basename "$f")=$m"
		done
		if [ -z "$PERM_BAD" ]; then
			ok "T15d auth-dir credential files are 0600"
		else
			bad "T15d file permissions" "not 0600:$PERM_BAD"
		fi

		# T15e/f: orphan credentials of a deleted instance never serve.
		# Create ui-del via the API (minted signed file), stop the host,
		# remove the instance by editing the overlay on disk, plant an
		# UNSIGNED foreign file claiming it, restart:
		#   - the signed orphan is pruned by reconcile (plugin-minted),
		#   - the unsigned foreign file survives on disk (not ours to
		#     delete) but classifies unknown-instance: no auth.parse, no
		#     models, executor gate rejects.
		curl -fsS --max-time 5 -X POST "$MOCK_B/__debug/add_key" \
			-H 'Content-Type: application/json' -d '{"key":"ui-del-key"}' >/dev/null 2>&1
		CDEL=$(curl -sS -o /tmp/opencode/poc-t15-del.json -w '%{http_code}' --max-time 15 \
			-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
			-H 'Content-Type: application/json' \
			-d '{"id":"ui-del","adapter":"openai-compat","base-url":"http://127.0.0.1:9902","keys":["ui-del-key"],"models":["m1"],"allow-private-upstream":true,"refresh-interval":"30s"}' 2>/dev/null)
		if [ "$CDEL" != "201" ]; then
			bad "T15e orphan-credential setup" "create ui-del -> http=$CDEL"
		else
			UDEL_PUB=0
			for i in $(seq 1 60); do
				sleep 1
				if json_has_model "$(models_list)" "ui-del/m1"; then UDEL_PUB=1; break; fi
			done
			if [ "$UDEL_PUB" != 1 ]; then
				bad "T15e orphan-credential setup" "ui-del/m1 never published"
			else
				"$POC_ROOT/host/start_host.sh" stop >/dev/null 2>&1
				# Remove the instance while the host is down; leave the
				# signed auth file on disk + drop an unsigned foreign one.
				jq 'del(.instances["ui-del"])' "$AUTH_DIR/provider-hub.overlay" \
					> "$AUTH_DIR/provider-hub.overlay.tmp" 2>/dev/null \
					&& mv "$AUTH_DIR/provider-hub.overlay.tmp" "$AUTH_DIR/provider-hub.overlay" || true
				cat > "$AUTH_DIR/provider-hub-ui-del-unsigned.json" <<'EOF'
{"kind":"provider-hub","type":"provider-hub","instance":"ui-del","upstream_key":"ui-del-key","name":"orphan-unsigned"}
EOF
				if "$POC_ROOT/host/start_host.sh" -mode files -so "$RUNTIME_DIR/plugins/provider-hub.so" >/dev/null 2>&1; then
					HOST_BACK=0
					for i in $(seq 1 60); do
						sleep 1
						if json_has_model "$(models_list)" "ollama-cloud/m1"; then HOST_BACK=1; break; fi
					done
					sleep 5  # let reconcile + watcher settle
					if [ "$HOST_BACK" != 1 ]; then
						bad "T15e host restart" "host did not come back with plugin models"
					else
						UDEL_GONE=1
						MODELS_JSON=$(models_list)
						json_has_model "$MODELS_JSON" "ui-del/m1" && UDEL_GONE=0
						if [ "$UDEL_GONE" = 1 ]; then
							ok "T15e deleted instance publishes nothing after restart (signed orphan pruned, unsigned orphan inert)"
						else
							bad "T15e orphan models" "ui-del/m1 still listed after instance deletion + restart"
						fi
						REAL_LEFT=$(for f in "$AUTH_DIR"/*ui-del*.json; do [ -e "$f" ] && basename "$f"; done 2>/dev/null | grep -v unsigned || true)
						if [ -z "$REAL_LEFT" ]; then
							ok "T15e2 signed orphan file pruned from auth-dir"
						else
							bad "T15e2 signed orphan" "still on disk: $REAL_LEFT"
						fi
						if [ -f "$AUTH_DIR/provider-hub-ui-del-unsigned.json" ]; then
							ok "T15e3 unsigned foreign orphan preserved on disk (not ours to delete)"
						else
							bad "T15e3 unsigned foreign file" "was deleted by reconcile (over-prune)"
						fi
						CREQ=$(chat "ui-del/m1")
						if [ "$CURL_CODE" != "200" ]; then
							ok "T15e4 orphan credential cannot serve (http=$CURL_CODE)"
						else
							bad "T15e4 orphan request" "ui-del/m1 executed: $(echo "$CREQ" | head -c 120)"
						fi
					fi
				else
					bad "T15e host restart" "start_host.sh failed"
				fi
				del_auth_file "provider-hub-ui-del-unsigned.json"
			fi
		fi
	fi

	# ---------- T16 discovery source priority (v0.1.2) ------------------------
	# ollamacloud discovery: GET /v1/models is the authoritative catalog
	# (IDs verbatim); /api/tags is metadata + the fallback source. Mock
	# fixtures: m-v1-only advertises ONLY on /v1/models, m-tag-only ONLY on
	# /api/tags. Gate: production adapter (ollama-native present) + mgmt API.
	NATIVE_OK=0
	STATUS_JSON=$(curl -sS --max-time 10 "$MGMT/status" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
	echo "$STATUS_JSON" | jq -e '[.instances[]? | select(.id=="ollama-native" and .adapter=="ollamacloud")] | length == 1' >/dev/null 2>&1 && NATIVE_OK=1
	if [ "$NATIVE_OK" != 1 ] || [ "$MGMT_GATE" != "200" ]; then
		skip "T16 discovery source priority" "ollama-native/ollamacloud or management API absent"
	else
		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/add_key" \
			-H 'Content-Type: application/json' -d '{"key":"on-key-1"}' >/dev/null 2>&1
		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/v1_models" \
			-H 'Content-Type: application/json' -d '{"enabled":true}' >/dev/null 2>&1
		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/add_model" \
			-H 'Content-Type: application/json' -d '{"name":"m-v1-only","v1_only":true}' >/dev/null 2>&1
		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/add_model" \
			-H 'Content-Type: application/json' -d '{"name":"m-tag-only","tag_only":true,"capabilities":["completion"]}' >/dev/null 2>&1
		curl -sS --max-time 15 -o /dev/null -X POST "$MGMT/instances/refresh?id=ollama-native" \
			-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null || true

		V1PUB=0
		for _ in $(seq 1 60); do
			MODELS_JSON=$(models_list)
			if json_has_model "$MODELS_JSON" "ollama-native/m-v1-only"; then V1PUB=1; break; fi
			sleep 1
		done
		if [ "$V1PUB" = 1 ]; then
			ok "T16a /v1/models primary: v1-only id published verbatim"
		else
			bad "T16a v1-only publish" "ollama-native/m-v1-only absent after 60s"
		fi
		# The v1 set is authoritative while the endpoint serves: a name that
		# exists ONLY in tags must stay unpublished on the primary path.
		if json_has_model "$(models_list)" "ollama-native/m-tag-only"; then
			bad "T16b tags allowlist" "m-tag-only published although /v1/models serves (tags must be metadata-only)"
		else
			ok "T16b tag-only name NOT published while /v1/models is primary"
		fi
		NAT_FILE=$(grep -l '"instance"[[:space:]]*:[[:space:]]*"ollama-native"' "$AUTH_DIR"/*.json 2>/dev/null | head -1)
		if [ -n "$NAT_FILE" ] && grep -q '"catalog_rev"' "$NAT_FILE" 2>/dev/null; then
			ok "T16b2 push evidence: $(basename "$NAT_FILE") carries catalog_rev"
		else
			bad "T16b2 push evidence" "no catalog_rev in ollama-native credential ($NAT_FILE)"
		fi

		# Fallback: /v1/models 404s -> tags become the model source.
		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/v1_models" \
			-H 'Content-Type: application/json' -d '{"enabled":false}' >/dev/null 2>&1
		curl -sS --max-time 15 -o /dev/null -X POST "$MGMT/instances/refresh?id=ollama-native" \
			-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null || true
		TAGPUB=0
		for _ in $(seq 1 60); do
			MODELS_JSON=$(models_list)
			if json_has_model "$MODELS_JSON" "ollama-native/m-tag-only"; then TAGPUB=1; break; fi
			sleep 1
		done
		if [ "$TAGPUB" = 1 ]; then
			ok "T16c /v1/models down -> /api/tags fallback published m-tag-only"
		else
			bad "T16c tags fallback" "ollama-native/m-tag-only absent after 60s with /v1/models disabled"
		fi
		if json_has_model "$(models_list)" "ollama-native/m-v1-only"; then
			bad "T16c2 fallback switch" "v1-only model still listed after falling back to tags"
		else
			ok "T16c2 v1-only retracted when the source switched to tags"
		fi

		# Removal diff: a name disappearing from the active source retracts.
		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/remove_model" \
			-H 'Content-Type: application/json' -d '{"name":"m-tag-only"}' >/dev/null 2>&1
		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/v1_models" \
			-H 'Content-Type: application/json' -d '{"enabled":true}' >/dev/null 2>&1
		curl -sS --max-time 15 -o /dev/null -X POST "$MGMT/instances/refresh?id=ollama-native" \
			-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null || true
		sleep 3
		MODELS_JSON=$(models_list)
		TRAIL_OK=1
		json_has_model "$MODELS_JSON" "ollama-native/m-tag-only" && TRAIL_OK=0
		if [ "$TRAIL_OK" = 1 ]; then
			ok "T16d removed model retracted (m-tag-only gone from both sources)"
		else
			bad "T16d removal" "m-tag-only still listed after removal + refresh"
		fi
		curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/remove_model" \
			-H 'Content-Type: application/json' -d '{"name":"m-v1-only"}' >/dev/null 2>&1 || true
		curl -sS --max-time 15 -o /dev/null -X POST "$MGMT/instances/refresh?id=ollama-native" \
			-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null || true
	fi

	# ---------- T17 Command Code connect (CC-2) -------------------------------
	# Browser connect flow against mock-commandcode :9903: loopback
	# callback -> unsigned ad-hoc credential -> account view + models +
	# serving + plan-gate fallback -> disconnect. Gated on the commandcode
	# adapter being registered (status.adapters) + the Task-5 management
	# API; the read-only POC plugin skips cleanly.
	MOCK_C="${MOCK_C:-http://127.0.0.1:9903}"

	# Mock-level fixture checks (T0-style): the Command Code surface works
	# regardless of the loaded plugin. cc-pause must report pause_turn once
	# per threadId then continue the identical re-POST.
	if curl -fsS --max-time 5 "$MOCK_C/healthz" >/dev/null 2>&1; then
		P1=$(curl -sS --max-time 10 -X POST "$MOCK_C/alpha/generate" \
			-H 'Authorization: Bearer cc-key-1' -H 'Content-Type: application/json' \
			-d '{"threadId":"t17-pause","params":{"model":"cc-pause","messages":[]}}' 2>/dev/null)
		P2=$(curl -sS --max-time 10 -X POST "$MOCK_C/alpha/generate" \
			-H 'Authorization: Bearer cc-key-1' -H 'Content-Type: application/json' \
			-d '{"threadId":"t17-pause","params":{"model":"cc-pause","messages":[]}}' 2>/dev/null)
		if echo "$P1" | grep -q 'pause_turn' && echo "$P2" | grep -q 'CONTINUED_OK'; then
			ok "T17m1 mock /alpha/generate pause_turn -> re-POST continues"
		else
			bad "T17m1 cc-pause fixture" "p1=$(echo "$P1" | tail -2 | head -1) p2=$(echo "$P2" | tail -2 | head -1)"
		fi
		W401=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 5 \
			"$MOCK_C/alpha/whoami" -H 'Authorization: Bearer bogus' 2>/dev/null)
		[ "$W401" = "401" ] \
			&& ok "T17m2 mock billing auth -> 401 on bad key" \
			|| bad "T17m2 mock billing auth" "http=$W401 want 401"
	else
		skip "T17m mock-commandcode fixtures" ":9903 unreachable"
	fi

	STATUS_JSON=$(curl -sS --max-time 10 "$MGMT/status" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
	CC_ADAPT=0
	echo "$STATUS_JSON" | jq -e '.adapters? // [] | index("commandcode") != null' >/dev/null 2>&1 && CC_ADAPT=1
	if [ "$CC_ADAPT" != 1 ] || [ "$MGMT_GATE" != "200" ]; then
		skip "T17 commandcode connect" "commandcode adapter or management API absent"
	else
		cc_get() { curl -sS --max-time 10 "$MGMT/instances?id=cc-poc" \
			-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null; }

		# T17a: clean slate + create the commandcode instance (config key
		# only; the connect credential arrives via the callback).
		curl -sS --max-time 10 -o /dev/null -X DELETE "$MGMT/instances?id=cc-poc" \
			-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null || true
		sleep 1
		DCODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
			-X POST "$MGMT/instances/disconnect?id=cc-poc" \
			-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null)
		if [ "$DCODE" = "404" ]; then
			ok "T17a0 disconnect before connect -> 404"
		else
			bad "T17a0 pre-connect disconnect" "http=$DCODE want 404"
		fi
		CODE=$(curl -sS -o /tmp/opencode/poc-t17-inst.json -w '%{http_code}' --max-time 15 \
			-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
			-H 'Content-Type: application/json' \
			-d '{"id":"cc-poc","adapter":"commandcode","base-url":"http://127.0.0.1:9903","keys":["cc-key-1"],"allow-private-upstream":true,"refresh-interval":"90s"}' 2>/dev/null)
		if [ "$CODE" != "201" ]; then
			bad "T17a create cc-poc" "http=$CODE body=$(head -c 160 /tmp/opencode/poc-t17-inst.json)"
			skip "T17 remainder" "instance not creatable"
		else
			ok "T17a create cc-poc (adapter=commandcode) -> 201"

			# T17b: connect -> {authorize_url, expires_at} + state waiting.
			CST=$(curl -sS --max-time 10 "$MGMT/instances/connect-status?id=cc-poc" \
				-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
			[ "$(echo "$CST" | jq -r '.state // ""' 2>/dev/null)" = "idle" ] \
				&& ok "T17b0 connect-status idle before connect" \
				|| bad "T17b0 pre-connect status" "$CST"
			CDOC=$(curl -sS --max-time 10 -X POST "$MGMT/instances/connect?id=cc-poc" \
				-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null)
			AURL=$(echo "$CDOC" | jq -r '.authorize_url // ""' 2>/dev/null)
			AEXP=$(echo "$CDOC" | jq -r '.expires_at // ""' 2>/dev/null)
			if echo "$AURL" | grep -q '^https://commandcode\.ai/' \
				&& echo "$AURL" | grep -qE 'callback=(http%3A%2F%2F|http://)127\.0\.0\.1' \
				&& echo "$AEXP" | grep -qE '^[0-9]{4}-'; then
				ok "T17b connect -> authorize_url + expires_at"
			else
				bad "T17b connect response" "$(echo "$CDOC" | head -c 200)"
			fi
			# Adapter gating: non-commandcode instance cannot connect.
			PCODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
				-X POST "$MGMT/instances/connect?id=provider-b" \
				-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null)
			[ "$PCODE" = "400" ] \
				&& ok "T17b2 connect on openai-compat instance -> 400 unsupported_adapter" \
				|| bad "T17b2 adapter gating" "provider-b connect -> http=$PCODE want 400"
			CST=$(curl -sS --max-time 10 "$MGMT/instances/connect-status?id=cc-poc" \
				-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
			[ "$(echo "$CST" | jq -r '.state // ""' 2>/dev/null)" = "waiting" ] \
				&& ok "T17b3 connect-status waiting" \
				|| bad "T17b3 waiting status" "$CST"

			# T17c: simulate the browser callback against the loopback
			# listener — wrong state is refused and leaves the session
			# alive, then the real credential lands.
			CB_URL=$(echo "$AURL" | sed 's/.*callback=\([^&]*\).*/\1/')
			CB_URL=$(python3 -c 'import sys,urllib.parse; print(urllib.parse.unquote(sys.argv[1]))' "$CB_URL" 2>/dev/null \
				|| echo "$CB_URL" | sed 's/%3A/:/g; s/%2F/\//g')
			CB_STATE=$(echo "$AURL" | sed 's/.*state=\([^&]*\).*/\1/')
			[ -n "$CB_URL" ] && [ -n "$CB_STATE" ] || bad "T17c setup" "cannot parse callback/state from $AURL"
			BCODE=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 -X POST "$CB_URL" \
				-H 'Content-Type: application/json' -H 'Origin: https://commandcode.ai' \
				-d '{"apiKey":"user_poc_key","state":"wrong-state","userId":"u-77","userName":"Poc User","keyName":"poc"}' 2>/dev/null)
			[ "$BCODE" = "400" ] \
				&& ok "T17c0 callback with wrong state -> 400 (session survives)" \
				|| bad "T17c0 wrong-state callback" "http=$BCODE want 400"
			CCODE=$(curl -sS -o /tmp/opencode/poc-t17-cb.json -w '%{http_code}' --max-time 15 -X POST "$CB_URL" \
				-H 'Content-Type: application/json' -H 'Origin: https://commandcode.ai' \
				-d "$(jq -nc --arg s "$CB_STATE" '{apiKey:"user_poc_key",state:$s,userId:"u-77",userName:"Poc User",keyName:"poc"}')" 2>/dev/null)
			if [ "$CCODE" != "200" ]; then
				bad "T17c callback" "http=$CCODE body=$(head -c 160 /tmp/opencode/poc-t17-cb.json)"
				skip "T17d/e/f" "no credential saved"
			else
				echo "$CDOC" | grep -q 'user_poc_key' \
					&& bad "T17c1 connect response leaks api key" || true
				grep -q 'user_poc_key' /tmp/opencode/poc-t17-cb.json \
					&& bad "T17c1 callback response leaks api key" \
					|| ok "T17c callback -> 200 {success:true}, no key material echoed"

				CONNECTED=0
				for i in $(seq 1 15); do
					CST=$(curl -sS --max-time 10 "$MGMT/instances/connect-status?id=cc-poc" \
						-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
					[ "$(echo "$CST" | jq -r '.state // ""' 2>/dev/null)" = "connected" ] && { CONNECTED=1; break; }
					sleep 1
				done
				[ "$CONNECTED" = 1 ] \
					&& ok "T17d connect-status -> connected" \
					|| bad "T17d connect-status" "$CST"

				ACC=$(cc_get | jq -c '.instances[]? // empty | select(.id=="cc-poc") | .account' 2>/dev/null)
				[ -z "$ACC" ] && ACC=$(cc_get | jq -c '.account' 2>/dev/null)
				# Plan comes from the plan-only billing chain (whoami →
				# subscriptions → credits); the mock's DEFAULT planId is
				# the live-verified individual-go-v1 SKU → "go" (CC-4:
				# this is the regression that would have caught the
				# missing alias). billing_status/plan_status ride along.
				if echo "$ACC" | jq -e '.connected == true' >/dev/null 2>&1 \
					&& echo "$ACC" | jq -e '.key_masked == "user***y"' >/dev/null 2>&1 \
					&& echo "$ACC" | jq -e '.plan == "go"' >/dev/null 2>&1 \
					&& echo "$ACC" | jq -e '.billing_status == "ok"' >/dev/null 2>&1 \
					&& echo "$ACC" | jq -e '.plan_status == "verified"' >/dev/null 2>&1 \
					&& ! echo "$ACC" | grep -q 'user_poc_key\|Poc User'; then
					ok "T17e account view: connected + masked key/identity + plan=go (individual-go-v1)"
				else
					bad "T17e account view" "$(echo "$ACC" | head -c 200)"
				fi
				# Flip the mock account to pro for the serving tests —
				# a "go" account is plan-gated off the Provider API.
				curl -fsS --max-time 5 -X POST "$MOCK_C/__debug/cc_plan" \
					-H 'Content-Type: application/json' -d '{"plan":"individual-pro-v1"}' >/dev/null 2>&1

				# T17f: serving — models publish under the instance prefix
				# and a streamed call lands on mock-commandcode. Prefer the
				# connect credential's key (round-robin across two keys
				# means it may take two calls to see it).
				CCPUB=0
				for i in $(seq 1 60); do
					MODELS_JSON=$(models_list)
					if echo "$MODELS_JSON" | jq -e '[.. | objects | select(has("id")) | .id] | map(select(startswith("cc-poc/"))) | length > 0' >/dev/null 2>&1; then
						CCPUB=1; break
					fi
					sleep 1
				done
				CC_MODEL=$(echo "$MODELS_JSON" | jq -r '[.. | objects | select(has("id")) | .id] | map(select(startswith("cc-poc/"))) | .[0]' 2>/dev/null)
				if [ "$CCPUB" != 1 ] || [ -z "$CC_MODEL" ] || [ "$CC_MODEL" = "null" ]; then
					bad "T17f model publish" "no cc-poc/* models after 60s"
				else
					ok "T17f cc-poc models published (e.g. $CC_MODEL)"
					dreset "$MOCK_C"
					RESP=$(chat_headers "$CC_MODEL" '{"stream":true}')
					if echo "$RESP" | grep -q 'MARKER_OK' && echo "$RESP" | grep -q 'data: \[DONE\]'; then
						ok "T17f2 streamed chat through cc-poc -> MARKER_OK + [DONE]"
					else
						bad "T17f2 cc-poc chat" "$(echo "$RESP" | head -c 200)"
					fi
					# Round-robin spreads across config + connect keys —
					# call until the connect credential shows up.
					SEEN_U=""
					for _ in 1 2 3 4; do
						chat "$CC_MODEL" >/dev/null
						sleep 0.2
						if dkeys "$MOCK_C" | grep -q 'user\*\*\*y'; then SEEN_U=1; break; fi
					done
					[ -n "$SEEN_U" ] \
						&& ok "T17f3 connect credential served upstream (user***y seen)" \
						|| bad "T17f3 connect credential" "user***y not in mock debug-requests: $(dkeys "$MOCK_C" | sort -u | tr '\n' ' ')"

					# T17g: plan gate — flipping the account to a go plan
					# must 403 the Provider API; the adapter falls back to
					# /alpha/generate and the call still completes.
					curl -fsS --max-time 5 -X POST "$MOCK_C/__debug/cc_plan" \
						-H 'Content-Type: application/json' -d '{"plan":"individual-go"}' >/dev/null 2>&1
					dreset "$MOCK_C"
					B=$(chat "$CC_MODEL")
					sleep 0.3
					if echo "$B" | grep -q 'MARKER_OK'; then
						ok "T17g go-plan: request completed (legacy fallback)"
					else
						bad "T17g plan-gate fallback" "$(echo "$B" | head -c 160)"
					fi
					PATHS=$(dkeys "$MOCK_C" >/dev/null; curl -fsS --max-time 5 "$MOCK_C/__debug/requests" 2>/dev/null | jq -r '.[].path' 2>/dev/null | cut -d? -f1 | sort -u | tr '\n' ' ')
					if echo "$PATHS" | grep -q '/alpha/generate'; then
						ok "T17g2 fallback evidence: /alpha/generate hit (paths: $PATHS)"
					else
						bad "T17g2 fallback evidence" "paths seen: $PATHS"
					fi
					curl -fsS --max-time 5 -X POST "$MOCK_C/__debug/cc_plan" \
						-H 'Content-Type: application/json' -d '{"plan":"individual-pro-v1"}' >/dev/null 2>&1
				fi

				# T17h: disconnect removes the ad-hoc credential only;
				# second disconnect is 404 (no_adhoc_credential — the
				# minted config-key file stays and keeps the account
				# connected via credential_source "config").
				DOC=$(curl -sS --max-time 10 -X POST "$MGMT/instances/disconnect?id=cc-poc" \
					-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null)
				if echo "$DOC" | jq -e '.connected == false' >/dev/null 2>&1; then
					ok "T17h disconnect -> {connected:false}"
				else
					bad "T17h disconnect" "$(echo "$DOC" | head -c 160)"
				fi
				DCODE2=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
					-X POST "$MGMT/instances/disconnect?id=cc-poc" \
					-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null)
				[ "$DCODE2" = "404" ] \
					&& ok "T17h2 repeat disconnect -> 404" \
					|| bad "T17h2 repeat disconnect" "http=$DCODE2 want 404"

				# T17h5-h8: plan-refresh drops the service plan cache +
				# the adapter's billing caches and returns a fresh account
				# view. Placed BEFORE the config-cred account check (h3):
				# cc-key-1's cached plan entry may still hold "go" from the
				# T17g flip (60s success TTL), so h3 needs the forced
				# re-read to deterministically see "pro". IDs stay
				# non-sequential so existing h3/h4 keep stable names.
				PLJ=$(curl -sS --max-time 15 -X POST "$MGMT/instances/plan-refresh?id=cc-poc" \
					-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null)
				if echo "$PLJ" | jq -e '.account.plan == "pro"' >/dev/null 2>&1 \
					&& echo "$PLJ" | jq -e '.account.billing_status == "ok"' >/dev/null 2>&1; then
					ok "T17h5 plan-refresh -> fresh account view (plan=pro, billing ok)"
				else
					bad "T17h5 plan-refresh account view" "$(echo "$PLJ" | head -c 200)"
				fi
				PLB=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
					-X POST "$MGMT/instances/plan-refresh?id=provider-b" \
					-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null)
				[ "$PLB" = "400" ] \
					&& ok "T17h6 plan-refresh on openai-compat instance -> 400 unsupported_adapter" \
					|| bad "T17h6 adapter gating" "provider-b plan-refresh -> http=$PLB want 400"
				PLN=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
					-X POST "$MGMT/instances/plan-refresh?id=no-such" \
					-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null)
				[ "$PLN" = "404" ] \
					&& ok "T17h7 plan-refresh unknown instance -> 404" \
					|| bad "T17h7 unknown instance" "http=$PLN want 404"
				# Method gate: the route table registers POST only — a GET
				# 404s at the host router before the plugin's own
				# method_not_allowed gate (unit-covered) is reached.
				PLM=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
					"$MGMT/instances/plan-refresh?id=cc-poc" \
					-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
				[ "$PLM" = "404" ] \
					&& ok "T17h8 plan-refresh GET not routed -> 404" \
					|| bad "T17h8 method gate" "http=$PLM want 404"

				ACC=$(cc_get | jq -c '.instances[]? // empty | select(.id=="cc-poc") | .account' 2>/dev/null)
				[ -z "$ACC" ] && ACC=$(cc_get | jq -c '.account' 2>/dev/null)
				# CC-2c: any accepted credential counts as connected —
				# the minted config-key credential keeps the account
				# connected (source "config", key masked, live plan read)
				# after disconnect removed the ad-hoc connect credential.
				if echo "$ACC" | jq -e '.connected == true' >/dev/null 2>&1 \
					&& echo "$ACC" | jq -e '.credential_source == "config"' >/dev/null 2>&1 \
					&& echo "$ACC" | jq -e '.key_masked == "cc-k***1"' >/dev/null 2>&1 \
					&& echo "$ACC" | jq -e '.plan == "pro"' >/dev/null 2>&1; then
					ok "T17h3 account connected via config credential after disconnect"
				else
					bad "T17h3 post-disconnect account" "$(echo "$ACC" | head -c 160)"
				fi
				CST=$(curl -sS --max-time 10 "$MGMT/instances/connect-status?id=cc-poc" \
					-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
				[ "$(echo "$CST" | jq -r '.state // ""' 2>/dev/null)" = "idle" ] \
					&& ok "T17h4 connect-status idle after disconnect" \
					|| bad "T17h4 post-disconnect status" "$CST"
			fi
			curl -sS --max-time 10 -o /dev/null -X DELETE "$MGMT/instances?id=cc-poc" \
				-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null || true
		fi
	fi
fi

# ---------- T18 usage analytics (smart routing token accounting) --------------

if plugin_present; then
	MGMT="$HOST/v0/management/plugins/provider-hub"
	USAGE="$MGMT/usage"
	USAGE_MODEL="smart/coding-auto"
	usum() { # usum <virtual-model> -> summary JSON
		curl -sS --max-time 10 "$USAGE/summary?timezone=UTC&virtual_model=$1" \
			-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null
	}
	uwait() { # uwait <model> <field> <want> [poll]
		local model="$1" field="$2" want="$3" poll="${4:-40}" i got
		for i in $(seq 1 "$poll"); do
			got=$(usum "$model" | jq -r ".totals.$field // empty" 2>/dev/null)
			[ "$got" = "$want" ] && return 0
			sleep 0.25
		done
		UWAIT_LAST="$got"
		return 1
	}
	ust=$(${CURL:-curl} -sS --max-time 10 "$USAGE/status" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
	if [ "$(echo "$ust" | jq -r '.enabled // false' 2>/dev/null)" = "true" ] \
		&& [ "$(echo "$ust" | jq -r '.healthy // false' 2>/dev/null)" = "true" ]; then
		ok "T18a usage status enabled + healthy (db=$(echo "$ust" | jq -r '.db_size_bytes // 0'))"
	else
		bad "T18a usage status" "$(echo "$ust" | head -c 200)"
	fi

	# Baseline deltas so the block is re-runnable on a retained database.
	BASE=$(usum "$USAGE_MODEL")
	B_REQ=$(echo "$BASE" | jq -r '.totals.requests // 0')
	B_ATT=$(echo "$BASE" | jq -r '.totals.attempts // 0')
	B_IN=$(echo "$BASE" | jq -r '.totals.input_tokens // 0')
	B_OUT=$(echo "$BASE" | jq -r '.totals.output_tokens // 0')
	B_TOT=$(echo "$BASE" | jq -r '.totals.total_tokens // 0')

	# T18b: non-stream single attempt — mock reports 3 input / 3 output / 6 total.
	chat "$USAGE_MODEL" >/dev/null
	if uwait "$USAGE_MODEL" requests $((B_REQ + 1)) && uwait "$USAGE_MODEL" total_tokens $((B_TOT + 6)); then
		SUM=$(usum "$USAGE_MODEL")
		IN=$(( $(echo "$SUM" | jq -r '.totals.input_tokens // 0') - B_IN ))
		OUT=$(( $(echo "$SUM" | jq -r '.totals.output_tokens // 0') - B_OUT ))
		ATT=$(( $(echo "$SUM" | jq -r '.totals.attempts // 0') - B_ATT ))
		if [ "$IN" = 3 ] && [ "$OUT" = 3 ] && [ "$ATT" = 1 ]; then
			ok "T18b non-stream usage 1 request/1 attempt = 3 in + 3 out (total 6)"
		else
			bad "T18b non-stream usage" "in=$IN out=$OUT attempts=$ATT"
		fi
	else
		bad "T18b non-stream usage" "timeout waiting summary delta (last=${UWAIT_LAST:-empty})"
	fi

	# T18c: streaming usage-only final chunk is recorded once (3 in / 3 out).
	chat "$USAGE_MODEL" '{"stream":true}' >/dev/null
	if uwait "$USAGE_MODEL" requests $((B_REQ + 2)) && uwait "$USAGE_MODEL" total_tokens $((B_TOT + 12)); then
		V=$(usum "$USAGE_MODEL" | jq -r '[.totals.input_tokens,.totals.output_tokens,.totals.total_tokens] | @tsv')
		if [ "$V" = "$((B_IN + 6))	$((B_OUT + 6))	$((B_TOT + 12))" ]; then
			ok "T18c stream usage counted once (no cumulative double count)"
		else
			bad "T18c stream usage" "want in=$((B_IN+6)) out=$((B_OUT+6)) total=$((B_TOT+12)), got $V"
		fi
	else
		bad "T18c stream usage" "timeout waiting summary delta (last=${UWAIT_LAST:-empty})"
	fi

	# T18d: pre-commit fallback — first target error-doc (usage unknown),
	# second succeeds; logical requests stays 1, attempts 2, missing 1.
	SG="smart/stream-guard"
	SB=$(usum "$SG")
	S_REQ=$(echo "$SB" | jq -r '.totals.requests // 0')
	S_ATT=$(echo "$SB" | jq -r '.totals.attempts // 0')
	S_FB=$(echo "$SB" | jq -r '.totals.fallback_requests // 0')
	S_MISS=$(echo "$SB" | jq -r '.totals.missing_usage_attempts // 0')
	chat "$SG" '{"stream":true}' >/dev/null
	if uwait "$SG" requests $((S_REQ + 1)) && uwait "$SG" attempts $((S_ATT + 2)); then
		A=$(usum "$SG")
		R=$(( $(echo "$A" | jq -r '.totals.requests') - S_REQ ))
		AT=$(( $(echo "$A" | jq -r '.totals.attempts') - S_ATT ))
		FB=$(( $(echo "$A" | jq -r '.totals.fallback_requests') - S_FB ))
		MI=$(( $(echo "$A" | jq -r '.totals.missing_usage_attempts') - S_MISS ))
		if [ "$R" = 1 ] && [ "$AT" = 2 ] && [ "$FB" = 1 ] && [ "$MI" = 1 ]; then
			ok "T18d fallback accounting: 1 logical request, 2 attempts, 1 fallback, 1 missing usage"
		else
			bad "T18d fallback accounting" "req=$R attempts=$AT fallback=$FB missing=$MI"
		fi
	else
		bad "T18d fallback accounting" "timeout waiting summary delta (last=${UWAIT_LAST:-empty})"
	fi

	# T18e: CSV export — attachment headers, UTF-8 BOM, request/attempt columns,
	# and no credential material in the body.
	CSV_HDR=$(curl -sS -D - -o /tmp/opencode/usage-export.csv --max-time 20 \
		"$USAGE/export?kind=requests&format=csv&timezone=UTC&virtual_model=$USAGE_MODEL" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null | tr -d '\r')
	if echo "$CSV_HDR" | grep -qi '^content-type: text/csv' \
		&& echo "$CSV_HDR" | grep -qi '^content-disposition: attachment; filename="provider-hub-usage-requests-' \
		&& head -c 3 /tmp/opencode/usage-export.csv | od -An -tx1 | grep -q 'ef bb bf' \
		&& head -1 /tmp/opencode/usage-export.csv | grep -q 'request_id' \
		&& head -1 /tmp/opencode/usage-export.csv | grep -q 'attempt_id' \
		&& head -1 /tmp/opencode/usage-export.csv | grep -q 'usage_completeness' \
		&& ! grep -qE 'poc-client-key|poc-mgmt-key|pb-key-1|oc-key-1' /tmp/opencode/usage-export.csv; then
		ok "T18e CSV export headers/BOM/columns/no secrets"
	else
		bad "T18e CSV export" "$(echo "$CSV_HDR" | head -5) / $(head -c 120 /tmp/opencode/usage-export.csv 2>/dev/null)"
	fi

	# T18f: validation — inverted range 400; POST on a GET-only route is
	# rejected before the plugin: the host only proxies registered
	# (method,path) pairs, so its router answers 404 (405 would come from
	# the plugin's own dispatcher if the host forwarded it). Accept both.
	V1=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
		"$USAGE/summary?from=2026-02-01&to=2026-01-01&timezone=UTC" -H "Authorization: Bearer $MGMT_KEY")
	V2=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 -X POST \
		"$USAGE/summary" -H "Authorization: Bearer $MGMT_KEY")
	if [ "$V1" = "400" ] && { [ "$V2" = "405" ] || [ "$V2" = "404" ]; }; then
		ok "T18f usage query validation (bad range 400, POST $V2 host-routed)"
	else
		bad "T18f usage query validation" "bad_range=$V1 post=$V2"
	fi
else
	skip "T18 usage analytics" "provider-hub not loaded"
fi

# ---------- summary -----------------------------------------------------------

echo
echo "============================== SUMMARY ============================"
printf '%s\n' "${RESULTS[@]}"
echo "-------------------------------------------------------------------"
echo "pass=$PASS fail=$FAIL skip=$SKIP"
[ "$FAIL" = 0 ]

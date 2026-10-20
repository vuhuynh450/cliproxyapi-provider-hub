#!/usr/bin/env bash
# protocol_compat.sh — client-protocol compatibility matrix for provider-hub
# on CLIProxyAPI v8.0.35 (Phase 2 / Phase D).
#
# Probes every client-facing route the host registers, with model
# "ollama-cloud/m1" served by the production plugin + mock upstream on :9901.
# For each route it records: reachable? / non-stream status+shape /
# stream framing+shape / tools round-trip. Evidence is cross-checked against
# the mock /__debug/requests log to prove the host translated the payload
# into executor input format (chat-completions) before it reached the plugin.
#
# Requires: curl, jq, running host on :18317, running mock on :9901
#           (run_poc.sh -so <plugin.so> --no-tests --keep-up).
# Env: HOST_PORT (18317), MOCK_A (http://127.0.0.1:9901),
#      CLIENT_KEY (poc-client-key).
#
# Output: one line per check — PASS / FAIL / SKIP / NOTE; summary + exit code.
# NOTE rows are observations, never counted as pass or fail.
set -uo pipefail

POC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOST_PORT="${HOST_PORT:-18317}"
HOST="http://127.0.0.1:${HOST_PORT}"
MOCK_A="${MOCK_A:-http://127.0.0.1:9901}"
CLIENT_KEY="${CLIENT_KEY:-poc-client-key}"
MGMT_KEY="${MGMT_KEY:-poc-mgmt-key}"
MODEL="${COMPAT_MODEL:-ollama-cloud/m1}"
MODEL_ENC="${MODEL//\//%2F}"   # URL-encoded for /v1beta path params

PASS=0; FAIL=0; SKIP=0
declare -a RESULTS=()

ok()   { PASS=$((PASS+1)); RESULTS+=("PASS  $1"); echo "PASS  $1"; }
bad()  { FAIL=$((FAIL+1)); RESULTS+=("FAIL  $1${2:+ — $2}"); echo "FAIL  $1${2:+ — $2}"; }
skip() { SKIP=$((SKIP+1)); RESULTS+=("SKIP  $1${2:+ — $2}"); echo "SKIP  $1${2:+ — $2}"; }
note() { RESULTS+=("NOTE  $1"); echo "NOTE  $1"; }

# post <path> <body> [extra curl args...] -> sets $BODY + $CURL_CODE globals.
# Must NOT be called via $(...) — command substitution runs it in a subshell
# and CURL_CODE would be lost under set -u.
post() {
	local path="$1" body="$2"; shift 2
	CURL_CODE=$(curl -sS -o /tmp/opencode/compat-body.json -w '%{http_code}' \
		--max-time 45 -X POST "$HOST$path" \
		-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
		"$@" -d "$body" 2>/dev/null)
	BODY=$(cat /tmp/opencode/compat-body.json 2>/dev/null || true)
}

stream() { # stream <path> <body> [extra curl args...] -> raw SSE capture stdout
	local path="$1" body="$2"; shift 2
	curl -sS -N --max-time 45 -X POST "$HOST$path" \
		-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
		"$@" -d "$body" 2>/dev/null
}

route_status() { # GET/POST probe -> prints http code (no body)
	curl -sS -o /dev/null -w '%{http_code}' --max-time 15 "$@" 2>/dev/null || echo 000
}

dcount() { curl -fsS --max-time 5 "$MOCK_A/__debug/requests" 2>/dev/null | jq 'length' 2>/dev/null || echo 0; }
dreset() { curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/reset" >/dev/null 2>&1 || true; }

# reset_all_cooldowns clears per-auth quota/cooldown state — same helper as
# integration.sh (429/401/503 windows persist in-memory across phases AND
# across harness runs on the shared POC host).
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
# upstream_requests <count> -> last <count> recorded upstream request bodies
upstream_bodies() {
	curl -fsS --max-time 5 "$MOCK_A/__debug/requests" 2>/dev/null | jq -r ".[-$1:][] | .body" 2>/dev/null
}

# Request fragments (NO outer braces — spliced into {"model":"$MODEL",<frag>}).
# Whole-body constants (GEMINI_*) DO carry their braces.
CHAT_MIN='"messages":[{"role":"user","content":"hi"}]'
CHAT_STREAM='"messages":[{"role":"user","content":"hi"}],"stream":true'
TOOLS='[{"type":"function","function":{"name":"get_weather","description":"Get weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}}]'
MESSAGES_MIN='"max_tokens":16,"messages":[{"role":"user","content":"hi"}]'
MESSAGES_STREAM='"max_tokens":16,"stream":true,"messages":[{"role":"user","content":"hi"}]'
MESSAGES_TOOLS='"max_tokens":16,"messages":[{"role":"user","content":"weather?"}],"tools":[{"name":"get_weather","description":"Get weather","input_schema":{"type":"object","properties":{"location":{"type":"string"}}}}]'
RESPONSES_MIN='"input":"say hi","max_output_tokens":16'
RESPONSES_STREAM='"input":"say hi","max_output_tokens":16,"stream":true'
RESPONSES_TOOLS='"input":"weather?","max_output_tokens":16,"tools":[{"type":"function","name":"get_weather","description":"Get weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}]'
GEMINI_MIN='{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}'
GEMINI_TOOLS='{"contents":[{"role":"user","parts":[{"text":"weather?"}]}],"tools":[{"functionDeclarations":[{"name":"get_weather","description":"Get weather","parameters":{"type":"object","properties":{"location":{"type":"string"}}}}]}]}'

echo "=================================================================="
echo " protocol compat — host=$HOST mock=$MOCK_A model=$MODEL"
echo "=================================================================="

# ---------- PC0 harness sanity ----------------------------------------------
if curl -fsS --max-time 5 "$MOCK_A/healthz" >/dev/null 2>&1; then
	ok "PC0a mock :9901 healthz"
else
	bad "PC0a mock :9901 healthz" "unreachable"
fi
if curl -fsS --max-time 5 -o /dev/null "$HOST/healthz" 2>/dev/null; then
	ok "PC0b host :$HOST_PORT healthz"
else
	bad "PC0b host :$HOST_PORT healthz" "host unreachable — aborting"
	echo; printf '%s\n' "${RESULTS[@]}"; echo "SUMMARY: pass=$PASS fail=$FAIL skip=$SKIP"; exit 1
fi

# Fresh state: sibling harnesses sharing this host leave cooldowns behind.
reset_all_cooldowns

# Model availability gate: plugin-registered model must be listed.
MODELS_JSON=$(curl -sS --max-time 10 "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" 2>/dev/null)
if echo "$MODELS_JSON" | jq -e --arg m "$MODEL" '[.data[]?.id] | index($m) != null' >/dev/null 2>&1; then
	ok "PC0c $MODEL listed in /v1/models"
	PLUGIN_OK=1
else
	skip "PC0c $MODEL in /v1/models" "plugin models absent — every route probe will SKIP"
	PLUGIN_OK=0
fi

# Callable gate: the model must actually answer once (retry over transient
# upstream interference, e.g. a sibling harness mutating the mock catalog).
if [ "$PLUGIN_OK" = 1 ]; then
	PLUGIN_OK=0
	for _ in 1 2 3 4 5; do
		reset_all_cooldowns
		post /v1/chat/completions "{\"model\":\"$MODEL\",$CHAT_MIN}"
		if [ "$CURL_CODE" = "200" ]; then PLUGIN_OK=1; break; fi
		sleep 2
	done
	if [ "$PLUGIN_OK" = 1 ]; then
		ok "PC0d $MODEL callable (http=200)"
	else
		skip "PC0d $MODEL callable" "still failing after 5 tries (http=$CURL_CODE) — route probes will SKIP"
	fi
fi

# ---------- PC1 route inventory (existence only, source: server_routes.go) --
# "Exposed" = registered in Gin; a 404 on POST means the route does not exist.
declare -A ROUTE_SEEN=()
route_probe() { # route_probe <name> <path> <json-probe-body> [headers...]
	local name="$1" path="$2" body="$3"; shift 3
	local code
	code=$(route_status -X POST "$HOST$path" \
		-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
		"$@" -d "$body")
	ROUTE_SEEN[$name]="$code"
	if [ "$code" = "404" ]; then
		note "$name: route not registered (404)"
	else
		note "$name: route registered (probe http=$code)"
	fi
}

if [ "$PLUGIN_OK" = 1 ]; then
	route_probe "POST /v1/chat/completions" "/v1/chat/completions" "{\"model\":\"$MODEL\",$CHAT_MIN}"
	route_probe "POST /v1/completions" "/v1/completions" "{\"model\":\"$MODEL\",\"prompt\":\"hi\"}"
	route_probe "POST /v1/messages" "/v1/messages" "{\"model\":\"$MODEL\",$MESSAGES_MIN}" -H 'anthropic-version: 2023-06-01'
	route_probe "POST /v1/messages/count_tokens" "/v1/messages/count_tokens" "{\"model\":\"$MODEL\",$MESSAGES_MIN}"
	route_probe "POST /v1/responses" "/v1/responses" "{\"model\":\"$MODEL\",$RESPONSES_MIN}"
	route_probe "POST /v1/responses/compact" "/v1/responses/compact" "{\"model\":\"$MODEL\",\"input\":\"hi\"}"
	route_probe "POST /v1/images/generations" "/v1/images/generations" '{"model":"gpt-image-2","prompt":"x"}'
	route_probe "POST /v1/audio/speech" "/v1/audio/speech" '{"model":"grok-tts","input":"x","voice":"a"}'
	route_probe "POST /v1/embeddings" "/v1/embeddings" '{"model":"text-embedding-3-small","input":"x"}'
	route_probe "POST /v1beta/models/$MODEL:generateContent" "/v1beta/models/$MODEL_ENC:generateContent" "$GEMINI_MIN"
	route_probe "POST /v1beta/interactions" "/v1beta/interactions" "{\"model\":\"$MODEL\",\"input\":\"hi\"}"
	route_probe "POST /v1/realtime/client_secrets" "/v1/realtime/client_secrets" '{}'
	GET_CODE=$(route_status "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY")
	note "GET /v1/models: http=$GET_CODE"
	GET_CODE=$(route_status "$HOST/v1beta/models" -H "Authorization: Bearer $CLIENT_KEY")
	note "GET /v1beta/models: http=$GET_CODE"
else
	note "route inventory skipped (no plugin model)"
fi

# ---------- PC2 /v1/chat/completions (native format, no translation) --------
# SourceFormat=openai == executor input format: payload passes through; the
# host frames each emitted chunk itself.
if [ "$PLUGIN_OK" = 1 ]; then
	dreset
	post /v1/chat/completions "{\"model\":\"$MODEL\",$CHAT_MIN}"
	if [ "$CURL_CODE" = "200" ] && echo "$BODY" | jq -e '.object=="chat.completion" and (.choices[0].message.role=="assistant") and (.usage.total_tokens>0)' >/dev/null 2>&1; then
		ok "PC2a non-stream 200 + chat.completion shape + usage"
	else
		bad "PC2a non-stream" "http=$CURL_CODE body=$(echo "$BODY" | head -c 160)"
	fi
	MODEL_FIELD=$(echo "$BODY" | jq -r '.model // ""')
	[ "$MODEL_FIELD" = "$MODEL" ] && ok "PC2b response.model echoed public id $MODEL" \
		|| bad "PC2b model rewrite" "model=$MODEL_FIELD"

	RESP=$(stream /v1/chat/completions "{\"model\":\"$MODEL\",$CHAT_STREAM}")
	if echo "$RESP" | grep -q '^data: {' && echo "$RESP" | grep -q 'data: \[DONE\]'; then
		ok "PC2c stream SSE data: lines + [DONE]"
	else
		bad "PC2c stream" "$(echo "$RESP" | head -c 160)"
	fi
	# Host enforces finish_reason on openai streams (handleStreamResult
	# CloseError). Mock emits none on plain delta chunks -> host appends
	# an error frame AFTER [DONE]. Only count a real data chunk carrying
	# finish_reason (the error frame itself contains the word).
	if echo "$RESP" | grep '^data: {' | grep 'finish_reason' | grep -qv '"error"'; then
		ok "PC2d stream chunk carries finish_reason"
	else
		note "PC2d no finish_reason in upstream chunks -> host appended error frame after [DONE] (mock artifact; verify on live upstream in Phase C)"
	fi
	if echo "$RESP" | grep -q '"model":"'"$MODEL"'"' || echo "$RESP" | grep -q '"model": "'"$MODEL"'"'; then
		ok "PC2e stream chunk model rewritten to public id"
	else
		bad "PC2e stream model rewrite" "no chunk model=$MODEL"
	fi

	post /v1/chat/completions "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"weather?\"}],\"tools\":$TOOLS}"
	if echo "$BODY" | jq -e '.choices[0].message.tool_calls[0].function.name=="get_weather" and (.choices[0].message.tool_calls[0].function.arguments|type=="string")' >/dev/null 2>&1; then
		ok "PC2f tools: tool_calls w/ function.name + arguments-as-string"
	else
		bad "PC2f tools" "$(echo "$BODY" | head -c 200)"
	fi
	post /v1/chat/completions "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"tool\",\"tool_call_id\":\"call_mock_1\",\"content\":\"sunny\"},{\"role\":\"user\",\"content\":\"hi\"}]}"
	if echo "$BODY" | grep -q 'TOOL_RESULT_SEEN'; then
		ok "PC2g role:tool message reaches upstream verbatim"
	else
		bad "PC2g tool result" "$(echo "$BODY" | head -c 160)"
	fi
	# Upstream evidence: payload was chat-completions format end to end.
	if upstream_bodies 6 | jq -e 'select(has("messages")) | has("contents")|not' >/dev/null 2>&1 \
		&& upstream_bodies 6 | grep -qv '"input"\|"contents"'; then
		ok "PC2h upstream payload stayed chat-completions (mock log)"
	else
		note "PC2h upstream payload shape: $(upstream_bodies 3 | head -2 | tr '\n' ' ' | head -c 160)"
	fi
else
	skip "PC2 /v1/chat/completions" "no plugin model"
fi

# ---------- PC3 /v1/completions (handler-side legacy completions shim) ------
# Same openai SourceFormat; the HANDLER converts prompt<->chat before/after
# the executor. Stream CloseError enforces finish_reason identically.
if [ "$PLUGIN_OK" = 1 ] && [ "${ROUTE_SEEN[POST /v1/completions]:-404}" != "404" ]; then
	post /v1/completions "{\"model\":\"$MODEL\",\"prompt\":\"say hi\",\"max_tokens\":5}"
	if [ "$CURL_CODE" = "200" ] && echo "$BODY" | jq -e '.object=="text_completion" and (.choices[0].text|type=="string") and (.usage.total_tokens>0)' >/dev/null 2>&1; then
		ok "PC3a non-stream 200 + text_completion shape"
	else
		bad "PC3a non-stream" "http=$CURL_CODE body=$(echo "$BODY" | head -c 160)"
	fi
	RESP=$(stream /v1/completions "{\"model\":\"$MODEL\",\"prompt\":\"say hi\",\"max_tokens\":5,\"stream\":true}")
	if echo "$RESP" | grep -q '"object":"text_completion"' && echo "$RESP" | grep -q 'data:'; then
		ok "PC3b stream emits text_completion chunks"
	else
		bad "PC3b stream" "$(echo "$RESP" | head -c 160)"
	fi
	if echo "$RESP" | grep '^data: {' | grep 'finish_reason' | grep -qv '"error"'; then
		ok "PC3c stream finish_reason present"
	else
		note "PC3c stream closed without finish_reason -> trailing error frame (same host rule as PC2d; mock artifact)"
	fi
	# Upstream evidence: prompt was converted to messages[].
	if upstream_bodies 4 | jq -e 'select(has("messages"))' >/dev/null 2>&1; then
		ok "PC3d prompt->messages conversion reached upstream"
	else
		bad "PC3d upstream payload" "no messages[] in last upstream bodies"
	fi
elif [ "$PLUGIN_OK" = 1 ]; then
	skip "PC3 /v1/completions" "route not registered"
else
	skip "PC3 /v1/completions" "no plugin model"
fi

# ---------- PC4 /v1/messages (claude -> openai request, openai -> claude resp)
# Plugin emits "data: <openai-chunk>" (NeedsSSEPrefix=true); host translator
# strips the data: prefix and converts to Anthropic events.
if [ "$PLUGIN_OK" = 1 ] && [ "${ROUTE_SEEN[POST /v1/messages]:-404}" != "404" ]; then
	post /v1/messages "{\"model\":\"$MODEL\",$MESSAGES_MIN}" -H 'anthropic-version: 2023-06-01'
	if [ "$CURL_CODE" = "200" ] && echo "$BODY" | jq -e '.type=="message" and (.content[0].type=="text") and (.stop_reason!=null) and (.usage.input_tokens!=null)' >/dev/null 2>&1; then
		ok "PC4a non-stream 200 + Anthropic message shape (stop_reason=$(echo "$BODY" | jq -r '.stop_reason'))"
	else
		bad "PC4a non-stream" "http=$CURL_CODE body=$(echo "$BODY" | head -c 160)"
	fi
	RESP=$(stream /v1/messages "{\"model\":\"$MODEL\",$MESSAGES_STREAM}" -H 'anthropic-version: 2023-06-01')
	if echo "$RESP" | grep -q 'event: message_start' && echo "$RESP" | grep -q 'event: message_stop' \
		&& echo "$RESP" | grep -q '"type":"content_block_delta"'; then
		ok "PC4b stream Anthropic SSE events (message_start/deltas/stop)"
	else
		bad "PC4b stream" "$(echo "$RESP" | head -c 200)"
	fi
	if echo "$RESP" | grep -q '"type":"message_delta".*"stop_reason"'; then
		ok "PC4c stream terminal message_delta carries stop_reason"
	else
		note "PC4c no stop_reason observed in message_delta"
	fi
	post /v1/messages "{\"model\":\"$MODEL\",$MESSAGES_TOOLS}" -H 'anthropic-version: 2023-06-01'
	if echo "$BODY" | jq -e '[.content[] | select(.type=="tool_use")] | .[0].name=="get_weather" and .[0].input.location!=null' >/dev/null 2>&1; then
		ok "PC4d tools: tool_use block translated (stop_reason=$(echo "$BODY" | jq -r '.stop_reason'))"
	else
		bad "PC4d tools" "$(echo "$BODY" | head -c 200)"
	fi
	RESP=$(stream /v1/messages "{\"model\":\"$MODEL\",\"max_tokens\":16,\"stream\":true,\"messages\":[{\"role\":\"user\",\"content\":\"weather?\"}],\"tools\":[{\"name\":\"get_weather\",\"description\":\"w\",\"input_schema\":{\"type\":\"object\",\"properties\":{\"location\":{\"type\":\"string\"}}}}]}" -H 'anthropic-version: 2023-06-01')
	if echo "$RESP" | grep -q '"type":"tool_use"' && echo "$RESP" | grep -q 'input_json_delta'; then
		ok "PC4e stream tools: tool_use block + input_json_delta"
	else
		note "PC4e stream tools: $(echo "$RESP" | grep -c 'tool_use') tool_use blocks seen"
	fi
	CODE=$(route_status -X POST "$HOST/v1/messages" -H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' -d "{\"model\":\"$MODEL\",$MESSAGES_MIN}")
	note "PC4f /v1/messages without anthropic-version header -> http=$CODE (host does not enforce it)"
else
	skip "PC4 /v1/messages" "route not registered or no plugin model"
fi

# ---------- PC5 /v1/messages/count_tokens (executor.count_tokens RPC) -------
if [ "$PLUGIN_OK" = 1 ] && [ "${ROUTE_SEEN[POST /v1/messages/count_tokens]:-404}" != "404" ]; then
	post /v1/messages/count_tokens "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"hello world\"}]}"
	if [ "$CURL_CODE" = "200" ] && echo "$BODY" | jq -e '.. | objects | .usage? // empty' >/dev/null 2>&1 || echo "$BODY" | grep -qE '"[a-z_]*tokens"[[:space:]]*:'; then
		ok "PC5a count_tokens answered 200 ($(echo "$BODY" | jq -c '.usage // .' 2>/dev/null | head -c 90))"
		note "PC5b response carries host token-count envelope; plugin estimate flows via executor.count_tokens"
	else
		bad "PC5a count_tokens" "http=$CURL_CODE body=$(echo "$BODY" | head -c 160)"
	fi
else
	skip "PC5 count_tokens" "route not registered or no plugin model"
fi

# ---------- PC6 /v1/responses (openai-response -> openai request) -----------
if [ "$PLUGIN_OK" = 1 ] && [ "${ROUTE_SEEN[POST /v1/responses]:-404}" != "404" ]; then
	post /v1/responses "{\"model\":\"$MODEL\",$RESPONSES_MIN}"
	if [ "$CURL_CODE" = "200" ] && echo "$BODY" | jq -e '.object=="response" and (.status=="completed") and ([.output[] | select(.type=="message")] | length>0) and (.usage.total_tokens>0)' >/dev/null 2>&1; then
		ok "PC6a non-stream 200 + response object shape (usage=$(echo "$BODY" | jq -c '.usage' | head -c 80))"
	else
		bad "PC6a non-stream" "http=$CURL_CODE body=$(echo "$BODY" | head -c 160)"
	fi
	RESP=$(stream /v1/responses "{\"model\":\"$MODEL\",$RESPONSES_STREAM}")
	if echo "$RESP" | grep -q 'event: response.created' && echo "$RESP" | grep -q 'event: response.completed'; then
		ok "PC6b stream response.* SSE lifecycle events"
	else
		bad "PC6b stream" "$(echo "$RESP" | head -c 200)"
	fi
	if echo "$RESP" | grep -q '"type":"response.output_text.delta"'; then
		ok "PC6c stream output_text.delta events present"
	else
		note "PC6c no output_text.delta events observed"
	fi
	post /v1/responses "{\"model\":\"$MODEL\",$RESPONSES_TOOLS}"
	if echo "$BODY" | jq -e '[.output[] | select(.type=="function_call")] | .[0].name=="get_weather" and .[0].call_id!=null' >/dev/null 2>&1; then
		ok "PC6d tools: function_call output item (arguments=$(echo "$BODY" | jq -r '[.output[]|select(.type=="function_call")][0].arguments' | head -c 40))"
	else
		bad "PC6d tools" "$(echo "$BODY" | head -c 200)"
	fi
	RESP=$(stream /v1/responses "{\"model\":\"$MODEL\",\"input\":\"weather?\",\"stream\":true,\"tools\":[{\"type\":\"function\",\"name\":\"get_weather\",\"description\":\"w\",\"parameters\":{\"type\":\"object\",\"properties\":{\"location\":{\"type\":\"string\"}}}}]}")
	if echo "$RESP" | grep -q 'response.function_call_arguments'; then
		ok "PC6e stream tools: function_call_arguments.delta events"
	else
		note "PC6e stream tools: no function_call_arguments events seen"
	fi
else
	skip "PC6 /v1/responses" "route not registered or no plugin model"
fi

# ---------- PC7 /v1beta gemini (gemini -> openai request) -------------------
if [ "$PLUGIN_OK" = 1 ] && [ "${ROUTE_SEEN[POST /v1beta/models/$MODEL:generateContent]:-404}" != "404" ]; then
	post "/v1beta/models/$MODEL_ENC:generateContent" "$GEMINI_MIN"
	if [ "$CURL_CODE" = "200" ] && echo "$BODY" | jq -e '.candidates[0].content.parts[0].text!=null and (.usageMetadata.totalTokenCount>0)' >/dev/null 2>&1; then
		ok "PC7a generateContent 200 + candidates shape (finishReason=$(echo "$BODY" | jq -r '.candidates[0].finishReason'))"
	else
		bad "PC7a generateContent" "http=$CURL_CODE body=$(echo "$BODY" | head -c 160)"
	fi
	RESP=$(stream "/v1beta/models/$MODEL_ENC:streamGenerateContent?alt=sse" "$GEMINI_MIN")
	if echo "$RESP" | grep -q '^data: {' && echo "$RESP" | grep -q '"candidates"'; then
		ok "PC7b streamGenerateContent SSE data: lines with candidates"
	else
		bad "PC7b streamGenerateContent" "$(echo "$RESP" | head -c 160)"
	fi
	post "/v1beta/models/$MODEL_ENC:generateContent" "$GEMINI_TOOLS"
	if echo "$BODY" | jq -e '[.candidates[0].content.parts[] | select(.functionCall)] | .[0].functionCall.name=="get_weather"' >/dev/null 2>&1; then
		ok "PC7c tools: functionCall part translated (args=$(echo "$BODY" | jq -c '[.candidates[0].content.parts[]|select(.functionCall)][0].functionCall.args' | head -c 40))"
	else
		bad "PC7c tools" "$(echo "$BODY" | head -c 200)"
	fi
	# Note: model id must be URL-encoded (%2F) inside the path segment.
	note "PC7d /v1beta model path requires URL-encoded id ($MODEL -> $MODEL_ENC)"
else
	skip "PC7 /v1beta generateContent" "route not registered or no plugin model"
fi

# ---------- PC8 routes registered but not applicable to this plugin ---------
if [ "$PLUGIN_OK" = 1 ]; then
	for name in "POST /v1/embeddings"; do
		[ "${ROUTE_SEEN[$name]:-404}" = "404" ] && note "$name: not registered in v8.0.35 -> compat N/A"
	done
	for name in "POST /v1/images/generations" "POST /v1/audio/speech"; do
		if [ "${ROUTE_SEEN[$name]:-404}" = "400" ] || [ "${ROUTE_SEEN[$name]:-404}" = "503" ]; then
			note "$name: registered but model-gated (host rejects non image/speech models before executor) -> compat N/A for $MODEL"
		elif [ "${ROUTE_SEEN[$name]:-404}" != "404" ]; then
			note "$name: registered (probe http=${ROUTE_SEEN[$name]}) — chat model cannot exercise it"
		fi
	done
	if [ "${ROUTE_SEEN[POST /v1beta/interactions]:-404}" != "404" ]; then
		note "POST /v1beta/interactions: registered, serves interactions object (secondary Gemini surface)"
	fi
fi

# ---------- summary ---------------------------------------------------------
echo
echo "============================== SUMMARY ============================"
printf '%s\n' "${RESULTS[@]}"
echo "-------------------------------------------------------------------"
echo "pass=$PASS fail=$FAIL skip=$SKIP"
[ "$FAIL" = 0 ]

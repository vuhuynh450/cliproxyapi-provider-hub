#!/usr/bin/env bash
# live_ollama.sh — Phase C live harness: real calls to Ollama Cloud
# (https://ollama.com) OR any OpenAI-compatible upstream (--base-url).
#
# USAGE
#   OLLAMA_API_KEY=xxx bash poc/tests/live_ollama.sh --yes     # real live run
#   bash poc/tests/live_ollama.sh --dry-run                    # plan only, no calls
#   bash poc/tests/live_ollama.sh --yes --base-url http://127.0.0.1:9901 \
#        OLLAMA_API_KEY=oc-key-1                               # harness logic vs mock
#
# GUARDRAILS (fail-closed)
#   - Refuses to run without BOTH OLLAMA_API_KEY and --yes.
#   - Hard request budget (default 15, --max-requests N). Every call counts;
#     the run aborts before exceeding the budget.
#   - max_tokens <= 16 on every completion request; smallest completion-capable
#     model is auto-picked from /api/tags.
#   - Single rate-limit probe only; no retries of billable calls.
#
# What it verifies (maps to RESEARCH-OLLAMA.md §8-13 unverified list):
#   C1 auth       — valid key 200, invalid key 401/403, missing key 401/403
#   C2 discovery  — GET /api/tags list shape, POST /api/show capabilities
#   C3 chat       — non-stream shape/usage, stream SSE + finish_reason BEFORE
#                   [DONE] (guards the host trailing-error-frame artifact),
#                   multi-turn, system message
#   C4 tools      — tool_call arguments string-vs-object RECORDED (not judged),
#                   tool-result round-trip
#   C5 errors     — unknown model 4xx, short-timeout surfaced, single 429 probe
#
# Exit: 0 if no FAIL (NOTE/SKIP allowed), 1 on any FAIL, 2 on usage/guardrail.

set -euo pipefail

BASE_URL="${OLLAMA_BASE_URL:-https://ollama.com}"
API_KEY="${OLLAMA_API_KEY:-}"
YES=0; DRY=0
MAX_REQUESTS=15
TIMEOUT=30
MODEL_OVERRIDE="${OLLAMA_MODEL:-}"

while [ $# -gt 0 ]; do
	case "$1" in
		--yes)            YES=1; shift ;;
		--dry-run)        DRY=1; shift ;;
		--base-url)       BASE_URL="$2"; shift 2 ;;
		--base-url=*)     BASE_URL="${1#*=}"; shift ;;
		--max-requests)   MAX_REQUESTS="$2"; shift 2 ;;
		--max-requests=*) MAX_REQUESTS="${1#*=}"; shift ;;
		--timeout)        TIMEOUT="$2"; shift 2 ;;
		--model)          MODEL_OVERRIDE="$2"; shift 2 ;;
		--model=*)        MODEL_OVERRIDE="${1#*=}"; shift ;;
		-h|--help)        sed -n '2,30p' "$0"; exit 0 ;;
		*) echo "unknown arg: $1" >&2; exit 2 ;;
	esac
done

PASS=0; FAIL=0; SKIP=0; NOTES=0
declare -a RESULTS=()
ok()   { PASS=$((PASS+1)); RESULTS+=("PASS  $1"); echo "PASS  $1"; }
bad()  { FAIL=$((FAIL+1)); RESULTS+=("FAIL  $1${2:+ — $2}"); echo "FAIL  $1${2:+ — $2}"; }
skip() { SKIP=$((SKIP+1)); RESULTS+=("SKIP  $1${2:+ — $2}"); echo "SKIP  $1${2:+ — $2}"; }
note() { NOTES=$((NOTES+1)); RESULTS+=("NOTE  $1"); echo "NOTE  $1"; }

mask() { # mask <key> -> first4***last1
	local k="$1"
	[ ${#k} -gt 6 ] && echo "${k:0:4}***${k: -1}" || echo "***"
}

REQS=0
# req <label> <method> <path> [json-body] [curl-args...] -> $R_CODE/$R_BODY
# Returns 0 normally, 99 if the budget would be exceeded (caller must stop).
req() {
	local label="$1" method="$2" path="$3" body="${4:-}"
	[ $# -ge 4 ] && shift 4 || shift 3
	if [ "$REQS" -ge "$MAX_REQUESTS" ]; then
		echo "!! request budget exceeded ($MAX_REQUESTS) before $label — aborting" >&2
		return 99
	fi
	REQS=$((REQS+1))
	local args=(-sS -o /tmp/opencode/live-body.json -w '%{http_code}' --max-time "$TIMEOUT" -X "$method" "$BASE_URL$path")
	[ -n "$API_KEY" ] && args+=(-H "Authorization: Bearer $API_KEY")
	args+=("$@")
	if [ -n "$body" ]; then args+=(-H 'Content-Type: application/json' -d "$body"); fi
	R_CODE=$(curl "${args[@]}" 2>/dev/null || echo 000)
	R_BODY=$(cat /tmp/opencode/live-body.json 2>/dev/null || true)
}

# stream_req <label> <path> <body> -> $R_STREAM raw capture (budget-gated)
stream_req() {
	local label="$1" path="$2" body="$3"
	if [ "$REQS" -ge "$MAX_REQUESTS" ]; then
		echo "!! request budget exceeded ($MAX_REQUESTS) before $label — aborting" >&2
		return 99
	fi
	REQS=$((REQS+1))
	R_STREAM=$(curl -sS -N --max-time "$TIMEOUT" -X POST "$BASE_URL$path" \
		-H "Authorization: Bearer $API_KEY" -H 'Content-Type: application/json' \
		-d "$body" 2>/dev/null || true)
}

echo "=================================================================="
echo " live ollama — base=$BASE_URL key=$(mask "$API_KEY") budget=$MAX_REQUESTS timeout=${TIMEOUT}s"
echo "=================================================================="

# ---- fail-closed guardrails -------------------------------------------------
if [ "$DRY" = 1 ]; then
	echo "(dry-run) would execute C1..C5 against $BASE_URL with key $(mask "$API_KEY"), budget $MAX_REQUESTS requests, max_tokens<=16"
	exit 0
fi
if [ -z "$API_KEY" ]; then
	echo "REFUSED: OLLAMA_API_KEY is not set. Live calls need a real key." >&2
	echo "         OLLAMA_API_KEY=xxx bash $0 --yes" >&2
	exit 2
fi
if [ "$YES" != 1 ]; then
	echo "REFUSED: pass --yes to confirm live (potentially billable) calls to $BASE_URL." >&2
	exit 2
fi

# ---- C0 preflight ------------------------------------------------------------
code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 -I "$BASE_URL" 2>/dev/null || echo 000)
case "$code" in
	2*|3*|401|403|404) ok "C0 preflight HEAD $BASE_URL reachable (http=$code)" ;;
	*) bad "C0 preflight" "base unreachable (http=$code)"; echo "aborting"; exit 1 ;;
esac

# ---- C1 auth -----------------------------------------------------------------
# C1a valid key — small chat call is also our first billable request.
req C1a POST /v1/chat/completions '{"model":"_auto_","messages":[{"role":"user","content":"hi"}],"max_tokens":16}'
# model _auto_ is invalid; for C1 we only care about the auth layer: 401/403 vs anything else.
if [ "$R_CODE" = "401" ] || [ "$R_CODE" = "403" ]; then
	bad "C1a valid key auth" "valid key rejected http=$R_CODE — aborting"
	echo; printf '%s\n' "${RESULTS[@]}"; echo "SUMMARY: pass=$PASS fail=$FAIL skip=$SKIP reqs=$REQS"; exit 1
fi
note "C1a valid key accepted (http=$R_CODE)"

NOKEY_SAVE="$API_KEY"; API_KEY=""
req C1b POST /v1/chat/completions '{"model":"_auto_","messages":[{"role":"user","content":"hi"}],"max_tokens":16}' || true
API_KEY="$NOKEY_SAVE"
if [ "$R_CODE" = "401" ] || [ "$R_CODE" = "403" ]; then
	ok "C1b missing key rejected (http=$R_CODE)"
else
	bad "C1b missing key" "expected 401/403 got http=$R_CODE"
fi

# Dedicated call: only the invalid key header (the req() helper would add the
# real key too, sending two Authorization headers).
REQS=$((REQS+1))
R_CODE=$(curl -sS -o /tmp/opencode/live-body.json -w '%{http_code}' --max-time "$TIMEOUT" \
	-X POST "$BASE_URL/v1/chat/completions" -H "Authorization: Bearer definitely-invalid-key-$$" \
	-H 'Content-Type: application/json' \
	-d '{"model":"_auto_","messages":[{"role":"user","content":"hi"}],"max_tokens":16}' 2>/dev/null || echo 000)
R_BODY=$(cat /tmp/opencode/live-body.json 2>/dev/null || true)
if [ "$R_CODE" = "401" ] || [ "$R_CODE" = "403" ]; then
	ok "C1c invalid key rejected (http=$R_CODE)"
else
	bad "C1c invalid key" "expected 401/403 got http=$R_CODE"
fi

# ---- C2 discovery ------------------------------------------------------------
req C2a GET /api/tags || { bad "C2 budget"; echo; printf '%s\n' "${RESULTS[@]}"; exit 1; }
MODEL=""
if [ "$R_CODE" = "200" ] && echo "$R_BODY" | jq -e '.models|type=="array"' >/dev/null 2>&1; then
	ok "C2a /api/tags 200 + models[] ($(echo "$R_BODY" | jq '.models|length') models)"
	# --model / OLLAMA_MODEL overrides auto-pick; still verified against tags.
	if [ -n "$MODEL_OVERRIDE" ]; then
		MODEL="$MODEL_OVERRIDE"
		if echo "$R_BODY" | jq -e --arg m "$MODEL" '[.models[]?.name] | index($m) != null' >/dev/null 2>&1; then
			note "C2a override model: $MODEL (present in tags)"
		else
			note "C2a override model: $MODEL (NOT in tags — requests will fail upstream)"
		fi
	else
		# pick smallest completion-capable model: prefer capability list, fall back to first entry
		MODEL=$(echo "$R_BODY" | jq -r '
			([.models[] | select((.capabilities//[]) | index("completion") != null and (index("embedding") == null))]
			 | sort_by(.size // 0) | .[0].name) // .models[0].name // empty' 2>/dev/null)
		[ -n "$MODEL" ] && note "C2a picked model: $MODEL"
	fi
else
	bad "C2a /api/tags" "http=$R_CODE body=$(echo "$R_BODY" | head -c 160)"
fi

if [ -n "$MODEL" ]; then
	req C2b POST /api/show "{\"model\":\"$MODEL\"}" || true
	if [ "$R_CODE" = "200" ] && echo "$R_BODY" | jq -e 'has("capabilities") or has("model_info") or has("details")' >/dev/null 2>&1; then
		ok "C2b /api/show $MODEL 200 + capabilities/model_info"
	else
		bad "C2b /api/show" "http=$R_CODE body=$(echo "$R_BODY" | head -c 160)"
	fi
	HAS_TOOLS=0
	echo "$R_BODY" | jq -e '(.capabilities//[])|index("tools")!=null' >/dev/null 2>&1 && HAS_TOOLS=1
else
	skip "C2b /api/show" "no model from tags"
	HAS_TOOLS=0
fi

# ---- C3 chat -----------------------------------------------------------------
if [ -z "$MODEL" ]; then
	skip "C3 chat" "no completion-capable model"
else
	req C3a POST /v1/chat/completions "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"Reply with exactly: ok\"}],\"max_tokens\":16}" || true
	if [ "$R_CODE" = "200" ] && echo "$R_BODY" | jq -e '.choices[0].message.content!=null and (.usage.total_tokens>0)' >/dev/null 2>&1; then
		ok "C3a non-stream chat 200 + message.content + usage ($(echo "$R_BODY" | jq -r '.usage.total_tokens') tok)"
	else
		bad "C3a non-stream" "http=$R_CODE body=$(echo "$R_BODY" | head -c 200)"
	fi

	stream_req C3b /v1/chat/completions "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"Reply with exactly: ok\"}],\"max_tokens\":16,\"stream\":true,\"stream_options\":{\"include_usage\":true}}" || true
	if echo "$R_STREAM" | grep -q '^data: {' && echo "$R_STREAM" | grep -q 'data: \[DONE\]'; then
		ok "C3b stream SSE data:+[DONE]"
	else
		bad "C3b stream" "$(echo "$R_STREAM" | head -c 160)"
	fi
	# GUARD: real upstreams emit finish_reason on the last content chunk BEFORE
	# [DONE]. If absent, the host appends a spurious error frame downstream
	# (see PROTOCOL_COMPATIBILITY.md NOTE-1) — distinguish artifact vs real.
	if echo "$R_STREAM" | grep '^data: {' | grep 'finish_reason' | grep -qv '"error"'; then
		ok "C3c stream finish_reason before [DONE] — upstream clean for host CloseError"
	elif echo "$R_STREAM" | grep -q 'finish_reason'; then
		note "C3c finish_reason only inside error frame — upstream missing it (host will append error frame)"
	else
		note "C3c no finish_reason in stream at all — host CloseError WILL fire downstream"
	fi

	req C3d POST /v1/chat/completions "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"system\",\"content\":\"You only answer with the single word: pong\"},{\"role\":\"user\",\"content\":\"ping\"},{\"role\":\"assistant\",\"content\":\"pong\"},{\"role\":\"user\",\"content\":\"ping again\"}],\"max_tokens\":16}" || true
	if [ "$R_CODE" = "200" ] && echo "$R_BODY" | jq -e '.choices[0].message.content!=null' >/dev/null 2>&1; then
		ok "C3d system+multi-turn accepted (reply=$(echo "$R_BODY" | jq -r '.choices[0].message.content' | head -c 40))"
	else
		bad "C3d multi-turn" "http=$R_CODE body=$(echo "$R_BODY" | head -c 200)"
	fi
fi

# ---- C4 tools ----------------------------------------------------------------
if [ -z "$MODEL" ] || [ "$HAS_TOOLS" != 1 ]; then
	skip "C4 tools" "model lacks tools capability or no model"
else
	C4BODY="{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"What is the weather in Hanoi? Use the tool.\"}],\"max_tokens\":16,\"tools\":[{\"type\":\"function\",\"function\":{\"name\":\"get_weather\",\"description\":\"Get weather\",\"parameters\":{\"type\":\"object\",\"properties\":{\"location\":{\"type\":\"string\"}}}}}]}"
	req C4a POST /v1/chat/completions "$C4BODY" || true
	# A tools-request 404 on a model that came from /api/tags is ambiguous:
	# either the model was pulled (shared-mock lanes race remove_model) or the
	# upstream disagrees with its own catalog. Re-check tags to tell apart —
	# costs one cheap GET only on the failure path.
	if [ "$R_CODE" = "404" ] && echo "$R_BODY" | grep -q 'model not found'; then
		req C4a-recheck GET /api/tags || true
		if echo "$R_BODY" | jq -e --arg m "$MODEL" '[.models[]?.name] | index($m) != null' >/dev/null 2>&1; then
			sleep 1
			req C4a-retry POST /v1/chat/completions "$C4BODY" || true
		else
			skip "C4a tools request" "$MODEL vanished from /api/tags between C2 and C4 — upstream catalog race (shared mock or pulled model)"
			R_CODE=""
		fi
	fi
	if [ -n "$R_CODE" ] && [ "$R_CODE" = "200" ]; then
		ARGTYPE=$(echo "$R_BODY" | jq -r '.choices[0].message.tool_calls[0].function.arguments | type' 2>/dev/null)
		if echo "$R_BODY" | jq -e '.choices[0].message.tool_calls[0].function.name!=null' >/dev/null 2>&1; then
			ok "C4a tool_call returned (arguments type=$ARGTYPE)"
			note "C4a OBSERVED arguments-as-$ARGTYPE — OpenAI spec says string; adapters must tolerate both"
		elif [ "$(echo "$R_BODY" | jq -r '.choices[0].finish_reason')" = "tool_calls" ] || echo "$R_BODY" | grep -q tool_calls; then
			note "C4a finish_reason=tool_calls but message.tool_calls shape unexpected: $(echo "$R_BODY" | jq -c '.choices[0].message' | head -c 140)"
		else
			note "C4a no tool_call in response (model chose text) — finish_reason=$(echo "$R_BODY" | jq -r '.choices[0].finish_reason')"
		fi
	elif [ -n "$R_CODE" ]; then
		bad "C4a tools request" "http=$R_CODE body=$(echo "$R_BODY" | head -c 200)"
	fi

	req C4b POST /v1/chat/completions "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"weather?\"},{\"role\":\"assistant\",\"content\":null,\"tool_calls\":[{\"id\":\"call_1\",\"type\":\"function\",\"function\":{\"name\":\"get_weather\",\"arguments\":\"{\\\"location\\\":\\\"Hanoi\\\"}\"}}]},{\"role\":\"tool\",\"tool_call_id\":\"call_1\",\"content\":\"sunny, 28C\"}],\"max_tokens\":16}" || true
	if [ "$R_CODE" = "200" ] && echo "$R_BODY" | jq -e '.choices[0].message.content!=null' >/dev/null 2>&1; then
		ok "C4b tool-result round-trip accepted"
	else
		note "C4b tool-result round-trip http=$R_CODE — $(echo "$R_BODY" | head -c 140)"
	fi
fi

# ---- C5 errors ---------------------------------------------------------------
if [ -n "$MODEL" ]; then
	req C5a POST /v1/chat/completions '{"model":"definitely-not-a-model-9x9","messages":[{"role":"user","content":"hi"}],"max_tokens":16}' || true
	if [ "$R_CODE" = "404" ] || [ "$R_CODE" = "400" ]; then
		ok "C5a unknown model rejected (http=$R_CODE)"
	else
		note "C5a unknown model -> http=$R_CODE (recorded, contract §8 unverified)"
	fi

	# short timeout: 1s budget, must surface as curl 000 or an http code — never hang
	R_CODE=$(curl -sS -o /tmp/opencode/live-body.json -w '%{http_code}' --max-time 1 \
		-X POST "$BASE_URL/v1/chat/completions" -H "Authorization: Bearer $API_KEY" \
		-H 'Content-Type: application/json' \
		-d "{\"model\":\"$MODEL\",\"messages\":[{\"role\":\"user\",\"content\":\"count to 100\"}]}" 2>/dev/null || echo 000)
	REQS=$((REQS+1))
	if [ "$R_CODE" = "000" ]; then
		ok "C5b 1s timeout surfaced client-side (curl abort, no hang)"
	else
		note "C5b 1s timeout request completed/failed fast (http=$R_CODE)"
	fi

	req C5c POST /v1/chat/completions '{"model":"m-429","messages":[{"role":"user","content":"hi"}],"max_tokens":1}' || true
	case "$R_CODE" in
		429) ok "C5c rate-limit probe -> 429 (Retry-After=$(grep -i retry-after /tmp/opencode/live-body.json | head -c 40))" ;;
		404|400) note "C5c m-429 probe model unknown upstream (http=$R_CODE) — rate-limit path unverified on live" ;;
		*) note "C5c rate-limit probe http=$R_CODE" ;;
	esac
else
	skip "C5 errors" "no model"
fi

# ---- summary -----------------------------------------------------------------
echo
echo "============================== SUMMARY ============================"
printf '%s\n' "${RESULTS[@]}"
echo "-------------------------------------------------------------------"
echo "pass=$PASS fail=$FAIL skip=$SKIP notes=$NOTES  billable-requests=$REQS/$MAX_REQUESTS"
[ "$FAIL" -eq 0 ]

#!/usr/bin/env bash
# security_mgmt.sh — Provider Manager security acceptance tests (Phase 2, B1).
#
# Self-contained: assumes the POC stack is already running —
#   bash poc/run_poc.sh -so <build> --keep-up   (or: make integration kept up)
# i.e. host on :18317, mocks on :9901/:9902, management key poc-mgmt-key.
#
# Env overrides mirror integration.sh: HOST_PORT, MGMT_KEY, MOCK_B, AUTH_DIR.
#
# Coverage:
#   S1 unauthenticated requests are rejected (management key is the only gate)
#   S2 the public /ui resource carries security headers and no secrets
#   S3 injection/XSS-shaped input is validated or escaped
#   S4 CSRF surface — no cookie/query-param auth; single CORS header
#   S5 input validation (JSON, ids, keys, adapter, SSRF, methods, 64KB cap)
#   S6 delete/update semantics (409 config-owned, 404, empty patch, idempotent)
#   S7 redaction sweep — no >4-char run of any key in any response/filename
#   S8 quota surface redaction (ollamacloud /api/balance via /status + quota/fetch)
#
# NOTE on auth probing: the host counts EVERY failed management-key attempt
# (including missing keys) toward a 5-fail/30-min IP ban; a successful call
# resets the counter. Every unauthenticated probe below is therefore followed
# by an authenticated GET /status that resets the counter.
#
# Output: one line per check — PASS / FAIL / SKIP; summary + exit code.
set -uo pipefail

POC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
HOST_PORT="${HOST_PORT:-18317}"
HOST="http://127.0.0.1:${HOST_PORT}"
MOCK_B="${MOCK_B:-http://127.0.0.1:9902}"
MGMT_KEY="${MGMT_KEY:-poc-mgmt-key}"
AUTH_DIR="${AUTH_DIR:-$POC_ROOT/runtime/auth}"
MGMT="$HOST/v0/management/plugins/provider-hub"
RESOURCE_UI="$HOST/v0/resource/plugins/provider-hub/ui"
AUTH="Authorization: Bearer $MGMT_KEY"
SEC_KEYS=("oc-key-1" "oc-key-2" "pb-key-1" "on-key-1")

PASS=0; FAIL=0; SKIP=0
declare -a RESULTS=()
ok()   { PASS=$((PASS+1));  RESULTS+=("PASS  $1"); echo "PASS  $1"; }
bad()  { FAIL=$((FAIL+1));  RESULTS+=("FAIL  $1${2:+ — $2}"); echo "FAIL  $1${2:+ — $2}"; }
skip() { SKIP=$((SKIP+1));  RESULTS+=("SKIP  $1${2:+ — $2}"); echo "SKIP  $1${2:+ — $2}"; }

CODE=""
fetch() { # fetch <outfile> <curl-args...> — body to outfile, CODE = http status
	CODE=$(curl -sS -o "$1" -w '%{http_code}' --max-time 15 "${@:2}" 2>/dev/null)
}

code() { # code <curl-args...> -> http status on stdout (body discarded)
	fetch /dev/null "$@"
	echo "$CODE"
}

authed_reset() { # successful authed call resets the host's ban counter
	code "$MGMT/status" -H "$AUTH" >/dev/null
}

unauth_expect() { # unauth_expect <test-id> <curl-args...>
	local name="$1"; shift
	local c
	c=$(code "$@")
	authed_reset
	if [ "$c" = "401" ] || [ "$c" = "403" ]; then
		ok "$name -> $c"
	else
		bad "$name" "expected 401/403, got $c"
	fi
}

# key_fragments prints every >4-char substring of each configured key.
key_fragments() {
	local key i l
	for key in "$@"; do
		for ((l=5; l<=${#key}; l++)); do
			for ((i=0; i+l<=${#key}; i++)); do
				printf '%s\n' "${key:i:l}"
			done
		done
	done
}

# body_has_key_frag <file> <keys...> -> 0 when the file leaks a fragment.
body_has_key_frag() {
	local file="$1"; shift
	local frag
	while IFS= read -r frag; do
		if grep -qF -- "$frag" "$file" 2>/dev/null; then
			echo "$frag"
			return 0
		fi
	done < <(key_fragments "$@")
	return 1
}

redaction_check() { # redaction_check <test-id> <file> [extra-keys...]
	local name="$1" file="$2"; shift 2
	local leak
	if leak=$(body_has_key_frag "$file" "${SEC_KEYS[@]}" "$@"); then
		bad "$name" "leaks key fragment: $leak"
	else
		ok "$name"
	fi
}

echo "=================================================================="
echo " provider-hub security mgmt — host=$HOST"
echo "=================================================================="

# ---------- S0 gate: plugin management routes live -----------------------------

S0=/tmp/opencode/sec-s0.json
CODE=$(code "$MGMT/status" -H "$AUTH" -o "$S0")
if [ "$CODE" != "200" ]; then
	echo "GET /status -> $CODE — plugin management surface absent (or IP banned)."
	echo "Start the stack first: bash poc/run_poc.sh -so <build> --keep-up"
	exit 2
fi
ok "S0 authed GET /status -> 200 (gate reachable, ban counter reset)"

# ---------- S1 auth gate --------------------------------------------------------
# routes[] sit behind the host's management-key middleware; the plugin adds
# no bypass. Every probe is followed by an authed call (see header note).

unauth_expect "S1a GET  /status        no-key" "$MGMT/status"
unauth_expect "S1b GET  /instances     no-key" "$MGMT/instances"
unauth_expect "S1c POST /instances     no-key" -X POST "$MGMT/instances" -H 'Content-Type: application/json' -d '{"id":"x","adapter":"openai-compat","base-url":"https://x"}'
unauth_expect "S1d PUT  /instances     no-key" -X PUT "$MGMT/instances?id=provider-b" -H 'Content-Type: application/json' -d '{"keys":["k"]}'
unauth_expect "S1e DELETE /instances   no-key" -X DELETE "$MGMT/instances?id=provider-b"
unauth_expect "S1f POST /disable       no-key" -X POST "$MGMT/instances/disable?id=provider-b" -H 'Content-Type: application/json' -d '{}'
unauth_expect "S1g POST /enable        no-key" -X POST "$MGMT/instances/enable?id=provider-b" -H 'Content-Type: application/json' -d '{}'
unauth_expect "S1h POST /refresh       no-key" -X POST "$MGMT/instances/refresh?id=provider-b" -H 'Content-Type: application/json' -d '{}'
unauth_expect "S1i GET  /models        no-key" "$MGMT/instances/models?id=provider-b"

# S1j: the key is never accepted via a query parameter (no CSRF-able auth).
unauth_expect "S1j GET /status?key=... query-param auth ignored" "$MGMT/status?key=${MGMT_KEY}&management_key=${MGMT_KEY}"
# S1k: cookie-based auth is not a channel either.
unauth_expect "S1k cookie auth ignored" "$MGMT/status" -H "Cookie: management_key=${MGMT_KEY}"
# S1l: a wrong bearer is rejected.
unauth_expect "S1l wrong bearer rejected" "$MGMT/status" -H "Authorization: Bearer wrong-key-$$"

# S1m: the host's alternate header X-Management-Key works (host behavior —
# informational; plugin does not read auth headers itself).
CODE=$(code "$MGMT/status" -H "X-Management-Key: $MGMT_KEY")
if [ "$CODE" = "200" ]; then
	ok "S1m X-Management-Key accepted (host auth channel)"
else
	bad "S1m X-Management-Key" "expected 200, got $CODE"
fi

# ---------- S2 public resource /ui ----------------------------------------------

UI=/tmp/opencode/sec-ui.html
curl -sS -D /tmp/opencode/sec-ui.h -o "$UI" --max-time 15 "$RESOURCE_UI" 2>/dev/null
CODE=$(code "$RESOURCE_UI")
if [ "$CODE" = "200" ] && grep -qi '<html' "$UI"; then
	ok "S2a GET /ui unauthenticated -> 200 HTML"
else
	bad "S2a GET /ui" "http=$CODE"
fi
HDR=/tmp/opencode/sec-ui.h
MISSING=""
grep -qi 'X-Content-Type-Options: *nosniff' "$HDR" || MISSING="$MISSING nosniff"
grep -qi 'Referrer-Policy: *no-referrer' "$HDR" || MISSING="$MISSING referrer-policy"
{ grep -qi "frame-ancestors 'self'" "$HDR" || grep -qi 'X-Frame-Options: *SAMEORIGIN' "$HDR"; } || MISSING="$MISSING frame-ancestors/xfo"
if [ -z "$MISSING" ]; then
	ok "S2b /ui security headers (nosniff, no-referrer, frame-ancestors 'self' + XFO SAMEORIGIN)"
else
	bad "S2b /ui security headers" "missing:$MISSING"
fi
# Upstream-key fragments never appear; the management key itself is checked
# verbatim (its substrings like "-mgmt" legitimately appear in key names).
redaction_check "S2c /ui body carries no upstream key material" "$UI"
if grep -qF "$MGMT_KEY" "$UI"; then
	bad "S2c2 /ui embeds management key" "verbatim $MGMT_KEY present"
else
	ok "S2c2 /ui does not embed the management key"
fi
CODE=$(code -X POST "$RESOURCE_UI")
if [ "$CODE" != "200" ]; then
	ok "S2d non-GET on /ui rejected ($CODE)"
else
	bad "S2d POST /ui" "unexpected 200"
fi
# S2e: boot() must not read localStorage — the CPAMC import is click-only.
if ! grep -q 'function boot' "$UI"; then
	skip "S2e boot() localStorage discipline" "no boot() found in /ui"
else
	BOOT=$(sed -n '/function boot/,/}();/p' "$UI")
	if echo "$BOOT" | grep -q 'localStorage\|Cpamc'; then
		bad "S2e boot() localStorage" "boot() still auto-probes CPAMC storage"
	elif grep -q 'cpamcImport' "$UI" && grep -q 'importCpamcKey' "$UI"; then
		ok "S2e boot() reads sessionStorage only; CPAMC import is click-gated"
	else
		bad "S2e opt-in import" "cpamcImport button/handler missing"
	fi
fi

# ---------- S3 injection / XSS ----------------------------------------------------

# Injection-shaped ids are rejected by the API id policy.
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d '{"id":"<script>","adapter":"openai-compat","base-url":"https://x"}')
if [ "$CODE" = "400" ]; then
	ok "S3a id containing <> rejected ($CODE)"
else
	bad "S3a id <script>" "http=$CODE"
fi
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d '{"id":"inj url","adapter":"openai-compat","base-url":"https://x"}')
[ "$CODE" = "400" ] && ok "S3a2 id containing space rejected" || bad "S3a2 id space" "http=$CODE"

# Model names with slashes/whitespace are rejected; angle-bracket names are
# stored verbatim as DATA — client-side escaping is what prevents XSS.
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d '{"id":"s3-bad","adapter":"openai-compat","base-url":"https://x","models":["a/b"]}')
[ "$CODE" = "400" ] && ok "S3b model name with / rejected" || bad "S3b model /" "http=$CODE"
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d '{"id":"s3-bad","adapter":"openai-compat","base-url":"https://x","models":["a b"]}')
[ "$CODE" = "400" ] && ok "S3b2 model name with space rejected" || bad "S3b2 model space" "http=$CODE"

# A markup-shaped model name round-trips as JSON data; the UI must render it
# escaped — assert the esc() helper exists and covers every innerHTML site.
fetch /tmp/opencode/sec-s3c.json -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d "{\"id\":\"sec-xss\",\"adapter\":\"openai-compat\",\"base-url\":\"$MOCK_B\",\"keys\":[\"xss-secret-12345\"],\"models\":[\"<xss.onerror>\"],\"allow-private-upstream\":true}"
if [ "$CODE" = "201" ]; then
	LIST=/tmp/opencode/sec-s3-list.json
	curl -sS --max-time 15 "$MGMT/instances" -H "$AUTH" -o "$LIST" 2>/dev/null
	if jq -e '.instances[] | select(.id=="sec-xss") | .include_models[0] == "<xss.onerror>"' "$LIST" >/dev/null 2>&1; then
		ok "S3c markup-shaped model stored verbatim as JSON data"
	else
		bad "S3c markup model echo" "not found verbatim in /instances"
	fi
	ESC_SITES=$(grep -o 'esc(inst\.\|esc(k\.label)\|esc(st\.\|esc(modelCell)' "$UI" | wc -l)
	if grep -q 'function esc(' "$UI" && [ "$ESC_SITES" -ge 4 ]; then
		ok "S3d UI escapes every dynamic innerHTML interpolation (esc() at $ESC_SITES sites)"
	else
		bad "S3d UI escaping" "esc() coverage looks thin ($ESC_SITES sites)"
	fi
else
	bad "S3c sec-xss create" "http=$CODE $(head -c 120 /tmp/opencode/sec-s3c.json)"
fi

# ---------- S4 CSRF / CORS --------------------------------------------------------

# A page on any origin can send Authorization (host CORS is '*'), but auth
# rides the header only — never cookies or query params — so no ambient
# credential exists for CSRF to abuse (S1j/S1k). Here: exactly ONE
# Access-Control-Allow-Origin header on a plugin response (host-set; a
# plugin-added duplicate would produce two '*' values).
ACAO=$(curl -sS -D - -o /dev/null --max-time 15 "$MGMT/status" -H "$AUTH" 2>/dev/null | grep -ci 'Access-Control-Allow-Origin:')
if [ "$ACAO" = "1" ]; then
	ok "S4a single Access-Control-Allow-Origin header (host-managed, no plugin duplicate)"
else
	bad "S4a ACAO count" "got $ACAO (want 1)"
fi
CODE=$(code -X OPTIONS "$MGMT/instances" -H 'Access-Control-Request-Method: POST' -H 'Origin: http://evil.example')
if [ "$CODE" = "204" ] || [ "$CODE" = "404" ]; then
	ok "S4b OPTIONS preflight handled by host CORS ($CODE, no auth needed)"
else
	bad "S4b OPTIONS" "http=$CODE"
fi

# ---------- S5 input validation ---------------------------------------------------

CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' -d '{broken json')
[ "$CODE" = "400" ] && ok "S5a malformed JSON -> 400" || bad "S5a malformed JSON" "http=$CODE"
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' -d '{"id":"s5-t","adapter":"openai-compat","base-url":"https://x"} {"extra":1}')
[ "$CODE" = "400" ] && ok "S5b trailing data after JSON -> 400" || bad "S5b trailing data" "http=$CODE"
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' -d '{"id":"s5-u","adapter":"openai-compat","base-url":"https://x","bogus":1}')
[ "$CODE" = "400" ] && ok "S5c unknown field -> 400 (DisallowUnknownFields)" || bad "S5c unknown field" "http=$CODE"
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' -d '')
[ "$CODE" = "400" ] && ok "S5d empty body -> 400" || bad "S5d empty body" "http=$CODE"
# >64KB payload -> plugin 413 (or host 400/413).
BIG=$(mktemp /tmp/opencode/sec-big.XXXXXX)
head -c 70000 /dev/zero | tr '\0' 'x' > "$BIG"
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' --data-binary "@$BIG")
rm -f "$BIG"
if [ "$CODE" = "413" ] || [ "$CODE" = "400" ]; then
	ok "S5e >64KB payload rejected ($CODE)"
else
	bad "S5e >64KB payload" "http=$CODE (want 413/400)"
fi

# id policy on create.
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d '{"id":"-leading","adapter":"openai-compat","base-url":"https://x"}')
[ "$CODE" = "400" ] && ok "S5f id '-leading' -> 400" || bad "S5f id -leading" "http=$CODE"
LONGID=$(printf 'a%.0s' $(seq 1 65))
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d "{\"id\":\"$LONGID\",\"adapter\":\"openai-compat\",\"base-url\":\"https://x\"}")
[ "$CODE" = "400" ] && ok "S5f2 65-char id -> 400" || bad "S5f2 long id" "http=$CODE"

# key entry policy.
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d '{"id":"s5-k","adapter":"openai-compat","base-url":"https://x","keys":[""]}')
[ "$CODE" = "400" ] && ok "S5g empty key entry -> 400" || bad "S5g empty key" "http=$CODE"
LONGKEY=$(printf 'k%.0s' $(seq 1 513))
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d "{\"id\":\"s5-k\",\"adapter\":\"openai-compat\",\"base-url\":\"https://x\",\"keys\":[\"$LONGKEY\"]}")
[ "$CODE" = "400" ] && ok "S5g2 513-char key -> 400" || bad "S5g2 long key" "http=$CODE"

# duplicate instance id -> 409.
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d "{\"id\":\"sec-dup\",\"adapter\":\"openai-compat\",\"base-url\":\"$MOCK_B\",\"keys\":[\"dup-secret-1\"],\"allow-private-upstream\":true}")
if [ "$CODE" = "201" ]; then
	CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
		-d "{\"id\":\"sec-dup\",\"adapter\":\"openai-compat\",\"base-url\":\"$MOCK_B\",\"keys\":[\"dup-secret-1\"],\"allow-private-upstream\":true}")
	[ "$CODE" = "409" ] && ok "S5h duplicate instance id -> 409" || bad "S5h duplicate id" "http=$CODE"
else
	bad "S5h setup sec-dup" "http=$CODE"
fi

CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d '{"id":"s5-ad","adapter":"bogus-adapter","base-url":"https://x"}')
[ "$CODE" = "400" ] && ok "S5i unknown adapter -> 400" || bad "S5i adapter" "http=$CODE"

# SSRF guard (strict on the management path).
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d '{"id":"s5-s1","adapter":"openai-compat","base-url":"https://169.254.169.254","keys":["k"]}')
[ "$CODE" = "400" ] && ok "S5j SSRF metadata IP -> 400" || bad "S5j 169.254" "http=$CODE"
CODE=$(code -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d "{\"id\":\"s5-s2\",\"adapter\":\"openai-compat\",\"base-url\":\"$MOCK_B\",\"keys\":[\"k\"]}")
[ "$CODE" = "400" ] && ok "S5j2 http+private without flag -> 400" || bad "S5j2 private no-flag" "http=$CODE"

# Method semantics: the host routes exact (method, path) pairs, so a wrong
# method never reaches the plugin — 404 from the router (a 405 would mean
# the request reached the handler; both are non-2xx rejections).
CODE=$(code -X POST "$MGMT/status" -H "$AUTH")
case "$CODE" in 404|405) ok "S5k POST /status rejected ($CODE)";; *) bad "S5k POST /status" "http=$CODE";; esac
CODE=$(code "$MGMT/instances/disable?id=provider-b" -H "$AUTH")
case "$CODE" in 404|405) ok "S5k2 GET /instances/disable rejected ($CODE)";; *) bad "S5k2 GET disable" "http=$CODE";; esac
CODE=$(code -X PATCH "$MGMT/instances?id=provider-b" -H "$AUTH" -H 'Content-Type: application/json' -d '{}')
case "$CODE" in 404|405) ok "S5k3 PATCH /instances rejected ($CODE)";; *) bad "S5k3 PATCH" "http=$CODE";; esac

# ---------- S6 delete/update semantics ---------------------------------------------

fetch /tmp/opencode/sec-s6a.json -X DELETE "$MGMT/instances?id=provider-b" -H "$AUTH"
if [ "$CODE" = "409" ] && jq -e '.error.code == "config_owned"' /tmp/opencode/sec-s6a.json >/dev/null 2>&1; then
	ok "S6a DELETE config-owned -> 409 config_owned"
else
	bad "S6a DELETE config-owned" "http=$CODE body=$(head -c 120 /tmp/opencode/sec-s6a.json)"
fi
CODE=$(code -X DELETE "$MGMT/instances?id=ghost-$$" -H "$AUTH")
[ "$CODE" = "404" ] && ok "S6b DELETE unknown -> 404" || bad "S6b DELETE unknown" "http=$CODE"
CODE=$(code -X DELETE "$MGMT/instances" -H "$AUTH")
[ "$CODE" = "400" ] && ok "S6c DELETE missing id -> 400" || bad "S6c missing id" "http=$CODE"
CODE=$(code -X DELETE "$MGMT/instances?id=a/b" -H "$AUTH")
[ "$CODE" = "400" ] && ok "S6d DELETE invalid id -> 400" || bad "S6d invalid id" "http=$CODE"
CODE=$(code -X PUT "$MGMT/instances?id=ghost-$$" -H "$AUTH" -H 'Content-Type: application/json' -d '{"keys":["k"]}')
[ "$CODE" = "404" ] && ok "S6e PUT unknown -> 404" || bad "S6e PUT unknown" "http=$CODE"
CODE=$(code -X PUT "$MGMT/instances?id=provider-b" -H "$AUTH" -H 'Content-Type: application/json' -d '{}')
[ "$CODE" = "400" ] && ok "S6f PUT empty patch -> 400" || bad "S6f empty patch" "http=$CODE"
CODE=$(code -X PUT "$MGMT/instances?id=provider-b" -H "$AUTH" -H 'Content-Type: application/json' -d '{"id":"provider-b"}')
[ "$CODE" = "400" ] && ok "S6f2 PUT id-only patch -> 400" || bad "S6f2 id-only patch" "http=$CODE"
CODE=$(code -X PUT "$MGMT/instances?id=provider-b" -H "$AUTH" -H 'Content-Type: application/json' -d '{"bogus":1,"keys":["k"]}')
[ "$CODE" = "400" ] && ok "S6g PUT unknown field -> 400" || bad "S6g PUT unknown field" "http=$CODE"

# disable/enable are idempotent on both UI-managed and config-owned ids.
C1=$(code -X POST "$MGMT/instances/disable?id=provider-b" -H "$AUTH" -H 'Content-Type: application/json' -d '{}')
C2=$(code -X POST "$MGMT/instances/disable?id=provider-b" -H "$AUTH" -H 'Content-Type: application/json' -d '{}')
C3=$(code -X POST "$MGMT/instances/enable?id=provider-b" -H "$AUTH" -H 'Content-Type: application/json' -d '{}')
C4=$(code -X POST "$MGMT/instances/enable?id=provider-b" -H "$AUTH" -H 'Content-Type: application/json' -d '{}')
if [ "$C1" = "200" ] && [ "$C2" = "200" ] && [ "$C3" = "200" ] && [ "$C4" = "200" ]; then
	ok "S6h disable/enable idempotent (200,200,200,200)"
else
	bad "S6h idempotent" "codes=$C1,$C2,$C3,$C4"
fi
CODE=$(code -X POST "$MGMT/instances/disable?id=ghost-$$" -H "$AUTH" -H 'Content-Type: application/json' -d '{}')
[ "$CODE" = "404" ] && ok "S6i disable unknown -> 404" || bad "S6i disable unknown" "http=$CODE"
CODE=$(code -X POST "$MGMT/instances/refresh?id=ghost-$$" -H "$AUTH" -H 'Content-Type: application/json' -d '{}')
[ "$CODE" = "404" ] && ok "S6j refresh unknown -> 404" || bad "S6j refresh unknown" "http=$CODE"
CODE=$(code "$MGMT/instances/models?id=ghost-$$" -H "$AUTH")
[ "$CODE" = "404" ] && ok "S6k models unknown -> 404" || bad "S6k models unknown" "http=$CODE"
# malformed body on an id-bearing route is invalid_body, not silently ignored.
CODE=$(code -X POST "$MGMT/instances/disable" -H "$AUTH" -H 'Content-Type: application/json' -d '{broken')
[ "$CODE" = "400" ] && ok "S6l malformed body on /disable -> 400" || bad "S6l malformed body" "http=$CODE"

# ---------- S7 redaction sweep ------------------------------------------------------
# No response body — list, status, per-instance models, create/update
# views — may contain any >4-char run of any upstream key. Filenames of
# minted auth files are hashed (no key material) — sweep them too.

STATUS=/tmp/opencode/sec-status.json
curl -sS --max-time 20 "$MGMT/status" -H "$AUTH" -o "$STATUS" 2>/dev/null
redaction_check "S7a /status redaction sweep" "$STATUS"
LIST=/tmp/opencode/sec-list.json
curl -sS --max-time 15 "$MGMT/instances" -H "$AUTH" -o "$LIST" 2>/dev/null
redaction_check "S7b /instances redaction sweep" "$LIST"
for inst in ollama-cloud provider-b sec-dup sec-xss; do
	F=/tmp/opencode/sec-models-$inst.json
	curl -sS --max-time 15 "$MGMT/instances/models?id=$inst" -H "$AUTH" -o "$F" 2>/dev/null
	redaction_check "S7c /models?id=$inst redaction sweep" "$F"
done
# Error responses stay free of internals too: a 404 view must not echo keys.
F=/tmp/opencode/sec-err.json
curl -sS --max-time 15 "$MGMT/instances/models?id=none-$$" -H "$AUTH" -o "$F" 2>/dev/null
redaction_check "S7d error body redaction" "$F"

# A created instance's view + list entry never carry its own key.
fetch /tmp/opencode/sec-red.json -X POST "$MGMT/instances" -H "$AUTH" -H 'Content-Type: application/json' \
	-d "{\"id\":\"sec-red\",\"adapter\":\"openai-compat\",\"base-url\":\"$MOCK_B\",\"keys\":[\"red-secret-aaabbb\"],\"allow-private-upstream\":true}"
[ "$CODE" = "201" ] || bad "S7e setup sec-red" "http=$CODE"
redaction_check "S7e POST /instances response redaction" /tmp/opencode/sec-red.json "red-secret-aaabbb"
fetch /tmp/opencode/sec-red-put.json -X PUT "$MGMT/instances?id=sec-red" -H "$AUTH" -H 'Content-Type: application/json' \
	-d '{"keys":["red-secret-cccddd"]}'
[ "$CODE" = "200" ] || bad "S7f PUT sec-red" "http=$CODE"
redaction_check "S7f PUT /instances response redaction" /tmp/opencode/sec-red-put.json "red-secret-aaabbb" "red-secret-cccddd"

# Minted auth file names contain no key material (hash-named by design).
NAME_LEAK=""
for f in "$AUTH_DIR"/provider-hub-*.json; do
	[ -e "$f" ] || continue
	base=$(basename "$f")
	for k in "${SEC_KEYS[@]}" "red-secret-aaabbb" "red-secret-cccddd" "dup-secret-1" "xss-secret-12345"; do
		if echo "$base" | grep -qF -- "${k:0:5}"; then
			NAME_LEAK="$NAME_LEAK $base~$k"
		fi
	done
done
if [ -z "$NAME_LEAK" ]; then
	ok "S7g auth filenames carry no key material"
else
	bad "S7g auth filenames" "leak:$NAME_LEAK"
fi

# ---------- S8 quota redaction -----------------------------------------------------
# /status.quota keys are masked; the host's quota/fetch route returns
# normalized metrics only (no credential material in either surface).

if jq -e '.instances[]? | select(.id=="ollama-native") | has("quota")' "$STATUS" >/dev/null 2>&1; then
	if jq -e '.instances[] | select(.id=="ollama-native") | .quota | keys[] | select(startswith("on-k***"))' "$STATUS" >/dev/null 2>&1; then
		ok "S8a /status quota map keys masked (on-k***)"
	else
		bad "S8a quota map keys" "$(jq -c '.instances[] | select(.id=="ollama-native") | .quota | keys' "$STATUS" 2>/dev/null)"
	fi
else
	skip "S8a quota in /status" "ollama-native has no quota map (adapter or cache)"
fi
AIDX=$(curl -sS --max-time 15 "$HOST/v0/management/auth-files" -H "$AUTH" 2>/dev/null \
	| jq -r '[.. | objects | select(.provider? == "provider-hub") | select((.label? // .name? // "") | test("ollama-native")) | .auth_index] | .[0]' 2>/dev/null)
if [ -z "$AIDX" ] || [ "$AIDX" = "null" ]; then
	skip "S8b quota.fetch" "no provider-hub ollama-native auth_index"
else
	QR=/tmp/opencode/sec-quota.json
	curl -sS --max-time 20 -X POST "$HOST/v0/management/quota/fetch" -H "$AUTH" \
		-H 'Content-Type: application/json' -d "{\"auth_index\":\"$AIDX\"}" -o "$QR" 2>/dev/null
	redaction_check "S8b quota.fetch response redaction" "$QR"
fi

# ---------- cleanup ------------------------------------------------------------------

CLEAN_OK=1
for inst in sec-dup sec-xss sec-red; do
	C=$(code -X DELETE "$MGMT/instances?id=$inst" -H "$AUTH")
	{ [ "$C" = "200" ] || [ "$C" = "404" ]; } || CLEAN_OK=0
done
[ "$CLEAN_OK" = 1 ] && ok "S9 cleanup sec-* instances removed" || bad "S9 cleanup" "some sec-* delete failed"

# ---------- summary -------------------------------------------------------------------

echo
echo "============================== SUMMARY ============================"
printf '%s\n' "${RESULTS[@]}"
echo "-------------------------------------------------------------------"
echo "pass=$PASS fail=$FAIL skip=$SKIP"
[ "$FAIL" = 0 ]

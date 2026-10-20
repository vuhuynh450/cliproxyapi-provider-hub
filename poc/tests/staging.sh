#!/usr/bin/env bash
# staging.sh — Phase-3 install/upgrade/rollback/persistence matrix (S1–S7)
# for the provider-hub production plugin.
#
# Self-contained: manages its own stack (mocks :9901/:9902 + host :18317),
# starts from a wiped runtime for S1, and stops everything it started on
# exit. Does NOT require a pre-running stack.
#
# Usage:
#   bash poc/tests/staging.sh [-so <current.so>] [-old-so <v0.1.1.so>] [--keep-up]
#
#   -so      current build under test   (default: repo-root provider-hub-v0.1.1.so)
#   -old-so  previous release for S3/S4 (default: dist/provider-hub-v0.1.1-linux-amd64.so)
#
# Scenarios:
#   S1 fresh install      — wiped runtime -> host up + models published <=60s
#   S2 persisted creds    — restart keeps minted+seeded credentials serving
#   S3 upgrade            — ui-managed instance created on old .so survives
#                           restart onto the current .so
#   S4 rollback           — current -> old .so keeps serving core models
#   S5 credential delete  — file-drop credential deleted via management API
#                           retracts its exclusive model and stays gone
#   S6 SSRF + UI + auth   — hostile base-urls 400, public /ui 200, mgmt 401
#   S7 disabled restart   — disabled instance stays disabled across restart
#
# Exit: 0 if no FAIL, 1 on any FAIL.
set -uo pipefail

POC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
REPO_ROOT="$(cd "$POC_ROOT/.." && pwd)"
HOST_PORT="${HOST_PORT:-18317}"
HOST="http://127.0.0.1:${HOST_PORT}"
MOCK_A="${MOCK_A:-http://127.0.0.1:9901}"
MOCK_B="${MOCK_B:-http://127.0.0.1:9902}"
CLIENT_KEY="${CLIENT_KEY:-poc-client-key}"
MGMT_KEY="${MGMT_KEY:-poc-mgmt-key}"
RUNTIME_DIR="${RUNTIME_DIR:-$POC_ROOT/runtime}"
AUTH_DIR="${AUTH_DIR:-$RUNTIME_DIR/auth}"
RUNTIME_POLL="${RUNTIME_POLL:-60}"
MGMT="$HOST/v0/management/plugins/provider-hub"
MOCK_BIN_DIR="$POC_ROOT/mocks/bin"
WORK="${WORK_DIR:-/tmp/opencode/poc-staging}"

CUR_SO="${CUR_SO:-$REPO_ROOT/provider-hub-v0.1.1.so}"
OLD_SO="${OLD_SO:-$REPO_ROOT/dist/provider-hub-v0.1.1-linux-amd64.so}"
KEEP_UP=0

while [ $# -gt 0 ]; do
	case "$1" in
		-so)       CUR_SO="$2"; shift 2 ;;
		-so=*)     CUR_SO="${1#*=}"; shift ;;
		-old-so)   OLD_SO="$2"; shift 2 ;;
		-old-so=*) OLD_SO="${1#*=}"; shift ;;
		--keep-up) KEEP_UP=1; shift ;;
		-h|--help) sed -n '2,30p' "$0"; exit 0 ;;
		*) echo "unknown arg: $1" >&2; exit 2 ;;
	esac
done

PASS=0; FAIL=0; SKIP=0
declare -a RESULTS=()
ok()   { PASS=$((PASS+1));  RESULTS+=("PASS  $1"); echo "PASS  $1"; }
bad()  { FAIL=$((FAIL+1));  RESULTS+=("FAIL  $1${2:+ — $2}"); echo "FAIL  $1${2:+ — $2}"; }
skip() { SKIP=$((SKIP+1));  RESULTS+=("SKIP  $1${2:+ — $2}"); echo "SKIP  $1${2:+ — $2}"; }

# ---------- helpers -------------------------------------------------------------

models_list() { curl -sS --max-time 10 "$HOST/v1/models" -H "Authorization: Bearer $CLIENT_KEY" 2>/dev/null; }
json_has_model() {
	echo "$1" | jq -e --arg m "$2" '[.. | objects | select(has("id")) | .id] + [.data[]?.name // empty] | index($m) != null' >/dev/null 2>&1
}
# wait_models <csv-of-required-ids> <limit-s> -> 0 when all present
wait_models() {
	local need="$1" limit="$2" m
	for _ in $(seq 1 "$limit"); do
		local got=1 json
		json=$(models_list)
		for m in ${need//,/ }; do
			json_has_model "$json" "$m" || { got=0; break; }
		done
		[ "$got" = 1 ] && return 0
		sleep 1
	done
	return 1
}
chat_once() { # chat_once <model> <out-file> -> http code
	local payload
	payload=$(jq -nc --arg m "$1" '{model:$m,messages:[{role:"user",content:"hi"}]}')
	curl -sS -o "$2" -w '%{http_code}' --max-time 45 -X POST "$HOST/v1/chat/completions" \
		-H "Authorization: Bearer $CLIENT_KEY" -H 'Content-Type: application/json' \
		-d "$payload" 2>/dev/null || echo "000"
}
del_auth_file() {
	curl -sS --max-time 10 -o /dev/null -X DELETE \
		"$HOST/v0/management/auth-files?name=$1" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null || true
	rm -f "$AUTH_DIR/$1"
}
mgmt_del_instance() {
	curl -sS --max-time 10 -o /dev/null -X DELETE "$MGMT/instances?id=$1" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null || true
}
# restart_host <so-path> — stop + start (mode=files preserves the auth dir);
# returns when the host healthz is up (models are polled separately).
restart_host() {
	"$POC_ROOT/host/start_host.sh" stop >/dev/null 2>&1
	"$POC_ROOT/host/start_host.sh" -mode files -so "$1" >/dev/null 2>&1
}
mock_add() {
	curl -fsS --max-time 5 -X POST "$1/__debug/add_model" \
		-H 'Content-Type: application/json' -d "$2" >/dev/null 2>&1 || true
}
mock_rm() {
	curl -fsS --max-time 5 -X POST "$1/__debug/remove_model" \
		-H 'Content-Type: application/json' -d "$2" >/dev/null 2>&1 || true
}
panics() { local n; n=$(grep -ci 'panic' "$RUNTIME_DIR/host.log" 2>/dev/null) || n=0; echo "${n:-0}"; }

STARTED_MOCK_PIDS=()
cleanup() {
	echo "[staging] cleanup: instances/fixtures/stack"
	mgmt_del_instance ui-migrated
	curl -sS --max-time 10 -o /dev/null -X POST "$MGMT/instances/enable?id=provider-b" \
		-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null || true
	del_auth_file "provider-hub-stagdrop.json"
	mock_rm "$MOCK_A" '{"name":"m-stag"}'
	if [ "$KEEP_UP" != 1 ]; then
		"$POC_ROOT/host/start_host.sh" stop >/dev/null 2>&1 || true
		for p in "${STARTED_MOCK_PIDS[@]:-}"; do kill "$p" 2>/dev/null || true; done
	fi
}
trap cleanup EXIT

mkdir -p "$WORK" "$RUNTIME_DIR" "$MOCK_BIN_DIR"
rm -f "$WORK"/*.json "$WORK"/*.code 2>/dev/null || true

echo "=================================================================="
echo " provider-hub STAGING (Phase 3) — host=$HOST"
echo " current .so: $CUR_SO"
echo " old     .so: $OLD_SO"
echo "=================================================================="

# ---------- prerequisites --------------------------------------------------------

if [ ! -f "$CUR_SO" ]; then
	if make -C "$REPO_ROOT" build >/dev/null 2>&1 && [ -f "$CUR_SO" ]; then
		ok "P0a current .so built via make"
	else
		bad "P0a current .so" "missing: $CUR_SO (run make build first)"
		printf '%s\n' "${RESULTS[@]}"; exit 1
	fi
fi
[ -f "$OLD_SO" ] || { bad "P0b old .so" "missing: $OLD_SO"; printf '%s\n' "${RESULTS[@]}"; exit 1; }

(cd "$POC_ROOT/mocks" && go build -o "$MOCK_BIN_DIR/mock-upstream" .) \
	|| { bad "P0c mock build" "go build failed"; printf '%s\n' "${RESULTS[@]}"; exit 1; }

# ---------- S1 fresh install ------------------------------------------------------

# Clean slate: stop anything running, wipe runtime state entirely.
"$POC_ROOT/host/start_host.sh" stop >/dev/null 2>&1 || true
pkill -x mock-upstream 2>/dev/null || true
sleep 0.3
rm -f "$AUTH_DIR"/*.json "$AUTH_DIR"/provider-hub.overlay "$AUTH_DIR"/.provider-hub-secret 2>/dev/null || true
rm -f "$RUNTIME_DIR/plugins/provider-hub.so" 2>/dev/null || true

"$MOCK_BIN_DIR/mock-upstream" -name mock-ollama-cloud -port 9901 \
	-keys oc-key-1,oc-key-2,oc-key-3 -models m1,m2,m3 > "$RUNTIME_DIR/mock-9901.log" 2>&1 &
STARTED_MOCK_PIDS+=($!)
"$MOCK_BIN_DIR/mock-upstream" -name mock-provider-b -port 9902 \
	-keys pb-key-1 -models m1 > "$RUNTIME_DIR/mock-9902.log" 2>&1 &
STARTED_MOCK_PIDS+=($!)
sleep 0.5
if curl -fsS --max-time 3 "$MOCK_A/healthz" >/dev/null && curl -fsS --max-time 3 "$MOCK_B/healthz" >/dev/null; then
	ok "S1a mocks up (9901, 9902)"
else
	bad "S1a mocks" "mock upstreams failed to start"; printf '%s\n' "${RESULTS[@]}"; exit 1
fi

S1_START=$(date +%s)
if ! restart_host "$CUR_SO"; then
	bad "S1 fresh install" "host failed to start"; printf '%s\n' "${RESULTS[@]}"; exit 1
fi
if wait_models "ollama-cloud/m1,ollama-cloud/m2,provider-b/m1" 60; then
	S1_ELAPSED=$(( $(date +%s) - S1_START ))
	if [ "$S1_ELAPSED" -le 60 ]; then
		ok "S1 fresh install: host up + 3 models published in ${S1_ELAPSED}s (<=60s)"
	else
		bad "S1 fresh install" "models published but took ${S1_ELAPSED}s (>60s)"
	fi
else
	bad "S1 fresh install" "baseline models absent after 60s"
fi

# ---------- S2 persisted credentials across restart --------------------------------

# Signed minted files (ollama-native/on-key-1 may not exist — it needs the key
# registered upstream first). Count signed plugin files before the restart.
MINTED_BEFORE=$(find "$AUTH_DIR" -maxdepth 1 -name 'provider-hub-*-??????????.json' | wc -l)
if ! restart_host "$CUR_SO"; then
	bad "S2 restart" "host failed to restart"
elif wait_models "ollama-cloud/m1,provider-b/m1" "$RUNTIME_POLL"; then
	C=$(chat_once "ollama-cloud/m1" "$WORK/s2.json")
	if [ "$C" = "200" ] && grep -q 'MARKER_OK' "$WORK/s2.json"; then
		ok "S2 restart: persisted credentials still serve (minted-before=$MINTED_BEFORE)"
	else
		bad "S2 persisted creds" "ollama-cloud/m1 -> http=$C after restart"
	fi
else
	bad "S2 restart" "models absent after restart"
fi

# ---------- S3 upgrade path --------------------------------------------------------
# Create a UI-managed instance on the OLD .so, then restart onto the CURRENT
# .so — the overlay entry must survive the upgrade.

curl -fsS --max-time 5 -X POST "$MOCK_B/__debug/add_key" \
	-H 'Content-Type: application/json' -d '{"key":"ui-mig-1"}' >/dev/null 2>&1

if ! restart_host "$OLD_SO"; then
	bad "S3 downgrade-to-old" "host failed on old .so"
elif ! wait_models "ollama-cloud/m1" "$RUNTIME_POLL"; then
	bad "S3 downgrade-to-old" "old .so never published models"
else
	CI=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 15 \
		-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
		-H 'Content-Type: application/json' \
		-d '{"id":"ui-migrated","adapter":"openai-compat","base-url":"http://127.0.0.1:9902","keys":["ui-mig-1"],"models":["m1"],"allow-private-upstream":true,"refresh-interval":"30s"}' 2>/dev/null)
	if [ "$CI" != "201" ]; then
		bad "S3 create ui-migrated (old .so)" "http=$CI"
	elif ! wait_models "ui-migrated/m1" "$RUNTIME_POLL"; then
		bad "S3 create ui-migrated" "ui-migrated/m1 never published on old .so"
	else
		ok "S3a ui-migrated created + published on old .so"
		if ! restart_host "$CUR_SO"; then
			bad "S3 upgrade restart" "host failed on current .so"
		elif wait_models "ui-migrated/m1,ollama-cloud/m1" "$RUNTIME_POLL"; then
			MANAGED=$(curl -sS --max-time 10 "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null \
				| jq -r '[.instances[]? | select(.id=="ui-migrated") | .managed] | .[0]' 2>/dev/null)
			if [ "$MANAGED" = "true" ]; then
				ok "S3 upgrade: ui-migrated (overlay) survived old -> current .so"
			else
				bad "S3 upgrade" "ui-migrated/m1 published but managed flag=$MANAGED"
			fi
		else
			bad "S3 upgrade" "ui-migrated/m1 absent after upgrading to current .so"
		fi
	fi
fi

# ---------- S4 rollback ------------------------------------------------------------

if ! restart_host "$OLD_SO"; then
	bad "S4 rollback" "host failed on old .so"
elif wait_models "ollama-cloud/m1,provider-b/m1" "$RUNTIME_POLL"; then
	C=$(chat_once "ollama-cloud/m1" "$WORK/s4.json")
	if [ "$C" = "200" ] && grep -q 'MARKER_OK' "$WORK/s4.json"; then
		ok "S4 rollback: current -> old .so keeps serving baseline models"
	else
		bad "S4 rollback" "ollama-cloud/m1 -> http=$C on old .so"
	fi
else
	bad "S4 rollback" "baseline models absent on old .so"
fi
# Restore the build under test for the remaining scenarios.
if ! restart_host "$CUR_SO" || ! wait_models "ollama-cloud/m1" "$RUNTIME_POLL"; then
	bad "S4 restore" "current .so did not come back — aborting S5-S7"
	printf '%s\n' "${RESULTS[@]}"; exit 1
fi

# ---------- S5 credential deletion --------------------------------------------------
# A file-drop credential whose key is NOT in any instance config publishes an
# exclusive hidden model; deleting it through the management API must retract
# the model permanently (no re-mint — nothing configured claims the key).

curl -fsS --max-time 5 -X POST "$MOCK_A/__debug/add_key" \
	-H 'Content-Type: application/json' -d '{"key":"stag-key-1"}' >/dev/null 2>&1
mock_add "$MOCK_A" '{"name":"m-stag","hidden":true}'
cat > "$AUTH_DIR/provider-hub-stagdrop.json" <<'EOF'
{"kind":"provider-hub","type":"provider-hub","instance":"ollama-cloud","upstream_key":"stag-key-1","name":"stag-1","models":["m-stag"]}
EOF
if ! wait_models "ollama-cloud/m-stag" "$RUNTIME_POLL"; then
	bad "S5 file-drop cred" "ollama-cloud/m-stag never published"
else
	DC=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
		-X DELETE "$HOST/v0/management/auth-files?name=provider-hub-stagdrop.json" \
		-H "Authorization: Bearer $MGMT_KEY" 2>/dev/null)
	rm -f "$AUTH_DIR/provider-hub-stagdrop.json"
	GONE=0
	for _ in $(seq 1 30); do
		json_has_model "$(models_list)" "ollama-cloud/m-stag" || { GONE=1; break; }
		sleep 1
	done
	if [ "$DC" = "200" ] && [ "$GONE" = 1 ]; then
		sleep 5
		if json_has_model "$(models_list)" "ollama-cloud/m-stag"; then
			bad "S5 credential deletion" "m-stag reappeared after delete (unexpected re-mint)"
		else
			ok "S5 credential deletion: file-drop cred removed, exclusive model retracted + stayed gone"
		fi
	else
		bad "S5 credential deletion" "delete=$DC retracted=$GONE"
	fi
fi
mock_rm "$MOCK_A" '{"name":"m-stag"}'

# ---------- S6 SSRF + UI smoke + auth ----------------------------------------------

C1=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
	-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
	-H 'Content-Type: application/json' \
	-d '{"id":"ssrf-stag","adapter":"openai-compat","base-url":"http://169.254.169.254/latest","keys":["k"]}' 2>/dev/null)
C2=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
	-X POST "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" \
	-H 'Content-Type: application/json' \
	-d '{"id":"ssrf-stag2","adapter":"openai-compat","base-url":"file:///etc/passwd","keys":["k"]}' 2>/dev/null)
if [ "$C1" = "400" ] && [ "$C2" = "400" ]; then
	ok "S6a SSRF: link-local + file:// base-urls rejected (400,400)"
else
	bad "S6a SSRF" "link-local=$C1 file=$C2 (want 400,400)"
fi

UI=$(curl -sS -o "$WORK/s6-ui.html" -w '%{http_code}' --max-time 10 \
	"$HOST/v0/resource/plugins/provider-hub/ui" 2>/dev/null)
if [ "$UI" = "200" ] && grep -qi 'html' "$WORK/s6-ui.html"; then
	ok "S6b public UI resource /ui serves HTML without auth"
else
	bad "S6b UI smoke" "http=$UI"
fi

NOAUTH=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
	"$MGMT/instances" 2>/dev/null)
WRONG=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
	"$MGMT/instances" -H "Authorization: Bearer wrong-key" 2>/dev/null)
if { [ "$NOAUTH" = "401" ] || [ "$NOAUTH" = "403" ]; } \
	&& { [ "$WRONG" = "401" ] || [ "$WRONG" = "403" ]; }; then
	ok "S6c management API rejects missing + wrong key ($NOAUTH/$WRONG)"
else
	bad "S6c management auth" "no-auth=$NOAUTH wrong-key=$WRONG"
fi

# ---------- S7 disabled instance across restart -------------------------------------

DIS=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 10 \
	-X POST "$MGMT/instances/disable?id=provider-b" -H "Authorization: Bearer $MGMT_KEY" \
	-H 'Content-Type: application/json' -d '{}' 2>/dev/null)
if [ "$DIS" != "200" ]; then
	bad "S7 disable provider-b" "http=$DIS"
elif ! restart_host "$CUR_SO"; then
	bad "S7 restart" "host failed"
elif ! wait_models "ollama-cloud/m1" "$RUNTIME_POLL"; then
	bad "S7 restart" "plugin models absent after restart"
else
	sleep 4  # let reconcile + discovery settle before asserting absence
	PB_GONE=1
	json_has_model "$(models_list)" "provider-b/m1" && PB_GONE=0
	STILL=$(curl -sS --max-time 10 "$MGMT/instances" -H "Authorization: Bearer $MGMT_KEY" 2>/dev/null \
		| jq -r '[.instances[]? | select(.id=="provider-b") | .disabled] | .[0]' 2>/dev/null)
	if [ "$PB_GONE" = 1 ] && [ "$STILL" = "true" ]; then
		ok "S7 disabled instance stays disabled across restart (models retracted)"
	else
		bad "S7 disabled persistence" "models_gone=$PB_GONE disabled=$STILL"
	fi
	curl -sS --max-time 10 -o /dev/null -X POST "$MGMT/instances/enable?id=provider-b" \
		-H "Authorization: Bearer $MGMT_KEY" -H 'Content-Type: application/json' -d '{}' 2>/dev/null
fi

# ---------- panic sweep + summary ---------------------------------------------------

if [ "$(panics)" = "0" ]; then
	ok "S-final no panic lines in host.log across the suite"
else
	bad "S-final panics" "$(panics) panic line(s) in host.log"
fi

echo
echo "============================== SUMMARY ============================"
printf '%s\n' "${RESULTS[@]}"
echo "-------------------------------------------------------------------"
echo "pass=$PASS fail=$FAIL skip=$SKIP"
[ "$FAIL" = 0 ]

#!/usr/bin/env bash
# run_poc.sh — orchestrate the provider-hub POC end to end.
#
#   bash poc/run_poc.sh [-mode files|save] [-so <path>] [--no-tests] [--keep-up]
#
#   -so <path> / PLUGIN_SO env: .so to stage for the host — the production
#   skeleton passes the repo-root build; default is the POC artifact
#   (poc/plugin/provider-hub.so).
#
# Steps: build mocks -> build plugin (best effort) -> start mocks -> start host
# -> integration tests -> RESULTS.md. Runtime artifacts live in poc/runtime/
# (gitignored). Everything the script started is killed on exit unless
# --keep-up.
set -uo pipefail

export PATH="$HOME/.local/go/bin:$PATH"
POC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
RUNTIME="$POC_ROOT/runtime"
MOCK_BIN_DIR="$POC_ROOT/mocks/bin"
MODE="files"
RUN_TESTS=1
KEEP_UP=0
PLUGIN_SO="${PLUGIN_SO:-}"
STARTED_PIDS=()

while [ $# -gt 0 ]; do
	case "$1" in
		-mode)      MODE="$2"; shift 2 ;;
		-mode=*)    MODE="${1#*=}"; shift ;;
		-so)        PLUGIN_SO="$2"; shift 2 ;;
		-so=*)      PLUGIN_SO="${1#*=}"; shift ;;
		--no-tests) RUN_TESTS=0; shift ;;
		--keep-up)  KEEP_UP=1; shift ;;
		-h|--help)  sed -n '2,12p' "$0"; exit 0 ;;
		*) echo "unknown arg: $1" >&2; exit 2 ;;
	esac
done

# Serialize POC runs: parallel runs share runtime/ and fixed ports and
# corrupt each other (observed mid-flight during CC lanes).
exec 9>"$POC_ROOT/.run_poc.lock"
flock -w 600 9 || { echo "[poc] another run_poc.sh holds the lock (600s timeout)" >&2; exit 3; }

# Clean slate: stale auth/plugins/plugins-shadow files from earlier runs
# caused false failures (zombie auth files shadowed new instances).
rm -rf "$RUNTIME"
mkdir -p "$RUNTIME" "$MOCK_BIN_DIR"
[ -f "$RUNTIME/.gitignore" ] || printf '*\n!.gitignore\n' > "$RUNTIME/.gitignore"

cleanup() {
	[ "$KEEP_UP" = 1 ] && { echo "[poc] --keep-up: leaving processes running"; return; }
	echo "[poc] cleanup: stopping host + mocks"
	"$POC_ROOT/host/start_host.sh" stop >/dev/null 2>&1 || true
	for p in "${STARTED_PIDS[@]:-}"; do kill "$p" 2>/dev/null || true; done
}
trap cleanup EXIT

note() { echo; echo "==> $*"; }
say()  { echo "[poc] $*"; }

RESULTS="$POC_ROOT/RESULTS.md"
HOST_VER="$(/tmp/opencode/cliproxy-8.0.35/cli-proxy-api -h 2>&1 | head -1)"
{
	echo "# POC run $(date -Is)"
	echo "go: $(go version 2>/dev/null || echo 'go missing')"
	echo "host binary: ${HOST_VER:-unknown} (expected v8.0.35 @ ae3ee3be)"
	echo "mode: $MODE"
	echo "plugin .so: ${PLUGIN_SO:-<poc default>}"
	echo
} > "$RESULTS"

# ---- build mocks --------------------------------------------------------------
note "build mocks"
if (cd "$POC_ROOT/mocks" && go build -o "$MOCK_BIN_DIR/mock-upstream" .); then
	say "mocks built: $MOCK_BIN_DIR/mock-upstream"
	echo "- mocks build: OK" >> "$RESULTS"
else
	echo "- mocks build: FAILED" >> "$RESULTS"
	echo "run_poc: mock build failed" >&2; exit 1
fi

# ---- build plugin (lane-owned; tolerate missing) ------------------------------
note "build plugin"
PLUGIN_STATUS="missing"
PLUGIN_ERR=""
if [ -n "$PLUGIN_SO" ]; then
	if [ -f "$PLUGIN_SO" ]; then
		PLUGIN_STATUS="external $(cd "$(dirname "$PLUGIN_SO")" && pwd)/$(basename "$PLUGIN_SO")"
	else
		PLUGIN_STATUS="external missing: $PLUGIN_SO"
		PLUGIN_ERR="-so file not found"
	fi
elif [ -f "$POC_ROOT/plugin/Makefile" ] && make -C "$POC_ROOT/plugin" >/dev/null 2>&1 && [ -f "$POC_ROOT/plugin/provider-hub.so" ]; then
	PLUGIN_STATUS="built via make"
elif [ -d "$POC_ROOT/plugin/cmd" ]; then
	if (cd "$POC_ROOT/plugin" && CGO_ENABLED=1 go build -buildmode=c-shared -o provider-hub.so ./cmd/provider-hub) 2>"$RUNTIME/plugin-build.err"; then
		PLUGIN_STATUS="built via go build"
	else
		PLUGIN_STATUS="build failed (see runtime/plugin-build.err)"
		PLUGIN_ERR="$(tail -3 "$RUNTIME/plugin-build.err" 2>/dev/null)"
	fi
fi
say "plugin: $PLUGIN_STATUS"
[ -n "$PLUGIN_ERR" ] && say "  last error: $PLUGIN_ERR"
echo "- plugin build: $PLUGIN_STATUS" >> "$RESULTS"

# ---- start mocks ---------------------------------------------------------------
note "start mocks"
pkill -x mock-upstream 2>/dev/null || true
sleep 0.3
# NOTE: mock-ollama-cloud also accepts oc-key-3 + m3 (superset of contract §5)
# so the runtime-add-auth test has something to publish.
"$MOCK_BIN_DIR/mock-upstream" -name mock-ollama-cloud -port 9901 \
	-keys oc-key-1,oc-key-2,oc-key-3 -models m1,m2,m3 > "$RUNTIME/mock-9901.log" 2>&1 &
STARTED_PIDS+=($!)
"$MOCK_BIN_DIR/mock-upstream" -name mock-provider-b -port 9902 \
	-keys pb-key-1 -models m1,m-stream-err0 > "$RUNTIME/mock-9902.log" 2>&1 &
STARTED_PIDS+=($!)
# mock-commandcode :9903 — Command Code surface (CC-2): /alpha/generate,
# /provider/v1/{chat/completions,messages}, /alpha/{whoami,billing/*,
# usage/summary}. cc-key-1 is the config key; user_* keys are what the
# connect callback writes into ad-hoc credential files.
"$MOCK_BIN_DIR/mock-upstream" -name mock-commandcode -port 9903 \
	-keys cc-key-1,user_test_key,user_poc_key -models cc-main \
	> "$RUNTIME/mock-9903.log" 2>&1 &
STARTED_PIDS+=($!)
sleep 0.5
for u in http://127.0.0.1:9901 http://127.0.0.1:9902 http://127.0.0.1:9903; do
	curl -fsS --max-time 3 "$u/healthz" >/dev/null \
		&& say "mock up: $u" || { echo "mock $u failed to start" >&2; exit 1; }
done
echo "- mocks start: OK (9901, 9902, 9903)" >> "$RESULTS"

# ---- start host ----------------------------------------------------------------
note "start host (mode=$MODE)"
HOST_ARGS=(-mode "$MODE")
[ -n "$PLUGIN_SO" ] && HOST_ARGS+=(-so "$PLUGIN_SO")
if "$POC_ROOT/host/start_host.sh" "${HOST_ARGS[@]}"; then
	echo "- host start: OK" >> "$RESULTS"
else
	echo "- host start: FAILED (see $RUNTIME/host.log)" >> "$RESULTS"
	echo "run_poc: host failed to start" >&2; exit 1
fi

# ---- tests ---------------------------------------------------------------------
if [ "$RUN_TESTS" = 1 ]; then
	note "integration tests"
	TEST_LOG="$RUNTIME/integration.out"
	"$POC_ROOT/tests/integration.sh" 2>&1 | tee "$TEST_LOG"
	TEST_RC=${PIPESTATUS[0]}
	{
		echo
		echo '```'
		cat "$TEST_LOG"
		echo '```'
	} >> "$RESULTS"
	say "test exit=$TEST_RC — results in $RESULTS"
	exit "$TEST_RC"
fi
say "no-tests requested; stack left $([ "$KEEP_UP" = 1 ] && echo running || echo 'will be cleaned')"

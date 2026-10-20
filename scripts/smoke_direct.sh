#!/usr/bin/env bash
# smoke_direct.sh — out-of-host smoke test using the directHTTP transport.
#
# Starts the POC mock upstream (if not already running on :9901), builds
# cmd/hub-smoke (Direct transport — no host callbacks) and executes one
# non-stream + one stream request.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export PATH="$HOME/.local/go/bin:$PATH"
MOCK="$ROOT/poc/mocks/bin/mock-upstream"
BIN="$ROOT/bin/hub-smoke"
PORT="${PORT:-9901}"

cd "$ROOT"
mkdir -p bin

if ! curl -fsS --max-time 2 "http://127.0.0.1:$PORT/healthz" >/dev/null 2>&1; then
	if [ ! -x "$MOCK" ]; then
		(cd poc/mocks && go build -o bin/mock-upstream .)
		MOCK="$ROOT/poc/mocks/bin/mock-upstream"
	fi
	echo "[smoke] starting mock on :$PORT"
	"$MOCK" -name mock-ollama-cloud -port "$PORT" \
		-keys oc-key-1,oc-key-2,oc-key-3 -models m1,m2,m3 \
		> "$ROOT/poc/runtime/mock-smoke.log" 2>&1 &
	MOCK_PID=$!
	trap 'kill "$MOCK_PID" 2>/dev/null || true' EXIT
	sleep 0.5
fi

go build -o "$BIN" ./cmd/hub-smoke

echo "== non-stream =="
"$BIN" -base-url "http://127.0.0.1:$PORT" -key oc-key-1 -model m1

echo "== stream =="
"$BIN" -base-url "http://127.0.0.1:$PORT" -key oc-key-1 -model m1 -stream

echo "[smoke] done"

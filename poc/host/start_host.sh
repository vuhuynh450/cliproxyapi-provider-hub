#!/usr/bin/env bash
# start_host.sh — start the CLIProxyAPI host for the provider-hub POC.
#
# Usage:
#   start_host.sh [-mode files|save] [-config <path>] [-so|-plugin-so <path>]
#   start_host.sh stop
#
# -so / -plugin-so picks the .so to stage; default is the POC artifact at
# poc/plugin/provider-hub.so (the production build passes the repo-root .so).
#
# Modes:
#   files (default) — seed auth JSON files into runtime/auth before start;
#                     the host file-store picks them up via auth.parse.
#   save            — start with an empty auth dir; the plugin is expected to
#                     mint credentials itself via host.auth.save.
#
# Artifacts (all under poc/runtime/, gitignored):
#   config.rendered.yaml  rendered host config
#   auth/                 auth files (mode=files seeds 3 records)
#   plugins/provider-hub.so
#   host.log  host.pid
set -euo pipefail

HOST_BIN="${CLIPROXY_BIN:-/tmp/opencode/cliproxy-8.0.35/cli-proxy-api}"
POC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
RUNTIME="$POC_ROOT/runtime"
CONFIG_TPL="$POC_ROOT/host/config.yaml"
MODE="files"
PLUGIN_SO=""
PORT=18317

usage() { sed -n '2,20p' "$0"; exit "${1:-0}"; }

while [ $# -gt 0 ]; do
	case "$1" in
		-mode)      MODE="$2"; shift 2 ;;
		-mode=*)    MODE="${1#*=}"; shift ;;
		-config)    CONFIG_TPL="$2"; shift 2 ;;
		-plugin-so|-so) PLUGIN_SO="$2"; shift 2 ;;
		stop)       MODE="stop"; shift ;;
		-h|--help)  usage 0 ;;
		*) echo "unknown arg: $1" >&2; usage 1 ;;
	esac
done

stop_host() {
	if [ -f "$RUNTIME/host.pid" ]; then
		local pid; pid="$(cat "$RUNTIME/host.pid")"
		if [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null; then
			kill "$pid" 2>/dev/null || true
			for _ in $(seq 1 20); do kill -0 "$pid" 2>/dev/null || break; sleep 0.2; done
			kill -9 "$pid" 2>/dev/null || true
			echo "[host] stopped pid=$pid"
		fi
		rm -f "$RUNTIME/host.pid"
	fi
}

[ "$MODE" = "stop" ] && { stop_host; exit 0; }
[ "$MODE" = "files" ] || [ "$MODE" = "save" ] || { echo "bad -mode: $MODE" >&2; exit 2; }
[ -x "$HOST_BIN" ] || { echo "host binary not executable: $HOST_BIN" >&2; exit 2; }

mkdir -p "$RUNTIME/auth" "$RUNTIME/plugins"

# Render config template -> runtime (never mutate the checked-in file).
sed "s|__POC_ROOT__|$POC_ROOT|g" "$CONFIG_TPL" > "$RUNTIME/config.rendered.yaml"

# Stage plugin .so (best effort — host must still start without it).
if [ -z "$PLUGIN_SO" ] && [ -f "$POC_ROOT/plugin/provider-hub.so" ]; then
	PLUGIN_SO="$POC_ROOT/plugin/provider-hub.so"
fi
if [ -n "$PLUGIN_SO" ] && [ -f "$PLUGIN_SO" ]; then
	# -so may point at the already-staged file (restart within a run):
	# copying a file onto itself fails under set -e.
	if [ ! "$PLUGIN_SO" -ef "$RUNTIME/plugins/provider-hub.so" ] 2>/dev/null; then
		cp -f "$PLUGIN_SO" "$RUNTIME/plugins/provider-hub.so"
	fi
	echo "[host] staged plugin: $PLUGIN_SO"
else
	rm -f "$RUNTIME/plugins/provider-hub.so"
	echo "[host] WARN: provider-hub.so not found — host starts without the plugin" >&2
fi

# Seed auth files (contract §4 format + "type" for host provider dispatch).
if [ "$MODE" = "files" ]; then
	cat > "$RUNTIME/auth/provider-hub-ollama-cloud-key-1.json" <<'EOF'
{"kind":"provider-hub","type":"provider-hub","instance":"ollama-cloud","upstream_key":"oc-key-1","name":"oc-1"}
EOF
	cat > "$RUNTIME/auth/provider-hub-ollama-cloud-key-2.json" <<'EOF'
{"kind":"provider-hub","type":"provider-hub","instance":"ollama-cloud","upstream_key":"oc-key-2","name":"oc-2"}
EOF
	cat > "$RUNTIME/auth/provider-hub-provider-b-key-1.json" <<'EOF'
{"kind":"provider-hub","type":"provider-hub","instance":"provider-b","upstream_key":"pb-key-1","name":"pb-1"}
EOF
	echo "[host] seeded 3 auth files (mode=files)"
else
	rm -f "$RUNTIME/auth"/*.json 2>/dev/null || true
	echo "[host] auth dir left empty (mode=save — plugin must mint auths)"
fi

stop_host

echo "[host] starting $HOST_BIN (port $PORT, mode=$MODE)"
"$HOST_BIN" -config "$RUNTIME/config.rendered.yaml" -local-model \
	> "$RUNTIME/host.log" 2>&1 &
echo $! > "$RUNTIME/host.pid"

for i in $(seq 1 150); do
	if curl -fsS -o /dev/null "http://127.0.0.1:$PORT/healthz" 2>/dev/null; then
		echo "[host] up after $((i * 200))ms — log: $RUNTIME/host.log"
		exit 0
	fi
	kill -0 "$(cat "$RUNTIME/host.pid")" 2>/dev/null || {
		echo "[host] process died; last log lines:" >&2
		tail -20 "$RUNTIME/host.log" >&2
		exit 1
	}
	sleep 0.2
done
echo "[host] FAIL: not healthy after 30s; last log lines:" >&2
tail -30 "$RUNTIME/host.log" >&2
exit 1

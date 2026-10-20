#!/usr/bin/env bash
# build_all.sh — cross-compile the plugin for the supported target matrix.
#
#   bash scripts/build_all.sh [-v VERSION]
#
# Matrix (RESEARCH-SDK.md §k):
#   linux/amd64    CC gcc (or manylinux via scripts/release.sh for releases)
#   linux/arm64    CC aarch64-linux-gnu-gcc
#   darwin/arm64   CC arm64-apple-darwin*-cc (osxcross) or `zig cc` — usually
#                  NOT buildable from a Linux host; skipped with a warning.
#   windows/amd64  CC x86_64-w64-mingw32-gcc
#   darwin/amd64   EXCLUDED — Go c-shared TLS slot collision (golang/go#38692).
#
# c-shared requires CGO, so each target needs a real cross C toolchain.
# Missing toolchain => skip + warn, never fail the whole matrix. Every
# artifact that is produced is verified with `file` and a symbol check for
# cliproxy_plugin_init (nm -D / nm / objdump / strings, whatever can read it).
set -uo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export PATH="$HOME/.local/go/bin:$PATH"

VERSION="${VERSION:-0.1.0}"
while [ $# -gt 0 ]; do
	case "$1" in
		-v)   VERSION="$2"; shift 2 ;;
		-v=*) VERSION="${1#*=}"; shift ;;
		-h|--help) sed -n '2,14p' "$0"; exit 0 ;;
		*) echo "unknown arg: $1" >&2; exit 2 ;;
	esac
done
VERSION="${VERSION#v}"

DIST="$ROOT/dist"
PKG="github.com/vuhuynh450/cliproxyapi-provider-hub"
LDFLAGS="-X $PKG/internal/cliproxy.PluginVersion=$VERSION -X main.pluginVersion=$VERSION"

mkdir -p "$DIST"

BUILT=0
SKIPPED=0
FAILED=0

# find_darwin_cc: osxcross-style compiler or zig cc, else empty.
find_darwin_cc() {
	local c
	for c in arm64-apple-darwin23-cc arm64-apple-darwin22-cc arm64-apple-darwin21-cc \
	         arm64-apple-darwin20.4-cc arm64-apple-darwin-cc; do
		if command -v "$c" >/dev/null 2>&1; then echo "$c"; return 0; fi
	done
	if command -v zig >/dev/null 2>&1; then echo "zig cc -target aarch64-macos"; return 0; fi
	return 1
}

# verify_artifact <file>: print `file` output + confirm cliproxy_plugin_init.
verify_artifact() {
	local f="$1"
	file "$f" || true
	if nm -D "$f" 2>/dev/null | grep -q 'cliproxy_plugin_init'; then
		echo "  symbol: cliproxy_plugin_init (dynsym)"
		return 0
	fi
	if nm "$f" 2>/dev/null | grep -q 'cliproxy_plugin_init'; then
		echo "  symbol: cliproxy_plugin_init (symtab)"
		return 0
	fi
	if objdump -T "$f" 2>/dev/null | grep -q 'cliproxy_plugin_init'; then
		echo "  symbol: cliproxy_plugin_init (objdump -T)"
		return 0
	fi
	if strings "$f" 2>/dev/null | grep -qx 'cliproxy_plugin_init'; then
		echo "  symbol: cliproxy_plugin_init (strings — PE/other format)"
		return 0
	fi
	echo "  WARN: cliproxy_plugin_init not found in $f" >&2
	return 1
}

# build_one <goos> <goarch> <cc>
build_one() {
	local goos="$1" goarch="$2" cc="$3"
	local ext out
	case "$goos" in
		darwin)  ext="dylib" ;;
		windows) ext="dll" ;;
		*)       ext="so" ;;
	esac
	out="$DIST/provider-hub-v${VERSION}-${goos}-${goarch}.${ext}"

	if [ -z "$cc" ]; then
		echo "[skip] $goos/$goarch — no cross C toolchain available" >&2
		SKIPPED=$((SKIPPED+1))
		return 0
	fi

	echo "[build] $goos/$goarch (CC=$cc) -> $(basename "$out")"
	if CGO_ENABLED=1 GOOS="$goos" GOARCH="$goarch" CC="$cc" \
		go build -buildmode=c-shared -ldflags "$LDFLAGS" -o "$out" ./cmd/provider-hub; then
		rm -f "${out%.*}.h"
		if verify_artifact "$out"; then
			BUILT=$((BUILT+1))
		else
			FAILED=$((FAILED+1))
		fi
	else
		echo "[fail] $goos/$goarch — go build failed" >&2
		rm -f "$out" "${out%.*}.h"
		FAILED=$((FAILED+1))
	fi
}

cd "$ROOT"

build_one linux   amd64 "$(command -v gcc || true)"
build_one linux   arm64 "$(command -v aarch64-linux-gnu-gcc || true)"
build_one darwin  arm64 "$(find_darwin_cc || true)"
build_one windows amd64 "$(command -v x86_64-w64-mingw32-gcc || true)"

echo
echo "[matrix] built=$BUILT skipped=$SKIPPED failed=$FAILED (darwin/amd64 excluded by design)"

# A failed build is an error; missing toolchains are not.
[ "$FAILED" -eq 0 ]

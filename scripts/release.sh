#!/usr/bin/env bash
# release.sh — build release artifacts into dist/ and write checksums.
#
#   bash scripts/release.sh [-v VERSION] [-goos GOOS] [-goarch GOARCH] [--no-sbom]
#
#   -v / VERSION env   semver without leading "v" (a leading v is stripped).
#   -goos / -goarch    target platform; defaults to the host's. Only
#                      linux/amd64 gets the manylinux2014 container path.
#   --no-sbom          skip the `go version -m` SBOM dump.
#   MANYLINUX=auto|1|0 auto: use docker + manylinux2014 for linux/amd64 when
#                      docker is available (glibc 2.17 baseline — matches the
#                      CLIProxyAPI release binary, see RESEARCH-SDK.md §k).
#
# Outputs (dist/, gitignored):
#   provider-hub-v<VER>-<goos>-<goarch>.<ext>   shared library
#   provider-hub-v<VER>-<goos>-<goarch>.sbom.txt  go build info (unless --no-sbom)
#   checksums.txt                               sha256 of every artifact
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
export PATH="$HOME/.local/go/bin:$PATH"

VERSION="${VERSION:-0.1.0}"
GOOS_T="$(go env GOOS)"
GOARCH_T="$(go env GOARCH)"
SBOM=1
MANYLINUX="${MANYLINUX:-auto}"
MANYLINUX_IMAGE="${MANYLINUX_IMAGE:-quay.io/pypa/manylinux2014_x86_64:latest}"

while [ $# -gt 0 ]; do
	case "$1" in
		-v)       VERSION="$2"; shift 2 ;;
		-v=*)     VERSION="${1#*=}"; shift ;;
		-goos)    GOOS_T="$2"; shift 2 ;;
		-goarch)  GOARCH_T="$2"; shift 2 ;;
		--no-sbom) SBOM=0; shift ;;
		-h|--help) sed -n '2,17p' "$0"; exit 0 ;;
		*) echo "unknown arg: $1" >&2; exit 2 ;;
	esac
done

VERSION="${VERSION#v}"   # accept v0.1.0 or 0.1.0
DIST="$ROOT/dist"
PKG="github.com/vuhuynh450/cliproxyapi-provider-hub"
LDFLAGS="-X $PKG/internal/cliproxy.PluginVersion=$VERSION -X main.pluginVersion=$VERSION"

case "$GOOS_T" in
	darwin) EXT="dylib" ;;
	windows) EXT="dll" ;;
	*) EXT="so" ;;
esac

ART="provider-hub-v${VERSION}-${GOOS_T}-${GOARCH_T}.${EXT}"
OUT="$DIST/$ART"

echo "[release] provider-hub v$VERSION -> $GOOS_T/$GOARCH_T ($ART)"

rm -rf "$DIST"
mkdir -p "$DIST"

build_cmd() {
	CGO_ENABLED=1 GOOS="$GOOS_T" GOARCH="$GOARCH_T" \
		go build -buildmode=c-shared -ldflags "$LDFLAGS" -o "$OUT" ./cmd/provider-hub
}

use_manylinux=0
if [ "$GOOS_T/$GOARCH_T" = "linux/amd64" ]; then
	case "$MANYLINUX" in
		1|yes) use_manylinux=1 ;;
		0|no)  use_manylinux=0 ;;
		auto)  command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1 \
		           && use_manylinux=1 || use_manylinux=0 ;;
		*) echo "[release] MANYLINUX=$MANYLINUX invalid (auto|1|0)" >&2; exit 2 ;;
	esac
fi

if [ "$use_manylinux" = 1 ]; then
	# Build inside manylinux2014 so the .so links against glibc 2.17, the same
	# baseline as the CLIProxyAPI release binary. The host Go toolchain (static
	# binaries) and module cache are mounted in; only gcc inside the container
	# matters. PATH is exported inside the command so the image's own PATH —
	# which carries the devtoolset gcc — stays intact.
	GO_ROOT="$(cd "$(dirname "$(command -v go)")/.." && pwd)"
	GO_MODCACHE="$(go env GOMODCACHE)"
	docker run --rm --user "$(id -u):$(id -g)" \
		-v "$ROOT":/src -w /src \
		-v "$GO_ROOT":/go:ro \
		-v "$GO_MODCACHE":/gomodcache \
		-e GOROOT=/go -e GOCACHE=/tmp/gocache -e GOMODCACHE=/gomodcache -e HOME=/tmp \
		"$MANYLINUX_IMAGE" \
		bash -c "export PATH=/go/bin:\$PATH; set -e; \
			git config --global --add safe.directory /src; \
			gcc --version | head -1; \
			CGO_ENABLED=1 go build -buildmode=c-shared \
			-ldflags '$LDFLAGS' -o 'dist/$ART' ./cmd/provider-hub" \
		&& use_manylinux=done \
		|| { echo "[release] WARN: manylinux build failed — falling back to host build" >&2; use_manylinux=0; }

	if [ "$use_manylinux" = done ]; then
		echo "[release] built inside $(basename "$MANYLINUX_IMAGE") (glibc 2.17 baseline)"
	else
		echo "[release] WARN: host-build glibc $(ldd --version 2>/dev/null | awk 'NR==1{print $NF}') baseline" >&2
		build_cmd
	fi
else
	if [ "$GOOS_T/$GOARCH_T" = "linux/amd64" ] && [ "$MANYLINUX" != "0" ] && [ "$MANYLINUX" != "no" ]; then
		echo "[release] WARN: docker not available — host-build glibc $(ldd --version 2>/dev/null | awk 'NR==1{print $NF}') baseline" >&2
	fi
	build_cmd
fi

# go build -o x.so also emits x.h (cgo export header) — not a release artifact.
rm -f "$DIST/provider-hub-v${VERSION}-${GOOS_T}-${GOARCH_T}.h"

# --- verify artifact -------------------------------------------------------
file "$OUT"
# Mach-O dylibs from Go's c-shared mode carry exports in the dyld export
# trie; nm reads only LC_SYMTAB and can report "no symbols" for them.
exports_ok=0
if command -v dyld_info >/dev/null 2>&1 && dyld_info -exports "$OUT" 2>/dev/null | grep -q 'cliproxy_plugin_init'; then
	exports_ok=1
elif nm -D "$OUT" 2>/dev/null | grep -q 'cliproxy_plugin_init'; then
	exports_ok=1
elif nm "$OUT" 2>/dev/null | grep -q 'cliproxy_plugin_init'; then
	exports_ok=1
fi
if [ "$exports_ok" != 1 ]; then
	echo "[release] FAIL: cliproxy_plugin_init not exported from $ART" >&2
	exit 1
fi
echo "[release] OK: cliproxy_plugin_init exported"

# --- SBOM (best effort) ----------------------------------------------------
if [ "$SBOM" = 1 ]; then
	SBOM_FILE="$DIST/provider-hub-v${VERSION}-${GOOS_T}-${GOARCH_T}.sbom.txt"
	if go version -m "$OUT" >"$SBOM_FILE" 2>/dev/null; then
		echo "[release] sbom: $(basename "$SBOM_FILE")"
	else
		rm -f "$SBOM_FILE"
		echo "[release] WARN: go version -m failed — skipping sbom" >&2
	fi
fi

# --- checksums --------------------------------------------------------------
# sha256sum is GNU coreutils; macOS only ships shasum (no `--` separator).
if command -v sha256sum >/dev/null 2>&1; then
	(cd "$DIST" && sha256sum -- * >checksums.txt)
else
	(cd "$DIST" && shasum -a 256 * >checksums.txt)
fi
echo "[release] checksums:"
cat "$DIST/checksums.txt"

echo "[release] done -> $DIST"

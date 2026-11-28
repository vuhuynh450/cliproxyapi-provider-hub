#!/usr/bin/env bash
# package_plugin_store.sh — package a built plugin library for the
# CLIProxyAPI Plugin Store and append its SHA256 to checksums.txt.
#
# Usage:
#   scripts/package_plugin_store.sh <version> <goos> <goarch> <library> [out-dir]
#
# Output (out-dir defaults to dist/):
#   <plugin-id>_<version>_<goos>_<goarch>.zip
#   checksums.txt   (sha256sum format; existing entries are preserved)
#
# ZIP layout: the dynamic library sits at the archive root and is named
# exactly provider-hub.<so|dylib|dll> — CLIProxyAPI rejects nested paths and
# versioned file names inside the archive.
set -euo pipefail

if [ $# -lt 4 ]; then
	echo "usage: $0 <version> <goos> <goarch> <library> [out-dir]" >&2
	exit 2
fi

VERSION="${1#v}"
GOOS_T="$2"
GOARCH_T="$3"
LIB="$4"
OUT_DIR="${5:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/dist}"

case "$GOOS_T" in
	linux)   EXT="so" ;;
	darwin)  EXT="dylib" ;;
	windows) EXT="dll" ;;
	*) echo "unsupported goos: $GOOS_T" >&2; exit 2 ;;
esac

[ -f "$LIB" ] || { echo "library not found: $LIB" >&2; exit 1; }

case "$VERSION" in
	''|*[!0-9A-Za-z.+-]*) echo "invalid version: $VERSION" >&2; exit 2 ;;
	[0-9]*) ;;
	*) echo "version must start with a digit: $VERSION" >&2; exit 2 ;;
esac

mkdir -p "$OUT_DIR"
OUT_DIR="$(cd "$OUT_DIR" && pwd)"

# sha256sum is a GNU coreutils tool; macOS only has shasum.
sha256_file() {
	if command -v sha256sum >/dev/null 2>&1; then
		sha256sum "$1"
	else
		shasum -a 256 "$1"
	fi
}

NAME="provider-hub_${VERSION}_${GOOS_T}_${GOARCH_T}.zip"
STAGE="$(mktemp -d)"
trap 'rm -rf "$STAGE"' EXIT

cp "$LIB" "$STAGE/provider-hub.$EXT"
chmod 755 "$STAGE/provider-hub.$EXT"

rm -f "$OUT_DIR/$NAME"
if command -v zip >/dev/null 2>&1; then
	(cd "$STAGE" && zip -q -9 "$OUT_DIR/$NAME" "provider-hub.$EXT")
else
	python3 - "$STAGE/provider-hub.$EXT" "$OUT_DIR/$NAME" <<'PY'
import os, sys, zipfile
src, dst = sys.argv[1], sys.argv[2]
with zipfile.ZipFile(dst, "w", zipfile.ZIP_DEFLATED, compresslevel=9) as z:
    z.write(src, os.path.basename(src))
PY
fi

# Verify the archive contains exactly the root library and nothing else.
listing="$(python3 - "$OUT_DIR/$NAME" <<'PY'
import sys, zipfile
with zipfile.ZipFile(sys.argv[1]) as z:
    for info in z.infolist():
        print(info.filename)
PY
)"
expected="provider-hub.$EXT"
if [ "$listing" != "$expected" ]; then
	echo "FAIL: $NAME must contain only $expected at the root; got:" >&2
	echo "$listing" >&2
	exit 1
fi

SUM="$(sha256_file "$OUT_DIR/$NAME" | awk '{print $1}')"
CHECKSUMS="$OUT_DIR/checksums.txt"
touch "$CHECKSUMS"
tmp="$(mktemp)"
grep -v "  $NAME\$" "$CHECKSUMS" >"$tmp" || true
printf '%s  %s\n' "$SUM" "$NAME" >>"$tmp"
LC_ALL=C sort -k2 "$tmp" >"$CHECKSUMS"
rm -f "$tmp"

(cd "$OUT_DIR" && [ "$(sha256_file "$NAME" | awk '{print $1}')" = "$SUM" ])
echo "PASS: $OUT_DIR/$NAME (sha256 $SUM)"

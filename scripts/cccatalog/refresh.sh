#!/usr/bin/env bash
# scripts/cccatalog/refresh.sh — regenerate internal/providers/commandcode_catalog.go
# from the published command-code npm package (dist-tags.latest unless a
# version is pinned on the command line).
#
#   scripts/cccatalog/refresh.sh            # latest
#   scripts/cccatalog/refresh.sh 1.86.3     # pinned
#
# Fetches the registry dist-tag, downloads the package's bundled models.md
# (membership authority — reference issue #130) and cli.mjs
# (inputModalities/contextWindow enrichment), then runs gen.py with the
# currently-committed catalog as the carry-forward base. Ladder notes and
# pending fields print on stderr — review them before committing.
set -euo pipefail

ROOT="$(cd "$(dirname "$0")/../.." && pwd)"
OUT="$ROOT/internal/providers/commandcode_catalog.go"
WORKDIR="$(mktemp -d)"
trap 'rm -rf "$WORKDIR"' EXIT

VERSION="${1:-}"
if [ -z "$VERSION" ]; then
  VERSION="$(curl -fsS https://registry.npmjs.org/command-code |
    python3 -c 'import json,sys;print(json.load(sys.stdin)["dist-tags"]["latest"])')"
fi
echo "refresh: command-code@$VERSION" >&2

curl -fsS -o "$WORKDIR/models.md" \
  "https://unpkg.com/command-code@$VERSION/dist/bundled/command-code-knowledge/reference/models.md"
curl -fsSL -o "$WORKDIR/cli.mjs" \
  "https://unpkg.com/command-code@$VERSION/dist/cli.mjs"

python3 "$ROOT/scripts/cccatalog/gen.py" \
  --from-files "$WORKDIR" --version "$VERSION" --prev "$OUT" > "$OUT.new"

gofmt -w "$OUT.new" 2>/dev/null || true
mv "$OUT.new" "$OUT"
echo "refresh: wrote $OUT" >&2

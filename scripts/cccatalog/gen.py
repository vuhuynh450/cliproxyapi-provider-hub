#!/usr/bin/env python3
"""Generate internal/providers/commandcode_catalog.go.

Two modes:

  # preferred — generate straight from the published npm package:
  scripts/cccatalog/refresh.sh [version]                (fetch + generate)
  python3 scripts/cccatalog/gen.py --from-files <dir> --version <v> \
      [--prev internal/providers/commandcode_catalog.go]

      <dir> must contain the command-code@<v> package files:
        models.md  dist/bundled/command-code-knowledge/reference/models.md
        cli.mjs    dist/cli.mjs   (inputModalities/contextWindow enrichment)

  # legacy — convert an already-refreshed opencode-cmd-provider checkout:
  python3 scripts/cccatalog/gen.py <ref-repo>

The generated file carries the embedded Command Code model catalog:
membership rows (id, name, contextLength, efforts, cost + ladder
provenance), the image-input set and the reasoning-capability map.
Membership authority is the npm package's models.md (reference issue
#130); the listing API decides nothing.

Enrichment ladders (simplified port of reference refresh-snapshot.mjs):

  context:  models.md -> cli.mjs contextWindow -> --prev carried-forward
            -> loud failure. (Reference also consults RSC plan pages
            between models.md and cli.mjs; this port skips that rung.)
  cost:     models.md -> --prev carried-forward (id present in both,
            flagged "carried-forward") -> nil + "pending" for new ids.
            The reference's models-page/detail/RSC rungs are not ported.
  modalities: cli.mjs inputModalities -> --prev image set ->
            text-only. (The models-page Caps Vision rung is not ported.)
  reasoning: prev flag OR non-empty 1.86.3 efforts (any-true-wins);
            models with no evidence stay absent (= pending).

Carry-forward only ever fills fields the *same model id* already
shipped; provenance is stamped "carried-forward" so a reviewer can see
exactly which cells the live sources did not resolve. Nothing is
invented: an unresolved new-model field ships absent, not guessed.
"""

import argparse
import json
import re
import sys
from pathlib import Path

# --------------------------------------------------------------------------
# models.md parsing — port of reference scripts/parse-facts.mjs
# (parseCatalogMarkdown). Same contract: missing cells ("—") parse to None
# and engage the ladders; unknown tokens fail loudly (shape change, never a
# silent default).
# --------------------------------------------------------------------------

CONTEXT_TOKEN_RE = re.compile(r"^(\d+)(?:\.(\d+))?([KM])$")
PRICE_CELL_RE = re.compile(
    r"^\$([0-9.]+)/\$([0-9.]+) · cache \$([0-9.]+)(?: \(write \$([0-9.]+)\))?$"
)
MISSING_CELL = {"—", "-", ""}
# "off" is a thinking-ladder level (do-not-request-effort), never an
# advertised reasoning effort (reference ADR-0019) — normalized out.
EFFORTS_NON_VOCABULARY = {"off"}


def parse_context_cell(cell):
    t = cell.strip()
    if t in MISSING_CELL:
        return None
    m = CONTEXT_TOKEN_RE.match(t)
    if not m:
        raise ValueError(
            f'could not parse context cell "{t}": unknown token '
            "(pinned decimal table K×1000, M×1000000)"
        )
    value = round(
        (int(m[1]) + (float("0." + m[2]) if m[2] else 0.0))
        * (1000 if m[3] == "K" else 1000000)
    )
    if value <= 0:
        raise ValueError(f'could not parse context cell "{t}": non-positive value')
    return value


def parse_price_cell(cell):
    t = cell.strip()
    if t in MISSING_CELL:
        return None
    m = PRICE_CELL_RE.match(t)
    if not m:
        raise ValueError(
            f'could not parse price cell "{t}": unparseable '
            '(missing cells must use "—")'
        )
    return {
        "input": float(m[1]),
        "output": float(m[2]),
        "cacheRead": float(m[3]),
        "cacheWrite": float(m[4]) if m[4] is not None else 0.0,
    }


def parse_efforts_cell(cell):
    t = cell.strip()
    if t in MISSING_CELL:
        return None
    levels = [x.strip() for x in t.split(",") if x.strip() not in EFFORTS_NON_VOCABULARY]
    return levels or None


def is_separator_row(t):
    return re.match(r"^\|\s*:?-+:?\s*\|", t) is not None


def parse_catalog_markdown(md):
    rows = []
    lines = md.split("\n")
    for i, line in enumerate(lines):
        t = line.strip()
        if not t.startswith("| "):
            continue
        if is_separator_row(t):
            continue
        if not t.startswith("| `"):
            # Header rows are followed by the separator row.
            if i + 1 < len(lines) and is_separator_row(lines[i + 1].strip()):
                continue
            raise ValueError(f"could not parse row: {t[:120]}")
        cells = [c.strip() for c in t.split("|")[1:-1]]
        if len(cells) < 6:
            raise ValueError(f"could not parse row: {t[:120]}")
        mid = cells[0].strip("`")
        if not mid:
            raise ValueError(f"could not parse row: {t[:120]}")
        if not cells[1]:
            raise ValueError(f"could not parse row for {mid}: empty name cell")
        rows.append(
            {
                "id": mid,
                "name": cells[1],
                "contextLength": parse_context_cell(cells[2]),
                "efforts": parse_efforts_cell(cells[3]),
                "cost": parse_price_cell(cells[4]),
            }
        )
    return rows


# --------------------------------------------------------------------------
# cli.mjs bundle scanning — port of reference scripts/parse-modalities.mjs
# (parseInputModalities). Validated byte-identical against the acorn-based
# reference on command-code@1.86.3 (104 modelIds / 78 image / 100
# contextWindows). The bundle is scanned with a string/comment/regex-aware
# mask; object literals enclosing each `inputModalities:` property are
# recovered by brace matching, and the same id+descriptor filter applies.
# --------------------------------------------------------------------------

UPSTREAM_MODALITIES = {"text", "image", "file"}
RUNTIME_MODALITIES = {"text", "image"}

# Chars after which a "/" may open a regex literal rather than divide.
_REGEX_PREV = set("(=,:[!&|?{};+-*~^<>")


def mask_js_source(src):
    """bytearray marking positions inside strings/templates/comments/regex."""
    n = len(src)
    mask = bytearray(n)
    i = 0
    prev = ""
    while i < n:
        c = src[i]
        if c in '"\'':
            j = i + 1
            while j < n and src[j] != c:
                j += 2 if src[j] == "\\" else 1
            for k in range(i, min(j + 1, n)):
                mask[k] = 1
            i = j + 1
            prev = '"'
        elif c == "`":
            j = i + 1
            while j < n:
                if src[j] == "\\":
                    j += 2
                    continue
                if src[j] == "`":
                    break
                if src[j] == "$" and j + 1 < n and src[j + 1] == "{":
                    # ${...} is real code — leave it unmasked, keep scanning.
                    depth = 1
                    j += 2
                    while j < n and depth:
                        if src[j] == "{":
                            depth += 1
                        elif src[j] == "}":
                            depth -= 1
                        j += 1
                    continue
                j += 1
            for k in range(i, min(j + 1, n)):
                mask[k] = 1
            i = j + 1
            prev = "`"
        elif c == "/" and i + 1 < n and src[i + 1] == "/":
            j = src.find("\n", i)
            j = n if j < 0 else j
            for k in range(i, j):
                mask[k] = 1
            i = j
        elif c == "/" and i + 1 < n and src[i + 1] == "*":
            j = src.find("*/", i + 2)
            j = n - 2 if j < 0 else j
            for k in range(i, j + 2):
                mask[k] = 1
            i = j + 2
        elif c == "/" and (prev == "" or prev in _REGEX_PREV or prev == '"'):
            # probable regex literal /.../flags — mask it
            j = i + 1
            ok = False
            while j < n:
                if src[j] == "\\":
                    j += 2
                    continue
                if src[j] == "[":
                    j += 1
                    while j < n and src[j] != "]":
                        j += 2 if src[j] == "\\" else 1
                    j += 1
                    continue
                if src[j] == "/":
                    ok = True
                    j += 1
                    break
                if src[j] == "\n":
                    break
                j += 1
            if ok:
                while j < n and src[j].isalpha():
                    j += 1
                for k in range(i, j):
                    mask[k] = 1
                i = j
                prev = "/"
            else:
                prev = c
                i += 1
        else:
            if not c.isspace():
                prev = c
            i += 1
    return mask


def enclosing_object(src, mask, pos):
    n = len(src)
    depth = 0
    start = -1
    for j in range(pos, -1, -1):
        if mask[j]:
            continue
        if src[j] == "}":
            depth += 1
        elif src[j] == "{":
            depth -= 1
            if depth < 0:
                start = j
                break
    if start < 0:
        return None
    depth = 0
    for j in range(start, n):
        if mask[j]:
            continue
        if src[j] == "{":
            depth += 1
        elif src[j] == "}":
            depth -= 1
            if depth == 0:
                return (start, j + 1)
    return None


def top_props(src, mask, start, end):
    """Depth-1 `key: value` pairs of the object literal src[start:end]."""
    props = {}
    j = start + 1
    while j < end - 1:
        while j < end - 1 and (mask[j] or src[j] in " \n,"):
            j += 1
        if j >= end - 1:
            break
        m = re.match(r'([A-Za-z_$][\w$]*|"(?:[^"\\]|\\.)*")\s*:', src[j:])
        if not m:
            j += 1
            continue
        key = m.group(1).strip('"')
        vstart = j + m.end()
        depth = 0
        v = vstart
        while v < end:
            if not mask[v]:
                if src[v] in "{[(":
                    depth += 1
                elif src[v] in "}])":
                    if depth == 0:
                        break
                    depth -= 1
                elif src[v] == "," and depth == 0:
                    break
            v += 1
        props[key] = src[vstart:v].strip()
        j = v
    return props


def collect_js_consts(src):
    """Scope-blind `name = "literal"|number` map (reference: same rule)."""
    consts = {}
    for m in re.finditer(
        r"(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*=\s*"
        r'("(?:[^"\\]|\\.)*"|\'(?:[^\'\\]|\\.)*\'|\d[\d.eE+-]*)',
        src,
    ):
        v = m.group(2)
        try:
            consts[m.group(1)] = json.loads(v) if v[0] in "\"'" else float(v)
        except Exception:
            pass
    return consts


def parse_input_modalities(src):
    """Port of reference parseInputModalities — same loud-failure contract."""
    mask = mask_js_source(src)
    consts = collect_js_consts(src)

    def resolve_str(node):
        node = node.strip()
        if node and node[0] in "\"'":
            try:
                return json.loads(node) if node[0] == '"' else node[1:-1]
            except Exception:
                return None
        v = consts.get(node)
        return v if isinstance(v, str) else None

    def resolve_num(node):
        node = node.strip()
        if re.match(r"^-?\d[\d.eE+-]*$", node):
            return float(node)
        v = consts.get(node)
        if isinstance(v, str):
            try:
                return float(v)
            except ValueError:
                return None
        return v if isinstance(v, float) else None

    by_id = {}
    context_windows = {}
    seen = set()
    for m in re.finditer(r"inputModalities\s*:", src):
        if mask[m.start()]:
            continue
        obj = enclosing_object(src, mask, m.start())
        if not obj or obj in seen:
            continue
        seen.add(obj)
        props = top_props(src, mask, *obj)
        if "id" not in props or "inputModalities" not in props:
            continue
        # Catalog entries carry descriptive/context metadata; nested runtime
        # payloads reusing the two property names are excluded (reference rule).
        if not any(k in props for k in ("name", "label", "contextWindow")):
            continue
        mid = resolve_str(props["id"])
        if not mid:
            continue
        arr = props["inputModalities"].strip()
        if not arr.startswith("["):
            continue  # runtime binding, not a catalog literal
        try:
            vals = json.loads(arr.replace("'", '"'))
        except Exception:
            raise ValueError(f"inputModalities for {mid} must be an array of strings")
        if not all(isinstance(x, str) for x in vals):
            raise ValueError(f"inputModalities for {mid} must be an array of strings")
        if len(set(vals)) != len(vals):
            raise ValueError(f"inputModalities for {mid} contains duplicates")
        bad = set(vals) - UPSTREAM_MODALITIES
        if bad:
            raise ValueError(
                f"inputModalities for {mid} contains unsupported value {sorted(bad)[0]}"
            )
        mods = [x for x in vals if x in RUNTIME_MODALITIES]
        if mid in by_id and by_id[mid] != mods:
            raise ValueError(f"conflicting inputModalities entries for {mid}")
        by_id[mid] = mods
        if "contextWindow" in props:
            v = resolve_num(props["contextWindow"])
            if v is not None:
                iv = int(v)
                if mid in context_windows and context_windows[mid] != iv:
                    raise ValueError(f"conflicting contextWindow entries for {mid}")
                context_windows[mid] = iv
    if not by_id:
        raise ValueError("no inputModalities model entries found in the command-code bundle")
    modalities = {k: v for k, v in sorted(by_id.items()) if "image" in v}
    return {"modelIds": set(by_id), "modalities": modalities,
            "contextWindows": context_windows}


# --------------------------------------------------------------------------
# Previous generated Go catalog — carry-forward source (ladder last rung).
# --------------------------------------------------------------------------

GO_ROW_RE = re.compile(
    r'\{id: "((?:[^"\\]|\\.)*)", name: "((?:[^"\\]|\\.)*)", contextLength: (\d+), '
    r'contextSource: "([^"]+)", efforts: (\[[^\]]*\]|nil), '
    r'cost: (nil|&ccCost\{[^}]*\}), costSource: "([^"]+)"\}'
)
GO_COST_RE = re.compile(
    r"input: ([\d.eE+-]+), output: ([\d.eE+-]+), cacheRead: ([\d.eE+-]+), "
    r"cacheWrite: ([\d.eE+-]+)"
)
GO_ENTRY_RE = re.compile(r'"((?:[^"\\]|\\.)*)":\s+(true|false),')


def _go_block(src, varname):
    i = src.find(varname)
    if i < 0:
        return ""
    s = src.find("{", i)
    depth = 0
    for j in range(s, len(src)):
        if src[j] == "{":
            depth += 1
        elif src[j] == "}":
            depth -= 1
            if depth == 0:
                return src[s : j + 1]
    return ""


def parse_prev_catalog(path):
    """Parse a generated commandcode_catalog.go back into ladder data."""
    src = Path(path).read_text()
    rows = {}
    for m in GO_ROW_RE.finditer(src):
        cost = None
        if m.group(6) != "nil":
            cm = GO_COST_RE.search(m.group(6))
            if cm:
                cost = {
                    "input": float(cm[1]),
                    "output": float(cm[2]),
                    "cacheRead": float(cm[3]),
                    "cacheWrite": float(cm[4]),
                }
        rows[json.loads('"' + m.group(1) + '"')] = {
            "contextLength": int(m[3]),
            "contextSource": m[4],
            "efforts": json.loads(m[5]) if m[5] != "nil" else None,
            "cost": cost,
            "costSource": m[7],
        }
    image = {
        json.loads('"' + k + '"')
        for k, v in GO_ENTRY_RE.findall(_go_block(src, "ccImageModels"))
        if v == "true"
    }
    reasoning = {
        json.loads('"' + k + '"'): v == "true"
        for k, v in GO_ENTRY_RE.findall(_go_block(src, "ccReasoningCapability"))
    }
    ver = re.search(r'commandCodeCatalogVersion = "([^"]+)"', src)
    return {
        "rows": rows,
        "image": image,
        "reasoning": reasoning,
        "version": ver[1] if ver else "?",
    }


# --------------------------------------------------------------------------
# Ladder resolution + Go emission
# --------------------------------------------------------------------------


def resolve_ladders(rows, cli, prev):
    """Fill ship-bar gaps through the simplified ladders (see module doc)."""
    cli_ids = cli["modelIds"] if cli else set()
    cli_ctx = cli["contextWindows"] if cli else {}
    cli_img = cli["modalities"] if cli else {}
    prev_rows = prev["rows"] if prev else {}
    prev_ver = prev["version"] if prev else "?"

    notes = []
    for r in rows:
        if r["contextLength"] is not None:
            r["contextSource"] = "models.md"
        else:
            v = cli_ctx.get(r["id"])
            if isinstance(v, int) and v > 0:
                r["contextLength"] = v
                r["contextSource"] = "cli"
            else:
                p = prev_rows.get(r["id"])
                if p and p["contextLength"] > 0:
                    r["contextLength"] = p["contextLength"]
                    r["contextSource"] = "carried-forward"
                    notes.append(
                        f"context {r['id']}: {p['contextLength']} "
                        f"(carried forward from catalog {prev_ver})"
                    )
                else:
                    raise SystemExit(
                        f"row {r['id']} has no context length after the ladder "
                        "(models.md, cli contextWindow, carried-forward) — "
                        "unshippable row"
                    )
        if r["cost"] is not None:
            r["costSource"] = "models.md"
        else:
            p = prev_rows.get(r["id"])
            if p and p["cost"]:
                r["cost"] = p["cost"]
                r["costSource"] = "carried-forward"
                notes.append(
                    f"cost {r['id']}: carried forward from catalog {prev_ver} "
                    "(flagged — verify against the models page)"
                )
            else:
                r["cost"] = None
                r["costSource"] = "pending"
                notes.append(
                    f"cost {r['id']}: PENDING — models.md has no price cell and "
                    "no prior catalog entry; ships nil cost"
                )

    image = {mid for mid in cli_img if mid in {r["id"] for r in rows}}
    if cli is not None:
        omitted = [r["id"] for r in rows if r["id"] not in cli_ids]
        for mid in omitted:
            p = prev["image"] if prev else set()
            if mid in p:
                image.add(mid)
                notes.append(
                    f"modalities {mid}: carried forward image flag (cli.mjs "
                    f"omits the id; catalog {prev_ver})"
                )
            else:
                notes.append(
                    f"modalities {mid}: pending — cli.mjs omits the id; "
                    "text-only fallback"
                )
    else:
        notes.append("modalities: cli.mjs unavailable — all rows text-only")

    reasoning = {}
    prev_reasoning = prev["reasoning"] if prev else {}
    for r in rows:
        if r["efforts"] or r["id"] in prev_reasoning:
            reasoning[r["id"]] = bool(r["efforts"]) or prev_reasoning.get(r["id"], False)
    return image, reasoning, notes


def go_num(v):
    return str(int(v)) if float(v) == int(v) else repr(v)


def fmt_list(xs):
    return "{" + ", ".join(json.dumps(x) for x in xs) + "}"


def render(version, rows, image, reasoning, notes, source_desc):
    out = []
    out.append("// Code generated by scripts/cccatalog/gen.py.")
    out.append(f"// Source: {source_desc}.")
    out.append("// DO NOT EDIT — regenerate: scripts/cccatalog/refresh.sh [version]")
    out.append("package providers")
    out.append("")
    out.append("// commandCodeCatalogVersion is the command-code package build the")
    out.append("// embedded catalog was generated from (npm dist-tags.latest at")
    out.append("// generation time; upstream catalog/facts.ts FACTS_PACKAGE_VERSION).")
    out.append(f'const commandCodeCatalogVersion = "{version}"')
    out.append("")
    out.append("// ccCompatVersion is the x-command-code-version the legacy")
    out.append("// /alpha/generate transport reports — the command-code CLI")
    out.append("// version this catalog + wire format is compatible with.")
    out.append(f"// Provenance: mirrors FACTS_PACKAGE_VERSION of the package the")
    out.append(f"// catalog was generated from ({version}); the CLI-identical value")
    out.append("// is intentional and vendor-approved. Bump when regenerating")
    out.append("// the catalog from a newer command-code build.")
    out.append("const ccCompatVersion = commandCodeCatalogVersion")
    out.append("")
    out.append("type ccCost struct{ input, output, cacheRead, cacheWrite float64 }")
    out.append("")
    out.append("type ccCatalogEntry struct {")
    out.append("\tid            string")
    out.append("\tname          string")
    out.append("\tcontextLength int64 // 0 = unknown")
    out.append("\tcontextSource string")
    out.append("\tefforts       []string // nil = no advertised effort levels")
    out.append("\tcost          *ccCost")
    out.append("\tcostSource    string")
    out.append("}")
    out.append("")
    out.append("var commandCodeCatalog = []ccCatalogEntry{")
    for r in rows:
        ctx = str(r["contextLength"])
        eff = "nil" if not r["efforts"] else "[]string" + fmt_list(r["efforts"])
        if r["cost"] is None:
            cost = "nil"
        else:
            c = r["cost"]
            cost = (
                "&ccCost{"
                f"input: {go_num(c['input'])}, output: {go_num(c['output'])}, "
                f"cacheRead: {go_num(c['cacheRead'])}, cacheWrite: {go_num(c['cacheWrite'])}"
                "}"
            )
        out.append(
            f'\t{{id: {json.dumps(r["id"])}, name: {json.dumps(r["name"])}, '
            f'contextLength: {ctx}, contextSource: {json.dumps(r["contextSource"])}, '
            f'efforts: {eff}, cost: {cost}, costSource: {json.dumps(r["costSource"])}}},'
        )
    out.append("}")
    out.append("")
    out.append("// ccImageModels: model IDs advertising image input")
    out.append("// (cli.mjs inputModalities, enriched; absent = text-only).")
    out.append("var ccImageModels = map[string]bool{")
    for mid in sorted(image):
        out.append(f"\t{json.dumps(mid)}: true,")
    out.append("}")
    out.append("")
    out.append("// ccReasoningCapability: upstream's per-model reasoning flag")
    out.append(f"// (prev catalog OR command-code@{version} efforts evidence,")
    out.append("// any-true-wins; absent = no evidence = pending).")
    out.append("var ccReasoningCapability = map[string]bool{")
    for mid in sorted(reasoning):
        out.append(f'\t{json.dumps(mid)}: {str(reasoning[mid]).lower()},')
    out.append("}")
    out.append("")
    return "\n".join(out), notes


# --------------------------------------------------------------------------
# Legacy mode: convert a refreshed opencode-cmd-provider checkout.
# --------------------------------------------------------------------------

TS_ROW_RE = re.compile(
    r'\{ id: "([^"]+)", name: "((?:[^"\\]|\\.)*)", contextLength: (\d+|null), '
    r'contextSource: "([^"]+)", efforts: (\[[^\]]*\]|null), '
    r'cost: (\{[^}]*\}|null), costSource: "([^"]+)" \}'
)
TS_COST_RE = re.compile(
    r"input: ([\d.]+), output: ([\d.]+), cacheRead: ([\d.]+), cacheWrite: ([\d.]+)"
)
TS_ENTRY_RE = re.compile(r'"([^"]+)":\s*(\[[^\]]*\]|true|false)')


def _ts_block(src, name):
    i = src.find(f"export const {name}")
    if i < 0:
        raise SystemExit(f"{name} not found")
    s = src.find("{", i)
    depth = 0
    for j in range(s, len(src)):
        if src[j] == "{":
            depth += 1
        elif src[j] == "}":
            depth -= 1
            if depth == 0:
                return src[s : j + 1]
    raise SystemExit(f"{name}: unbalanced braces")


def _ts_map(text):
    return {
        k: (json.loads(v) if v.startswith("[") else v == "true")
        for k, v in TS_ENTRY_RE.findall(text)
    }


def gen_from_ref_repo(ref):
    snap_src = (ref / "src/catalog/snapshot.ts").read_text()
    facts_src = (ref / "src/catalog/facts.ts").read_text()
    class_src = (ref / "src/catalog/classification.ts").read_text()

    rows = []
    for m in TS_ROW_RE.finditer(snap_src):
        cost = None
        if m[6] != "null":
            cm = TS_COST_RE.search(m[6])
            if not cm:
                raise SystemExit(f"unparseable cost for {m[1]}: {m[6]}")
            cost = {
                "input": float(cm[1]),
                "output": float(cm[2]),
                "cacheRead": float(cm[3]),
                "cacheWrite": float(cm[4]),
            }
        rows.append(
            {
                "id": m[1],
                "name": json.loads('"' + m[2] + '"'),
                "contextLength": int(m[3]) if m[3] != "null" else None,
                "contextSource": m[4],
                "efforts": json.loads(m[5]) if m[5] != "null" else None,
                "cost": cost,
                "costSource": m[7],
            }
        )
    version = re.search(r'FACTS_PACKAGE_VERSION = "([^"]+)"', facts_src).group(1)
    modalities = _ts_map(_ts_block(facts_src, "MODEL_INPUT_MODALITIES"))
    reasoning = _ts_map(_ts_block(class_src, "MODEL_REASONING_CAPABILITY"))
    image = {mid for mid, mods in modalities.items() if "image" in mods}
    return version, rows, image, reasoning


def main():
    ap = argparse.ArgumentParser(description=__doc__.split("\n")[0])
    ap.add_argument("ref_repo", nargs="?", help="legacy mode: reference checkout")
    ap.add_argument("--from-files", metavar="DIR",
                    help="dir containing models.md + cli.mjs of command-code@--version")
    ap.add_argument("--version", help="command-code package version (required with --from-files)")
    ap.add_argument("--prev", metavar="GO",
                    help="previous generated catalog for carry-forward ladders")
    args = ap.parse_args()

    if args.from_files:
        if not args.version:
            raise SystemExit("--version is required with --from-files")
        d = Path(args.from_files)
        md = (d / "models.md").read_text()
        try:
            rows = parse_catalog_markdown(md)
        except ValueError as e:
            raise SystemExit(f"could not parse {d/'models.md'}: {e}")
        if not rows:
            raise SystemExit("models.md contains no model rows")
        ids = [r["id"] for r in rows]
        if len(ids) != len(set(ids)):
            raise SystemExit("models.md contains duplicate model ids")

        cli_path = d / "cli.mjs"
        cli = None
        if cli_path.exists():
            try:
                cli = parse_input_modalities(cli_path.read_text())
            except ValueError as e:
                raise SystemExit(f"could not parse {cli_path}: {e}")
        else:
            print("gen.py: note — cli.mjs absent; all rows text-only", file=sys.stderr)

        prev = parse_prev_catalog(args.prev) if args.prev else {"rows": {}, "image": set(), "reasoning": {}, "version": "?"}
        image, reasoning, notes = resolve_ladders(rows, cli, prev)
        text, notes = render(
            args.version, rows, image, reasoning, notes,
            f"command-code@{args.version} npm package (models.md + cli.mjs)"
            + (f"; carry-forward base catalog {prev['version']}" if prev["version"] != "?" else ""),
        )
        for note in notes:
            print(f"gen.py: {note}", file=sys.stderr)
        sys.stdout.write(text)
        return

    if not args.ref_repo:
        ap.print_help()
        raise SystemExit(1)
    version, rows, image, reasoning = gen_from_ref_repo(Path(args.ref_repo))
    # Preserve reference provenance strings; rows carry their own sources.
    text, _ = render(
        version, rows, image, reasoning, [],
        f"opencode-cmd-provider src/catalog/{{snapshot,facts,classification}}.ts ({version})",
    )
    sys.stdout.write(text)


if __name__ == "__main__":
    main()

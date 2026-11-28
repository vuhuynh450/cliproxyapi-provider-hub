#!/usr/bin/env bash
# validate_registry.sh — validate registry.json against the CLIProxyAPI
# third-party plugin store contract (schema_version 1, github-release install).
#
# Usage: scripts/validate_registry.sh [registry.json]
#
# Checks:
#   - JSON parses; schema_version present (1 or 2)
#   - every plugin has non-empty id/name/description/author; repository is
#     https://github.com/<owner>/<repo> for github-release (or direct install
#     with https/http artifacts and sha256 for schema 2)
#   - no localhost/private-IP/documentation-only hosts, credentials or
#     sensitive query params in any URL
#   - plugin ids are unique
set -euo pipefail

FILE="${1:-$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)/registry.json}"

python3 - "$FILE" <<'PY'
import ipaddress, json, re, sys, urllib.parse

path = sys.argv[1]
try:
    reg = json.load(open(path, encoding="utf-8"))
except Exception as exc:
    print(f"FAIL: cannot parse {path}: {exc}")
    sys.exit(1)

errors = []
schema = reg.get("schema_version")
if schema not in (1, 2):
    errors.append(f"schema_version must be 1 or 2, got {schema!r}")

plugins = reg.get("plugins")
if not isinstance(plugins, list) or not plugins:
    errors.append("plugins must be a non-empty array")

PRIVATE_V4 = [ipaddress.ip_network(n) for n in
              ("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16",
               "127.0.0.0/8", "169.254.0.0/16", "0.0.0.0/8")]
GITHUB_RE = re.compile(r"^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+$")
SENSITIVE_Q = re.compile(r"(?i)(token|key|secret|password|sig|auth)=")

def check_url(value, what):
    try:
        u = urllib.parse.urlsplit(value)
    except Exception:
        errors.append(f"{what}: invalid URL {value!r}")
        return
    if u.scheme not in ("https", "http"):
        errors.append(f"{what}: scheme must be http(s): {value!r}")
    if u.username or u.password:
        errors.append(f"{what}: URL must not contain credentials")
    if SENSITIVE_Q.search(u.query):
        errors.append(f"{what}: URL must not contain sensitive query parameters")
    host = (u.hostname or "").lower()
    if not host:
        errors.append(f"{what}: missing host")
        return
    if host in ("localhost",) or host.endswith(".local"):
        errors.append(f"{what}: local host not allowed: {host}")
    try:
        ip = ipaddress.ip_address(host)
        if ip.is_private or ip.is_loopback or ip.is_link_local or ip.is_unspecified:
            errors.append(f"{what}: private/local IP not allowed: {host}")
    except ValueError:
        pass
    if host == "example.com" or host.endswith(".example.com"):
        errors.append(f"{what}: placeholder host not allowed: {host}")

seen = set()
for i, p in enumerate(plugins if isinstance(plugins, list) else []):
    label = f"plugins[{i}]"
    for field in ("id", "name", "description", "author"):
        if not isinstance(p.get(field), str) or not p.get(field).strip():
            errors.append(f"{label}: missing required field {field}")
    pid = (p.get("id") or "").strip()
    if pid:
        if not re.match(r"^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$", pid):
            errors.append(f"{label}: invalid plugin id {pid!r}")
        if pid in seen:
            errors.append(f"{label}: duplicate plugin id {pid!r}")
        seen.add(pid)
    if "version" in p and p["version"] is not None:
        v = str(p["version"])
        if not re.match(r"^[0-9][0-9A-Za-z.+-]*$", v):
            errors.append(f"{label}: invalid version {v!r}")

    install = p.get("install") or {}
    itype = str(install.get("type") or "github-release").lower()
    if itype == "github-release":
        repo = (p.get("repository") or "").strip()
        if not GITHUB_RE.match(repo):
            errors.append(f"{label}: repository must be https://github.com/<owner>/<repo>")
        if "version" in p and p["version"]:
            # The release tag is the source of truth; a stale display version
            # would make the store list a version that does not exist.
            errors.append(f"{label}: github-release registry must not hardcode version")
    elif itype == "direct":
        if schema != 2:
            errors.append(f"{label}: direct install requires schema_version 2")
        artifacts = install.get("artifacts") or []
        if not artifacts:
            errors.append(f"{label}: direct install requires artifacts")
        for j, a in enumerate(artifacts):
            alabel = f"{label}.artifacts[{j}]"
            for field in ("goos", "goarch", "url", "sha256"):
                if not str(a.get(field) or "").strip():
                    errors.append(f"{alabel}: missing {field}")
            check_url(str(a.get("url") or ""), f"{alabel}.url")
            sha = str(a.get("sha256") or "")
            if sha and not re.match(r"^[0-9a-f]{64}$", sha.lower()):
                errors.append(f"{alabel}: sha256 must be 64 hex chars")
    else:
        errors.append(f"{label}: unsupported install type {itype!r}")

    for field in ("logo", "homepage"):
        value = p.get(field)
        if value:
            check_url(str(value), f"{label}.{field}")

if errors:
    print("FAIL: registry validation failed")
    for e in errors:
        print(" - " + e)
    sys.exit(1)

print(f"PASS: {path} ({len(plugins)} plugin(s), schema_version {schema})")
PY

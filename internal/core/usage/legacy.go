package usage

import "strings"

// virtualIDPrefix namespaces virtual model aliases in stored rows. It
// mirrors config.SmartModelPrefix ("smart/") without importing config so
// this package stays a pure storage/query layer.
const virtualIDPrefix = "smart/"

// aliasSet folds Filter.VirtualAliases (bare alias names, e.g.
// "coding-auto") into a lookup map. Empty/whitespace entries are
// dropped; nil input yields nil so lookups stay cheap.
func aliasSet(aliases []string) map[string]struct{} {
	if len(aliases) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(aliases))
	for _, a := range aliases {
		if a = strings.TrimSpace(a); a != "" {
			out[a] = struct{}{}
		}
	}
	return out
}

// normalizeVirtualID maps a stored virtual_model_id onto its canonical
// "smart/<alias>" identity. Write-path history has two recorded shapes:
//
//   - "smart/<alias>" — the canonical public id; returned unchanged even
//     when the alias is unknown (a canonical-shaped id can never be an
//     instance-qualified model).
//   - "<segment>/smart/<alias>" — the legacy per-instance id; merged only
//     when <alias> matches a configured alias exactly. Alias validation
//     forbids "/", so a real upstream id like "dept/smart/unknown" can
//     never collide and stays untouched.
//
// Anything else (no "smart/" remainder, multi-segment prefixes) is not a
// virtual id the write path could have produced and is returned as-is.
func normalizeVirtualID(id string, aliases map[string]struct{}) string {
	if rest, ok := strings.CutPrefix(id, virtualIDPrefix); ok && rest != "" {
		return id
	}
	slash := strings.IndexByte(id, '/')
	if slash < 0 || slash == len(id)-1 {
		return id
	}
	rest := id[slash+1:]
	alias, ok := strings.CutPrefix(rest, virtualIDPrefix)
	if !ok || alias == "" {
		return id
	}
	if _, known := aliases[alias]; known {
		return virtualIDPrefix + alias
	}
	return id
}

// canonicalVirtualAlias reports whether id is the canonical id of a
// configured alias and returns that alias.
func canonicalVirtualAlias(id string, aliases map[string]struct{}) (string, bool) {
	alias, ok := strings.CutPrefix(id, virtualIDPrefix)
	if !ok || alias == "" || strings.Contains(alias, "/") {
		return "", false
	}
	_, known := aliases[alias]
	return alias, known
}

// virtualClause builds the WHERE fragment matching the virtual-model
// dimension on column col ("a.virtual_model_id"/"r.virtual_model_id") and
// name column nameCol. For a filter value naming a configured alias —
// canonical "smart/<alias>" or a legacy "<inst>/smart/<alias>" form — it
// widens to match BOTH recorded shapes of that alias:
//
//	col = 'smart/<alias>'                                canonical rows
//	substr(col, instr(col,'/')+1) = 'smart/<alias>'      legacy rows:
//	strips the first path segment and compares the "smart/<alias>"
//	remainder. Multi-segment prefixes can't satisfy it (instr finds the
//	first '/'), keeping real upstream ids like "dept/smart/unknown" out —
//	and even one such id only matches when the alias itself is known.
//
// An unrecognized value keeps the original exact-match behavior on id or
// display name.
func (sf *sqlFilter) addVirtualClause(col, nameCol, input string, aliases map[string]struct{}) {
	if alias, known := canonicalVirtualAlias(normalizeVirtualID(input, aliases), aliases); known {
		canon := virtualIDPrefix + alias
		sf.add("("+col+" = ? OR substr("+col+", instr("+col+",'/')+1) = ? OR "+nameCol+" = ?)",
			canon, canon, input)
		return
	}
	sf.add("("+col+" = ? OR "+nameCol+" = ?)", input, input)
}

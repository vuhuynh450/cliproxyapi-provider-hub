// Command Code tool-schema normalization — a semantic port of the
// reference json-schema.ts `toJsonSchema`: arbitrary/legacy schema shapes
// (`kind`/`variants`/`wrapped`/`optional`/`nullable`/…) are normalized into
// clean JSON Schema; unrecognized shapes become {}.
package providers

var ccJSONSchemaTypes = map[string]bool{
	"array": true, "boolean": true, "integer": true, "null": true,
	"number": true, "object": true, "string": true,
}

var ccLegacyKinds = map[string]bool{
	"any": true, "array": true, "boolean": true, "enum": true,
	"integer": true, "intersect": true, "intersection": true,
	"literal": true, "never": true, "null": true, "nullable": true,
	"number": true, "object": true, "optional": true, "string": true,
	"undefined": true, "union": true, "unknown": true,
}

var ccLegacyFields = map[string]bool{
	"element": true, "kind": true, "inner": true, "optional": true,
	"value": true, "values": true, "variants": true, "wrapped": true,
}

var ccSchemaMapFields = map[string]bool{
	"$defs": true, "definitions": true, "dependentSchemas": true,
	"patternProperties": true, "properties": true,
}

var ccSchemaArrayFields = map[string]bool{
	"allOf": true, "anyOf": true, "oneOf": true, "prefixItems": true,
}

var ccSchemaValueFields = map[string]bool{
	"additionalItems": true, "additionalProperties": true, "contains": true,
	"contentSchema": true, "else": true, "if": true, "items": true,
	"not": true, "propertyNames": true, "then": true,
	"unevaluatedItems": true, "unevaluatedProperties": true,
}

var ccSchemaKeywords = map[string]bool{
	"$anchor": true, "$comment": true, "$defs": true, "$dynamicAnchor": true,
	"$dynamicRef": true, "$id": true, "$ref": true, "$schema": true,
	"$vocabulary": true, "additionalItems": true, "additionalProperties": true,
	"allOf": true, "anyOf": true, "const": true, "contains": true,
	"contentEncoding": true, "contentMediaType": true, "contentSchema": true,
	"default": true, "definitions": true, "dependentRequired": true,
	"dependentSchemas": true, "description": true, "else": true,
	"enum": true, "examples": true, "exclusiveMaximum": true,
	"exclusiveMinimum": true, "format": true, "if": true, "items": true,
	"maxContains": true, "maxItems": true, "maxLength": true,
	"maxProperties": true, "maximum": true, "minContains": true,
	"minItems": true, "minLength": true, "minProperties": true,
	"minimum": true, "multipleOf": true, "not": true, "oneOf": true,
	"pattern": true, "patternProperties": true, "prefixItems": true,
	"properties": true, "propertyNames": true, "readOnly": true,
	"required": true, "title": true, "type": true,
	"unevaluatedItems": true, "unevaluatedProperties": true,
	"uniqueItems": true, "writeOnly": true,
}

// ccSchemaMaxDepth bounds the recursion. Input always arrives JSON-decoded
// (a tree, never a graph), so the reference's shared-reference set has no
// counterpart here — a depth bound covers the one real risk.
const ccSchemaMaxDepth = 200

// toCCJSONSchema is the reference toJsonSchema entry point.
func toCCJSONSchema(schema any) any {
	if b, ok := schema.(bool); ok {
		return b
	}
	m, ok := schema.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return ccConvertSchema(m, 0)
}

func ccValidSchemaType(v any) bool {
	if s, ok := v.(string); ok {
		return ccJSONSchemaTypes[s]
	}
	arr, ok := v.([]any)
	if !ok || len(arr) == 0 {
		return false
	}
	for _, item := range arr {
		s, ok := item.(string)
		if !ok || !ccJSONSchemaTypes[s] {
			return false
		}
	}
	return true
}

// ccLegacyKind detects a legacy schema kind: an explicit `kind` field wins;
// a `type` that names a legacy kind counts only when the schema also
// carries legacy fields or the type isn't a valid JSON Schema type.
func ccLegacyKind(schema map[string]any) string {
	if k, ok := schema["kind"].(string); ok {
		k = lowerASCII(k)
		if ccLegacyKinds[k] {
			return k
		}
	}
	t, ok := schema["type"].(string)
	if !ok {
		return ""
	}
	n := lowerASCII(t)
	if !ccLegacyKinds[n] {
		return ""
	}
	if !ccValidSchemaType(t) || ccHasLegacyField(schema) {
		return n
	}
	return ""
}

func ccHasLegacyField(schema map[string]any) bool {
	for k := range schema {
		if ccLegacyFields[k] {
			return true
		}
	}
	return false
}

func lowerASCII(s string) string {
	b := []byte(s)
	for i, c := range b {
		if c >= 'A' && c <= 'Z' {
			b[i] = c + 32
		}
	}
	return string(b)
}

func ccLooksLikeJSONSchema(schema map[string]any) bool {
	if len(schema) == 0 {
		return true
	}
	if t, exists := schema["type"]; exists && !ccValidSchemaType(t) {
		return false
	}
	for k := range schema {
		if ccSchemaKeywords[k] {
			return true
		}
	}
	return false
}

func ccIsOptionalSchema(schema any) bool {
	m, ok := schema.(map[string]any)
	if !ok {
		return false
	}
	if b, ok := m["optional"].(bool); ok && b {
		return true
	}
	kind := ccLegacyKind(m)
	if kind == "optional" {
		return true
	}
	if kind != "union" {
		return false
	}
	variants := ccLegacyVariants(m)
	for _, v := range variants {
		vm, _ := v.(map[string]any)
		if vm == nil {
			vm = map[string]any{}
		}
		if ccLegacyKind(vm) == "undefined" {
			return true
		}
	}
	return false
}

// ccSchemaValue converts one nested schema position.
func ccSchemaValue(v any, depth int) any {
	if b, ok := v.(bool); ok {
		return b
	}
	m, ok := v.(map[string]any)
	if !ok {
		return map[string]any{}
	}
	return ccConvertSchema(m, depth)
}

func ccSchemaMap(v any, depth int) map[string]any {
	out := map[string]any{}
	m, ok := v.(map[string]any)
	if !ok {
		return out
	}
	for k, item := range m {
		out[k] = ccSchemaValue(item, depth)
	}
	return out
}

func ccSchemaArray(v any, depth int) []any {
	arr, ok := v.([]any)
	if !ok {
		return []any{}
	}
	out := make([]any, 0, len(arr))
	for _, item := range arr {
		out = append(out, ccSchemaValue(item, depth))
	}
	return out
}

func ccStringArray(v any) ([]string, bool) {
	arr, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		s, ok := item.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}

// ccCopySchemaObject copies a schema object, converting nested schema
// positions, optionally dropping legacy fields and forcing `type`.
func ccCopySchemaObject(source map[string]any, depth int, legacy bool, forcedType string) map[string]any {
	out := map[string]any{}
	for k, v := range source {
		if legacy && ccLegacyFields[k] {
			continue
		}
		if k == "nullable" || (forcedType != "" && k == "type") {
			continue
		}
		switch {
		case k == "required":
			if req, ok := ccStringArray(v); ok {
				out["required"] = req
			}
		case ccSchemaMapFields[k]:
			out[k] = ccSchemaMap(v, depth)
		case ccSchemaArrayFields[k]:
			out[k] = ccSchemaArray(v, depth)
		case ccSchemaValueFields[k]:
			if _, isArr := v.([]any); isArr && k == "items" {
				out[k] = ccSchemaArray(v, depth)
			} else {
				out[k] = ccSchemaValue(v, depth)
			}
		default:
			out[k] = v
		}
	}
	if forcedType != "" {
		out["type"] = forcedType
	}
	if b, ok := source["nullable"].(bool); ok && b {
		return ccMakeNullable(out)
	}
	return out
}

func ccMakeNullable(schema map[string]any) map[string]any {
	switch t := schema["type"].(type) {
	case string:
		if t == "null" {
			return schema
		}
		out := cloneMap(schema)
		out["type"] = []any{t, "null"}
		return out
	case []any:
		for _, item := range t {
			if item == "null" {
				return schema
			}
		}
		out := cloneMap(schema)
		out["type"] = append(append([]any{}, t...), "null")
		return out
	}
	if arr, ok := schema["anyOf"].([]any); ok {
		out := cloneMap(schema)
		out["anyOf"] = append(append([]any{}, arr...), map[string]any{"type": "null"})
		return out
	}
	return map[string]any{"anyOf": []any{schema, map[string]any{"type": "null"}}}
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func ccLegacyVariants(schema map[string]any) []any {
	if arr, ok := schema["variants"].([]any); ok {
		return arr
	}
	if arr, ok := schema["anyOf"].([]any); ok {
		return arr
	}
	return nil
}

func ccSchemaIsValue(v any) bool {
	switch v.(type) {
	case bool, map[string]any:
		return true
	}
	return false
}

func ccConvertLegacySchema(source map[string]any, kind string, depth int) any {
	switch kind {
	case "optional":
		return ccSchemaValue(firstOf(source["wrapped"], source["inner"]), depth)
	case "nullable":
		wrapped := ccSchemaValue(firstOf(source["wrapped"], source["inner"]), depth)
		if b, ok := wrapped.(bool); ok {
			return b
		}
		return ccMakeNullable(wrapped.(map[string]any))
	case "undefined", "never", "any", "unknown":
		return map[string]any{}
	case "union", "intersect", "intersection":
		var variants []any
		for _, v := range ccLegacyVariants(source) {
			cv := ccSchemaValue(v, depth)
			if !ccSchemaIsValue(cv) {
				continue
			}
			if m, ok := cv.(map[string]any); ok && len(m) == 0 {
				continue
			}
			variants = append(variants, cv)
		}
		if len(variants) == 0 {
			return ccCopySchemaObject(source, depth, true, "")
		}
		if len(variants) == 1 {
			return variants[0]
		}
		out := ccCopySchemaObject(source, depth, true, "")
		if kind == "union" {
			out["anyOf"] = variants
		} else {
			out["allOf"] = variants
		}
		return out
	case "object":
		out := ccCopySchemaObject(source, depth, true, "object")
		props, ok := source["properties"].(map[string]any)
		if !ok {
			return out
		}
		converted := map[string]any{}
		for k, v := range props {
			converted[k] = ccSchemaValue(v, depth)
		}
		out["properties"] = converted
		optional, _ := ccStringArray(source["optional"])
		optionalSet := map[string]bool{}
		for _, k := range optional {
			optionalSet[k] = true
		}
		var required []string
		if explicit, ok := ccStringArray(source["required"]); ok {
			required = explicit
		} else {
			for k, v := range props {
				if !optionalSet[k] && !ccIsOptionalSchema(v) {
					required = append(required, k)
				}
			}
		}
		if len(required) > 0 {
			out["required"] = required
		} else {
			delete(out, "required")
		}
		return out
	case "array":
		out := ccCopySchemaObject(source, depth, true, "array")
		if _, has := source["items"]; !has {
			if el, ok := source["element"]; ok {
				out["items"] = ccSchemaValue(el, depth)
			}
		}
		return out
	case "enum":
		out := ccCopySchemaObject(source, depth, true, "")
		if _, has := out["enum"]; !has {
			if vals, ok := source["values"].([]any); ok {
				out["enum"] = vals
			}
		}
		return out
	case "literal":
		out := ccCopySchemaObject(source, depth, true, "")
		if _, has := out["const"]; !has {
			if v, ok := source["value"]; ok {
				out["const"] = v
			}
		}
		return out
	}
	switch kind {
	case "string", "number", "boolean", "integer", "null":
		return ccCopySchemaObject(source, depth, true, kind)
	}
	return map[string]any{}
}

func ccConvertSchema(source map[string]any, depth int) any {
	if depth > ccSchemaMaxDepth {
		return map[string]any{}
	}
	depth++
	if kind := ccLegacyKind(source); kind != "" {
		return ccConvertLegacySchema(source, kind, depth)
	}
	if !ccLooksLikeJSONSchema(source) {
		return map[string]any{}
	}
	return ccCopySchemaObject(source, depth, false, "")
}

func firstOf(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

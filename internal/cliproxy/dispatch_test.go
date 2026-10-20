package cliproxy

import "testing"

// The registration advertises ConfigFields so CPAMC can render the plugin
// config form; the shape must stay within the wire field types.
func TestPluginRegistrationConfigFields(t *testing.T) {
	reg := pluginRegistration()
	if len(reg.Metadata.ConfigFields) == 0 {
		t.Fatal("no ConfigFields declared")
	}
	valid := map[string]bool{
		"string": true, "number": true, "integer": true,
		"boolean": true, "enum": true, "array": true, "object": true,
	}
	var have map[string]bool = map[string]bool{}
	for _, f := range reg.Metadata.ConfigFields {
		if f.Name == "" || !valid[f.Type] {
			t.Fatalf("bad ConfigField: %+v", f)
		}
		have[f.Name] = true
	}
	if !have["instances"] {
		t.Fatal("ConfigFields missing 'instances'")
	}
}

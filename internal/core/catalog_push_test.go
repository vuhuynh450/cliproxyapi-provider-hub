package core

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

// modelsUpstream answers any Do() with a configurable /v1/models body.
type modelsUpstream struct {
	mu   sync.Mutex
	body string
}

func (m *modelsUpstream) Do(context.Context, upstream.Request) (upstream.Response, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	return upstream.Response{StatusCode: 200, Body: []byte(m.body)}, nil
}

func (m *modelsUpstream) DoStream(context.Context, upstream.Request) (upstream.Stream, error) {
	return nil, nil
}

func (m *modelsUpstream) set(body string) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.body = body
}

// waitCond polls until cond or ~5s timeout.
func waitCond(t *testing.T, cond func() bool, what string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// TestCatalogPushReSavesAuthFiles verifies the model-push channel: a
// discovery diff re-saves each accepted auth file of the instance with a
// bumped catalog_rev (content change -> watcher Modify -> for_auth re-run).
func TestCatalogPushReSavesAuthFiles(t *testing.T) {
	host := newFakeHost(t)
	up := &modelsUpstream{body: `{"data":[{"id":"m1"}]}`}
	s := New(host, "test", Options{Upstream: up, SkipMint: false})
	defer s.Stop(2 * time.Second)

	doc := `enabled: true
instances:
  a:
    adapter: openai-chat
    base-url: "https://x"
    keys: ["k1"]
`
	if err := s.Configure([]byte(doc), false); err != nil {
		t.Fatal(err)
	}

	// Mint ran (1 file) then discovery landed (fallback-empty -> m1 diff)
	// -> at least one push save carrying catalog_rev.
	waitCond(t, func() bool {
		for _, n := range host.fileNames() {
			raw, err := readFile(host.authDir + "/" + n)
			if err != nil {
				continue
			}
			var f map[string]any
			if json.Unmarshal(raw, &f) == nil {
				if _, ok := f["catalog_rev"]; ok {
					return true
				}
			}
		}
		return false
	}, "catalog_rev re-save")

	for _, n := range host.fileNames() {
		raw, _ := readFile(host.authDir + "/" + n)
		var f map[string]any
		if json.Unmarshal(raw, &f) != nil {
			continue
		}
		if _, ok := f["catalog_rev"]; !ok {
			t.Fatalf("file %s was not re-saved: %s", n, raw)
		}
		if f["sig"] == nil {
			t.Fatalf("re-save dropped sig: %s", raw)
		}
		if f["upstream_key"] != "k1" || f["instance"] != "a" {
			t.Fatalf("re-save corrupted credential: %s", raw)
		}
	}

	// Model list now comes from discovery.
	res := s.ModelsForAuth(nil, map[string]string{"instance": "a"}, "",
		[]byte(`{"type":"provider-hub","instance":"a","upstream_key":"k1"}`))
	if len(res.Models) != 1 || res.Models[0].ID != "a/m1" {
		t.Fatalf("models = %+v", res.Models)
	}
}

// TestCatalogPushSkipsForeignAndRejected verifies that the re-save only
// touches accepted files bound to the changed instance.
func TestCatalogPushSkipsForeignAndRejected(t *testing.T) {
	host := newFakeHost(t)
	up := &modelsUpstream{body: `{"data":[{"id":"m1"}]}`}
	s := New(host, "test", Options{Upstream: up, SkipMint: false})
	defer s.Stop(2 * time.Second)

	doc := `enabled: true
instances:
  a:
    adapter: openai-chat
    base-url: "https://x"
    keys: ["k1"]
  b:
    adapter: openai-chat
    base-url: "https://y"
    keys: ["kb"]
`
	if err := s.Configure([]byte(doc), false); err != nil {
		t.Fatal(err)
	}
	// Poison: a bad-sig file claiming instance a — must never be re-saved.
	bad := `{"type":"provider-hub","instance":"a","upstream_key":"k1","sig":"deadbeef"}`
	path, err := host.AuthSave("provider-hub-a-poison.json", json.RawMessage(bad))
	if err != nil {
		t.Fatal(err)
	}
	before, _ := readFile(path)

	// Wait until BOTH instances' minted files got pushed (each discovery
	// loop pushes its own instance only).
	hasRev := func(name string) bool {
		raw, _ := readFile(host.authDir + "/" + name)
		var f map[string]any
		if json.Unmarshal(raw, &f) != nil {
			return false
		}
		_, ok := f["catalog_rev"]
		return ok
	}
	waitCond(t, func() bool {
		return hasRev(auth.FileName("a", "k1")) && hasRev(auth.FileName("b", "kb"))
	}, "push on accepted files; files="+fmt.Sprint(host.fileNames()))

	after, _ := readFile(path)
	if string(before) != string(after) {
		t.Fatalf("rejected credential was re-saved: %s", after)
	}
}

// TestCatalogPushSkipsDisabledFiles pins the enable/disable race fix: a
// discovery-driven sweep must not re-save a file that still carries
// disabled:true on an ENABLED instance — the instance-enable just cleared
// the flag and the sweep would otherwise write the stale value back,
// leaving a model-less credential. Files on a disabled instance are
// skipped too (the host retracts them anyway).
func TestCatalogPushSkipsDisabledFiles(t *testing.T) {
	host := newFakeHost(t)
	up := &modelsUpstream{body: `{"data":[{"id":"m1"}]}`}
	s := New(host, "test", Options{Upstream: up, SkipMint: true})
	defer s.Stop(2 * time.Second)

	doc := `enabled: true
instances:
  a:
    adapter: openai-chat
    base-url: "https://x"
    keys: ["k1"]
`
	if err := s.Configure([]byte(doc), false); err != nil {
		t.Fatal(err)
	}
	inst := s.current().Config.Instances["a"]
	if inst == nil {
		t.Fatal("instance a missing")
	}

	disabledDoc := `{"type":"provider-hub","instance":"a","upstream_key":"k1","disabled":true}`
	path, err := host.AuthSave("provider-hub-a-k1.json", json.RawMessage(disabledDoc))
	if err != nil {
		t.Fatal(err)
	}
	before, err := readFile(path)
	if err != nil {
		t.Fatal(err)
	}
	entries, err := host.AuthList()
	if err != nil {
		t.Fatal(err)
	}
	// pushSweep now takes the desired config explicitly (P01a worker
	// contract): the test's desired state is the live snapshot's config.
	cfg := s.current().Config
	s.pushSweep(entries, "a", cfg, inst, 42)
	after, err := readFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("disabled file was re-saved on an enabled instance: %s", after)
	}

	// A disabled instance is skipped as well: build a cfg whose "a"
	// entry is disabled and pass its instance through.
	disabledCfg := config.Config{Instances: map[string]*config.Instance{}}
	for id, in := range cfg.Instances {
		clone := *in
		clone.Disabled = id == "a"
		disabledCfg.Instances[id] = &clone
	}
	s.pushSweep(entries, "a", disabledCfg, disabledCfg.Instances["a"], 43)
	after, err = readFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(before) != string(after) {
		t.Fatalf("file was re-saved for a disabled instance: %s", after)
	}
}

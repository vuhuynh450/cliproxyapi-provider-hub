package core

import (
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
)

// scriptedModelCaller counts calls and answers host.auth.models (or any
// method) with a canned raw result / error — the same shape
// cliproxy.Call unwraps from the host's success envelope.
type scriptedModelCaller struct {
	calls int64
	raw   json.RawMessage
	err   error
	// lastMethod records the method of the most recent call.
	lastMethod atomic.Value // string
}

func (c *scriptedModelCaller) call(method string, _ any) (json.RawMessage, error) {
	atomic.AddInt64(&c.calls, 1)
	c.lastMethod.Store(method)
	return c.raw, c.err
}

func (c *scriptedModelCaller) count() int64 { return atomic.LoadInt64(&c.calls) }

// TestRoutingCandidateModels exercises the host.auth.models merge:
// union by model id, distinct sorted providers, canonical smart alias
// exclusion, ordering, TTL caching and the reconfigure reset.
func TestRoutingCandidateModels(t *testing.T) {
	host := newFakeHost(t)
	caller := &scriptedModelCaller{raw: json.RawMessage(`{"credentials":[
		{"id":"a1","auth_index":"1","provider":"provider-hub","models":["inst-a/m2","inst-a/m1","inst-a/smart/coding"]},
		{"id":"a2","auth_index":"2","provider":"provider-hub","models":["inst-a/m1","inst-b/m9"]},
		{"id":"n1","auth_index":"3","provider":"copilot","models":["gpt-4o","inst-a/m1","smart/bare","weird/smart/inside"]},
		{"id":"n2","auth_index":"4","provider":"oauth","models":["gpt-4o"]}
	]}`)}
	host.modelCall = caller.call
	s := newService(t, host, &fakeUpstream{}, true)

	models, err := s.RoutingCandidateModels()
	if err != nil {
		t.Fatalf("RoutingCandidateModels: %v", err)
	}
	if got := caller.lastMethod.Load().(string); got != upstream.MethodHostAuthModels {
		t.Fatalf("method = %q", got)
	}
	// Merged + sorted: only the canonical "smart/" id is dropped — the
	// instance-qualified "smart/" shapes are ordinary model ids and stay
	// routing candidates; providers are unioned + sorted.
	want := []management.RoutingModel{
		{ID: "gpt-4o", Providers: []string{"copilot", "oauth"}},
		{ID: "inst-a/m1", Providers: []string{"copilot", "provider-hub"}},
		{ID: "inst-a/m2", Providers: []string{"provider-hub"}},
		{ID: "inst-a/smart/coding", Providers: []string{"provider-hub"}},
		{ID: "inst-b/m9", Providers: []string{"provider-hub"}},
		{ID: "weird/smart/inside", Providers: []string{"copilot"}},
	}
	if len(models) != len(want) {
		t.Fatalf("models = %+v", models)
	}
	for i := range want {
		if models[i].ID != want[i].ID || strings.Join(models[i].Providers, ",") != strings.Join(want[i].Providers, ",") {
			t.Fatalf("models[%d] = %+v (want %+v)", i, models[i], want[i])
		}
	}

	// TTL: a second render rides the cache — no extra host call.
	if _, err := s.RoutingCandidateModels(); err != nil {
		t.Fatal(err)
	}
	if caller.count() != 1 {
		t.Fatalf("cache bypassed: calls = %d", caller.count())
	}

	// Expiry: an aged stamp re-reads the host.
	s.candMu.Lock()
	s.candAt = time.Now().Add(-routingCandidatesTTL - time.Second)
	s.candMu.Unlock()
	if _, err := s.RoutingCandidateModels(); err != nil {
		t.Fatal(err)
	}
	if caller.count() != 2 {
		t.Fatalf("expired cache not refreshed: calls = %d", caller.count())
	}

	// Reconfigure drops the cache — the registry may have changed.
	if err := s.Configure([]byte(testConfigYAML), false); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RoutingCandidateModels(); err != nil {
		t.Fatal(err)
	}
	if caller.count() != 3 {
		t.Fatalf("reconfigure did not reset cache: calls = %d", caller.count())
	}
}

// TestRoutingCandidateModelsNilCaller: out-of-host builds (no host
// transport) answer an empty list rather than erroring — the datalist
// renders empty instead of failing the whole routing view.
func TestRoutingCandidateModelsNilCaller(t *testing.T) {
	s := newService(t, newFakeHost(t), &fakeUpstream{}, true)
	models, err := s.RoutingCandidateModels()
	if err != nil {
		t.Fatalf("nil caller: %v", err)
	}
	if models == nil || len(models) != 0 {
		t.Fatalf("nil caller models = %+v", models)
	}
}

// TestRoutingCandidateModelsHostFailure: every host-side failure mode
// maps to 502 host_models_unavailable — the endpoint never fabricates a
// fallback list.
func TestRoutingCandidateModelsHostFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  json.RawMessage
		err  error
	}{
		{"host error envelope", nil, &upstream.HostError{Method: "host.auth.models", Code: "host_call_failed", Message: "boom", HTTPStatus: 500}},
		{"transport error", nil, errors.New("host gone")},
		{"malformed result", json.RawMessage(`{"credentials": broken`), nil},
	} {
		host := newFakeHost(t)
		caller := &scriptedModelCaller{raw: tc.raw, err: tc.err}
		host.modelCall = caller.call
		s := newService(t, host, &fakeUpstream{}, true)
		_, err := s.RoutingCandidateModels()
		var me *management.Error
		if !errors.As(err, &me) || me.HTTPStatus != 502 || me.Code != "host_models_unavailable" {
			t.Fatalf("%s: err = %v, want 502 host_models_unavailable", tc.name, err)
		}
		// Failures never populate the cache: the next call retries.
		if _, err := s.RoutingCandidateModels(); err == nil || caller.count() != 2 {
			t.Fatalf("%s: failure cached (calls=%d)", tc.name, caller.count())
		}
	}
}

// TestRoutingCandidateModelsConcurrent: parallel renders must not race
// the cache (run under -race); concurrent misses may duplicate the host
// call but never corrupt the result.
func TestRoutingCandidateModelsConcurrent(t *testing.T) {
	host := newFakeHost(t)
	caller := &scriptedModelCaller{raw: json.RawMessage(`{"credentials":[{"id":"a","provider":"p","models":["m1"]}]}`)}
	host.modelCall = caller.call
	s := newService(t, host, &fakeUpstream{}, true)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 20; j++ {
				models, err := s.RoutingCandidateModels()
				if err != nil || len(models) != 1 || models[0].ID != "m1" {
					t.Errorf("models = %+v err=%v", models, err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

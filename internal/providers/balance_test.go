package providers

// Phase-2 Milestone-4 quota semantics: per-key balance fetches must stay
// per-key (no aggregation), failure modes must surface errors (never a
// fabricated balance), and the TTL cache must re-fetch after expiry
// without serving the old balance on failure.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/upstream"
)

func balancer(t *testing.T) Balancer {
	t.Helper()
	b, ok := Lookup(config.AdapterOllamaCloud).(Balancer)
	if !ok {
		t.Fatal("ollamacloud does not implement Balancer")
	}
	return b
}

func twoKeyInst(url string) *Instance {
	return &Instance{
		ID:      "ollama-native",
		Adapter: config.AdapterOllamaCloud,
		BaseURL: url,
		Keys:    []string{"on-key-1", "on-key-2"},
	}
}

// balanceSrv answers /api/balance keyed by the Bearer credential.
func balanceSrv(t *testing.T, handler func(w http.ResponseWriter, r *http.Request)) (*httptest.Server, *int32) {
	var calls int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/balance" {
			t.Errorf("unexpected path %s", r.URL.Path)
			return
		}
		atomic.AddInt32(&calls, 1)
		handler(w, r)
	}))
	return srv, &calls
}

// TestBalancePerKeyNoDoubling: two keys of one account fetch their OWN
// balance documents — each response reflects the requesting credential
// and nothing is summed or shared across keys.
func TestBalancePerKeyNoDoubling(t *testing.T) {
	resetOllamaCloud(t)
	srv, calls := balanceSrv(t, func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("Authorization")
		var v float64
		switch key {
		case "Bearer on-key-1":
			v = 1.5
		case "Bearer on-key-2":
			v = 7.25
		default:
			t.Errorf("balance auth = %q", key)
		}
		fmt.Fprintf(w, `{"key_balance_usd":%v,"for":%q}`, v, key)
	})
	defer srv.Close()

	b := balancer(t)
	inst := twoKeyInst(srv.URL)
	up := upstream.NewDirect(nil)
	var perKey []float64
	for _, k := range inst.Keys {
		raw, err := b.Balance(context.Background(), up, inst, k)
		if err != nil {
			t.Fatalf("Balance(%s): %v", k, err)
		}
		var doc struct {
			KeyBalance float64 `json:"key_balance_usd"`
			For        string  `json:"for"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		if doc.For != "Bearer "+k {
			t.Fatalf("key %s got balance doc for %q", k, doc.For)
		}
		perKey = append(perKey, doc.KeyBalance)
	}
	if perKey[0] == perKey[1] {
		t.Fatalf("both keys report the same balance %v — aggregation leak", perKey)
	}
	if atomic.LoadInt32(calls) != 2 {
		t.Fatalf("balance calls = %d, want 2 (one per key)", *calls)
	}
}

// TestBalanceFailureModes: every degraded upstream answer must surface an
// error — the adapter never fabricates a balance.
func TestBalanceFailureModes(t *testing.T) {
	resetOllamaCloud(t)
	for name, handler := range map[string]func(w http.ResponseWriter, r *http.Request){
		"status 401":   func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) },
		"status 500":   func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusInternalServerError) },
		"malformed":    func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"balance": broken`) },
		"empty body":   func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) },
		"non-numeric":  func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `"just a string"`) },
	} {
		t.Run(name, func(t *testing.T) {
			srv, _ := balanceSrv(t, handler)
			defer srv.Close()
			raw, err := balancer(t).Balance(context.Background(), upstream.NewDirect(nil), twoKeyInst(srv.URL), "on-key-1")
			if err == nil {
				t.Fatalf("%s: fabricated balance %s", name, raw)
			}
		})
	}
	// Transport timeout: a silent upstream must not hang the caller past
	// callTimeout.
	srv, _ := balanceSrv(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	defer srv.Close()
	start := time.Now()
	if _, err := balancer(t).Balance(context.Background(), upstream.NewDirect(nil), twoKeyInst(srv.URL), "on-key-1"); err == nil {
		t.Fatal("hung /api/balance returned success")
	}
	if d := time.Since(start); d > callTimeout+4*time.Second {
		t.Fatalf("balance call took %v (timeout %v not applied)", d, callTimeout)
	}
	// Nil transport.
	if _, err := balancer(t).Balance(context.Background(), nil, twoKeyInst("http://x"), "on-key-1"); err == nil {
		t.Fatal("nil transport accepted")
	}
}

// TestBalanceErrorCacheAndTTL: failures are cached inside the TTL (no
// hammering), the cache key includes the credential (one key's error
// never poisons another), and entries expire — after TTL the upstream
// is consulted again.
func TestBalanceErrorCacheAndTTL(t *testing.T) {
	resetOllamaCloud(t)
	var ok int32
	srv, calls := balanceSrv(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "Bearer on-key-2" {
			atomic.AddInt32(&ok, 1)
			fmt.Fprint(w, `{"key_balance_usd":7}`)
			return
		}
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	defer srv.Close()

	a, _ := Lookup(config.AdapterOllamaCloud).(*ollamaCloud)
	b := Balancer(a)
	defer func() {
		a.mu.Lock()
		a.balanceTTL = time.Minute // restore the production TTL for other tests
		a.mu.Unlock()
	}()
	inst := twoKeyInst(srv.URL)
	up := upstream.NewDirect(nil)

	if _, err := b.Balance(context.Background(), up, inst, "on-key-1"); err == nil {
		t.Fatal("503 fabricated a balance")
	}
	// Cached error: second call inside TTL must NOT hit upstream again.
	if _, err := b.Balance(context.Background(), up, inst, "on-key-1"); err == nil {
		t.Fatal("cached 503 lost")
	}
	if n := atomic.LoadInt32(calls); n != 1 {
		t.Fatalf("error not cached: %d upstream calls", n)
	}
	// The other key is unaffected by key-1's cached error.
	raw, err := b.Balance(context.Background(), up, inst, "on-key-2")
	if err != nil {
		t.Fatalf("on-key-2 inherited key-1 error: %v", err)
	}
	if len(raw) == 0 {
		t.Fatal("on-key-2 balance empty")
	}
	// After TTL expiry a fresh call re-hits upstream and reports the
	// current error (no stale balance replayed).
	a.mu.Lock()
	a.balanceTTL = 60 * time.Millisecond
	a.mu.Unlock()
	time.Sleep(80 * time.Millisecond)
	if _, err := b.Balance(context.Background(), up, inst, "on-key-1"); err == nil {
		t.Fatal("post-TTL 503 fabricated a balance")
	}
	if n := atomic.LoadInt32(calls); n != 3 {
		t.Fatalf("post-TTL calls = %d, want 3 (k1 x2 + k2 x1)", n)
	}
}


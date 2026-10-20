package management

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

func TestRoutesRegistration(t *testing.T) {
	reg := Routes()
	if len(reg.Routes) != 1 {
		t.Fatalf("routes = %+v", reg.Routes)
	}
	r := reg.Routes[0]
	if r.Method != http.MethodGet || r.Path != "/plugins/provider-hub/status" || r.Menu != "" {
		t.Fatalf("route = %+v (Menu must be empty on authed GET routes)", r)
	}
	if len(reg.Resources) != 1 {
		t.Fatalf("resources = %+v", reg.Resources)
	}
	res := reg.Resources[0]
	if res.Path != "/ui" || res.Menu == "" {
		t.Fatalf("resource = %+v (Menu feeds the CPAMC sidebar)", res)
	}
}

func TestHandleUI(t *testing.T) {
	resp := Handle(context.Background(), http.MethodGet, "/v0/resource/plugins/provider-hub/ui", nil)
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if ct := resp.Headers.Get("Content-Type"); !strings.Contains(ct, "text/html") {
		t.Fatalf("content-type = %q", ct)
	}
	if !strings.Contains(string(resp.Body), "<html") {
		t.Fatalf("body not HTML: %.80s", resp.Body)
	}
}

func TestHandleStatus(t *testing.T) {
	payload := map[string]any{"plugin": "provider-hub", "instances": []string{"a"}}
	resp := Handle(context.Background(), http.MethodGet, "/v0/management/plugins/provider-hub/status", func() map[string]any {
		return payload
	})
	if resp.StatusCode != 200 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	var got map[string]any
	if err := json.Unmarshal(resp.Body, &got); err != nil {
		t.Fatalf("body not JSON: %v", err)
	}
	if got["plugin"] != "provider-hub" {
		t.Fatalf("body = %v", got)
	}
}

func TestHandleStatusMethodNotAllowed(t *testing.T) {
	resp := Handle(context.Background(), http.MethodPost, "/v0/management/plugins/provider-hub/status", nil)
	if resp.StatusCode != http.StatusMethodNotAllowed {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

func TestHandleUnknownRoute(t *testing.T) {
	resp := Handle(context.Background(), http.MethodGet, "/v0/management/plugins/provider-hub/nope", nil)
	if resp.StatusCode != http.StatusNotFound {
		t.Fatalf("status = %d", resp.StatusCode)
	}
}

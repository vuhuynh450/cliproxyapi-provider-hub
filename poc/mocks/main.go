// Command mock-upstream is a deterministic OpenAI-compatible upstream used by
// the provider-hub POC test harness. One binary serves both mock providers via
// flags (-name/-port/-keys/-models).
//
// Contract reference: poc/CONTRACT.md §5.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// chatRequest mirrors the subset of an OpenAI chat.completions request the POC
// exercises. Raw is kept so trigger fields unknown to this struct still work.
type chatRequest struct {
	Model         string          `json:"model"`
	Stream        bool            `json:"stream"`
	StreamOptions json.RawMessage `json:"stream_options"`
	Force429      bool            `json:"force429"`
	// Force429Key triggers a one-shot 429 only for the named raw key. Other
	// keys are unaffected — used by the cooldown acceptance test to prove
	// per-credential failover.
	Force429Key string `json:"force429_key"`
	KeyPrefix   string `json:"key_prefix"`
	// Tools/ToolChoice/Messages support the tool-calling pass-through
	// fixtures (Task 3 T11b/c).
	Tools      json.RawMessage `json:"tools"`
	ToolChoice json.RawMessage `json:"tool_choice"`
	Messages   []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
}

// toolCallsFixture is the canned assistant tool-call the mock emits when a
// request carries a non-empty "tools" array (OpenAI-compat shape).
var toolCallsFixture = []map[string]any{{
	"id":   "call_mock_1",
	"type": "function",
	"function": map[string]any{
		"name":      "get_weather",
		"arguments": `{"location":"mockville"}`,
	},
}}

// debugEntry is one recorded upstream request. The masked credential is
// emitted twice: "auth_header_masked" (task spec) and "auth" (contract §5
// shorthand), both with the same value.
type debugEntry struct {
	TS     string `json:"ts"`
	Path   string `json:"path"`
	Auth   string `json:"auth_header_masked"`
	AuthV2 string `json:"auth"`
	Status int    `json:"status"`
	Body   string `json:"body"`
}

type server struct {
	name   string
	keys   map[string]string // raw key -> masked label
	models map[string]bool   // allowed models (chat accepts these)
	// hidden lists models that are servable but NOT advertised by
	// /v1/models and /api/tags — used to give runtime-dropped credentials
	// a model the catalog does not publish (POC T7).
	hidden map[string]bool
	// caps holds per-model capability lists for /api/tags (defaults to
	// ["completion","tools"]); set via /__debug/add_model.
	caps map[string][]string
	// v1Only/tagOnly simulate an upstream whose /v1/models and /api/tags
	// advertise different sets (the ollamacloud adapter prefers /v1/models
	// when it serves, falls back to tags when it does not): a model in
	// v1Only is listed ONLY by /v1/models, a model in tagOnly ONLY by
	// /api/tags. Set via -v1-models/-tag-models or /__debug/add_model
	// {"v1_only":true|"tag_only":true}.
	v1Only  map[string]bool
	tagOnly map[string]bool
	// v1Disabled makes /v1/models answer 404 (upstream without the OpenAI
	// list endpoint -> tags fallback). Toggled via /__debug/v1_models.
	v1Disabled bool
	mu         sync.Mutex
	fired      map[string]bool // key -> 429 already consumed
	reqs       []debugEntry
	started    time.Time
	// throttle maps raw key -> forced HTTP status (Phase-2 stability: lets
	// a test pin e.g. both keys of one instance to 429/503 until cleared).
	// throttleAll applies the same status to every key; 0 disables.
	// throttleRetry/throttleAllRetry carry the Retry-After seconds sent
	// with a forced 429 (0 -> the 1s default).
	throttle         map[string]int
	throttleAll      int
	throttleRetry    map[string]int
	throttleAllRetry int

	// balanceCalls counts /api/balance hits per masked key (quota tests).
	balanceCalls map[string]int
	// openStreams counts SSE handlers currently inside stream(); the
	// /__debug/open_streams endpoint reports it so tests can verify a
	// client disconnect actually closed the upstream connection.
	openStreams atomic.Int64
	// pausedThreads remembers /alpha/generate threadIds that already
	// reported pause_turn (the cc-pause fixture pauses once per thread;
	// the transport's identical re-POST continues it).
	pausedThreads map[string]bool
	// ccPlan is the planId the billing endpoints report (default
	// "individual-pro-v1"). /__debug/cc_plan flips it; a "go"-family plan
	// makes /provider/v1/* answer the documented 403 upgrade gate the
	// transport falls back off (reference issue #56/#175).
	ccPlan string
}

// listed returns the /v1/models-advertised names (sorted for
// determinism): every servable non-hidden model — v1Only names are in
// s.models already — minus tagOnly, which stays exclusive to /api/tags.
func (s *server) listed() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.models))
	for m := range s.models {
		if !s.hidden[m] && !s.tagOnly[m] {
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out
}

// listedTags returns the /api/tags-advertised names: every servable
// non-hidden model — tagOnly names are in s.models already — minus
// v1Only, which stays exclusive to /v1/models.
func (s *server) listedTags() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.models))
	for m := range s.models {
		if !s.hidden[m] && !s.v1Only[m] {
			out = append(out, m)
		}
	}
	sort.Strings(out)
	return out
}

// maskKey renders a credential as "<first 4 chars>***<last char>", e.g.
// "oc-key-1" -> "oc-k***1", "pb-key-1" -> "pb-k***1". Keys of 5 chars or
// fewer collapse to "***".
func maskKey(k string) string {
	if len(k) <= 5 {
		return "***"
	}
	return k[:4] + "***" + k[len(k)-1:]
}

func (s *server) record(path, authHeader string, status int, body []byte) {
	key := strings.TrimPrefix(strings.TrimSpace(authHeader), "Bearer ")
	masked := maskKey(key)
	s.mu.Lock()
	s.reqs = append(s.reqs, debugEntry{
		TS:     time.Now().UTC().Format(time.RFC3339Nano),
		Path:   path,
		Auth:   masked,
		AuthV2: masked,
		Status: status,
		Body:   string(body),
	})
	s.mu.Unlock()
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *server) logf(format string, args ...any) {
	log.Printf("[%s] "+format, append([]any{s.name}, args...)...)
}

func (s *server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "name": s.name})
}

func (s *server) handleModels(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	disabled := s.v1Disabled
	s.mu.Unlock()
	if disabled {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "not found"})
		return
	}
	listed := s.listed()
	data := make([]map[string]any, 0, len(listed))
	for _, m := range listed {
		data = append(data, map[string]any{
			"id":       m,
			"object":   "model",
			"created":  s.started.Unix(),
			"owned_by": s.name,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"object": "list", "data": data})
}

// handleTags serves the Ollama-flavoured model list (contract §5). It
// advertises the wider set: servable non-hidden models plus tagOnly names
// (v1Only names stay exclusive to /v1/models).
func (s *server) handleTags(w http.ResponseWriter, r *http.Request) {
	listed := s.listedTags()
	s.mu.Lock()
	models := make([]map[string]any, 0, len(listed))
	for _, m := range listed {
		caps := s.caps[m]
		if caps == nil {
			caps = []string{"completion", "tools"}
		}
		models = append(models, map[string]any{
			"name":         m,
			"model":        m,
			"modified_at":  s.started.UTC().Format(time.RFC3339),
			"size":         0,
			"digest":       "abc-" + m,
			"details":      map[string]any{},
			"capabilities": caps,
		})
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"models": models})
}

// handleShow serves Ollama POST /api/show {"model":name}: model_info with
// a deterministic context_length plus thinking values and capabilities.
// Used by the ollamacloud adapter's enrich pass (T11e).
func (s *server) handleShow(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Model string `json:"model"`
	}
	_ = json.NewDecoder(r.Body).Decode(&req)
	name := strings.TrimSpace(req.Model)
	s.mu.Lock()
	_, known := s.models[name]
	v1Exclusive := s.v1Only[name]
	s.mu.Unlock()
	// A v1-only name is servable but has no /api/tags entry — /api/show
	// would 404 on a real upstream (tags is the metadata source).
	if v1Exclusive {
		known = false
	}
	if name == "" || !known {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "model not found: " + name})
		return
	}
	ctxLen := 32768
	if name == "m5" {
		ctxLen = 131072 // distinct value so T11e can tell enrich ran
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"modelfile":    "# mock",
		"parameters":   "",
		"template":     "",
		"details":      map[string]any{},
		"capabilities": []string{"completion", "tools", "thinking", "vision"},
		"model_info": map[string]any{
			"mock.context_length":   ctxLen,
			"mock.embedding_length": 768,
		},
		"thinking": map[string]any{"values": []string{"low", "high"}, "default": "low"},
	})
}

// handleBalance serves Ollama GET /api/balance with the REAL nested
// shape the live upstream returns (verified 2026-10-21, docs/
// OLLAMA_QUOTA_DEBUG.md): `included` carries the legacy plan windows
// {session, weekly:{remaining_percent, resets_at}} and `purchased` a
// plain USD balance. The requesting key's last digit sets the
// session's remaining percent so per-credential fetches stay provably
// non-aggregated.
func (s *server) handleBalance(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	key := strings.TrimPrefix(strings.TrimSpace(auth), "Bearer ")
	if _, ok := s.keys[key]; !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid api key"})
		return
	}
	perKey := 0.0
	if n := len(key); n > 0 {
		if d := key[n-1]; d >= '0' && d <= '9' {
			perKey = float64(d - '0')
		}
	}
	sessionRemaining := 100 - perKey
	masked := maskKey(key)
	s.mu.Lock()
	s.balanceCalls[masked]++
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"included": map[string]any{
			"session": map[string]any{
				"remaining_percent": sessionRemaining,
				"resets_at":         "2026-10-22T07:00:00Z",
			},
			"weekly": map[string]any{
				"remaining_percent": 90 - perKey,
				"resets_at":         "2026-10-27T00:00:00Z",
			},
		},
		"purchased": map[string]any{"balance_usd": 0.0},
	})
}

// handleUsage serves Ollama GET /api/usage with the real account-scoped
// shape (docs.ollama.com /api/cloud-usage): range/granularity/from/until
// + totals{request_count, groups[]} + buckets[]. Token/cost fields are
// omitted to mirror a legacy plan (they are optional upstream). The
// doc is identical for every key of the account — usage is not
// per-credential and callers must not aggregate it.
func (s *server) handleUsage(w http.ResponseWriter, r *http.Request) {
	auth := r.Header.Get("Authorization")
	key := strings.TrimPrefix(strings.TrimSpace(auth), "Bearer ")
	if _, ok := s.keys[key]; !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid api key"})
		return
	}
	q := r.URL.Query()
	// Only documented params are accepted; the real upstream 400s on
	// unsupported or repeated parameters.
	for p := range q {
		if p != "range" && p != "group_by" && p != "scope" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported parameter: " + p})
			return
		}
	}
	if g := q.Get("group_by"); g != "" && g != "model" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported parameter value: group_by=" + g})
		return
	}
	groupByModel := q.Get("group_by") == "model"
	rangeP := q.Get("range")
	if rangeP == "" {
		rangeP = "7d"
	}
	var from, until, granularity string
	var buckets []map[string]any
	var bucketGroups [][]map[string]any
	switch rangeP {
	case "24h":
		from, until, granularity = "2026-10-20T00:00:00Z", "2026-10-21T00:00:00Z", "hour"
		buckets = []map[string]any{
			{"from": "2026-10-20T00:00:00Z", "until": "2026-10-20T06:00:00Z", "request_count": 40},
			{"from": "2026-10-20T06:00:00Z", "until": "2026-10-20T12:00:00Z", "request_count": 75, "partial": true},
		}
		bucketGroups = [][]map[string]any{
			{{"model": "m1", "request_count": 30}, {"model": "m5", "request_count": 10}},
			{{"model": "m1", "request_count": 54}, {"model": "m5", "request_count": 21}},
		}
	case "7d", "30d":
		from, until, granularity = "2026-10-14T00:00:00Z", "2026-10-21T00:00:00Z", "day"
		// Daily buckets span the trailing week. The mock balance resets
		// Mondays 00:00Z (weekly.resets_at 2026-10-27) so the derived
		// quota-week window [2026-10-20, 2026-10-27) contains only the
		// Oct 20 bucket — weekly-window derivation is exercised
		// end-to-end (in-window 4 of 136 total).
		buckets = []map[string]any{
			{"from": "2026-10-14T00:00:00Z", "until": "2026-10-15T00:00:00Z", "request_count": 55},
			{"from": "2026-10-15T00:00:00Z", "until": "2026-10-16T00:00:00Z", "request_count": 60},
			{"from": "2026-10-16T00:00:00Z", "until": "2026-10-17T00:00:00Z", "request_count": 9},
			{"from": "2026-10-19T00:00:00Z", "until": "2026-10-20T00:00:00Z", "request_count": 8},
			{"from": "2026-10-20T00:00:00Z", "until": "2026-10-21T00:00:00Z", "request_count": 4},
		}
		bucketGroups = [][]map[string]any{
			{{"model": "m1", "request_count": 50}, {"model": "m5", "request_count": 5}},
			{{"model": "m1", "request_count": 52}, {"model": "m5", "request_count": 8}},
			{{"model": "m1", "request_count": 9}},
			{{"model": "m1", "request_count": 7}, {"model": "m5", "request_count": 1}},
			{{"model": "m1", "request_count": 1}, {"model": "m5", "request_count": 3}},
		}
	default:
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unsupported parameter value: range=" + rangeP})
		return
	}
	groups := []map[string]any{}
	if groupByModel {
		perModel := map[string]int{}
		var order []string
		for i, gs := range bucketGroups {
			if len(gs) == 0 {
				continue
			}
			buckets[i]["groups"] = gs
			for _, g := range gs {
				m, _ := g["model"].(string)
				if _, seen := perModel[m]; !seen {
					order = append(order, m)
				}
				perModel[m] += g["request_count"].(int)
			}
		}
		for _, m := range order {
			groups = append(groups, map[string]any{"model": m, "request_count": perModel[m]})
		}
	}
	total := 0
	for _, b := range buckets {
		total += b["request_count"].(int)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"range":       rangeP,
		"scope":       "self",
		"granularity": granularity,
		"from":        from,
		"until":       until,
		"totals": map[string]any{
			"request_count": total,
			"groups":        groups,
		},
		"buckets": buckets,
	})
}

// debugKeyRequest is the /__debug/add_key payload: keys added at runtime
// so an instance can mint credentials the launcher did not pre-seed
// (run_poc.sh is immutable; T11's on-key-1 rides this endpoint).
type debugKeyRequest struct {
	Key string `json:"key"`
}

func (s *server) handleDebugAddKey(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req debugKeyRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "key required"})
		return
	}
	s.mu.Lock()
	s.keys[key] = maskKey(key)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"added": maskKey(key)})
}

// debugModelRequest is the /__debug/{add,remove}_model payload. add_model
// accepts optional upstream capabilities (defaults to completion+tools so
// discovery keeps the model chat-capable); hidden models are servable but
// not advertised. v1_only/tag_only add the name to exactly one discovery
// surface (used to exercise the adapter's /v1-models-primary vs
// /api-tags-fallback paths); plain entries advertise on both.
type debugModelRequest struct {
	Name         string   `json:"name"`
	Capabilities []string `json:"capabilities"`
	Hidden       bool     `json:"hidden"`
	V1Only       bool     `json:"v1_only"`
	TagOnly      bool     `json:"tag_only"`
}

func (s *server) handleDebugAddModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req debugModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name required"})
		return
	}
	s.mu.Lock()
	s.models[name] = true
	s.hidden[name] = req.Hidden
	if req.V1Only {
		s.v1Only[name] = true
		delete(s.tagOnly, name)
	} else {
		delete(s.v1Only, name)
	}
	if req.TagOnly {
		s.tagOnly[name] = true
		delete(s.v1Only, name)
	} else {
		delete(s.tagOnly, name)
	}
	if len(req.Capabilities) > 0 {
		s.caps[name] = req.Capabilities
	} else {
		delete(s.caps, name)
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{
		"added": name, "hidden": req.Hidden, "v1_only": s.v1Only[name], "tag_only": s.tagOnly[name],
	})
}

func (s *server) handleDebugRemoveModel(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req debugModelRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	name := strings.TrimSpace(req.Name)
	if name == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "name required"})
		return
	}
	s.mu.Lock()
	delete(s.models, name)
	delete(s.hidden, name)
	delete(s.caps, name)
	delete(s.v1Only, name)
	delete(s.tagOnly, name)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"removed": name})
}

// v1ModelsRequest is the /__debug/v1_models payload: enabled=false makes
// the mock's /v1/models answer 404 (simulates an upstream without the
// OpenAI list endpoint -> /api/tags fallback path in the adapter).
type v1ModelsRequest struct {
	Enabled bool `json:"enabled"`
}

func (s *server) handleDebugV1Models(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.mu.Lock()
		writeJSON(w, http.StatusOK, map[string]any{"enabled": !s.v1Disabled})
		s.mu.Unlock()
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req v1ModelsRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	s.mu.Lock()
	s.v1Disabled = !req.Enabled
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"enabled": req.Enabled})
}

func (s *server) handleDebugRequests(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	out := make([]debugEntry, len(s.reqs))
	copy(out, s.reqs)
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, out)
}

func (s *server) handleDebugOpenStreams(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"open_streams": s.openStreams.Load()})
}

func (s *server) handleDebugBalanceCalls(w http.ResponseWriter, _ *http.Request) {
	s.mu.Lock()
	out := make(map[string]int, len(s.balanceCalls))
	for k, v := range s.balanceCalls {
		out[k] = v
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"balance_calls": out})
}

// throttleRequest is the /__debug/throttle payload. key selects one
// credential ("all" = every key); status 0 clears that key's override.
// Cleared overrides also drop the one-shot 429 memory so fixtures re-arm.
// retry_after overrides the Retry-After header emitted with a forced 429
// (default 1s); larger values let tests exercise the host conductor's
// next_retry_after / the plugin's quota-aware recovery gate.
type throttleRequest struct {
	Key        string `json:"key"`
	Status     int    `json:"status"`
	RetryAfter int    `json:"retry_after"`
}

func (s *server) handleDebugThrottle(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req throttleRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	key := strings.TrimSpace(req.Key)
	if key == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "key required"})
		return
	}
	s.mu.Lock()
	if key == "all" {
		s.throttleAll = req.Status
		s.throttleAllRetry = req.RetryAfter
	} else if req.Status == 0 {
		delete(s.throttle, key)
		delete(s.throttleRetry, key)
	} else {
		s.throttle[key] = req.Status
		s.throttleRetry[key] = req.RetryAfter
	}
	if req.Status == 0 {
		delete(s.fired, key)
	}
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"key": key, "status": req.Status})
}

// throttleStatus returns the forced status for key, or 0 when unset.
func (s *server) throttleStatus(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if st, ok := s.throttle[key]; ok {
		return st
	}
	return s.throttleAll
}

// throttleRetryAfter returns the Retry-After seconds for key's forced
// 429 (per-key override over the all-key override over the 1s default).
func (s *server) throttleRetryAfter(key string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if v, ok := s.throttleRetry[key]; ok && v > 0 {
		return v
	}
	if s.throttleAllRetry > 0 {
		return s.throttleAllRetry
	}
	return 1
}

// handleDebugCCPlan reads/sets the planId the Command Code billing
// endpoints report ({plan} or {"plan":id}); a "go"-family value turns on
// the /provider/v1/* plan gate.
func (s *server) handleDebugCCPlan(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodGet {
		s.mu.Lock()
		writeJSON(w, http.StatusOK, map[string]any{"plan": s.ccPlan})
		s.mu.Unlock()
		return
	}
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var req struct {
		Plan string `json:"plan"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
		return
	}
	plan := strings.TrimSpace(req.Plan)
	if plan == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "plan required"})
		return
	}
	s.mu.Lock()
	s.ccPlan = plan
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"plan": plan})
}

func (s *server) handleDebugReset(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	s.mu.Lock()
	s.reqs = nil
	s.fired = map[string]bool{}
	s.throttle = map[string]int{}
	s.throttleAll = 0
	s.mu.Unlock()
	writeJSON(w, http.StatusOK, map[string]any{"reset": true})
}

// should429 fires at most once per key per reset (per-key counter, contract
// §5): the first triggering request from a key gets 429, later ones succeed.
func (s *server) should429(key string, trigger bool) bool {
	if !trigger {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fired[key] {
		return false
	}
	s.fired[key] = true
	return true
}

// wantsTools reports whether the request advertises a non-empty tools array.
func (req chatRequest) wantsTools() bool {
	var tools []any
	return json.Unmarshal(req.Tools, &tools) == nil && len(tools) > 0
}

// hasToolResult reports whether a role:"tool" message is present.
func (req chatRequest) hasToolResult() bool {
	for _, m := range req.Messages {
		if m.Role == "tool" {
			return true
		}
	}
	return false
}

// sendChunk writes one SSE data frame carrying a chat.completion.chunk.
func sendChunk(w http.ResponseWriter, flusher http.Flusher, model string, delta map[string]any) {
	chunk := map[string]any{
		"id":      "chatcmpl-x",
		"object":  "chat.completion.chunk",
		"created": time.Now().Unix(),
		"model":   model,
		"choices": []map[string]any{{
			"index": 0,
			"delta": delta,
		}},
	}
	b, _ := json.Marshal(chunk)
	fmt.Fprintf(w, "data: %s\n\n", b)
	if flusher != nil {
		flusher.Flush()
	}
}

// sendChoiceChunk writes a chunk whose fields live at the choice level
// (finish_reason, not delta) — the canonical OpenAI streaming shape.
func sendChoiceChunk(w http.ResponseWriter, flusher http.Flusher, model string, choice map[string]any) {
	chunk := map[string]any{
		"id":      "chatcmpl-x",
		"object":  "chat.completion.chunk",
		"created": time.Now().Unix(),
		"model":   model,
	}
	c := map[string]any{"index": 0}
	for k, v := range choice {
		c[k] = v
	}
	chunk["choices"] = []map[string]any{c}
	b, _ := json.Marshal(chunk)
	fmt.Fprintf(w, "data: %s\n\n", b)
	if flusher != nil {
		flusher.Flush()
	}
}

func (s *server) stream(w http.ResponseWriter, r *http.Request, req chatRequest, keyLabel string) {
	s.openStreams.Add(1)
	defer s.openStreams.Add(-1)
	flusher, _ := w.(http.Flusher)
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)

	// Streaming failure fixtures (model-name triggers, like "m-429"):
	//   m-stream-err        -> one normal chunk, then data: {"error": ...}, close
	//   m-stream-err0       -> error document as the FIRST chunk (200 + errdoc)
	//   m-stream-empty      -> stream ends immediately ([DONE], no content)
	//   m-stream-hang       -> headers + one chunk, then hold until disconnect
	//   m-stream-hang0      -> headers only (silent stream; no chunks)
	//   m-stream-slow       -> 20 chunks at 500ms each (client-abort fixture)
	//   m-slow              -> 10 chunks at 300ms each (slow-but-alive stream)
	//   m-stream-invalid    -> one good chunk, a malformed data frame, [DONE]
	//   m-stream-partial    -> good chunk, then a truncated frame, EOF
	//   m-stream-disconnect -> good chunk, then the TCP connection dies
	switch req.Model {
	case "m-stream-err0":
		// Upstream answered 200 then surfaced the failure inside the
		// stream: the first chunk IS an error document (quota phrasing
		// exercises the 429 classifier).
		fmt.Fprint(w, `data: {"error":{"message":"insufficient_quota: monthly cap hit","type":"insufficient_quota"}}`+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		return
	case "m-stream-empty":
		// Stream commits nothing: [DONE] before any payload chunk.
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		return
	case "m-stream-err":
		sendChunk(w, flusher, req.Model, deltaFor(0, "PARTIAL_OK"))
		fmt.Fprint(w, `data: {"error":{"message":"upstream boom","type":"server_error"}}`+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		return
	case "m-stream-hang":
		sendChunk(w, flusher, req.Model, deltaFor(0, "PARTIAL_OK"))
		<-r.Context().Done()
		return
	case "m-stream-hang0":
		// Stream open but silent: nothing arrives until the client or the
		// host cancels (hung-upstream fixture for the stream path).
		<-r.Context().Done()
		return
	case "m-stream-slow":
		for i := 0; i < 20; i++ {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(500 * time.Millisecond):
			}
			sendChunk(w, flusher, req.Model, deltaFor(i, fmt.Sprintf("SLOW_%d", i)))
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		return
	case "m-slow":
		for i := 0; i < 10; i++ {
			select {
			case <-r.Context().Done():
				return
			case <-time.After(300 * time.Millisecond):
			}
			sendChunk(w, flusher, req.Model, deltaFor(i, fmt.Sprintf("SLOW_%d", i)))
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		return
	case "m-stream-invalid":
		sendChunk(w, flusher, req.Model, deltaFor(0, "PARTIAL_OK"))
		fmt.Fprint(w, "data: {broken json\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		fmt.Fprint(w, "data: [DONE]\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		return
	case "m-stream-partial":
		sendChunk(w, flusher, req.Model, deltaFor(0, "PARTIAL_OK"))
		// Truncated final frame + EOF — no blank-line terminator.
		fmt.Fprint(w, `data: {"cho`)
		if flusher != nil {
			flusher.Flush()
		}
		return
	case "m-stream-disconnect":
		sendChunk(w, flusher, req.Model, deltaFor(0, "PARTIAL_OK"))
		if flusher != nil {
			flusher.Flush()
		}
		// Abrupt transport kill: RST when possible, close otherwise —
		// the client sees the stream die mid-body with no [DONE].
		if rc := http.NewResponseController(w); rc != nil {
			_ = rc.SetWriteDeadline(time.Now().Add(-time.Second))
			_, _ = w.Write([]byte("x"))
		}
		return
	}

	parts := []string{
		"UPSTREAM=" + s.name + " ",
		"KEY=" + keyLabel + " ",
		"MARKER_OK",
	}
	if req.hasToolResult() {
		parts = append(parts, " TOOL_RESULT_SEEN")
	}
	for i, p := range parts {
		sendChunk(w, flusher, req.Model, deltaFor(i, p))
	}
	// Tool-calling fixture: a request carrying tools gets a tool_calls
	// delta chunk (OpenAI streaming shape).
	if req.wantsTools() {
		chunk := map[string]any{
			"id":      "chatcmpl-x",
			"object":  "chat.completion.chunk",
			"created": time.Now().Unix(),
			"model":   req.Model,
			"choices": []map[string]any{{
				"index":         0,
				"delta":         map[string]any{"tool_calls": toolCallsFixture},
				"finish_reason": "tool_calls",
			}},
		}
		b, _ := json.Marshal(chunk)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	} else {
		// Host v8.1.4 enforces a finish_reason on openai streams before
		// [DONE]; real upstreams send it on the last content chunk. Emit
		// the canonical terminal chunk so the mock stops fabricating the
		// "stream closed before any chunk carried finish_reason" error.
		sendChoiceChunk(w, flusher, req.Model, map[string]any{
			"delta":         map[string]any{},
			"finish_reason": "stop",
		})
	}
	if streamWantsUsage(req.StreamOptions) {
		usageChunk := map[string]any{
			"id":      "chatcmpl-x",
			"object":  "chat.completion.chunk",
			"created": time.Now().Unix(),
			"model":   req.Model,
			"choices": []any{},
			"usage": map[string]any{
				"prompt_tokens":     3,
				"completion_tokens": len(parts),
				"total_tokens":      3 + len(parts),
			},
		}
		b, _ := json.Marshal(usageChunk)
		fmt.Fprintf(w, "data: %s\n\n", b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

func deltaFor(i int, content string) map[string]any {
	d := map[string]any{"content": content}
	if i == 0 {
		d["role"] = "assistant"
	}
	return d
}

func streamWantsUsage(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}
	var opts struct {
		IncludeUsage bool `json:"include_usage"`
	}
	return json.Unmarshal(raw, &opts) == nil && opts.IncludeUsage
}

func (s *server) handleChat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		// decode twice: once typed, once recorded raw
		chatRequest
	}
	raw := make([]byte, 0, 64<<10)
	buf := make([]byte, 32<<10)
	for {
		n, err := r.Body.Read(buf)
		raw = append(raw, buf[:n]...)
		if err != nil {
			break
		}
	}
	_ = json.Unmarshal(raw, &body.chatRequest)

	auth := r.Header.Get("Authorization")
	key := strings.TrimPrefix(strings.TrimSpace(auth), "Bearer ")

	status := http.StatusOK
	defer func() { s.record(r.URL.Path, auth, status, raw) }()

	if _, ok := s.keys[key]; !ok {
		status = http.StatusUnauthorized
		writeJSON(w, status, map[string]string{"error": "invalid api key"})
		return
	}
	label := s.keys[key]

	// Debug throttle: a per-key (or "all") forced status set via
	// /__debug/throttle beats everything else — used to pin a whole
	// instance's keyset on 429/5xx until cleared.
	if st := s.throttleStatus(key); st != 0 {
		status = st
		if st == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", strconv.Itoa(s.throttleRetryAfter(key)))
		}
		writeJSON(w, status, map[string]string{"error": fmt.Sprintf("mock forced status %d", st)})
		return
	}

	// Special probe models are allowed implicitly even though they are not
	// in the configured models list: m-429 throttles the request, the
	// m-stream-* models drive the streaming failure fixtures, and the
	// non-stream fixtures (m-hang/m-empty/m-status-N) never reach the
	// normal reply path.
	if !s.models[body.Model] && body.Model != "m-429" &&
		!strings.HasPrefix(body.Model, "m-stream-") &&
		body.Model != "m-hang" && body.Model != "m-empty" && body.Model != "m-slow" &&
		!strings.HasPrefix(body.Model, "m-status-") {
		status = http.StatusNotFound
		writeJSON(w, status, map[string]string{"error": "model not found: " + body.Model})
		return
	}

	// Trigger detection. Custom top-level fields may be stripped when the
	// caller translates the payload, so the reliable probe channels are the
	// model name and message-content markers, which always pass through:
	//   "__force429__"            -> throttle the key on this request
	//   "__force429_key__:<key>"  -> throttle only when <key> made the request
	trigger := body.Force429 ||
		strings.HasPrefix(body.KeyPrefix, "fail429") ||
		body.Model == "m-429" ||
		strings.Contains(string(raw), "__force429__") ||
		(body.Force429Key != "" && body.Force429Key == key) ||
		strings.Contains(string(raw), "__force429_key__:"+key)
	if s.should429(key, trigger) {
		status = http.StatusTooManyRequests
		w.Header().Set("Retry-After", "1")
		writeJSON(w, status, map[string]string{"error": "rate limited"})
		return
	}

	s.logf("chat model=%s key=%s stream=%v", body.Model, label, body.Stream)
	// m-status-N applies to stream opens too: the upstream contract
	// violation (HTTP error at request time) is identical for both.
	if body.Stream && strings.HasPrefix(body.Model, "m-status-") {
		n, _ := strconv.Atoi(strings.TrimPrefix(body.Model, "m-status-"))
		if n < 100 || n > 599 {
			n = http.StatusInternalServerError
		}
		status = n
		if n == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "1")
		}
		writeJSON(w, status, map[string]any{"error": map[string]any{
			"message": fmt.Sprintf("upstream returned %d", n),
			"type":    "server_error",
		}})
		return
	}
	if body.Stream {
		s.stream(w, r, body.chatRequest, label)
		return
	}

	// Non-streaming failure fixtures (model-name triggers):
	//   m-hang      -> accept the request, then go silent until disconnect
	//   m-empty     -> 200 with an empty body (contract violation upstream)
	//   m-status-N  -> HTTP N with an upstream error document
	switch {
	case body.Model == "m-hang":
		s.openStreams.Add(1)
		defer s.openStreams.Add(-1)
		<-r.Context().Done()
		return
	case body.Model == "m-empty":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		return
	case strings.HasPrefix(body.Model, "m-status-"):
		n, _ := strconv.Atoi(strings.TrimPrefix(body.Model, "m-status-"))
		if n < 100 || n > 599 {
			n = http.StatusInternalServerError
		}
		status = n
		if n == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "1")
		}
		writeJSON(w, status, map[string]any{"error": map[string]any{
			"message": fmt.Sprintf("upstream returned %d", n),
			"type":    "server_error",
		}})
		return
	}

	content := "UPSTREAM=" + s.name + " KEY=" + label + " MARKER_OK"
	finish := "stop"
	var messageToolCalls any
	if body.hasToolResult() {
		content += " TOOL_RESULT_SEEN"
	}
	if body.wantsTools() {
		// Tool-calling fixture: assistant responds with tool_calls.
		messageToolCalls = toolCallsFixture
		finish = "tool_calls"
	}
	message := map[string]any{
		"role":    "assistant",
		"content": content,
	}
	if messageToolCalls != nil {
		message["tool_calls"] = messageToolCalls
	}
	writeJSON(w, status, map[string]any{
		"id":      "chatcmpl-x",
		"object":  "chat.completion",
		"created": time.Now().Unix(),
		"model":   body.Model,
		"choices": []map[string]any{{
			"index":         0,
			"message":       message,
			"finish_reason": finish,
		}},
		"usage": map[string]any{
			"prompt_tokens":     3,
			"completion_tokens": 3,
			"total_tokens":      6,
		},
	})
}

// ---------------------------------------------------------------------------
// Command Code surface (CC-2): legacy /alpha/generate + provider/v1/*
// transports + the alpha billing/identity reads the commandcode adapter's
// plan/quota path performs. Contract: opencode-cmd-provider stream.ts /
// plan-summary.ts — events are `data:` frames; the legacy finish carries
// finishReason + rawFinishReason + totalUsage; "abort" ends a stream
// without a finish; plan-gate 403s arrive per-envelope.
// ---------------------------------------------------------------------------

// ccModelTrigger covers the model-name fixtures unique to the Command Code
// endpoints. The mock serves ANY model name on these endpoints (a real
// provider exposes its whole catalog, not a discovery list); cc-unknown is
// the not-found sentinel.
const ccModelUnknown = "cc-unknown"

// ccReqKey resolves the Bearer credential and enforces the checks a real
// gateway applies first — auth, then the debug throttle. On failure it
// writes the response and returns the status to record; 0 means proceed.
func (s *server) ccReqKey(w http.ResponseWriter, r *http.Request) (key, label string, status int) {
	key = strings.TrimPrefix(strings.TrimSpace(r.Header.Get("Authorization")), "Bearer ")
	if _, ok := s.keys[key]; !ok {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{
			"type": "authentication_error", "message": "invalid api key"}})
		return "", "", http.StatusUnauthorized
	}
	if st := s.throttleStatus(key); st != 0 {
		if st == http.StatusTooManyRequests {
			w.Header().Set("Retry-After", "1")
		}
		writeJSON(w, st, map[string]any{"error": map[string]any{
			"type": "server_error", "message": fmt.Sprintf("mock forced status %d", st)}})
		return "", "", st
	}
	return key, s.keys[key], 0
}

func readReqBody(r *http.Request) []byte {
	raw := make([]byte, 0, 16<<10)
	buf := make([]byte, 16<<10)
	for {
		n, err := r.Body.Read(buf)
		raw = append(raw, buf[:n]...)
		if err != nil {
			break
		}
	}
	return raw
}

// ccEvent writes one legacy/provider SSE data frame.
func ccEvent(w http.ResponseWriter, flusher http.Flusher, v any) {
	b, _ := json.Marshal(v)
	fmt.Fprintf(w, "data: %s\n\n", b)
	if flusher != nil {
		flusher.Flush()
	}
}

func sseHeaders(w http.ResponseWriter) http.Flusher {
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher, _ := w.(http.Flusher)
	return flusher
}

// ccHasPausedAssistant reports whether a provider-API request already
// carries the assistant turn a pause emitted — the PAUSED_PART marker the
// continuation re-sends (reference resume.ts withResumedAssistantTurn).
// Covers OpenAI string content and Anthropic content-block lists.
func ccHasPausedAssistant(raw json.RawMessage) bool {
	var msgs []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	}
	if json.Unmarshal(raw, &msgs) != nil {
		return false
	}
	for _, m := range msgs {
		if m.Role == "assistant" && strings.Contains(string(m.Content), "PAUSED_PART") {
			return true
		}
	}
	return false
}

// alphaGenerate serves POST /alpha/generate — the legacy CLI transport.
// Body: {params:{model,messages,...}, threadId} (model may also sit at the
// top level in leaner clients). Events: text-start/-delta/-end, finish,
// plus the finish-less {"type":"abort"} terminal.
//
// Model triggers: cc-pause (finish rawFinishReason=pause_turn once per
// threadId; the identical re-POST continues), cc-abort, cc-500,
// cc-version-gate (403 upgrade_required + minVersion), cc-unknown (404).
func (s *server) alphaGenerate(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	raw := readReqBody(r)
	status := http.StatusOK
	auth := r.Header.Get("Authorization")
	defer func() { s.record(r.URL.Path, auth, status, raw) }()

	_, label, st := s.ccReqKey(w, r)
	if st != 0 {
		status = st
		return
	}
	var body struct {
		Model    string `json:"model"`
		ThreadID string `json:"threadId"`
		Params   struct {
			Model string `json:"model"`
		} `json:"params"`
	}
	_ = json.Unmarshal(raw, &body)
	model := body.Params.Model
	if model == "" {
		model = body.Model
	}
	switch model {
	case ccModelUnknown, "":
		status = http.StatusNotFound
		writeJSON(w, status, map[string]any{"error": map[string]any{
			"type": "not_found_error", "message": "model not found: " + model}})
		return
	case "cc-500":
		status = http.StatusInternalServerError
		writeJSON(w, status, map[string]any{"error": map[string]any{
			"type": "server_error", "message": "upstream boom"}})
		return
	case "cc-version-gate":
		status = http.StatusForbidden
		writeJSON(w, status, map[string]any{"error": map[string]any{
			"code": "upgrade_required", "message": "client out of date", "minVersion": "9.9.9"}})
		return
	}

	s.openStreams.Add(1)
	defer s.openStreams.Add(-1)
	flusher := sseHeaders(w)
	usage := map[string]any{"inputTokens": 12, "outputTokens": 5}

	switch model {
	case "cc-abort":
		ccEvent(w, flusher, map[string]any{"type": "text-start", "id": "text"})
		ccEvent(w, flusher, map[string]any{"type": "text-delta", "id": "text", "text": "PARTIAL_OK"})
		ccEvent(w, flusher, map[string]any{"type": "abort"})
		return
	case "cc-pause":
		// Pause once per threadId: the same bytes re-POSTed by the
		// transport land on the already-paused thread and complete.
		thread := body.ThreadID
		if thread == "" {
			thread = string(raw)
		}
		s.mu.Lock()
		paused := s.pausedThreads[thread]
		s.pausedThreads[thread] = true
		s.mu.Unlock()
		ccEvent(w, flusher, map[string]any{"type": "text-start", "id": "text"})
		if !paused {
			ccEvent(w, flusher, map[string]any{"type": "text-delta", "id": "text", "text": "PAUSED_PART"})
			ccEvent(w, flusher, map[string]any{"type": "text-end", "id": "text"})
			ccEvent(w, flusher, map[string]any{
				"type":            "finish",
				"finishReason":    "pause_turn",
				"rawFinishReason": "pause_turn",
				"totalUsage":      usage,
			})
			return
		}
		ccEvent(w, flusher, map[string]any{"type": "text-delta", "id": "text", "text": "CONTINUED_OK"})
		ccEvent(w, flusher, map[string]any{"type": "text-end", "id": "text"})
		ccEvent(w, flusher, map[string]any{
			"type":         "finish",
			"finishReason": "stop",
			"totalUsage":   usage,
		})
		return
	}

	parts := []string{"UPSTREAM=" + s.name + " ", "KEY=" + label + " ", "MARKER_OK"}
	ccEvent(w, flusher, map[string]any{"type": "text-start", "id": "text"})
	for _, p := range parts {
		ccEvent(w, flusher, map[string]any{"type": "text-delta", "id": "text", "text": p})
	}
	ccEvent(w, flusher, map[string]any{"type": "text-end", "id": "text"})
	ccEvent(w, flusher, map[string]any{
		"type":         "finish",
		"finishReason": "stop",
		"totalUsage":   usage,
	})
}

// ccGoPlan reports whether the mock's current plan is the "go" family —
// Go accounts have no Provider API access (the real plan gate). Covers
// the live-verified individual-go-v1 SKU too.
func (s *server) ccGoPlan() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ccPlan == "go" || s.ccPlan == "individual-go" || s.ccPlan == "individual-go-v1"
}

// ccUpgradeGate writes the plan-gate 403 in the calling endpoint's own
// envelope (issue #175 in the reference: chat/completions carries
// error.code, messages carries the Anthropic permission_error shape).
func ccUpgradeGate(w http.ResponseWriter, anthropic bool) {
	if anthropic {
		writeJSON(w, http.StatusForbidden, map[string]any{
			"type": "error",
			"error": map[string]any{
				"type":    "permission_error",
				"message": "Your Go plan doesn't include API access. Upgrade to Provider or higher.",
			},
		})
		return
	}
	writeJSON(w, http.StatusForbidden, map[string]any{
		"error": map[string]any{
			"code":    "upgrade_required",
			"message": "Your plan doesn't include API access. Upgrade to Provider or higher.",
			"type":    "permission_error",
		},
	})
}

// providerChatCompletions serves POST /provider/v1/chat/completions —
// standard OpenAI chat.completion chunks (usage rides a trailing
// choices:[] chunk) plus the plan-gate/pause/abort fixtures.
func (s *server) providerChatCompletions(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	raw := readReqBody(r)
	status := http.StatusOK
	auth := r.Header.Get("Authorization")
	defer func() { s.record(r.URL.Path, auth, status, raw) }()

	_, label, st := s.ccReqKey(w, r)
	if st != 0 {
		status = st
		return
	}
	var req chatRequest
	_ = json.Unmarshal(raw, &req)
	model := req.Model
	if model == "cc-gated" || s.ccGoPlan() {
		status = http.StatusForbidden
		ccUpgradeGate(w, false)
		return
	}
	switch model {
	case ccModelUnknown, "":
		status = http.StatusNotFound
		writeJSON(w, status, map[string]any{"error": map[string]any{
			"type": "invalid_request_error", "message": "model not found: " + model}})
		return
	case "cc-500":
		status = http.StatusInternalServerError
		writeJSON(w, status, map[string]any{"error": map[string]any{
			"type": "server_error", "message": "upstream boom"}})
		return
	}

	s.openStreams.Add(1)
	defer s.openStreams.Add(-1)

	content := "UPSTREAM=" + s.name + " KEY=" + label + " MARKER_OK"
	finishReason := "stop"
	if model == "cc-pause" && !ccHasPausedAssistant(mustMarshal(req.Messages)) {
		content = "PAUSED_PART"
		finishReason = "pause_turn"
	} else if model == "cc-pause" {
		content = "CONTINUED_OK"
	}

	if !req.Stream {
		writeJSON(w, http.StatusOK, map[string]any{
			"id": "chatcmpl-cc", "object": "chat.completion",
			"created": time.Now().Unix(), "model": model,
			"choices": []map[string]any{{
				"index":         0,
				"message":       map[string]any{"role": "assistant", "content": content},
				"finish_reason": finishReason,
			}},
			"usage": map[string]any{"prompt_tokens": 4, "completion_tokens": 2, "total_tokens": 6},
		})
		return
	}

	flusher := sseHeaders(w)
	if model == "cc-abort" {
		sendChunk(w, flusher, model, deltaFor(0, "PARTIAL_OK"))
		fmt.Fprint(w, `data: {"error":{"message":"upstream aborted","type":"server_error"}}`+"\n\n")
		if flusher != nil {
			flusher.Flush()
		}
		return
	}
	sendChunk(w, flusher, model, deltaFor(0, content))
	sendChoiceChunk(w, flusher, model, map[string]any{"finish_reason": finishReason})
	// Usage rides the trailing choices:[] chunk (OpenAI streaming shape).
	b, _ := json.Marshal(map[string]any{
		"id": "chatcmpl-cc", "object": "chat.completion.chunk",
		"created": time.Now().Unix(), "model": model,
		"choices": []any{},
		"usage":   map[string]any{"prompt_tokens": 4, "completion_tokens": 2, "total_tokens": 6},
	})
	fmt.Fprintf(w, "data: %s\n\n", b)
	fmt.Fprint(w, "data: [DONE]\n\n")
	if flusher != nil {
		flusher.Flush()
	}
}

// providerMessages serves POST /provider/v1/messages — Anthropic SSE
// (event: lines + content_block lifecycle) and the non-stream message
// document. cc-pause reports stop_reason=pause_turn until the request
// carries the PAUSED_PART assistant turn.
func (s *server) providerMessages(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	raw := readReqBody(r)
	status := http.StatusOK
	auth := r.Header.Get("Authorization")
	defer func() { s.record(r.URL.Path, auth, status, raw) }()

	_, label, st := s.ccReqKey(w, r)
	if st != 0 {
		status = st
		return
	}
	var body struct {
		Model    string          `json:"model"`
		Stream   bool            `json:"stream"`
		Messages json.RawMessage `json:"messages"`
	}
	_ = json.Unmarshal(raw, &body)
	model := body.Model
	if model == "cc-gated" || s.ccGoPlan() {
		status = http.StatusForbidden
		ccUpgradeGate(w, true)
		return
	}
	switch model {
	case ccModelUnknown, "":
		status = http.StatusNotFound
		writeJSON(w, status, map[string]any{"type": "error", "error": map[string]any{
			"type": "not_found_error", "message": "model not found: " + model}})
		return
	case "cc-500":
		status = http.StatusInternalServerError
		writeJSON(w, status, map[string]any{"type": "error", "error": map[string]any{
			"type": "api_error", "message": "upstream boom"}})
		return
	}

	s.openStreams.Add(1)
	defer s.openStreams.Add(-1)

	content := "UPSTREAM=" + s.name + " KEY=" + label + " MARKER_OK"
	stopReason := "end_turn"
	if model == "cc-pause" && !ccHasPausedAssistant(body.Messages) {
		content = "PAUSED_PART"
		stopReason = "pause_turn"
	} else if model == "cc-pause" {
		content = "CONTINUED_OK"
	}

	if !body.Stream {
		writeJSON(w, http.StatusOK, map[string]any{
			"id": "msg_cc", "type": "message", "role": "assistant",
			"model":       model,
			"content":     []map[string]any{{"type": "text", "text": content}},
			"stop_reason": stopReason,
			"usage":       map[string]any{"input_tokens": 4, "output_tokens": 2},
		})
		return
	}

	flusher := sseHeaders(w)
	emit := func(event string, v any) {
		b, _ := json.Marshal(v)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", event, b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	emit("message_start", map[string]any{
		"type": "message_start",
		"message": map[string]any{
			"id": "msg_cc", "type": "message", "role": "assistant", "model": model,
			"content": []any{}, "usage": map[string]any{"input_tokens": 4, "output_tokens": 0},
		},
	})
	emit("content_block_start", map[string]any{
		"type":          "content_block_start",
		"index":         0,
		"content_block": map[string]any{"type": "text", "text": ""},
	})
	if model == "cc-abort" {
		emit("content_block_delta", map[string]any{
			"type": "content_block_delta", "index": 0,
			"delta": map[string]any{"type": "text_delta", "text": "PARTIAL_OK"},
		})
		emit("error", map[string]any{"type": "error", "error": map[string]any{
			"type": "api_error", "message": "upstream aborted"}})
		return
	}
	emit("content_block_delta", map[string]any{
		"type": "content_block_delta", "index": 0,
		"delta": map[string]any{"type": "text_delta", "text": content},
	})
	emit("content_block_stop", map[string]any{"type": "content_block_stop", "index": 0})
	emit("message_delta", map[string]any{
		"type":  "message_delta",
		"delta": map[string]any{"stop_reason": stopReason},
		"usage": map[string]any{"output_tokens": 2},
	})
	emit("message_stop", map[string]any{"type": "message_stop"})
}

func mustMarshal(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

// ---- Command Code alpha account/billing reads --------------------------------

// alphaWhoami serves GET /alpha/whoami[?limits=1] in the live-verified
// shape (2026-10): user + org:null (a personal account — org-scoped
// billing reads stay unscoped); planId deliberately absent (the plan
// comes from billing subscriptions).
func (s *server) alphaWhoami(w http.ResponseWriter, r *http.Request) {
	status := http.StatusOK
	auth := r.Header.Get("Authorization")
	defer func() { s.record(r.URL.Path, auth, status, nil) }()
	if _, _, st := s.ccReqKey(w, r); st != 0 {
		status = st
		return
	}
	doc := map[string]any{
		"success": true,
		"user":    map[string]any{"id": "u_mock_1", "userName": "poc-cc-user"},
		"org":     nil,
	}
	if r.URL.Query().Get("limits") == "1" {
		doc["limits"] = map[string]any{
			"limited":  false,
			"fiveHour": map[string]any{"used": 1.5, "cap": 50, "resetAt": s.started.Add(5 * time.Hour).UnixMilli()},
			"weekly":   map[string]any{"used": 6, "cap": 300, "resetAt": s.started.Add(6 * 24 * time.Hour).UnixMilli()},
		}
	}
	writeJSON(w, status, doc)
}

// alphaBillingSubscriptions serves GET /alpha/billing/subscriptions in
// the live-verified CLI envelope (2026-10): {success, data:{id, status,
// userId, orgId, priceId, quantity, cancelAtPeriodEnd,
// currentPeriodStart/End, planId}} — data is a single subscription
// record, orgId null on a personal account.
func (s *server) alphaBillingSubscriptions(w http.ResponseWriter, r *http.Request) {
	status := http.StatusOK
	auth := r.Header.Get("Authorization")
	defer func() { s.record(r.URL.Path, auth, status, nil) }()
	if _, _, st := s.ccReqKey(w, r); st != 0 {
		status = st
		return
	}
	s.mu.Lock()
	plan := s.ccPlan
	s.mu.Unlock()
	writeJSON(w, status, map[string]any{
		"success": true,
		"data": map[string]any{
			"id":                 "sub_mock_1",
			"status":             "active",
			"userId":             "u_mock_1",
			"orgId":              nil,
			"priceId":            "price_mock_go",
			"quantity":           1,
			"cancelAtPeriodEnd":  false,
			"currentPeriodStart": "2026-10-01T00:00:00Z",
			"currentPeriodEnd":   "2026-11-01T00:00:00Z",
			"planId":             plan,
		},
	})
}

// alphaBillingCredits serves GET /alpha/billing/credits in the
// live-verified shape (2026-10): {credits:{monthlyCredits,
// purchasedCredits, freeCredits, belowThreshold, creditThreshold},
// windowLimits:{limited,fiveHour,weekly}, sandboxAccess} — planId is
// NOT present on live Go accounts (the plan comes from subscriptions;
// a credits.planId entry would only mask a subscriptions regression).
func (s *server) alphaBillingCredits(w http.ResponseWriter, r *http.Request) {
	status := http.StatusOK
	auth := r.Header.Get("Authorization")
	defer func() { s.record(r.URL.Path, auth, status, nil) }()
	if _, _, st := s.ccReqKey(w, r); st != 0 {
		status = st
		return
	}
	writeJSON(w, status, map[string]any{
		"success": true,
		"credits": map[string]any{
			"monthlyCredits":   400,
			"remainingMonthly": 317.5,
			"purchasedCredits": 0,
			"freeCredits":      0,
			"belowThreshold":   false,
			"creditThreshold":  0,
		},
		"windowLimits": map[string]any{
			"limited":  false,
			"fiveHour": map[string]any{"used": 1.5, "cap": 50, "resetAt": s.started.Add(5 * time.Hour).UnixMilli()},
			"weekly":   map[string]any{"used": 6, "cap": 300, "resetAt": s.started.Add(6 * 24 * time.Hour).UnixMilli()},
		},
		"sandboxAccess": false,
	})
}

// alphaUsageSummary serves GET /alpha/usage/summary: cycle totals in the
// flat shape parseTotals reads (success flag present; totals optional
// upstream but always populated here).
func (s *server) alphaUsageSummary(w http.ResponseWriter, r *http.Request) {
	status := http.StatusOK
	auth := r.Header.Get("Authorization")
	defer func() { s.record(r.URL.Path, auth, status, nil) }()
	if _, _, st := s.ccReqKey(w, r); st != 0 {
		status = st
		return
	}
	writeJSON(w, status, map[string]any{
		"success":             true,
		"periodBasis":         "billing-period",
		"totalCount":          137,
		"totalTokensIn":       550000,
		"totalTokensOut":      89000,
		"totalTokens":         639000,
		"totalCost":           12.34,
		"totalMonthlyCredits": 82.5,
	})
}

func splitCSV(s string) []string {
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func main() {
	var (
		name       = flag.String("name", "mock-upstream", "instance name used in response markers")
		addr       = flag.String("addr", "", "listen address (overrides -port)")
		port       = flag.Int("port", 9901, "listen port when -addr is empty")
		keysCSV    = flag.String("keys", "oc-key-1", "comma-separated valid API keys")
		modelsCSV  = flag.String("models", "m1", "comma-separated model IDs")
		hiddenCSV  = flag.String("hidden-models", "", "comma-separated servable models NOT advertised by /v1/models + /api/tags")
		v1OnlyCSV  = flag.String("v1-models", "", "comma-separated models advertised ONLY by /v1/models")
		tagOnlyCSV = flag.String("tag-models", "", "comma-separated models advertised ONLY by /api/tags")
	)
	flag.Parse()

	listen := *addr
	if listen == "" {
		listen = fmt.Sprintf("127.0.0.1:%d", *port)
	}

	s := &server{
		name:          *name,
		keys:          map[string]string{},
		models:        map[string]bool{},
		hidden:        map[string]bool{},
		caps:          map[string][]string{},
		fired:         map[string]bool{},
		throttle:      map[string]int{},
		throttleRetry: map[string]int{},
		balanceCalls:  map[string]int{},
		v1Only:        map[string]bool{},
		tagOnly:       map[string]bool{},
		pausedThreads: map[string]bool{},
		// Default account plan: the live-verified Go SKU — this is what
		// production actually returns, so the hub's plan resolution is
		// exercised against the real (new, previously unknown) planId.
		ccPlan:  "individual-go-v1",
		started: time.Now(),
	}
	for _, k := range splitCSV(*keysCSV) {
		s.keys[k] = maskKey(k)
	}
	for _, m := range splitCSV(*modelsCSV) {
		s.models[m] = true
	}
	for _, m := range splitCSV(*hiddenCSV) {
		s.models[m] = true
		s.hidden[m] = true
	}
	for _, m := range splitCSV(*v1OnlyCSV) {
		s.models[m] = true
		s.v1Only[m] = true
	}
	for _, m := range splitCSV(*tagOnlyCSV) {
		s.models[m] = true
		s.tagOnly[m] = true
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/healthz", s.handleHealthz)
	mux.HandleFunc("/v1/chat/completions", s.handleChat)
	mux.HandleFunc("/v1/models", s.handleModels)
	// Command Code surfaces (CC-2): legacy alpha transport + provider
	// API + billing/identity reads.
	mux.HandleFunc("/alpha/generate", s.alphaGenerate)
	mux.HandleFunc("/alpha/whoami", s.alphaWhoami)
	mux.HandleFunc("/alpha/billing/subscriptions", s.alphaBillingSubscriptions)
	mux.HandleFunc("/alpha/billing/credits", s.alphaBillingCredits)
	mux.HandleFunc("/alpha/usage/summary", s.alphaUsageSummary)
	mux.HandleFunc("/provider/v1/chat/completions", s.providerChatCompletions)
	mux.HandleFunc("/provider/v1/messages", s.providerMessages)
	mux.HandleFunc("/api/tags", s.handleTags)
	mux.HandleFunc("/api/show", s.handleShow)
	mux.HandleFunc("/api/balance", s.handleBalance)
	mux.HandleFunc("/api/usage", s.handleUsage)
	mux.HandleFunc("/__debug/requests", s.handleDebugRequests)
	mux.HandleFunc("/__debug/reset", s.handleDebugReset)
	mux.HandleFunc("/__debug/add_model", s.handleDebugAddModel)
	mux.HandleFunc("/__debug/remove_model", s.handleDebugRemoveModel)
	mux.HandleFunc("/__debug/add_key", s.handleDebugAddKey)
	mux.HandleFunc("/__debug/open_streams", s.handleDebugOpenStreams)
	mux.HandleFunc("/__debug/balance_calls", s.handleDebugBalanceCalls)
	mux.HandleFunc("/__debug/throttle", s.handleDebugThrottle)
	mux.HandleFunc("/__debug/v1_models", s.handleDebugV1Models)
	mux.HandleFunc("/__debug/cc_plan", s.handleDebugCCPlan)

	ln, err := net.Listen("tcp", listen)
	if err != nil {
		log.Fatalf("[%s] listen %s: %v", *name, listen, err)
	}
	s.logf("listening on %s keys=%d models=%v", listen, len(s.keys), s.models)
	if err := http.Serve(ln, mux); err != nil {
		log.Fatalf("[%s] serve: %v", *name, err)
	}
}

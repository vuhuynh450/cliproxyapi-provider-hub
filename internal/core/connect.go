package core

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/auth"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/core/config"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/management"
	"github.com/vuhuynh450/cliproxyapi-provider-hub/internal/providers"
)

// Command Code browser connect flow (task CC-2): a short-lived loopback
// HTTP listener receives the browser callback carrying the user's apiKey,
// then the credential is persisted unsigned (TrustAdHoc — a signed file
// for a key outside the config keyset would be pruned by reconcile) and
// the catalog is pushed so the host re-runs model.for_auth for the key.

const (
	ccConnectPortBase  = 5959
	ccConnectPortRange = 10
	ccCallbackMaxBody  = 64 * 1024
	ccKeyPrefix        = "user_"
	ccKeyMaxLen        = 512
	ccLabelMax         = 32
	ccStateBytes       = 32
	ccPlanTimeout      = 10 * time.Second
)

// ccConnectTTL is the connect-window lifetime. A var so tests can shorten
// it for the expiry path.
var ccConnectTTL = 5 * time.Minute

// ccCallbackOrigins allowlists browser origins permitted to POST the
// callback; the loopback listener itself only binds 127.0.0.1.
var ccCallbackOrigins = map[string]bool{
	"https://commandcode.ai":         true,
	"https://staging.commandcode.ai": true,
	"http://localhost:3000":          true,
	"http://127.0.0.1:3000":          true,
}

// ccPlanAliases mirrors the reference plans.ts PLAN_ALIASES table: ids the
// Command Code API/CLI return (billing subscriptions `planId`, CLI flags,
// env pins) mapped onto the plan vocabulary the UI consumes. Unknown ids
// normalize to nothing — never guessed, never defaulted.
var ccPlanAliases = map[string]string{
	"go": "go", "individual-go": "go",
	"goat": "goat", "individual-goat": "goat",
	"pro": "pro", "individual-pro-v1": "pro",
	"prolegacy": "prolegacy", "pro-legacy": "prolegacy",
	"pro legacy": "prolegacy", "individual-pro": "prolegacy",
	"max": "max", "max10": "max", "max-10x": "max", "max 10x": "max",
	"individual-max": "max",
	"max20":          "max20", "max-20x": "max20", "max 20x": "max20",
	"individual-ultra": "max20", "ultra": "max20",
	"teampro": "teampro", "team-pro": "teampro", "team pro": "teampro",
	"teams-pro": "teampro",
	"provider":  "provider", "individual-provider": "provider",
}

// ccPlanBearingStatuses are the subscription statuses that still identify
// a plan (reference PLAN_BEARING_SUBSCRIPTION_STATUSES).
var ccPlanBearingStatuses = map[string]bool{
	"active": true, "trialing": true, "past_due": true,
}

// ccSession is one in-flight (or finished) browser connect attempt.
// Sessions are kept after the listener closes so connect-status can
// report connected/expired/error instead of a bare idle.
type ccSession struct {
	instID    string
	port      int
	state     string
	expiresAt time.Time

	mu     sync.Mutex
	status string // waiting | connected | expired | error | cancelled
	detail string
	srv    *http.Server
	timer  *time.Timer
	closed bool
}

func (s *ccSession) snapshot() (status, detail string, expires time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.status, s.detail, s.expiresAt
}

// finish closes the listener once and records the terminal status. The
// shutdown is graceful and asynchronous: finish is also called inside the
// /callback handler itself, where a hard Close would sever the in-flight
// response before it flushes (client sees EOF).
func (s *ccSession) finish(status, detail string) {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return
	}
	s.closed = true
	s.status = status
	s.detail = detail
	if s.timer != nil {
		s.timer.Stop()
	}
	srv := s.srv
	s.mu.Unlock()
	if srv != nil {
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			defer cancel()
			_ = srv.Shutdown(ctx)
		}()
	}
}

// ---- management.Backend surface -------------------------------------------

// ConnectInstance starts (or reuses) the loopback callback listener for a
// commandcode instance and returns {authorize_url, expires_at}. A second
// connect while a session is still waiting reuses it (same URL + expiry)
// instead of failing 409 — the state is identical either way and the UI
// can simply re-open the browser tab.
func (s *Service) ConnectInstance(ctx context.Context, id string) (map[string]any, error) {
	_ = ctx // the listener's lifetime is TTL/session-bound, not request-bound
	snap := s.current()
	inst := snap.Config.Instances[id]
	if inst == nil {
		return nil, management.Err(http.StatusNotFound, "not_found", "instance "+id+" not found")
	}
	if inst.Adapter != config.AdapterCommandCode {
		return nil, management.Err(http.StatusBadRequest, "unsupported_adapter",
			fmt.Sprintf("connect is only supported for the %s adapter", config.AdapterCommandCode))
	}

	s.connMu.Lock()
	defer s.connMu.Unlock()

	if prev := s.connections[id]; prev != nil {
		st, _, exp := prev.snapshot()
		if st == "waiting" && time.Now().Before(exp) {
			return map[string]any{
				"authorize_url": ccAuthorizeURL(prev.port, prev.state),
				"expires_at":    exp.UTC().Format(time.RFC3339),
			}, nil
		}
	}

	sess, err := s.startConnectSession(inst)
	if err != nil {
		return nil, management.Err(http.StatusServiceUnavailable, "listener_failed", err.Error())
	}
	s.connections[id] = sess
	return map[string]any{
		"authorize_url": ccAuthorizeURL(sess.port, sess.state),
		"expires_at":    sess.expiresAt.UTC().Format(time.RFC3339),
	}, nil
}

// DisconnectInstance removes the instance's ad-hoc (unsigned, key not in
// the config keyset) credential files — config-keyed files are never
// touched — and cancels a waiting session. 404 when no connect credential
// exists.
func (s *Service) DisconnectInstance(id string) (map[string]any, error) {
	inst := s.current().Config.Instances[id]
	if inst == nil {
		return nil, management.Err(http.StatusNotFound, "not_found", "instance "+id+" not found")
	}
	// Same adapter gate as ConnectInstance/ConnectInstanceStatus: a
	// non-commandcode instance must never reach the auth-dir scan that
	// deletes credential files.
	if inst.Adapter != config.AdapterCommandCode {
		return nil, management.Err(http.StatusBadRequest, "unsupported_adapter",
			fmt.Sprintf("disconnect is only supported for the %s adapter", config.AdapterCommandCode))
	}

	s.connMu.Lock()
	if sess := s.connections[id]; sess != nil {
		if st, _, _ := sess.snapshot(); st == "waiting" {
			sess.finish("cancelled", "")
		}
		// A disconnect ends the lifecycle: a stale "connected"/"error"
		// record must not outlive the credential it describes — status
		// then derives from the filesystem (ad-hoc file present or not).
		delete(s.connections, id)
	}
	s.connMu.Unlock()

	removed := s.removeAdHocAuthsForInstance(inst)
	if removed == 0 {
		return nil, management.Err(http.StatusNotFound, "no_credential", "no connect credential for instance "+id)
	}
	// The credential is gone — drop the session record so connect-status
	// stops reporting a stale "connected".
	s.connMu.Lock()
	delete(s.connections, id)
	s.connMu.Unlock()
	s.pushCatalogModels(id) // remaining files bump catalog_rev
	return map[string]any{"id": id, "connected": false}, nil
}

// ConnectInstanceStatus reports the connect session state:
// idle | waiting | connected | expired | error.
func (s *Service) ConnectInstanceStatus(id string) (map[string]any, error) {
	inst := s.current().Config.Instances[id]
	if inst == nil {
		return nil, management.Err(http.StatusNotFound, "not_found", "instance "+id+" not found")
	}
	if inst.Adapter != config.AdapterCommandCode {
		return map[string]any{"state": "idle"}, nil
	}

	s.connMu.Lock()
	sess := s.connections[id]
	s.connMu.Unlock()

	if sess != nil {
		st, detail, exp := sess.snapshot()
		switch st {
		case "waiting":
			if time.Now().Before(exp) {
				return map[string]any{"state": "waiting"}, nil
			}
			return map[string]any{"state": "expired", "detail": "connect window elapsed"}, nil
		case "cancelled":
			return map[string]any{"state": "idle"}, nil
		case "connected":
			return map[string]any{"state": "connected"}, nil
		default: // expired | error
			out := map[string]any{"state": st}
			if detail != "" {
				out["detail"] = detail
			}
			return out, nil
		}
	}

	// No session on record: a still-present ad-hoc credential (e.g. after
	// a plugin restart) still means connected.
	if s.ccCredentialDocs(inst) != nil {
		return map[string]any{"state": "connected"}, nil
	}
	return map[string]any{"state": "idle"}, nil
}

// cancelConnectSessions finishes waiting sessions whose instance vanished
// from the effective config or became disabled — a connect callback can
// never save a credential for an instance that no longer exists.
// Caller may hold mgmtMu (applyEffective); sessions lock independently.
func (s *Service) cancelConnectSessions(cfg config.Config) {
	s.connMu.Lock()
	defer s.connMu.Unlock()
	for id, sess := range s.connections {
		st, _, _ := sess.snapshot()
		if st != "waiting" {
			continue
		}
		inst := cfg.Instances[id]
		if inst == nil || inst.Disabled {
			sess.finish("cancelled", "")
		}
	}
}

func ccAuthorizeURL(port int, state string) string {
	return fmt.Sprintf("https://commandcode.ai/studio/auth/cli?callback=http://127.0.0.1:%d/callback&state=%s", port, state)
}

// ---- listener ---------------------------------------------------------------

// startConnectSession binds the next free loopback port (5959 + up to 10)
// and serves the one-shot /callback handler until finish() or the TTL
// timer fires. Never logs key material.
func (s *Service) startConnectSession(inst *config.Instance) (*ccSession, error) {
	state, err := ccRandomState()
	if err != nil {
		return nil, err
	}
	var ln net.Listener
	port := 0
	for p := ccConnectPortBase; p < ccConnectPortBase+ccConnectPortRange; p++ {
		l, err := net.Listen("tcp4", fmt.Sprintf("127.0.0.1:%d", p))
		if err == nil {
			ln, port = l, p
			break
		}
	}
	if ln == nil {
		return nil, errors.New("no free loopback port in 5959..5968")
	}

	sess := &ccSession{
		instID:    inst.ID,
		port:      port,
		state:     state,
		expiresAt: time.Now().Add(ccConnectTTL),
		status:    "waiting",
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/callback", s.ccCallbackHandler(inst, sess))
	sess.srv = &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	sess.timer = time.AfterFunc(ccConnectTTL, func() {
		sess.finish("expired", "connect window elapsed")
	})
	go func() {
		if err := sess.srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			sess.finish("error", "listener failed")
		}
	}()
	s.logf("info", "provider-hub: connect listener for %s on 127.0.0.1:%d (ttl %s)", inst.ID, port, ccConnectTTL)
	return sess, nil
}

func ccRandomState() (string, error) {
	buf := make([]byte, ccStateBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("connect: state rand: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(buf), nil
}

// ccCallbackBody is the browser→loopback payload; Error carries a
// provider-side failure (user declined etc.).
type ccCallbackBody struct {
	APIKey   string `json:"apiKey"`
	State    string `json:"state"`
	UserID   string `json:"userId"`
	UserName string `json:"userName"`
	KeyName  string `json:"keyName"`
	Error    string `json:"error"`
}

func (s *Service) ccCallbackHandler(inst *config.Instance, sess *ccSession) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" {
			if !ccCallbackOrigins[origin] {
				http.Error(w, "origin not allowed", http.StatusForbidden)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Private-Network", "true")
		}
		switch r.Method {
		case http.MethodOptions:
			w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
			w.WriteHeader(http.StatusNoContent)
			return
		case http.MethodPost:
		default:
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}

		body, err := io.ReadAll(io.LimitReader(r.Body, ccCallbackMaxBody+1))
		if err != nil || len(body) > ccCallbackMaxBody {
			http.Error(w, "body too large", http.StatusRequestEntityTooLarge)
			return
		}
		var cb ccCallbackBody
		if err := json.Unmarshal(body, &cb); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		if cb.Error != "" {
			sess.finish("error", "provider returned an error")
			ccJSON(w, http.StatusOK, map[string]any{"success": true})
			return
		}
		if cb.State == "" || cb.State != sess.state {
			http.Error(w, "state mismatch", http.StatusBadRequest)
			return
		}
		if !ccValidKey(cb.APIKey) {
			http.Error(w, "invalid apiKey", http.StatusBadRequest)
			return
		}
		if strings.TrimSpace(cb.UserID) == "" || strings.TrimSpace(cb.KeyName) == "" {
			http.Error(w, "missing fields", http.StatusBadRequest)
			return
		}
		if err := s.ccSaveCredential(r.Context(), inst, cb); err != nil {
			// Keep the session alive so the browser callback can be retried.
			s.logf("warn", "provider-hub: connect credential save failed for %s: %v", inst.ID, err)
			http.Error(w, "credential save failed", http.StatusInternalServerError)
			return
		}
		sess.finish("connected", "")
		s.logf("info", "provider-hub: connect credential saved for %s (%s)", inst.ID, auth.MaskKey(cb.APIKey))
		ccJSON(w, http.StatusOK, map[string]any{"success": true})
	}
}

func ccJSON(w http.ResponseWriter, status int, doc map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(doc)
}

// ccValidKey enforces the apiKey shape: user_* prefix, bounded length, no
// whitespace (it must never carry line breaks into files or logs).
func ccValidKey(key string) bool {
	if !strings.HasPrefix(key, ccKeyPrefix) || len(key) > ccKeyMaxLen {
		return false
	}
	return strings.IndexFunc(key, func(r rune) bool {
		return r == ' ' || r == '\t' || r == '\r' || r == '\n'
	}) < 0
}

// ccSaveCredential persists the connect credential unsigned (ad-hoc trust
// channel) as a raw map so commandcode extras survive the re-save paths
// (pushSweep/rewriteInstanceFiles preserve unknown fields). Saves through
// host.auth.save like minted credentials, then pushes the catalog so the
// host re-runs model.for_auth for the new key's models.
func (s *Service) ccSaveCredential(ctx context.Context, inst *config.Instance, cb ccCallbackBody) error {
	label := strings.TrimSpace(cb.KeyName)
	if len(label) > ccLabelMax {
		label = label[:ccLabelMax]
	}
	name := label
	if name == "" {
		name = inst.ID + "/" + auth.MaskKey(cb.APIKey)
	}

	plan, planErr := s.ccPlanLookup(ctx, inst, cb.APIKey)

	doc := map[string]any{
		"type":            auth.ProviderID,
		"kind":            auth.ProviderID,
		"instance":        inst.ID,
		"upstream_key":    cb.APIKey,
		"name":            name,
		"cc_user_id":      strings.TrimSpace(cb.UserID),
		"cc_user_name":    strings.TrimSpace(cb.UserName),
		"cc_key_name":     label,
		"cc_connected_at": time.Now().UTC().Format(time.RFC3339),
	}
	if plan != "" {
		doc["cc_plan"] = plan
	}
	if planErr != "" {
		doc["cc_plan_error"] = planErr
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	savedPath, err := s.host.AuthSave(auth.FileName(inst.ID, cb.APIKey), raw)
	if err != nil {
		return err
	}
	s.sec.NoteAuthDir(savedPath)
	s.pushCatalogModels(inst.ID)
	return nil
}

// ccPlanLookup fetches the account plan once at connect time via the
// adapter's Balancer hook (CC-1) and normalizes it through the plan alias
// table. Failures produce a clean plan_error code, never log spew.
func (s *Service) ccPlanLookup(ctx context.Context, inst *config.Instance, key string) (plan, planErr string) {
	balancer, ok := providers.Lookup(inst.Adapter).(providers.Balancer)
	if !ok || balancer == nil {
		return "", "adapter_unavailable"
	}
	callCtx := ctx
	if callCtx == nil {
		callCtx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(callCtx, ccPlanTimeout)
	defer cancel()
	raw, err := balancer.Balance(callCtx, s.exec.Upstream, inst, key)
	if err != nil {
		return "", "fetch_failed"
	}
	planID := ccPlanIDFromBalance(raw)
	if planID == "" {
		return "", "no_plan"
	}
	if alias, ok := ccPlanAliases[strings.ToLower(planID)]; ok {
		return alias, ""
	}
	return "", "no_plan" // unknown planId — never guessed
}

// ccPlanIDFromBalance extracts a plan-bearing subscription's planId from
// the adapter's raw balance document. Shape tolerance mirrors the
// reference plan-summary ladder: subscriptions may sit at the top level
// or nested under whoami/billing, as a list or the CLI's
// {data:{planId,status}} envelope (status-gated); credits.credits.planId
// is the fallback leg; a bare top-level planId/plan_id/plan is accepted
// last. Unknown or absent ids resolve to "" — never guessed.
func ccPlanIDFromBalance(raw json.RawMessage) string {
	var doc map[string]any
	if len(raw) == 0 || json.Unmarshal(raw, &doc) != nil {
		return ""
	}
	if id := ccPlanIDFromSubs(doc["subscriptions"]); id != "" {
		return id
	}
	for _, nest := range []string{"whoami", "billing"} {
		if sub, ok := doc[nest].(map[string]any); ok {
			if id := ccPlanIDFromSubs(sub["subscriptions"]); id != "" {
				return id
			}
		}
	}
	if cr, ok := doc["credits"].(map[string]any); ok {
		if inner, ok := cr["credits"].(map[string]any); ok {
			for _, k := range []string{"planId", "plan_id", "plan"} {
				if v, ok := inner[k].(string); ok && v != "" {
					return v
				}
			}
		}
	}
	for _, k := range []string{"planId", "plan_id", "plan"} {
		if v, ok := doc[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

// ccPlanIDFromSubs reads a subscriptions field in either wire form: a
// list of subscription objects, or the CLI's single-object form under
// data ({data:{planId,status}} — or a data list). Every object read is
// status-gated to the plan-bearing set.
func ccPlanIDFromSubs(v any) string {
	switch t := v.(type) {
	case []any:
		for _, item := range t {
			if id := ccPlanIDFromSubObject(item); id != "" {
				return id
			}
		}
	case map[string]any:
		if data, ok := t["data"]; ok {
			return ccPlanIDFromSubs(data)
		}
		return ccPlanIDFromSubObject(t)
	}
	return ""
}

// ccPlanIDFromSubObject reads planId/plan_id/plan off one subscription
// object whose status still identifies a plan (active/trialing/
// past_due); any other status resolves to nothing.
func ccPlanIDFromSubObject(v any) string {
	m, ok := v.(map[string]any)
	if !ok {
		return ""
	}
	status, _ := m["status"].(string)
	if !ccPlanBearingStatuses[strings.ToLower(status)] {
		return ""
	}
	for _, k := range []string{"planId", "plan_id", "plan"} {
		if id, ok := m[k].(string); ok && id != "" {
			return id
		}
	}
	return ""
}

// ---- ad-hoc credential files ------------------------------------------------

// ccAdHocFiles lists the instance's connect credential files: provider-hub
// docs that are unsigned AND whose key is not bound to ANY configured
// instance's keyset — i.e. exactly what Classify reports as TrustAdHoc.
// The guards re-apply the save/load contract (auth.IsOurs marker + the
// cross-instance foreign-key check from Classify), so a foreign file that
// merely claims this instance is neither counted nor deleted — disconnect
// then answers the safe 404 "no_credential" (M2 fix-back).
func (s *Service) ccAdHocFiles(inst *config.Instance) []ccCredFile {
	if s.host == nil {
		return nil
	}
	entries, err := s.host.AuthList()
	if err != nil {
		return nil
	}
	instances := s.current().Config.Instances
	var out []ccCredFile
	for _, e := range entries {
		if !strings.HasPrefix(e.Name, auth.ProviderID+"-") || !strings.HasSuffix(e.Name, ".json") || e.Path == "" {
			continue
		}
		raw, err := readFile(e.Path)
		if err != nil {
			continue
		}
		// Not a provider-hub credential document at all — never ours to
		// count or delete (same guard reconcile applies before pruning).
		if !auth.IsOurs(raw) {
			continue
		}
		var doc map[string]any
		if json.Unmarshal(raw, &doc) != nil {
			continue
		}
		if strOf(doc["instance"]) != inst.ID || strOf(doc["sig"]) != "" {
			continue
		}
		key := strOf(doc["upstream_key"])
		if key == "" {
			continue
		}
		if _, configured := inst.KeySet[key]; configured {
			continue
		}
		// A key bound to another configured instance classifies as
		// TrustForeignKey in Classify (inert, never serves) — the file is
		// a cross-bound credential, not this instance's ad-hoc connect
		// credential, so it is skipped here too.
		foreign := false
		for id, other := range instances {
			if id == inst.ID || other == nil {
				continue
			}
			if _, ok := other.KeySet[key]; ok {
				foreign = true
				break
			}
		}
		if foreign {
			continue
		}
		out = append(out, ccCredFile{name: e.Name, path: e.Path, key: key, doc: doc})
	}
	return out
}

// ccCredFile is one on-disk ad-hoc credential for the account view and
// disconnect path.
type ccCredFile struct {
	name, path, key string
	doc             map[string]any
}

// ccCredentialDocs is ccAdHocFiles for callers that only need the docs.
func (s *Service) ccCredentialDocs(inst *config.Instance) []ccCredFile {
	files := s.ccAdHocFiles(inst)
	if len(files) == 0 {
		return nil
	}
	return files
}

// removeAdHocAuthsForInstance deletes only the instance's ad-hoc connect
// credential files (unsigned + key outside the config keyset) and returns
// how many were removed. Signed/configured credentials are left alone.
func (s *Service) removeAdHocAuthsForInstance(inst *config.Instance) int {
	removed := 0
	for _, f := range s.ccAdHocFiles(inst) {
		if err := removeFile(f.path); err != nil {
			s.logf("warn", "provider-hub: disconnect %s: remove %s: %v", inst.ID, f.name, err)
			continue
		}
		removed++
	}
	return removed
}

// ---- account view + quota ---------------------------------------------------

// ccAccountView builds inst.account for commandcode instances. Connected
// is derived from the presence of an ad-hoc credential FILE (honest
// across restarts); identity/key are always masked; optional fields are
// omitted when absent.
func (s *Service) ccAccountView(inst *config.Instance) map[string]any {
	files := s.ccAdHocFiles(inst)
	view := map[string]any{"connected": len(files) > 0}
	if len(files) == 0 {
		s.connMu.Lock()
		if sess := s.connections[inst.ID]; sess != nil {
			if st, _, exp := sess.snapshot(); st == "waiting" && time.Now().Before(exp) {
				view["connect_state"] = "waiting"
			}
		}
		s.connMu.Unlock()
		return view
	}

	doc := files[0].doc
	view["key_masked"] = auth.MaskKey(files[0].key)
	if v := strOf(doc["cc_user_name"]); v != "" {
		view["identity"] = auth.MaskKey(v)
	} else if v := strOf(doc["cc_user_id"]); v != "" {
		view["identity"] = auth.MaskKey(v)
	}
	if v := strOf(doc["cc_connected_at"]); v != "" {
		view["connected_at"] = v
	}
	if v := strOf(doc["cc_plan"]); v != "" {
		view["plan"] = v
	}
	if v := strOf(doc["cc_plan_error"]); v != "" {
		view["plan_error"] = v
	}
	return view
}

// ccAdHocKeys returns the upstream keys of the instance's connect
// credentials so the quota path can treat them like configured keys.
func (s *Service) ccAdHocKeys(inst *config.Instance) []string {
	var keys []string
	for _, f := range s.ccAdHocFiles(inst) {
		keys = append(keys, f.key)
	}
	return keys
}

func strOf(v any) string {
	s, _ := v.(string)
	return strings.TrimSpace(s)
}

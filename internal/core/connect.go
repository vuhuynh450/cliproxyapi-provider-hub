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
	"os"
	"path/filepath"
	"sort"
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
	// ccPlanTimeout budgets the whole plan-only chain (whoami ≤5s +
	// subscriptions ≤15s + credits fallback ≤8s = 28s worst case —
	// raised from 10s for CC-4: a live-measured ~6.7s subscriptions leg
	// must never be cut mid-flight by a cap sized for a faster chain).
	ccPlanTimeout = 30 * time.Second
	// ccPlanCacheTTL bounds the account-view plan cache: a successful
	// resolve re-reads the live plan at most this often per key.
	ccPlanCacheTTL = 60 * time.Second
	// ccPlanFailCacheTTL bounds cached FAILURES — an errored lookup must
	// not park for a minute while the upstream is flapping; the short
	// TTL keeps reconnects responsive without hammering the billing
	// endpoints.
	ccPlanFailCacheTTL = 15 * time.Second
	// ccPlanCacheMaxAge is the lazy eviction horizon for cache entries of
	// keys whose credentials were removed.
	ccPlanCacheMaxAge = 10 * time.Minute
	// ccMetaPrefix names the connect-meta sidecar files:
	// <auth-dir>/provider-hub.ccmeta-<keyshortid>. Deliberately NOT *.json
	// — the host watcher only ingests *.json auth files (see the overlay
	// comment in manage.go) — and it does not match mintedNameRe /
	// "provider-hub-*.json" sweeps either (the rune after "hub" is '.'),
	// so credential scans, reconcile and push paths all ignore it.
	ccMetaPrefix = auth.ProviderID + ".ccmeta-"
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
	// individual-go-v1: live-verified planId on an active Go
	// subscription (2026-10); the new SKU analogous to the pro →
	// pro-v1 reprice (reference issue #162). Keep in sync with the
	// adapter's table in providers/commandcode.go.
	"individual-go-v1": "go",
	"goat":             "goat", "individual-goat": "goat",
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
// exists: "no_credential" when the instance holds no accepted credential
// at all, "no_adhoc_credential" (still 404 — the UI treats it as the
// desired end state) when only signed/configured credentials remain,
// since those belong to the instance keys and must be removed via the
// key settings instead.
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

	// Pre-check for the 404 paths: the worker performs the actual
	// removal, but the endpoint must still distinguish "no ad-hoc
	// credential" (only configured/signed files remain) from "no
	// credential at all". The same scan snapshots the file names the
	// removal job may delete — a credential connected after this request
	// is never retracted (P01a M4).
	adHoc := s.ccAdHocFiles(inst)
	if len(adHoc) == 0 {
		if files, _ := s.ccCredentialFiles(inst); len(files) > 0 {
			return nil, management.Err(http.StatusNotFound, "no_adhoc_credential",
				"credential configured via instance keys — remove via instance settings")
		}
		return nil, management.Err(http.StatusNotFound, "no_credential", "no connect credential for instance "+id)
	}
	adHocNames := make(map[string]bool, len(adHoc))
	for _, f := range adHoc {
		adHocNames[f.name] = true
	}

	// Ad-hoc credential removal runs on the sync worker (P01a): every
	// auth-file mutation is serialized there. The worker re-scans at run
	// time but only deletes names from this snapshot.
	w := s.enqueueAdHocRemove(inst, adHocNames)
	// The credential is gone — drop the session record so connect-status
	// stops reporting a stale "connected".
	s.connMu.Lock()
	delete(s.connections, id)
	s.connMu.Unlock()
	pw := s.enqueueCatalogPush(id) // remaining files bump catalog_rev
	s.waitSync(w)                  // preserve the synchronous disconnect contract
	s.waitSync(pw)                 // …including the catalog push's file rewrites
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
	if len(s.ccAdHocFiles(inst)) > 0 {
		return map[string]any{"state": "connected"}, nil
	}
	return map[string]any{"state": "idle"}, nil
}

// ConnectCancelInstance aborts the in-flight browser connect session of a
// commandcode instance — the server-side counterpart of the UI's cancel
// button, which otherwise only stops the client poll and leaves the
// loopback listener holding its port until the TTL fires. A waiting
// session is finished as "cancelled" (listener shuts down, port frees,
// connect-status reports idle); an already-terminal session (connected/
// expired/error) answers the same {state:"cancelled"} so a double-click
// stays harmless — matching disconnect's session handling but keeping
// the session record (its terminal status remains truthful). 404
// no_session when nothing was ever started. Stored credentials are
// never touched — this only ends the browser flow; disconnect removes
// credentials.
func (s *Service) ConnectCancelInstance(id string) (map[string]any, error) {
	inst := s.current().Config.Instances[id]
	if inst == nil {
		return nil, management.Err(http.StatusNotFound, "not_found", "instance "+id+" not found")
	}
	// Same adapter gate as ConnectInstance/DisconnectInstance.
	if inst.Adapter != config.AdapterCommandCode {
		return nil, management.Err(http.StatusBadRequest, "unsupported_adapter",
			fmt.Sprintf("connect-cancel is only supported for the %s adapter", config.AdapterCommandCode))
	}

	s.connMu.Lock()
	sess := s.connections[id]
	if sess != nil {
		if st, _, _ := sess.snapshot(); st == "waiting" {
			sess.finish("cancelled", "")
		}
	}
	s.connMu.Unlock()

	if sess == nil {
		return nil, management.Err(http.StatusNotFound, "no_session", "no connect session for instance "+id)
	}
	return map[string]any{"state": "cancelled"}, nil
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
// channel) through host.auth.save like minted credentials, then pushes
// the catalog so the host re-runs model.for_auth for the new key's
// models. The document carries ONLY canonical credential fields: the
// production host canonicalizes auth files on save — every field outside
// the credential schema is dropped on the first write (verified on host
// v8.0.35: cc_* extras never survived a single save). Account metadata
// therefore lives in a ccmeta sidecar next to the credential instead.
func (s *Service) ccSaveCredential(ctx context.Context, inst *config.Instance, cb ccCallbackBody) error {
	label := strings.TrimSpace(cb.KeyName)
	if len(label) > ccLabelMax {
		label = label[:ccLabelMax]
	}
	name := label
	if name == "" {
		name = inst.ID + "/" + auth.MaskKey(cb.APIKey)
	}

	plan, planErr, _ := s.ccPlanLookup(ctx, inst, cb.APIKey)

	doc := map[string]any{
		"type":         auth.ProviderID,
		"kind":         auth.ProviderID,
		"instance":     inst.ID,
		"upstream_key": cb.APIKey,
		"name":         name,
	}
	raw, err := json.Marshal(doc)
	if err != nil {
		return err
	}
	savedPath, err := s.host.AuthSave(auth.FileName(inst.ID, cb.APIKey), raw)
	if err != nil {
		return err
	}
	s.noteAuthPath(savedPath)

	// Sidecar meta — the fields canonicalization strips. Written 0600 via
	// tmp+rename; a failure is logged, not fatal (the credential already
	// saved — failing here would strand it while the session reports an
	// error and invites a duplicate retry).
	meta := ccMeta{
		Instance:      inst.ID,
		KeyFP:         auth.KeyShortID(cb.APIKey),
		CCUserID:      strings.TrimSpace(cb.UserID),
		CCUserName:    strings.TrimSpace(cb.UserName),
		CCKeyName:     label,
		CCConnectedAt: time.Now().UTC().Format(time.RFC3339),
		CCPlan:        plan,
		CCPlanError:   planErr,
		CCPlanChecked: time.Now().UTC().Format(time.RFC3339),
	}
	if werr := s.writeCCMeta(filepath.Dir(savedPath), meta); werr != nil {
		s.logf("warn", "provider-hub: connect meta write for %s failed: %v", inst.ID, werr)
	}
	// The catalog push runs on the sync worker (P01a); the AuthSave
	// above stays synchronous because the HTTP callback needs its result.
	s.enqueueCatalogPush(inst.ID)
	return nil
}

// ccPlanLookup fetches the account plan once at connect time and
// normalizes it through the plan alias table. The adapter's plan-only
// PlanReporter chain is preferred (whoami → subscriptions → credits —
// the usage/summary leg never blocks a plan); adapters without it fall
// back to the Balancer composite the old path used. Failures produce a
// classified plan_error code + a safe detail string (leg:status or the
// raw planId), never log spew.
func (s *Service) ccPlanLookup(ctx context.Context, inst *config.Instance, key string) (plan, planErr, detail string) {
	callCtx := ctx
	if callCtx == nil {
		callCtx = context.Background()
	}
	callCtx, cancel := context.WithTimeout(callCtx, ccPlanTimeout)
	defer cancel()

	var planID, subStatus string
	var err error
	if reporter, ok := providers.Lookup(inst.Adapter).(providers.PlanReporter); ok && reporter != nil {
		planID, subStatus, err = reporter.Plan(callCtx, s.exec.Upstream, inst, key)
		if err == nil && planID == "" && subStatus == "" {
			// Reached the upstream but no plan id anywhere —
			// subscription_missing unless an inactive record answered
			// (subStatus carries the raw status for diagnostics).
			return "", "subscription_missing", ""
		}
	} else {
		// Legacy fallback: the full balance composite carries the
		// subscriptions/credits ladder ccPlanIDFromBalance walks.
		balancer, ok := providers.Lookup(inst.Adapter).(providers.Balancer)
		if !ok || balancer == nil {
			return "", "adapter_unavailable", ""
		}
		raw, berr := balancer.Balance(callCtx, s.exec.Upstream, inst, key)
		if berr != nil {
			return "", ccPlanErrFromFetch(callCtx, berr), ccPlanErrDetail(berr)
		}
		planID = ccPlanIDFromBalance(raw)
	}
	if err != nil {
		return "", ccPlanErrFromFetch(callCtx, err), ccPlanErrDetail(err)
	}
	if planID == "" {
		// A subscription record answered but its status identifies no
		// plan (canceled/unpaid/…) — surfaced honestly with the raw
		// status for diagnostics.
		if subStatus != "" && !ccPlanBearingStatuses[strings.ToLower(subStatus)] {
			return "", "subscription_inactive", subStatus
		}
		return "", "subscription_missing", ""
	}
	if alias, ok := ccPlanAliases[strings.ToLower(planID)]; ok {
		return alias, "", ""
	}
	// Unknown planIds are never guessed — the raw SKU id is safe
	// diagnostic evidence (plan_error_detail), not a toast string.
	return "", "unknown_plan_id", planID
}

// ccPlanErrFromFetch classifies a plan-chain failure onto the billing_*
// error vocabulary (contract §C): a lapsed chain or leg deadline is
// billing_timeout, a 401 on whoami is a rejected credential, other
// statuses map per class, and everything else is billing_error.
func ccPlanErrFromFetch(ctx context.Context, err error) string {
	var pe *providers.PlanError
	if errors.As(err, &pe) {
		if pe.Timeout || errors.Is(err, context.DeadlineExceeded) {
			return "billing_timeout"
		}
		switch {
		case pe.Status == http.StatusUnauthorized && pe.Leg == "whoami":
			return "credential_invalid"
		case pe.Status == http.StatusUnauthorized:
			return "billing_unauthorized"
		case pe.Status == http.StatusForbidden:
			return "billing_forbidden"
		case pe.Status == http.StatusTooManyRequests:
			return "billing_rate_limited"
		case pe.Status == 0 || pe.Status >= 500 || (pe.Status >= 200 && pe.Status < 300):
			// 0: transport/network; ≥500: server side; a 2xx reaching
			// this switch means the body was unparseable or carried
			// success=false — the endpoint is misbehaving either way.
			return "billing_unavailable"
		}
		return "billing_error"
	}
	if ctx != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return "billing_timeout"
	}
	return "billing_error"
}

// ccPlanErrDetail renders a small, safe diagnostic for a fetch failure:
// the leg name plus the status class (0 = transport). Never user-facing
// text — plan_error carries the classified code.
func ccPlanErrDetail(err error) string {
	var pe *providers.PlanError
	if errors.As(err, &pe) {
		return fmt.Sprintf("%s:%d", pe.Leg, pe.Status)
	}
	return ""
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

// ---- credential files --------------------------------------------------------

// ccCredFile is one on-disk provider-hub credential claiming the instance,
// together with the trust Classify assigns it.
type ccCredFile struct {
	name, path, key string
	doc             map[string]any
	trust           auth.Trust
}

// ccCredentialFiles lists every accepted provider-hub credential file
// claiming inst — signed/minted and unsigned ad-hoc alike (the account
// view counts both: a minted config-key credential IS a connected
// account). The same guards reconcile applies are re-applied by content:
// auth.IsOurs marker, structural instance/key fields, and Classify — so a
// foreign file that merely claims this instance, a bad sig and a
// cross-bound key are neither counted nor deletable (M2 fix-back).
//
// Order is deterministic: ad-hoc (connect) credentials first — the view
// describes the account the user signed in, not the configured key —
// then higher trust ranks, then file name.
//
// The second return value reports a COMPLETE scan: false when AuthList
// failed or any provider-hub credential file could not be read — the
// returned list may then miss live credentials, so liveness-sensitive
// consumers (the ccmeta sweep) must treat it as unknown, not as proof
// of absence (fail-closed, CC-2d M2). Count/delete consumers are
// already fail-closed: fewer files never deletes or connects more.
func (s *Service) ccCredentialFiles(inst *config.Instance) ([]ccCredFile, bool) {
	if s.host == nil {
		return nil, true
	}
	entries, err := s.host.AuthList()
	if err != nil {
		return nil, false
	}
	complete := true
	var out []ccCredFile
	for _, e := range entries {
		if !strings.HasPrefix(e.Name, auth.ProviderID+"-") || !strings.HasSuffix(e.Name, ".json") || e.Path == "" {
			continue
		}
		raw, err := readFile(e.Path)
		if err != nil {
			// An unreadable credential file may still hold a live
			// credential — the scan cannot prove absence.
			complete = false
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
		if strOf(doc["instance"]) != inst.ID {
			continue
		}
		key := strOf(doc["upstream_key"])
		if key == "" {
			continue
		}
		sig := strOf(doc["sig"])
		trust := s.Classify(inst.ID, key, sig)
		if !trust.Accepted() {
			continue
		}
		out = append(out, ccCredFile{name: e.Name, path: e.Path, key: key, doc: doc, trust: trust})
	}
	sort.SliceStable(out, func(i, j int) bool {
		if (out[i].trust == auth.TrustAdHoc) != (out[j].trust == auth.TrustAdHoc) {
			return out[i].trust == auth.TrustAdHoc // ad-hoc first
		}
		if out[i].trust.Rank() != out[j].trust.Rank() {
			return out[i].trust.Rank() > out[j].trust.Rank()
		}
		return out[i].name < out[j].name
	})
	return out, complete
}

// ccAdHocFiles is ccCredentialFiles filtered to the ad-hoc trust class —
// exactly the files disconnect may remove.
func (s *Service) ccAdHocFiles(inst *config.Instance) []ccCredFile {
	var out []ccCredFile
	files, _ := s.ccCredentialFiles(inst)
	for _, f := range files {
		if f.trust == auth.TrustAdHoc {
			out = append(out, f)
		}
	}
	return out
}

// removeAdHocAuthsForInstance deletes only the instance's ad-hoc connect
// credential files (unsigned + key outside the config keyset) plus their
// ccmeta sidecars, drops the credential's in-memory account caches, and
// returns an aggregate error for the file deletions that failed —
// retryable I/O, so the worker pass retries with backoff (P01a). Signed/
// configured credentials are left alone.
//
// onlyNames, when non-nil, restricts deletion to the file names captured
// at enqueue time (P01a M4): a credential connected AFTER the disconnect
// request — present on disk at run time but absent from the snapshot —
// is never retracted. A same-name rewrite is still removed: the file
// name is derived from (instance, key), so a rewrite of a snapshotted
// name IS the same credential slot the disconnect targets.
func (s *Service) removeAdHocAuthsForInstance(inst *config.Instance, onlyNames map[string]bool) error {
	var errs []error
	for _, f := range s.ccAdHocFiles(inst) {
		if onlyNames != nil && !onlyNames[f.name] {
			continue
		}
		if err := removeFile(f.path); err != nil {
			s.logf("warn", "provider-hub: disconnect %s: remove %s: %v", inst.ID, f.name, err)
			errs = append(errs, fmt.Errorf("remove %s: %w", f.name, err))
			continue
		}
		s.dropCredentialCaches(inst.ID, inst, f.key)
		if err := s.removeCCMeta(filepath.Dir(f.path), auth.KeyShortID(f.key)); err != nil {
			s.logf("warn", "provider-hub: disconnect %s: remove meta for %s: %v", inst.ID, f.name, err)
		}
	}
	return errors.Join(errs...)
}

// ---- connect meta sidecar ----------------------------------------------------

// ccMeta is the connect-time account record persisted beside the
// credential file. It exists because host.auth.save canonicalizes the
// credential document — the cc_* fields would be dropped there on the
// very first write (production-verified). Field names keep the cc_
// prefix so a meta never masquerades as a credential document.
type ccMeta struct {
	Instance      string `json:"instance"`
	KeyFP         string `json:"key_fp"` // auth.KeyShortID(key)
	CCUserID      string `json:"cc_user_id,omitempty"`
	CCUserName    string `json:"cc_user_name,omitempty"`
	CCKeyName     string `json:"cc_key_name,omitempty"`
	CCConnectedAt string `json:"cc_connected_at,omitempty"`
	CCPlan        string `json:"cc_plan,omitempty"`
	CCPlanError   string `json:"cc_plan_error,omitempty"`
	CCPlanChecked string `json:"cc_plan_checked_at,omitempty"`
}

// ccMetaPath returns the sidecar location for one key fingerprint.
// "" means the auth dir is unknown.
func ccMetaPath(dir, keyFP string) string {
	if dir == "" || keyFP == "" {
		return ""
	}
	return filepath.Join(dir, ccMetaPrefix+keyFP)
}

// writeCCMeta persists meta atomically (tmp+rename, 0600) — same write
// discipline as the overlay and the secret ring.
func (s *Service) writeCCMeta(dir string, meta ccMeta) error {
	path := ccMetaPath(dir, meta.KeyFP)
	if path == "" {
		return errors.New("auth-dir undiscoverable — meta not persisted")
	}
	raw, err := json.Marshal(meta)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write %s: %v", path, err)
	}
	if err := os.Rename(tmp, path); err != nil {
		return fmt.Errorf("rename %s: %v", path, err)
	}
	return nil
}

// readCCMeta loads the sidecar for one credential file. A missing or
// unparseable file yields (nil, false) — meta is optional by design; the
// instance/keyFP binding is also verified so a stale or foreign meta
// never leaks onto another credential's view.
func (s *Service) readCCMeta(dir string, inst *config.Instance, key string) (*ccMeta, bool) {
	path := ccMetaPath(dir, auth.KeyShortID(key))
	if path == "" {
		return nil, false
	}
	raw, err := readFile(path)
	if err != nil || len(raw) == 0 {
		return nil, false
	}
	var meta ccMeta
	if json.Unmarshal(raw, &meta) != nil || meta.Instance != inst.ID ||
		meta.KeyFP != auth.KeyShortID(key) {
		return nil, false
	}
	return &meta, true
}

// removeCCMeta deletes the sidecar for one key fingerprint; a missing
// file is not an error.
func (s *Service) removeCCMeta(dir, keyFP string) error {
	path := ccMetaPath(dir, keyFP)
	if path == "" {
		return nil
	}
	if err := removeFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// sweepStaleCCMeta removes this instance's sidecars whose credential no
// longer exists. It is the single meta GC point (documented choice over
// sweeping in the file scan): the account view renders on every /status
// and /instances call, so orphans — a hand-deleted credential, an
// external prune — are reclaimed promptly without a dedicated pass.
// fingerprints must carry every live credential claiming inst (any
// trust class — a meta survives as long as ITS key's file exists).
func (s *Service) sweepStaleCCMeta(inst *config.Instance, dir string, files []ccCredFile) {
	if dir == "" {
		return
	}
	matches, err := filepath.Glob(filepath.Join(dir, ccMetaPrefix+"*"))
	if err != nil || len(matches) == 0 {
		return
	}
	live := make(map[string]bool, len(files))
	for _, f := range files {
		live[auth.KeyShortID(f.key)] = true
	}
	for _, path := range matches {
		fp := strings.TrimPrefix(filepath.Base(path), ccMetaPrefix)
		if fp == "" || live[fp] {
			continue
		}
		// Only claim a sidecar as "ours" when its stored instance matches —
		// metas are keyed by key fingerprint alone, and the same upstream
		// key may legitimately serve another instance with its own meta.
		raw, err := readFile(path)
		var meta ccMeta
		if err != nil || json.Unmarshal(raw, &meta) != nil || meta.Instance == inst.ID {
			// Unparseable sidecars count as ours (garbage under our
			// prefix); a mismatched instance is foreign and stays.
			if err := removeFile(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				s.logf("warn", "provider-hub: stale meta sweep %s: %v", filepath.Base(path), err)
			}
		}
	}
}

// ---- account view + quota ---------------------------------------------------

// ccPlanResult is one cached plan lookup for the account view.
type ccPlanResult struct {
	plan    string
	planErr string
	detail  string // safe diagnostics: leg:status or the raw planId
	fetched time.Time
}

// ccPlanView is the resolved plan portion of the account view: the plan
// (live or last-known-good fallback), the classified error code + safe
// detail when the live read failed or identified no plan, and the stale
// flag marking a fallback whose last successful check aged out.
type ccPlanView struct {
	plan    string
	planErr string
	detail  string
	stale   bool
}

// ccPlanEntry is the single-flight cell in s.planCache: callers arriving
// while a fetch is in flight wait on done instead of doubling upstream
// calls. Caller-relevant fields are filled before done closes.
type ccPlanEntry struct {
	done chan struct{} // nil when complete; closed on fetch finish
	res  ccPlanResult
}

// ccPlanFor resolves the account plan for one credential key: the live
// plan-chain read preferred (single-flight, cached for ccPlanCacheTTL on
// success / ccPlanFailCacheTTL on failure per key), meta.CCPlan as the
// documented fallback when the fetch fails. Returns a ccPlanView —
// stale marks a fallback value whose last successful check is older
// than the cache TTL.
//
// Every result — cache hit, single-flight waiter, fresh fetch — funnels
// through ccResolvePlan (CC-2d M1): the meta fallback can never differ
// between concurrent renders of the same credential.
//
// Context contract (CC-4b M2): the shared fetch deliberately runs
// DETACHED (context.Background() bounded by ccPlanTimeout) so a canceled
// caller cannot poison the cache — a fetch interrupted by a requester's
// cancel would otherwise park a spurious billing_timeout for
// ccPlanFailCacheTTL; the completed result also serves the waiters that
// share the single-flight. In exchange, request-side callers pass their
// ctx: a canceled requester/waiter returns early on ctx.Done() with the
// last-known-good fallback view instead of riding the chain to the 30 s
// worst case. Pass nil ctx from call sites with no request context —
// the caller then waits for the fetch inline, exactly as before.
func (s *Service) ccPlanFor(ctx context.Context, inst *config.Instance, key string, meta *ccMeta) ccPlanView {
	if ctx == nil {
		ctx = context.Background()
	}
	cacheKey := inst.ID + "\x00" + key
	s.planMu.Lock()
	// Lazy eviction of entries for removed credentials.
	for k, e := range s.planCache {
		if e.done == nil && time.Since(e.res.fetched) > ccPlanCacheMaxAge {
			delete(s.planCache, k)
		}
	}
	if e, ok := s.planCache[cacheKey]; ok {
		if e.done == nil && time.Since(e.res.fetched) < ccPlanEntryTTL(e.res) {
			res := e.res
			s.planMu.Unlock()
			return s.ccResolvePlan(inst, res, meta)
		}
		if e.done != nil {
			s.planMu.Unlock()
			select {
			case <-e.done: // res write happens-before close — see below
				return s.ccResolvePlan(inst, e.res, meta)
			case <-ctx.Done():
				// The shared fetch is another caller's work — bail out
				// with the last-known-good view; our waiter ctx must
				// never cancel it.
				return s.ccResolvePlan(inst, ccPlanResult{planErr: "billing_unavailable"}, meta)
			}
		}
	}
	e := &ccPlanEntry{done: make(chan struct{})}
	s.planCache[cacheKey] = e
	s.planMu.Unlock()

	var res ccPlanResult
	go func() {
		// done closes even when the plan fetch panics — a fetcher crash
		// must never strand waiters on a never-closing entry.
		defer func() { close(e.done) }()
		plan, perr, detail := s.ccPlanLookup(context.Background(), inst, key)
		res = ccPlanResult{plan: plan, planErr: perr, detail: detail, fetched: time.Now()}
		s.planMu.Lock()
		s.planCache[cacheKey] = &ccPlanEntry{res: res}
		s.planMu.Unlock()
		e.res = res // publish for waiters BEFORE close — the channel
		// handoff carries the happens-before edge
	}()

	select {
	case <-e.done:
		return s.ccResolvePlan(inst, res, meta)
	case <-ctx.Done():
		// The fetch continues detached and caches its result for the
		// next caller; the canceled requester answers the fallback.
		return s.ccResolvePlan(inst, ccPlanResult{planErr: "billing_unavailable"}, meta)
	}
}

// ccPlanEntryTTL selects the cache lifetime for one result: successes
// park for the full TTL, failures expire fast so a flapping upstream is
// re-probed instead of parked on.
func ccPlanEntryTTL(res ccPlanResult) time.Duration {
	if res.plan != "" {
		return ccPlanCacheTTL
	}
	return ccPlanFailCacheTTL
}

// ccResolvePlan is ccPlanFor's single result-resolution point: success
// yields the live plan (persisted back into the sidecar when it changed
// — or when a stored plan_error needs clearing on an unchanged plan —
// so a restart keeps the last-known value); failure falls back to
// meta.CCPlan — stale once its last successful check aged past the
// cache TTL — and always surfaces the fetch error code.
func (s *Service) ccResolvePlan(inst *config.Instance, res ccPlanResult, meta *ccMeta) ccPlanView {
	if res.plan != "" {
		if meta != nil && (meta.CCPlan != res.plan || meta.CCPlanError != "") {
			meta.CCPlan = res.plan
			meta.CCPlanError = ""
			meta.CCPlanChecked = time.Now().UTC().Format(time.RFC3339)
			if werr := s.writeCCMeta(s.authDir(), *meta); werr != nil {
				s.logf("warn", "provider-hub: meta plan refresh for %s: %v", inst.ID, werr)
			}
		}
		return ccPlanView{plan: res.plan}
	}
	if meta != nil && meta.CCPlan != "" {
		// Fallback: the connect-time plan stands in while live reads fail
		// (marked stale when its last successful check aged out).
		stale := true
		if meta.CCPlanChecked != "" {
			if ts, err := time.Parse(time.RFC3339, meta.CCPlanChecked); err == nil {
				stale = time.Since(ts) > ccPlanCacheTTL
			}
		}
		return ccPlanView{plan: meta.CCPlan, planErr: res.planErr, detail: res.detail, stale: stale}
	}
	return ccPlanView{planErr: res.planErr, detail: res.detail}
}

// ccBillingStatus maps a plan_error code onto the billing_status enum
// the account view contract carries: fetch-failure classes pass
// through, reached-but-no-plan results are "ok" (the billing reads
// answered), and adapter/absent errors are "error".
func ccBillingStatus(planErr string) string {
	switch {
	case planErr == "":
		return "ok"
	case planErr == "credential_invalid":
		return "unauthorized"
	case strings.HasPrefix(planErr, "billing_"):
		return strings.TrimPrefix(planErr, "billing_")
	case planErr == "adapter_unavailable":
		return "error"
	default:
		// subscription_missing / subscription_inactive / unknown_plan_id —
		// the billing reads succeeded; the account just carries no
		// (recognized) plan.
		return "ok"
	}
}

// ccPlanStatus maps a resolved view onto the plan_status enum: a live
// verified plan, a stale fallback, a verifiably missing plan, or an
// unresolved unknown.
func ccPlanStatus(pv ccPlanView) string {
	if pv.plan != "" {
		if pv.stale {
			return "stale"
		}
		return "verified"
	}
	switch pv.planErr {
	case "subscription_missing", "subscription_inactive":
		return "missing"
	}
	return "unknown"
}

// ccDropPlanCache removes this instance's COMPLETED plan-cache entries so
// a force-refresh re-reads upstream. In-flight single-flight entries are
// kept: their result is already a live fetch, and riders get it for free.
func (s *Service) ccDropPlanCache(instID string) {
	prefix := instID + "\x00"
	s.planMu.Lock()
	for k, e := range s.planCache {
		if e.done == nil && strings.HasPrefix(k, prefix) {
			delete(s.planCache, k)
		}
	}
	s.planMu.Unlock()
}

// ccDropPlanKey removes ONE credential's completed plan-cache entry so a
// removed/rotated credential never leaks its cached plan. Same in-flight
// keep rule as ccDropPlanCache — an in-flight entry belongs to whoever
// started it, and a fresh fetch for a gone key only wastes itself once.
func (s *Service) ccDropPlanKey(instID, key string) {
	if instID == "" || key == "" {
		return
	}
	s.planMu.Lock()
	if e, ok := s.planCache[instID+"\x00"+key]; ok && e.done == nil {
		delete(s.planCache, instID+"\x00"+key)
	}
	s.planMu.Unlock()
}

// dropCredentialCaches clears every in-memory account-read cache for one
// removed credential: the service-side plan cache plus the adapter's
// per-credential caches (balance/usage composite, plan org scope) via
// CredentialInvalidator. Called on every credential-removal path —
// disconnect, reconcile prune, instance deletion — so removed keys'
// secret-keyed entries do not linger for the lazy-eviction horizon.
// inst may be nil (e.g. a file claiming a vanished instance): the
// adapter caches cannot be invalidated without the instance's BaseURL,
// but the service-side plan cache still drops.
func (s *Service) dropCredentialCaches(instID string, inst *config.Instance, key string) {
	if key == "" {
		return
	}
	s.ccDropPlanKey(instID, key)
	if inst == nil {
		return
	}
	if inv, ok := providers.Lookup(inst.Adapter).(providers.CredentialInvalidator); ok {
		inv.InvalidateCredential(inst, key)
	}
}

// ccAccountView builds inst.account for commandcode instances. Connected
// is derived from the presence of an accepted credential FILE — signed
// (minted/configured) or unsigned ad-hoc alike, honest across restarts —
// while identity/plan come from the ccmeta sidecar plus a live plan
// read. key/credential source are always populated when connected;
// optional fields are omitted when absent. ctx bounds only the CALLER's
// wait on an in-flight/live plan fetch (nil = no request context — the
// caller rides the fetch inline); the shared fetch itself stays detached
// per the ccPlanFor contract.
func (s *Service) ccAccountView(ctx context.Context, inst *config.Instance) map[string]any {
	files, scanOK := s.ccCredentialFiles(inst)
	view := map[string]any{"connected": len(files) > 0}
	s.connMu.Lock()
	if sess := s.connections[inst.ID]; sess != nil {
		if st, _, exp := sess.snapshot(); st == "waiting" && time.Now().Before(exp) {
			view["connect_state"] = "waiting"
		}
	}
	s.connMu.Unlock()
	// The meta sweep is fail-closed (CC-2d M2): it only runs on a
	// COMPLETE credential scan — a transient AuthList/readFile failure
	// must never GC metas whose credentials are still on disk.
	if len(files) == 0 {
		if scanOK {
			s.sweepStaleCCMeta(inst, s.authDir(), files)
		}
		return view
	}
	dir := filepath.Dir(files[0].path)
	if scanOK {
		s.sweepStaleCCMeta(inst, dir, files)
	}

	pick := files[0]
	view["key_masked"] = auth.MaskKey(pick.key)
	if pick.trust == auth.TrustAdHoc {
		view["credential_source"] = "connect"
	} else {
		view["credential_source"] = "config"
	}

	meta, hasMeta := s.readCCMeta(dir, inst, pick.key)
	if hasMeta {
		if meta.CCUserName != "" {
			view["identity"] = auth.MaskKey(meta.CCUserName)
		} else if meta.CCUserID != "" {
			view["identity"] = auth.MaskKey(meta.CCUserID)
		}
		if meta.CCConnectedAt != "" {
			view["connected_at"] = meta.CCConnectedAt
		}
	}

	var m *ccMeta
	if hasMeta {
		m = meta
	}
	pv := s.ccPlanFor(ctx, inst, pick.key, m)
	if pv.plan != "" {
		view["plan"] = pv.plan
		if pv.stale {
			view["plan_stale"] = true
		}
	}
	if pv.planErr != "" {
		view["plan_error"] = pv.planErr
	}
	if pv.detail != "" {
		view["plan_error_detail"] = pv.detail
	}
	view["billing_status"] = ccBillingStatus(pv.planErr)
	view["plan_status"] = ccPlanStatus(pv)
	return view
}

// ccAdHocKeys returns the upstream keys of the instance's connect
// credentials so the quota path can treat them like configured keys.
// Configured keys already gate quota via inst.Keys — the ad-hoc keys are
// appended so a signed-in account credential also gets a balance read.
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

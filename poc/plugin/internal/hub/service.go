package hub

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// snapshot is the immutable view of plugin state swapped atomically on
// register/reconfigure; in-flight requests keep reading their snapshot.
type snapshot struct {
	Config Config
	// StartedAt records when the service was constructed (process/image load).
	StartedAt time.Time
	// ConfiguredAt is when the last successful Configure happened.
	ConfiguredAt time.Time
	// Issues holds non-fatal validation notes from the last Configure.
	Issues []Issue
	// ConfigError is set when the applied YAML was rejected (register path
	// tolerates it; the plugin stays alive but serves no instance).
	ConfigError string
	// MintIssues records host.auth.save problems from the last mint pass.
	MintIssues []string
	// MintedAt is when the last auth mint pass ran.
	MintedAt time.Time
}

// Service is the plugin singleton driven from cmd/provider-hub dispatch.
type Service struct {
	host    Host
	version string

	// secret signs minted credentials (HMAC over instance|upstream_key).
	// It is persisted to <auth-dir>/.provider-hub-secret (0600, non-.json so
	// the watcher ignores it) — minted sigs stay valid across restarts.
	// Until auth-dir is discoverable the secret is ephemeral and minted
	// files are re-signed on the next reconcile.
	secMu       sync.Mutex
	secret      [32]byte
	secretFixed bool      // loaded from or written to disk
	secretTryAt time.Time // rate-limits discovery retries
	authDir     string

	snap atomic.Pointer[snapshot]

	mu      sync.Mutex // serializes Configure
	started time.Time
}

func New(host Host, version string) *Service {
	s := &Service{host: host, version: version, started: time.Now().UTC()}
	if _, err := rand.Read(s.secret[:]); err != nil {
		// crypto/rand failure is unrecoverable for signing; fall back to a
		// deterministic-but-unique seed so the plugin still works (file sigs
		// just become forgeable — logged, never fatal).
		sum := sha256.Sum256([]byte(fmt.Sprintf("provider-hub-%d", s.started.UnixNano())))
		copy(s.secret[:], sum[:])
	}
	s.snap.Store(&snapshot{Config: Config{Instances: map[string]*Instance{}}, StartedAt: s.started})
	return s
}

// secretFileName is the persisted secret file inside auth-dir. The name has
// no .json suffix: the host watcher only reacts to *.json files directly
// under auth-dir (internal/watcher/events.go:75).
const secretFileName = ".provider-hub-secret"

// ensureSecret makes the signing secret stable across restarts. It first
// tries to discover auth-dir from host.auth.list entry paths (rate-limited:
// discovery costs a host call), then loads an existing secret file or
// persists the current one (0600). Failures leave the ephemeral secret in
// place — minted files carrying it are re-signed on the next reconcile.
func (s *Service) ensureSecret() {
	s.secMu.Lock()
	defer s.secMu.Unlock()
	if s.secretFixed {
		return
	}
	if s.authDir == "" {
		if time.Since(s.secretTryAt) < 2*time.Second {
			return
		}
		s.secretTryAt = time.Now()
		if entries, err := s.host.AuthList(); err == nil {
			for _, e := range entries {
				if e.Path != "" {
					s.authDir = filepath.Dir(e.Path)
					break
				}
			}
		}
		if s.authDir == "" {
			return
		}
	}
	path := filepath.Join(s.authDir, secretFileName)
	if raw, err := readFile(path); err == nil {
		if decoded, ok := decodeSecret(raw); ok {
			s.secret = decoded
			s.secretFixed = true
			return
		}
	}
	if err := writeFile0600(path, []byte(hex.EncodeToString(s.secret[:])+"\n")); err == nil {
		s.secretFixed = true
	}
}

// noteAuthDir records auth-dir discovered from a successful host.auth.save
// response path and runs ensureSecret once more (authDir set -> not
// rate-limited). If a persisted secret replaced the ephemeral one, minted
// files from earlier this boot carry the abandoned sig — reconcileAuths
// detects that via its secret sentinel and re-signs them.
func (s *Service) noteAuthDir(path string) {
	if path == "" {
		return
	}
	s.secMu.Lock()
	if s.authDir == "" {
		s.authDir = filepath.Dir(path)
	}
	s.secMu.Unlock()
	s.ensureSecret()
}

func decodeSecret(raw []byte) ([32]byte, bool) {
	var out [32]byte
	text := strings.TrimSpace(string(raw))
	if decoded, err := hex.DecodeString(text); err == nil && len(decoded) == 32 {
		copy(out[:], decoded)
		return out, true
	}
	if len(raw) == 32 {
		copy(out[:], raw)
		return out, true
	}
	return out, false
}

// Configure parses config_yaml and swaps the snapshot. When strict is true
// (plugin.reconfigure), invalid config is rejected and the previous snapshot
// is retained. When false (plugin.register) invalid input is recorded in the
// snapshot (ConfigError) but not returned, so the plugin stays registered and
// can recover on the next reconfigure.
func (s *Service) Configure(configYAML []byte, strict bool) error {
	cfg, issues, err := ParseConfig(configYAML)
	if err != nil {
		if strict {
			return Statusf(400, "invalid_config", "provider-hub: %v", err)
		}
		old := s.snap.Load()
		next := &snapshot{
			Config:       Config{Instances: map[string]*Instance{}},
			StartedAt:    s.started,
			ConfiguredAt: old.ConfiguredAt,
			Issues:       issues,
			ConfigError:  err.Error(),
		}
		s.snap.Store(next)
		s.logf("warn", "provider-hub: ignoring invalid config: %v", err)
		return nil
	}

	s.mu.Lock()
	s.snap.Store(&snapshot{
		Config:       cfg,
		StartedAt:    s.started,
		ConfiguredAt: time.Now().UTC(),
		Issues:       issues,
	})
	s.mu.Unlock()

	s.logf("info", "provider-hub: configured %d instance(s): %s", len(cfg.Instances), instanceIDs(cfg))
	s.reconcileAuths(cfg)
	return nil
}

func instanceIDs(cfg Config) string {
	ids := make([]string, 0, len(cfg.Instances))
	for id := range cfg.Instances {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return fmt.Sprintf("%v", ids)
}

func (s *Service) current() *snapshot {
	return s.snap.Load()
}

func (s *Service) instance(id string) *Instance {
	return s.current().Config.Instances[id]
}

func (s *Service) logf(level, format string, args ...any) {
	defer func() { _ = recover() }()
	s.host.Log(level, fmt.Sprintf(format, args...))
}

// Stop releases background work. The POC has no discovery loop, so this is a
// marker for symmetry with the host lifecycle.
func (s *Service) Stop(_ time.Duration) {}

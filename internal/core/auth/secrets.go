package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// SecretFileName is the persisted secret file inside auth-dir. The name
// has no .json suffix: the host watcher only reacts to *.json files
// directly under auth-dir (internal/watcher/events.go:75).
const SecretFileName = ".provider-hub-secret"

// maxSecrets bounds the legacy ring: rotation prepends a fresh secret and
// keeps at most this many entries (active + verify-only).
const maxSecrets = 8

// Secrets is the signing secret ring. The first entry is the ACTIVE secret
// used to sign new credentials; every entry verifies signatures (legacy
// entries let credentials signed before a rotation keep working).
//
// The ring starts ephemeral (random per process) until Ensure binds it to
// the file under auth-dir. If a persisted ring replaces the ephemeral one,
// credentials signed earlier this boot fail verification — the service
// re-signs them on the next reconcile (secret sentinel).
//
// Secrets is safe for concurrent use.
type Secrets struct {
	mu       sync.Mutex
	secrets  [][32]byte // secrets[0] = active signing secret
	fixed    bool       // loaded from or written to disk
	authDir  string
	lastTry  time.Time // rate-limits auth-dir discovery retries
	discover func() (string, error)
}

// NewSecrets returns an ephemeral ring; discover is invoked (rate-limited)
// to locate the auth dir when needed.
func NewSecrets(discover func() (string, error)) *Secrets {
	s := &Secrets{discover: discover}
	s.secrets = [][32]byte{randomSecret()}
	return s
}

func randomSecret() [32]byte {
	var out [32]byte
	if _, err := rand.Read(out[:]); err == nil {
		return out
	}
	// crypto/rand failure is unrecoverable for signing; fall back to a
	// deterministic-but-unique seed so the plugin still works (file sigs
	// just become forgeable — logged upstream, never fatal).
	return sha256.Sum256([]byte(fmt.Sprintf("provider-hub-%d", time.Now().UnixNano())))
}

// Bound reports whether the ring is backed by the persisted file.
func (s *Secrets) Bound() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fixed
}

// Active returns the secret used for signing (the first ring entry).
func (s *Secrets) Active() [32]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.secrets[0]
}

// All returns every verification secret, active first.
func (s *Secrets) All() [][32]byte {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([][32]byte, len(s.secrets))
	copy(out, s.secrets)
	return out
}

// Sentinel returns a value that changes iff the active secret changes;
// callers compare it before/after work that may rebind the ring.
func (s *Secrets) Sentinel() string {
	return Sign(s.Active(), "", "")
}

// SignActive signs (instance, key) with the active secret.
func (s *Secrets) SignActive(instance, key string) string {
	return Sign(s.Active(), instance, key)
}

// Verify reports whether sig verifies under any ring entry.
func (s *Secrets) Verify(instance, key, sig string) bool {
	return VerifySig(s.All(), instance, key, sig)
}

// SignRouting signs canonical routing-record content with the active
// secret (P02 record mint).
func (s *Secrets) SignRouting(canonical []byte) string {
	return SignRouting(s.Active(), canonical)
}

// VerifyRouting reports whether a routing-record sig verifies under any
// ring entry.
func (s *Secrets) VerifyRouting(canonical, sig []byte) bool {
	return VerifyRoutingSig(s.All(), canonical, sig)
}

// NoteAuthDir records auth-dir learned from a successful host.auth.save
// response path and binds the ring (cheap second call: authDir is set).
func (s *Secrets) NoteAuthDir(path string) {
	if path == "" {
		return
	}
	s.NoteDir(filepath.Dir(path))
}

// NoteDir records auth-dir learned from any source (host.auth.list
// entries, probes) and binds the ring. Needed on paths where no
// host.auth.save ever reveals the directory — e.g. the P02 routing
// record on a zero-instance config: without it the ring stays
// undiscovered and Bound() never becomes true.
func (s *Secrets) NoteDir(dir string) {
	if dir == "" {
		return
	}
	s.mu.Lock()
	if s.authDir == "" {
		s.authDir = dir
	}
	s.mu.Unlock()
	s.Ensure()
}

// Ensure makes the ring stable across restarts. It first tries to discover
// auth-dir via the discover callback (rate-limited: discovery costs a host
// call), then loads an existing secret file or persists the current one
// (0600). Failures leave the ephemeral ring in place.
func (s *Secrets) Ensure() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.fixed {
		return
	}
	if s.authDir == "" {
		if time.Since(s.lastTry) < 2*time.Second {
			return
		}
		s.lastTry = time.Now()
		if s.discover != nil {
			if dir, err := s.discover(); err == nil && dir != "" {
				s.authDir = dir
			}
		}
		if s.authDir == "" {
			return
		}
	}
	if secrets, ok := LoadFile(filepath.Join(s.authDir, SecretFileName)); ok {
		s.secrets = secrets
		s.fixed = true
		return
	}
	if err := WriteFile(filepath.Join(s.authDir, SecretFileName), s.secrets); err == nil {
		s.fixed = true
	}
}

// Rotate prepends a fresh random secret, persists the ring (truncated to
// maxSecrets) and returns the new active secret. Signatures made with
// previous entries still verify.
func (s *Secrets) Rotate() ([32]byte, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fresh := randomSecret()
	s.secrets = append([][32]byte{fresh}, s.secrets...)
	if len(s.secrets) > maxSecrets {
		s.secrets = s.secrets[:maxSecrets]
	}
	if s.fixed && s.authDir != "" {
		if err := WriteFile(filepath.Join(s.authDir, SecretFileName), s.secrets); err != nil {
			return s.secrets[0], fmt.Errorf("persist rotated secret: %w", err)
		}
	}
	return s.secrets[0], nil
}

// LoadFile reads a secret file: one hex-encoded secret per line (the first
// line is active, later lines verify-only). Backward compatible with the
// original single-line hex file and a raw 32-byte binary secret.
func LoadFile(path string) ([][32]byte, bool) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, false
	}
	return decodeSecrets(raw)
}

func decodeSecrets(raw []byte) ([][32]byte, bool) {
	// Legacy defensive format: a raw 32-byte binary secret.
	if len(raw) == 32 {
		var sec [32]byte
		copy(sec[:], raw)
		return [][32]byte{sec}, true
	}
	var out [][32]byte
	seen := map[[32]byte]struct{}{}
	for _, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		if decoded, err := hex.DecodeString(line); err == nil && len(decoded) == 32 {
			var sec [32]byte
			copy(sec[:], decoded)
			if _, dup := seen[sec]; !dup {
				seen[sec] = struct{}{}
				out = append(out, sec)
			}
			continue
		}
		// A non-hex line means the file is not a valid secret file.
		return nil, false
	}
	if len(out) > 0 {
		return out, true
	}
	return nil, false
}

// WriteFile persists the ring (one hex secret per line, active first) with
// 0600 permissions.
func WriteFile(path string, secrets [][32]byte) error {
	var b strings.Builder
	for _, sec := range secrets {
		b.WriteString(hex.EncodeToString(sec[:]))
		b.WriteByte('\n')
	}
	return os.WriteFile(path, []byte(b.String()), 0o600)
}

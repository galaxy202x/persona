package readonlyreport

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"strings"
	"sync"
	"time"
)

const (
	// Token length stays 64 hex characters. Its 8-character prefix is the
	// process generation, letting a restarted node reject an old token as stale
	// instead of silently treating it as an unknown credential.
	tokenLen     = 64
	epochHexLen  = 8
	tokenEntropy = tokenLen - epochHexLen
)

// Status values returned by Check.
const (
	StatusMissing = "missing"
	StatusLive    = "live"
	StatusPending = "pending"
	StatusDead    = "dead"
)

type grant struct {
	pane, session string
	ready         chan struct{}
	binary        binaryIdentity
	verified      bool
	issuedAt      time.Time
	expiresAt     time.Time
	graceUntil    time.Time
}

// Registry holds a node process's reporting grants. A resident process shares
// one Registry across its Node generations through connectionCarry; when
// opened with a private 0600 store path (OpenShared), bound grants survive
// resident node hot restarts and in-place upgrades while preserving strict
// PeerTrusted, ownership, TTL and live-session checks.
type Registry struct {
	mu        sync.Mutex
	epoch     string
	grants    map[string]*grant
	shared    bool
	held      []heldImage
	storePath string
	logf      func(string, ...any)
	now       func() time.Time
	ttl       time.Duration
	hashCache map[binaryHashKey]string
}

// New returns a Registry owned by one standalone Node/process.
func New() *Registry {
	return &Registry{grants: map[string]*grant{}}
}

// NewShared returns a Registry carried across Node generations in one resident
// process.
func NewShared() *Registry {
	r := New()
	r.shared = true
	return r
}

// OpenShared returns a shared Registry backed by a private 0600 grant file so
// live bound grants survive resident node hot restarts and upgrades. Invalid,
// tampered, symlinked, wrong-owner, wrong-mode, or expired grant files fail
// closed (nothing loaded from them).
func OpenShared(storePath string, logf func(string, ...any)) *Registry {
	return openSharedWithClock(storePath, logf, nil, defaultGrantTTL)
}

func openSharedWithClock(storePath string, logf func(string, ...any), now func() time.Time, ttl time.Duration) *Registry {
	r := NewShared()
	r.storePath = storePath
	r.logf = logf
	r.now = now
	r.ttl = ttl
	r.mu.Lock()
	if err := r.loadPersistedLocked(); err != nil {
		r.logPersist("readonlyreport: ignore unsafe grant store: %v", err)
		r.grants = map[string]*grant{}
	}
	r.mu.Unlock()
	return r
}

func (r *Registry) nowTime() time.Time {
	if r != nil && r.now != nil {
		return r.now()
	}
	return time.Now()
}

func (r *Registry) grantTTL() time.Duration {
	if r != nil && r.ttl > 0 {
		return r.ttl
	}
	return defaultGrantTTL
}

// GrantView is an immutable view of one grant for the RPC path.
type GrantView struct {
	session  string
	pane     string
	ready    <-chan struct{}
	verified bool
}

func (g GrantView) Session() string        { return g.session }
func (g GrantView) Pane() string           { return g.pane }
func (g GrantView) Ready() <-chan struct{} { return g.ready }
func (g GrantView) Verified() bool         { return g.verified }

func (r *Registry) ensureEpochLocked() (string, error) {
	if r.epoch == "" {
		var b [epochHexLen / 2]byte
		if _, err := rand.Read(b[:]); err != nil {
			return "", err
		}
		r.epoch = hex.EncodeToString(b[:])
	}
	return r.epoch, nil
}

func randomTokenEntropy() (string, error) {
	var b [tokenEntropy / 2]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func isHexToken(s string) bool {
	if len(s) != tokenLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

// Issue adds an unbound grant and prunes bound grants proven dead in p.
func (r *Registry) Issue(binary string, p Presence) (string, error) {
	identity := identifyBinary(binary)
	if r.storePath != "" && identity.info != nil {
		identity.sha256 = r.cachedBinarySHA256(binary, identity.info)
	}
	entropy, err := randomTokenEntropy()
	if err != nil {
		return "", err
	}
	file, info := holdImage(binary)
	r.mu.Lock()
	defer r.mu.Unlock()
	epoch, err := r.ensureEpochLocked()
	if err != nil {
		if file != nil {
			_ = file.Close()
		}
		return "", err
	}
	if r.grants == nil {
		r.grants = map[string]*grant{}
	}
	if r.pruneLocked(p) {
		r.persistLocked()
	}
	identity.info = r.keepLocked(file, info)
	if dev, ino, ok := fileIDOf(identity.info); ok {
		identity.dev, identity.ino, identity.hasFileID = dev, ino, true
	}
	now := r.nowTime()
	token := epoch + entropy
	r.grants[token] = &grant{
		ready:     make(chan struct{}),
		binary:    identity,
		issuedAt:  now,
		expiresAt: now.Add(r.grantTTL()),
	}
	return token, nil
}

// Bind binds token to pane and session. waiting keeps the ready channel open
// until a waiting row is attached to its thread, preserving the terminal waiting
// start order. Binding revokes any other grant for the same pane or session.
func (r *Registry) Bind(token, pane, session string, waiting bool) bool {
	return r.BindWithGrace(token, pane, session, waiting, 0)
}

// BindWithGrace behaves like Bind and optionally grants a bounded startup
// liveness window (used when Herdr restores a Codex pane before the host
// snapshot observes the restarted process).
func (r *Registry) BindWithGrace(token, pane, session string, waiting bool, grace time.Duration) bool {
	if token == "" || pane == "" || session == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	g, ok := r.grants[token]
	if !ok {
		return false
	}
	for other, candidate := range r.grants {
		if other != token && (candidate.pane == pane || candidate.session == session) {
			r.revokeLocked(other)
		}
	}
	if g, ok = r.grants[token]; !ok {
		return false
	}
	g.pane, g.session = pane, session
	if grace > 0 {
		g.graceUntil = r.nowTime().Add(grace)
	}
	if g.ready != nil && !waiting {
		close(g.ready)
		g.ready = nil
	}
	r.persistLocked()
	return true
}

// MarkVerified records that token's persona_reports MCP helper completed a
// clean tool discovery with all required reporting tools.
func (r *Registry) MarkVerified(token string) {
	if r == nil || token == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if g, ok := r.grants[token]; ok && !g.verified {
		g.verified = true
		if g.pane != "" && g.session != "" && g.ready == nil {
			r.persistLocked()
		}
	}
}

// Verified reports whether token is active and its persona_reports channel has
// been verified ready.
func (r *Registry) Verified(token string) bool {
	if r == nil || token == "" {
		return false
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	g, ok := r.grants[token]
	return ok && g.verified
}

// RebindPane moves grants bound to pane/oldSession to newSession when a waiting
// row attaches to its real thread, keeping any other grant for the pane or new
// session from surviving.
func (r *Registry) RebindPane(pane, oldSession, newSession string) {
	if r == nil || pane == "" || oldSession == "" || newSession == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	changed := false
	for token, g := range r.grants {
		if g.pane != pane || g.session != oldSession {
			continue
		}
		for other, candidate := range r.grants {
			if other != token && (candidate.pane == pane || candidate.session == newSession) {
				r.revokeLocked(other)
			}
		}
		if g, ok := r.grants[token]; ok {
			g.session = newSession
			if g.ready != nil {
				close(g.ready)
				g.ready = nil
			}
			changed = true
		}
	}
	if changed {
		r.persistLocked()
	}
}

func (r *Registry) revokeLocked(token string) bool {
	if g, ok := r.grants[token]; ok {
		if g.ready != nil {
			close(g.ready)
		}
		delete(r.grants, token)
		return true
	}
	return false
}

func (r *Registry) Revoke(token string) {
	if r == nil {
		return
	}
	r.mu.Lock()
	if r.revokeLocked(token) {
		r.persistLocked()
	}
	r.mu.Unlock()
}

func (r *Registry) RevokePane(pane string) {
	if r == nil || pane == "" {
		return
	}
	r.mu.Lock()
	changed := false
	for token, g := range r.grants {
		if g.pane == pane && r.revokeLocked(token) {
			changed = true
		}
	}
	if changed {
		r.persistLocked()
	}
	r.mu.Unlock()
}

func (r *Registry) RevokeSession(session string) {
	if r == nil || session == "" {
		return
	}
	r.mu.Lock()
	changed := false
	for token, g := range r.grants {
		if g.session == session && r.revokeLocked(token) {
			changed = true
		}
	}
	if changed {
		r.persistLocked()
	}
	r.mu.Unlock()
}

// RevokeAll drops every in-memory grant, closes the issued binaries it holds
// and returns how many grants were removed. For a persistent shared resident
// registry (OpenShared), already-persisted live bound grants stay on disk so
// the restarted resident process can reload and re-validate them.
func (r *Registry) RevokeAll() int {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	count := len(r.grants)
	for token := range r.grants {
		r.revokeLocked(token)
	}
	r.grants = nil
	r.releaseHeldLocked()
	return count
}

// RevokeAllOwned drops every grant for a standalone Node when its Serve ends.
// A shared resident registry survives Node replacement and is cleared only when
// the process exits.
func (r *Registry) RevokeAllOwned() int {
	if r == nil || r.shared {
		return 0
	}
	return r.RevokeAll()
}

// Prune drops bound grants whose session is no longer live (or whose TTL has
// expired) once p is ready.
func (r *Registry) Prune(p Presence) {
	if r == nil || (p.hostReady == nil && !p.ready) {
		return
	}
	r.mu.Lock()
	if r.pruneLocked(p) {
		r.persistLocked()
	}
	r.mu.Unlock()
}

func (r *Registry) grantLive(g *grant, p Presence, now time.Time) bool {
	if !g.expiresAt.IsZero() && !now.Before(g.expiresAt) {
		return false
	}
	if !g.graceUntil.IsZero() && now.Before(g.graceUntil) {
		origStarting := p.starting
		p.starting = func(pane string) bool {
			if pane == g.pane {
				return true
			}
			return origStarting != nil && origStarting(pane)
		}
	}
	return SessionLive(g.session, g.pane, p)
}

func (r *Registry) pruneLocked(p Presence) bool {
	if p.hostReady == nil && !p.ready {
		return false
	}
	now := r.nowTime()
	changed := false
	for token, g := range r.grants {
		if !g.expiresAt.IsZero() && !now.Before(g.expiresAt) {
			if r.revokeLocked(token) {
				changed = true
			}
			continue
		}
		if g.pane == "" || g.session == "" || !p.ReadyFor(g.pane) {
			continue
		}
		if !r.grantLive(g, p, now) {
			if r.revokeLocked(token) {
				changed = true
			}
		}
	}
	return changed
}

// Check looks up token and verifies its bound session against p. A dead or
// expired grant is revoked; an unbound grant is live for discovery and waits
// on ready for calls; a pending registry (state still loading or no host
// snapshot yet) is not revoked.
func (r *Registry) Check(token string, p Presence) (GrantView, string) {
	if r == nil {
		return GrantView{}, StatusMissing
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	g, ok := r.grants[token]
	if !ok {
		return GrantView{}, StatusMissing
	}
	now := r.nowTime()
	view := GrantView{session: g.session, pane: g.pane, ready: g.ready, verified: g.verified}
	if !g.expiresAt.IsZero() && !now.Before(g.expiresAt) {
		r.revokeLocked(token)
		r.persistLocked()
		return view, StatusDead
	}
	if g.session == "" {
		return view, StatusLive
	}
	if !p.ReadyFor(g.pane) {
		return view, StatusPending
	}
	if !r.grantLive(g, p, now) {
		r.revokeLocked(token)
		r.persistLocked()
		return view, StatusDead
	}
	return view, StatusLive
}

// Has reports whether token is still granted (for tests and diagnostics).
func (r *Registry) Has(token string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	_, ok := r.grants[token]
	return ok
}

// Len returns the number of active grants.
func (r *Registry) Len() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.grants)
}

// Grant returns a bound grant view for tests.
func (r *Registry) Grant(token string) (GrantView, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	g, ok := r.grants[token]
	if !ok {
		return GrantView{}, false
	}
	return GrantView{session: g.session, pane: g.pane, ready: g.ready, verified: g.verified}, true
}

// Epoch returns the process token prefix (for tests and diagnostics).
func (r *Registry) Epoch() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	epoch, _ := r.ensureEpochLocked()
	return epoch
}

func (r *Registry) MissingMessage(token string) string {
	if r == nil {
		return "invalid read-only report grant"
	}
	r.mu.Lock()
	epoch, _ := r.ensureEpochLocked()
	r.mu.Unlock()
	return missingMessage(token, epoch)
}

func missingMessage(token, epoch string) string {
	if epoch != "" && isHexToken(token) && !strings.HasPrefix(token, epoch) {
		return StaleRestartMessage()
	}
	return "invalid read-only report grant"
}

// Access returns the grant view, status and refusal message for an RPC kind.
// Pending grants are allowed only for filtered tool discovery; calls wait for
// readiness and are not revoked while the Node catches up after a reconnect.
func (r *Registry) Access(token string, p Presence, kind string) (GrantView, string, string) {
	view, status := r.Check(token, p)
	switch status {
	case StatusMissing:
		return view, status, r.MissingMessage(token)
	case StatusDead:
		return view, status, StaleGrantMessage()
	case StatusPending:
		if kind != "mcp.tools" {
			return view, status, PendingGrantMessage()
		}
	}
	return view, status, ""
}

func StaleGrantMessage() string {
	return "Read-only report grant has ended because its session or pane is no longer active"
}

func StaleRestartMessage() string {
	return "Read-only report grant is stale after a node process restart; resume the session to issue a new grant"
}

func PendingGrantMessage() string {
	return "Read-only report session is not ready yet"
}

// PeerTrusted authenticates the local socket caller as the same-user personad
// mcp helper: argv must be exactly the `mcp` subcommand, and the program it
// runs must be the binary recorded at grant issuance or the node's current
// binary.
//
// On Linux (NodePeer) the program is the file the kernel is running for pid,
// compared by device and inode; no path is consulted. The Registry keeps the
// issued binary open, so its identity cannot pass to another file, and a helper
// still running a removed old version keeps matching it. For a grant reloaded
// after a node hot restart whose old binary was unlinked before restart,
// PeerTrusted requires both matching (dev, ino) AND a matching SHA-256 digest
// of /proc/<pid>/exe before trusting and holding that image.
//
// On macOS the check is by path: the kernel-recorded executable path and
// argv[0] must each hold, by file identity (or verified SHA-256 on a restored
// grant), the issued or current binary (binaryIdentity.matches), a different
// file at the same path is rejected, and a deleted issued path still
// authenticates its already-running helper.
func (r *Registry) PeerTrusted(token string, pid int, currentBinary string, peer Peer) bool {
	if pid <= 1 || peer.argv == nil || (peer.image == nil && peer.execPath == nil) {
		return false
	}
	peerArgv, err := peer.argv(pid)
	if err != nil || len(peerArgv) != 2 || peerArgv[1] != "mcp" {
		return false
	}
	r.mu.Lock()
	g := r.grants[token]
	var issued binaryIdentity
	if g != nil {
		issued = g.binary
	}
	r.mu.Unlock()
	if peer.image != nil {
		// Read the caller's image first: its running file keeps its inode while
		// the current binary is looked up, so equal identities are one file.
		image, err := peer.image(pid)
		if err != nil {
			return false
		}
		if issued.sameImage(image) || identifyBinary(currentBinary).sameImage(image) {
			return true
		}
		if issued.info == nil && issued.restored && issued.sha256 != "" && issued.hasFileID &&
			peer.imageDigest != nil && issued.sameFileID(image) {
			digest, derr := peer.imageDigest(pid)
			if derr != nil || subtle.ConstantTimeCompare([]byte(digest), []byte(issued.sha256)) != 1 {
				return false
			}
			if peer.openImage != nil {
				if file, opened, oerr := peer.openImage(pid); oerr == nil {
					if issued.sameFileID(opened) {
						r.mu.Lock()
						if cur := r.grants[token]; cur != nil && cur.binary.info == nil {
							cur.binary.info = r.keepLocked(file, opened)
							file = nil
						}
						r.mu.Unlock()
					}
					if file != nil {
						_ = file.Close()
					}
				}
			}
			return true
		}
		return false
	}
	peerExec, err := peer.execPath(pid)
	if err != nil {
		return false
	}
	current := identifyBinary(currentBinary)
	matches := func(path string) bool {
		if path == "" {
			return false
		}
		return issued.matches(path) || current.matches(path)
	}
	// Both the kernel executable path and argv[0] must name an allowed node
	// binary; argv[0] alone can be spoofed by an unrelated executable.
	return matches(peerExec) && matches(peerArgv[0])
}

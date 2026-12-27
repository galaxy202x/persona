package runtimereg

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/nodeproto"
)

// TokenTTL and cap bounds for single-use pending attestation tokens.
const (
	// DefaultOriginStartTTL is the node start budget: an origin token stays valid
	// through a cold start, the agy cold-start gate and the in-flight call.
	DefaultOriginStartTTL  = nodeproto.SessionStartSeconds * time.Second
	DefaultOriginQueuedTTL = 20 * time.Minute
	maxPendingStarts       = 256
	MaxOriginEpochs        = 4096
)

// PendingToken is the exported alias of the unexported token record. An alias
// declares no app-exported-record; the node kernel aliases its root
// pendingOriginStart/pendingGuestStart types onto the matching instantiation.
type PendingToken[H comparable] = token[H]

// token is one single-use pending origin/guest attestation. H is the concrete
// connection identity the node kernel owns (its *runtimeConn); the book treats
// it opaquely and requires comparability so host identity is pointer equality.
// Every field is unexported: the package starts at zero app-exported-record
// counts, and the node kernel reaches the few white-box fields through accessors.
type token[H comparable] struct {
	host              H
	token             string
	origin            string
	launcher          string
	cwd               string
	kind              string
	tools             []string
	roomSessionID     string
	expectedSessionID string
	allowTransition   bool
	epoch             uint64
	expiresAt         time.Time
	consumed          bool
	aborted           bool
	attestedSessionID string
	knownBefore       map[string]bool
	confirmVisitor    func(string) error
}

// NewToken builds a pending token record.
func NewToken[H comparable](host H, tok, origin, launcher, cwd, kind string, tools []string, roomSessionID, expectedSessionID string, allowTransition bool, epoch uint64, now time.Time, ttl time.Duration) *PendingToken[H] {
	return &token[H]{
		host:              host,
		token:             tok,
		origin:            origin,
		launcher:          launcher,
		cwd:               cwd,
		kind:              kind,
		tools:             slices.Clone(tools),
		roomSessionID:     roomSessionID,
		expectedSessionID: expectedSessionID,
		allowTransition:   allowTransition,
		epoch:             epoch,
		expiresAt:         now.Add(ttl),
	}
}

// Epoch returns the revocation epoch captured at begin.
func (t *token[H]) Epoch() uint64 {
	if t == nil {
		return 0
	}
	return t.epoch
}

// SetAborted marks the token aborted (the node's white-box persist hook).
func (t *token[H]) SetAborted(v bool) {
	if t == nil {
		return
	}
	t.aborted = v
}

// AttestedSession returns the session id recorded after attestation.
func (t *token[H]) AttestedSession() string {
	if t == nil {
		return ""
	}
	return t.attestedSessionID
}

// ExpectedSession returns the bound session id.
func (t *token[H]) ExpectedSession() string {
	if t == nil {
		return ""
	}
	return t.expectedSessionID
}

// Host returns the owning connection identity.
func (t *token[H]) Host() H {
	var zero H
	if t == nil {
		return zero
	}
	return t.host
}

// Launcher returns the launcher captured at begin.
func (t *token[H]) Launcher() string {
	if t == nil {
		return ""
	}
	return t.launcher
}

// Cwd returns the working directory captured at begin.
func (t *token[H]) Cwd() string {
	if t == nil {
		return ""
	}
	return t.cwd
}

// Kind returns the guest kind.
func (t *token[H]) Kind() string {
	if t == nil {
		return ""
	}
	return t.kind
}

// Tools returns a copy of the canonical guest tool allowlist.
func (t *token[H]) Tools() []string {
	if t == nil {
		return nil
	}
	return slices.Clone(t.tools)
}

// RoomSession returns the provisional guest room session id.
func (t *token[H]) RoomSession() string {
	if t == nil {
		return ""
	}
	return t.roomSessionID
}

// AllowTransition reports whether the token permits an origin transition.
func (t *token[H]) AllowTransition() bool {
	if t == nil {
		return false
	}
	return t.allowTransition
}

// AbortFlag returns a pointer to the abort flag for the bind fence.
func (t *token[H]) AbortFlag() *bool {
	if t == nil {
		return nil
	}
	return &t.aborted
}

// SetVisitorBinding installs the confirmation required before the new worker may run.
func (t *token[H]) SetVisitorBinding(confirm func(string) error) {
	if t == nil {
		return
	}
	t.confirmVisitor = confirm
}

func (t *token[H]) ConfirmVisitor(id string) error {
	if t != nil && t.confirmVisitor != nil {
		return t.confirmVisitor(id)
	}
	return nil
}

// SetKnownBefore records the session ids already known on the node before a fresh start.
func (t *token[H]) SetKnownBefore(before map[string]bool) {
	if t == nil {
		return
	}
	t.knownBefore = before
}

// KnownBefore reports whether sid was already known on the node before this start began.
func (t *token[H]) KnownBefore(sid string) bool { return t != nil && t.knownBefore[sid] }

// CanonicalTools trims, drops empty entries, sorts and deduplicates guest tool
// allowlists so attestation matches the companion's normalized policy.
func CanonicalTools(tools []string) []string {
	out := make([]string, 0, len(tools))
	for _, tool := range tools {
		if s := strings.TrimSpace(tool); s != "" {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// pruneExpired drops expired records. Callers hold the registry lock.
func pruneExpired[H comparable](tokens map[string]*PendingToken[H], now time.Time) {
	for tok, rec := range tokens {
		if rec == nil || (!rec.expiresAt.IsZero() && !now.Before(rec.expiresAt)) {
			delete(tokens, tok)
		}
	}
}

// Begin inserts rec after pruning expiry and enforcing the cap by evicting the
// oldest expiry. The caller supplies rec with its expiry already set via
// NewToken; Begin only manages the map and cap.
func Begin[H comparable](tokens map[string]*PendingToken[H], rec *PendingToken[H], now time.Time) {
	if tokens == nil || rec == nil {
		return
	}
	pruneExpired(tokens, now)
	if _, exists := tokens[rec.token]; !exists {
		for len(tokens) >= maxPendingStarts {
			var oldestTok string
			var oldestAt time.Time
			var oldestNil bool
			for k, v := range tokens {
				if oldestTok == "" {
					oldestTok, oldestNil = k, v == nil
					if v != nil {
						oldestAt = v.expiresAt
					}
					continue
				}
				if v == nil {
					if !oldestNil || k < oldestTok {
						oldestTok, oldestNil, oldestAt = k, true, time.Time{}
					}
					continue
				}
				if oldestNil {
					continue
				}
				if v.expiresAt.Before(oldestAt) || (v.expiresAt.Equal(oldestAt) && k < oldestTok) {
					oldestTok, oldestAt = k, v.expiresAt
				}
			}
			if oldestTok == "" {
				break
			}
			delete(tokens, oldestTok)
		}
	}
	tokens[rec.token] = rec
}

// End deletes a token, marking it aborted when it never attested.
func End[H comparable](tokens map[string]*PendingToken[H], tok string) {
	if tok == "" {
		return
	}
	if rec := tokens[tok]; rec != nil && rec.attestedSessionID == "" {
		rec.aborted = true
	}
	delete(tokens, tok)
}

// Abort removes a token and marks it aborted unless it attested.
func Abort[H comparable](tokens map[string]*PendingToken[H], rec *PendingToken[H]) {
	if rec == nil {
		return
	}
	delete(tokens, rec.token)
	if rec.attestedSessionID == "" {
		rec.aborted = true
	}
}

// AbortIfUnattested removes a token and returns its attested session when the
// consumed record already attested; otherwise it aborts and returns false.
func AbortIfUnattested[H comparable](tokens map[string]*PendingToken[H], rec *PendingToken[H]) (string, bool) {
	if rec == nil {
		return "", false
	}
	delete(tokens, rec.token)
	if rec.consumed && rec.attestedSessionID != "" {
		return rec.attestedSessionID, true
	}
	rec.aborted = true
	return "", false
}

// ReleaseForCall applies the post-call TTL retention rule: a session-bound,
// non-transition token for a queued success or a deadline timeout keeps a
// bounded TTL so the in-flight attestation can still settle; every other case
// deletes it.
func ReleaseForCall[H comparable](tokens map[string]*PendingToken[H], rec *PendingToken[H], queued bool, callErr error, now time.Time, queueTTL, ttl time.Duration) {
	if rec == nil {
		return
	}
	if rec.expectedSessionID != "" && !rec.allowTransition {
		var keepTTL time.Duration
		switch {
		case callErr == nil && queued:
			keepTTL = queueTTL
		case errors.Is(callErr, context.DeadlineExceeded):
			keepTTL = ttl
		}
		if keepTTL > 0 {
			if !rec.consumed && tokens[rec.token] == rec {
				rec.expiresAt = now.Add(keepTTL)
			}
			return
		}
	}
	delete(tokens, rec.token)
	if rec.attestedSessionID == "" {
		rec.aborted = true
	}
}

// ConsumeOrigin validates and consumes an origin token.
func ConsumeOrigin[H comparable](tokens map[string]*PendingToken[H], host H, tok, origin, sessionID string, now time.Time) (*PendingToken[H], error) {
	if tok == "" {
		return nil, fmt.Errorf("invalid origin_token")
	}
	rec := tokens[tok]
	if rec == nil || rec.host != host || rec.consumed {
		return nil, fmt.Errorf("invalid or expired origin_token")
	}
	if !rec.expiresAt.IsZero() && !now.Before(rec.expiresAt) {
		delete(tokens, tok)
		return nil, fmt.Errorf("invalid or expired origin_token")
	}
	if rec.origin != origin {
		return nil, fmt.Errorf("origin mismatch")
	}
	if rec.expectedSessionID != "" && rec.expectedSessionID != sessionID {
		return nil, fmt.Errorf("session_id mismatch")
	}
	rec.consumed = true
	delete(tokens, tok)
	return rec, nil
}

// ConsumeGuest validates and consumes a guest token, including normalized tool
// equality.
func ConsumeGuest[H comparable](tokens map[string]*PendingToken[H], host H, tok, kind string, tools []string, sessionID string, now time.Time) (*PendingToken[H], error) {
	if tok == "" {
		return nil, fmt.Errorf("invalid guest_token")
	}
	rec := tokens[tok]
	if rec == nil || rec.host != host || rec.consumed {
		return nil, fmt.Errorf("invalid or expired guest_token")
	}
	if !rec.expiresAt.IsZero() && !now.Before(rec.expiresAt) {
		delete(tokens, tok)
		return nil, fmt.Errorf("invalid or expired guest_token")
	}
	if rec.kind != kind {
		return nil, fmt.Errorf("guest kind mismatch")
	}
	for _, t := range tools {
		if strings.TrimSpace(t) != t {
			return nil, fmt.Errorf("guest tools mismatch")
		}
	}
	canonTools := CanonicalTools(tools)
	if len(rec.tools) == 0 || len(canonTools) == 0 || len(canonTools) != len(tools) || !slices.Equal(rec.tools, canonTools) {
		return nil, fmt.Errorf("guest tools mismatch")
	}
	if rec.expectedSessionID != "" && rec.expectedSessionID != sessionID {
		return nil, fmt.Errorf("session_id mismatch")
	}
	rec.consumed = true
	delete(tokens, tok)
	return rec, nil
}

// RecordAttested marks a live token attested; false when aborted.
func RecordAttested[H comparable](rec *PendingToken[H], sessionID string) bool {
	if rec == nil || rec.aborted {
		return false
	}
	rec.attestedSessionID = sessionID
	return true
}

// AttestedSession returns the attested session for a consumed token.
func AttestedSession[H comparable](rec *PendingToken[H]) (string, bool) {
	if rec == nil {
		return "", false
	}
	return rec.attestedSessionID, rec.consumed && rec.attestedSessionID != ""
}

// RevokeForSession deletes tokens bound to session whose host matches.
// hostMatch receives the record and returns whether its connection is the
// revoked one.
func RevokeForSession[H comparable](tokens map[string]*PendingToken[H], sessionID string, hostMatch func(*PendingToken[H]) bool) {
	if sessionID == "" || hostMatch == nil {
		return
	}
	for tok, rec := range tokens {
		if rec != nil && rec.expectedSessionID == sessionID && hostMatch(rec) {
			delete(tokens, tok)
		}
	}
}

// BumpEpoch increments the revocation sequence and records the session epoch.
func BumpEpoch(epochs map[string]uint64, seq uint64, sessionID string) (map[string]uint64, uint64) {
	if epochs == nil {
		epochs = map[string]uint64{}
	}
	seq++
	epochs[sessionID] = seq
	return epochs, seq
}

// EpochMatches reports whether the stored epoch equals expected.
func EpochMatches(epochs map[string]uint64, sessionID string, expected uint64) bool {
	return epochs[sessionID] == expected
}

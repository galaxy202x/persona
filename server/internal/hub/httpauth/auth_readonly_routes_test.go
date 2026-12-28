package httpauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"pgregory.net/rapid"
)

type readOnlyStubStore struct {
	mu          sync.Mutex
	tokens      []db.DeviceToken
	failID      string
	failErr     error
	onRevokeOne func(id string)
}

func (s *readOnlyStubStore) CreateDeviceToken(_ context.Context, t db.DeviceToken, _ string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens = append(s.tokens, t)
	return nil
}

func (s *readOnlyStubStore) RedeemPairToken(context.Context, string, db.DeviceToken, string) (bool, error) {
	return false, nil
}

func (s *readOnlyStubStore) DeviceTokens(context.Context) ([]db.DeviceToken, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.DeviceToken, len(s.tokens))
	copy(out, s.tokens)
	return out, nil
}

func (s *readOnlyStubStore) RevokeDeviceToken(_ context.Context, id string) (bool, error) {
	if s.onRevokeOne != nil {
		s.onRevokeOne(id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failID != "" && id == s.failID {
		return false, s.failErr
	}
	now := time.Now().UTC()
	for i := range s.tokens {
		if s.tokens[i].ID == id {
			if s.tokens[i].RevokedAt != nil {
				return false, nil
			}
			s.tokens[i].RevokedAt = &now
			return true, nil
		}
	}
	return false, nil
}

type trackingLocker struct {
	mu      sync.Mutex
	locks   atomic.Int64
	unlocks atomic.Int64
}

func (l *trackingLocker) Lock() {
	l.mu.Lock()
	l.locks.Add(1)
}

func (l *trackingLocker) Unlock() {
	l.unlocks.Add(1)
	l.mu.Unlock()
}

func TestReadOnlyRevokeAllPartialFailureDisconnectsAndPropagates(t *testing.T) {
	exp := time.Now().UTC().Add(time.Hour)
	store := &readOnlyStubStore{
		tokens: []db.DeviceToken{
			{ID: "dev_ro1", Name: "first", Role: readOnlyCredentialRole, Kind: readOnlyCredentialRole, ExpiresAt: &exp},
			{ID: "dev_ro2", Name: "second", Role: readOnlyCredentialRole, Kind: readOnlyCredentialRole, ExpiresAt: &exp},
			{ID: "dev_ro3", Name: "third", Role: readOnlyCredentialRole, Kind: readOnlyCredentialRole, ExpiresAt: &exp},
		},
		failID:  "dev_ro2",
		failErr: errors.New("transient store failure"),
	}

	var mu sync.Mutex
	var revokedIDs []string
	var disconnects int
	var broadcasts int
	var lock trackingLocker

	mux := http.NewServeMux()
	RegisterReadOnlySessionRoutes(mux, ReadOnlyDeps{
		MasterLoopback:    func(*http.Request) bool { return true },
		SessionsAllowed:   func() bool { return true },
		Store:             func() TokenStore { return store },
		Mu:                &lock,
		RandomHex:         func(int) string { return "000000" },
		HashToken:         func(s string) string { return s },
		Logf:              func(string, ...any) {},
		Revoked:           func(id string) { mu.Lock(); revokedIDs = append(revokedIDs, id); mu.Unlock() },
		DisconnectClients: func() { mu.Lock(); disconnects++; mu.Unlock() },
		SendRevocations:   func() { mu.Lock(); broadcasts++; mu.Unlock() },
	})

	req := httptest.NewRequest(http.MethodDelete, "/api/v1/auth/readonly-sessions", nil)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500 (body=%s)", rec.Code, rec.Body.String())
	}
	if !slices.Equal(revokedIDs, []string{"dev_ro1"}) {
		t.Fatalf("revokedIDs = %v, want [dev_ro1]", revokedIDs)
	}
	if disconnects != 1 {
		t.Fatalf("DisconnectClients calls = %d, want 1 after partial revocation", disconnects)
	}
	if broadcasts != 1 {
		t.Fatalf("SendRevocations calls = %d, want 1 after partial revocation", broadcasts)
	}
}

func TestReadOnlyRevokeAllFirstTokenErrorSkipsBroadcast(t *testing.T) {
	exp := time.Now().UTC().Add(time.Hour)
	store := &readOnlyStubStore{
		tokens: []db.DeviceToken{
			{ID: "dev_ro1", Name: "first", Role: readOnlyCredentialRole, Kind: readOnlyCredentialRole, ExpiresAt: &exp},
		},
		failID:  "dev_ro1",
		failErr: errors.New("db unavailable"),
	}

	var disconnects, broadcasts int
	var lock trackingLocker
	mux := http.NewServeMux()
	RegisterReadOnlySessionRoutes(mux, ReadOnlyDeps{
		MasterLoopback:    func(*http.Request) bool { return true },
		SessionsAllowed:   func() bool { return true },
		Store:             func() TokenStore { return store },
		Mu:                &lock,
		RandomHex:         func(int) string { return "000000" },
		HashToken:         func(s string) string { return s },
		Logf:              func(string, ...any) {},
		Revoked:           func(string) {},
		DisconnectClients: func() { disconnects++ },
		SendRevocations:   func() { broadcasts++ },
	})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/auth/readonly-sessions", nil))
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status = %d, want 500", rec.Code)
	}
	if disconnects != 0 || broadcasts != 0 {
		t.Fatalf("no token was revoked: disconnects=%d broadcasts=%d, want 0/0", disconnects, broadcasts)
	}
}

func TestReadOnlyRevokeOneAcquiresSharedLock(t *testing.T) {
	exp := time.Now().UTC().Add(time.Hour)
	store := &readOnlyStubStore{
		tokens: []db.DeviceToken{
			{ID: "dev_ro1", Name: "first", Role: readOnlyCredentialRole, Kind: readOnlyCredentialRole, ExpiresAt: &exp},
		},
	}
	var lock trackingLocker
	mux := http.NewServeMux()
	RegisterReadOnlySessionRoutes(mux, ReadOnlyDeps{
		MasterLoopback:    func(*http.Request) bool { return true },
		SessionsAllowed:   func() bool { return true },
		Store:             func() TokenStore { return store },
		Mu:                &lock,
		RandomHex:         func(int) string { return "000000" },
		HashToken:         func(s string) string { return s },
		Logf:              func(string, ...any) {},
		Revoked:           func(string) {},
		DisconnectClients: func() {},
		SendRevocations:   func() {},
	})

	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/auth/readonly-sessions/dev_ro1", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200 (body=%s)", rec.Code, rec.Body.String())
	}
	if lock.locks.Load() != 1 || lock.unlocks.Load() != 1 {
		t.Fatalf("revokeOne lock count = (%d, %d), want (1, 1)", lock.locks.Load(), lock.unlocks.Load())
	}
}

func TestReadOnlyRevokeAllNotificationInvariantRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 8).Draw(rt, "numTokens")
		exp := time.Now().UTC().Add(time.Hour)
		past := time.Now().UTC().Add(-time.Hour)
		tokens := make([]db.DeviceToken, n)
		var activeRO []string
		for i := range n {
			id := fmt.Sprintf("dev_%d", i)
			role := rapid.SampledFrom([]string{readOnlyCredentialRole, "full"}).Draw(rt, "role")
			alreadyRevoked := rapid.Bool().Draw(rt, "alreadyRevoked")
			tok := db.DeviceToken{ID: id, Name: id, Role: role, Kind: role, ExpiresAt: &exp}
			if alreadyRevoked {
				tok.RevokedAt = &past
			} else if role == readOnlyCredentialRole {
				activeRO = append(activeRO, id)
			}
			tokens[i] = tok
		}

		failIdx := rapid.IntRange(-1, n-1).Draw(rt, "failIdx")
		failID := ""
		if failIdx >= 0 {
			failID = tokens[failIdx].ID
		}
		store := &readOnlyStubStore{
			tokens:  tokens,
			failID:  failID,
			failErr: errors.New("injected store error"),
		}

		var revokedCount, disconnects, broadcasts int
		var lock trackingLocker
		mux := http.NewServeMux()
		RegisterReadOnlySessionRoutes(mux, ReadOnlyDeps{
			MasterLoopback:    func(*http.Request) bool { return true },
			SessionsAllowed:   func() bool { return true },
			Store:             func() TokenStore { return store },
			Mu:                &lock,
			RandomHex:         func(int) string { return "000000" },
			HashToken:         func(s string) string { return s },
			Logf:              func(string, ...any) {},
			Revoked:           func(string) { revokedCount++ },
			DisconnectClients: func() { disconnects++ },
			SendRevocations:   func() { broadcasts++ },
		})

		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(http.MethodDelete, "/api/v1/auth/readonly-sessions", nil))

		failPos := slices.Index(activeRO, failID)
		if failPos >= 0 {
			if rec.Code != http.StatusInternalServerError {
				rt.Fatalf("expected 500 when failing on active read-only token %s, got %d", failID, rec.Code)
			}
			if revokedCount != failPos {
				rt.Fatalf("revokedCount = %d, want %d", revokedCount, failPos)
			}
			if revokedCount > 0 && (disconnects != 1 || broadcasts != 1) {
				rt.Fatalf("partial revocation (%d revoked) missed cleanup: disconnects=%d broadcasts=%d", revokedCount, disconnects, broadcasts)
			}
			if revokedCount == 0 && (disconnects != 0 || broadcasts != 0) {
				rt.Fatalf("zero revoked on error should not broadcast: disconnects=%d broadcasts=%d", disconnects, broadcasts)
			}
		} else {
			if rec.Code != http.StatusOK {
				rt.Fatalf("expected 200, got %d", rec.Code)
			}
			if revokedCount != len(activeRO) {
				rt.Fatalf("revokedCount = %d, want %d", revokedCount, len(activeRO))
			}
			if disconnects != 1 {
				rt.Fatalf("disconnects = %d, want 1", disconnects)
			}
			wantBroadcasts := 0
			if len(activeRO) > 0 {
				wantBroadcasts = 1
			}
			if broadcasts != wantBroadcasts {
				rt.Fatalf("broadcasts = %d, want %d", broadcasts, wantBroadcasts)
			}
		}
	})
}

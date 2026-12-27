package previeworigin

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/streams"
)

// TestDialStreamPassesTheOpenedMux locks the contract that DialStream dials through the exact
// streams.Mux it opened the stream on. The Hub machine adapter must not read Machine.portStreams()
// again between Open and the dial: if the machine disconnects in that gap the second read is nil and
// the dial error path's Abort panics, while a reconnect hands the dial/abort to a different mux.
func TestDialStreamPassesTheOpenedMux(t *testing.T) {
	first := streams.New(func(string, any) error { return nil })

	var lookups int
	var dialedMux *streams.Mux
	dialErr := errors.New("port dial failed")

	m := OriginMachine{
		Name: func() string { return "test-machine" },
		PortStreams: func() *streams.Mux {
			lookups++
			if lookups == 1 {
				return first
			}
			// The machine disconnects right after the first lookup; a second read returns nil.
			return nil
		},
		DialPortStream: func(_ context.Context, mux *streams.Mux, streamID string, _ int) error {
			dialedMux = mux
			if mux == nil {
				t.Fatal("DialPortStream received a nil mux")
			}
			if mux.Len() != 1 {
				t.Fatalf("mux Len = %d during dial, want 1", mux.Len())
			}
			// Mirror Machine.dialPortStream's failure path, which aborts on the mux it was given.
			mux.Abort(streamID, dialErr)
			return dialErr
		},
	}
	deps := OriginDeps{
		StreamID:    func() string { return "stream-1" },
		MaxStreams:  16,
		DialTimeout: func() time.Duration { return time.Second },
	}

	var rt OriginRuntime
	conn, err := rt.DialStream(deps, context.Background(), context.Background(), m, 4000)
	if conn != nil {
		_ = conn.Close()
	}
	if err == nil {
		t.Fatal("DialStream succeeded, want the dial error")
	}
	if lookups != 1 {
		t.Fatalf("PortStreams called %d times, want exactly 1", lookups)
	}
	if dialedMux != first {
		t.Fatalf("DialPortStream mux = %p, want the first mux %p", dialedMux, first)
	}
	if first.Len() != 0 {
		t.Fatalf("first mux Len = %d after abort, want 0", first.Len())
	}
}

func TestDeviceValidBackwardClockStepRefreshesCache(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	activeInStore := true
	lookups := 0
	deps := OriginDeps{
		Now:             func() time.Time { return now },
		IsDeviceRevoked: func(string) bool { return false },
		CheckDeviceActive: func(context.Context, string) (bool, bool, error) {
			lookups++
			return true, activeInStore, nil
		},
	}

	var rt OriginRuntime
	ok, err := rt.DeviceValid(deps, context.Background(), "dev-1", "")
	if err != nil || !ok || lookups != 1 {
		t.Fatalf("initial DeviceValid = (%v, %v), lookups=%d; want (true, nil), 1", ok, err, lookups)
	}

	// Step wall clock backward by 1 hour while the device becomes inactive in the store.
	now = now.Add(-time.Hour)
	activeInStore = false
	ok, err = rt.DeviceValid(deps, context.Background(), "dev-1", "")
	if err != nil || ok || lookups != 2 {
		t.Fatalf("after backward clock step DeviceValid = (%v, %v), lookups=%d; want (false, nil), 2", ok, err, lookups)
	}
}

func TestDeviceValidEvictsAtCapacityWhenUnexpiredOrAheadOfNow(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	var rt OriginRuntime
	rt.devices = make(map[string]originDeviceEntry, deviceCacheLimit)
	// Fill cache to capacity with entries that are still unexpired (and ahead of now after a backward step).
	for i := range deviceCacheLimit {
		id := "dev-" + string(rune('a'+(i%26))) + "-" + time.Duration(i).String()
		rt.devices[id] = originDeviceEntry{
			active:    true,
			checkedAt: now.Add(time.Duration(i+1) * time.Millisecond),
		}
	}
	deps := OriginDeps{
		Now:             func() time.Time { return now },
		IsDeviceRevoked: func(string) bool { return false },
		CheckDeviceActive: func(context.Context, string) (bool, bool, error) {
			return true, true, nil
		},
	}

	ok, err := rt.DeviceValid(deps, context.Background(), "dev-new", "")
	if err != nil || !ok {
		t.Fatalf("DeviceValid(dev-new) = (%v, %v), want (true, nil)", ok, err)
	}
	if got := len(rt.devices); got > deviceCacheLimit {
		t.Fatalf("device cache grew past cap: len=%d, limit=%d", got, deviceCacheLimit)
	}

	// Refill to capacity with fresh non-future entries (within TTL) and ensure cap still holds.
	rt.devices = make(map[string]originDeviceEntry, deviceCacheLimit)
	for i := range deviceCacheLimit {
		id := "fresh-" + time.Duration(i).String()
		rt.devices[id] = originDeviceEntry{
			active:    true,
			checkedAt: now.Add(-time.Duration(deviceCacheLimit-i) * time.Millisecond),
		}
	}
	if ok, err := rt.DeviceValid(deps, context.Background(), "fresh-new", ""); err != nil || !ok {
		t.Fatalf("DeviceValid(fresh-new) = (%v, %v), want (true, nil)", ok, err)
	}
	if got := len(rt.devices); got > deviceCacheLimit {
		t.Fatalf("fresh device cache grew past cap: len=%d, limit=%d", got, deviceCacheLimit)
	}
	if _, evicted := rt.devices["fresh-0s"]; evicted {
		t.Fatalf("expected oldest entry fresh-0s to be evicted at capacity")
	}
}

func TestDeviceValidFencesConcurrentRevocationDuringLookup(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	revoked := false
	checks := 0
	var rt OriginRuntime
	deps := OriginDeps{
		Now: func() time.Time { return now },
		IsDeviceRevoked: func(string) bool {
			checks++
			// Call 1 is the entry check; call 2 is the post-lookup check. Simulate a
			// revocation landing immediately after call 2 returns false, before DeviceValid
			// acquires rt.mu to populate the cache.
			if checks == 2 {
				revoked = true
				rt.RevokeDevice("dev-race")
				return false
			}
			return revoked
		},
		CheckDeviceActive: func(context.Context, string) (bool, bool, error) {
			return true, true, nil
		},
	}

	ok, err := rt.DeviceValid(deps, context.Background(), "dev-race", "")
	if err != nil || ok {
		t.Fatalf("DeviceValid during concurrent revoke = (%v, %v), want (false, nil)", ok, err)
	}
	rt.mu.Lock()
	entry, cached := rt.devices["dev-race"]
	rt.mu.Unlock()
	if cached && entry.active {
		t.Fatalf("revoked device was cached as active: %+v", entry)
	}
}

func TestKeysRejectsMissingSessionBoxKeyAndEffectivePortGuardsNilTLSPin(t *testing.T) {
	var rt OriginRuntime
	labelKey := make([]byte, 32)
	deps := OriginDeps{
		DeriveBoxKey: func(info string, n int) ([]byte, bool, error) {
			if info == "persona preview label v1" {
				return labelKey, true, nil
			}
			return nil, false, nil
		},
		Config: func() OriginConfig {
			return OriginConfig{
				PreviewCertFile: "cert.pem",
				PublicListen:    ":8443",
				TLSPin:          nil,
			}
		},
	}
	if _, skey, err := rt.Keys(deps); err == nil || skey != nil {
		t.Fatalf("Keys with missing session key = (skey=%v, err=%v), want error", skey, err)
	}
	if port := rt.EffectivePort(deps); port != 8443 {
		t.Fatalf("EffectivePort with nil TLSPin = %d, want 8443", port)
	}
}

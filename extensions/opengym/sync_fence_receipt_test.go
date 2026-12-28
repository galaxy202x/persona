package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type opengymRoundTripFunc func(*http.Request) (*http.Response, error)

func (f opengymRoundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestReceiptEvictionPreservesRecentReceiptsAtCapacity(t *testing.T) {
	f := newFakeGym(t)
	a := testApp(t, f, "")

	// Seed 499 older receipts, then perform write #500 and write #501 through real actions.do.
	a.doneMu.Lock()
	for i := range 499 {
		key := fmt.Sprintf("%s\x00seed-%03d", actScheduleDay, i)
		a.done[key] = writeReceipt{fingerprint: fmt.Sprintf("fp-%03d", i), text: fmt.Sprintf("old-%03d", i)}
	}
	a.doneMu.Unlock()

	args500 := map[string]any{"date": "2026-11-18", "rest": true}
	if _, err := call(t, a, "actions.do", actScheduleDay, args500, "req-500"); err != nil {
		t.Fatalf("write #500 failed: %v", err)
	}
	args501 := map[string]any{"date": "2026-11-19", "rest": true}
	if _, err := call(t, a, "actions.do", actScheduleDay, args501, "req-501"); err != nil {
		t.Fatalf("write #501 failed: %v", err)
	}
	args502 := map[string]any{"date": "2026-11-20", "rest": true}
	if _, err := call(t, a, "actions.do", actScheduleDay, args502, "req-502"); err != nil {
		t.Fatalf("write #502 failed: %v", err)
	}
	if got := f.nPuts(); got != 3 {
		t.Fatalf("puts after 500..502 = %d, want 3", got)
	}

	// Replaying writes #500 and #501 right after #502 must still hit the receipt cache
	// instead of executing duplicate PUTs because crossing 500 wiped the whole map.
	if _, err := call(t, a, "actions.do", actScheduleDay, args500, "req-500"); err != nil {
		t.Fatalf("replay of write #500 failed: %v", err)
	}
	if _, err := call(t, a, "actions.do", actScheduleDay, args501, "req-501"); err != nil {
		t.Fatalf("replay of write #501 failed: %v", err)
	}
	if got := f.nPuts(); got != 3 {
		t.Fatalf("replay of recent writes executed duplicate PUTs (puts=%d, want 3)", got)
	}

	a.doneMu.Lock()
	count := len(a.done)
	a.doneMu.Unlock()
	if count > 500 {
		t.Fatalf("done receipt count = %d, exceeds bound 500", count)
	}
}

func TestSyncFencesStaleConfigRotationAndIgnoresCancel(t *testing.T) {
	t.Run("stale_sync_cannot_overwrite_cleared_or_rotated_config", func(t *testing.T) {
		oldStarted := make(chan struct{})
		releaseOld := make(chan struct{})
		var releaseOnce sync.Once
		doRelease := func() { releaseOnce.Do(func() { close(releaseOld) }) }
		defer doRelease()

		oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/token/me" {
				writeJSON(w, http.StatusOK, map[string]any{
					"user":  map[string]any{"id": "u-old", "name": "Old User"},
					"token": map[string]any{"id": "t-old", "name": "Old", "scopes": map[string]string{"workouts": "view"}},
				})
				return
			}
			if r.URL.Path == "/api/token/data" {
				close(oldStarted)
				<-releaseOld
				writeJSON(w, http.StatusOK, map[string]any{"rev": 1, "state": sampleState()})
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		defer oldSrv.Close()

		a := newApp(t.Logf)
		a.now = today
		a.zone = func() *time.Location { return zone }
		a.configure(config{ServerURL: oldSrv.URL}, "old-token")

		oldDone := make(chan error, 1)
		go func() {
			oldDone <- a.sync(context.Background(), true)
		}()

		select {
		case <-oldStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("old sync never reached server")
		}

		// Clear configuration while old sync is in flight.
		a.configure(config{}, "")
		doRelease()
		_ = <-oldDone

		if a.snapshot() != nil {
			t.Fatalf("stale sync installed snapshot after configuration was cleared: %+v", a.snapshot().Me.User)
		}
		if st := a.status(); st["state"] != "not_configured" {
			t.Fatalf("status after clear = %+v, want not_configured", st)
		}
	})

	t.Run("stale_sync_401_cannot_poison_rotated_server_status", func(t *testing.T) {
		oldStarted := make(chan struct{})
		releaseOld := make(chan struct{})
		var releaseOnce sync.Once
		doRelease := func() { releaseOnce.Do(func() { close(releaseOld) }) }
		defer doRelease()

		oldSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			close(oldStarted)
			<-releaseOld
			w.WriteHeader(http.StatusUnauthorized)
		}))
		defer oldSrv.Close()

		newGym := newFakeGym(t)
		a := newApp(t.Logf)
		a.now = today
		a.zone = func() *time.Location { return zone }
		a.configure(config{ServerURL: oldSrv.URL}, "old-token")

		oldDone := make(chan error, 1)
		go func() {
			oldDone <- a.sync(context.Background(), true)
		}()

		select {
		case <-oldStarted:
		case <-time.After(2 * time.Second):
			t.Fatal("old sync never reached server")
		}

		// Rotate to the new healthy server while old sync is blocked.
		a.configure(config{ServerURL: newGym.url()}, fakeToken)
		doRelease()
		_ = <-oldDone

		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("stale 401 poisoned newly configured server status: %+v", st)
		}
	})

	t.Run("caller_cancel_does_not_poison_status", func(t *testing.T) {
		f := newFakeGym(t)
		a := testApp(t, f, "")
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("pre-cancel status = %+v, want ok", st)
		}

		started := make(chan struct{})
		blockSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			select {
			case <-started:
			default:
				close(started)
			}
			<-r.Context().Done()
		}))
		defer blockSrv.Close()

		a.configure(config{ServerURL: blockSrv.URL}, fakeToken)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		errCh := make(chan error, 1)
		go func() {
			errCh <- a.sync(ctx, true)
		}()
		select {
		case <-started:
		case <-time.After(2 * time.Second):
			t.Fatal("sync never hit blocking server")
		}
		cancel()
		err := <-errCh
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled sync err = %v, want context.Canceled", err)
		}
		if st := a.status(); st["state"] != "ok" {
			t.Fatalf("caller cancellation poisoned connector status: %+v", st)
		}
	})

	t.Run("init_nil_does_not_panic", func(t *testing.T) {
		a := newApp(t.Logf)
		defer func() {
			if r := recover(); r != nil {
				t.Fatalf("init(nil) panicked: %v", r)
			}
		}()
		if _, err := a.init(t.Context(), nil, nil); err == nil {
			t.Fatal("init(nil) succeeded, want error")
		}
	})
}

func TestTransportErrorRedactsProxyCredentials(t *testing.T) {
	a := newApp(t.Logf)
	a.configure(config{ServerURL: "https://gym.example.com"}, fakeToken)
	const proxyPass = "og_proxy_sec)ret_42"
	a.client = &http.Client{
		Transport: opengymRoundTripFunc(func(r *http.Request) (*http.Response, error) {
			return nil, fmt.Errorf("proxyconnect tcp: dial tcp: proxy http://proxyuser:%s@proxy.example.com:8080: connection refused", proxyPass)
		}),
	}

	err := a.sync(context.Background(), true)
	if err == nil {
		t.Fatal("expected sync error")
	}
	for _, surface := range []string{err.Error(), fmt.Sprint(a.status()["error"])} {
		for _, leaked := range []string{proxyPass, "proxyuser:"} {
			if strings.Contains(surface, leaked) {
				t.Fatalf("leaked proxy credential %q in %q", leaked, surface)
			}
		}
	}
}

func TestReceiptEvictionAndProxyRedaction_RapidProperty(t *testing.T) {
	t.Run("proxy_userinfo_redaction_punctuation", func(t *testing.T) {
		punct := []rune{'\'', '(', ')', '!', '$', '&', '*', '+', ',', ';', '=', ':', '[', ']', '@'}
		a := newApp(t.Logf)
		rapid.Check(t, func(rt *rapid.T) {
			user := rapid.StringMatching(`[a-z]{4,8}`).Draw(rt, "user")
			prefix := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "prefix")
			p1 := punct[rapid.IntRange(0, len(punct)-1).Draw(rt, "p1")]
			p2 := punct[rapid.IntRange(0, len(punct)-1).Draw(rt, "p2")]
			suffix := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "suffix")
			pass := prefix + string(p1) + string(p2) + suffix
			host := rapid.SampledFrom([]string{"proxy.example.com:8080", "[::1]:8080"}).Draw(rt, "host")
			raw := fmt.Sprintf("proxyconnect tcp: proxy http://%s:%s@%s: refused", user, pass, host)

			got := a.redact(errors.New(raw), fakeToken).Error()
			for _, frag := range []string{pass, prefix, suffix, user + ":"} {
				if strings.Contains(got, frag) {
					rt.Fatalf("leaked %q from %q in %q", frag, raw, got)
				}
			}
			if !strings.Contains(got, "[redacted]@"+host) {
				rt.Fatalf("missing redacted host %q in %q", host, got)
			}
		})
	})

	t.Run("done_receipt_fifo_never_wipes_recent", func(t *testing.T) {
		rapid.Check(t, func(rt *rapid.T) {
			f := newFakeGym(t)
			a := testApp(t, f, "")
			// Pre-fill near the 500 boundary to test crossing it repeatedly.
			const baseFill = 496
			a.doneMu.Lock()
			for i := range baseFill {
				k := fmt.Sprintf("k-pre-%03d", i)
				a.done[k] = writeReceipt{fingerprint: "fp-pre", text: "pre"}
			}
			a.doneMu.Unlock()

			// Execute N real writes crossing the 500 threshold and check that every recent write stays cached.
			writes := rapid.IntRange(6, 12).Draw(rt, "writes")
			recent := make([]struct {
				id   string
				args map[string]any
			}, 0, writes)
			for i := range writes {
				day := fmt.Sprintf("2026-11-%02d", 14+i)
				args := map[string]any{"date": day, "rest": true}
				id := fmt.Sprintf("rapid-req-%d", i)
				if _, err := call(t, a, "actions.do", actScheduleDay, args, id); err != nil {
					rt.Fatalf("write %d failed: %v", i, err)
				}
				recent = append(recent, struct {
					id   string
					args map[string]any
				}{id: id, args: args})
			}
			putsAfter := f.nPuts()
			if putsAfter != writes {
				rt.Fatalf("puts = %d, want %d", putsAfter, writes)
			}
			// Every one of the recent writes must replay from cache without issuing a new PUT.
			for _, rec := range recent {
				if _, err := call(t, a, "actions.do", actScheduleDay, rec.args, rec.id); err != nil {
					rt.Fatalf("replay %s failed: %v", rec.id, err)
				}
			}
			if got := f.nPuts(); got != putsAfter {
				rt.Fatalf("replaying recent writes issued extra PUTs: got %d, want %d", got, putsAfter)
			}
		})
	})
}

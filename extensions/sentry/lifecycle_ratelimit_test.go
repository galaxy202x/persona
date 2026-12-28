package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func TestReinitRestartsRunnerAfterPreviousCtxEndedAndClearsOldPause(t *testing.T) {
	var hits1, hits2 atomic.Int32
	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits1.Add(1)
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv1.Close()

	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits2.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"ok"}`)
	}))
	defer srv2.Close()

	a := newApp(t.Logf)
	dsn1 := strings.Replace(srv1.URL, "http://", "http://key1@", 1) + "/1"
	dsn2 := strings.Replace(srv2.URL, "http://", "http://key2@", 1) + "/2"

	ctx1, cancel1 := context.WithCancel(t.Context())
	in1 := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{"allow_http":true}`),
		Secrets: map[string]string{"dsn": dsn1},
	}}
	if _, err := a.init(ctx1, in1, nil); err != nil {
		t.Fatal(err)
	}
	deliver(t, a, sample())
	waitFor(t, func() bool { return hits1.Load() == 1 })
	waitFor(t, func() bool { a.mu.Lock(); defer a.mu.Unlock(); return !a.paused.IsZero() })

	// Stop first run context and re-initialize with a brand-new Sentry project DSN.
	cancel1()

	ctx2, cancel2 := context.WithCancel(t.Context())
	defer cancel2()
	in2 := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:  json.RawMessage(`{"allow_http":true}`),
		Secrets: map[string]string{"dsn": dsn2},
	}}
	if _, err := a.init(ctx2, in2, nil); err != nil {
		t.Fatal(err)
	}

	r2 := sample()
	r2.ID = "r2-after-reinit"
	deliver(t, a, r2)
	waitFor(t, func() bool { return hits2.Load() == 1 })
	waitFor(t, func() bool { a.mu.Lock(); defer a.mu.Unlock(); return a.sent == 1 })
}

func TestStaleDSNPauseDoesNotPoisonNewDSN(t *testing.T) {
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	doRelease := func() { releaseOnce.Do(func() { close(release) }) }
	defer doRelease()

	srv1 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		select {
		case entered <- struct{}{}:
		default:
		}
		<-release
		w.Header().Set("Retry-After", "600")
		w.WriteHeader(http.StatusTooManyRequests)
	}))
	defer srv1.Close()

	var hits2 atomic.Int32
	srv2 := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits2.Add(1)
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"ok"}`)
	}))
	defer srv2.Close()

	a := newApp(t.Logf)
	dsn1, err := ParseDSN(strings.Replace(srv1.URL, "http://", "http://key1@", 1)+"/1", true)
	if err != nil {
		t.Fatal(err)
	}
	dsn2, err := ParseDSN(strings.Replace(srv2.URL, "http://", "http://key2@", 1)+"/2", true)
	if err != nil {
		t.Fatal(err)
	}
	a.configure(dsn1, Config{AllowHTTP: true})

	oldDone := make(chan struct{})
	go func() {
		defer close(oldDone)
		a.send(t.Context(), sample())
	}()
	<-entered

	// Switch to DSN 2 while DSN 1's request is in flight.
	a.configure(dsn2, Config{AllowHTTP: true})
	doRelease()
	<-oldDone

	a.mu.Lock()
	paused := a.paused
	a.mu.Unlock()
	if !paused.IsZero() {
		t.Fatalf("stale 429 from DSN 1 poisoned DSN 2 paused=%v", paused)
	}

	r2 := sample()
	r2.ID = "r2-new-dsn"
	a.send(t.Context(), r2)
	if hits2.Load() != 1 {
		t.Fatalf("DSN 2 hits = %d, want 1", hits2.Load())
	}
}

func TestHTTP200WithRateLimitCountsAsSentAndPausesSubsequent(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		hits.Add(1)
		w.Header().Set("X-Sentry-Rate-Limits", "120:error:key")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, `{"id":"accepted"}`)
	}))
	defer srv.Close()

	a := newApp(t.Logf)
	dsn, err := ParseDSN(strings.Replace(srv.URL, "http://", "http://key1@", 1)+"/42", true)
	if err != nil {
		t.Fatal(err)
	}
	a.configure(dsn, Config{AllowHTTP: true})

	a.send(t.Context(), sample())
	r2 := sample()
	r2.ID = "r2"
	a.send(t.Context(), r2)

	a.mu.Lock()
	sent, dropped := a.sent, a.dropped
	a.mu.Unlock()
	if hits.Load() != 1 {
		t.Fatalf("hits = %d, want 1 (second report should be paused)", hits.Load())
	}
	if sent != 1 || dropped != 1 {
		t.Fatalf("sent=%d dropped=%d, want sent=1 dropped=1", sent, dropped)
	}
}

type trackingSentryBody struct {
	closed atomic.Bool
}

func (b *trackingSentryBody) Read([]byte) (int, error) { return 0, io.EOF }
func (b *trackingSentryBody) Close() error {
	b.closed.Store(true)
	return nil
}

type sentryRT func(*http.Request) (*http.Response, error)

func (f sentryRT) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSendClosesBodyOnErrorAndRedactsCredentials(t *testing.T) {
	body := &trackingSentryBody{}
	dsn, err := ParseDSN("https://supersecretkey@o1.ingest.sentry.io/42", false)
	if err != nil {
		t.Fatal(err)
	}
	env, err := Envelope(dsn, Event(sample(), Options{Environment: "prod", Client: "persona-sentry/1.0"}))
	if err != nil {
		t.Fatal(err)
	}

	cl := &http.Client{
		Transport: sentryRT(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusFound,
				Header:     http.Header{"Location": []string{"https://evil.example/"}},
				Body:       body,
			}, nil
		}),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("proxyconnect tcp http://proxyuser:proxypass99@proxy.example:8080/ supersecretkey")
		},
	}
	err = Send(t.Context(), cl, dsn, "persona-sentry/1.0", env, time.Now())
	if err == nil {
		t.Fatal("expected Send error")
	}
	if !body.closed.Load() {
		t.Fatal("Send leaked resp.Body on http.Client.Do error")
	}
	if strings.Contains(err.Error(), "proxypass99") || strings.Contains(err.Error(), "supersecretkey") {
		t.Fatalf("Send error leaked credentials: %v", err)
	}
}

func TestRateLimitAndGenerationFencing_RapidProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var curStatus atomic.Int32
		var curLimitSecs atomic.Int32
		curStatus.Store(http.StatusOK)

		a := newApp(func(string, ...any) {})
		baseNow := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		var clockMu sync.Mutex
		now := baseNow
		a.now = func() time.Time {
			clockMu.Lock()
			defer clockMu.Unlock()
			return now
		}
		a.client = &http.Client{Transport: sentryRT(func(r *http.Request) (*http.Response, error) {
			hdr := http.Header{}
			if secs := curLimitSecs.Load(); secs > 0 {
				hdr.Set("X-Sentry-Rate-Limits", strings.TrimSpace(time.Duration(secs).String()[:0])+itoaInt(int(secs))+":error:key")
			}
			return &http.Response{
				StatusCode: int(curStatus.Load()),
				Header:     hdr,
				Body:       io.NopCloser(strings.NewReader(`{"id":"ok"}`)),
			}, nil
		})}

		dsn0, _ := ParseDSN("https://k0@s0.example.com/1", false)
		a.configure(dsn0, Config{})

		steps := rapid.IntRange(5, 20).Draw(rt, "steps")
		var wantSent, wantDropped int
		var wantPaused time.Time
		dsnIdx := 0

		for i := range steps {
			op := rapid.IntRange(0, 4).Draw(rt, "op")
			switch op {
			case 0: // rotate DSN -> clears pause
				dsnIdx++
				d, _ := ParseDSN("https://k"+itoaInt(dsnIdx)+"@s"+itoaInt(dsnIdx)+".example.com/"+itoaInt(dsnIdx+1), false)
				a.configure(d, Config{})
				wantPaused = time.Time{}
			case 1: // advance clock
				advance := time.Duration(rapid.IntRange(1, 300).Draw(rt, "advSecs")) * time.Second
				clockMu.Lock()
				now = now.Add(advance)
				clockMu.Unlock()
			case 2: // send 200 OK (with optional rate limit header)
				limitSecs := rapid.IntRange(0, 120).Draw(rt, "limit200")
				curStatus.Store(http.StatusOK)
				curLimitSecs.Store(int32(limitSecs))
				curNow := a.now()
				a.send(context.Background(), sample())
				if curNow.Before(wantPaused) {
					wantDropped++
				} else {
					wantSent++
					if limitSecs > 0 {
						until := curNow.Add(time.Duration(limitSecs) * time.Second)
						if until.After(wantPaused) {
							wantPaused = until
						}
					}
				}
			case 3: // send 429 rate limited
				limitSecs := rapid.IntRange(10, 200).Draw(rt, "limit429")
				curStatus.Store(http.StatusTooManyRequests)
				curLimitSecs.Store(int32(limitSecs))
				curNow := a.now()
				a.send(context.Background(), sample())
				wantDropped++
				if !curNow.Before(wantPaused) {
					until := curNow.Add(time.Duration(limitSecs) * time.Second)
					if until.After(wantPaused) {
						wantPaused = until
					}
				}
			case 4: // send 500 error
				curStatus.Store(http.StatusInternalServerError)
				curLimitSecs.Store(0)
				a.send(context.Background(), sample())
				wantDropped++
			}
			a.mu.Lock()
			gotSent, gotDropped, gotPaused := a.sent, a.dropped, a.paused
			a.mu.Unlock()
			if gotSent != wantSent || gotDropped != wantDropped {
				rt.Fatalf("step %d op %d: sent=%d dropped=%d, want sent=%d dropped=%d", i, op, gotSent, gotDropped, wantSent, wantDropped)
			}
			if !gotPaused.Equal(wantPaused) {
				rt.Fatalf("step %d op %d: paused=%v, want %v", i, op, gotPaused, wantPaused)
			}
		}
	})
}

func itoaInt(n int) string {
	b, _ := json.Marshal(n)
	return string(b)
}

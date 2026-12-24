package main

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// redirectCloseBody counts how many times the response body is closed.
type redirectCloseBody struct {
	io.ReadCloser
	closes *atomic.Int32
}

func (b *redirectCloseBody) Close() error {
	b.closes.Add(1)
	return b.ReadCloser.Close()
}

// redirectTrackingTransport wraps the transport so a test can count response
// hops and body closes.
type redirectTrackingTransport struct {
	base   http.RoundTripper
	opens  *atomic.Int32
	closes *atomic.Int32
}

func (t *redirectTrackingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.base.RoundTrip(req)
	if err != nil {
		return nil, err
	}
	t.opens.Add(1)
	resp.Body = &redirectCloseBody{ReadCloser: resp.Body, closes: t.closes}
	return resp, nil
}

// TestGuardRedirectsDoesNotMutateCallerClient pins the client boundary: a nil
// client and a client without a redirect policy are guarded, while a client
// with its own policy is left untouched and a supplied client is not mutated.
func TestGuardRedirectsDoesNotMutateCallerClient(t *testing.T) {
	if got := guardRedirects(nil); got == nil || got.CheckRedirect == nil {
		t.Fatal("guardRedirects(nil) returned a client without CheckRedirect")
	}

	caller := &http.Client{}
	guarded := guardRedirects(caller)
	if guarded == caller {
		t.Fatal("guardRedirects reused the caller's client; it must copy it")
	}
	if caller.CheckRedirect != nil {
		t.Fatal("guardRedirects mutated the caller's client")
	}
	if guarded.CheckRedirect == nil {
		t.Fatal("guardRedirects did not set CheckRedirect on the copy")
	}

	custom := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error {
		return nil
	}}
	if got := guardRedirects(custom); got != custom {
		t.Fatal("guardRedirects replaced a client that already defines CheckRedirect")
	}
}

// TestSpeechDoesNotFollowRedirects runs the real TTS and STT entry points
// against two local servers: the source answers with 302 or 307, the target is
// another listener that must never be contacted. The key must stay on the
// source request only, the call must fail with the redirect status, and the
// redirect response body must be closed.
func TestSpeechDoesNotFollowRedirects(t *testing.T) {
	const key = "sk-test-redirect-secret-do-not-leak"

	codes := []struct {
		name string
		code int
	}{
		{"302 Found", http.StatusFound},
		{"307 Temporary Redirect", http.StatusTemporaryRedirect},
	}
	services := []string{serviceTTS, serviceASR}

	for _, tc := range codes {
		for _, service := range services {
			t.Run(tc.name+"/"+service, func(t *testing.T) {
				t.Run("injected client", func(t *testing.T) {
					runRedirectScenario(t, service, tc.code, &http.Client{}, key)
				})
				t.Run("plugin client", func(t *testing.T) {
					pl := newPlugin(settingsForm{}, key, "en", nil)
					runRedirectScenario(t, service, tc.code, pl.client, key)
				})
			})
		}
	}
}

func runRedirectScenario(t *testing.T, service string, code int, client *http.Client, key string) {
	t.Helper()

	// The target returns a fully successful answer for the service, so a
	// redirect that was actually followed would make the call succeed.
	var targetHits atomic.Int32
	var targetMu sync.Mutex
	var targetAuth []string
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetHits.Add(1)
		targetMu.Lock()
		targetAuth = append(targetAuth, r.Header.Get("Authorization"))
		targetMu.Unlock()
		if service == serviceTTS {
			w.Header().Set("Content-Type", "audio/pcm")
			_, _ = w.Write([]byte{0, 0, 0, 0})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"text":"leaked transcription"}`)
	}))
	defer target.Close()

	var sourceHits atomic.Int32
	var sourceAuth atomic.Value
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sourceHits.Add(1)
		sourceAuth.Store(r.Header.Get("Authorization"))
		http.Redirect(w, r, target.URL+r.URL.Path, code)
	}))
	defer source.Close()

	var opens, closes atomic.Int32
	client.Transport = &redirectTrackingTransport{base: http.DefaultTransport, opens: &opens, closes: &closes}

	ctx := t.Context()
	var err error
	if service == serviceTTS {
		err = synthesize(ctx, client, source.URL, key, voiceStella, "hello", func(int, []byte) error { return nil })
	} else {
		pcm := make([]byte, 2*bytesPerSec)
		_, err = transcribeWAV(ctx, client, source.URL, key, pcm, 0)
	}

	if err == nil {
		t.Fatalf("%s call succeeded across a %d redirect; want a non-2xx error", service, code)
	}
	if status := statusOf(err); status != code {
		t.Fatalf("%s error status = %d, want %d (err=%v)", service, status, code, err)
	}
	var f *failure
	if !errors.As(err, &f) {
		t.Fatalf("%s error is %T, want *failure", service, err)
	}
	if sourceHits.Load() != 1 {
		t.Fatalf("source received %d requests, want exactly 1", sourceHits.Load())
	}
	if got, _ := sourceAuth.Load().(string); got != "Bearer "+key {
		t.Fatalf("source Authorization = %q, want %q", got, "Bearer "+key)
	}
	if hits := targetHits.Load(); hits != 0 {
		targetMu.Lock()
		auths := append([]string(nil), targetAuth...)
		targetMu.Unlock()
		t.Fatalf("redirect target was contacted %d time(s) with Authorization %v; want 0 contacts", hits, auths)
	}
	for _, auth := range targetAuth {
		if strings.Contains(auth, key) {
			t.Fatalf("redirect target received the API key in Authorization %q", auth)
		}
	}
	if strings.Contains(err.Error(), key) {
		t.Fatalf("error text leaks the API key: %v", err)
	}
	if got := opens.Load(); got != 1 {
		t.Fatalf("transport opened %d response(s), want 1 (only the redirect hop)", got)
	}
	if got := closes.Load(); got == 0 || got != opens.Load() {
		t.Fatalf("response body closed %d time(s) out of %d opened; want all opened bodies closed", got, opens.Load())
	}
}

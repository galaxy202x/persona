package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

type roundTripErrFunc func(*http.Request) (*http.Response, error)

func (f roundTripErrFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestConcurrentLearnVocabularyDoesNotLoseUpdates(t *testing.T) {
	dir := t.TempDir()
	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			_, _, err := LearnVocabulary(dir, fmt.Sprintf("raw term %d", idx), fmt.Sprintf("CanonicalTerm%d", idx))
			if err != nil {
				errs <- err
			}
		}(i)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("LearnVocabulary err: %v", err)
	}

	v, err := LoadVocabulary(dir, nil)
	if err != nil {
		t.Fatalf("LoadVocabulary: %v", err)
	}
	for i := range workers {
		in := fmt.Sprintf("raw term %d", i)
		want := fmt.Sprintf("CanonicalTerm%d", i)
		if got := v.Apply(in); got != want {
			t.Fatalf("lost learned rule %d: Apply(%q) = %q, want %q", i, in, got, want)
		}
	}
}

func TestConcurrentInitAndHandlerInfoNoRace(t *testing.T) {
	prog := program()
	dir := t.TempDir()
	h := prog.HTTP
	ctx := context.Background()

	var wg sync.WaitGroup
	for i := range 4 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for j := range 20 {
				in := &ext.Init{
					InitializeParams: wire.InitializeParams{
						Extension: &wire.ExtensionInfo{DataDir: dir},
						Config:    json.RawMessage(fmt.Sprintf(`{"vocabulary":["term%d_%d=>Term%d_%d"]}`, id, j, id, j)),
						Secrets:   map[string]string{"app_key": fmt.Sprintf("key-%d-%d", id, j)},
					},
				}
				_, _ = prog.Init(ctx, in, nil)
			}
		}(i)
	}
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				rec := httptest.NewRecorder()
				req := httptest.NewRequest(http.MethodGet, "/transcription/"+providerID+"/info", nil)
				h.ServeHTTP(rec, req)
			}
		}()
	}
	wg.Wait()
}

func TestConvertWithFFmpegCleansTempDirOnFailure(t *testing.T) {
	binDir := t.TempDir()
	fakeFFmpeg := filepath.Join(binDir, "ffmpeg")
	if err := os.WriteFile(fakeFFmpeg, []byte("#!/bin/sh\necho bad audio >&2\nexit 1\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	tmpRoot := t.TempDir()
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("TMPDIR", tmpRoot)

	if _, err := convertWithFFmpeg(context.Background(), []byte("not-a-valid-container")); err == nil {
		t.Fatal("expected ffmpeg failure")
	}
	entries, err := os.ReadDir(tmpRoot)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "doubao-asr-") {
			t.Fatalf("leaked temp dir on ffmpeg failure: %s", e.Name())
		}
	}
}

func TestRegisterDeviceRedactsProxyAndTruncateValidUTF8(t *testing.T) {
	hc := &http.Client{
		Transport: roundTripErrFunc(func(*http.Request) (*http.Response, error) {
			return nil, errors.New(`proxyconnect tcp: http://alice:p@ssSecret@proxy.corp:8080; Proxy-Authorization: Basic dXNlcjpzZWNyZXQ=`)
		}),
	}
	_, err := registerDevice(context.Background(), registerURL, hc)
	if err == nil {
		t.Fatal("expected error")
	}
	for _, secret := range []string{"ssSecret", "dXNlcjpzZWNyZXQ="} {
		if strings.Contains(err.Error(), secret) {
			t.Fatalf("registerDevice leaked %q -> %q", secret, err.Error())
		}
	}

	zh := strings.Repeat("豆包语音识别", 30)
	cut := truncate(zh, 10)
	if !utf8.ValidString(cut) {
		t.Fatalf("truncate produced invalid UTF-8: %x", []byte(cut))
	}
}

func TestTruncateAndRedactionProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.String().Draw(rt, "s")
		n := rapid.IntRange(0, len(s)+5).Draw(rt, "n")
		if utf8.ValidString(s) {
			got := truncate(s, n)
			if !utf8.ValidString(got) {
				rt.Fatalf("truncate(%q, %d) produced invalid UTF-8: %x", s, n, []byte(got))
			}
			if len(got) > n {
				rt.Fatalf("truncate(%q, %d) len=%d > %d", s, n, len(got), n)
			}
		}

		scheme := rapid.SampledFrom([]string{"http", "https", "socks5", "socks5h"}).Draw(rt, "scheme")
		p1 := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "p1")
		p2 := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "p2")
		tok := rapid.StringMatching(`[A-Za-z0-9_]{8,16}`).Draw(rt, "tok")
		hc := &http.Client{
			Transport: roundTripErrFunc(func(*http.Request) (*http.Response, error) {
				return nil, fmt.Errorf("dial %s://u:%s@%s@proxy.example:8080 failed Authorization: Bearer %s", scheme, p1, p2, tok)
			}),
		}
		_, err := registerDevice(context.Background(), registerURL, hc)
		if err == nil {
			rt.Fatal("expected error")
		}
		for _, secret := range []string{p1, p2, tok} {
			if strings.Contains(err.Error(), secret) {
				rt.Fatalf("registerDevice leaked %q -> %q", secret, err.Error())
			}
		}
	})
}

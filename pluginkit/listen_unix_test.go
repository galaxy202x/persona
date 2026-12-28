//go:build unix

package pluginkit

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"testing"
	"time"
)

func TestListenUnixSocketMode(t *testing.T) {
	// Force a permissive umask to prove listenUnix overrides it at socket birth.
	saved := syscall.Umask(0o022)
	defer syscall.Umask(saved)

	path := filepath.Join(t.TempDir(), "test.sock")
	ln, err := listenUnix(path)
	if err != nil {
		t.Fatalf("listenUnix: %v", err)
	}
	defer ln.Close()

	fi, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	// umask 0077 must strip every group/other bit at birth; ServeHTTP's Chmod
	// then narrows the owner bits from 7 to 6 as defense in depth.
	if mode := fi.Mode().Perm(); mode&0o077 != 0 {
		t.Errorf("socket mode = %o, want no group/other bits", mode)
	}
}

func TestServeHTTPUnixSocket(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "http.sock")
	// Pre-create a stale file to verify ServeHTTP replaces it cleanly.
	if err := os.WriteFile(sock, []byte("stale"), 0o644); err != nil {
		t.Fatalf("write stale file: %v", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	done := make(chan error, 1)
	go func() {
		done <- ServeHTTP(ctx, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("hello:" + r.URL.Path))
		}))
	}()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			},
		},
		Timeout: 2 * time.Second,
	}

	var resp *http.Response
	var err error
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		resp, err = client.Get("http://unix/healthz")
		if err == nil {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}
	if err != nil {
		t.Fatalf("HTTP over unix socket failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || string(body) != "hello:/healthz" {
		t.Fatalf("got status=%d body=%q", resp.StatusCode, string(body))
	}

	fi, err := os.Stat(sock)
	if err != nil {
		t.Fatalf("stat socket: %v", err)
	}
	if mode := fi.Mode().Perm(); mode != 0o600 {
		t.Errorf("socket mode = %o, want 600", mode)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeHTTP returned %v on cancel, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ServeHTTP did not shut down after context cancellation")
	}

	// Missing parent directory returns listen error.
	missing := filepath.Join(t.TempDir(), "no-such-dir", "bad.sock")
	if err := ServeHTTP(context.Background(), missing, http.NotFoundHandler()); err == nil {
		t.Fatal("expected error when socket parent directory does not exist")
	}
}

func TestServeHTTPWaitsForInFlightRequestOnCancel(t *testing.T) {
	sock := filepath.Join(t.TempDir(), "drain.sock")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	defer unblock()

	done := make(chan error, 1)
	go func() {
		done <- ServeHTTP(ctx, sock, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/ready" {
				w.WriteHeader(http.StatusOK)
				return
			}
			select {
			case entered <- struct{}{}:
			default:
			}
			<-release
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("drained"))
		}))
	}()

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
				return (&net.Dialer{}).DialContext(ctx, "unix", sock)
			},
		},
		Timeout: 5 * time.Second,
	}

	deadline := time.Now().Add(3 * time.Second)
	for {
		resp, err := client.Get("http://unix/ready")
		if err == nil {
			_ = resp.Body.Close()
			break
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("server did not become ready: %v", err)
		}
		timer := time.NewTimer(10 * time.Millisecond)
		<-timer.C
	}

	type httpRes struct {
		status int
		body   string
		err    error
	}
	reqDone := make(chan httpRes, 1)
	go func() {
		resp, err := client.Get("http://unix/slow")
		if err != nil {
			reqDone <- httpRes{err: err}
			return
		}
		b, readErr := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		reqDone <- httpRes{status: resp.StatusCode, body: string(b), err: readErr}
	}()

	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight request never reached handler")
	}

	cancel()

	// ServeHTTP must wait for srv.Shutdown to drain the active request before returning.
	hold := time.NewTimer(150 * time.Millisecond)
	select {
	case err := <-done:
		hold.Stop()
		t.Fatalf("ServeHTTP returned early (%v) while an HTTP request was still in flight", err)
	case <-hold.C:
	}

	unblock()

	select {
	case res := <-reqDone:
		if res.err != nil || res.status != http.StatusOK || res.body != "drained" {
			t.Fatalf("in-flight request did not finish cleanly: %+v", res)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("in-flight request did not finish after unblock")
	}

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("ServeHTTP returned %v after graceful drain, want nil", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("ServeHTTP did not return after in-flight request drained")
	}
}

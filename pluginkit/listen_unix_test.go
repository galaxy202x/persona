//go:build unix

package pluginkit

import (
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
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

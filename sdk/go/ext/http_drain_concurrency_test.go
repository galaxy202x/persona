package ext

import (
	"context"
	"io"
	"net/http"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Concurrent in-flight requests must all finish before ServeHTTP returns, in
// whatever order their handlers complete after cancellation begins.
func TestServeHTTPConcurrentInFlightReleaseOrder(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	sock := filepath.Join(sockDir(t), "h.sock")
	const requests = 3
	started := make(chan string, requests)
	releases := make([]chan struct{}, requests)
	closeFns := make([]func(), requests)
	for i := range requests {
		releases[i] = make(chan struct{})
		closeFns[i] = onceClose(releases[i])
		t.Cleanup(closeFns[i])
	}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/slow/")
		idx, err := strconv.Atoi(id)
		if err != nil || idx < 0 || idx >= requests {
			http.NotFound(w, r)
			return
		}
		started <- id
		<-releases[idx]
		_, _ = w.Write([]byte("done-" + id))
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- ServeHTTP(ctx, sock, handler) }()
	client := unixClient(sock)
	waitHealthy(t, client)

	type result struct {
		id     string
		status int
		body   string
		err    error
	}
	results := make(chan result, requests)
	for i := range requests {
		go func(id string) {
			resp, err := client.Get("http://ext/slow/" + id)
			if err != nil {
				results <- result{id: id, err: err}
				return
			}
			defer resp.Body.Close()
			body, err := io.ReadAll(resp.Body)
			results <- result{id: id, status: resp.StatusCode, body: string(body), err: err}
		}(strconv.Itoa(i))
	}
	arrivals := make([]int, 0, requests)
	for range requests {
		id := awaitTestValue(t, started, "request handler entry")
		idx, err := strconv.Atoi(id)
		if err != nil {
			t.Fatalf("unexpected request id %q", id)
		}
		arrivals = append(arrivals, idx)
	}
	cancel()
	// Release handlers in reverse arrival order so the drain does not depend on FIFO.
	for i := len(arrivals) - 1; i >= 0; i-- {
		closeFns[arrivals[i]]()
	}
	for range requests {
		got := awaitTestValue(t, results, "in-flight response")
		if got.err != nil || got.status != http.StatusOK || got.body != "done-"+got.id {
			t.Fatalf("response for %s = %d %q, %v", got.id, got.status, got.body, got.err)
		}
	}
	if err := awaitTestValue(t, returned, "ServeHTTP return"); err != nil {
		t.Fatalf("ServeHTTP after draining all requests: %v", err)
	}
}

// A context that already ended still lets ServeHTTP stop cleanly instead of
// hanging or reporting an error.
func TestServeHTTPPreCanceledContextReturnsCleanly(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	sock := filepath.Join(sockDir(t), "h.sock")
	var served atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	returned := make(chan error, 1)
	go func() {
		returned <- ServeHTTP(ctx, sock, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			served.Add(1)
			w.WriteHeader(http.StatusNoContent)
		}))
	}()
	if err := awaitTestValue(t, returned, "pre-canceled ServeHTTP return"); err != nil {
		t.Fatalf("ServeHTTP with canceled context = %v, want nil", err)
	}
	if served.Load() != 0 {
		t.Fatalf("handler served %d requests after cancellation", served.Load())
	}
}

// Every request still running after the drain grace is cut, not just the first,
// and the returned error names the cut.
func TestServeHTTPDrainCutsAllStuckRequests(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets")
	}
	defer func(previous time.Duration) { httpDrain = previous }(httpDrain)
	httpDrain = 80 * time.Millisecond
	sock := filepath.Join(sockDir(t), "h.sock")
	const stuck = 2
	started := make(chan string, stuck)
	cut := make(chan string, stuck)
	handler := http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		started <- r.URL.Path
		<-r.Context().Done()
		cut <- r.URL.Path
	})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan error, 1)
	go func() { returned <- ServeHTTP(ctx, sock, handler) }()
	client := unixClient(sock)
	waitHealthy(t, client)

	clientsDone := make(chan struct{}, stuck)
	for i := range stuck {
		go func(path string) {
			defer func() { clientsDone <- struct{}{} }()
			if resp, err := client.Get("http://ext" + path); err == nil {
				_ = resp.Body.Close()
			}
		}("/stuck/" + strconv.Itoa(i))
	}
	wantPaths := map[string]bool{}
	for range stuck {
		wantPaths[awaitTestValue(t, started, "stuck handler entry")] = true
	}
	cancel()
	err := awaitTestValue(t, returned, "ServeHTTP after drain timeout")
	if err == nil || !strings.Contains(err.Error(), "cut") {
		t.Fatalf("ServeHTTP = %v, want cut error", err)
	}
	for range stuck {
		path := awaitTestValue(t, cut, "stuck handler cancellation")
		if !wantPaths[path] {
			t.Fatalf("unexpected cut path %q", path)
		}
		delete(wantPaths, path)
	}
	if len(wantPaths) != 0 {
		t.Fatalf("requests not cut: %v", wantPaths)
	}
	for range stuck {
		awaitTestValue(t, clientsDone, "client return after cut")
	}
}

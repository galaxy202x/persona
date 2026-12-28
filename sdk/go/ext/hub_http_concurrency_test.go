package ext

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math/rand"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
)

// Canceling one request on a shared HubHTTPClient must return context.Canceled
// to that caller without disturbing sibling requests, retries or credentials.
func TestHubHTTPConcurrentRequestCancellationIsolation(t *testing.T) {
	releases := map[string]chan struct{}{
		"a": make(chan struct{}),
		"b": make(chan struct{}),
		"c": make(chan struct{}),
	}
	closeFns := map[string]func(){}
	for id, ch := range releases {
		fn := onceClose(ch)
		closeFns[id] = fn
		t.Cleanup(fn)
	}
	arrivals := make(chan string, 3)
	var hitsMu sync.Mutex
	hits := map[string]int{}
	var authBad atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/todos/")
		release, ok := releases[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer pext_conc" {
			authBad.Add(1)
		}
		hitsMu.Lock()
		hits[id]++
		hitsMu.Unlock()
		arrivals <- id
		select {
		case <-release:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"todo": map[string]any{"id": id}})
	}))
	defer srv.Close()

	client, err := NewHubHTTPClient(srv.URL, "pext_conc", WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	ctxA, cancelA := context.WithCancel(context.Background())
	defer cancelA()

	type result struct {
		detail TodoDetail
		err    error
	}
	results := map[string]chan result{
		"a": make(chan result, 1),
		"b": make(chan result, 1),
		"c": make(chan result, 1),
	}
	ctxs := map[string]context.Context{"a": ctxA, "b": context.Background(), "c": context.Background()}
	for id := range results {
		go func(id string) {
			detail, err := client.GetTodo(ctxs[id], id)
			results[id] <- result{detail, err}
		}(id)
	}

	seen := map[string]bool{}
	for range 3 {
		seen[awaitTestValue(t, arrivals, "server arrival")] = true
	}
	for _, id := range []string{"a", "b", "c"} {
		if !seen[id] {
			t.Fatalf("request %s never reached the server", id)
		}
	}

	cancelA()
	gotA := awaitTestValue(t, results["a"], "canceled request result")
	if !errors.Is(gotA.err, context.Canceled) {
		t.Fatalf("canceled request err = %v, want context.Canceled", gotA.err)
	}
	if gotA.detail.Todo.ID != "" {
		t.Fatalf("canceled request decoded %+v", gotA.detail)
	}

	// Sibling B succeeds while C is still blocked, then C is released in reverse order.
	closeFns["b"]()
	gotB := awaitTestValue(t, results["b"], "sibling B result")
	if gotB.err != nil || gotB.detail.Todo.ID != "b" {
		t.Fatalf("sibling B = %+v, %v", gotB.detail, gotB.err)
	}
	closeFns["c"]()
	gotC := awaitTestValue(t, results["c"], "sibling C result")
	if gotC.err != nil || gotC.detail.Todo.ID != "c" {
		t.Fatalf("sibling C = %+v, %v", gotC.detail, gotC.err)
	}

	hitsMu.Lock()
	defer hitsMu.Unlock()
	for _, id := range []string{"a", "b", "c"} {
		if hits[id] != 1 {
			t.Fatalf("request %s hit the server %d times, want 1", id, hits[id])
		}
	}
	if authBad.Load() != 0 {
		t.Fatalf("%d requests carried the wrong Authorization header", authBad.Load())
	}
}

// Error bodies are read up to the bound and HubHTTPError.Error formats every
// combination of code and message; success bodies must be non-empty JSON.
func TestHubHTTPBoundedErrorBodyAndFormatting(t *testing.T) {
	type reply struct {
		status int
		body   string
	}
	replies := map[string]reply{
		"both":       {http.StatusInternalServerError, `{"code":"c","message":"m","error":"e"}`},
		"codeonly":   {http.StatusInternalServerError, `{"code":"c"}`},
		"msgonely":   {http.StatusInternalServerError, `{"message":"m"}`},
		"empty":      {http.StatusInternalServerError, `{}`},
		"plain":      {http.StatusInternalServerError, `plain text`},
		"whitespace": {http.StatusOK, "  \n\t"},
		"badjson":    {http.StatusOK, `{not json`},
		"trailing":   {http.StatusOK, `{"todo":{"id":"t"}} garbage`},
		"valid":      {http.StatusOK, `{"todo":{"id":"ok"}}`},
		"nilctx":     {http.StatusOK, `{"todo":{"id":"nilctx"}}`},
	}
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		id := strings.TrimPrefix(r.URL.Path, "/api/v1/todos/")
		if id == "huge" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, strings.Repeat("x", hubHTTPMaxErrorBody+512))
			return
		}
		rep, ok := replies[id]
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(rep.status)
		_, _ = io.WriteString(w, rep.body)
	}))
	defer srv.Close()
	client, err := NewHubHTTPClient(srv.URL, "pext_err", WithHTTPClient(srv.Client()))
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()

	// Error body over the 1 MiB bound is truncated and plain text yields the default message.
	_, err = client.GetTodo(ctx, "huge")
	var httpErr *HubHTTPError
	if !errors.As(err, &httpErr) {
		t.Fatalf("huge error body err = %T %v, want *HubHTTPError", err, err)
	}
	if httpErr.StatusCode != http.StatusInternalServerError || len(httpErr.Body) != hubHTTPMaxErrorBody ||
		httpErr.Code != "" || httpErr.Message != "" {
		t.Fatalf("huge error body: status=%d len=%d code=%q message=%q", httpErr.StatusCode, len(httpErr.Body), httpErr.Code, httpErr.Message)
	}
	if got, want := httpErr.Error(), "ext: hub HTTP GET /api/v1/todos/huge: 500 Internal Server Error"; got != want {
		t.Fatalf("huge error text = %q, want %q", got, want)
	}

	for id, want := range map[string]struct {
		code, message, text string
	}{
		"both":     {"c", "e", "ext: hub HTTP GET /api/v1/todos/both: 500 c: e"},
		"codeonly": {"c", "", "ext: hub HTTP GET /api/v1/todos/codeonly: 500 c"},
		"msgonely": {"", "m", "ext: hub HTTP GET /api/v1/todos/msgonely: 500: m"},
		"empty":    {"", "", "ext: hub HTTP GET /api/v1/todos/empty: 500 Internal Server Error"},
		"plain":    {"", "", "ext: hub HTTP GET /api/v1/todos/plain: 500 Internal Server Error"},
	} {
		_, err := client.GetTodo(ctx, id)
		var e *HubHTTPError
		if !errors.As(err, &e) {
			t.Fatalf("%s: err = %v, want *HubHTTPError", id, err)
		}
		if e.Code != want.code || e.Message != want.message || e.Error() != want.text {
			t.Fatalf("%s: code=%q message=%q text=%q, want %+v", id, e.Code, e.Message, e.Error(), want)
		}
	}

	for _, id := range []string{"whitespace", "badjson", "trailing"} {
		if _, err := client.GetTodo(ctx, id); err == nil {
			t.Fatalf("GetTodo(%s) succeeded, want a response decoding error", id)
		}
	}
	if detail, err := client.GetTodo(ctx, "valid"); err != nil || detail.Todo.ID != "ok" {
		t.Fatalf("valid GetTodo = %+v, %v", detail, err)
	}

	// A request body that cannot marshal fails before any network call.
	before := hits.Load()
	if err := client.doJSON(ctx, http.MethodPost, "/api/v1/x", nil, map[string]any{"bad": make(chan int)}, nil); err == nil {
		t.Fatal("doJSON with unmarshalable body succeeded")
	}
	if hits.Load() != before {
		t.Fatalf("unmarshalable body still reached the server (%d hits)", hits.Load()-before)
	}

	// A nil context falls back to context.Background instead of panicking.
	//nolint:staticcheck // testing nil context guard intentionally
	if detail, err := client.GetTodo(nil, "nilctx"); err != nil || detail.Todo.ID != "nilctx" {
		t.Fatalf("nil context GetTodo = %+v, %v", detail, err)
	}
}

// TestEscapePathIDBoundedProperty verifies escapePathID rejects blank and dot
// segments and keeps every other id in a single escaped path segment with no
// query, fragment or traversal escape across random inputs and seeds.
func TestEscapePathIDBoundedProperty(t *testing.T) {
	edgeIDs := []string{
		"", " ", "\t\n", ".", "..", " .", ".. ", "...", "a/b", `a\b`, "a?b#c",
		"%2e%2e", "a b", "\u00e9\u4e2d", "\U0001F600", "\x00\x1f", "a\nb",
	}
	alphabet := []rune("abcXYZ019/\\ .?#%&=:;+@-_~")
	alphabet = append(alphabet, '\t', '\n', '\x00', '\u00e9', '\u4e2d', '\U0001F600')

	const seeds = 16
	const iterations = 80
	var rejectedBlank, rejectedDot, accepted, acceptedSlash, acceptedQuery, acceptedUnicode int
	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		for iter := 0; iter < iterations; iter++ {
			var id string
			if rng.Intn(8) == 0 {
				id = edgeIDs[rng.Intn(len(edgeIDs))]
			} else {
				var b strings.Builder
				for range 1 + rng.Intn(12) {
					b.WriteRune(alphabet[rng.Intn(len(alphabet))])
				}
				id = b.String()
			}
			escaped, err := escapePathID("todo", id)
			rejected := strings.TrimSpace(id) == "" || id == "." || id == ".."
			if rejected {
				if err == nil || escaped != "" {
					t.Fatalf("seed %d iter %d: id %q accepted as %q, want rejection", seed, iter, id, escaped)
				}
				if strings.TrimSpace(id) == "" {
					rejectedBlank++
				} else {
					rejectedDot++
				}
				continue
			}
			if err != nil {
				t.Fatalf("seed %d iter %d: id %q rejected: %v", seed, iter, id, err)
			}
			if escaped == "" || strings.ContainsAny(escaped, "/?#") {
				t.Fatalf("seed %d iter %d: id %q escaped to unsafe segment %q", seed, iter, id, escaped)
			}
			if decoded, err := url.PathUnescape(escaped); err != nil || decoded != id {
				t.Fatalf("seed %d iter %d: id %q round-trip = %q, %v", seed, iter, id, decoded, err)
			}
			u, err := url.Parse("http://hub.example/api/v1/todos/" + escaped)
			if err != nil {
				t.Fatalf("seed %d iter %d: id %q escaped to unparseable URL: %v", seed, iter, id, err)
			}
			if u.RawQuery != "" || u.Fragment != "" || u.EscapedPath() != "/api/v1/todos/"+escaped {
				t.Fatalf("seed %d iter %d: id %q URL = path %q query %q fragment %q", seed, iter, id, u.EscapedPath(), u.RawQuery, u.Fragment)
			}
			accepted++
			if strings.Contains(id, "/") {
				acceptedSlash++
			}
			if strings.ContainsAny(id, "?#") {
				acceptedQuery++
			}
			for _, r := range id {
				if r > 127 {
					acceptedUnicode++
					break
				}
			}
		}
	}
	for name, count := range map[string]int{
		"rejected blank":   rejectedBlank,
		"rejected dot":     rejectedDot,
		"accepted":         accepted,
		"accepted slash":   acceptedSlash,
		"accepted ?/#":     acceptedQuery,
		"accepted unicode": acceptedUnicode,
	} {
		if count == 0 {
			t.Fatalf("property test did not exercise %s", name)
		}
	}
}

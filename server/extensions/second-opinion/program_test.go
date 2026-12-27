package secondopinion

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestReviewUsesOnlyTheBoundTicket(test *testing.T) {
	host := exttest.Start(test, Manifest, exttest.Serve(test, Program()))
	const ticket = "0123456789abcdef0123456789abcdef"
	var calls atomic.Int32
	host.Answer("review.run", func(raw json.RawMessage) (any, error) {
		calls.Add(1)
		var request wire.ReviewRunParams
		if json.Unmarshal(raw, &request) != nil || request.Ticket != ticket || request.MaxOutputTokens != 16384 || !strings.Contains(request.Instructions, "strictly advisory") || strings.Contains(string(raw), "private-input") {
			test.Errorf("unexpected request: %s", raw)
		}
		return wire.ReviewRunResult{
			Snapshot: wire.ReviewSnapshot{Kind: wire.ReviewSourceKindPlan, ContentHash: "sha256:" + strings.Repeat("a", 64), Files: []wire.ReviewFileReceipt{}},
			Text:     `{"outcome":"no_blocking_found","summary":"Limited evidence","findings":[],"uncovered_scope":["deployment"]}`,
			Provider: "example", Model: "review", Used: 1, Limit: 10, ResetsAt: time.Now().UTC(),
		}, nil
	})
	var result wire.MCPToolCallResult
	call := func(args, key string) error {
		return host.Call("mcp_tools.call", wire.MCPToolCallParams{Contribution: tool, Args: wire.MCPToolArguments(args), ReviewTicket: wire.ReviewTicket(key)}, &result)
	}
	const input = `{"kind":"plan","plan_id":"private-input","focus":"private-input"}`
	if err := call(input, ""); err == nil {
		test.Fatal("missing ticket accepted")
	}
	svc := &service{hub: &ext.Hub{}, lang: "en"}
	if _, err := svc.call(test.Context(), wire.MCPToolCallParams{Contribution: tool, Args: wire.MCPToolArguments(input), ReviewTicket: "   "}); err == nil {
		test.Fatal("whitespace-only ticket accepted")
	}
	for _, args := range []string{
		`{"kind":"plan","plan_id":"plan","draft_tasks":[]}`,
		`{"kind":"plan","plan_id":"plan","lang":"en"}`,
		`{"kind":"plan","plan_id":"plan","todo_id":"todo"}`,
		`{"kind":"decision","plan_id":"plan"}`,
		`{"kind":"plan","plan_id":"   "}`,
		`{"kind":"decision","todo_id":"   "}`,
		`{"kind":"plan","plan_id":"plan\ninjected"}`,
		`{"kind":"plan","plan_id":"` + strings.Repeat("a", maxReviewIDBytes+1) + `"}`,
		`{"kind":"plan","plan_id":"plan","context_files":[""]}`,
		`{"kind":"plan","plan_id":"plan","context_files":["../secret.txt"]}`,
		`{"kind":"plan","plan_id":"plan","context_files":["."]}`,
		`{"kind":"plan","plan_id":"plan","context_files":["a.go","a.go"]}`,
		`{"kind":"plan","plan_id":"plan","context_files":["a\\b.go"]}`,
		`{"kind":"plan","plan_id":"plan","focus":"` + strings.Repeat("x", maxToolArgsBytes) + `"}`,
	} {
		if err := call(args, ticket); err == nil {
			test.Errorf("accepted invalid args %s", args)
		}
	}
	var report response
	if err := call(input, ticket); err != nil || json.Unmarshal([]byte(result.Text), &report) != nil || !report.AdvisoryOnly || report.PlanID != "private-input" || report.Quota.Used != 1 || calls.Load() != 1 {
		test.Fatalf("review: %+v, calls=%d, err=%v", result, calls.Load(), err)
	}
}

func TestRejectUnusableReview(test *testing.T) {
	input := request{Kind: "plan", PlanID: "plan"}
	for _, result := range []wire.ReviewRunResult{
		{Snapshot: wire.ReviewSnapshot{Kind: "decision", ContentHash: "hash"}},
		{Snapshot: wire.ReviewSnapshot{Kind: "plan", ContentHash: "   "}},
		{Snapshot: wire.ReviewSnapshot{Kind: "plan", ContentHash: "hash"}, Truncated: true},
	} {
		result.Text = `{"outcome":"no_blocking_found","summary":"Not reliable"}`
		if _, err := input.report(result, "en"); err == nil {
			test.Fatal("accepted incomplete or mismatched review")
		}
	}
}

func TestAdvisoryReportLocales(test *testing.T) {
	input := request{Kind: "decision", TodoID: "decision"}
	result := wire.ReviewRunResult{Snapshot: wire.ReviewSnapshot{Kind: "decision", ContentHash: "hash"}, Text: `{"outcome":"approve","findings":[]}`}
	for lang, labels := range messages {
		report, err := input.report(result, lang)
		if err != nil || report.Outcome != SecondOpinionNoBlockingFound || len(report.UncoveredScope) != 1 || !report.AdvisoryOnly {
			test.Fatalf("%s: %+v, %v", lang, report, err)
		}
		for key := range messages["en"] {
			if labels[key] == "" {
				test.Errorf("missing %s: %s", lang, key)
			}
		}
		for _, key := range []string{"advisory", "default_summary_clear", "default_uncovered", "files", "none"} {
			if !strings.Contains(report.ReportMarkdown, labels[key]) {
				test.Errorf("%s: missing %s", lang, key)
			}
		}
	}
}

// The review route answers a reply that is not a complete review with 422, so the host can tell it from an
// unavailable reviewer; a mismatched snapshot stays a 502 (#34734).
func TestReviewRouteStatus(test *testing.T) {
	plan := wire.ReviewSnapshot{Kind: wire.ReviewSourceKindPlan, ContentHash: "sha256:" + strings.Repeat("a", 64)}
	const good = `{"outcome":"no_blocking_found","summary":"Fine","findings":[],"uncovered_scope":[]}`
	for _, tc := range []struct {
		name   string
		result wire.ReviewRunResult
		status int
	}{
		{"complete", wire.ReviewRunResult{Snapshot: plan, Text: good}, http.StatusOK},
		{"truncated", wire.ReviewRunResult{Snapshot: plan, Text: good, Truncated: true}, http.StatusUnprocessableEntity},
		{"not JSON", wire.ReviewRunResult{Snapshot: plan, Text: "The plan looks fine but"}, http.StatusUnprocessableEntity},
		{"JSON null", wire.ReviewRunResult{Snapshot: plan, Text: "null"}, http.StatusUnprocessableEntity},
		{"empty JSON object", wire.ReviewRunResult{Snapshot: plan, Text: "{}"}, http.StatusUnprocessableEntity},
		{"unrelated JSON error", wire.ReviewRunResult{Snapshot: plan, Text: `{"error":"rate_limited"}`}, http.StatusUnprocessableEntity},
		{"incidental JSON then truncated review", wire.ReviewRunResult{Snapshot: plan, Text: `{"id":42} {"outcome":"blocking_found","summary":"cut`}, http.StatusUnprocessableEntity},
		{"mismatched snapshot", wire.ReviewRunResult{Snapshot: wire.ReviewSnapshot{Kind: wire.ReviewSourceKindDecision, ContentHash: plan.ContentHash}, Text: good}, http.StatusBadGateway},
		{"whitespace snapshot hash", wire.ReviewRunResult{Snapshot: wire.ReviewSnapshot{Kind: wire.ReviewSourceKindPlan, ContentHash: "   "}, Text: good}, http.StatusBadGateway},
	} {
		test.Run(tc.name, func(test *testing.T) {
			raw, _ := json.Marshal(card{Kind: "plan", PlanID: "plan", Lang: "en", Result: &tc.result})
			out := httptest.NewRecorder()
			routes().ServeHTTP(out, httptest.NewRequest(http.MethodPost, "/api/v1/modules/second-opinion/review", bytes.NewReader(raw)))
			if out.Code != tc.status {
				test.Fatalf("status %d, want %d: %s", out.Code, tc.status, out.Body)
			}
			if tc.status != http.StatusOK && out.Header().Get("Content-Type") != "" {
				test.Fatalf("non-200 empty error response set Content-Type %q", out.Header().Get("Content-Type"))
			}
		})
	}
}

func TestReviewRouteBoundaries(t *testing.T) {
	handler := routes()

	t.Run("instructions phase returns typed JSON", func(t *testing.T) {
		req := httptest.NewRequest(http.MethodPost, "/api/v1/modules/second-opinion/review", strings.NewReader(`{"kind":"plan","plan_id":"plan-1","lang":"en-US"}`))
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != http.StatusOK {
			t.Fatalf("status = %d, want 200", out.Code)
		}
		if ct := out.Header().Get("Content-Type"); ct != "application/json" {
			t.Fatalf("Content-Type = %q, want application/json", ct)
		}
		var instr reviewInstructions
		if err := json.Unmarshal(out.Body.Bytes(), &instr); err != nil {
			t.Fatalf("decode instructions: %v", err)
		}
		if !strings.Contains(instr.Instructions, "English") || instr.MaxOutputTokens != 16384 {
			t.Fatalf("unexpected instructions: %+v", instr)
		}
	})

	t.Run("oversized body returns 413", func(t *testing.T) {
		body := `{"kind":"plan","plan_id":"plan-1","lang":"en","result":{"snapshot":{"kind":"plan","content_hash":"sha256:` +
			strings.Repeat("a", 64) + `","files":[]},"text":"` + strings.Repeat("x", maxHTTPReviewBodyBytes) + `"}}`
		req := httptest.NewRequest(http.MethodPost, "/api/v1/modules/second-opinion/review", strings.NewReader(body))
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != http.StatusRequestEntityTooLarge {
			t.Fatalf("status = %d, want 413", out.Code)
		}
	})

	t.Run("whitespace ID, trailing tokens, and nil body return 400", func(t *testing.T) {
		for _, body := range []string{
			`{"kind":"plan","plan_id":"   ","lang":"en"}`,
			`{"kind":"plan","plan_id":"plan-1","lang":"en"} {}`,
			`{"kind":"plan","plan_id":"plan-1","lang":"en"} 123`,
		} {
			req := httptest.NewRequest(http.MethodPost, "/api/v1/modules/second-opinion/review", strings.NewReader(body))
			out := httptest.NewRecorder()
			handler.ServeHTTP(out, req)
			if out.Code != http.StatusBadRequest {
				t.Fatalf("body %q: status = %d, want 400", body, out.Code)
			}
		}
		req := httptest.NewRequest(http.MethodPost, "/api/v1/modules/second-opinion/review", nil)
		req.Body = nil
		out := httptest.NewRecorder()
		handler.ServeHTTP(out, req)
		if out.Code != http.StatusBadRequest {
			t.Fatalf("nil body: status = %d, want 400", out.Code)
		}
	})
}

func TestRuntimeLocaleRefreshPreservesInitOnEmptyAndUpdatesOnExplicit(t *testing.T) {
	host := exttest.StartWith(t, Manifest, exttest.Serve(t, Program()), func(p *wire.InitializeParams) {
		p.Hub.Locale = "en"
	})
	var liveLocale atomic.Value
	liveLocale.Store("")
	host.Answer("hub.context", func(json.RawMessage) (any, error) {
		return wire.HubInfo{Locale: liveLocale.Load().(string), Capabilities: []string{"notify_occurrences"}}, nil
	})
	var lastInstructions atomic.Value
	host.Answer("review.run", func(raw json.RawMessage) (any, error) {
		var req wire.ReviewRunParams
		if err := json.Unmarshal(raw, &req); err != nil {
			t.Errorf("unmarshal review.run: %v", err)
		}
		lastInstructions.Store(req.Instructions)
		return wire.ReviewRunResult{
			Snapshot: wire.ReviewSnapshot{Kind: wire.ReviewSourceKindPlan, ContentHash: "sha256:" + strings.Repeat("b", 64), Files: []wire.ReviewFileReceipt{}},
			Text:     `{"outcome":"no_blocking_found","findings":[]}`,
			Provider: "example", Model: "review", Used: 1, Limit: 10, ResetsAt: time.Now().UTC(),
		}, nil
	})

	callReview := func(ticket string) response {
		t.Helper()
		var res wire.MCPToolCallResult
		err := host.Call("mcp_tools.call", wire.MCPToolCallParams{
			Contribution: tool,
			Args:         wire.MCPToolArguments(`{"kind":"plan","plan_id":"plan-locale"}`),
			ReviewTicket: wire.ReviewTicket(ticket),
		}, &res)
		if err != nil {
			t.Fatalf("mcp_tools.call: %v", err)
		}
		var rep response
		if err := json.Unmarshal([]byte(res.Text), &rep); err != nil {
			t.Fatalf("unmarshal response: %v", err)
		}
		return rep
	}

	// Empty locale from hub.context must preserve initialized "en" instead of overwriting with zh-Hans.
	rep := callReview("11111111111111111111111111111111")
	if !strings.Contains(lastInstructions.Load().(string), "Respond in English") {
		t.Fatalf("empty hub.context locale clobbered initialized English: %s", lastInstructions.Load())
	}
	if !strings.Contains(rep.ReportMarkdown, messages["en"]["advisory"]) {
		t.Fatalf("expected English report markdown, got: %s", rep.ReportMarkdown)
	}

	// Wildcard locale also preserves initialized "en".
	liveLocale.Store("*")
	_ = callReview("22222222222222222222222222222222")
	if !strings.Contains(lastInstructions.Load().(string), "Respond in English") {
		t.Fatalf("wildcard hub.context locale clobbered initialized English: %s", lastInstructions.Load())
	}

	// Explicit live locale switches cleanly without restart.
	liveLocale.Store("ja-JP")
	rep = callReview("33333333333333333333333333333333")
	if !strings.Contains(lastInstructions.Load().(string), "Respond in Japanese") {
		t.Fatalf("explicit ja-JP locale not applied: %s", lastInstructions.Load())
	}
	if !strings.Contains(rep.ReportMarkdown, messages["ja"]["advisory"]) {
		t.Fatalf("expected Japanese report markdown, got: %s", rep.ReportMarkdown)
	}
}

func TestCallRedactsReviewTicketAndClassifiesReportErrors(t *testing.T) {
	host := exttest.Start(t, Manifest, exttest.Serve(t, Program()))
	const secretTicket = "deadbeefdeadbeefdeadbeefdeadbeef"
	var mode atomic.Value
	host.Answer("review.run", func(json.RawMessage) (any, error) {
		switch mode.Load().(string) {
		case "echo_rpc_err":
			return nil, &ext.Error{
				Code:    "review_unavailable",
				Message: "upstream rejected ticket " + secretTicket,
				Data:    json.RawMessage(`{"ticket":"` + secretTicket + `"}`),
			}
		case "truncated":
			return wire.ReviewRunResult{
				Snapshot:  wire.ReviewSnapshot{Kind: wire.ReviewSourceKindPlan, ContentHash: "sha256:" + strings.Repeat("c", 64), Files: []wire.ReviewFileReceipt{}},
				Text:      `{"outcome":"no_blocking_found","findings":[]}`,
				Truncated: true,
				Provider:  "example", Model: "review", Used: 1, Limit: 10, ResetsAt: time.Now().UTC(),
			}, nil
		case "incomplete":
			return wire.ReviewRunResult{
				Snapshot: wire.ReviewSnapshot{Kind: wire.ReviewSourceKindPlan, ContentHash: "sha256:" + strings.Repeat("c", 64), Files: []wire.ReviewFileReceipt{}},
				Text:     `{}`,
				Provider: "example", Model: "review", Used: 1, Limit: 10, ResetsAt: time.Now().UTC(),
			}, nil
		default:
			return wire.ReviewRunResult{
				Snapshot: wire.ReviewSnapshot{Kind: wire.ReviewSourceKindDecision, ContentHash: "sha256:" + strings.Repeat("c", 64), Files: []wire.ReviewFileReceipt{}},
				Text:     `{"outcome":"no_blocking_found","findings":[]}`,
				Provider: "example", Model: "review", Used: 1, Limit: 10, ResetsAt: time.Now().UTC(),
			}, nil
		}
	})

	invoke := func(m string) error {
		mode.Store(m)
		var out wire.MCPToolCallResult
		return host.Call("mcp_tools.call", wire.MCPToolCallParams{
			Contribution: tool,
			Args:         wire.MCPToolArguments(`{"kind":"plan","plan_id":"plan-err"}`),
			ReviewTicket: wire.ReviewTicket(secretTicket),
		}, &out)
	}

	err := invoke("echo_rpc_err")
	if err == nil {
		t.Fatal("expected error from review.run")
	}
	if strings.Contains(err.Error(), secretTicket) {
		t.Fatalf("review ticket leaked in error: %v", err)
	}
	var rpcErr *ext.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != "review_unavailable" || bytes.Contains(rpcErr.Data, []byte(secretTicket)) {
		t.Fatalf("expected sanitized review_unavailable error, got %#v", err)
	}

	for _, tc := range []struct {
		mode string
		code string
	}{
		{"truncated", "review_truncated"},
		{"incomplete", "review_incomplete"},
		{"mismatch", "review_unavailable"},
	} {
		err := invoke(tc.mode)
		var wireErr *ext.Error
		if !errors.As(err, &wireErr) || wireErr.Code != tc.code {
			t.Fatalf("mode %s: got %#v, want ext.Error code %q", tc.mode, err, tc.code)
		}
	}

	// Plain error containing ticket is also scrubbed.
	plain := redactTicketError(errors.New("failed with "+secretTicket), secretTicket)
	if strings.Contains(plain.Error(), secretTicket) || !strings.Contains(plain.Error(), "[redacted]") {
		t.Fatalf("plain error not redacted: %v", plain)
	}
}

func TestConcurrentCallsAreRaceFreeAndRespectCancellation(t *testing.T) {
	host := exttest.StartWith(t, Manifest, exttest.Serve(t, Program()), func(p *wire.InitializeParams) {
		p.Hub.Locale = "en"
	})
	host.Answer("hub.context", func(json.RawMessage) (any, error) {
		return wire.HubInfo{Locale: "en"}, nil
	})
	var inFlight atomic.Int32
	host.Answer("review.run", func(raw json.RawMessage) (any, error) {
		inFlight.Add(1)
		defer inFlight.Add(-1)
		var req wire.ReviewRunParams
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		return wire.ReviewRunResult{
			Snapshot: wire.ReviewSnapshot{Kind: wire.ReviewSourceKindPlan, ContentHash: "sha256:" + strings.Repeat("d", 64), Files: []wire.ReviewFileReceipt{}},
			Text:     `{"outcome":"no_blocking_found","summary":"ok","findings":[],"uncovered_scope":["runtime"]}`,
			Provider: "example", Model: "review", Used: 1, Limit: 20, ResetsAt: time.Now().UTC(),
		}, nil
	})

	const workers = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers)
	for i := range workers {
		wg.Go(func() {
			var res wire.MCPToolCallResult
			ticket := fmt.Sprintf("%032x", i+1)
			err := host.Call("mcp_tools.call", wire.MCPToolCallParams{
				Contribution: tool,
				Args:         wire.MCPToolArguments(`{"kind":"plan","plan_id":"plan-concurrent"}`),
				ReviewTicket: wire.ReviewTicket(ticket),
			}, &res)
			if err != nil {
				errs <- err
				return
			}
			var rep response
			if err := json.Unmarshal([]byte(res.Text), &rep); err != nil || rep.Outcome != SecondOpinionNoBlockingFound {
				errs <- errors.New("invalid concurrent response: " + res.Text)
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	// Pre-cancelled context fails immediately before calling hub.
	svc := &service{hub: &ext.Hub{}, lang: "en"}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	_, err := svc.call(cancelled, wire.MCPToolCallParams{
		Contribution: tool,
		Args:         wire.MCPToolArguments(`{"kind":"plan","plan_id":"plan-cancel"}`),
		ReviewTicket: "0123456789abcdef0123456789abcdef",
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled call returned %v, want context.Canceled", err)
	}
}

func TestRunRemovesStaleSocketRefusesRegularFileAndDrainsHTTPOnEOF(t *testing.T) {
	t.Run("stale unix socket is replaced and in-flight HTTP drains on stdin EOF", func(t *testing.T) {
		dir, err := os.MkdirTemp("", "so-sock-")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.RemoveAll(dir) })
		socket := filepath.Join(dir, "ext.sock")

		// Create a stale Unix socket left behind by an abrupt crash.
		stale, err := net.Listen("unix", socket)
		if err != nil {
			t.Fatal(err)
		}
		if uln, ok := stale.(*net.UnixListener); ok {
			uln.SetUnlinkOnClose(false)
		}
		_ = stale.Close()

		inFlight := make(chan struct{})
		release := make(chan struct{})
		prog := Program()
		baseHTTP := prog.HTTP
		prog.HTTP = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/slow" {
				close(inFlight)
				<-release
				w.WriteHeader(http.StatusNoContent)
				return
			}
			baseHTTP.ServeHTTP(w, r)
		})

		inR, inW := io.Pipe()
		defer inW.Close()
		outR, outW := io.Pipe()
		defer outR.Close()
		defer outW.Close()

		sigCtx, stopSig := context.WithCancel(t.Context())
		defer stopSig()

		done := make(chan error, 1)
		go func() {
			done <- run(sigCtx, inR, outW, socket, prog)
		}()

		client := &http.Client{
			Timeout: 5 * time.Second,
			Transport: &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					return (&net.Dialer{}).DialContext(ctx, "unix", socket)
				},
			},
		}
		defer client.CloseIdleConnections()

		// Wait deterministically until the socket listener accepts /health.
		for {
			healthReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://unix/health", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := client.Do(healthReq)
			if err == nil {
				_ = resp.Body.Close()
				if resp.StatusCode == http.StatusOK {
					break
				}
			}
			select {
			case err := <-done:
				t.Fatalf("run exited before socket became ready: %v", err)
			case <-t.Context().Done():
				t.Fatal("timed out waiting for health")
			default:
			}
		}

		// Start an in-flight HTTP request and close stdin while it is running.
		httpStatus := make(chan int, 1)
		go func() {
			slowReq, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://unix/slow", nil)
			if err != nil {
				httpStatus <- -1
				return
			}
			resp, err := client.Do(slowReq)
			if err != nil {
				httpStatus <- -1
				return
			}
			_ = resp.Body.Close()
			httpStatus <- resp.StatusCode
		}()
		<-inFlight
		_ = inW.Close() // triggers stdin EOF -> graceful HTTP drain

		// Parent signal context must remain uncancelled while HTTP drains.
		if sigCtx.Err() != nil {
			t.Fatalf("parent signal context cancelled prematurely: %v", sigCtx.Err())
		}
		close(release)

		if status := <-httpStatus; status != http.StatusNoContent {
			t.Fatalf("in-flight HTTP request status = %d, want 204", status)
		}
		if err := <-done; err != nil {
			t.Fatalf("run returned error after graceful drain: %v", err)
		}
	})

	t.Run("non-socket file at socket path is refused without deletion", func(t *testing.T) {
		dir := t.TempDir()
		regular := filepath.Join(dir, "keep.txt")
		if err := os.WriteFile(regular, []byte("keep"), 0o600); err != nil {
			t.Fatal(err)
		}
		err := run(t.Context(), bytes.NewReader(nil), io.Discard, regular, Program())
		if err == nil {
			t.Fatal("expected error for non-socket path")
		}
		data, readErr := os.ReadFile(regular)
		if readErr != nil || string(data) != "keep" {
			t.Fatalf("regular file was modified or removed: data=%q err=%v", data, readErr)
		}
	})

	t.Run("pre-cancelled context exits before touching socket", func(t *testing.T) {
		dir := t.TempDir()
		socket := filepath.Join(dir, "unused.sock")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := run(ctx, bytes.NewReader(nil), io.Discard, socket, Program())
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("got %v, want context.Canceled", err)
		}
	})
}

// Seeded bounded property test for coordinateRun verifying shutdown ordering, error preservation,
// and signal-context isolation across randomized HTTP/RPC/cancellation interleavings.
func TestCoordinateRunSeededShutdownProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(0x20261227, 0x5ec0d999))
	var eofCount, rpcErrCount, httpErrCount, parentCancelCount int

	for step := range 120 {
		parentCtx, parentCancel := context.WithCancel(t.Context())
		runCtx, cancel := context.WithCancel(parentCtx)

		mode := rng.IntN(4)
		httpStarted := make(chan struct{})
		rpcStarted := make(chan struct{})
		allowHTTPDrain := make(chan struct{})
		var httpDrained atomic.Bool
		wantHTTPErr := errors.New("http serve failure")
		wantRPCErr := errors.New("rpc stream failure")

		serveHTTP := func() error {
			close(httpStarted)
			if mode == 2 {
				return wantHTTPErr
			}
			<-runCtx.Done()
			<-allowHTTPDrain
			// Invariant: parent signal context must never be cancelled by coordinateRun itself.
			if mode != 3 && parentCtx.Err() != nil {
				t.Errorf("step %d: parent signal context cancelled before HTTP drain finished", step)
			}
			httpDrained.Store(true)
			return nil
		}

		serveRPC := func(ctx context.Context) error {
			close(rpcStarted)
			switch mode {
			case 0:
				return io.EOF
			case 1:
				return wantRPCErr
			default:
				<-ctx.Done()
				return io.EOF
			}
		}

		done := make(chan error, 1)
		go func() {
			done <- coordinateRun(runCtx, cancel, serveHTTP, serveRPC)
		}()

		<-httpStarted
		<-rpcStarted
		if mode == 3 {
			parentCancel()
		}
		if mode != 2 {
			// Verify coordinateRun waits for HTTP drain to finish before returning.
			select {
			case err := <-done:
				t.Fatalf("step %d mode %d: returned early before HTTP drain: %v", step, mode, err)
			default:
			}
			close(allowHTTPDrain)
		}

		err := <-done
		switch mode {
		case 0:
			eofCount++
			if err != nil || !httpDrained.Load() {
				t.Fatalf("step %d (eof): err=%v drained=%v", step, err, httpDrained.Load())
			}
		case 1:
			rpcErrCount++
			if !errors.Is(err, wantRPCErr) || !httpDrained.Load() {
				t.Fatalf("step %d (rpcErr): err=%v drained=%v", step, err, httpDrained.Load())
			}
		case 2:
			httpErrCount++
			if !errors.Is(err, wantHTTPErr) {
				t.Fatalf("step %d (httpErr): err=%v", step, err)
			}
		case 3:
			parentCancelCount++
			if err != nil || !httpDrained.Load() {
				t.Fatalf("step %d (parentCancel): err=%v drained=%v", step, err, httpDrained.Load())
			}
		}
		parentCancel()
		cancel()
	}

	// Anti-vacuity gate: every shutdown path must have executed.
	if eofCount == 0 || rpcErrCount == 0 || httpErrCount == 0 || parentCancelCount == 0 {
		t.Fatalf("vacuous shutdown test: eof=%d rpcErr=%d httpErr=%d parentCancel=%d",
			eofCount, rpcErrCount, httpErrCount, parentCancelCount)
	}
}

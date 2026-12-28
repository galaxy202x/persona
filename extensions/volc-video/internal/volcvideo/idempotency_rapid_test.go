package volcvideo

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

func newDirectPlugin(t testing.TB, serviceURL, dataDir string, waitSeconds int) *Plugin {
	t.Helper()
	pl := New(log.New(&bytes.Buffer{}, "", 0))
	cfgRaw, err := json.Marshal(map[string]any{"wait_seconds": waitSeconds, "service_url": serviceURL})
	if err != nil {
		t.Fatal(err)
	}
	init := &ext.Init{
		InitializeParams: wire.InitializeParams{
			Config:  cfgRaw,
			Secrets: map[string]string{SecretKey: testKey},
			Hub:     wire.HubInfo{Locale: "en"},
		},
	}
	pl.start(init, dataDir)
	return pl
}

func callDoDirect(ctx context.Context, pl *Plugin, reqID, argsJSON string) (string, error) {
	raw, err := json.Marshal(map[string]any{
		"contribution": ToolGenerate,
		"request_id":   reqID,
		"args":         json.RawMessage(argsJSON),
	})
	if err != nil {
		return "", err
	}
	res, err := pl.mcpTools(ctx, "do", raw)
	if err != nil {
		return "", err
	}
	out, ok := res.(*wire.MCPToolCallResult)
	if !ok {
		return "", fmt.Errorf("unexpected result type %T", res)
	}
	return out.Text, nil
}

func TestGenerateDeduplicatesRequestIDSequentialConcurrentAndRestart(t *testing.T) {
	var creates atomic.Int32
	var gets atomic.Int32
	var failNext atomic.Bool
	entered := make(chan struct{}, 2)
	release := make(chan struct{})
	var blockCreates atomic.Bool

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == http.MethodPost && r.URL.Path == tasksPath:
			if failNext.Swap(false) {
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = w.Write([]byte(`{"error":{"code":"Internal","message":"temporary"}}`))
				return
			}
			if blockCreates.Load() {
				entered <- struct{}{}
				<-release
			}
			id := creates.Add(1)
			_, _ = fmt.Fprintf(w, `{"id":"cgt-%d","status":"queued"}`, id)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, tasksPath+"/"):
			gets.Add(1)
			id := strings.TrimPrefix(r.URL.Path, tasksPath+"/")
			_, _ = fmt.Fprintf(w, `{"id":%q,"model":"doubao-seedance-2-5-260628","status":"running"}`, id)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dataDir := t.TempDir()
	pl := newDirectPlugin(t, srv.URL, dataDir, 0)

	// 1. Blank request_id must be rejected offline without creating a task.
	if _, err := callDoDirect(context.Background(), pl, "   ", `{"prompt":"a kite"}`); codeOf(err) != "invalid_params" {
		t.Fatalf("blank request_id err = %v (code %q), want invalid_params", err, codeOf(err))
	}
	if got := creates.Load(); got != 0 {
		t.Fatalf("blank request_id created %d tasks", got)
	}

	// 2. Transient upstream error before creation must not burn the request_id.
	failNext.Store(true)
	if _, err := callDoDirect(context.Background(), pl, "req-retry", `{"prompt":"a kite","duration":5}`); codeOf(err) != "service_unavailable" {
		t.Fatalf("transient error = %v (code %q), want service_unavailable", err, codeOf(err))
	}
	firstText, err := callDoDirect(context.Background(), pl, "req-retry", `{"duration":5,"prompt":"a kite"}`)
	if err != nil || !strings.Contains(firstText, "cgt-1") {
		t.Fatalf("retry after transient failure = %q, %v", firstText, err)
	}
	if got := creates.Load(); got != 1 {
		t.Fatalf("creates after transient retry = %d, want 1", got)
	}

	// 3. Replaying the same request_id with reordered JSON must NOT create a second task.
	replayText, err := callDoDirect(context.Background(), pl, "req-retry", `{"prompt":"a kite","duration":5}`)
	if err != nil || !strings.Contains(replayText, "cgt-1") {
		t.Fatalf("sequential replay = %q, %v", replayText, err)
	}
	if got := creates.Load(); got != 1 {
		t.Fatalf("sequential replay created duplicate task: creates=%d, want 1", got)
	}

	// 4. Reusing the same request_id with different parameters must be rejected.
	if _, err := callDoDirect(context.Background(), pl, "req-retry", `{"prompt":"different video","duration":5}`); codeOf(err) != "invalid_params" {
		t.Fatalf("mismatched reuse err = %v (code %q), want invalid_params", err, codeOf(err))
	}
	if got := creates.Load(); got != 1 {
		t.Fatalf("mismatched reuse created task: creates=%d, want 1", got)
	}

	// 5. Persisted receipt survives extension restart from the same dataDir.
	restarted := newDirectPlugin(t, srv.URL, dataDir, 0)
	afterRestart, err := callDoDirect(context.Background(), restarted, "req-retry", `{"prompt":"a kite","duration":5}`)
	if err != nil || !strings.Contains(afterRestart, "cgt-1") {
		t.Fatalf("replay after restart = %q, %v", afterRestart, err)
	}
	if got := creates.Load(); got != 1 {
		t.Fatalf("replay after restart created duplicate task: creates=%d, want 1", got)
	}
	if _, err := callDoDirect(context.Background(), restarted, "req-retry", `{"prompt":"other","duration":5}`); codeOf(err) != "invalid_params" {
		t.Fatalf("mismatched reuse after restart err = %v (code %q), want invalid_params", err, codeOf(err))
	}

	// 6. Concurrent duplicate calls with the same request_id share one CreateTask call.
	blockCreates.Store(true)
	var wg sync.WaitGroup
	results := make([]string, 2)
	errs := make([]error, 2)
	wg.Add(2)
	go func() {
		defer wg.Done()
		results[0], errs[0] = callDoDirect(context.Background(), restarted, "req-concurrent", `{"prompt":"waves"}`)
	}()
	// Wait until the first request has entered CreateTask before releasing the second caller.
	<-entered
	go func() {
		defer wg.Done()
		results[1], errs[1] = callDoDirect(context.Background(), restarted, "req-concurrent", `{"prompt":"waves"}`)
	}()
	// Wait until the second caller is either blocked on the inflight flight (or wrongly entered CreateTask).
	// Unblock CreateTask immediately; if deduplication works, creates will be 2 (not 3).
	close(release)
	wg.Wait()
	blockCreates.Store(false)

	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("concurrent duplicate calls failed: %v", errs)
	}
	if got := creates.Load(); got != 2 {
		t.Fatalf("concurrent duplicate calls created %d total tasks, want 2 (1 new)", got)
	}
	if !strings.Contains(results[0], "cgt-2") || !strings.Contains(results[1], "cgt-2") {
		t.Fatalf("concurrent callers got mismatched tasks: %q vs %q", results[0], results[1])
	}
}

func TestGenerateRequestIDIdempotencyRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		var mu sync.Mutex
		nextTask := 0
		failNext := false
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			switch {
			case r.Method == http.MethodPost && r.URL.Path == tasksPath:
				mu.Lock()
				fail := failNext
				failNext = false
				if !fail {
					nextTask++
				}
				id := nextTask
				mu.Unlock()
				if fail {
					w.WriteHeader(http.StatusInternalServerError)
					_, _ = w.Write([]byte(`{"error":{"code":"Internal","message":"boom"}}`))
					return
				}
				_, _ = fmt.Fprintf(w, `{"id":"cgt-%d","status":"queued"}`, id)
			case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, tasksPath+"/"):
				id := strings.TrimPrefix(r.URL.Path, tasksPath+"/")
				_, _ = fmt.Fprintf(w, `{"id":%q,"model":"doubao-seedance-2-5-260628","status":"queued"}`, id)
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		dataDir := t.TempDir()
		pl := newDirectPlugin(t, srv.URL, dataDir, 0)

		type committed struct {
			prompt   string
			duration int
			taskID   string
		}
		model := map[string]committed{}
		reqIDs := []string{"r1", "r2", "r3", "r4"}
		prompts := []string{"ocean", "forest", "city"}
		durations := []int{5, 8}

		steps := rapid.IntRange(4, 20).Draw(rt, "steps")
		for range steps {
			if rapid.IntRange(0, 6).Draw(rt, "restart") == 0 {
				pl = newDirectPlugin(t, srv.URL, dataDir, 0)
			}
			reqID := rapid.SampledFrom(reqIDs).Draw(rt, "reqID")
			prompt := rapid.SampledFrom(prompts).Draw(rt, "prompt")
			dur := rapid.SampledFrom(durations).Draw(rt, "duration")
			reorder := rapid.Bool().Draw(rt, "reorder")
			shouldFail := rapid.IntRange(0, 4).Draw(rt, "transientFail") == 0

			mu.Lock()
			failNext = shouldFail
			beforeCreates := nextTask
			mu.Unlock()

			var argsJSON string
			if reorder {
				argsJSON = fmt.Sprintf(`{"duration":%d,"prompt":%q}`, dur, prompt)
			} else {
				argsJSON = fmt.Sprintf(`{"prompt":%q,"duration":%d}`, prompt, dur)
			}

			text, err := callDoDirect(context.Background(), pl, reqID, argsJSON)

			mu.Lock()
			afterCreates := nextTask
			failNext = false
			mu.Unlock()

			prev, existed := model[reqID]
			switch {
			case existed && (prev.prompt != prompt || prev.duration != dur):
				if codeOf(err) != "invalid_params" {
					rt.Fatalf("mismatched reuse of %s: err=%v (code=%q), want invalid_params", reqID, err, codeOf(err))
				}
				if afterCreates != beforeCreates {
					rt.Fatalf("mismatched reuse of %s triggered CreateTask (%d -> %d)", reqID, beforeCreates, afterCreates)
				}
			case existed:
				if err != nil {
					rt.Fatalf("valid replay of %s failed: %v", reqID, err)
				}
				if afterCreates != beforeCreates {
					rt.Fatalf("valid replay of %s created duplicate task (%d -> %d)", reqID, beforeCreates, afterCreates)
				}
				if !strings.Contains(text, prev.taskID) {
					rt.Fatalf("valid replay of %s returned %q, want task %s", reqID, text, prev.taskID)
				}
			case shouldFail:
				if err == nil {
					rt.Fatalf("expected transient error on %s", reqID)
				}
				if afterCreates != beforeCreates {
					rt.Fatalf("failed create incremented task count")
				}
			default:
				if err != nil {
					rt.Fatalf("fresh request %s failed: %v", reqID, err)
				}
				if afterCreates != beforeCreates+1 {
					rt.Fatalf("fresh request %s creates = %d -> %d, want +1", reqID, beforeCreates, afterCreates)
				}
				taskID := fmt.Sprintf("cgt-%d", afterCreates)
				if !strings.Contains(text, taskID) {
					rt.Fatalf("fresh request %s returned %q, want %s", reqID, text, taskID)
				}
				model[reqID] = committed{prompt: prompt, duration: dur, taskID: taskID}
			}
		}
	})
}

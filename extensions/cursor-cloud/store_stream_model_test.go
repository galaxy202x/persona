package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type modelReceipt struct {
	key    string
	status string
	text   string
}

func shaDigest(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

func TestWriteStoreFSMProperty(t *testing.T) {
	seeds := []uint64{101, 202, 303, 404}
	var (
		okHits            int
		definiteHits      int
		unknownHits       int
		preflightFailHits int
		pendingFailHits   int
		doneRollbackHits  int
		delRollbackHits   int
		replayHits        int
		mismatchHits      int
		pendingBlockHits  int
		fullHits          int
		reopenHits        int
		contentionHits    int
	)

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		model := map[string]modelReceipt{}
		idPool := make([]string, 32)
		for i := range idPool {
			idPool[i] = fmt.Sprintf("req-%d-%02d", seed, i)
		}

		verifyDiskMatchesModel := func(step int) {
			t.Helper()
			store.mu.Lock()
			memCount := len(store.entries)
			if memCount != len(model) {
				store.mu.Unlock()
				t.Fatalf("seed=%d step=%d memory len=%d != model len=%d", seed, step, memCount, len(model))
			}
			for id, want := range model {
				got, ok := store.entries[id]
				if !ok || got.Key != want.key || got.Status != want.status || got.Text != want.text {
					store.mu.Unlock()
					t.Fatalf("seed=%d step=%d memory[%s]=%+v want %+v", seed, step, id, got, want)
				}
			}
			store.mu.Unlock()

			info, err := os.Lstat(store.path)
			if errors.Is(err, os.ErrNotExist) {
				if len(model) != 0 {
					t.Fatalf("seed=%d step=%d missing receipt file for %d model entries", seed, step, len(model))
				}
				return
			}
			if err != nil {
				t.Fatalf("seed=%d step=%d lstat: %v", seed, step, err)
			}
			if !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
				t.Fatalf("seed=%d step=%d mode=%v perm=%o", seed, step, info.Mode(), info.Mode().Perm())
			}
			if info.Size() > maxReceiptFile {
				t.Fatalf("seed=%d step=%d size=%d > %d", seed, step, info.Size(), maxReceiptFile)
			}
			leftovers, err := filepath.Glob(filepath.Join(dir, ".*.tmp"))
			if err != nil || len(leftovers) != 0 {
				t.Fatalf("seed=%d step=%d temp leftovers=%v err=%v", seed, step, leftovers, err)
			}
			reopened, err := openWriteStore(dir)
			if err != nil {
				t.Fatalf("seed=%d step=%d reopen failed: %v", seed, step, err)
			}
			reopenHits++
			if len(reopened.entries) != len(model) {
				t.Fatalf("seed=%d step=%d disk len=%d != model len=%d", seed, step, len(reopened.entries), len(model))
			}
			for id, want := range model {
				got, ok := reopened.entries[id]
				if !ok || got.Key != want.key || got.Status != want.status || got.Text != want.text {
					t.Fatalf("seed=%d step=%d disk[%s]=%+v want %+v", seed, step, id, got, want)
				}
			}
		}

		for step := range 120 {
			id := idPool[rng.IntN(len(idPool))]
			key := fmt.Sprintf("params-%s-%d", id, rng.IntN(2))
			digest := shaDigest(key)
			op := rng.IntN(10)

			existing, exists := model[id]
			if exists {
				// Exercise existing-entry paths: replay, mismatch, or pending block.
				useKey := key
				if rng.IntN(2) == 0 {
					// Same key as existing
					for cand := range 2 {
						c := fmt.Sprintf("params-%s-%d", id, cand)
						if shaDigest(c) == existing.key {
							useKey = c
							break
						}
					}
				} else {
					useKey = "different-key-" + id
				}
				called := false
				text, replayed, err := store.commitWithPreflight(id, useKey, func() error {
					t.Fatalf("preflight must not run on existing receipt %s", id)
					return nil
				}, func() (string, error) {
					called = true
					return "should-not-run", nil
				})
				if called {
					t.Fatalf("fn ran on existing receipt %s", id)
				}
				if shaDigest(useKey) != existing.key {
					if err == nil || replayed {
						t.Fatalf("expected mismatch error for %s, got (%q, %v, %v)", id, text, replayed, err)
					}
					mismatchHits++
				} else if existing.status == "done" {
					if err != nil || !replayed || text != existing.text {
						t.Fatalf("expected done replay (%q), got (%q, %v, %v)", existing.text, text, replayed, err)
					}
					replayHits++
				} else {
					if err == nil || replayed {
						t.Fatalf("expected pending block for %s, got (%q, %v, %v)", id, text, replayed, err)
					}
					pendingBlockHits++
				}
				verifyDiskMatchesModel(step)
				continue
			}

			switch op {
			case 0, 1, 2: // success (including long UTF-8 output)
				wantText := fmt.Sprintf("ok-%d-%s", step, strings.Repeat("汉", rng.IntN(64)))
				if op == 2 {
					if step%2 == 0 {
						wantText = strings.Repeat("长", 2000) // forces UTF-8 byte clipping
					} else {
						wantText = strings.Repeat("<", 4096) // forces JSON-escape length clipping
					}
				}
				text, replayed, err := store.commitWithPreflight(id, key, nil, func() (string, error) {
					return wantText, nil
				})
				if err != nil || replayed {
					t.Fatalf("seed=%d step=%d ok failed: %v", seed, step, err)
				}
				clipped := clipReceiptText(wantText)
				if text != clipped || !utf8.ValidString(text) || len(text) > maxReceiptTextBytes {
					t.Fatalf("seed=%d step=%d invalid stored text len=%d valid=%v", seed, step, len(text), utf8.ValidString(text))
				}
				model[id] = modelReceipt{key: digest, status: "done", text: clipped}
				okHits++

			case 3: // definite error frees id
				_, replayed, err := store.commitWithPreflight(id, key, nil, func() (string, error) {
					return "", &apiError{Status: 409, Code: "agent_busy", Message: "busy"}
				})
				if err == nil || replayed {
					t.Fatalf("seed=%d step=%d expected definite error", seed, step)
				}
				definiteHits++

			case 4: // unknown error leaves pending
				_, replayed, err := store.commitWithPreflight(id, key, nil, func() (string, error) {
					return "", errUnavailable
				})
				if err == nil || replayed {
					t.Fatalf("seed=%d step=%d expected unknown error", seed, step)
				}
				model[id] = modelReceipt{key: digest, status: "pending"}
				unknownHits++

			case 5: // read-only preflight failure leaves no receipt
				fnCalled := false
				_, replayed, err := store.commitWithPreflight(id, key, func() error {
					return errUnavailable
				}, func() (string, error) {
					fnCalled = true
					return "nope", nil
				})
				if err == nil || replayed || fnCalled {
					t.Fatalf("seed=%d step=%d preflight failure mismatch: err=%v fnCalled=%v", seed, step, err, fnCalled)
				}
				preflightFailHits++

			case 6: // pending persistence fails -> rolled back cleanly
				if err := os.Chmod(dir, 0o500); err != nil {
					t.Fatal(err)
				}
				fnCalled := false
				_, _, err := store.commitWithPreflight(id, key, nil, func() (string, error) {
					fnCalled = true
					return "nope", nil
				})
				_ = os.Chmod(dir, 0o700)
				if err == nil || fnCalled {
					t.Fatalf("seed=%d step=%d pending persist failure allowed fn=%v err=%v", seed, step, fnCalled, err)
				}
				pendingFailHits++

			case 7: // done persistence fails -> memory rolls back to pending matching disk
				_, _, err := store.commitWithPreflight(id, key, nil, func() (string, error) {
					if chErr := os.Chmod(dir, 0o500); chErr != nil {
						return "", chErr
					}
					return "completed", nil
				})
				_ = os.Chmod(dir, 0o700)
				if err == nil {
					t.Fatalf("seed=%d step=%d expected done persist error", seed, step)
				}
				model[id] = modelReceipt{key: digest, status: "pending"}
				doneRollbackHits++

			case 8: // definite error delete persistence fails -> memory restores pending matching disk
				_, _, err := store.commitWithPreflight(id, key, nil, func() (string, error) {
					if chErr := os.Chmod(dir, 0o500); chErr != nil {
						return "", chErr
					}
					return "", errNotFound
				})
				_ = os.Chmod(dir, 0o700)
				if !errors.Is(err, errNotFound) {
					t.Fatalf("seed=%d step=%d expected errNotFound, got %v", seed, step, err)
				}
				model[id] = modelReceipt{key: digest, status: "pending"}
				delRollbackHits++

			case 9: // concurrent same-ID contention wave: at-most-once execution invariant
				const workers = 6
				start := make(chan struct{})
				var execCount atomic.Int32
				var successCount atomic.Int32
				var wg sync.WaitGroup
				for range workers {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						_, _, cerr := store.commitWithPreflight(id, key, func() error {
							return nil
						}, func() (string, error) {
							execCount.Add(1)
							return "race-win", nil
						})
						if cerr == nil {
							successCount.Add(1)
						}
					}()
				}
				close(start)
				wg.Wait()
				if got := execCount.Load(); got != 1 {
					t.Fatalf("seed=%d step=%d at-most-once violated: fn executed %d times for %s", seed, step, got, id)
				}
				if successCount.Load() < 1 {
					t.Fatalf("seed=%d step=%d expected at least one success in contention wave", seed, step)
				}
				model[id] = modelReceipt{key: digest, status: "done", text: "race-win"}
				contentionHits++
			}
			verifyDiskMatchesModel(step)
		}

		// Fill to capacity boundary (256) and verify fail-closed rejection on entry #257.
		for idx := 0; len(model) < maxReceipts; idx++ {
			id := fmt.Sprintf("fill-%d-%03d", seed, idx)
			key := "fill-key-" + id
			if _, _, err := store.commitWithPreflight(id, key, nil, func() (string, error) {
				return "filled", nil
			}); err != nil {
				t.Fatalf("seed=%d fill %s failed: %v", seed, id, err)
			}
			model[id] = modelReceipt{key: shaDigest(key), status: "done", text: "filled"}
		}
		if _, _, err := store.commitWithPreflight("overflow-id", "overflow-key", nil, func() (string, error) {
			t.Fatal("fn must not run when receipt history is full")
			return "", nil
		}); err == nil || !strings.Contains(err.Error(), "full") {
			t.Fatalf("seed=%d expected capacity-full error, got %v", seed, err)
		}
		fullHits++
		verifyDiskMatchesModel(999)
	}

	// Anti-vacuity assertions: every FSM branch and edge condition must have executed.
	for name, count := range map[string]int{
		"ok":             okHits,
		"definite":       definiteHits,
		"unknown":        unknownHits,
		"preflight_fail": preflightFailHits,
		"pending_fail":   pendingFailHits,
		"done_rollback":  doneRollbackHits,
		"del_rollback":   delRollbackHits,
		"replay":         replayHits,
		"mismatch":       mismatchHits,
		"pending_block":  pendingBlockHits,
		"capacity_full":  fullHits,
		"reopen":         reopenHits,
		"contention":     contentionHits,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: branch %q was never exercised", name)
		}
	}
}

func TestStreamRunFSMProperty(t *testing.T) {
	f := newFakeCursor(t)
	c := newClient(f.srv.URL, testKey, "")
	rng := rand.New(rand.NewPCG(20261227, 0x517cc1b727220a95))

	var (
		doneHits          int
		eofHits           int
		bytesHits         int
		eventsHits        int
		cancelHits        int
		toolUpdateHits    int
		errorRedactedHits int
	)

	const trials = 40
	for trial := range trials {
		mode := trial % 5 // 0:done, 1:eof, 2:bytes, 3:events, 4:cancel
		var payload strings.Builder
		payload.WriteString("event: status\ndata: {\"status\":\"RUNNING\"}\n\n")
		eventCount := 1
		nEvents := 4 + rng.IntN(12)
		for i := range nEvents {
			switch rng.IntN(6) {
			case 0:
				payload.WriteString(fmt.Sprintf("event: assistant\ndata: {\"text\":\"delta-%d-%s\"}\n\n", i, strings.Repeat("字", 1+rng.IntN(8))))
			case 1:
				callID := fmt.Sprintf("call-%d", rng.IntN(2))
				status := []string{"running", "completed"}[rng.IntN(2)]
				payload.WriteString(fmt.Sprintf("event: tool_call\ndata: {\"callId\":%q,\"name\":\"run_cmd\",\"status\":%q}\n\n", callID, status))
			case 2:
				payload.WriteString("event: heartbeat\ndata: {}\n\n")
			case 3:
				payload.WriteString("event: thinking\ndata: {\"text\":\"hidden\"}\n\n")
			case 4:
				payload.WriteString(fmt.Sprintf("event: error\ndata: {\"message\":\"err with %s\"}\n\n", testKey))
			case 5:
				payload.WriteString("event: error\ndata: {}\n\n")
			}
			eventCount++
		}
		if mode == 0 {
			payload.WriteString("event: result\ndata: {\"status\":\"FINISHED\",\"text\":\"final answer\"}\n\nevent: done\ndata: {}\n\n")
			eventCount += 2
		}

		body := payload.String()
		lim := streamLimits{Total: 5 * time.Second, Idle: 2 * time.Second, Events: 200, Bytes: 1 << 20}
		ctx := t.Context()
		var cancel context.CancelFunc

		switch mode {
		case 2: // bytes limit strictly below body size
			lim.Bytes = int64(max(32, len(body)/2))
			f.set(streamRoute(), func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(body))
				flush(w)
			})
		case 3: // events limit strictly below eventCount
			lim.Events = 2 + rng.IntN(max(1, eventCount-2))
			f.set(streamRoute(), func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(body))
				flush(w)
			})
		case 4: // mid-stream parent cancellation
			ctx, cancel = context.WithCancel(t.Context())
			ready := make(chan struct{})
			f.set(streamRoute(), func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(body))
				flush(w)
				close(ready)
				<-r.Context().Done()
			})
			go func() {
				<-ready
				cancel()
			}()
		default:
			f.set(streamRoute(), func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "text/event-stream")
				_, _ = w.Write([]byte(body))
				flush(w)
			})
		}

		res, err := c.streamRun(ctx, agentID, runID, lim)
		if cancel != nil {
			cancel()
		}
		if mode == 4 {
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("trial=%d expected context.Canceled, got (%+v, %v)", trial, res, err)
			}
			cancelHits++
			continue
		}
		if err != nil {
			t.Fatalf("trial=%d mode=%d unexpected err: %v", trial, mode, err)
		}
		switch mode {
		case 0:
			if !res.Done || res.Cut != "" {
				t.Fatalf("trial=%d done mode got Done=%v Cut=%q", trial, res.Done, res.Cut)
			}
			doneHits++
		case 1:
			if res.Done || res.Cut != "eof" {
				t.Fatalf("trial=%d eof mode got Done=%v Cut=%q", trial, res.Done, res.Cut)
			}
			eofHits++
		case 2:
			if res.Cut != "bytes" {
				t.Fatalf("trial=%d bytes mode got Cut=%q", trial, res.Cut)
			}
			bytesHits++
		case 3:
			if res.Cut != "events" || res.Events != lim.Events {
				t.Fatalf("trial=%d events mode got Cut=%q Events=%d want %d", trial, res.Cut, res.Events, lim.Events)
			}
			eventsHits++
		}

		// Invariants on accumulated streamRead and formatted outputs.
		if len(res.Messages) > 2000 {
			t.Fatalf("trial=%d messages=%d exceeded cap", trial, len(res.Messages))
		}
		for _, m := range res.Messages {
			if !utf8.ValidString(m.Text) {
				t.Fatalf("trial=%d invalid UTF-8 in message %+v", trial, m)
			}
			if m.Kind == "error" {
				if m.Text == "" || strings.HasPrefix(m.Text, ":") {
					t.Fatalf("trial=%d malformed error message %q", trial, m.Text)
				}
				noLeak(t, m.Text, testKey)
				if strings.Contains(m.Text, "[redacted]") {
					errorRedactedHits++
				}
			}
			if m.Kind == "tool" && strings.Contains(m.Text, "run_cmd") {
				toolUpdateHits++
			}
		}
		conv := formatConversation(runID, res, 10, 200, 1500)
		if utf8.RuneCountInString(conv) > 1500 {
			t.Fatalf("trial=%d conversation length %d > 1500", trial, utf8.RuneCountInString(conv))
		}
		noLeak(t, conv, testKey)
		v := detailView(textsFor("en"), pageState{Mode: "detail", ID: agentID}, detailData{
			agent:  agent{ID: agentID, Status: "ACTIVE", LatestRunID: runID},
			stream: &res,
		})
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("trial=%d detailView failed wire.CheckView: %v", trial, err)
		}
	}

	for name, count := range map[string]int{
		"done":           doneHits,
		"eof":            eofHits,
		"bytes":          bytesHits,
		"events":         eventsHits,
		"cancel":         cancelHits,
		"tool":           toolUpdateHits,
		"error_redacted": errorRedactedHits,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: stream branch %q was never exercised", name)
		}
	}
}

func TestAppConcurrentFencingAndViewBoundsProperty(t *testing.T) {
	f := newFakeCursor(t)
	a := f.app(testKey)
	if _, err := call(t, a, "cursorcloud_me", nil); err != nil {
		t.Fatal(err)
	}

	// Concurrent init/status/render/repositories/cancel storm under -race.
	var (
		wg          sync.WaitGroup
		statusReads atomic.Int64
		cancelCalls atomic.Int64
		viewChecks  atomic.Int64
	)
	start := make(chan struct{})
	for worker := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			for i := range 20 {
				switch (id + i) % 4 {
				case 0:
					st := a.status()
					if st["state"] == "" {
						t.Errorf("empty state: %v", st)
					}
					statusReads.Add(1)
				case 1:
					ctx, cancel := context.WithCancel(t.Context())
					cancel()
					_, err := a.callTool(ctx, "cursorcloud_me", nil)
					if !errors.Is(err, context.Canceled) {
						t.Errorf("expected context.Canceled, got %v", err)
					}
					cancelCalls.Add(1)
				case 2:
					v, err := a.render(t.Context(), uiRequest(pageUI, pageState{}))
					if err != nil {
						t.Errorf("render page: %v", err)
						return
					}
					if err := wire.CheckView(v); err != nil {
						t.Errorf("page CheckView: %v", err)
					}
					viewChecks.Add(1)
				case 3:
					v, err := a.render(t.Context(), uiRequest(cardUI, pageState{}))
					if err != nil {
						t.Errorf("render card: %v", err)
						return
					}
					if err := wire.CheckView(v); err != nil {
						t.Errorf("card CheckView: %v", err)
					}
					viewChecks.Add(1)
				}
			}
		}(worker)
	}
	close(start)
	wg.Wait()

	if st := a.status(); st["state"] != "ok" {
		t.Fatalf("concurrent cancellations poisoned status: %v", st)
	}
	if statusReads.Load() == 0 || cancelCalls.Load() == 0 || viewChecks.Load() == 0 {
		t.Fatalf("anti-vacuity failure: reads=%d cancels=%d views=%d", statusReads.Load(), cancelCalls.Load(), viewChecks.Load())
	}

	// Randomized extreme/malformed views across locales always satisfy wire.CheckView.
	rng := rand.New(rand.NewPCG(987654321, 123456789))
	urls := []string{
		"",
		"https://cursor.com/agents/" + agentID,
		"HTTPS://cursor.com/agents/" + agentID,
		"http://insecure.example.com/a",
		"javascript:alert(1)",
		"https://cursor.com/bad\x7furl",
		"https://cursor.com/" + strings.Repeat("x", 2100),
	}
	durs := []*int64{nil, ptrInt64(-1), ptrInt64(0), ptrInt64(15000), ptrInt64(math.MaxInt64/1000 + 5)}
	statuses := []string{"", "ACTIVE", "ARCHIVED", "UNKNOWN_STATE", strings.Repeat("S", 300)}
	runStatuses := []string{"", "CREATING", "RUNNING", "FINISHED", "ERROR", "CANCELLED", strings.Repeat("R", 300)}

	for trial := range 30 {
		locale := []string{"en", "zh-Hans"}[trial%2]
		tx := textsFor(locale)
		var agents []agent
		runs := map[string]run{}
		for i := range 20 {
			id := fmt.Sprintf("bc-%03d", rng.IntN(10)) // intentional duplicates
			if i%7 == 0 {
				id = "../invalid"
			}
			ag := agent{
				ID:          id,
				Name:        []string{"", "   ", strings.Repeat("名", 250)}[rng.IntN(3)],
				Status:      statuses[rng.IntN(len(statuses))],
				URL:         urls[rng.IntN(len(urls))],
				UpdatedAt:   []string{"", "bad-time", "2026-01-15T11:00:00Z", "2026-01-01T00:00:00Z"}[rng.IntN(4)],
				LatestRunID: []string{"", runID, "../bad"}[rng.IntN(3)],
				Repos:       []repoConfig{{URL: urls[rng.IntN(len(urls))], StartingRef: strings.Repeat("r", 300), PRURL: urls[rng.IntN(len(urls))]}},
			}
			agents = append(agents, ag)
			runs[id] = run{
				ID:         []string{"", runID, strings.Repeat("i", 300)}[rng.IntN(3)],
				Status:     runStatuses[rng.IntN(len(runStatuses))],
				DurationMs: durs[rng.IntN(len(durs))],
				Result:     strings.Repeat("line\n", 1+rng.IntN(50)),
				Git: &runGit{Branches: []gitBranch{
					{RepoURL: urls[rng.IntN(len(urls))], Branch: strings.Repeat("b", 300), PRURL: urls[rng.IntN(len(urls))]},
				}},
			}
		}
		lv := listView(tx, pageState{Show: pageStep}, agents, runs, trial%2 == 0, testNow)
		if err := wire.CheckView(lv); err != nil {
			t.Fatalf("trial=%d listView failed CheckView: %v", trial, err)
		}
		rn := runs[agents[0].ID]
		dv := detailView(tx, pageState{Mode: "detail", ID: agentID}, detailData{
			agent:  agents[0],
			run:    &rn,
			stream: &streamRead{Status: rn.Status, Cut: "eof"},
		})
		if err := wire.CheckView(dv); err != nil {
			t.Fatalf("trial=%d detailView failed CheckView: %v", trial, err)
		}
	}

	// Verify embedded manifest ID/version contract (#44202).
	var embedded wire.Manifest
	if err := json.Unmarshal(manifest, &embedded); err != nil {
		t.Fatal(err)
	}
	prog := program(newApp())
	if prog.ID != embedded.ID || prog.Version != embedded.Version {
		t.Fatalf("program identity (%s, %s) != embedded manifest (%s, %s)", prog.ID, prog.Version, embedded.ID, embedded.Version)
	}
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{}}, nil); err != nil {
		t.Fatalf("empty init failed: %v", err)
	}
}

func ptrInt64(v int64) *int64 { return &v }

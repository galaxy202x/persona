package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestCommentUncertainOutcomesFailClosedAcrossRestart(t *testing.T) {
	t.Run("http_5xx_after_post", func(t *testing.T) {
		for _, status := range []int{http.StatusInternalServerError, http.StatusServiceUnavailable} {
			t.Run(fmt.Sprintf("status_%d", status), func(t *testing.T) {
				var hits atomic.Int64
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.Method == http.MethodPost && r.URL.Path == "/api/v1/persona/repos/acme/app/pulls/28348/comments" {
						hits.Add(1)
						w.WriteHeader(status)
						_, _ = w.Write([]byte(`{"error":"server failure"}`))
						return
					}
					w.WriteHeader(http.StatusNotFound)
				}))
				t.Cleanup(srv.Close)

				dir := t.TempDir()
				store, err := openWriteStore(dir)
				if err != nil {
					t.Fatal(err)
				}
				a := &app{client: newClient(srv.URL, testToken), receipts: store}
				sameArgs := json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"uncertain 5xx"}`)
				diffArgs := json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"changed body"}`)
				reqID := fmt.Sprintf("req-5xx-%d", status)

				if _, err := a.doAction(t.Context(), reqID, "graft_comment", sameArgs); err == nil || !strings.Contains(err.Error(), "outcome is unknown") {
					t.Fatalf("expected unknown-outcome error, got %v", err)
				}
				if hits.Load() != 1 {
					t.Fatalf("POST hits=%d, want 1", hits.Load())
				}

				info, err := os.Stat(store.path)
				if err != nil {
					t.Fatal(err)
				}
				if info.Mode().Perm() != 0600 {
					t.Fatalf("write-receipts.json mode=%o, want 0600", info.Mode().Perm())
				}

				// Simulate process restart by reopening store from disk.
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatal(err)
				}
				rec, ok := reloaded.entries[reqID]
				if !ok || rec.Status != "pending" {
					t.Fatalf("reloaded receipt=%+v ok=%v, want pending", rec, ok)
				}
				restarted := &app{client: newClient(srv.URL, testToken), receipts: reloaded}
				if _, err := restarted.doAction(t.Context(), reqID, "graft_comment", sameArgs); err == nil || !strings.Contains(err.Error(), "unknown outcome") {
					t.Fatalf("retry after restart must fail closed, got %v", err)
				}
				if _, err := restarted.doAction(t.Context(), reqID, "graft_comment", diffArgs); err == nil || !strings.Contains(err.Error(), "different Graft parameters") {
					t.Fatalf("mismatched retry after restart must fail closed, got %v", err)
				}
				if hits.Load() != 1 {
					t.Fatalf("retries must not re-POST after uncertain 5xx; hits=%d", hits.Load())
				}
			})
		}
	})

	t.Run("client_timeout_after_post", func(t *testing.T) {
		var hits atomic.Int64
		entered := make(chan struct{}, 1)
		release := make(chan struct{})
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method == http.MethodPost && r.URL.Path == "/api/v1/persona/repos/acme/app/pulls/28348/comments" {
				hits.Add(1)
				select {
				case entered <- struct{}{}:
				default:
				}
				select {
				case <-r.Context().Done():
				case <-release:
				}
				return
			}
			w.WriteHeader(http.StatusNotFound)
		}))
		t.Cleanup(srv.Close)
		t.Cleanup(func() { close(release) })

		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(srv.URL, testToken), receipts: store}
		sameArgs := json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"timeout after receive"}`)
		ctx, cancel := context.WithTimeout(t.Context(), 40*time.Millisecond)
		defer cancel()

		_, err = a.doAction(ctx, "req-timeout-1", "graft_comment", sameArgs)
		if err == nil || !strings.Contains(err.Error(), "outcome is unknown") {
			t.Fatalf("expected unknown-outcome error on timeout, got %v", err)
		}
		select {
		case <-entered:
		default:
			t.Fatal("test server did not receive POST before timeout")
		}
		if hits.Load() != 1 {
			t.Fatalf("POST hits=%d, want 1", hits.Load())
		}

		// Simulate restart and verify identical retry fails closed without re-POSTing.
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if reloaded.entries["req-timeout-1"].Status != "pending" {
			t.Fatalf("expected pending receipt after timeout, got %+v", reloaded.entries["req-timeout-1"])
		}
		restarted := &app{client: newClient(srv.URL, testToken), receipts: reloaded}
		if _, err := restarted.doAction(t.Context(), "req-timeout-1", "graft_comment", sameArgs); err == nil || !strings.Contains(err.Error(), "unknown outcome") {
			t.Fatalf("retry after timeout restart must fail closed, got %v", err)
		}
		if hits.Load() != 1 {
			t.Fatalf("timeout retry must not re-POST; hits=%d", hits.Load())
		}
	})

	t.Run("definitive_4xx_releases_receipt_for_retry", func(t *testing.T) {
		var mode atomic.Int32
		var hits atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost || r.URL.Path != "/api/v1/persona/repos/acme/app/pulls/28348/comments" {
				w.WriteHeader(http.StatusNotFound)
				return
			}
			hits.Add(1)
			switch mode.Load() {
			case 400:
				w.WriteHeader(http.StatusBadRequest)
				_, _ = w.Write([]byte(`{"error":"bad request"}`))
			case 422:
				w.WriteHeader(http.StatusUnprocessableEntity)
				_, _ = w.Write([]byte(`{"error":"validation failed"}`))
			case 404:
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(`{"error":"not found"}`))
			case 401:
				w.WriteHeader(http.StatusUnauthorized)
				_, _ = w.Write([]byte(`{"error":"unauthorized"}`))
			case 403:
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"forbidden"}`))
			case 4031:
				w.WriteHeader(http.StatusForbidden)
				_, _ = w.Write([]byte(`{"error":"shadow_read_only"}`))
			default:
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(comment{
					ID:           fmt.Sprintf("cmt-def-%04d", hits.Load()),
					ChangeNumber: 28348,
					Author:       commentAuthor{Kind: "human", Login: "reviewer"},
					Body:         "ok",
				})
			}
		}))
		t.Cleanup(srv.Close)

		cases := []struct {
			name    string
			code    int32
			wantErr error
			fixArgs bool
		}{
			{"400", 400, errRejected, true},
			{"422", 422, errRejected, true},
			{"404", 404, errNotFound, true},
			{"401", 401, errToken, false},
			{"403", 403, errForbidden, false},
			{"403_shadow_read_only", 4031, errReadOnly, false},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dir := t.TempDir()
				store, err := openWriteStore(dir)
				if err != nil {
					t.Fatal(err)
				}
				a := &app{client: newClient(srv.URL, testToken), receipts: store}
				reqID := "req-def-" + tc.name
				origArgs := json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"initial"}`)
				retryArgs := origArgs
				if tc.fixArgs {
					retryArgs = json.RawMessage(`{"owner":"acme","repo":"app","number":28348,"body":"corrected"}`)
				}

				before := hits.Load()
				mode.Store(tc.code)
				_, err = a.doAction(t.Context(), reqID, "graft_comment", origArgs)
				if !errors.Is(err, tc.wantErr) || strings.Contains(err.Error(), "outcome is unknown") {
					t.Fatalf("expected definitive %v, got %v", tc.wantErr, err)
				}
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatal(err)
				}
				if len(reloaded.entries) != 0 {
					t.Fatalf("expected empty reloaded store after definitive %s, got %+v", tc.name, reloaded.entries)
				}

				mode.Store(201)
				res1, err := a.doAction(t.Context(), reqID, "graft_comment", retryArgs)
				if err != nil {
					t.Fatalf("retry with same request_id after %s failed: %v", tc.name, err)
				}
				res2, err := a.doAction(t.Context(), reqID, "graft_comment", retryArgs)
				if err != nil || res1["text"] != res2["text"] {
					t.Fatalf("replay after recovery failed: err=%v res1=%v res2=%v", err, res1, res2)
				}
				if got := hits.Load() - before; got != 2 {
					t.Fatalf("expected exactly 2 POSTs (rejected + succeeded), got %d", got)
				}
			})
		}
	})

	t.Run("cleanup_write_failure_keeps_memory_and_disk_pending", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		backup := filepath.Join(dir, "write-receipts.backup")
		blocker := filepath.Join(store.path, "keep")
		swapped := false
		t.Cleanup(func() {
			if swapped {
				_ = os.Remove(blocker)
				_ = os.Remove(store.path)
				_ = os.Rename(backup, store.path)
			}
		})

		_, err = store.commit("req-cleanup-fail", "key-1", func() (string, error) {
			if err := os.Rename(store.path, backup); err != nil {
				t.Fatalf("rename receipt file to backup failed: %v", err)
			}
			if err := os.Mkdir(store.path, 0700); err != nil {
				t.Fatalf("mkdir blocker failed: %v", err)
			}
			if err := os.WriteFile(blocker, []byte("x"), 0600); err != nil {
				t.Fatalf("write blocker file failed: %v", err)
			}
			swapped = true
			return "", errRejected
		})
		if err == nil || !errors.Is(err, errRejected) || !strings.Contains(err.Error(), "receipt cleanup failed") {
			t.Fatalf("expected wrapped cleanup failure, got %v", err)
		}
		if rec, ok := store.entries["req-cleanup-fail"]; !ok || rec.Status != "pending" {
			t.Fatalf("in-memory receipt must stay pending when cleanup write fails, got %+v ok=%v", rec, ok)
		}
		_ = os.Remove(blocker)
		_ = os.Remove(store.path)
		if err := os.Rename(backup, store.path); err != nil {
			t.Fatal(err)
		}
		swapped = false
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if reloaded.entries["req-cleanup-fail"].Status != "pending" {
			t.Fatalf("reloaded receipt must match in-memory pending state, got %+v", reloaded.entries["req-cleanup-fail"])
		}
	})
}

type oracleReceipt struct {
	key    string
	status string
	text   string
}

type fsmCounters struct {
	done                  int
	replay                int
	uncertainPending      int
	pendingSameKeyRefused int
	pendingDiffKeyRefused int
	doneDiffKeyRefused    int
	definitiveReleased    int
	definitiveThenReused  int
	reloadedPending       int
	reloadedDone          int
	invalidIDRejected     int
	capacityFullRejected  int
}

func runSeededFSM(t *testing.T, seed uint64, idPool []string, steps int, counts *fsmCounters) {
	t.Helper()
	rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	oracle := map[string]oracleReceipt{}
	serverCallsByID := map[string]int{}
	releasedOnce := map[string]bool{}
	definitiveErrs := []error{errReadOnly, errForbidden, errToken, errNotFound, errRejected}
	uncertainErrs := []error{errUnavailable, errRateLimited, errors.New("Graft returned HTTP 500")}
	keys := []string{"k-a", "k-b"}

	checkParity := func(step int) {
		if len(store.entries) > 256 || len(oracle) > 256 {
			t.Fatalf("seed=%d step=%d exceeded 256-entry cap: store=%d oracle=%d", seed, step, len(store.entries), len(oracle))
		}
		if len(store.entries) != len(oracle) {
			t.Fatalf("seed=%d step=%d entry count mismatch: store=%d oracle=%d", seed, step, len(store.entries), len(oracle))
		}
		info, err := os.Stat(store.path)
		if errors.Is(err, os.ErrNotExist) {
			if len(oracle) != 0 {
				t.Fatalf("seed=%d step=%d receipt file missing with %d oracle entries", seed, step, len(oracle))
			}
			return
		}
		if err != nil {
			t.Fatalf("seed=%d step=%d stat failed: %v", seed, step, err)
		}
		if info.Mode().Perm() != 0600 {
			t.Fatalf("seed=%d step=%d mode=%o, want 0600", seed, step, info.Mode().Perm())
		}
		if info.Size() >= 2<<20 {
			t.Fatalf("seed=%d step=%d file too large: %d bytes", seed, step, info.Size())
		}
		disk, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed=%d step=%d openWriteStore failed: %v", seed, step, err)
		}
		if len(disk.entries) != len(oracle) {
			t.Fatalf("seed=%d step=%d disk count mismatch: disk=%d oracle=%d", seed, step, len(disk.entries), len(oracle))
		}
		for id, want := range oracle {
			got, ok := disk.entries[id]
			if !ok || got.Key != want.key || got.Status != want.status || got.Text != want.text {
				t.Fatalf("seed=%d step=%d id=%q disk mismatch: got=%+v ok=%v want=%+v", seed, step, id, got, ok, want)
			}
		}
	}

	for step := range steps {
		roll := rng.IntN(100)
		if roll < 12 {
			// Restart from disk.
			reloaded, err := openWriteStore(dir)
			if err != nil {
				t.Fatalf("seed=%d step=%d restart failed: %v", seed, step, err)
			}
			for _, r := range reloaded.entries {
				if r.Status == "pending" {
					counts.reloadedPending++
				} else if r.Status == "done" {
					counts.reloadedDone++
				}
			}
			store = reloaded
			checkParity(step)
			continue
		}
		if roll < 17 {
			// Invalid request_id must fail without calling fn or touching state.
			badID := ""
			if rng.IntN(2) == 0 {
				badID = strings.Repeat("x", 129)
			}
			called := false
			_, err := store.commit(badID, keys[0], func() (string, error) {
				called = true
				return "bad", nil
			})
			if err == nil || called {
				t.Fatalf("seed=%d step=%d invalid id accepted: err=%v called=%v", seed, step, err, called)
			}
			counts.invalidIDRejected++
			checkParity(step)
			continue
		}

		id := idPool[rng.IntN(len(idPool))]
		key := keys[rng.IntN(len(keys))]
		outcomeRoll := rng.IntN(100)
		beforeCalls := serverCallsByID[id]
		old, exists := oracle[id]

		var fnResult string
		var fnErr error
		if outcomeRoll < 45 {
			fnResult = fmt.Sprintf("ok-%s-%d-%d", id, step, rng.IntN(1000))
		} else if outcomeRoll < 75 {
			fnErr = definitiveErrs[rng.IntN(len(definitiveErrs))]
		} else {
			fnErr = uncertainErrs[rng.IntN(len(uncertainErrs))]
		}

		gotText, gotErr := store.commit(id, key, func() (string, error) {
			serverCallsByID[id]++
			if fnErr != nil {
				return "", fnErr
			}
			return fnResult, nil
		})
		afterCalls := serverCallsByID[id]

		switch {
		case exists && old.key != key:
			if gotErr == nil || !strings.Contains(gotErr.Error(), "different Graft parameters") || afterCalls != beforeCalls {
				t.Fatalf("seed=%d step=%d diff-key reuse violated: err=%v calls %d->%d", seed, step, gotErr, beforeCalls, afterCalls)
			}
			if old.status == "pending" {
				counts.pendingDiffKeyRefused++
			} else {
				counts.doneDiffKeyRefused++
			}
		case exists && old.status == "done":
			if gotErr != nil || gotText != old.text || afterCalls != beforeCalls {
				t.Fatalf("seed=%d step=%d done replay violated: text=%q want=%q err=%v calls %d->%d", seed, step, gotText, old.text, gotErr, beforeCalls, afterCalls)
			}
			counts.replay++
		case exists && old.status == "pending":
			if gotErr == nil || !strings.Contains(gotErr.Error(), "unknown outcome") || afterCalls != beforeCalls {
				t.Fatalf("seed=%d step=%d pending fail-closed violated: err=%v calls %d->%d", seed, step, gotErr, beforeCalls, afterCalls)
			}
			counts.pendingSameKeyRefused++
		case len(oracle) >= 256:
			if gotErr == nil || !strings.Contains(gotErr.Error(), "history is full") || afterCalls != beforeCalls {
				t.Fatalf("seed=%d step=%d capacity cap violated: err=%v calls %d->%d", seed, step, gotErr, beforeCalls, afterCalls)
			}
			counts.capacityFullRejected++
		default:
			if afterCalls != beforeCalls+1 {
				t.Fatalf("seed=%d step=%d fresh commit did not invoke fn once: calls %d->%d", seed, step, beforeCalls, afterCalls)
			}
			if fnErr == nil {
				if gotErr != nil || gotText != fnResult {
					t.Fatalf("seed=%d step=%d fresh ok violated: text=%q want=%q err=%v", seed, step, gotText, fnResult, gotErr)
				}
				oracle[id] = oracleReceipt{key: key, status: "done", text: fnResult}
				counts.done++
				if releasedOnce[id] {
					counts.definitiveThenReused++
				}
			} else if isDefinitiveRejection(fnErr) {
				if !errors.Is(gotErr, fnErr) || strings.Contains(gotErr.Error(), "outcome is unknown") {
					t.Fatalf("seed=%d step=%d definitive err violated: want=%v got=%v", seed, step, fnErr, gotErr)
				}
				releasedOnce[id] = true
				counts.definitiveReleased++
			} else {
				if gotErr == nil || !strings.Contains(gotErr.Error(), "outcome is unknown") {
					t.Fatalf("seed=%d step=%d uncertain err violated: got=%v", seed, step, gotErr)
				}
				oracle[id] = oracleReceipt{key: key, status: "pending"}
				counts.uncertainPending++
			}
		}
		checkParity(step)
	}
}

func TestWriteStoreSeededFSMProperties(t *testing.T) {
	var counts fsmCounters
	smallPool := make([]string, 10)
	for i := range smallPool {
		smallPool[i] = fmt.Sprintf("id-%02d", i)
	}
	for seed := range uint64(32) {
		runSeededFSM(t, seed+1, smallPool, 80, &counts)
	}

	// Dedicated seeded capacity-256 saturation walk.
	satDir := t.TempDir()
	satStore, err := openWriteStore(satDir)
	if err != nil {
		t.Fatal(err)
	}
	rng := rand.New(rand.NewPCG(9001, 42))
	for i := range 256 {
		id := fmt.Sprintf("sat-%03d", i)
		_, err := satStore.commit(id, "k-sat", func() (string, error) {
			if rng.IntN(4) == 0 {
				return "", errUnavailable
			}
			return "ok-" + id, nil
		})
		if err != nil && !strings.Contains(err.Error(), "outcome is unknown") {
			t.Fatalf("saturation commit %d unexpected err: %v", i, err)
		}
	}
	for i := range 16 {
		called := false
		_, err := satStore.commit(fmt.Sprintf("overflow-%02d", i), "k-sat", func() (string, error) {
			called = true
			return "bad", nil
		})
		if err == nil || !strings.Contains(err.Error(), "history is full") || called {
			t.Fatalf("overflow %d violated capacity cap: err=%v called=%v", i, err, called)
		}
		counts.capacityFullRejected++
	}
	if reloaded, err := openWriteStore(satDir); err != nil || len(reloaded.entries) != 256 {
		t.Fatalf("saturation reload failed: err=%v len=%d", err, len(reloaded.entries))
	}

	checks := []struct {
		name string
		n    int
	}{
		{"done", counts.done},
		{"replay", counts.replay},
		{"uncertainPending", counts.uncertainPending},
		{"pendingSameKeyRefused", counts.pendingSameKeyRefused},
		{"pendingDiffKeyRefused", counts.pendingDiffKeyRefused},
		{"doneDiffKeyRefused", counts.doneDiffKeyRefused},
		{"definitiveReleased", counts.definitiveReleased},
		{"definitiveThenReused", counts.definitiveThenReused},
		{"reloadedPending", counts.reloadedPending},
		{"reloadedDone", counts.reloadedDone},
		{"invalidIDRejected", counts.invalidIDRejected},
		{"capacityFullRejected", counts.capacityFullRejected},
	}
	for _, c := range checks {
		if c.n == 0 {
			t.Fatalf("anti-vacuity gate failed: transition class %s was never reached", c.name)
		}
	}
}

func TestWriteStoreConcurrentSameIDNoDoubleDispatch(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"ok_path", nil},
		{"uncertain_error_path", errUnavailable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store, err := openWriteStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			const workers = 16
			var calls atomic.Int64
			var okCount, unknownCount atomic.Int64
			start := make(chan struct{})
			var wg sync.WaitGroup
			wg.Add(workers)
			for range workers {
				go func() {
					defer wg.Done()
					<-start
					text, err := store.commit("same-id", "same-key", func() (string, error) {
						calls.Add(1)
						time.Sleep(5 * time.Millisecond)
						if tc.err != nil {
							return "", tc.err
						}
						return "once-only", nil
					})
					if tc.err == nil {
						if err != nil || text != "once-only" {
							t.Errorf("ok_path unexpected result: text=%q err=%v", text, err)
							return
						}
						okCount.Add(1)
					} else {
						if err == nil || !strings.Contains(err.Error(), "unknown") {
							t.Errorf("uncertain_error_path unexpected err: %v", err)
							return
						}
						unknownCount.Add(1)
					}
				}()
			}
			close(start)
			wg.Wait()
			if calls.Load() != 1 {
				t.Fatalf("fn invoked %d times, want exactly 1", calls.Load())
			}
			if tc.err == nil && okCount.Load() != workers {
				t.Fatalf("okCount=%d, want %d", okCount.Load(), workers)
			}
			if tc.err != nil && unknownCount.Load() != workers {
				t.Fatalf("unknownCount=%d, want %d", unknownCount.Load(), workers)
			}
		})
	}
}

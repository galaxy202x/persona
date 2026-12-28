package local

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/taskworkspace"
	"github.com/nwverse/persona/server/internal/workspacenaming"
	"pgregory.net/rapid"
)

func TestConcurrentBackendWorkspacePreparesShareOneColdMirrorFetch(t *testing.T) {
	home := workspaceTemp(t)
	remote := workspaceRemote(t, "main")
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	var wg sync.WaitGroup
	defer func() {
		cancel()
		wg.Wait()
	}()
	entered := make(chan struct{})
	release := make(chan struct{})
	var fetchCount atomic.Int32

	n := testService(&Service{home: home, dir: filepath.Join(home, ".persona"), state: &State{mirrors: mirrorManager{
		beforeFetch: func(ctx context.Context, _ string) error {
			if fetchCount.Add(1) == 1 {
				close(entered)
				select {
				case <-release:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			return nil
		},
	}}})

	req := repository.MirrorEnsureRequest{
		RepoID:   "web",
		Identity: testRepoIdentity(t, "web"),
		CloneURL: remote,
	}

	var results [2]repository.MirrorInfo
	var errs [2]error
	wg.Go(func() { results[0], errs[0] = n.ensureRepoMirror(ctx, req) })

	select {
	case <-entered:
	case <-ctx.Done():
		t.Fatal("first workspace never entered the mirror fetch")
	}
	wg.Go(func() { results[1], errs[1] = n.ensureRepoMirror(ctx, req) })

	// Hold the cold fetch until both preparations have joined it.
	ticker := time.NewTicker(time.Millisecond)
	defer ticker.Stop()
	for {
		n.state.mirrors.mu.Lock()
		f := n.state.mirrors.flights[string(req.RepoID)]
		joined := f != nil && f.waiters == 2
		n.state.mirrors.mu.Unlock()
		if joined {
			break
		}
		select {
		case <-ticker.C:
		case <-ctx.Done():
			t.Fatal("second workspace never joined the in-flight mirror fetch")
		}
	}
	close(release)
	wg.Wait()

	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d failed: %v", i, err)
		}
	}
	if fetchCount.Load() != 1 {
		t.Fatalf("expected single-flight to execute 1 fetch, got %d", fetchCount.Load())
	}
	if results[0].HeadCommit == "" || results[0].HeadCommit != results[1].HeadCommit {
		t.Fatalf("mismatched coalesced results: %+v vs %+v", results[0], results[1])
	}
	if results[0].Coalesced || !results[1].Coalesced {
		t.Fatalf("expected caller 0 Coalesced=false, caller 1 Coalesced=true; got %v, %v", results[0].Coalesced, results[1].Coalesced)
	}

	// Take the upstream offline after preflight. Both real workspace prepares must use the shared mirror.
	if err := os.Rename(remote, filepath.Join(workspaceTemp(t), "offline")); err != nil {
		t.Fatal(err)
	}
	source := workspacePlan(t, home, repository.LayoutRoot, remote).Source
	var preparations [2]taskworkspace.Record
	for i, todoID := range []string{"todo_first", "todo_second"} {
		source.TodoID, source.Repositories.TodoID = todoID, todoID
		preview := workspacenaming.Resolve(source, workspacenaming.NodeContext{Home: home, PersonaHome: n.dir})
		if preview.Plan == nil {
			t.Fatal(preview)
		}
		raw, err := json.Marshal(taskworkspace.Request{
			WorkspaceID: "ws_" + todoID,
			OperationID: "op_" + todoID,
			Plan:        *preview.Plan,
			MirrorRepos: []string{string(req.RepoID)},
		})
		if err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			out, err := n.Execute(ctx, "prepare", raw, nil)
			errs[i] = err
			if err == nil {
				preparations[i] = out.(taskworkspace.Record)
			}
		})
	}
	wg.Wait()
	for i, prep := range preparations {
		if errs[i] != nil || prep.Error != nil || prep.State != "ready" || len(prep.Repositories) != 1 ||
			prep.Repositories[0].ResolvedCommit != results[i].HeadCommit {
			t.Fatalf("workspace %d did not prepare from the shared mirror: %+v, %v", i, prep, errs[i])
		}
	}
	if fetchCount.Load() != 1 {
		t.Fatalf("expected one mirror fetch across both workspace preparations, got %d", fetchCount.Load())
	}
}

func TestRepoMirrorLogsGitStderrOnSourceFailure(t *testing.T) {
	dir := workspaceTemp(t)
	var logs bytes.Buffer
	n := testService(&Service{logger: log.New(&logs, "", 0)})
	missing := filepath.Join(dir, "missing-remote.git")
	req := repository.MirrorEnsureRequest{CloneURL: missing}
	_, err := (repoMirrorGit{node: n, dir: dir, hooks: filepath.Join(dir, "hooks")}).source(t.Context(), req, taskworkspace.GitTimeout, "ls-remote", "--", missing, "HEAD")
	if err == nil || strings.Contains(strings.ToLower(err.Error()), "fatal:") || strings.Contains(err.Error(), missing) {
		t.Fatalf("expected public mirror failure, got %v", err)
	}
	if got := strings.ToLower(logs.String()); !strings.Contains(got, "fatal:") {
		t.Fatalf("expected Git stderr in node log, got %q", got)
	}
}

func TestRepoMirrorCommandBudgetStartsAfterAdmission(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		const upstream = "https://example.com/team/repo.git"
		const timeout = repoMirrorFetchTimeout
		ctx, cancel := context.WithTimeout(t.Context(), 4*timeout)
		defer cancel()
		release := make(chan struct{})
		holder := make(chan error, 1)
		commandBudget := make(chan time.Duration, 1)
		n := &Service{state: &State{mirrors: mirrorManager{
			beforeFetch: func(ctx context.Context, _ string) error {
				deadline, _ := ctx.Deadline()
				commandBudget <- time.Until(deadline)
				<-ctx.Done()
				return ctx.Err()
			},
		}}}
		go func() {
			_, err := n.state.remoteFetches.run(ctx, upstream, func(ctx context.Context) (string, error) {
				select {
				case <-release:
					return "", nil
				case <-ctx.Done():
					return "", ctx.Err()
				}
			})
			holder <- err
		}()
		synctest.Wait()

		done := make(chan error, 1)
		req := repository.MirrorEnsureRequest{RepoID: "repo", CloneURL: upstream}
		go func() {
			_, err := (repoMirrorGit{node: n}).source(ctx, req, timeout, "fetch", "origin")
			done <- err
		}()
		<-time.After(2 * timeout)
		synctest.Wait()
		if len(commandBudget) != 0 || len(done) != 0 {
			t.Fatal("mirror command started or reached its command deadline while queued")
		}
		close(release)
		if err := <-holder; err != nil {
			t.Fatal(err)
		}
		select {
		case got := <-commandBudget:
			if got != timeout {
				t.Fatalf("mirror command budget after admission = %v, want %v", got, timeout)
			}
		case err := <-done:
			t.Fatalf("mirror exited before running the admitted command: %v", err)
		}
		if err := <-done; !errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
			t.Fatalf("mirror command error = %v with outer context error %v", err, ctx.Err())
		}
		assertRemoteFetchIdle(t, &n.state.remoteFetches)
	})
}

func TestRepoMirrorLiveCallerDoesNotInheritCanceledFlight(t *testing.T) {
	home := workspaceTemp(t)
	remote := workspaceRemote(t, "main")

	entered1 := make(chan struct{})
	canceled1 := make(chan struct{})
	release1 := make(chan struct{})
	var fetchCalls atomic.Int32

	n := testService(&Service{home: home, dir: filepath.Join(home, ".persona"), state: &State{mirrors: mirrorManager{
		beforeFetch: func(ctx context.Context, _ string) error {
			if fetchCalls.Add(1) == 1 {
				close(entered1)
				<-ctx.Done()
				close(canceled1)
				<-release1
				return ctx.Err()
			}
			return nil
		},
	}}})

	req := repository.MirrorEnsureRequest{
		RepoID:   "web",
		Identity: testRepoIdentity(t, "web"),
		CloneURL: remote,
	}

	ctxA, cancelA := context.WithCancel(t.Context())
	doneA := make(chan error, 1)
	go func() {
		_, err := n.ensureRepoMirror(ctxA, req)
		doneA <- err
	}()

	select {
	case <-entered1:
	case <-time.After(10 * time.Second):
		t.Fatal("first caller never entered fetch")
	}

	// Cancel the sole waiter while the flight is winding down.
	cancelA()
	select {
	case err := <-doneA:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled caller got err=%v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled caller did not return")
	}
	select {
	case <-canceled1:
	case <-time.After(5 * time.Second):
		t.Fatal("flight context was not canceled when last waiter left")
	}

	// A live caller arriving while the canceled flight is still winding down
	// must NOT coalesce onto it and inherit context.Canceled.
	type outcome struct {
		info repository.MirrorInfo
		err  error
	}
	doneB := make(chan outcome, 1)
	go func() {
		info, err := n.ensureRepoMirror(t.Context(), req)
		doneB <- outcome{info, err}
	}()

	// Give Caller B a brief window to reach m.flights before releasing the winding-down flight.
	<-time.After(40 * time.Millisecond)
	close(release1)

	select {
	case got := <-doneB:
		if got.err != nil {
			t.Fatalf("live caller failed after prior flight canceled: %v", got.err)
		}
		if !got.info.Exists || got.info.HeadCommit == "" {
			t.Fatalf("live caller got incomplete mirror info: %+v", got.info)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("live caller timed out")
	}

	if calls := fetchCalls.Load(); calls != 2 {
		t.Fatalf("expected 2 fetch attempts (canceled + fresh), got %d", calls)
	}
	n.state.mirrors.mu.Lock()
	remaining := len(n.state.mirrors.flights)
	n.state.mirrors.mu.Unlock()
	if remaining != 0 {
		t.Fatalf("leaked %d flight entries after completion", remaining)
	}
}

func TestRepoMirrorPreCanceledContextDoesNotStartFlight(t *testing.T) {
	home := workspaceTemp(t)
	remote := workspaceRemote(t, "main")

	var fetchCalls atomic.Int32
	n := testService(&Service{home: home, dir: filepath.Join(home, ".persona"), state: &State{mirrors: mirrorManager{
		beforeFetch: func(_ context.Context, _ string) error {
			fetchCalls.Add(1)
			return nil
		},
	}}})

	req := repository.MirrorEnsureRequest{
		RepoID:   "precanceled",
		Identity: testRepoIdentity(t, "precanceled"),
		CloneURL: remote,
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()

	_, err := n.ensureRepoMirror(ctx, req)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled ensureRepoMirror got err=%v, want context.Canceled", err)
	}
	// Verify no background flight was left running for the pre-canceled caller.
	n.state.mirrors.mu.Lock()
	_, active := n.state.mirrors.flights[string(req.RepoID)]
	n.state.mirrors.mu.Unlock()
	if active || fetchCalls.Load() != 0 {
		t.Fatalf("pre-canceled context spawned a background flight (active=%v fetchCalls=%d)", active, fetchCalls.Load())
	}
}

func TestRepoMirrorRapidCancelAndLiveCallers(t *testing.T) {
	home := workspaceTemp(t)
	remote := workspaceRemote(t, "main")
	var seq atomic.Int32

	rapid.Check(t, func(rt *rapid.T) {
		nCancel := rapid.IntRange(1, 3).Draw(rt, "nCancel")
		nLive := rapid.IntRange(1, 3).Draw(rt, "nLive")
		forceLive := rapid.Bool().Draw(rt, "forceLive")

		repoID := repository.RepositoryID(fmt.Sprintf("r-%d", seq.Add(1)))
		entered := make(chan struct{})
		var enteredOnce sync.Once
		release := make(chan struct{})
		var releaseOnce sync.Once

		n := testService(&Service{home: home, dir: filepath.Join(home, ".persona"), state: &State{mirrors: mirrorManager{
			beforeFetch: func(ctx context.Context, _ string) error {
				first := false
				enteredOnce.Do(func() {
					first = true
					close(entered)
				})
				if first {
					select {
					case <-ctx.Done():
						<-release
						return ctx.Err()
					case <-release:
					}
				}
				return nil
			},
		}}})

		baseReq := repository.MirrorEnsureRequest{
			RepoID:   repoID,
			Identity: testRepoIdentity(t, string(repoID)),
			CloneURL: remote,
		}

		// Launch canceling callers first.
		cancels := make([]context.CancelFunc, nCancel)
		cancelDone := make([]chan error, nCancel)
		for i := range nCancel {
			cctx, ccancel := context.WithCancel(t.Context())
			cancels[i] = ccancel
			cancelDone[i] = make(chan error, 1)
			go func(ch chan error) {
				_, err := n.ensureRepoMirror(cctx, baseReq)
				ch <- err
			}(cancelDone[i])
		}

		select {
		case <-entered:
		case <-time.After(10 * time.Second):
			releaseOnce.Do(func() { close(release) })
			rt.Fatal("initial flight never entered fetch")
		}

		// Cancel all initial callers and confirm they exit.
		for _, c := range cancels {
			c()
		}
		for i, ch := range cancelDone {
			select {
			case err := <-ch:
				if !errors.Is(err, context.Canceled) {
					releaseOnce.Do(func() { close(release) })
					rt.Fatalf("canceled caller %d got err=%v, want Canceled", i, err)
				}
			case <-time.After(5 * time.Second):
				releaseOnce.Do(func() { close(release) })
				rt.Fatalf("canceled caller %d did not return", i)
			}
		}

		// Launch live callers while the canceled flight is still blocked on release.
		liveReq := baseReq
		liveReq.Force = forceLive
		liveErrs := make([]chan error, nLive)
		for i := range nLive {
			liveErrs[i] = make(chan error, 1)
			go func(ch chan error) {
				info, err := n.ensureRepoMirror(t.Context(), liveReq)
				if err == nil && (!info.Exists || info.HeadCommit == "") {
					err = errors.New("incomplete mirror info")
				}
				ch <- err
			}(liveErrs[i])
		}

		<-time.After(15 * time.Millisecond)
		releaseOnce.Do(func() { close(release) })

		for i, ch := range liveErrs {
			select {
			case err := <-ch:
				if err != nil {
					rt.Fatalf("live caller %d failed: %v", i, err)
				}
			case <-time.After(15 * time.Second):
				rt.Fatalf("live caller %d timed out", i)
			}
		}

		n.state.mirrors.mu.Lock()
		rem := len(n.state.mirrors.flights)
		n.state.mirrors.mu.Unlock()
		if rem != 0 {
			rt.Fatalf("flight map leaked %d entries", rem)
		}
	})
}

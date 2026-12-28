package claudeplugin

import (
	"context"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// Owns must check MarketRoot under m.mu and the file lock so an in-flight Do(OpInstall/OpCheck)
// updating or creating the local marketplace is waited for instead of causing a false rejection.
func TestOwnsWaitsForCheckLockBeforeInspectingMarketRoot(t *testing.T) {
	t.Run("waits for concurrent in-process Do", func(t *testing.T) {
		fx := newFixture(t, "0.2.0")
		// Seed MarketRoot with an outdated file (simulating upgrade from 0.1.0 to 0.2.0) before Do runs.
		if err := os.MkdirAll(filepath.Join(fx.m.MarketRoot(), "hooks"), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(fx.m.MarketRoot(), "hooks", "register.ts"), []byte("old"), 0o644); err != nil {
			t.Fatal(err)
		}

		// Pause Do right after it acquires m.mu + lockFile (inside FindClaude, before syncDir runs).
		doEntered := make(chan struct{})
		releaseDo := make(chan struct{})
		origFind := fx.m.FindClaude
		var blocked bool
		fx.m.FindClaude = func(ctx context.Context) (Claude, bool) {
			if !blocked {
				blocked = true
				close(doEntered)
				<-releaseDo
			}
			return origFind(ctx)
		}

		doDone := make(chan error, 1)
		go func() {
			_, err := fx.m.Do(context.Background(), OpInstall)
			doDone <- err
		}()

		<-doEntered

		type ownsResult struct {
			ok  bool
			why string
		}
		ownsDone := make(chan ownsResult, 1)
		go func() {
			ok, why := fx.m.Owns(context.Background(), id, fx.dir)
			ownsDone <- ownsResult{ok: ok, why: why}
		}()

		// Owns must block on the check lock rather than reading the stale MarketRoot immediately.
		select {
		case res := <-ownsDone:
			close(releaseDo)
			<-doDone
			t.Fatalf("Owns returned early while Do held the check lock: ok=%v why=%q", res.ok, res.why)
		case <-time.After(50 * time.Millisecond):
		}

		close(releaseDo)
		if err := <-doDone; err != nil {
			t.Fatalf("Do(OpInstall): %v", err)
		}
		res := <-ownsDone
		if !res.ok {
			t.Fatalf("Owns after concurrent Do finished: ok=%v why=%q", res.ok, res.why)
		}
	})

	t.Run("waits for cross-process file lock before holdsExactly", func(t *testing.T) {
		fx := newFixture(t, "0.1.0")
		// Install first so Claude Code metadata is registered, then corrupt MarketRoot while holding lockFile
		// to simulate another process (e.g. CLI install/upgrade) mid-syncDir.
		fx.do(t, OpInstall)
		unlock, err := lockFile(filepath.Join(fx.m.DataDir, lockName))
		if err != nil {
			t.Fatal(err)
		}
		hook := filepath.Join(fx.m.MarketRoot(), "hooks", "register.ts")
		orig, err := os.ReadFile(hook)
		if err != nil {
			unlock()
			t.Fatal(err)
		}
		if err := os.WriteFile(hook, []byte("mid-upgrade"), 0o644); err != nil {
			unlock()
			t.Fatal(err)
		}

		type ownsResult struct {
			ok  bool
			why string
		}
		ownsDone := make(chan ownsResult, 1)
		go func() {
			ok, why := fx.m.Owns(context.Background(), id, fx.dir)
			ownsDone <- ownsResult{ok: ok, why: why}
		}()

		select {
		case res := <-ownsDone:
			unlock()
			t.Fatalf("Owns bypassed file lock and saw mid-upgrade folder: ok=%v why=%q", res.ok, res.why)
		case <-time.After(50 * time.Millisecond):
		}

		// Finish the simulated sync and release the file lock.
		if err := os.WriteFile(hook, orig, 0o644); err != nil {
			unlock()
			t.Fatal(err)
		}
		unlock()

		res := <-ownsDone
		if !res.ok {
			t.Fatalf("Owns after file lock released: ok=%v why=%q", res.ok, res.why)
		}
	})

	t.Run("missing DataDir returns false without creating files", func(t *testing.T) {
		fx := newFixture(t, "0.1.0")
		missing := filepath.Join(t.TempDir(), "does-not-exist")
		fx.m.DataDir = missing
		ok, _ := fx.m.Owns(context.Background(), id, fx.dir)
		if ok {
			t.Fatal("Owns returned true for missing DataDir")
		}
		if _, err := os.Stat(missing); !os.IsNotExist(err) {
			t.Fatalf("Owns created missing DataDir: stat err=%v", err)
		}
	})
}

func TestOwnsSerializedWithLockedMarketMutationsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		fx := newFixture(t, "0.1.0")
		fx.do(t, OpInstall)

		hook := filepath.Join(fx.m.MarketRoot(), "hooks", "register.ts")
		orig, err := os.ReadFile(hook)
		if err != nil {
			rt.Fatal(err)
		}

		rounds := rapid.IntRange(1, 6).Draw(rt, "rounds")
		for r := 0; r < rounds; r++ {
			// Hold the file lock, temporarily corrupt MarketRoot (as syncDir does mid-update),
			// launch concurrent Owns callers, restore exact files before unlocking, and verify
			// every caller observes the post-lock consistent state (never the transient corruption).
			extraName := rapid.StringMatching(`[a-z]{3,6}\.ts`).Draw(rt, "extra")
			extraPath := filepath.Join(fx.m.MarketRoot(), "hooks", extraName)
			leaveCorrupted := rapid.Bool().Draw(rt, "leaveCorrupted")

			unlock, err := lockFile(filepath.Join(fx.m.DataDir, lockName))
			if err != nil {
				rt.Fatal(err)
			}
			if err := os.WriteFile(hook, []byte("transient"), 0o644); err != nil {
				unlock()
				rt.Fatal(err)
			}
			if err := os.WriteFile(extraPath, []byte("stray"), 0o644); err != nil {
				unlock()
				rt.Fatal(err)
			}

			callers := rapid.IntRange(1, 3).Draw(rt, "callers")
			results := make([]bool, callers)
			var wg sync.WaitGroup
			for i := 0; i < callers; i++ {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					ok, _ := fx.m.Owns(context.Background(), id, fx.dir)
					results[idx] = ok
				}(i)
			}

			if !leaveCorrupted {
				if err := os.Remove(extraPath); err != nil {
					unlock()
					rt.Fatal(err)
				}
				if err := os.WriteFile(hook, orig, 0o644); err != nil {
					unlock()
					rt.Fatal(err)
				}
			}
			unlock()
			wg.Wait()

			want := !leaveCorrupted
			for i, got := range results {
				if got != want {
					rt.Fatalf("round %d caller %d: Owns=%v, want %v (leaveCorrupted=%v)", r, i, got, want, leaveCorrupted)
				}
			}

			// Restore clean state for the next round.
			if leaveCorrupted {
				_ = os.Remove(extraPath)
				if err := os.WriteFile(hook, orig, 0o644); err != nil {
					rt.Fatal(err)
				}
			}
		}
	})
}

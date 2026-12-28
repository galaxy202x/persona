package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"pgregory.net/rapid"
)

type panicExec struct {
	base CommandExecutor
}

func (p panicExec) LookPath(name string, extraDirs []string) (string, error) {
	return p.base.LookPath(name, extraDirs)
}

func (p panicExec) Run(ctx context.Context, spec CommandSpec) CommandResult {
	if strings.Contains(spec.Name, "pg_dump") {
		panic("unexpected pg_dump panic with postgres://admin:p@ss!9@db.local:5432/persona")
	}
	return p.base.Run(ctx, spec)
}

func TestEngineStartPanicReleasesLockNotifiesIdleAndReturnsOutcome(t *testing.T) {
	root := t.TempDir()
	home := setupFixturePersonaHome(t, root)
	dir := filepath.Join(root, "backups")
	cfg, err := ParseConfig(json.RawMessage(fmt.Sprintf(`{"execution_mode":"builtin","persona_home":%q,"backup_dir":%q}`, home, dir)), root)
	if err != nil {
		t.Fatal(err)
	}
	e := newBackupEngine(
		panicExec{base: makeFakeBackupExecutor(t, false, 0)},
		func() time.Time { return time.Date(2026, 12, 20, 3, 0, 0, 0, time.UTC) },
		func() (string, error) { return root, nil },
	)

	var idleCalled atomic.Bool
	idleDone := make(chan *EngineOutcome, 1)
	done, imm := e.Start(t.Context(), cfg, TriggerKindScheduled, func(phase BackupPhase, out *EngineOutcome) {
		if phase == PhaseIdle && out != nil {
			idleCalled.Store(true)
			idleDone <- out
		}
	})
	if imm != nil {
		t.Fatalf("unexpected immediate error: %+v", imm)
	}

	select {
	case out, ok := <-done:
		if !ok {
			t.Fatal("done channel closed without sending failure outcome")
		}
		if out.Code != EngineOutcomeFailed {
			t.Fatalf("outcome code = %q, want %q", out.Code, EngineOutcomeFailed)
		}
		if strings.Contains(out.Detail, "p@ss!9") {
			t.Fatalf("panic detail leaked password: %s", out.Detail)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Start done channel hung after executor panic")
	}

	select {
	case idleOut := <-idleDone:
		if idleOut == nil || idleOut.Code != EngineOutcomeFailed {
			t.Fatalf("idle callback got %+v, want EngineOutcomeFailed", idleOut)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("onChange(PhaseIdle, &outcome) was not called after panic (hub.Busy would stay stuck)")
	}
	if !idleCalled.Load() {
		t.Fatal("expected idle callback after panic")
	}
	if snap := e.Snapshot(); snap.Running || snap.Phase != PhaseIdle {
		t.Fatalf("engine snapshot after panic = %+v, want idle", snap)
	}

	// Lock file must be released cleanly so subsequent backups can run.
	f, err := os.OpenFile(filepath.Join(dir, ".backup.lock"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("backup lock remained held after panic: %v", err)
	}
}

func TestRedactSensitiveHandlesAtInURLPasswordAndTokenOnlyUserinfo(t *testing.T) {
	cases := []struct {
		name     string
		input    string
		leaks    []string
		preserve []string
	}{
		{
			name:     "postgres password with at-sign",
			input:    `connect failed: postgres://persona:p@ss:w@rd!99@127.0.0.1:5432/persona`,
			leaks:    []string{"persona:p", "p@ss", "w@rd!99"},
			preserve: []string{"127.0.0.1:5432/persona"},
		},
		{
			name:     "token-only userinfo without colon",
			input:    `proxy error https://tok_secret_value@proxy.internal:8443/v1`,
			leaks:    []string{"tok_secret_value"},
			preserve: []string{"proxy.internal:8443/v1"},
		},
		{
			name:     "adjacent urls preserve non-secret url",
			input:    `Get "https://hub.example.com/health": proxy http://alice:s@cret@proxy.local:8080 failed`,
			leaks:    []string{"alice", "s@cret"},
			preserve: []string{"https://hub.example.com/health", "proxy.local:8080"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := RedactSensitive(tc.input)
			for _, leak := range tc.leaks {
				if strings.Contains(got, leak) {
					t.Errorf("RedactSensitive leaked %q in %q", leak, got)
				}
			}
			for _, keep := range tc.preserve {
				if !strings.Contains(got, keep) {
					t.Errorf("RedactSensitive dropped %q in %q", keep, got)
				}
			}
		})
	}
}

func TestEnsureDisjointDirsRejectsMixedRelativeAndAbsoluteNesting(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	relHome := ".persona-disjoint-test"
	absBackupInside := filepath.Join(cwd, relHome, "backups")
	if err := ensureDisjointDirs(relHome, absBackupInside); err == nil {
		t.Fatalf("ensureDisjointDirs(%q, %q) succeeded, want nested-dir error", relHome, absBackupInside)
	}
	absHome := filepath.Join(cwd, relHome)
	relBackupInside := filepath.Join(relHome, "backups")
	if err := ensureDisjointDirs(absHome, relBackupInside); err == nil {
		t.Fatalf("ensureDisjointDirs(%q, %q) succeeded, want nested-dir error", absHome, relBackupInside)
	}
	if err := ensureDisjointDirs(relHome, absHome); err == nil {
		t.Fatalf("ensureDisjointDirs(%q, %q) succeeded, want equal-dir error", relHome, absHome)
	}
}

func TestRemotePruneKeepDropsExactExcessEvenWhenProtectedSortsFirst(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("bash not available")
	}
	root := t.TempDir()
	dbDaily := filepath.Join(root, "backups", "db", "daily")
	dbWeekly := filepath.Join(root, "backups", "db", "weekly")
	filesDaily := filepath.Join(root, "backups", "files", "daily")
	for _, d := range []string{dbDaily, dbWeekly, filesDaily} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Protected snapshot sorts FIRST lexicographically (e.g. due to clock/offset shift).
	protTS := "2026-11-01T010000-0500"
	other1 := "2026-11-01T013000-0400"
	other2 := "2026-11-01T020000-0400"
	for _, name := range []string{protTS, other1, other2} {
		if err := os.Mkdir(filepath.Join(dbDaily, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{other1, other2} {
		if err := os.Mkdir(filepath.Join(filesDaily, name), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	staging := filepath.Join(filesDaily, ".staging-"+protTS)
	if err := os.Mkdir(staging, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(staging, "hub.json"), []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}

	cmd := exec.Command("bash", "-se", "--", "backups", protTS, "2026-W44", "2", "0", "2")
	cmd.Env = append(os.Environ(), "HOME="+root)
	cmd.Stdin = strings.NewReader(remotePromoteFilesAndPruneScript)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("remote script failed: %v\n%s", err, out)
	}
	leftDB := listValidDirs(dbDaily, snapDirPattern)
	if len(leftDB) != 2 {
		t.Fatalf("db/daily has %d dirs (%v), want exactly 2 (keep=2 while protecting %s)", len(leftDB), leftDB, protTS)
	}
	leftFiles := listValidDirs(filesDaily, snapDirPattern)
	if len(leftFiles) != 2 {
		t.Fatalf("files/daily has %d dirs (%v), want exactly 2 (keep=2 while protecting %s)", len(leftFiles), leftFiles, protTS)
	}
}

func TestPropertyRedactSensitiveNeverLeaksURLUserinfo(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"postgres", "postgresql", "http", "https"}).Draw(rt, "scheme")
		user := rapid.StringMatching(`[a-z]{4,8}`).Draw(rt, "user")
		passA := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "passA")
		passB := rapid.StringMatching(`[A-Za-z0-9]{4,8}`).Draw(rt, "passB")
		withColon := rapid.Bool().Draw(rt, "withColon")
		host := rapid.StringMatching(`[a-z]{4,8}\.internal:5432`).Draw(rt, "host")

		var raw string
		if withColon {
			raw = fmt.Sprintf(`dial %s://%s:%s@%s@%s/persona failed`, scheme, user, passA, passB, host)
		} else {
			raw = fmt.Sprintf(`dial %s://%s%s@%s/persona failed`, scheme, passA, passB, host)
		}
		got := RedactSensitive(raw)
		if strings.Contains(got, passA) || strings.Contains(got, passB) {
			rt.Fatalf("RedactSensitive leaked password from %q -> %q", raw, got)
		}
		if !strings.Contains(got, host+"/persona") {
			rt.Fatalf("RedactSensitive damaged host/path %q -> %q", raw, got)
		}
	})
}

func TestPropertyEnsureDisjointDirsAbsoluteEquivalence(t *testing.T) {
	cwd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	rapid.Check(t, func(rt *rapid.T) {
		aSeg := rapid.StringMatching(`[a-z]{3,6}`).Draw(rt, "aSeg")
		bSeg := rapid.StringMatching(`[a-z]{3,6}`).Draw(rt, "bSeg")
		nested := rapid.Bool().Draw(rt, "nested")
		flipRel := rapid.Bool().Draw(rt, "flipRel")

		p1 := filepath.Join(cwd, "base-"+aSeg)
		var p2 string
		if nested {
			p2 = filepath.Join(p1, "sub-"+bSeg)
		} else {
			p2 = filepath.Join(cwd, "other-"+bSeg)
		}
		if flipRel {
			rel, rerr := filepath.Rel(cwd, p1)
			if rerr == nil {
				p1 = rel
			}
		} else {
			rel, rerr := filepath.Rel(cwd, p2)
			if rerr == nil {
				p2 = rel
			}
		}

		err := ensureDisjointDirs(p1, p2)
		if nested && err == nil {
			rt.Fatalf("expected nested paths (%q, %q) to be rejected", p1, p2)
		}
		if !nested && err != nil {
			rt.Fatalf("expected disjoint paths (%q, %q) to succeed, got %v", p1, p2, err)
		}
	})
}

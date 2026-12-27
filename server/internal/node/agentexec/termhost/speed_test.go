package termhost

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSpeedConfirmationAndRefusal(t *testing.T) {
	path := filepath.Join(t.TempDir(), "speed.jsonl")
	started := time.Now()
	oldEvent := fmt.Sprintf(`{"type":"event_msg","timestamp":%q,"payload":{"type":"thread_settings_applied","thread_settings":{"model":"example","reasoning_effort":"high","service_tier":"priority"}}}`, started.Add(-time.Second).Format(time.RFC3339Nano))
	turnCtx := fmt.Sprintf(`{"type":"turn_context","timestamp":%q,"payload":{"service_tier":"priority"}}`, started.Format(time.RFC3339Nano))
	if err := os.WriteFile(path, []byte(oldEvent+"\n"+turnCtx+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if speedRecorded(path, st.Size(), "priority", started) {
		t.Fatal("old setting or turn context confirmed a new command")
	}

	applied := fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"<local-command-stdout>Fast mode ON · $8/$40 per Mtok</local-command-stdout>"}}`, started.Add(time.Millisecond).UTC().Format(time.RFC3339Nano))
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(applied + "\n")
	_ = f.Close()
	st, _ = os.Stat(path)
	if !speedRecorded(path, st.Size(), "priority", started) {
		t.Fatal("fresh applied fast mode record was not recognized")
	}

	oldRefusal := "⎿ Fast mode requires usage credits"
	if got := terminalSpeedRefusal(oldRefusal, oldRefusal); got != "" {
		t.Fatalf("stale refusal matched: %q", got)
	}
	if got := terminalSpeedRefusal("", oldRefusal); got != "Fast mode requires usage credits" {
		t.Fatalf("new refusal = %q, want stripped refusal line", got)
	}
}

func TestFastModelAndVersionAtLeast(t *testing.T) {
	if !VersionAtLeast("2.1.321", [3]int{2, 1, 321}) || !VersionAtLeast("2.1.321-beta", [3]int{2, 1, 321}) || VersionAtLeast("2.1.320", [3]int{2, 1, 321}) || VersionAtLeast("bad", [3]int{2, 1, 0}) {
		t.Fatal("VersionAtLeast mismatch")
	}
	if !FastModel("claude-opus-5-5-20260101[1m]", "2.1.205", false, false) {
		t.Fatal("opus-5-5 should support /fast")
	}
	if FastModel("claude-opus-5-5", "2.1.205", false, true) {
		t.Fatal("opus on vertex must not offer /fast")
	}
	if FastModel("claude-opus-5-5", "2.1.205", true, false) {
		t.Fatal("fastUnavailable must disable /fast")
	}
	if !FastModel("claude-fable-5-2", "2.1.321", false, true) || FastModel("claude-fable-5-2", "2.1.320", false, false) {
		t.Fatal("fable version gate mismatch")
	}
}

type fakeClaudeSpeedDeps struct {
	path         string
	allowed      bool
	before       string
	after        string
	onPrompt     func(cmd string) error
	refreshed    bool
	notified     bool
	typedCmd     string
	pollInterval time.Duration
}

func (d *fakeClaudeSpeedDeps) TranscriptPath(string) string                         { return d.path }
func (d *fakeClaudeSpeedDeps) TierAllowed(string, string, os.FileInfo, string) bool { return d.allowed }
func (d *fakeClaudeSpeedDeps) CheckPaneReady(context.Context, string) error         { return nil }
func (d *fakeClaudeSpeedDeps) PlainDraftRefusal(context.Context, string) error      { return nil }
func (d *fakeClaudeSpeedDeps) ReadPane(context.Context, string) (string, error) {
	if d.typedCmd != "" {
		return d.after, nil
	}
	return d.before, nil
}
func (d *fakeClaudeSpeedDeps) Prompt(_ context.Context, _, cmd string) error {
	if d.onPrompt != nil {
		return d.onPrompt(cmd)
	}
	return nil
}
func (d *fakeClaudeSpeedDeps) DeliveryRefusal(err error) error { return nil }
func (d *fakeClaudeSpeedDeps) Uncertain(err error) error       { return err }
func (d *fakeClaudeSpeedDeps) Typed(_, cmd string)             { d.typedCmd = cmd }
func (d *fakeClaudeSpeedDeps) RefreshMeta(string, os.FileInfo) { d.refreshed = true }
func (d *fakeClaudeSpeedDeps) NotifySessionsSoon()             { d.notified = true }
func (d *fakeClaudeSpeedDeps) WaitTimeout() time.Duration      { return 120 * time.Millisecond }
func (d *fakeClaudeSpeedDeps) PollInterval() time.Duration {
	if d.pollInterval != 0 {
		return d.pollInterval
	}
	return 10 * time.Millisecond
}

func TestSetClaudeSpeedStateMachine(t *testing.T) {
	t.Run("confirms applied speed from transcript", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "claude.jsonl")
		if err := os.WriteFile(path, []byte(`{"type":"assistant"}`+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		d := &fakeClaudeSpeedDeps{
			path:    path,
			allowed: true,
			onPrompt: func(cmd string) error {
				if cmd != "/fast on" {
					t.Fatalf("cmd = %q, want /fast on", cmd)
				}
				f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
				if err != nil {
					return err
				}
				_, _ = fmt.Fprintf(f, `{"type":"user","timestamp":%q,"message":{"role":"user","content":"<local-command-stdout>Fast mode ON</local-command-stdout>"}}`+"\n", time.Now().UTC().Format(time.RFC3339Nano))
				return f.Close()
			},
		}
		if err := SetClaudeSpeed(d, context.Background(), "s1", "w1:p1", "priority"); err != nil {
			t.Fatalf("SetClaudeSpeed: %v", err)
		}
		if !d.refreshed || !d.notified {
			t.Fatalf("expected refresh and notify, got refreshed=%v notified=%v", d.refreshed, d.notified)
		}
	})

	t.Run("returns SpeedRefused on terminal refusal line", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "claude.jsonl")
		_ = os.WriteFile(path, []byte("{}\n"), 0o600)
		d := &fakeClaudeSpeedDeps{path: path, allowed: true, after: "⎿ Fast mode requires usage credits"}
		err := SetClaudeSpeed(d, context.Background(), "s1", "w1:p1", "priority")
		var refused *SpeedRefused
		if !errors.As(err, &refused) || refused.Reason() != "Fast mode requires usage credits" {
			t.Fatalf("err = %v, want *SpeedRefused", err)
		}
	})

	t.Run("returns ErrSpeedUnsupported when disallowed", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "claude.jsonl")
		_ = os.WriteFile(path, []byte("{}\n"), 0o600)
		d := &fakeClaudeSpeedDeps{path: path, allowed: false}
		if err := SetClaudeSpeed(d, context.Background(), "s1", "w1:p1", "priority"); !errors.Is(err, ErrSpeedUnsupported) {
			t.Fatalf("err = %v, want ErrSpeedUnsupported", err)
		}
	})

	t.Run("returns ErrSpeedUnconfirmed when timeout elapses", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "claude.jsonl")
		_ = os.WriteFile(path, []byte("{}\n"), 0o600)
		d := &fakeClaudeSpeedDeps{path: path, allowed: true}
		if err := SetClaudeSpeed(d, context.Background(), "s1", "w1:p1", "default"); !errors.Is(err, ErrSpeedUnconfirmed) {
			t.Fatalf("err = %v, want ErrSpeedUnconfirmed", err)
		}
	})

	t.Run("non-positive PollInterval does not panic", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "claude.jsonl")
		_ = os.WriteFile(path, []byte("{}\n"), 0o600)
		d := &fakeClaudeSpeedDeps{path: path, allowed: true, pollInterval: -time.Millisecond}
		if err := SetClaudeSpeed(d, context.Background(), "s1", "w1:p1", "default"); !errors.Is(err, ErrSpeedUnconfirmed) {
			t.Fatalf("err = %v, want ErrSpeedUnconfirmed", err)
		}
	})
}

func TestSpeedRecordedWithoutTrailingNewlineAndVersionEdgeCases(t *testing.T) {
	path := filepath.Join(t.TempDir(), "eof.jsonl")
	started := time.Now().UTC().Truncate(time.Millisecond)
	line := fmt.Sprintf(`{"type":"user","timestamp":%q,"message":{"role":"user","content":"<local-command-stdout>Fast mode ON</local-command-stdout>"}}`, started.Add(time.Millisecond).Format(time.RFC3339Nano))
	// No trailing newline at EOF.
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !speedRecorded(path, st.Size(), "priority", started) {
		t.Fatal("speedRecorded dropped final JSONL line without trailing newline")
	}
	if speedRecorded(path, 0, "priority", started) || speedRecorded(path, -1, "priority", started) {
		t.Fatal("non-positive size should return false")
	}

	if !VersionAtLeast("2.1.321+build.42", [3]int{2, 1, 321}) {
		t.Fatal("VersionAtLeast rejected SemVer build metadata")
	}
	if VersionAtLeast("2.1.-5", [3]int{2, 1, 0}) || VersionAtLeast("-2.1.321", [3]int{0, 0, 0}) {
		t.Fatal("VersionAtLeast accepted negative component")
	}
}

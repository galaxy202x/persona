package testkit

import (
	"context"
	"os/exec"
	"runtime"
	"strings"
	"testing"
)

func CheckTerminalPicksMergeAtApproval(t *testing.T, fixture ModelQueueFixture) {
	d := fixture(t, "blocked", true)
	d.NoteModes("default", "low")
	d.SetScreens(d.Screen(t, "claude-2.1.322-danger-shell-57.txt"), "")
	d.OnKeys(func(keys []string) { t.Errorf("answered a dialog: %v", keys) })
	if err := d.SetModes("", "medium"); err != nil {
		t.Fatal(err)
	}
	d.Queue("opus", "")
	if q := d.Pending("opus"); q.Effort != "medium" {
		t.Fatal(q)
	}
	d.Queue("sonnet", "high")
	d.Queue("opus", "")
	if q := d.Pending("opus"); q.Effort != "high" {
		t.Fatal(q)
	}
	if err := d.SetModes("", "max"); err != nil {
		t.Fatal(err)
	}
	if q := d.Pending("opus"); q.Effort != "max" {
		t.Fatal(q)
	}
	for _, mode := range []string{"plan", "acceptEdits"} {
		reply, err := d.Request(map[string]any{"session_id": d.SessionID, "permission_mode": mode})
		if err != nil || reply["applied"] != "queued" {
			t.Fatalf("%v / %v", reply, err)
		}
	}
	row := d.Row()
	if m, failed := row.PendingPermission, row.PermissionFailed; m != "acceptEdits" || failed || row.PermissionMode != "default" || row.PendingModel.Effort != "max" || row.Effort != "low" {
		t.Fatalf("pending and applied mixed: %v, %v, %+v", m, failed, row)
	}
	if err := d.SetModes("default", ""); err != nil {
		t.Fatal(err)
	}
	if d.PendingPermission() != "" || len(d.Typed()) != 0 {
		t.Fatal("did not cancel pending mode or typed at approval")
	}
	d.NoteModel("sonnet")
	d.Queue("sonnet", "")
	if d.Queued() != nil || d.PendingEffort() != "max" {
		t.Fatal("reselecting model discarded effort")
	}
}

func CheckTerminalStaleIdleNeverAnswersApproval(t *testing.T, fixture ModelQueueFixture) {
	d := fixture(t, "idle", true)
	approval := d.Screen(t, "claude-2.1.322-danger-shell-57.txt")
	d.SetScreens(approval, approval)
	d.OnKeys(func(keys []string) { t.Errorf("answered a dialog: %v", keys) })
	if err := d.SetModes("", "high"); err != nil || d.PendingEffort() != "high" {
		t.Fatalf("effort not held: %v", err)
	}
	if err := d.SetModes("plan", ""); err != nil || d.PendingPermission() != "plan" {
		t.Fatalf("permission not held: %v", err)
	}
	d.Queue("opus", "")
	if q := d.Pending("opus"); q.Effort != "high" || len(d.Typed()) != 0 {
		t.Fatalf("pick=%+v typed=%v", q, d.Typed())
	}
}

func CheckTerminalModelIgnoresStaleAcknowledgement(t *testing.T, fixture ModelQueueFixture) {
	d := fixture(t, "idle", true)
	stale := "❯ /model opus\n  ⎿  Set model to Opus\n" + d.Screen(t, "claude-2.1.312-empty-162.txt")
	d.SetScreens(stale, d.Screen(t, "claude-2.1.312-empty-162.ansi"))
	_, err := d.Request(map[string]any{"session_id": d.SessionID, "queue": true, "model": "opus"})
	if err == nil || len(d.Typed()) != 1 || d.PickedModel() != "" {
		t.Fatalf("stale confirmation accepted: err=%v, typed=%v", err, d.Typed())
	}
}

func CheckTerminalModelConfirmationDoesNotReplayOrAnswer(t *testing.T, fixture ModelQueueFixture) {
	const dialog = "─────────────────────\n  Switch model?\n  Your next response will be slower and use more tokens\n\n  ❯ 1. Yes, switch to Opus\n    2. No, go back\n\n  enter to confirm · esc to cancel\n"
	for _, confirmed := range []bool{false, true} {
		d := fixture(t, "idle", true)
		d.OnKeys(func(keys []string) { t.Errorf("answered the switch dialog: %v", keys) })
		d.OnPrompt(func(string) { d.SetScreens(dialog, dialog) })
		d.Queue("opus", "")
		if d.Pending("opus").ConfirmationOffset == nil {
			t.Fatal("missing user confirmation barrier")
		}
		d.Queue("opus", "") // reselecting cannot re-submit /model either
		d.Rest("idle")
		d.DrainWrites()
		d.Pending("opus")
		out := "Cancelled"
		if confirmed {
			out = "Set model to Opus"
		}
		text := "❯ /model opus\n  ⎿  " + out + "\n" + d.Screen(t, "claude-2.1.312-empty-162.txt")
		d.SetScreens(text, d.Screen(t, "claude-2.1.312-empty-162.ansi"))
		err := d.Apply()
		if (err == nil) != confirmed || len(d.Typed()) != 1 || (d.PickedModel() == "opus") != confirmed {
			t.Fatalf("confirmed=%v: err=%v, typed=%v, picked=%q", confirmed, err, d.Typed(), d.PickedModel())
		}
	}
}

func CheckTerminalEffortRejectsSilentClamp(t *testing.T, fixture ModelQueueFixture) {
	d := fixture(t, "working", true)
	for _, pair := range [][2]string{{"claude-sonnet-4-6[1m]", "xhigh"}, {"claude-opus-4-6", "xhigh"}, {"claude-opus-4-5", "max"}, {"claude-haiku-4-5", "high"}} {
		_, err := d.Request(map[string]any{"session_id": d.SessionID, "queue": true, "model": pair[0], "effort": pair[1]})
		if d.Code(err) != "bad_request" || d.Queued() != nil || len(d.Typed()) != 0 {
			t.Fatalf("accepted CLI silent clamp %v: %v", pair, err)
		}
	}
	d.Queue("claude-sonnet-4-6", "max")
}

func CheckTerminalPermissionFailureReadsBackIntermediateMode(t *testing.T, fixture ModelQueueFixture) {
	d := fixture(t, "blocked", true)
	d.NoteModes("default", "")
	if err := d.SetModes("plan", ""); err != nil {
		t.Fatal(err)
	}
	d.SetStatus("idle")
	d.OnKeys(func(keys []string) {
		d.SetScreens("────────────\n❯ \n────────────\n⏵⏵ accept edits on (shift+tab to cycle)\n", "")
	})
	virtually(t, func() { _ = d.Apply() })
	if m := d.Permission(); m != "acceptEdits" || !d.PermissionFailed() {
		t.Fatalf("expected actual intermediate mode and a failure, got %q", m)
	}
}

func CheckTerminalPermissionFailedReductionHoldsNextSend(t *testing.T, fixture ModelQueueFixture) {
	d := fixture(t, "blocked", true)
	d.NoteModes("bypassPermissions", "")
	if err := d.SetModes("default", ""); err != nil {
		t.Fatal(err)
	}
	d.SetScreens("unrecognized screen", d.Screen(t, "claude-2.1.312-empty-162.ansi"))
	d.SetStatus("idle")
	if err := d.Tell("follow-up"); d.Code(err) != d.ModesTUIFailed || len(d.Typed()) != 0 {
		t.Fatalf("sent before reducing permissions: %v, typed=%v", err, d.Typed())
	}
	if m := d.Permission(); m != "bypassPermissions" || !d.PermissionFailed() {
		t.Fatalf("lost failed change: mode=%q", m)
	}
}

func CheckTerminalPermissionReadonlyCannotGrant(t *testing.T, fixture ModelQueueFixture) {
	d := fixture(t, "blocked", true)
	d.MakeReadonly()
	for _, mode := range []string{"acceptEdits", "bypassPermissions"} {
		if err := d.SetModes(mode, ""); d.Code(err) != "modes_unsupported" {
			t.Fatalf("mode %q: %v", mode, err)
		}
	}
	if d.RestartMode() != "" || d.PendingPermission() != "" || len(d.Typed()) != 0 {
		t.Fatal("read-only permission change escaped authorization")
	}
}

func CheckTerminalEffortEnvironmentWins(t *testing.T, fixture ModelQueueFixture) {
	if runtime.GOOS != "linux" {
		t.Skip("uses procfs")
	}
	d := fixture(t, "working", true)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cmd := exec.CommandContext(ctx, "sleep", "60")
	cmd.Env = []string{"CLAUDE_CODE_EFFORT_LEVEL=low"}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { cancel(); _ = cmd.Wait() }()
	pid := cmd.Process.Pid
	d.TrackProcess(pid)
	if err := d.SetModes("", "high"); err == nil || !strings.Contains(err.Error(), "CLAUDE_CODE_EFFORT_LEVEL") {
		t.Fatalf("environment override not caught: %v", err)
	}
	if d.PendingEffort() != "" || len(d.Typed()) != 0 {
		t.Fatal("accepted a masked pick")
	}
}

package supervisequeue_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSetupDelayExponentialAndCapped(t *testing.T) {
	base := 30 * time.Second
	capDur := time.Hour
	want := []time.Duration{
		30 * time.Second,
		time.Minute,
		2 * time.Minute,
		4 * time.Minute,
		8 * time.Minute,
		16 * time.Minute,
		32 * time.Minute,
		time.Hour,
		time.Hour,
		time.Hour,
	}
	for i, w := range want {
		if got := supervisequeue.SetupDelay(base, capDur, i+1); got != w {
			t.Fatalf("SetupDelay(30s, 1h, %d) = %v, want %v", i+1, got, w)
		}
	}
	if got := supervisequeue.SetupDelay(base, capDur, 1000); got != capDur {
		t.Fatalf("SetupDelay overflow check: got %v, want %v", got, capDur)
	}
	if got := supervisequeue.SetupDelay(0, capDur, 1); got != 0 {
		t.Fatalf("SetupDelay(0, 1h, 1) = %v, want 0", got)
	}
	if got := supervisequeue.SetupDelay(2*time.Minute, time.Minute, 3); got != 2*time.Minute {
		t.Fatalf("SetupDelay with cap < base: got %v, want 2m", got)
	}
}

func TestSetupTrackerFakeClockAndClear(t *testing.T) {
	var tr supervisequeue.SetupTracker
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

	d1 := tr.Record("conv-a", "box-1", proto.CodeLauncherMissing, 30*time.Second, time.Hour, now)
	if d1 != 30*time.Second || tr.Fails("conv-a") != 1 {
		t.Fatalf("first record: delay=%v fails=%d", d1, tr.Fails("conv-a"))
	}
	if rem := tr.Remaining("conv-a", now.Add(20*time.Second)); rem != 10*time.Second {
		t.Fatalf("remaining at +20s = %v, want 10s", rem)
	}
	if rem := tr.Remaining("conv-a", now.Add(30*time.Second)); rem != 0 {
		t.Fatalf("remaining at +30s = %v, want 0", rem)
	}

	// Same setup code doubles backoff.
	now = now.Add(30 * time.Second)
	d2 := tr.Record("conv-a", "box-1", proto.CodeLauncherMissing, 30*time.Second, time.Hour, now)
	if d2 != time.Minute || tr.Fails("conv-a") != 2 {
		t.Fatalf("second record: delay=%v fails=%d", d2, tr.Fails("conv-a"))
	}

	// Changing setup code resets consecutive count to 1.
	now = now.Add(time.Minute)
	d3 := tr.Record("conv-a", "box-1", proto.CodeNodeOutdated, 30*time.Second, time.Hour, now)
	if d3 != 30*time.Second || tr.Fails("conv-a") != 1 || tr.Code("conv-a") != proto.CodeNodeOutdated {
		t.Fatalf("code switch: delay=%v fails=%d code=%q", d3, tr.Fails("conv-a"), tr.Code("conv-a"))
	}

	tr.Record("conv-b", "box-2", proto.CodeClaudeMissing, 30*time.Second, time.Hour, now)
	convs, machines := tr.ClearMatching(func(_, machine string) bool { return machine == "box-1" })
	if len(convs) != 1 || convs[0] != "conv-a" || machines[0] != "box-1" {
		t.Fatalf("ClearMatching(box-1) = (%v, %v)", convs, machines)
	}
	if tr.Remaining("conv-a", now) != 0 || tr.Remaining("conv-b", now) == 0 {
		t.Fatalf("after ClearMatching: remA=%v remB=%v", tr.Remaining("conv-a", now), tr.Remaining("conv-b", now))
	}
	if !tr.Clear("conv-b") || tr.Len() != 0 {
		t.Fatalf("Clear(conv-b) left len=%d", tr.Len())
	}
}

func TestClassifyRelayFailureLauncherAndClaudeMissing(t *testing.T) {
	for _, code := range []string{proto.CodeLauncherMissing, proto.CodeClaudeMissing, proto.CodeNodeOutdated} {
		errWithDelivered := &rpc.Error{
			Code:    code,
			Message: "old-cli did not start (exited after 300ms): persona: old-cli: command not found",
			Data:    json.RawMessage(`{"delivered":"none","launcher":"old-cli"}`),
		}
		got := supervisequeue.ClassifyRelayFailure(errWithDelivered, code, true, "switching", "machine_offline", "node_closed")
		if got != supervisequeue.FailureSetup {
			t.Fatalf("code %s: classified as %d, want FailureSetup (%d)", code, got, supervisequeue.FailureSetup)
		}
		if supervisequeue.RelayInDoubt(errWithDelivered) {
			t.Fatalf("code %s: must not be in doubt", code)
		}
		if !supervisequeue.SendNotTaken(errWithDelivered, got, code, "machine_offline") {
			t.Fatalf("code %s: SendNotTaken must be true", code)
		}

		// Even without explicit delivered:"none" payload, setup-class errors prove nothing started.
		bareErr := &rpc.Error{Code: code, Message: "missing"}
		gotBare := supervisequeue.ClassifyRelayFailure(bareErr, code, true, "switching", "machine_offline", "node_closed")
		if gotBare != supervisequeue.FailureSetup || !supervisequeue.SendNotTaken(bareErr, gotBare, code, "machine_offline") {
			t.Fatalf("bare code %s: got class=%d notTaken=%v", code, gotBare, supervisequeue.SendNotTaken(bareErr, gotBare, code, "machine_offline"))
		}
	}
}

func TestExtractMissingLauncher(t *testing.T) {
	cases := []struct {
		name string
		err  error
		code string
		want string
	}{
		{
			name: "rpc data launcher wins",
			err: &rpc.Error{
				Code:    proto.CodeLauncherMissing,
				Message: "other-cli did not start",
				Data:    json.RawMessage(`{"delivered":"none","launcher":"custom-launcher"}`),
			},
			code: proto.CodeLauncherMissing,
			want: "custom-launcher",
		},
		{
			name: "bash command not found",
			err:  errors.New("legacy-cli did not start (exited after 300ms)\npersona: legacy-cli: command not found"),
			code: proto.CodeLauncherMissing,
			want: "legacy-cli",
		},
		{
			name: "zsh command not found",
			err:  errors.New("zsh:1: command not found: legacy-zsh"),
			code: proto.CodeLauncherMissing,
			want: "legacy-zsh",
		},
		{
			name: "did not start prefix",
			err:  errors.New("start failed: alt-bin did not start (exited after 200ms)"),
			code: proto.CodeLauncherMissing,
			want: "alt-bin",
		},
		{
			name: "model pick missing on host",
			err:  errors.New("launcher retired-bin is not on host"),
			code: proto.CodeLauncherMissing,
			want: "retired-bin",
		},
		{
			name: "claude_missing fallback",
			err:  &rpc.Error{Code: proto.CodeClaudeMissing, Message: "binary not found"},
			code: proto.CodeClaudeMissing,
			want: "Claude Code",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := supervisequeue.ExtractMissingLauncher(tc.err, tc.code); got != tc.want {
				t.Fatalf("ExtractMissingLauncher = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSetupHeldNoticeLocalesAndDedup(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		n := supervisequeue.SetupHeldNotice(lang, "box-1", "conv-old", "Release Lead", proto.CodeLauncherMissing, "missing-cli")
		if n.Title == "" || !strings.Contains(n.Body, "Release Lead") || !strings.Contains(n.Body, "missing-cli") {
			t.Fatalf("lang %s: notice missing conversation or launcher: title=%q body=%q", lang, n.Title, n.Body)
		}
		if n.DeviceID != "box-1" || n.SessionID != "conv-old" || !strings.HasPrefix(n.ID, "relay_setup_") {
			t.Fatalf("lang %s: unexpected metadata %+v", lang, n)
		}
		generic := supervisequeue.SetupHeldNotice(lang, "box-1", "conv-old", "Release Lead", proto.CodeNodeOutdated, "")
		if generic.Body == "" || !strings.Contains(generic.Body, "Release Lead") {
			t.Fatalf("lang %s: generic notice missing conversation: %q", lang, generic.Body)
		}
	}

	var notified map[string][]string
	var added bool
	notified, added = supervisequeue.MarkSetupNotice(notified, "conv-old", proto.CodeLauncherMissing)
	if !added || !supervisequeue.SetupNoticeRecorded(notified, "conv-old", proto.CodeLauncherMissing) {
		t.Fatal("expected first mark to record notice")
	}
	if _, again := supervisequeue.MarkSetupNotice(notified, "conv-old", proto.CodeLauncherMissing); again {
		t.Fatal("duplicate (conv, code) must not report newly added")
	}
	if notified, added = supervisequeue.MarkSetupNotice(notified, "conv-old", proto.CodeNodeOutdated); !added {
		t.Fatal("distinct code on same conversation should record")
	}
	if notified, cleared := supervisequeue.ClearSetupNotice(notified, "conv-old"); !cleared || notified != nil {
		t.Fatalf("ClearSetupNotice: cleared=%v notified=%v", cleared, notified)
	}
}

// Tools that did not load (#31628) are retried the way the relay drain does (recordSetupFailureLocked): a backoff capped
// at ToolSetupBackoffMax, quiet at first, the owner told once at the ToolSetupNoticeAfter-th failure in a row, and a
// delivery clearing both the backoff and the notice. A missing launcher keeps its hour cap and is told at once.
func TestToolSetupFailureRetriesQuietlyThenTellsOnce(t *testing.T) {
	const code, conv, base = "agy_mcp_unavailable", "side1", 30 * time.Second
	now := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	maxCap := supervisequeue.SetupBackoffMaxFor(code, supervisequeue.SetupBackoffMax)
	if maxCap != supervisequeue.ToolSetupBackoffMax {
		t.Fatalf("tool-setup backoff cap %v, want %v", maxCap, supervisequeue.ToolSetupBackoffMax)
	}
	if got := supervisequeue.SetupBackoffMaxFor(proto.CodeLauncherMissing, supervisequeue.SetupBackoffMax); got != supervisequeue.SetupBackoffMax {
		t.Fatalf("launcher_missing backoff cap %v, want %v", got, supervisequeue.SetupBackoffMax)
	}
	if !supervisequeue.SetupNoticeDue(proto.CodeLauncherMissing, 1) {
		t.Fatal("a missing launcher is told at its first failure")
	}
	var tr supervisequeue.SetupTracker
	var notified map[string][]string
	toldAt := 0
	for i, want := range []time.Duration{base, time.Minute, 2 * time.Minute, 4 * time.Minute, 8 * time.Minute, 10 * time.Minute, 10 * time.Minute} {
		if got := tr.Record(conv, "box", code, base, maxCap, now); got != want {
			t.Fatalf("failure %d: backoff %v, want %v", i+1, got, want)
		}
		if tr.Remaining(conv, now.Add(want)) != 0 {
			t.Fatalf("failure %d: still held after its backoff", i+1)
		}
		now = now.Add(want)
		if !supervisequeue.SetupNoticeDue(code, tr.Fails(conv)) {
			continue
		}
		var newly bool
		if notified, newly = supervisequeue.MarkSetupNotice(notified, conv, code); newly {
			if toldAt != 0 {
				t.Fatalf("told again at failure %d", i+1)
			}
			toldAt = i + 1
		}
	}
	if toldAt != supervisequeue.ToolSetupNoticeAfter {
		t.Fatalf("told at failure %d, want %d", toldAt, supervisequeue.ToolSetupNoticeAfter)
	}
	// The message goes in: the drain clears the backoff and the notice, so a later failure starts quiet again.
	tr.Clear(conv)
	notified, cleared := supervisequeue.ClearSetupNotice(notified, conv)
	if !cleared || tr.Fails(conv) != 0 || supervisequeue.SetupNoticeRecorded(notified, conv, code) {
		t.Fatalf("after delivery: cleared %v, %d failures, notice recorded %v", cleared, tr.Fails(conv),
			supervisequeue.SetupNoticeRecorded(notified, conv, code))
	}
	if tr.Record(conv, "box", code, base, maxCap, now); supervisequeue.SetupNoticeDue(code, tr.Fails(conv)) {
		t.Fatal("the first failure after a delivery told the owner")
	}
}

func TestPauseRelayForWedged(t *testing.T) {
	if !supervisequeue.PauseRelayForWedged(proto.Session{TurnErrorCode: proto.TurnErrorStreamIdleWedged}) {
		t.Fatal("stream_idle_wedged session must pause automatic relays")
	}
	if supervisequeue.PauseRelayForWedged(proto.Session{TurnErrorCode: proto.TurnErrorUpstreamUnavailable}) {
		t.Fatal("transient upstream_unavailable session must not pause relays as wedged")
	}
	if supervisequeue.PauseRelayForWedged(proto.Session{}) {
		t.Fatal("healthy session must not pause relays")
	}
}

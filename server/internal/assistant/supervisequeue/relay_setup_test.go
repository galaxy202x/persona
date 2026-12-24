package supervisequeue_test

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"pgregory.net/rapid"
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
	convs, machines := tr.ClearMatching("", func(_, machine string) bool { return machine == "box-1" })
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

// A conversation that refuses every message (channel_required, #36759) is pushed about once until a message goes in
// again; other refusals are pushed each time, as before, and the push says why in plain words.
func TestRefusalNoticeFoldsChannelRequiredUntilClear(t *testing.T) {
	var tr supervisequeue.SetupTracker
	code := proto.CodeAgyChannelRequired
	if !tr.RefusalNoticeDue("conv-a", code) || tr.RefusalNoticeDue("conv-a", code) || tr.RefusalNoticeDue("conv-a", code) {
		t.Fatal("channel_required must be pushed once per conversation")
	}
	if !tr.RefusalNoticeDue("conv-b", code) {
		t.Fatal("another conversation's refusal is news")
	}
	if !tr.RefusalNoticeDue("conv-a", "not_allowed") || !tr.RefusalNoticeDue("conv-a", "not_allowed") {
		t.Fatal("a refusal that does not refuse every message is pushed each time")
	}
	if tr.Clear("conv-a") || !tr.RefusalNoticeDue("conv-a", code) {
		t.Fatal("after a message went in (Clear), the next channel_required is pushed again; Clear reports setup state only")
	}
	if key := supervisequeue.RefusedBodyKey("task_notice", "supervise", code, false); key != "assistant-conversations.relay_sign_in_changed" {
		t.Fatalf("body key = %q", key)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		if body := i18n.T(lang, "assistant-conversations.relay_sign_in_changed"); !strings.Contains(body, "Antigravity") {
			t.Fatalf("%s body = %q", lang, body)
		}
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

func TestClassifyUncodedUnavailableSetupRefusals(t *testing.T) {
	for _, tc := range []struct {
		name        string
		err         error
		wantCode    string
		wantClass   int
		wantNotTake bool
	}{
		{
			name:        "uncoded unknown model id",
			err:         &rpc.Error{Message: "Unknown model ID: gemini-4-neon-xhigh"},
			wantCode:    "assistant_model_unresolved",
			wantClass:   supervisequeue.FailureSetup,
			wantNotTake: true,
		},
		{
			name:        "internal model_not_found",
			err:         &rpc.Error{Code: "internal", Message: "model_not_found"},
			wantCode:    "assistant_model_unresolved",
			wantClass:   supervisequeue.FailureSetup,
			wantNotTake: true,
		},
		{
			name:        "uncoded sign-in required",
			err:         &rpc.Error{Message: "agy models failed (exit code 1); stderr: ...&authuser: sign-in required"},
			wantCode:    "assistant_auth_required",
			wantClass:   supervisequeue.FailureSetup,
			wantNotTake: true,
		},
		{
			name:        "internal please sign in",
			err:         &rpc.Error{Code: "internal", Message: "Please sign in with your Google account"},
			wantCode:    "assistant_auth_required",
			wantClass:   supervisequeue.FailureSetup,
			wantNotTake: true,
		},
		{
			name:        "explicit agy_signin_timeout code",
			err:         &rpc.Error{Code: "agy_signin_timeout", Message: "agy models did not answer within 15s (sign-in may have expired)"},
			wantCode:    "agy_signin_timeout",
			wantClass:   supervisequeue.FailureSetup,
			wantNotTake: true,
		},
		{
			name:        "internal signed out",
			err:         &rpc.Error{Code: "internal", Message: "Account signed out; authenticate again"},
			wantCode:    "assistant_auth_required",
			wantClass:   supervisequeue.FailureSetup,
			wantNotTake: true,
		},
		{
			name:        "internal sign in required without hyphen",
			err:         &rpc.Error{Code: "internal", Message: "Google sign in required before running"},
			wantCode:    "assistant_auth_required",
			wantClass:   supervisequeue.FailureSetup,
			wantNotTake: true,
		},
		{
			name:        "internal invalid_grant",
			err:         &rpc.Error{Code: "internal", Message: "oauth2: invalid_grant (Token has been expired or revoked.)"},
			wantCode:    "assistant_auth_required",
			wantClass:   supervisequeue.FailureSetup,
			wantNotTake: true,
		},
		{
			name:        "internal invalid refresh token",
			err:         &rpc.Error{Code: "internal", Message: "invalid refresh token"},
			wantCode:    "assistant_auth_required",
			wantClass:   supervisequeue.FailureSetup,
			wantNotTake: true,
		},
		{
			name:        "internal individual quota reached",
			err:         &rpc.Error{Code: "internal", Message: "⚠ Individual quota reached. Please upgrade your subscription to increase your limits. Resets in 167h10m55s."},
			wantCode:    proto.TurnErrorUsageLimit,
			wantClass:   supervisequeue.FailureSetup,
			wantNotTake: true,
		},
		{
			name:        "generic internal error stays FailureNotNow",
			err:         &rpc.Error{Code: "internal", Message: "temporary bridge EOF"},
			wantCode:    "internal",
			wantClass:   supervisequeue.FailureNotNow,
			wantNotTake: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rawCode, coded := supervisequeue.ErrorCode(tc.err)
			if gotCode := supervisequeue.SetupErrorCode(tc.err); gotCode != tc.wantCode {
				t.Fatalf("SetupErrorCode = %q, want %q", gotCode, tc.wantCode)
			}
			gotClass := supervisequeue.ClassifyRelayFailure(tc.err, rawCode, coded, "switching", "machine_offline", "node_closed")
			if gotClass != tc.wantClass {
				t.Fatalf("ClassifyRelayFailure = %d, want %d", gotClass, tc.wantClass)
			}
			if gotNotTake := supervisequeue.SendNotTaken(tc.err, gotClass, rawCode, "machine_offline"); gotNotTake != tc.wantNotTake {
				t.Fatalf("SendNotTaken = %v, want %v", gotNotTake, tc.wantNotTake)
			}
			if gotClass != supervisequeue.FailureSetup {
				return
			}
			var tr supervisequeue.SetupTracker
			now := time.Date(2026, 12, 17, 10, 55, 0, 0, time.UTC)
			const base = 30 * time.Second
			if d1 := tr.Record("conv-1", "box", tc.wantCode, base, supervisequeue.SetupBackoffMaxFor(tc.wantCode, supervisequeue.SetupBackoffMax), now); d1 != base {
				t.Fatalf("1st backoff = %v, want %v", d1, base)
			}
			if d2 := tr.Record("conv-1", "box", tc.wantCode, base, supervisequeue.SetupBackoffMaxFor(tc.wantCode, supervisequeue.SetupBackoffMax), now.Add(base)); d2 != time.Minute {
				t.Fatalf("2nd backoff = %v, want 1m", d2)
			}
			if gotNotice := supervisequeue.SetupNoticeDue(tc.wantCode, 1); tc.wantCode == proto.TurnErrorUsageLimit {
				if gotNotice {
					t.Fatalf("SetupNoticeDue(%q, 1) = true, want false so usage limits do not trigger launcher-failure notices", tc.wantCode)
				}
				return
			} else if !gotNotice {
				t.Fatalf("SetupNoticeDue(%q, 1) = false, want true", tc.wantCode)
			}
			var notified map[string][]string
			var added bool
			if notified, added = supervisequeue.MarkSetupNotice(notified, "conv-1", tc.wantCode); !added {
				t.Fatal("expected MarkSetupNotice to record first notice")
			}
			if _, again := supervisequeue.MarkSetupNotice(notified, "conv-1", tc.wantCode); again {
				t.Fatal("expected MarkSetupNotice to deduplicate repeated notice")
			}
			notice := supervisequeue.SetupHeldNotice(i18n.En, "box", "conv-1", "Main", tc.wantCode, "")
			if !strings.Contains(notice.Body, "Main") || notice.RelatedKey != "relay.setup.conv-1."+tc.wantCode {
				t.Fatalf("unexpected SetupHeldNotice: %+v", notice)
			}
			if tc.wantCode == "assistant_auth_required" {
				if !strings.Contains(notice.Title, "sign-in") || strings.Contains(notice.Body, "Antigravity") {
					t.Fatalf("auth setup generic notice must be provider-neutral sign-in copy, got (%q, %q)", notice.Title, notice.Body)
				}
				namedNotice := supervisequeue.SetupHeldNotice(i18n.En, "box", "conv-1", "Main", tc.wantCode, "claude")
				if !strings.Contains(namedNotice.Body, "claude") || strings.Contains(namedNotice.Body, "Antigravity") {
					t.Fatalf("auth setup named notice = %q, want launcher name", namedNotice.Body)
				}
			}
		})
	}
}

// A broad resume (a profile, the machines or a machine's launchers read again; resumeSetupRelays without a conversation)
// releases launcher and runtime setup holds, but leaves a tool-setup refusal its own backoff: clearing it restarted the
// backoff at 30 s and retried at once, so changes arriving every 30 s or faster kept such a conversation from ever
// backing off (#34104). A resume that names the conversation (its model picked again) still releases it.
func TestBroadResumeKeepsToolSetupBackoff(t *testing.T) {
	const base = 30 * time.Second
	now := time.Date(2026, 12, 17, 3, 0, 0, 0, time.UTC)
	var tr supervisequeue.SetupTracker
	tool := supervisequeue.SetupBackoffMaxFor(proto.CodeAgyMCPUnavailable, supervisequeue.SetupBackoffMax)
	for range 3 {
		tr.Record("agy-chat", "box", proto.CodeAgyMCPUnavailable, base, tool, now)
	}
	tr.Record("claude-chat", "box", proto.CodeLauncherMissing, base, supervisequeue.SetupBackoffMax, now)
	every := func(string, string) bool { return true }
	for _, named := range []string{"", "claude-chat"} {
		if convs, _ := tr.ClearMatching(named, every); slices.Contains(convs, "agy-chat") {
			t.Fatalf("ClearMatching(%q) released the tool-setup hold: %v", named, convs)
		}
	}
	if tr.Fails("agy-chat") != 3 || tr.Remaining("agy-chat", now) != 2*time.Minute || tr.Fails("claude-chat") != 0 {
		t.Fatalf("after broad resumes: agy %d failures, %v left; claude %d failures", tr.Fails("agy-chat"),
			tr.Remaining("agy-chat", now), tr.Fails("claude-chat"))
	}
	if convs, machines := tr.ClearMatching("agy-chat", func(conv, _ string) bool { return conv == "agy-chat" }); !slices.Equal(convs, []string{"agy-chat"}) || machines[0] != "box" || tr.Len() != 0 {
		t.Fatalf("a resume naming the conversation = (%v, %v), %d left", convs, machines, tr.Len())
	}
}

func TestUnsentSupervisionModelSetup(t *testing.T) {
	const code = "supervision_model_incompatible"
	err := rpc.NotSent(&rpc.Error{Code: code})
	failure := supervisequeue.ClassifyRelayFailure(err, code, true, "", "", "")
	if !supervisequeue.UsesSetupBackoff(failure, err) || supervisequeue.SetupErrorCode(err) != code || !supervisequeue.SetupNoticeDue(code, 1) {
		t.Fatalf("unsent mismatch did not trigger immediate setup reporting (class %d)", failure)
	}
	if supervisequeue.UsesSetupBackoff(failure, rpc.NotSent(errors.New("supervision model is incompatible with this conversation"))) {
		t.Fatal("uncoded pre-write failure was treated as a configuration error")
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		n := supervisequeue.SetupHeldNotice(lang, "server", "chat", "Research", code, "active-launcher")
		if !strings.Contains(n.Body, "Research") || !strings.Contains(n.Body, "assistant.supervise") || strings.Contains(n.Body, "active-launcher") {
			t.Errorf("%s: expected supervision settings guidance, got %q", lang, n.Body)
		}
	}
}

func TestOrdinaryDeliveryPreservesPersistedSupervisionNotice(t *testing.T) {
	const code = "supervision_model_incompatible"
	var tracker supervisequeue.SetupTracker // The manager restarted with only the durable notices.
	notified := map[string][]string{"chat": {code, proto.CodeLauncherMissing}}
	next, changed := tracker.Delivered(notified, "chat", false)
	if !changed || !slices.Equal(next["chat"], []string{code}) || len(notified["chat"]) != 2 {
		t.Fatalf("ordinary delivery cleared the wrong notices: before=%v after=%v", notified, next)
	}
}

// Minimized by rapid with the old unconditional clear on delivery.
func TestOrdinaryDeliveryKeepsSupervisionBackoff(t *testing.T) {
	checkSupervisionSetup(t, []string{"mismatch", "ordinary"})
}

func TestSupervisionSetupTransitions(t *testing.T) {
	event := rapid.SampledFrom([]string{"mismatch", "ordinary", "supervised", "profile", "reload", "tick"})
	rapid.Check(t, func(t *rapid.T) {
		checkSupervisionSetup(t, rapid.SliceOfN(event, 1, 60).Draw(t, "events"))
	})
}

// A profile refresh or manager reload forgets the timer. Only a successful
// supervision delivery proves the owner can be notified of a new mismatch.
func checkSupervisionSetup(t rapid.TB, events []string) {
	const code = "supervision_model_incompatible"
	now := time.Unix(0, 0)
	var tracker supervisequeue.SetupTracker
	var notices map[string][]string
	var notified bool
	var delay, remaining time.Duration
	for i, event := range events {
		switch event {
		case "mismatch", "supervised":
			now = now.Add(remaining) // The next eligible supervision attempt.
			if event == "supervised" {
				notices, _ = tracker.Delivered(notices, "chat", true)
				notified, delay, remaining = false, 0, 0
				break
			}
			tracker.Record("chat", "server", code, 30*time.Second, time.Hour, now)
			delay = min(time.Hour, max(30*time.Second, 2*delay))
			remaining = delay
			var added bool
			if supervisequeue.SetupNoticeDue(code, tracker.Fails("chat")) {
				notices, added = supervisequeue.MarkSetupNotice(notices, "chat", code)
			}
			if added == notified {
				t.Fatalf("step %d: new notice = %t, previously notified = %t", i, added, notified)
			}
			notified = true
		case "ordinary":
			notices, _ = tracker.Delivered(notices, "chat", false)
		case "profile":
			tracker.ClearMatching("", func(string, string) bool { return true })
			delay, remaining = 0, 0
		case "reload":
			tracker = supervisequeue.SetupTracker{}
			delay, remaining = 0, 0
		case "tick":
			now = now.Add(15 * time.Second)
			remaining = max(0, remaining-15*time.Second)
		}
		ordinary := tracker.RemainingForRelay("chat", now, false)
		supervised := tracker.RemainingForRelay("chat", now, true)
		if ordinary != 0 || supervised != remaining || supervisequeue.SetupNoticeRecorded(notices, "chat", code) != notified {
			t.Fatalf("step %d (%s): ordinary=%v supervised=%v notices=%v, want 0, %v, notified=%t",
				i, event, ordinary, supervised, notices, remaining, notified)
		}
	}
}

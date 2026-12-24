package turnrecovery

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestClassifyInboxTransientMatrix(t *testing.T) {
	cases := []struct {
		name              string
		inboxAgentEnabled bool
		ownerContinued    bool
		hasOpenAttached   bool
		openLooking       bool
		openFailed        bool
		hasPendingHandoff bool
		hasDetachedOrOld  bool
		wantAllow         bool
		wantReason        string
	}{
		{
			name:              "open looking with inbox agent enabled yields to sweepInboxAgents",
			inboxAgentEnabled: true,
			hasOpenAttached:   true,
			openLooking:       true,
			wantAllow:         false,
			wantReason:        "inbox sweep owns retry",
		},
		{
			name:              "open looking with inbox agent enabled still yields even if ownerContinued",
			inboxAgentEnabled: true,
			ownerContinued:    true,
			hasOpenAttached:   true,
			openLooking:       true,
			wantAllow:         false,
			wantReason:        "inbox sweep owns retry",
		},
		{
			name:              "open looking with inbox agent disabled stops background retry",
			inboxAgentEnabled: false,
			hasOpenAttached:   true,
			openLooking:       true,
			wantAllow:         false,
			wantReason:        "inbox agent disabled",
		},
		{
			name:              "open looking with inbox agent disabled allows owner-continued retry",
			inboxAgentEnabled: false,
			ownerContinued:    true,
			hasOpenAttached:   true,
			openLooking:       true,
			wantAllow:         true,
		},
		{
			name:              "open failed item stops background retry",
			inboxAgentEnabled: true,
			hasOpenAttached:   true,
			openFailed:        true,
			wantAllow:         false,
			wantReason:        "inbox handling failed",
		},
		{
			name:              "open failed item allows owner-continued retry",
			inboxAgentEnabled: true,
			ownerContinued:    true,
			hasOpenAttached:   true,
			openFailed:        true,
			wantAllow:         true,
		},
		{
			name:              "open settled item stops background retry",
			inboxAgentEnabled: true,
			hasOpenAttached:   true,
			wantAllow:         false,
			wantReason:        "inbox handling settled",
		},
		{
			name:              "open settled item allows owner-continued retry",
			inboxAgentEnabled: true,
			ownerContinued:    true,
			hasOpenAttached:   true,
			wantAllow:         true,
		},
		{
			name:              "open draft-agent handoff with pending suggestion allowed even when inbox agent disabled",
			inboxAgentEnabled: false,
			hasPendingHandoff: true,
			wantAllow:         true,
		},
		{
			name:              "open draft-agent handoff beats historical closed item",
			inboxAgentEnabled: false,
			hasPendingHandoff: true,
			hasDetachedOrOld:  true,
			wantAllow:         true,
		},
		{
			name:              "closed or detached item stops background retry",
			inboxAgentEnabled: true,
			hasDetachedOrOld:  true,
			wantAllow:         false,
			wantReason:        "inbox item closed or detached",
		},
		{
			name:              "closed or detached item allows owner-continued retry",
			inboxAgentEnabled: true,
			ownerContinued:    true,
			hasDetachedOrOld:  true,
			wantAllow:         true,
		},
		{
			name:              "standalone inbox session with agent enabled allowed",
			inboxAgentEnabled: true,
			wantAllow:         true,
		},
		{
			name:              "standalone inbox session with agent disabled stops background retry",
			inboxAgentEnabled: false,
			wantAllow:         false,
			wantReason:        "inbox agent disabled",
		},
		{
			name:              "standalone inbox session with agent disabled allows owner-continued retry",
			inboxAgentEnabled: false,
			ownerContinued:    true,
			wantAllow:         true,
		},
		{
			name:              "reused session attached to open looking item beats historical closed item",
			inboxAgentEnabled: true,
			hasOpenAttached:   true,
			openLooking:       true,
			hasDetachedOrOld:  true,
			wantAllow:         false,
			wantReason:        "inbox sweep owns retry",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			allow, reason := ClassifyInboxTransient(tc.inboxAgentEnabled, tc.ownerContinued, tc.hasOpenAttached, tc.openLooking, tc.openFailed, tc.hasPendingHandoff, tc.hasDetachedOrOld)
			if allow != tc.wantAllow || reason != tc.wantReason {
				t.Fatalf("ClassifyInboxTransient(...) = (%v, %q), want (%v, %q)", allow, reason, tc.wantAllow, tc.wantReason)
			}
		})
	}
}

func TestOwnerContinuedCarryAndPrior(t *testing.T) {
	transient := proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient}
	done := proto.WorkState{Phase: proto.WorkDone}
	if !PriorOwnerContinued(true, transient, true) {
		t.Fatal("PriorOwnerContinued should be true for prior WaitTransient with prevOwner")
	}
	if PriorOwnerContinued(false, transient, true) || PriorOwnerContinued(true, done, true) || PriorOwnerContinued(true, transient, false) {
		t.Fatal("PriorOwnerContinued should be false without active WaitTransient prior owner")
	}
	if !CarryOwnerContinued(transient, transient, false, true) {
		t.Fatal("CarryOwnerContinued should persist across attempt #2 when liveOwner became false")
	}
	if !CarryOwnerContinued(transient, proto.WorkState{}, true, false) {
		t.Fatal("CarryOwnerContinued should capture liveOwner on initial transient failure")
	}
	if CarryOwnerContinued(done, transient, false, true) {
		t.Fatal("CarryOwnerContinued must clear on non-transient turn")
	}
}

func TestInboxRetryLauncherSessionAndParams(t *testing.T) {
	if got := InboxRetryLauncher("super-relay", map[string]any{"launcher": "  ark-plan  "}); got != "ark-plan" {
		t.Fatalf("InboxRetryLauncher = %q, want ark-plan", got)
	}
	if got := InboxRetryLauncher("super-relay", nil); got != "super-relay" {
		t.Fatalf("InboxRetryLauncher(nil) = %q, want super-relay", got)
	}
	if got := InboxRetryLauncher("super-relay", map[string]any{"launcher": "   "}); got != "super-relay" {
		t.Fatalf("InboxRetryLauncher(blank) = %q, want super-relay", got)
	}

	req := "sonnet-5-5"
	orig := proto.Session{SessionID: "s1", Launcher: "super-relay", Model: "sonnet-5-5", RequestedModel: &req}
	orig.SetQuotaScope("old-scope")
	updated := InboxRetrySession(orig, map[string]any{"launcher": "ark-plan", "model": "claude-opus-4-6"})
	if updated.Launcher != "ark-plan" || updated.Model != "claude-opus-4-6" || updated.QuotaScope() != "" {
		t.Fatalf("InboxRetrySession updated launcher=%q model=%q scope=%q", updated.Launcher, updated.Model, updated.QuotaScope())
	}
	if updated.RequestedModel == nil || *updated.RequestedModel != "claude-opus-4-6" {
		t.Fatalf("InboxRetrySession did not sync RequestedModel: %v", updated.RequestedModel)
	}
	if orig.Launcher != "super-relay" || orig.Model != "sonnet-5-5" || *orig.RequestedModel != "sonnet-5-5" || orig.QuotaScope() != "old-scope" {
		t.Fatalf("InboxRetrySession mutated caller session: %+v req=%q scope=%q", orig, *orig.RequestedModel, orig.QuotaScope())
	}

	launcherOnly := InboxRetryTargetSession(orig, "ark-plan", "")
	if launcherOnly.Launcher != "ark-plan" || launcherOnly.Model != "" || launcherOnly.RequestedModel != nil || launcherOnly.QuotaScope() != "" {
		t.Fatalf("InboxRetryTargetSession launcher-only switch left stale metadata: %+v scope=%q", launcherOnly, launcherOnly.QuotaScope())
	}

	sameLauncher := InboxRetryTargetSession(orig, "super-relay", "claude-opus-4-6")
	if sameLauncher.Launcher != "super-relay" || sameLauncher.Model != "claude-opus-4-6" || sameLauncher.QuotaScope() != "old-scope" {
		t.Fatalf("InboxRetryTargetSession same-launcher model switch lost scope: %+v scope=%q", sameLauncher, sameLauncher.QuotaScope())
	}

	dst := map[string]any{
		"session_id":     "s1",
		"text":           "Continue",
		"client_msg_id":  "id-1",
		"message_source": "auto",
	}
	ApplyInboxRetryParams(dst, map[string]any{
		"session_id":        "evil",
		"text":              "evil",
		"client_msg_id":     "evil",
		"message_source":    "evil",
		"launcher":          "ark-plan",
		"model":             "claude-opus-4-6",
		"effort":            "high",
		"model_fingerprint": "fp-1",
	})
	if dst["session_id"] != "s1" || dst["text"] != "Continue" || dst["client_msg_id"] != "id-1" || dst["message_source"] != "auto" {
		t.Fatalf("ApplyInboxRetryParams overwrote identity keys: %v", dst)
	}
	if dst["launcher"] != "ark-plan" || dst["model"] != "claude-opus-4-6" || dst["effort"] != "high" || dst["model_fingerprint"] != "fp-1" {
		t.Fatalf("ApplyInboxRetryParams missed model params: %v", dst)
	}
}

func TestSwitchedInboxRetryDelayAndCandidatePick(t *testing.T) {
	delay := SwitchedInboxRetryDelay(0, 1, true, false, 30*time.Second)
	if delay <= 0 || delay > 10*time.Second {
		t.Fatalf("SwitchedInboxRetryDelay = %s, want bounded positive delay", delay)
	}
	if !InboxLauncherIncompatibleInPlace("", "claude", "super-relay", "", "codex", "codex", "", false) {
		t.Fatal("cross-engine launcher should be incompatible")
	}
	if !InboxLauncherIncompatibleInPlace("", "claude", "super-relay", "", "claude", "ark-plan", "", true) {
		t.Fatal("private profile boundary should be incompatible")
	}
	if InboxLauncherIncompatibleInPlace("", "claude", "super-relay", "", "claude", "ark-plan", "", false) {
		t.Fatal("same-engine non-private switch should be compatible")
	}
	ln, mod := PickInboxTargetCandidate(
		[][2]string{{"super-relay", "sonnet-5-5"}, {"codex", "gpt-5.3-codex"}, {"ark-plan", "claude-opus-4-6"}},
		func(l, _ string) bool { return l == "super-relay" },
		func(l string) bool { return l == "codex" },
	)
	if ln != "ark-plan" || mod != "claude-opus-4-6" {
		t.Fatalf("PickInboxTargetCandidate = (%q, %q), want (ark-plan, claude-opus-4-6)", ln, mod)
	}
	ln, mod = PickInboxTargetCandidate(
		[][2]string{{"super-relay", "sonnet-5-5"}, {"ark-plan", "claude-opus-4-6"}},
		func(_, _ string) bool { return true },
		nil,
	)
	if ln != "super-relay" || mod != "sonnet-5-5" {
		t.Fatalf("PickInboxTargetCandidate all-unusable fallback = (%q, %q), want primary", ln, mod)
	}
}

func TestStopTransientDecisionUsesTargetLauncherHealthAndLazyLang(t *testing.T) {
	c := proto.Session{SessionID: "s1", Assistant: true, Launcher: "ark-plan", TurnError: "API Error: 503 Service Unavailable"}
	w := proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitTransient, Wait: c.TurnError}
	langCalls := 0
	langFn := func() i18n.Lang {
		langCalls++
		return i18n.En
	}
	_, _, stopped, _, _, reason := StopTransientDecision(
		langFn, c, &w, 0, 4, 2, 0, "super-relay",
		false, false, true, false, false, false, true, false, false, "", 2,
		func() (string, bool) { return "", false },
	)
	if stopped || reason != "" || langCalls != 0 {
		t.Fatalf("healthy target launcher stopped=%v reason=%q langCalls=%d, want not stopped and 0 lang calls", stopped, reason, langCalls)
	}
	_, _, stopped, _, _, reason = StopTransientDecision(
		langFn, c, &w, 0, 4, 2, 0, "ark-plan",
		false, false, true, false, false, false, true, false, false, "", 2,
		func() (string, bool) { return "launcher ark-plan unusable (upstream)", true },
	)
	if !stopped || reason != "launcher ark-plan unusable (upstream)" || langCalls != 1 {
		t.Fatalf("unusable target launcher stopped=%v reason=%q langCalls=%d, want stopped and 1 lang call", stopped, reason, langCalls)
	}
}

func TestActOnLimitAndUnsupportedUserWait(t *testing.T) {
	now := time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)
	reset := now.Add(time.Hour)
	w := proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitExternal, ResetsAt: reset}
	wakeAt, card := ActOnLimit(proto.Session{TurnError: "limit"}, &w, 0, true, 3, reset.Add(time.Minute), i18n.En, "Retry", "Skip")
	if card || wakeAt == nil || !wakeAt.Equal(reset.Add(time.Minute)) || w.Max != 3 {
		t.Fatalf("ActOnLimit schedule = (%v, %v, %+v)", wakeAt, card, w)
	}
	wakeAt, card = ActOnLimit(proto.Session{TurnError: "limit"}, &w, 3, true, 3, reset.Add(time.Minute), i18n.En, "Retry", "Skip")
	if !card || wakeAt != nil || w.On != proto.WaitUser {
		t.Fatalf("ActOnLimit escalate = (%v, %v, %+v)", wakeAt, card, w)
	}

	mw := proto.WorkState{Phase: proto.WorkBlocked, On: proto.WaitUser, By: "model"}
	if !UnsupportedUserWait(&mw, "model") {
		t.Fatal("UnsupportedUserWait = false, want true")
	}
	called := false
	ClearUnsupportedUserWait(&mw, "model", func(ws *proto.WorkState) { called = true; ws.Phase = "" })
	if !called || mw.Phase != "" {
		t.Fatalf("ClearUnsupportedUserWait did not clear: called=%v ws=%+v", called, mw)
	}
}

package convpins

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/wireids"
	"pgregory.net/rapid"
)

func TestValidateSupervisorTarget(t *testing.T) {
	errUnavail := errors.New("directions unavailable")

	if err := ValidateSupervisorTarget("space-lead", true, false, false, false, false, false, errUnavail); err != nil {
		t.Fatalf("space supervisor rejected: %v", err)
	}
	if err := ValidateSupervisorTarget("lead-1", false, true, true, true, false, false, errUnavail); err != nil {
		t.Fatalf("conversation-backed direction lead rejected: %v", err)
	}
	if err := ValidateSupervisorTarget("lead-1", false, true, false, false, false, false, errUnavail); !errors.Is(err, errUnavail) {
		t.Fatalf("unloaded direction lead = %v, want %v", err, errUnavail)
	}
	if err := ValidateSupervisorTarget("outside-1", false, true, true, true, true, false, errUnavail); err == nil {
		t.Fatal("outside reporting leader must be rejected")
	}
	if err := ValidateSupervisorTarget("outside-2", false, false, true, true, true, true, errUnavail); err == nil {
		t.Fatal("outside reporting direction must be rejected even if side flag were true")
	}
	if err := ValidateSupervisorTarget("side-1", false, false, false, true, false, true, errUnavail); err != nil {
		t.Fatalf("eligible non-main assistant conversation rejected: %v", err)
	}
	if err := ValidateSupervisorTarget("gone-1", false, false, false, true, false, false, errUnavail); err == nil || !strings.Contains(err.Error(), "not an active supervisor") {
		t.Fatalf("ineligible conversation = %v, want clear refusal", err)
	}
}

func TestTransferAndProgressPredicates(t *testing.T) {
	if !CanTransferTasks(true, false, false) || !CanTransferTasks(false, true, false) || !CanTransferTasks(false, false, true) {
		t.Fatal("main, leader, and eligible ordinary conversation must be allowed to call agent_transfer")
	}
	if CanTransferTasks(false, false, false) {
		t.Fatal("ineligible caller must be refused agent_transfer")
	}
	if got := TransferRefusalWho(true, false, false); !strings.Contains(got, "only the main conversation or the owner") {
		t.Fatalf("main refusal clause = %q", got)
	}
	if got := TransferRefusalWho(false, false, true); !strings.Contains(got, "only that supervisor, the main conversation, or the owner") {
		t.Fatalf("eligible side refusal clause = %q", got)
	}
	ctx := context.Background()
	never := func(context.Context, string) bool { return false }
	always := func(context.Context, string) bool { return true }
	if CanReportProgress(ctx, "", always, always) {
		t.Fatal("empty caller cannot report progress")
	}
	if !CanReportProgress(ctx, "lead-1", always, never) || !CanReportProgress(ctx, "side-1", never, always) {
		t.Fatal("leader and eligible non-main conversation must be allowed to report progress")
	}
	if CanReportProgress(ctx, "main", never, never) {
		t.Fatal("main or ineligible caller must not report progress")
	}
}

func TestConversationDirectionCreationAndNotesRules(t *testing.T) {
	if CanCreateConversationDirection("", false, true, true) {
		t.Fatal("blank id must not create direction")
	}
	if !CanCreateConversationDirection("side-1", false, false, true) {
		t.Fatal("eligible ordinary conversation must lazily materialize direction on app route")
	}
	if CanCreateConversationDirection("side-1", true, false, true) {
		t.Fatal("requireCurrent mode must still require active leader")
	}
	if CanCreateConversationDirection("gone-1", false, false, false) {
		t.Fatal("unknown/archived conversation must not materialize direction")
	}

	if !ShouldApplyConversationNotes(true, true, false, false, false, true) {
		t.Fatal("active leader with notes must apply notes")
	}
	if !ShouldApplyConversationNotes(false, true, true, false, false, true) {
		t.Fatal("ordinary conversation with conversation-only notes record must apply notes")
	}
	if ShouldApplyConversationNotes(false, true, false, false, false, true) {
		t.Fatal("legacy former leader removed from Leaders must not apply notes")
	}
	if ShouldApplyConversationNotes(false, true, true, true, false, true) || ShouldApplyConversationNotes(true, true, false, false, true, true) {
		t.Fatal("ended or outside direction must not apply notes")
	}
}

func TestDeleteProtectionKeyAndHasPin(t *testing.T) {
	pins := []assistantwire.ConversationPin{{ConversationID: wireids.ConversationID("pin-1"), MachineID: wireids.MachineID("mac")}}
	if !HasPin(pins, "pin-1") || HasPin(pins, "other") || HasPin(pins, "") {
		t.Fatal("HasPin mismatch")
	}
	if got := DeleteProtectionKey(true, true, true); got != "assistant-conversation_delete.protected" {
		t.Fatalf("main/bg key = %q", got)
	}
	if got := DeleteProtectionKey(false, true, true); got != "assistant-conversation_delete.pinned_protected" {
		t.Fatalf("pinned leader key = %q", got)
	}
	if got := DeleteProtectionKey(false, true, false); got != "assistant-conversation_delete.lead_protected" {
		t.Fatalf("unpinned leader key = %q", got)
	}
	if got := DeleteProtectionKey(false, false, true); got != "assistant-conversation_delete.pinned_protected" {
		t.Fatalf("pinned key = %q", got)
	}
	if got := DeleteProtectionKey(false, false, false); got != "" {
		t.Fatalf("unpinned ordinary key = %q, want empty", got)
	}
	if got := DeleteProtectionKeyFor(true, true, true, true); got != "assistant-conversation_delete.protected" {
		t.Fatalf("endDirection must not bypass main/bg protection: %q", got)
	}
	if got := DeleteProtectionKeyFor(false, true, true, true); got != "" {
		t.Fatalf("endDirection should allow active pinned leader: %q", got)
	}
	if got := DeleteProtectionKeyFor(false, false, true, true); got != "assistant-conversation_delete.pinned_protected" {
		t.Fatalf("endDirection must not bypass ordinary pin protection: %q", got)
	}
	if got := DeleteProtectionKeyFor(false, true, false, false); got != "assistant-conversation_delete.lead_protected" {
		t.Fatalf("default delete must still protect leader: %q", got)
	}
	if got := DeleteProtectionKeyWithGroup(false, true, false, true); got != "assistant-conversation_delete.grouped_protected" {
		t.Fatalf("grouped leader key = %q", got)
	}
	if got := DeleteProtectionKeyForWithGroup(false, true, false, true, true); got != "" {
		t.Fatalf("endDirection should allow active grouped leader: %q", got)
	}
	if got := DeleteProtectionKeyForWithGroup(false, false, false, true, true); got != "assistant-conversation_delete.grouped_protected" {
		t.Fatalf("endDirection must not bypass non-leader grouped protection: %q", got)
	}
}

func TestDeleteEndDirectionAndTasksPlan(t *testing.T) {
	leaders := []string{"lead-1", "lead-2"}
	pins := []assistantwire.ConversationPin{{ConversationID: wireids.ConversationID("lead-1"), MachineID: wireids.MachineID("mac")}}
	errOut := errors.New("outside")

	if ended, changed, err := DeleteEndDirection(&leaders, &pins, "lead-1", true, errOut); !errors.Is(err, errOut) || ended || changed {
		t.Fatalf("outside direction: ended=%v changed=%v err=%v", ended, changed, err)
	}
	if len(leaders) != 2 || len(pins) != 1 {
		t.Fatalf("outside refusal mutated state: leaders=%v pins=%v", leaders, pins)
	}

	if ended, changed, err := DeleteEndDirection(&leaders, &pins, "lead-1", false, errOut); err != nil || !ended || !changed {
		t.Fatalf("active direction: ended=%v changed=%v err=%v", ended, changed, err)
	}
	if len(leaders) != 1 || leaders[0] != "lead-2" || len(pins) != 0 {
		t.Fatalf("after end: leaders=%v pins=%v", leaders, pins)
	}

	if ended, changed, err := DeleteEndDirection(&leaders, &pins, "lead-1", false, errOut); err != nil || ended || changed {
		t.Fatalf("idempotent end: ended=%v changed=%v err=%v", ended, changed, err)
	}

	visit := func(rows [][2]string) func(func(string, string) bool) {
		return func(yield func(string, string) bool) {
			for _, r := range rows {
				if !yield(r[0], r[1]) {
					return
				}
			}
		}
	}
	if blocked, handBack := DeleteEndTasksPlan("lead-1", "main-1", true, true, visit([][2]string{{"other", "lead-1"}})); blocked || !handBack {
		t.Fatalf("supervised-only task with ready main: blocked=%v handBack=%v", blocked, handBack)
	}
	if blocked, _ := DeleteEndTasksPlan("lead-1", "main-1", true, true, visit([][2]string{{"lead-1", "lead-1"}})); !blocked {
		t.Fatal("task originated by direction must block before ending")
	}
	if blocked, _ := DeleteEndTasksPlan("lead-1", "", true, false, visit([][2]string{{"other", "lead-1"}})); !blocked {
		t.Fatal("supervised task without main must block before ending")
	}
	if blocked, _ := DeleteEndTasksPlan("lead-1", "main-1", false, true, visit([][2]string{{"other", "lead-1"}})); !blocked {
		t.Fatal("non-ending delete must still block supervised task")
	}
	if got := DeleteReply(false); got["direction_ended"] != nil || got["ok"] != true || got["deleted"] != true {
		t.Fatalf("DeleteReply(false) = %+v", got)
	}
	if got := DeleteReply(true); got["direction_ended"] != true || got["ok"] != true || got["deleted"] != true {
		t.Fatalf("DeleteReply(true) = %+v", got)
	}

	// PrepareDeleteDirection allows hand-back retry only for ended non-outside conversation directions.
	errUnavail := errors.New("unavailable")
	if ending, canHandBack, err := PrepareDeleteDirection(true, false, true, false, true, i18n.En, errUnavail); err != nil || ending || !canHandBack {
		t.Fatalf("ended direction retry = (%v,%v,%v), want (false,true,nil)", ending, canHandBack, err)
	}
	if ending, canHandBack, err := PrepareDeleteDirection(true, false, true, false, false, i18n.En, errUnavail); err != nil || ending || canHandBack {
		t.Fatalf("ordinary conversation = (%v,%v,%v), want (false,false,nil)", ending, canHandBack, err)
	}
	if ending, canHandBack, err := PrepareDeleteDirection(true, false, true, true, true, i18n.En, errUnavail); err != nil || ending || canHandBack {
		t.Fatalf("ended outside direction = (%v,%v,%v), want (false,false,nil)", ending, canHandBack, err)
	}
	if ending, canHandBack, err := PrepareDeleteDirection(false, false, true, false, true, i18n.En, errUnavail); err != nil || ending || canHandBack {
		t.Fatalf("endDirection=false on ended direction = (%v,%v,%v), want (false,false,nil)", ending, canHandBack, err)
	}
}

func TestRapidDeleteEndTasksPlan(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		id := rapid.SampledFrom([]string{"lead-1", "conv-a", "main-1"}).Draw(t, "id")
		main := rapid.SampledFrom([]string{"", "main-1", "lead-1", "other-main"}).Draw(t, "main")
		endingDirection := rapid.Bool().Draw(t, "endingDirection")
		mainReady := rapid.Bool().Draw(t, "mainReady")
		candidates := []string{"", id, main, "other-1", "other-2"}
		count := rapid.IntRange(0, 12).Draw(t, "count")
		type taskRow struct {
			origin     string
			supervisor string
		}
		rows := make([]taskRow, count)
		for i := range count {
			rows[i] = taskRow{
				origin:     rapid.SampledFrom(candidates).Draw(t, "origin"),
				supervisor: rapid.SampledFrom(candidates).Draw(t, "supervisor"),
			}
		}

		blocked, needsHandBack := DeleteEndTasksPlan(id, main, endingDirection, mainReady, func(yield func(origin, supervisor string) bool) {
			for _, r := range rows {
				if !yield(r.origin, r.supervisor) {
					return
				}
			}
		})

		canHandBack := endingDirection && main != "" && main != id && mainReady
		wantBlocked := false
		hasSupervised := false
		for _, r := range rows {
			if r.origin == id {
				wantBlocked = true
			}
			if r.supervisor == id {
				hasSupervised = true
				if !canHandBack {
					wantBlocked = true
				}
			}
		}

		if blocked != wantBlocked {
			t.Fatalf("blocked=%v want %v (id=%q main=%q ending=%v mainReady=%v rows=%+v)",
				blocked, wantBlocked, id, main, endingDirection, mainReady, rows)
		}
		if !blocked {
			wantHandBack := hasSupervised && canHandBack
			if needsHandBack != wantHandBack {
				t.Fatalf("needsHandBack=%v want %v (id=%q main=%q ending=%v mainReady=%v rows=%+v)",
					needsHandBack, wantHandBack, id, main, endingDirection, mainReady, rows)
			}
		}
	})
}

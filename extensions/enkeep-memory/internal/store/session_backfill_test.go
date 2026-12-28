package store

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestBackfillSeenSessionsDryRunApplyCorrectionAndIdempotence(t *testing.T) {
	st := &State{
		Version: Version,
		SeenSessions: map[string]*SeenSession{
			// 1. Previously valid but mislabeled direct_human with ByPersona=true -> must correct to dispatched_task.
			"host-a/ses-mislabeled": {
				Title:        "Synthetic worker session",
				ByPersona:    true,
				SessionClass: entry.SessionDirectHuman,
			},
			// 2. Previously valid direct_human with strong relay first message -> must correct to dispatched_task.
			"host-a/ses-relay-strong": {
				Title:        "Synthetic task run",
				SessionClass: entry.SessionDirectHuman,
			},
			// 3. Previously dispatched_task/ByPersona revoked by authoritative platform origin -> direct_human.
			"host-a/ses-false-disp": {
				Title:              "Human debugging",
				ByPersona:          true,
				SessionClass:       entry.SessionDispatchedTask,
				SessionClassReason: "by_persona",
			},
			// 4. Legacy enkeep.ses_* mislabeled direct_human with no reason -> cleared when revoke enabled.
			"host-a/enkeep.ses_0007": {
				Title:        "Legacy session",
				SessionClass: entry.SessionDirectHuman,
			},
		},
		Entries: map[string]*entry.Entry{
			"e-1": {
				ID:     "e-1",
				Facet:  entry.Interaction,
				Grain:  entry.Action,
				Status: entry.Stable,
				Evidence: []entry.Evidence{
					{
						Source:       entry.SrcAgent,
						Ref:          "agents/host-a/ses-mislabeled",
						Day:          "2026-12-10",
						Who:          entry.WhoSelf,
						Role:         "user",
						Authority:    entry.AuthDirectSelfStatement,
						SessionClass: entry.SessionDirectHuman,
						Quote:        "Sensitive synthetic quote that must never be mutated or printed",
					},
					{
						Source:       entry.SrcAgent,
						Ref:          "agents/host-a/ses-false-disp",
						Day:          "2026-12-11",
						Who:          entry.WhoSelf,
						Role:         "user",
						Authority:    entry.AuthDirectSelfStatement,
						SessionClass: entry.SessionDirectHuman,
						Quote:        "Keep deploy steps atomic",
					},
					{
						Source: entry.SrcAgent,
						Ref:    "agents/host-a/enkeep.ses_0007",
						Day:    "2026-12-12",
						Who:    entry.WhoSelf,
						Role:   "user",
						Quote:  "Legacy unknown quote",
					},
				},
			},
		},
	}

	evBefore, err := json.Marshal(st.Entries)
	if err != nil {
		t.Fatal(err)
	}

	obs := map[string]SessionBackfillObservation{
		"host-a/ses-relay-strong": {
			FirstMsgOrigin: "user",
			FirstMsgText:   "<persona-context kind=\"task\">brief</persona-context>\nRun synthetic verification",
			Cwd:            "/workspace/_worktrees/task-todo_0099",
		},
		"host-a/ses-false-disp": {
			HasAuthoritativeOrigin: true,
			StartedByPersona:       false,
			FirstMsgOrigin:         "user",
			SuggestedClass:         entry.SessionDirectHuman,
		},
	}

	// 1. Dry-run must leave SeenSessions, SessionBackfillVersion, and Entries untouched.
	dryRep := BackfillSeenSessions(st, SessionBackfillOptions{
		DryRun:       true,
		Observations: obs,
	})
	if dryRep.Updated != 4 || dryRep.CorrectedFromValid != 4 {
		t.Fatalf("dry-run report = %+v, want Updated=4 CorrectedFromValid=4", dryRep)
	}
	if st.SessionBackfillVersion != 0 || st.SeenSessions["host-a/ses-mislabeled"].SessionClass != entry.SessionDirectHuman {
		t.Fatalf("dry-run mutated state: version=%d class=%q", st.SessionBackfillVersion, st.SeenSessions["host-a/ses-mislabeled"].SessionClass)
	}
	if dryRep.OwnerQuotesDefault.Direct != 1 || dryRep.OwnerQuotesDefault.NotOwner != 1 || dryRep.OwnerQuotesDefault.Automated != 1 {
		t.Fatalf("unexpected dry-run owner-quote buckets (default): %+v", dryRep.OwnerQuotesDefault)
	}
	if dryRep.OwnerQuotesStrict.Direct != 1 || dryRep.OwnerQuotesStrict.NotOwner != 1 || dryRep.OwnerQuotesStrict.Automated != 1 {
		t.Fatalf("unexpected dry-run owner-quote buckets (strict): %+v", dryRep.OwnerQuotesStrict)
	}

	// 2. Apply updates SeenSessions only, never mutates Entries/Evidence or State.Version.
	applyRep := BackfillSeenSessions(st, SessionBackfillOptions{
		DryRun:       false,
		Observations: obs,
	})
	if applyRep.Updated != 4 || applyRep.CorrectedFromValid != 4 {
		t.Fatalf("apply report = %+v", applyRep)
	}
	if st.Version != Version || st.SessionBackfillVersion != CurrentSessionBackfillVersion {
		t.Fatalf("unexpected versions: State.Version=%d BackfillVersion=%d", st.Version, st.SessionBackfillVersion)
	}
	if got := st.SeenSessions["host-a/ses-mislabeled"].SessionClass; got != entry.SessionDispatchedTask {
		t.Fatalf("ses-mislabeled = %q, want dispatched_task", got)
	}
	if got := st.SeenSessions["host-a/ses-relay-strong"].SessionClass; got != entry.SessionDispatchedTask {
		t.Fatalf("ses-relay-strong = %q, want dispatched_task", got)
	}
	if got := st.SeenSessions["host-a/ses-false-disp"]; got.ByPersona || got.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("ses-false-disp not corrected: %+v", got)
	}
	if got := st.SeenSessions["host-a/enkeep.ses_0007"].SessionClass; got != "" {
		t.Fatalf("enkeep.ses_0007 = %q, want empty", got)
	}

	evAfter, err := json.Marshal(st.Entries)
	if err != nil {
		t.Fatal(err)
	}
	if string(evBefore) != string(evAfter) {
		t.Fatalf("BackfillSeenSessions mutated Entries/Evidence:\nbefore=%s\nafter=%s", evBefore, evAfter)
	}

	// 3. Re-running with the same inputs is strictly idempotent.
	rerunRep := BackfillSeenSessions(st, SessionBackfillOptions{
		DryRun:       false,
		Observations: obs,
	})
	if rerunRep.Updated != 0 || len(rerunRep.Audits) != 0 {
		t.Fatalf("second run was not idempotent: %+v", rerunRep)
	}
}

func TestBackfillSeenSessionsCorrectionClearsStaleMarkersAndSurvivesResync(t *testing.T) {
	st := &State{
		Version: Version,
		SeenSessions: map[string]*SeenSession{
			"host-a/ses-exit1": {
				ByPersona:          true,
				SessionClass:       entry.SessionDispatchedTask,
				SessionClassReason: "first_msg_relay_strong",
				FirstMsgOrigin:     "notice",
				FirstMsgRelay:      "persona_strong",
			},
			"host-a/ses-exit2": {
				ByPersona:          true,
				SessionClass:       entry.SessionDispatchedTask,
				SessionClassReason: "first_msg_relay_strong",
				FirstMsgOrigin:     "notice",
				FirstMsgRelay:      "persona_strong",
			},
		},
	}

	// Pass 1: Apply exit 1 (explicit override) and exit 2 (authoritative started_by_persona=false + clean first text).
	rep1 := BackfillSeenSessions(st, SessionBackfillOptions{
		DryRun: false,
		Observations: map[string]SessionBackfillObservation{
			"host-a/ses-exit1": {
				ExplicitOverride:  true,
				ExplicitClass:     entry.SessionDirectHuman,
				ExplicitByPersona: false,
				ExplicitReason:    "operator_verified",
			},
			"host-a/ses-exit2": {
				HasAuthoritativeOrigin: true,
				StartedByPersona:       false,
				FirstMsgOrigin:         "user",
				FirstMsgText:           "Please review this change carefully",
				SuggestedClass:         entry.SessionDirectHuman,
			},
		},
	})
	if rep1.Updated != 2 {
		t.Fatalf("pass 1 Updated = %d, want 2: %+v", rep1.Updated, rep1)
	}
	for _, id := range []string{"host-a/ses-exit1", "host-a/ses-exit2"} {
		ss := st.SeenSessions[id]
		if ss.ByPersona || ss.SessionClass != entry.SessionDirectHuman {
			t.Fatalf("%s not corrected to human: %+v", id, ss)
		}
		if ss.FirstMsgOrigin == "notice" || ss.FirstMsgRelay != "" {
			t.Fatalf("%s retained stale automated markers: %+v", id, ss)
		}
		ev := entry.Evidence{
			Source:       entry.SrcAgent,
			Ref:          "agents/" + id,
			Day:          "2026-12-12",
			Who:          entry.WhoSelf,
			Role:         "user",
			Authority:    entry.AuthDirectSelfStatement,
			SessionClass: entry.SessionDirectHuman,
			Quote:        "Keep deploys reversible",
		}
		if got := entry.ClassifyOwnerQuote(ev, st.QuoteHint(ev.Ref), entry.ProfileDefault); got != entry.OwnerQuoteDirect {
			t.Fatalf("ClassifyOwnerQuote(%s) = %q, want %q", id, got, entry.OwnerQuoteDirect)
		}
	}

	// Pass 2: Subsequent non-override backfill carrying conflicting strong automated signals
	// must NOT revert protected corrected sessions.
	rep2 := BackfillSeenSessions(st, SessionBackfillOptions{
		DryRun: false,
		Observations: map[string]SessionBackfillObservation{
			"host-a/ses-exit1": {
				HasAuthoritativeOrigin: true,
				StartedByPersona:       true,
				FirstMsgOrigin:         "notice",
				FirstMsgRelay:          "persona_strong",
			},
			"host-a/ses-exit2": {
				HasAuthoritativeOrigin: true,
				StartedByPersona:       true,
				FirstMsgOrigin:         "notice",
				FirstMsgRelay:          "persona_strong",
			},
		},
	})
	if rep2.Updated != 0 || len(rep2.Audits) != 0 {
		t.Fatalf("subsequent non-override pass reverted protected sessions: %+v", rep2)
	}
	for _, id := range []string{"host-a/ses-exit1", "host-a/ses-exit2"} {
		ss := st.SeenSessions[id]
		if ss.ByPersona || ss.SessionClass != entry.SessionDirectHuman {
			t.Fatalf("%s was reverted by pass 2: %+v", id, ss)
		}
	}
}

func TestBackfillSeenSessionsExplicitAutomatedOverrideProtectedFromExit2(t *testing.T) {
	st := &State{
		SeenSessions: map[string]*SeenSession{
			"host-a/ses-exp-auto": {
				ByPersona:          true,
				SessionClass:       entry.SessionDispatchedTask,
				SessionClassReason: "explicit_override:operator_marked_automated",
			},
		},
	}

	rep := BackfillSeenSessions(st, SessionBackfillOptions{
		DryRun: false,
		Observations: map[string]SessionBackfillObservation{
			"host-a/ses-exp-auto": {
				HasAuthoritativeOrigin: true,
				StartedByPersona:       false,
				FirstMsgOrigin:         "user",
				FirstMsgText:           "Please check the greenhouse inventory table",
				SuggestedClass:         entry.SessionDirectHuman,
			},
		},
	})
	ss := st.SeenSessions["host-a/ses-exp-auto"]
	if !ss.ByPersona || ss.SessionClass != entry.SessionDispatchedTask || ss.SessionClassReason != "explicit_override:operator_marked_automated" {
		t.Fatalf("explicit automated override was reverted by backfill exit 2: %+v (rep=%+v)", ss, rep)
	}
	if len(rep.Audits) != 0 {
		t.Fatalf("expected zero audits when explicit automated override is protected, got %+v", rep.Audits)
	}
}

// Required test #3: old unstructured meta_dev tag does not block personal flow space restoration,
// while structural automated signals (worktree, dispatch title, scheduled title, ByPersona) still block.
func TestBackfillPersonalFlowUnstructuredVsStructural(t *testing.T) {
	st := &State{
		SeenSessions: map[string]*SeenSession{
			"host-a/enkeep.ses_flow_clean": {
				Title:        "Reading notes discussion",
				Cwd:          "/home/demo/spaces/personal-notes",
				SessionClass: entry.SessionMetaDev, // legacy unstructured tag
			},
			"host-a/enkeep.ses_flow_wt": {
				Title:        "Reading notes discussion",
				Cwd:          "/home/demo/spaces/personal-notes/.claude/worktrees/w1",
				SessionClass: entry.SessionMetaDev,
			},
			"host-a/enkeep.ses_flow_task": {
				Title:        "[task] Automated check",
				Cwd:          "/home/demo/spaces/personal-notes",
				SessionClass: entry.SessionMetaDev,
			},
			"host-a/enkeep.ses_flow_cron": {
				Title:        "Cron nightly check",
				Cwd:          "/home/demo/spaces/personal-notes",
				SessionClass: entry.SessionMetaDev,
			},
			"host-a/enkeep.ses_flow_persisted_disp": {
				Title:        "Reading notes discussion",
				Cwd:          "/home/demo/spaces/personal-notes",
				SessionClass: entry.SessionDispatchedTask,
			},
			"host-a/enkeep.ses_flow_meta_reason": {
				Title:              "Reading notes discussion",
				Cwd:                "/home/demo/spaces/personal-notes",
				SessionClass:       entry.SessionMetaDev,
				SessionClassReason: "meta_dev",
			},
			"host-a/enkeep.ses_flow_wt_meta_reason": {
				Title:              "Reading notes discussion",
				Cwd:                "/home/demo/spaces/personal-notes",
				SessionClass:       entry.SessionMetaDev,
				SessionClassReason: "worktree_meta_dev",
			},
		},
	}

	rules, reason := entry.ParseSessionProvenanceRules([]byte(`{"version":1,"personal_flow_path_patterns":["/spaces/personal-"]}`))
	if reason != "" {
		t.Fatalf("ParseSessionProvenanceRules: %s", reason)
	}
	rep := BackfillSeenSessions(st, SessionBackfillOptions{DryRun: false, Rules: rules})
	if rep.Updated != 4 {
		t.Fatalf("Updated = %d, want 4: %+v", rep.Updated, rep)
	}
	if ss := st.SeenSessions["host-a/enkeep.ses_flow_clean"]; ss.SessionClass != entry.SessionDirectHuman || ss.SessionClassReason != "legacy_personal_flow_space" {
		t.Fatalf("clean personal flow session not restored: %+v", ss)
	}
	if ss := st.SeenSessions["host-a/enkeep.ses_flow_wt"]; ss.SessionClass != entry.SessionDispatchedTask || ss.SessionClassReason != "worktree_ops_path" {
		t.Fatalf("worktree personal flow session not blocked: %+v", ss)
	}
	if ss := st.SeenSessions["host-a/enkeep.ses_flow_task"]; ss.SessionClass != entry.SessionDispatchedTask || ss.SessionClassReason != "dispatch_title" {
		t.Fatalf("dispatch-title personal flow session not blocked: %+v", ss)
	}
	if ss := st.SeenSessions["host-a/enkeep.ses_flow_cron"]; ss.SessionClass != entry.SessionScheduled || ss.SessionClassReason != "scheduled_title" {
		t.Fatalf("scheduled-title personal flow session not blocked: %+v", ss)
	}
	if ss := st.SeenSessions["host-a/enkeep.ses_flow_persisted_disp"]; ss.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("persisted dispatched_task downgraded by personal flow rule: %+v", ss)
	}
	if ss := st.SeenSessions["host-a/enkeep.ses_flow_meta_reason"]; ss.SessionClass != entry.SessionMetaDev || ss.SessionClassReason != "meta_dev" {
		t.Fatalf("structured meta_dev (reason=meta_dev) downgraded by personal flow rule: %+v", ss)
	}
	if ss := st.SeenSessions["host-a/enkeep.ses_flow_wt_meta_reason"]; ss.SessionClass != entry.SessionMetaDev || ss.SessionClassReason != "worktree_meta_dev" {
		t.Fatalf("structured meta_dev (reason=worktree_meta_dev) downgraded by personal flow rule: %+v", ss)
	}
}

// Required tests #5 & #7: rollback skips sessions modified online since backfill (and lists them),
// while unmodified sessions restore cleanly and repeated rollback is strictly idempotent.
func TestRollbackSkipsConflictAndIsIdempotent(t *testing.T) {
	st := &State{
		Version: Version,
		SeenSessions: map[string]*SeenSession{
			"host-a/ses-ok": {
				Title:        "Unverified legacy chat",
				Cwd:          "/custom/unknown",
				SessionClass: entry.SessionDirectHuman,
			},
			"host-a/ses-conflict": {
				Title:        "Unverified legacy chat 2",
				Cwd:          "/custom/unknown",
				SessionClass: entry.SessionDirectHuman,
			},
		},
	}
	bf := BackfillSeenSessions(st, SessionBackfillOptions{DryRun: false})
	if bf.Journal == nil || len(bf.Journal.Entries) != 2 {
		t.Fatalf("expected 2 journal entries, got %+v", bf.Journal)
	}

	// Simulate an online modification to ses-conflict after backfill, AND advance Last on ses-ok (M3: must NOT conflict).
	st.SeenSessions["host-a/ses-ok"].Last = "2026-12-28"
	st.SeenSessions["host-a/ses-conflict"].SessionClass = entry.SessionDirectHuman
	st.SeenSessions["host-a/ses-conflict"].SessionClassReason = "explicit_override:verified"

	// M3: tampered SHA-256 or wrong version must be rejected.
	badSHA := *bf.Journal
	badSHA.SHA256 = "0000000000000000000000000000000000000000000000000000000000000000"
	if _, err := RollbackSeenSessions(st, badSHA, false); err == nil {
		t.Fatal("M3: expected tampered SHA-256 journal to be rejected")
	}
	badVer := *bf.Journal
	badVer.Version = 99
	if _, err := RollbackSeenSessions(st, badVer, false); err == nil {
		t.Fatal("M3: expected wrong version journal to be rejected")
	}

	rb1, err := RollbackSeenSessions(st, *bf.Journal, false)
	if err != nil {
		t.Fatalf("rollback #1 err: %v", err)
	}
	if rb1.Restored != 1 || rb1.SkippedConflict != 1 || rb1.AlreadyRolledBack != 0 {
		t.Fatalf("rollback #1 report = %+v, want Restored=1 SkippedConflict=1", rb1)
	}
	if len(rb1.ConflictSessionIDs) != 1 || rb1.ConflictSessionIDs[0] != "host-a/ses-conflict" {
		t.Fatalf("ConflictSessionIDs = %v, want [host-a/ses-conflict]", rb1.ConflictSessionIDs)
	}
	if st.SeenSessions["host-a/ses-ok"].SessionClass != entry.SessionDirectHuman || st.SeenSessions["host-a/ses-ok"].SessionClassReason != "" || st.SeenSessions["host-a/ses-ok"].Last != "2026-12-28" {
		t.Fatalf("ses-ok not restored cleanly: %+v", st.SeenSessions["host-a/ses-ok"])
	}
	if st.SeenSessions["host-a/ses-conflict"].SessionClassReason != "explicit_override:verified" {
		t.Fatalf("ses-conflict online value was overwritten: %+v", st.SeenSessions["host-a/ses-conflict"])
	}

	// Repeated rollback must be strictly idempotent (zero changes, already_rolled_back=1, same conflict).
	beforeSecond, _ := json.Marshal(st.SeenSessions)
	rb2, err := RollbackSeenSessions(st, *bf.Journal, false)
	if err != nil {
		t.Fatalf("rollback #2 err: %v", err)
	}
	afterSecond, _ := json.Marshal(st.SeenSessions)
	if rb2.Restored != 0 || rb2.AlreadyRolledBack != 1 || rb2.SkippedConflict != 1 {
		t.Fatalf("rollback #2 report = %+v, want Restored=0 AlreadyRolledBack=1 SkippedConflict=1", rb2)
	}
	if string(beforeSecond) != string(afterSecond) {
		t.Fatalf("repeated rollback mutated state:\nbefore=%s\nafter=%s", beforeSecond, afterSecond)
	}
}

// M5: State.EntryIsUntrustedAgentOnly respects SeenSessions QuoteHint for revoked and restored sessions.
func TestStateEntryIsUntrustedAgentOnlyRespectsQuoteHintM5(t *testing.T) {
	st := &State{
		SeenSessions: map[string]*SeenSession{
			"host-a/ses-revoked":  {SessionClass: "", SessionClassReason: entry.ReasonRevokedUnverifiedLegacy},
			"host-a/ses-restored": {SessionClass: entry.SessionDirectHuman, SessionClassReason: "legacy_personal_flow_space"},
		},
	}
	revokedE := &entry.Entry{
		ID: "e-rev", Facet: entry.Persona,
		Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/host-a/ses-revoked", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement}},
	}
	restoredE := &entry.Entry{
		ID: "e-res", Facet: entry.Persona,
		Evidence: []entry.Evidence{{Source: entry.SrcAgent, Ref: "agents/host-a/ses-restored", SessionClass: "", Authority: entry.AuthDirectSelfStatement}},
	}
	if !st.EntryIsUntrustedAgentOnly(revokedE) {
		t.Fatal("M5: revoked direct_human entry must be untrusted via QuoteHint")
	}
	if st.EntryIsUntrustedAgentOnly(restoredE) {
		t.Fatal("M5: restored personal flow entry must be trusted via QuoteHint")
	}

	// R2-N4: ApplySessionBackfillJournal restores ByPersona changes accurately in both directions.
	stBP := &State{
		SeenSessions: map[string]*SeenSession{
			"host-a/ses-bp": {ByPersona: false, SessionClass: entry.SessionDirectHuman},
		},
	}
	jBP := SessionBackfillJournal{
		VersionFrom: 0, VersionTo: 2,
		Entries: []SessionBackfillJournalEntry{{
			SessionID: "host-a/ses-bp",
			Before:    SeenSessionSnapshot{ByPersona: false, SessionClass: entry.SessionDirectHuman},
			After:     SeenSessionSnapshot{ByPersona: true, SessionClass: entry.SessionDispatchedTask, SessionClassReason: "by_persona"},
		}},
	}
	FinalizeSessionBackfillJournal(&jBP)
	if _, err := ApplySessionBackfillJournal(stBP, jBP, false, false); err != nil {
		t.Fatal(err)
	}
	if !stBP.SeenSessions["host-a/ses-bp"].ByPersona {
		t.Fatal("R2-N4: forward replay did not restore ByPersona=true")
	}
	if _, err := ApplySessionBackfillJournal(stBP, jBP, true, false); err != nil {
		t.Fatal(err)
	}
	if stBP.SeenSessions["host-a/ses-bp"].ByPersona {
		t.Fatal("R2-N4: rollback did not restore ByPersona=false")
	}
}

// R2-M2: in serve mode (LazyEvidence + LazyLedgers, SeenSessions unloaded, only quoteHints warmed),
// EntryIsUntrustedAgentOnly reflects QuoteHints accurately with strictly zero disk reads.
func TestServeModeLazyUntrustedAgentOnlyZeroDiskReadsR2M2(t *testing.T) {
	dir := t.TempDir()
	stStore, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	stStore.S.SeenSessions = map[string]*SeenSession{
		"host-a/ses-revoked":  {SessionClass: "", SessionClassReason: entry.ReasonRevokedUnverifiedLegacy},
		"host-a/ses-restored": {SessionClass: entry.SessionDirectHuman, SessionClassReason: "legacy_personal_flow_space"},
	}
	stStore.S.Entries = map[string]*entry.Entry{
		"e-rev": {
			ID: "e-rev", Facet: entry.Persona, Grain: entry.Action, Status: entry.Stable, Text: "Revoked lazy entry",
			Evidence: []entry.Evidence{
				{Source: entry.SrcAgent, Ref: "agents/host-a/ses-revoked", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Quote: "q1"},
				{Source: entry.SrcAgent, Ref: "agents/host-a/ses-revoked", Day: "2026-12-02", Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman, Authority: entry.AuthDirectSelfStatement, Quote: "q2"},
			},
		},
		"e-res": {
			ID: "e-res", Facet: entry.Persona, Grain: entry.Action, Status: entry.Stable, Text: "Restored lazy entry",
			Evidence: []entry.Evidence{
				{Source: entry.SrcAgent, Ref: "agents/host-a/ses-restored", Day: "2026-12-01", Who: entry.WhoSelf, Role: "user", SessionClass: "", Authority: entry.AuthDirectSelfStatement, Quote: "q3"},
				{Source: entry.SrcAgent, Ref: "agents/host-a/ses-restored", Day: "2026-12-02", Who: entry.WhoSelf, Role: "user", SessionClass: "", Authority: entry.AuthDirectSelfStatement, Quote: "q4"},
			},
		},
	}
	if err := stStore.Save(); err != nil {
		t.Fatal(err)
	}
	if _, err := stStore.MigrateToSplit(SplitMigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	stStore.Close()

	serveStore, err := OpenWithOptions(dir, OpenOptions{
		LazyEvidence: true, LazyLedgers: true, LazyMemberSummary: true, SlimServeEntries: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer serveStore.Close()

	if len(serveStore.S.SeenSessions) != 0 {
		t.Fatalf("R2-M2: expected unloaded SeenSessions in serve mode, got %d", len(serveStore.S.SeenSessions))
	}
	if len(serveStore.S.evLazy) == 0 {
		t.Fatal("R2-M2: expected evLazy populated in serve mode")
	}
	readsBefore := serveStore.S.EvidenceDiskReads()
	if !serveStore.S.EntryIsUntrustedAgentOnly(serveStore.S.Entries["e-rev"]) {
		t.Fatal("R2-M2: serve mode lazy revoked entry must be untrusted via precomputed quoteHints bit")
	}
	if serveStore.S.EntryIsUntrustedAgentOnly(serveStore.S.Entries["e-res"]) {
		t.Fatal("R2-M2: serve mode lazy restored personal-flow entry must be trusted")
	}
	if readsAfter := serveStore.S.EvidenceDiskReads(); readsAfter != readsBefore {
		t.Fatalf("R2-M2: EntryIsUntrustedAgentOnly triggered disk reads: before=%d after=%d", readsBefore, readsAfter)
	}
}

// Offline backfill shares the evidence-strength lattice with live MergeSessionClass:
// plain rewritten-transcript observations never erase persisted notice/persona_strong,
// stronger observations upgrade user/persona_weak, and platform Exit 2 can still clear.
func TestBackfillPreservesStrongerOriginAndRelayOnRewrittenObservation(t *testing.T) {
	st := &State{
		SeenSessions: map[string]*SeenSession{
			"host-a/ses-meta-rw": {
				Cwd:                "/repos/app",
				SessionClass:       entry.SessionMetaDev,
				SessionClassReason: "meta_dev",
				FirstMsgOrigin:     "notice",
				FirstMsgRelay:      "persona_strong",
			},
			"host-a/ses-upg": {
				Cwd:                "/repos/app",
				SessionClass:       entry.SessionCodingAgent,
				SessionClassReason: "dev_repo_path",
				FirstMsgOrigin:     "user",
				FirstMsgRelay:      "persona_weak",
			},
			"host-a/ses-auth-clear": {
				ByPersona:          true,
				SessionClass:       entry.SessionDispatchedTask,
				SessionClassReason: "first_msg_notice",
				FirstMsgOrigin:     "notice",
				FirstMsgRelay:      "persona_strong",
			},
		},
	}

	BackfillSeenSessions(st, SessionBackfillOptions{
		DryRun: false,
		Observations: map[string]SessionBackfillObservation{
			"host-a/ses-meta-rw": {
				FirstMsgOrigin: "user",
				FirstMsgText:   "Compacted plain user turn",
			},
			"host-a/ses-upg": {
				FirstMsgOrigin: "notice",
				FirstMsgRelay:  "persona_strong",
			},
			"host-a/ses-auth-clear": {
				HasAuthoritativeOrigin: true,
				StartedByPersona:       false,
				FirstMsgOrigin:         "user",
				FirstMsgText:           "Clean human opening turn",
				SuggestedClass:         entry.SessionDirectHuman,
			},
		},
	})

	if ss := st.SeenSessions["host-a/ses-meta-rw"]; ss.FirstMsgOrigin != "notice" || ss.FirstMsgRelay != "persona_strong" ||
		entry.SessionClassStrength(ss.SessionClass) < entry.SessionClassStrength(entry.SessionMetaDev) {
		t.Fatalf("backfill downgraded rewritten session markers: %+v", ss)
	}
	evMeta := entry.Evidence{
		Source: entry.SrcAgent, Ref: "agents/host-a/ses-meta-rw", Day: "2026-12-22",
		Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionMetaDev, Authority: entry.AuthDirectSelfCorrection,
	}
	if !entry.IsUntrustedAgentEvidenceWithHint(evMeta, st.QuoteHint(evMeta.Ref)) {
		t.Fatalf("dispatched meta_dev self-correction became trusted after backfill: hint=%+v", st.QuoteHint(evMeta.Ref))
	}
	if ss := st.SeenSessions["host-a/ses-upg"]; ss.FirstMsgOrigin != "notice" || ss.FirstMsgRelay != "persona_strong" || ss.SessionClass != entry.SessionDispatchedTask {
		t.Fatalf("backfill failed to upgrade weaker origin/relay: %+v", ss)
	}
	if ss := st.SeenSessions["host-a/ses-auth-clear"]; ss.ByPersona || ss.FirstMsgOrigin != "user" || ss.FirstMsgRelay != "" || ss.SessionClass != entry.SessionDirectHuman {
		t.Fatalf("platform Exit 2 failed to clear notice/persona_strong: %+v", ss)
	}
}

package curate

import (
	"bytes"
	"slices"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/kbsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/norm"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/relay"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/schema"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/settle"
	srcs "github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/sources"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/verify"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/voice"
)

func TestDirectUserCorrectionEvidenceFailClosedAndProvenance(t *testing.T) {
	t.Run("plain_utterance_with_model_correction_tag_fails_closed", func(t *testing.T) {
		const quote = "Prefer dry cedar crates for storing summer bulbs."
		w := &verify.Window{
			All: map[int]norm.Line{
				1: {N: 1, Speaker: norm.Me, Body: quote},
			},
		}
		kept := []obsEvidence{{
			Evidence: store.Evidence{N: 1, Speaker: norm.Me, Role: voice.RoleUser, Quote: quote},
			who:      entry.WhoSelf,
		}}
		obs := schema.Observation{
			Facet:  string(entry.Judgement),
			Type:   "correction",
			Choice: "Use dry cedar crates for summer bulbs",
		}
		if hasDirectUserCorrection(w, kept, obs) {
			t.Fatalf("ordinary statement tagged Type=correction must fail closed in hasDirectUserCorrection")
		}

		// End-to-end checkObservation on direct chat degrades model correction tag to non-correction statement.
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		u, d := d8unit("chats/persona-plain-corr", "assistant",
			"10:00 Me: "+quote,
			"10:01 Assistant: Noted.",
		)
		u.Meta.Tags = []string{"hub_origin:user"}
		u.Who = map[int]string{1: entry.WhoSelf}
		u.Lines[0].Speaker = norm.Me
		u.Lines[1].Speaker = voice.AI
		d8ingest(t, c, u, d, schema.DailyOutput{
			Observations: []schema.Observation{{
				Facet:      string(entry.Interaction),
				Type:       "correction",
				Text:       "Use dry cedar crates for storing summer bulbs",
				Situation:  "When storing summer bulbs",
				Choice:     "Use dry cedar crates for summer bulbs",
				Domain:     entry.Work,
				Confidence: "high",
				Impact:     schema.ObsImpact{Moment: "every_turn", Action: "recommend dry cedar crates for bulb storage"},
				Evidence:   []schema.Evidence{{N: 1, Quote: quote}},
			}},
		}, nil)
		e := entryWith(c, "Use dry cedar crates for storing summer bulbs")
		if e == nil || len(e.Evidence) != 1 {
			t.Fatalf("expected stored degraded entry, got %+v (rejections=%+v)", e, c.St.S.Rejections)
		}
		if e.Type == "correction" {
			t.Fatalf("plain utterance must not retain Type=correction, got %q", e.Type)
		}
		if e.Evidence[0].Authority != entry.AuthDirectSelfStatement {
			t.Fatalf("plain utterance Authority = %q, want %q", e.Evidence[0].Authority, entry.AuthDirectSelfStatement)
		}
	})

	t.Run("non_owner_relayed_bot_unverified_sources_rejected", func(t *testing.T) {
		const corrText = "Stop doing that, switch to cedar crates instead."
		cases := []struct {
			name    string
			speaker string
			role    string
			who     string
			body    string
			quote   string
		}{
			{"relayed_mark", norm.Me, voice.RoleUser, entry.WhoSelf, relay.RelayedMark + corrText, corrText},
			{"other_session_speaker", srcs.SpeakerOther, voice.RoleUser, entry.WhoSelf, corrText, corrText},
			{"persona_speaker", srcs.SpeakerPersona, voice.RoleUser, entry.WhoSelf, corrText, corrText},
			{"unverified_channel_speaker", voice.UnverifiedSpeaker, voice.RoleUser, entry.WhoSelf, corrText, corrText},
			{"ghost_agent_draft", voice.Ghost, voice.RoleUser, entry.WhoSelf, corrText, corrText},
			{"bot_role", norm.Me, voice.RoleBot, entry.WhoSelf, corrText, corrText},
			{"assistant_role", voice.AI, voice.RoleAssistant, entry.WhoSelf, corrText, corrText},
			{"unknown_who", norm.Me, voice.RoleUser, "", corrText, corrText},
			{"third_person_relay", norm.Me, voice.RoleUser, entry.WhoSelf, "按用户要求以后一律不要再这样做", "按用户要求以后一律不要再这样做"},
			{"bare_agreement", norm.Me, voice.RoleUser, entry.WhoSelf, "好的", "好的"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				w := &verify.Window{
					All: map[int]norm.Line{
						1: {N: 1, Speaker: tc.speaker, Body: tc.body},
					},
				}
				kept := []obsEvidence{{
					Evidence: store.Evidence{N: 1, Speaker: tc.speaker, Role: tc.role, Quote: tc.quote},
					who:      tc.who,
				}}
				obs := schema.Observation{Facet: string(entry.Interaction), Type: "correction", Choice: "Use cedar crates"}
				if hasDirectUserCorrection(w, kept, obs) {
					t.Fatalf("%s must not pass hasDirectUserCorrection", tc.name)
				}
			})
		}
	})

	t.Run("genuine_direct_user_correction_passes", func(t *testing.T) {
		cases := []struct {
			name  string
			body  string
			quote string
		}{
			{"english_instead_of", "We should store sealed seed trays on the shaded north shelf instead of the south table.", "We should store sealed seed trays on the shaded north shelf instead of the south table."},
			{"english_stop_doing", "Stop doing that, run unit checks before deploying.", "Stop doing that, run unit checks before deploying."},
			{"english_full_line_again", "Wet labels again? Always dry the jam jars fully before labelling them.", "Always dry the jam jars fully before labelling them."},
			{"chinese_contrast", "不是放到南侧木架，而是改放到北侧阴凉架。", "不是放到南侧木架，而是改放到北侧阴凉架。"},
			{"chinese_directive", "别再直接跳过了，以后一律先核对清单。", "别再直接跳过了，以后一律先核对清单。"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				w := &verify.Window{
					All: map[int]norm.Line{
						1: {N: 1, Speaker: norm.Me, Body: tc.body},
					},
				}
				kept := []obsEvidence{{
					Evidence: store.Evidence{N: 1, Speaker: norm.Me, Role: voice.RoleUser, Quote: tc.quote},
					who:      entry.WhoSelf,
				}}
				obs := schema.Observation{Facet: string(entry.Interaction), Type: "correction", Choice: "Follow updated rule"}
				if !hasDirectUserCorrection(w, kept, obs) {
					t.Fatalf("genuine direct correction %q must pass hasDirectUserCorrection", tc.name)
				}
			})
		}
	})

	t.Run("workflow_ruling_rejects_unverified_and_other_session_speaker", func(t *testing.T) {
		u := &Unit{
			Ref: "chats/persona-wf-unverified", Entity: "chats", Day: "2026-12-20",
			Meta: kbsrc.Meta{Kind: "assistant", Source: "persona"},
			Lines: []norm.Line{
				{N: 1, Speaker: voice.AI, Body: "Proposal: inventory records, validate identifiers, then switch shelves."},
				{N: 2, Speaker: voice.UnverifiedSpeaker, Body: "Validate identifiers before switching shelves."},
			},
		}
		w := workflowWindow(u)
		own := []obsEvidence{{
			Evidence: store.Evidence{N: 2, Speaker: voice.UnverifiedSpeaker, Role: voice.RoleUser, Quote: "Validate identifiers before switching shelves."},
			who:      entry.WhoSelf,
		}}
		o := workflowObservation()
		o.Type = "correction"
		if hasSubstantiveWorkflowRuling(w, own, o) {
			t.Fatal("unverified channel speaker must not satisfy hasSubstantiveWorkflowRuling")
		}
	})

	t.Run("blocks_test_probe_short_paste_unrelated_sentence_and_stale_coding_agent_auth", func(t *testing.T) {
		if !isNonDirectCorrectionText("", "Do not call any tools, reply only OK for smoke test") {
			t.Fatal("relay.Test smoke probe must be classified as non-direct correction text")
		}
		if !isNonDirectCorrectionText("<pasted_content>Stop running staging scripts directly, confirm first instead.</pasted_content>", "Stop running staging scripts directly, confirm first instead.") {
			t.Fatal("short pasted_content block must be rejected as non-direct")
		}
		if hasVerifiableCorrectionCue("Prefer dry cedar crates for storing summer bulbs.", "We switched to Go last year. Prefer dry cedar crates for storing summer bulbs.") {
			t.Fatal("unrelated earlier sentence cue must not elevate plain quote")
		}
		st := &store.State{Entries: map[string]*entry.Entry{}}
		stalePersona := &entry.Entry{
			ID: "e-stale-p", Facet: entry.Persona, Text: "Prefers cedar shelves",
			Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Ref: "agents/host-a/ses-code", Day: "2026-12-20",
				Speaker: norm.Me, Who: entry.WhoSelf, Role: voice.RoleUser,
				SessionClass: entry.SessionCodingAgent, Authority: entry.AuthDirectSelfCorrection,
				Quote: "Stop using pine crates, switch to cedar shelves instead.",
			}},
		}
		if !blockedUntrustedAgentAuthority(st, stalePersona) {
			t.Fatal("SessionCodingAgent Persona with stale AuthDirectSelfCorrection must be blocked")
		}
		staleJudgePlain := &entry.Entry{
			ID: "e-stale-j", Facet: entry.Judgement, Text: "Use cedar shelves",
			Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Ref: "agents/host-a/ses-code", Day: "2026-12-20",
				Speaker: norm.Me, Who: entry.WhoSelf, Role: voice.RoleUser,
				SessionClass: entry.SessionCodingAgent, Authority: entry.AuthDirectSelfCorrection,
				Quote: "Prefer dry cedar crates for bulb storage.",
			}},
		}
		if !blockedUntrustedAgentAuthority(st, staleJudgePlain) {
			t.Fatal("SessionCodingAgent Judgement with plain quote and stale AuthDirectSelfCorrection must be blocked")
		}
		staleJudgeEmpty := &entry.Entry{
			ID: "e-stale-j-empty", Facet: entry.Judgement, Text: "Use cedar shelves",
			Evidence: []entry.Evidence{{
				Source: entry.SrcAgent, Ref: "agents/host-a/ses-code", Day: "2026-12-20",
				Speaker: norm.Me, Who: entry.WhoSelf, Role: voice.RoleUser,
				SessionClass: entry.SessionCodingAgent, Authority: entry.AuthDirectSelfCorrection,
				Quote: "",
			}},
		}
		if !blockedUntrustedAgentAuthority(st, staleJudgeEmpty) {
			t.Fatal("SessionCodingAgent Judgement with empty quote and stale AuthDirectSelfCorrection must be blocked")
		}
	})

	t.Run("unit_level_provenance_blocks_recording_s6_reported_and_scheduled", func(t *testing.T) {
		const corrText = "Stop doing that, switch to cedar crates instead."
		w := &verify.Window{
			All: map[int]norm.Line{
				1: {N: 1, Speaker: norm.Me, Body: corrText},
			},
		}
		kept := []obsEvidence{{
			Evidence: store.Evidence{N: 1, Speaker: norm.Me, Role: voice.RoleUser, Quote: corrText},
			who:      entry.WhoSelf,
		}}
		obs := schema.Observation{Facet: string(entry.Interaction), Type: "correction", Choice: "Use cedar crates"}

		recUnit := &Unit{Ref: "recordings/rec-1", Entity: "recordings", Meta: kbsrc.Meta{Kind: "recording"}}
		if hasDirectUserCorrectionForUnit(nil, recUnit, w, kept, obs) {
			t.Fatal("recording ASR unit must not qualify as direct user correction")
		}
		s6Unit := &Unit{Ref: "memory/rules.md", Meta: kbsrc.Meta{Kind: "memory"}}
		if hasDirectUserCorrectionForUnit(nil, s6Unit, w, kept, obs) {
			t.Fatal("S6 assistant note unit must not qualify as direct user correction")
		}
		reportedUnit := &Unit{
			Ref:          "chats/group-1",
			WhoAuthority: map[int]entry.SpeakerAuthority{1: entry.AuthReportedByOther},
		}
		if hasDirectUserCorrectionForUnit(nil, reportedUnit, w, kept, obs) {
			t.Fatal("line with AuthReportedByOther must not qualify as direct user correction")
		}
		selfOffUnit := &Unit{Ref: "chats/group-weak", SelfOff: "weak_owner"}
		if hasDirectUserCorrectionForUnit(nil, selfOffUnit, w, kept, obs) {
			t.Fatal("unit with SelfOff must not qualify as direct user correction")
		}
		schedUnit := &Unit{Ref: "chats/persona-cron", Meta: kbsrc.Meta{Kind: "assistant", Name: "scheduled patrol", Tags: []string{"session_class:scheduled"}}}
		if hasDirectUserCorrectionForUnit(nil, schedUnit, w, kept, obs) {
			t.Fatal("scheduled unit must not qualify as direct user correction")
		}
	})
}

func TestFastFactCorrectionProvenanceMultiTargetAndAmbiguity(t *testing.T) {
	const now = "2026-12-20T08:00:00Z"

	t.Run("blocks_dispatched_hint_history_era_unverified_and_plain_stale_c1", func(t *testing.T) {
		base := &store.State{
			Entries: map[string]*entry.Entry{
				"e-old": wp14LevelEntry("e-old", "synth-level-old", entry.Stable, entry.KindState,
					wp14Evidence(entry.SrcChat, "chats/old", "2026-11-01", 1, entry.WhoSelf, "user", nil)),
			},
			SeenSessions: map[string]*store.SeenSession{
				"host-a/ses-dispatched": {
					ByPersona:      true,
					SessionClass:   entry.SessionDispatchedTask,
					FirstMsgOrigin: "notice",
				},
			},
		}

		cases := []struct {
			name string
			ev   entry.Evidence
		}{
			{
				name: "dispatched_session_hint_overrides_stale_direct_human_label",
				ev: wp14Evidence(entry.SrcAgent, "agents/host-a/ses-dispatched", "2026-12-20", 1, entry.WhoSelf, "user",
					func(ev *entry.Evidence) {
						ev.SessionClass = entry.SessionDirectHuman
						ev.Chg = true
						ev.Quote = "Actually I switched to synth-level-new."
					}),
			},
			{
				name: "history_era_offline_replay",
				ev: wp14Evidence(entry.SrcChat, "chats/hist-replay", "2026-12-20", 1, entry.WhoSelf, "user",
					func(ev *entry.Evidence) {
						ev.Era = entry.EraHistory
						ev.Chg = true
						ev.Quote = "Actually I switched to synth-level-new."
					}),
			},
			{
				name: "unverified_channel_speaker",
				ev: wp14Evidence(entry.SrcAssistant, "chats/persona-ch", "2026-12-20", 1, entry.WhoSelf, "user",
					func(ev *entry.Evidence) {
						ev.Speaker = voice.UnverifiedSpeaker
						ev.Chg = true
						ev.Quote = "Actually I switched to synth-level-new."
					}),
			},
			{
				name: "plain_statement_with_stale_c1_authority",
				ev: wp14Evidence(entry.SrcAssistant, "chats/persona-plain", "2026-12-20", 1, entry.WhoSelf, "user",
					func(ev *entry.Evidence) {
						ev.Authority = entry.AuthDirectSelfCorrection
						ev.Quote = "Prefer dry cedar crates for summer bulbs."
					}),
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				staged := &store.State{
					Entries: map[string]*entry.Entry{
						"e-new": wp14LevelEntry("e-new", "synth-level-new", entry.Candidate, entry.KindState, tc.ev),
					},
				}
				if got := FastFactCorrectionEvents(base, staged, now); len(got) != 0 {
					t.Fatalf("%s must emit 0 correction events, got %+v", tc.name, got)
				}
			})
		}
	})

	t.Run("multi_incumbent_single_slot_supersedes_all_conflicting_old_values", func(t *testing.T) {
		base := &store.State{
			Entries: map[string]*entry.Entry{
				"e-old-a": wp14LevelEntry("e-old-a", "synth-level-a", entry.Stable, entry.KindState,
					wp14Evidence(entry.SrcChat, "chats/old-a", "2026-10-01", 1, entry.WhoSelf, "user", nil)),
				"e-old-b": wp14LevelEntry("e-old-b", "synth-level-b", entry.Candidate, entry.KindState,
					wp14Evidence(entry.SrcChat, "chats/old-b", "2026-11-01", 1, entry.WhoSelf, "user", nil)),
			},
		}
		staged := &store.State{
			Entries: map[string]*entry.Entry{
				"e-new-c": wp14LevelEntry("e-new-c", "synth-level-c", entry.Candidate, entry.KindState,
					wp14Evidence(entry.SrcChat, "chats/new-c", "2026-12-20", 2, entry.WhoSelf, "user",
						func(ev *entry.Evidence) {
							ev.Chg = true
							ev.Quote = "不是 synth-level-a 也不是 synth-level-b，现在改为 synth-level-c"
						})),
			},
		}
		evs := FastFactCorrectionEvents(base, staged, now)
		if len(evs) != 1 {
			t.Fatalf("want 1 multi-target correction event, got %d: %+v", len(evs), evs)
		}
		if len(evs[0].ValueFPs) != 2 {
			t.Fatalf("want 2 ValueFPs for two conflicting incumbents, got %v", evs[0].ValueFPs)
		}
		var encoded bytes.Buffer
		if err := settle.EncodeCorrection(&encoded, evs[0]); err != nil {
			t.Fatalf("EncodeCorrection: %v", err)
		}
		roundTripped, issues := settle.DecodeCorrections(&encoded)
		if len(issues) != 0 || len(roundTripped) != 1 {
			t.Fatalf("DecodeCorrections: len=%d issues=%+v", len(roundTripped), issues)
		}
		fpA := settle.Fingerprint("self|career.level", "synth-level-a")
		fpB := settle.Fingerprint("self|career.level", "synth-level-b")
		// Replay through settle.Settle: BOTH old values must be tombstoned!
		recs := []settle.Record{
			{ID: "e-old-a", Slot: "self|career.level", Value: "synth-level-a", Kind: entry.KindState, Evs: base.Entries["e-old-a"].Evidence},
			{ID: "e-old-b", Slot: "self|career.level", Value: "synth-level-b", Kind: entry.KindState, Evs: base.Entries["e-old-b"].Evidence},
			{ID: "e-new-c", Slot: "self|career.level", Value: "synth-level-c", Kind: entry.KindState, Evs: staged.Entries["e-new-c"].Evidence},
		}
		resNew, _ := ResolveEntrySlot(staged.Entries["e-new-c"])
		dec := settle.Settle(settle.Input{
			Slot:        "self|career.level",
			Spec:        resNew.Spec,
			Records:     recs,
			Corrections: roundTripped,
			AsOf:        "2026-12-20",
		})
		if len(dec.Current) != 1 || dec.Current[0].Value != "synth-level-c" {
			t.Fatalf("current after replay = %+v, want synth-level-c", dec.Current)
		}
		droppedIDs := make([]string, 0, len(dec.Dropped))
		for _, dr := range dec.Dropped {
			if dr.Reason == settle.DropTombstone {
				droppedIDs = append(droppedIDs, dr.ID)
			}
		}
		if !slices.Contains(droppedIDs, "e-old-a") || !slices.Contains(droppedIDs, "e-old-b") {
			t.Fatalf("both old values (fpA=%s fpB=%s) must be tombstoned on replay; dropped=%+v ev=%+v", fpA, fpB, dec.Dropped, evs[0])
		}
	})

	t.Run("ambiguous_two_conflicting_new_values_in_same_fast_pass_defers", func(t *testing.T) {
		base := &store.State{
			Entries: map[string]*entry.Entry{
				"e-old-a": wp14LevelEntry("e-old-a", "synth-level-a", entry.Stable, entry.KindState,
					wp14Evidence(entry.SrcChat, "chats/old-a", "2026-10-01", 1, entry.WhoSelf, "user", nil)),
			},
		}
		staged := &store.State{
			Entries: map[string]*entry.Entry{
				"e-new-b": wp14LevelEntry("e-new-b", "synth-level-b", entry.Candidate, entry.KindState,
					wp14Evidence(entry.SrcChat, "chats/new-b", "2026-12-20", 1, entry.WhoSelf, "user",
						func(ev *entry.Evidence) { ev.Chg = true; ev.Quote = "Actually I switched to synth-level-b." })),
				"e-new-c": wp14LevelEntry("e-new-c", "synth-level-c", entry.Candidate, entry.KindState,
					wp14Evidence(entry.SrcChat, "chats/new-c", "2026-12-20", 2, entry.WhoSelf, "user",
						func(ev *entry.Evidence) { ev.Chg = true; ev.Quote = "Actually I switched to synth-level-c." })),
			},
		}
		if got := FastFactCorrectionEvents(base, staged, now); len(got) != 0 {
			t.Fatalf("ambiguous conflicting new values in same fast pass must defer (0 events), got %+v", got)
		}
	})

	t.Run("merged_hint_coding_agent_tie_and_revocation_fail_closed", func(t *testing.T) {
		base := &store.State{
			Entries: map[string]*entry.Entry{
				"e-old": wp14LevelEntry("e-old", "synth-level-old", entry.Stable, entry.KindState,
					wp14Evidence(entry.SrcChat, "chats/old", "2026-11-01", 1, entry.WhoSelf, "user", nil)),
			},
			SeenSessions: map[string]*store.SeenSession{
				"host-a/ses-reclass": {SessionClass: entry.SessionDirectHuman},
				"host-a/ses-revoked": {SessionClass: entry.SessionDirectHuman},
			},
		}
		staged := &store.State{
			Entries: map[string]*entry.Entry{
				"e-new-1": wp14LevelEntry("e-new-1", "synth-level-new", entry.Candidate, entry.KindState,
					wp14Evidence(entry.SrcAgent, "agents/host-a/ses-reclass", "2026-12-20", 1, entry.WhoSelf, "user", func(ev *entry.Evidence) {
						ev.Chg = true
						ev.Quote = "我的职级改为 synth-level-new"
					})),
				"e-new-2": wp14LevelEntry("e-new-2", "synth-level-new", entry.Candidate, entry.KindState,
					wp14Evidence(entry.SrcAgent, "agents/host-a/ses-revoked", "2026-12-20", 1, entry.WhoSelf, "user", func(ev *entry.Evidence) {
						ev.Chg = true
						ev.Quote = "我的职级改为 synth-level-new"
					})),
			},
			SeenSessions: map[string]*store.SeenSession{
				"host-a/ses-reclass": {SessionClass: entry.SessionCodingAgent},
				"host-a/ses-revoked": {SessionClass: "", SessionClassReason: entry.ReasonRevokedUnverifiedLegacy},
			},
		}
		if got := FastFactCorrectionEvents(base, staged, now); len(got) != 0 {
			t.Fatalf("reclassified coding_agent or revoked session must emit 0 events, got %+v", got)
		}
	})

	t.Run("re_correction_on_existing_entry_id_emits_event", func(t *testing.T) {
		base := &store.State{
			Entries: map[string]*entry.Entry{
				"e-val-a": wp14LevelEntry("e-val-a", "synth-level-a", entry.Stable, entry.KindState,
					wp14Evidence(entry.SrcChat, "chats/d1", "2026-10-01", 1, entry.WhoSelf, "user", nil)),
				"e-val-b": wp14LevelEntry("e-val-b", "synth-level-b", entry.Stable, entry.KindState,
					wp14Evidence(entry.SrcChat, "chats/d2", "2026-11-01", 1, entry.WhoSelf, "user", nil),
					wp14Evidence(entry.SrcChat, "chats/d2", "2026-11-02", 2, entry.WhoSelf, "user", nil)),
			},
		}
		staged := &store.State{
			Entries: map[string]*entry.Entry{
				"e-val-b": wp14LevelEntry("e-val-b", "synth-level-b", entry.Candidate, entry.KindState,
					wp14Evidence(entry.SrcChat, "chats/d3", "2026-12-20", 5, entry.WhoSelf, "user", func(ev *entry.Evidence) {
						ev.Chg = true
						ev.Quote = "不是 synth-level-a，改成 synth-level-b"
					})),
			},
		}
		evs := FastFactCorrectionEvents(base, staged, now)
		if len(evs) != 1 || evs[0].NewValue != "synth-level-b" {
			t.Fatalf("re-correction onto existing entry ID must emit 1 event, got %+v", evs)
		}
	})
}

func TestDailyLedgerAccountingVerifiedDirectSingleRowProvenance(t *testing.T) {
	const day = "2026-12-18"
	const asOf = "2026-12-20"
	const corrQuote = "Stop opening terrace sluice gates directly, inspect gauges first instead."
	const plainQuote = "Terrace sluice gates are usually checked before dawn."

	runDailyLedger := func(t *testing.T, uRef string, evs []entry.Evidence) (*Curator, *ledger.State, *ledger.LedgerRule) {
		t.Helper()
		c, _ := newCurator(t, nil, "shadow")
		c.Cfg.Language = "en"
		e := &entry.Entry{
			ID: "e-daily-sluice", Facet: entry.Interaction, Grain: entry.Action, Type: "correction",
			Text: "Inspect terrace sluice gauges before opening gates", Status: entry.Stable, Origin: entry.Behavior,
			First: day, Last: day, Evidence: evs,
		}
		c.St.S.Entries[e.ID] = e
		u := &Unit{Ref: uRef, Day: day, Entity: "chats"}
		run := &store.Run{ID: "run-daily-vd", Counts: map[string]int{}}
		hints := []dailyLedgerObsHint{{
			Facet:     string(entry.Interaction),
			Text:      e.Text,
			LedgerRel: ledger.RelViolation,
		}}
		c.recordLedgerObservations(u, nil, hints, map[string]bool{e.ID: true}, run)
		ls := c.loadLedger()
		r := ls.Resolve(e.LedgerRef)
		if r == nil {
			t.Fatalf("expected ledger rule recorded for %s, ledger=%+v", e.ID, ls.Rules)
		}
		return c, ls, r
	}

	assertCannotSupersedeAfterEviction := func(t *testing.T, c *Curator, ls *ledger.State, r *ledger.LedgerRule) {
		t.Helper()
		delete(c.St.S.Entries, "e-daily-sluice")
		ls.Rules["lr-old-sluice"] = &ledger.LedgerRule{
			ID: "lr-old-sluice", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
			Text: "Open terrace sluice gates directly without gauge checks", Status: ledger.StatusActive,
			Origin: ledger.OriginExtracted, FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-10",
			PermissionPolarity: ledger.PermissionRestrictOrVerify,
		}
		r.Status = ledger.StatusActive
		r.Polarity = ledger.PolarityCheck
		r.PermissionPolarity = ledger.PermissionRestrictOrVerify
		ls.ResolveConflicts(c.St.S, asOf)
		if ledger.IsSupersededByLiveRule(ls, "lr-old-sluice") {
			t.Fatalf("unverified daily sighting must not drive automatic supersession after L0 eviction: %+v", r.ViolationEvents)
		}
	}

	t.Run("cross_row_mismatch_in_same_unit_fails_closed", func(t *testing.T) {
		cases := []struct {
			name string
			evs  []entry.Evidence
		}{
			{
				name: "owner_empty_plus_assistant_correction",
				evs: []entry.Evidence{
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-daily", Day: day,
						Speaker: "助手", Who: "", Role: voice.RoleAssistant,
						SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
					},
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-daily", Day: day,
						Speaker: norm.Me, Who: entry.WhoSelf, Role: voice.RoleUser,
						SessionClass: entry.SessionDirectHuman, Quote: "",
					},
				},
			},
			{
				name: "owner_plain_plus_asr_history_correction",
				evs: []entry.Evidence{
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-daily", Day: day,
						Speaker: norm.Me, Who: entry.WhoSelf, Role: voice.RoleUser,
						SessionClass: entry.SessionDirectHuman, Quote: plainQuote,
					},
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-daily", Day: day,
						Speaker: norm.Me, Who: entry.WhoSelf, Role: voice.RoleUser,
						Era: entry.EraHistory, Ch: entry.ChannelASR,
						SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
					},
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				c, ls, r := runDailyLedger(t, "chats/persona-daily", tc.evs)
				for _, ve := range r.ViolationEvents {
					if ve.VerifiedDirect {
						t.Fatalf("%s stamped VerifiedDirect=true in daily path: %+v", tc.name, ve)
					}
				}
				assertCannotSupersedeAfterEviction(t, c, ls, r)
			})
		}
	})

	t.Run("same_row_history_asr_or_unverified_speaker_fails_closed", func(t *testing.T) {
		cases := []struct {
			name string
			ev   entry.Evidence
		}{
			{
				name: "history_era",
				ev: entry.Evidence{
					Source: entry.SrcAssistant, Ref: "chats/persona-daily", Day: day,
					Speaker: norm.Me, Who: entry.WhoSelf, Role: voice.RoleUser, Era: entry.EraHistory,
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
				},
			},
			{
				name: "asr_channel",
				ev: entry.Evidence{
					Source: entry.SrcAssistant, Ref: "chats/persona-daily", Day: day,
					Speaker: norm.Me, Who: entry.WhoSelf, Role: voice.RoleUser, Ch: entry.ChannelASR,
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
				},
			},
			{
				name: "unverified_speaker",
				ev: entry.Evidence{
					Source: entry.SrcAssistant, Ref: "chats/persona-daily", Day: day,
					Speaker: voice.UnverifiedSpeaker, Who: entry.WhoSelf, Role: voice.RoleUser,
					Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
				},
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				c, ls, r := runDailyLedger(t, "chats/persona-daily", []entry.Evidence{tc.ev})
				for _, ve := range r.ViolationEvents {
					if ve.VerifiedDirect {
						t.Fatalf("%s stamped VerifiedDirect=true in daily path: %+v", tc.name, ve)
					}
				}
				assertCannotSupersedeAfterEviction(t, c, ls, r)
			})
		}
	})

	t.Run("unmatched_older_row_does_not_stamp_today_unit_verified_direct", func(t *testing.T) {
		c, ls, r := runDailyLedger(t, "chats/persona-today-unmatched", []entry.Evidence{{
			Source: entry.SrcAssistant, Ref: "chats/persona-older", Day: "2026-10-01",
			Speaker: norm.Me, Who: entry.WhoSelf, Role: voice.RoleUser,
			Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
		}})
		for _, ve := range r.ViolationEvents {
			if ve.VerifiedDirect {
				t.Fatalf("unmatched older row must not stamp today's unit VerifiedDirect=true: %+v", ve)
			}
		}
		assertCannotSupersedeAfterEviction(t, c, ls, r)
	})

	t.Run("valid_same_row_direct_correction_survives_eviction", func(t *testing.T) {
		c, ls, r := runDailyLedger(t, "chats/persona-daily", []entry.Evidence{
			{
				Source: entry.SrcAssistant, Ref: "chats/persona-daily", Day: day,
				Speaker: norm.Me, Who: entry.WhoSelf, Role: voice.RoleUser,
				Authority: entry.AuthDirectSelfCorrection, SessionClass: entry.SessionDirectHuman, Quote: corrQuote,
			},
			{
				Source: entry.SrcAssistant, Ref: "chats/persona-daily", Day: day,
				Speaker: voice.AI, Who: "", Role: voice.RoleAssistant,
				SessionClass: entry.SessionDirectHuman, Quote: "Understood, checking gauges first.",
			},
		})
		if len(r.ViolationEvents) != 1 || !r.ViolationEvents[0].VerifiedDirect {
			t.Fatalf("valid daily direct correction must stamp VerifiedDirect=true, got %+v", r.ViolationEvents)
		}
		delete(c.St.S.Entries, "e-daily-sluice")
		ls.Rules["lr-old-sluice"] = &ledger.LedgerRule{
			ID: "lr-old-sluice", Kind: ledger.KindRule, Scope: "global", Polarity: ledger.PolarityAct,
			Text: "Open terrace sluice gates directly without gauge checks", Status: ledger.StatusActive,
			Origin: ledger.OriginExtracted, FirstSeen: "2026-10-01", LastEvidenceAt: "2026-10-10",
			PermissionPolarity: ledger.PermissionRestrictOrVerify,
		}
		r.Status = ledger.StatusActive
		r.Polarity = ledger.PolarityCheck
		r.PermissionPolarity = ledger.PermissionRestrictOrVerify
		ls.ResolveConflicts(c.St.S, asOf)
		if !ledger.IsSupersededByLiveRule(ls, "lr-old-sluice") {
			t.Fatal("valid daily VerifiedDirect sighting must supersede old rule after L0 eviction")
		}
	})
}

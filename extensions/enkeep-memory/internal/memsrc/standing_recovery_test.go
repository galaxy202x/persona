package memsrc

import (
	"fmt"
	"regexp"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// TestWireUpdatedAtNormalizedToRFC3339 verifies that date-only timestamps on
// standing wire entries are normalized to RFC3339 so Hub's FromWire parser never
// drops them, while non-standing recall entries keep their exact legacy format.
func TestWireUpdatedAtNormalizedToRFC3339(t *testing.T) {
	cases := []struct {
		name string
		raw  string
		want string
	}{
		{name: "date_only", raw: "2026-12-10", want: "2026-12-10T00:00:00Z"},
		{name: "rfc3339_preserved", raw: "2026-12-10T08:30:00Z", want: "2026-12-10T08:30:00Z"},
		{name: "empty_preserved", raw: "", want: ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := normalizeWireUpdatedAt(tc.raw)
			if got != tc.want {
				t.Fatalf("normalizeWireUpdatedAt(%q) = %q, want %q", tc.raw, got, tc.want)
			}
			if got != "" {
				if _, err := time.Parse(time.RFC3339, got); err != nil {
					t.Fatalf("emitted updated_at %q is not valid RFC3339: %v", got, err)
				}
			}
		})
	}

	// Standing entry gets RFC3339; non-standing recall entry keeps date-only unchanged.
	st := &store.State{}
	stand := enrichContract2WireEntry(st, Entry{ID: "lr-stand-1", Standing: true, Text: "Verify first."}, nil, "2026-12-10")
	if stand.UpdatedAt != "2026-12-10T00:00:00Z" {
		t.Fatalf("standing UpdatedAt = %q, want RFC3339", stand.UpdatedAt)
	}
	recall := enrichContract2WireEntry(st, Entry{ID: "lr-recall-1", Standing: false, Text: "Verify first."}, nil, "2026-12-10")
	if recall.UpdatedAt != "2026-12-10" {
		t.Fatalf("non-standing recall UpdatedAt = %q, want unchanged date-only 2026-12-10", recall.UpdatedAt)
	}
}

// TestRecallPathUnchangedByStandingHotfix locks that the standing-only hotfix
// leaves non-standing recall entries (timestamps, text, order) and stance pool
// output untouched so recall behavior remains identical to baseline.
func TestRecallPathUnchangedByStandingHotfix(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"w-recall-1": {
				ID: "w-recall-1", Facet: entry.Workflow, Domain: "work", Status: entry.Stable,
				Text: "Run targeted package tests on the build host before opening a PR.",
				Last: "2026-12-08", Updated: "2026-12-08",
			},
		},
	}
	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{
			{
				ID: "lr-recall-only", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusActive,
				Origin: "extracted", ConfirmedBy: "evidence_auto", Scope: "project:demo",
				Text:           "Keep build artifacts inside the workspace root directory.",
				CompactText:    "Keep build artifacts inside workspace.",
				LastEvidenceAt: "2026-12-09",
			},
		},
	}}
	res, _, err := HubPageWith(st, nil, extras, Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         "2026-12-10",
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KTotalBudgetBytes,
		UnifiedLine:     true,
	})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	byID := map[string]Entry{}
	for _, e := range res.Entries {
		byID[e.ID] = e
	}
	if got := byID["w-recall-1"]; got.Standing || got.UpdatedAt != "2026-12-08" {
		t.Fatalf("non-standing L0 entry changed: standing=%v updated_at=%q", got.Standing, got.UpdatedAt)
	}
	if got := byID["lr-recall-only"]; got.Standing || got.UpdatedAt != "2026-12-09" {
		t.Fatalf("non-standing scoped ledger recall entry changed: standing=%v updated_at=%q", got.Standing, got.UpdatedAt)
	}
	stanceItems := stancePoolItems(&store.State{}, []entry.StanceExportView{{
		ID: "st-keep-1", Domain: WireDomainGeneral, Layer: WireLayerStance,
		Text: "Prefer empirical checks.", Status: "active", UpdatedAt: "2026-12-09",
	}}, map[string]bool{}, false)
	if len(stanceItems) != 1 || stanceItems[0].x.UpdatedAt != "2026-12-09" {
		t.Fatalf("stance recall UpdatedAt must remain unchanged, got %+v", stanceItems)
	}
}

// TestLifeHealthAndPrivateEmotionExcludedFromNucleus4KStanding verifies that:
// (a) Segment 0 core-identity candidates with life/health/work domains are excluded
//
//	from nucleus4k standing (no identity exemption), and
//
// (b) Ledger rules whose Situation carries private/emotional cues are gated to recall_only.
func TestLifeHealthAndPrivateEmotionExcludedFromNucleus4KStanding(t *testing.T) {
	cands := []Candidate{
		{
			ID: "id-general", Text: "[画] Prefers direct analytical reviews.",
			Bucket: BucketProfile, BasicIdentity: true, Facet: string(entry.Persona),
			Domain: WireDomainGeneral, Score: 90, Days: 5, Last: "2026-12-10",
		},
		{
			ID: "id-life", Text: "[画] Grew up in a coastal town.",
			Bucket: BucketProfile, BasicIdentity: true, Facet: string(entry.Persona),
			Domain: WireDomainLife, Score: 99, Days: 10, Last: "2026-12-10",
		},
		{
			ID: "id-health", Text: "[画] Tracks resting heart rate weekly.",
			Bucket: BucketProfile, BasicIdentity: true, Facet: string(entry.Persona),
			Domain: WireDomainHealth, Score: 99, Days: 10, Last: "2026-12-10",
		},
		{
			ID: "id-work", Text: "[画] Works on the observatory telemetry pipeline.",
			Bucket: BucketProfile, BasicIdentity: true, Facet: string(entry.Persona),
			Domain: WireDomainWork, Score: 99, Days: 10, Last: "2026-12-10",
		},
		{
			ID: "id-life-subject", Text: "[画] Managing a newly promoted teammate overseas.",
			Bucket: BucketProfile, BasicIdentity: true, Facet: string(entry.Persona),
			Domain: WireDomainGeneral, Subjects: []string{"portrait", "life", "track:portrait"},
			Score: 99, Days: 10, Last: "2026-12-10",
		},
	}
	chosen, _ := ResidentWithinWithOptions(cands, Nucleus4KContentBudgetBytes, 20, ResidentOptions{
		StandingProfile: StandingProfileNucleus4K,
		AsOfDay:         "2026-12-10",
	})
	got := map[string]bool{}
	for _, c := range chosen {
		got[c.ID] = true
	}
	if !got["id-general"] {
		t.Fatalf("expected general identity to be admitted, got %v", got)
	}
	for _, forbidden := range []string{"id-life", "id-health", "id-work", "id-life-subject"} {
		if got[forbidden] {
			t.Fatalf("non-general or life/health-tagged identity %s must not enter nucleus4k standing", forbidden)
		}
	}

	// Situation-level and backing-entry emotional/private cues must gate a ledger rule out of standing.
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-emotion-backing": {
				ID: "e-emotion-backing", Facet: entry.Interaction, Domain: "life", Status: entry.Stable,
				Text:       "User feels vulnerable when sharing self-blame.",
				Categories: []entry.Category{{Name: entry.CatEmotion}},
				Last:       "2026-12-09",
			},
		},
	}
	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{
			{
				ID:             "lr-private-sit",
				Kind:           entry.LedgerKindRule,
				Status:         entry.LedgerStatusActive,
				Origin:         "seed_confirmed",
				ConfirmedBy:    "seed",
				Scope:          "global",
				Text:           "Accept the user's self-attribution without reframing it away.",
				CompactText:    "Accept the user's self-attribution without reframing it away.",
				Situation:      "When the user shares feelings of guilt or emotional vulnerability (愧疚)",
				LastEvidenceAt: "2026-12-10",
			},
			{
				ID:             "lr-private-backing",
				Kind:           entry.LedgerKindRule,
				Status:         entry.LedgerStatusActive,
				Origin:         "seed_confirmed",
				ConfirmedBy:    "seed",
				Scope:          "global",
				CoveredIDs:     []string{"e-emotion-backing"},
				Text:           "Accept the user's self-attribution directly without over-soothing.",
				CompactText:    "Accept the user's self-attribution directly without over-soothing.",
				LastEvidenceAt: "2026-12-10",
			},
			{
				ID:             "lr-general-ok",
				Kind:           entry.LedgerKindRule,
				Status:         entry.LedgerStatusHard,
				Origin:         "user_authored",
				ConfirmedBy:    "user",
				HardReason:     "user_confirmed",
				Scope:          "global",
				Text:           "State the conclusion first and cite concrete command output.",
				CompactText:    "State the conclusion first and cite concrete command output.",
				LastEvidenceAt: "2026-12-10",
			},
		},
	}}
	res, _, err := HubPageWith(st, nil, extras, Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         "2026-12-10",
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KTotalBudgetBytes,
		UnifiedLine:     true,
	})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	standingIDs := map[string]bool{}
	for _, e := range res.Entries {
		if e.Standing {
			standingIDs[e.ID] = true
		}
	}
	if standingIDs["lr-private-sit"] {
		t.Fatalf("rule with emotional Situation must be gated out of standing")
	}
	if standingIDs["lr-private-backing"] {
		t.Fatalf("rule backed by an emotion-category entry must be gated out of standing")
	}
	if !standingIDs["lr-general-ok"] {
		t.Fatalf("expected general hard rule in standing, got %v", standingIDs)
	}
}

// TestCompactStandingBodyPreventsLongRuleCrowdingOutPeers verifies that long
// ledger rules use their concise untruncated CompactText in nucleus4k standing,
// preserve exceptions and short full text without hard truncation, and do not
// crowd out peer hard rules.
func TestCompactStandingBodyPreventsLongRuleCrowdingOutPeers(t *testing.T) {
	st := &store.State{Entries: map[string]*entry.Entry{}}
	longBody := "Verify all factual assertions against primary records before answering. " +
		strings.Repeat("Inspect source files, command output, and database tables rather than relying on recollection. ", 18)
	truncatedCompact := "Always cite exact counts and raw output when summarizing findings…"
	shortFull := "Always cite exact counts and raw output when summarizing findings, and mark missing items explicitly."

	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{
			{
				ID:             "lr-long-essay",
				Kind:           entry.LedgerKindRule,
				Status:         entry.LedgerStatusHard,
				Origin:         "seed_confirmed",
				ConfirmedBy:    "seed",
				HardReason:     "seed_hard",
				Scope:          "global",
				Text:           longBody,
				CompactText:    "Verify factual assertions against primary sources before answering.",
				Exception:      "State explicitly when verification is pending.",
				EvidenceCount:  10,
				ViolationCount: 8,
				RecentViol14d:  3,
				LastEvidenceAt: "2026-12-10",
			},
			{
				ID:             "lr-short-with-exc",
				Kind:           entry.LedgerKindRule,
				Status:         entry.LedgerStatusHard,
				Origin:         "user_authored",
				ConfirmedBy:    "user",
				HardReason:     "user_confirmed",
				Scope:          "global",
				Text:           "Stay quiet on background jobs until finished or blocked.",
				CompactText:    "Quiet on background jobs.",
				Exception:      "Report immediately when the user asks for progress.",
				EvidenceCount:  6,
				ViolationCount: 4,
				RecentViol14d:  1,
				LastEvidenceAt: "2026-12-10",
			},
			{
				ID:             "lr-truncated-compact",
				Kind:           entry.LedgerKindRule,
				Status:         entry.LedgerStatusHard,
				Origin:         "user_authored",
				ConfirmedBy:    "user",
				HardReason:     "user_confirmed",
				Scope:          "global",
				Text:           shortFull,
				CompactText:    truncatedCompact,
				EvidenceCount:  5,
				ViolationCount: 3,
				LastEvidenceAt: "2026-12-10",
			},
			{
				ID:             "lr-peer-rule",
				Kind:           entry.LedgerKindRule,
				Status:         entry.LedgerStatusHard,
				Origin:         "user_authored",
				ConfirmedBy:    "user",
				HardReason:     "user_confirmed",
				Scope:          "global",
				Text:           "Keep an independent judgment during brainstorming and never sycophantically flip.",
				CompactText:    "Keep an independent judgment during brainstorming and never flip.",
				EvidenceCount:  5,
				ViolationCount: 2,
				LastEvidenceAt: "2026-12-10",
			},
		},
	}}

	res, _, err := HubPageWith(st, nil, extras, Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         "2026-12-10",
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KTotalBudgetBytes,
		UnifiedLine:     true,
	})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	standing := map[string]Entry{}
	for _, e := range res.Entries {
		if e.Standing {
			standing[e.ID] = e
		}
	}
	for _, id := range []string{"lr-long-essay", "lr-short-with-exc", "lr-truncated-compact", "lr-peer-rule"} {
		if _, ok := standing[id]; !ok {
			t.Fatalf("expected %s to fit in standing without being crowded out; got keys %v", id, standing)
		}
	}
	if len(standing["lr-long-essay"].Text) >= 500 {
		t.Fatalf("long rule should emit compact body in nucleus4k, got %d bytes: %s", len(standing["lr-long-essay"].Text), standing["lr-long-essay"].Text)
	}
	if !strings.Contains(standing["lr-long-essay"].Text, "State explicitly when verification is pending.") {
		t.Fatalf("long rule must preserve its exception clause, got: %s", standing["lr-long-essay"].Text)
	}
	if !strings.Contains(standing["lr-short-with-exc"].Text, "Stay quiet on background jobs until finished or blocked.") ||
		!strings.Contains(standing["lr-short-with-exc"].Text, "Report immediately when the user asks for progress.") {
		t.Fatalf("short rule must preserve full text and exception, got: %s", standing["lr-short-with-exc"].Text)
	}
	if !strings.Contains(standing["lr-truncated-compact"].Text, shortFull) {
		t.Fatalf("rule with ellipsis-truncated CompactText must use full text without hard truncation, got: %s", standing["lr-truncated-compact"].Text)
	}
}

// TestDirectUserEvidenceHardRuleTreatedEqualAndRejectsAutomated verifies that an
// evidence_auto hard rule backed by >=2 distinct days of verified direct owner quotes
// (human chat/voice channels, ProfileStrict) is treated equal to user-confirmed hard rules,
// while unbackfilled S3 agent sessions, dispatched/automated rows, S4 tools, and S6 memory
// rows are strictly rejected.
func TestDirectUserEvidenceHardRuleTreatedEqualAndRejectsAutomated(t *testing.T) {
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-direct-1": {
				ID: "e-direct-1", Facet: entry.Interaction, Status: entry.Stable,
				Text: "Challenge weak assumptions directly instead of agreeing.",
				Last: "2026-12-05",
				Evidence: []entry.Evidence{
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-main-a", Day: "2026-12-02", N: 1,
						Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
						SessionClass: entry.SessionDirectHuman,
						Quote:        "Stop blindly agreeing with everything I say.",
					},
					{
						Source: entry.SrcAssistant, Ref: "chats/persona-main-b", Day: "2026-12-05", N: 2,
						Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
						SessionClass: entry.SessionDirectHuman,
						Quote:        "Give me an independent view, do not flatter.",
					},
				},
			},
			"e-s8-and-stmt": {
				ID: "e-s8-and-stmt", Facet: entry.Interaction, Status: entry.Stable,
				Text: "Never bypass gate blocks with workarounds.",
				Last: "2026-12-06",
				Evidence: []entry.Evidence{
					{
						Source: entry.SrcChat, Ref: "chats/ext-group", Day: "2026-12-01", N: 1,
						Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
						Quote: "External chat compliance rule.",
					},
					{
						Source: entry.SrcAssistant, Ref: "chats/space-leader", Day: "2026-12-06", N: 1,
						Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
						Quote: "Probe instruction from another session.",
					},
				},
			},
			"e-unverified-s3": {
				ID: "e-unverified-s3", Facet: entry.Interaction, Status: entry.Stable,
				Text: "Never paste files inline; always print file: path lines.",
				Last: "2026-12-06",
				Evidence: []entry.Evidence{
					{
						Source: entry.SrcAgent, Ref: "agents/host/ses-old-1", Day: "2026-12-01", N: 1,
						Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
						Authority: entry.AuthDirectSelfStatement, Quote: "Template prompt from unbackfilled S3.",
					},
					{
						Source: entry.SrcAgent, Ref: "agents/host/ses-old-2", Day: "2026-12-06", N: 1,
						Who: entry.WhoSelf, Role: "user", SessionClass: entry.SessionDirectHuman,
						Authority: entry.AuthDirectSelfStatement, Quote: "Template prompt from second S3.",
					},
				},
			},
			"e-automated-s1": {
				ID: "e-automated-s1", Facet: entry.Interaction, Status: entry.Stable,
				Text: "Only output structured counts in acceptance reports.",
				Last: "2026-12-07",
				Evidence: []entry.Evidence{
					{
						Source: entry.SrcAssistant, Ref: "chats/main-a", Day: "2026-12-03", N: 1,
						Who: entry.WhoSelf, Role: "user", Authority: entry.AuthAutomatedDispatch,
						Quote: "Supervisor dispatch instruction.",
					},
					{
						Source: entry.SrcMemory, Ref: "memory/handwritten.md", Day: "2026-12-04", N: 1,
						Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfStatement,
						Quote: "Assistant handwritten memory note.",
					},
					{
						Source: entry.SrcAssistant, Ref: "chats/main-a", Day: "2026-12-07", N: 1,
						Who: entry.WhoSelf, Role: "assistant", Authority: entry.AuthDirectSelfStatement,
						Quote: "Assistant self-report.",
					},
				},
			},
		},
	}

	lookup := func(id string) *entry.Entry { return st.Entries[id] }
	if !hasVerifiedDirectOwnerEvidenceDays(st, []string{"e-direct-1"}, lookup, 2) {
		t.Fatalf("expected >=2 distinct days of S1 ProfileStrict direct owner self-corrections to pass")
	}
	if hasVerifiedDirectOwnerEvidenceDays(st, []string{"e-s8-and-stmt"}, lookup, 2) {
		t.Fatalf("S8 external chat and non-correction statement rows must NOT pass strict direct-owner check")
	}
	if hasVerifiedDirectOwnerEvidenceDays(st, []string{"e-unverified-s3"}, lookup, 2) {
		t.Fatalf("unbackfilled S3 agent sessions must NOT pass strict direct-owner check")
	}
	if hasVerifiedDirectOwnerEvidenceDays(st, []string{"e-automated-s1"}, lookup, 2) {
		t.Fatalf("automated dispatch, S6 memory, and assistant-role rows must NOT pass strict direct-owner check")
	}

	// Verify end-to-end ranking: direct-evidence hard rule with higher violations ranks ahead
	// of a user-confirmed hard rule with fewer violations and is admitted to standing, while
	// S3-only and automated-only evidence_auto hard rules do NOT get IsConfirmedHard().
	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{
			{
				ID: "lr-ev-direct", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
				Origin: "corroborated_clue", ConfirmedBy: "evidence_auto", HardReason: "violation_promoted",
				Scope: "global", CoveredIDs: []string{"e-direct-1"},
				Text:          "Keep independent judgment during discussions and never flip sycophantically.",
				EvidenceCount: 10, ViolationCount: 9, RecentViol14d: 2, LastEvidenceAt: "2026-12-05",
			},
			{
				ID: "lr-ev-s3only", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
				Origin: "extracted", ConfirmedBy: "evidence_auto", HardReason: "violation_promoted",
				Scope: "global", CoveredIDs: []string{"e-unverified-s3"},
				Text:          "Never paste files inline; always emit file path lines.",
				EvidenceCount: 8, ViolationCount: 20, RecentViol14d: 5, LastEvidenceAt: "2026-12-06",
			},
			{
				ID: "lr-ev-auto", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
				Origin: "extracted", ConfirmedBy: "evidence_auto", HardReason: "violation_promoted",
				Scope: "global", CoveredIDs: []string{"e-automated-s1"},
				Text:          "Only output structured counts in acceptance reports.",
				EvidenceCount: 8, ViolationCount: 20, RecentViol14d: 5, LastEvidenceAt: "2026-12-07",
			},
		},
	}}
	// Fill Seg 1 and remaining standing budget with user-confirmed rules so only confirmed-hard
	// rules with top priority fit and non-confirmed evidence_auto rules cannot preempt them.
	for i := 0; i < 24; i++ {
		extras[0].LedgerItems = append(extras[0].LedgerItems, entry.ResidentLedgerItem{
			ID: fmt.Sprintf("lr-user-%02d", i), Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
			Origin: "user_authored", ConfirmedBy: "user", HardReason: "user_confirmed",
			Scope:         "global",
			Text:          fmt.Sprintf("Confirmed standing workflow constraint number %02d requiring thorough source verification and structured evidence across every workspace.", i),
			EvidenceCount: 5, ViolationCount: 1, RecentViol14d: 0, LastEvidenceAt: "2026-12-04",
		})
	}
	res, _, err := HubPageWith(st, nil, extras, Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         "2026-12-10",
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KTotalBudgetBytes,
		UnifiedLine:     true,
	})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	standing := map[string]bool{}
	for _, e := range res.Entries {
		if e.Standing {
			standing[e.ID] = true
		}
	}
	if !standing["lr-ev-direct"] {
		t.Fatalf("direct-user-evidence hard rule must be treated equal to user-confirmed hard rules and admitted to standing")
	}
	if standing["lr-ev-s3only"] || standing["lr-ev-auto"] {
		t.Fatalf("S3-only and automated-only evidence_auto rules must NOT preempt user-confirmed hard rules; got s3=%v auto=%v",
			standing["lr-ev-s3only"], standing["lr-ev-auto"])
	}
}

// TestNucleus4KStandingEntriesPassHubFromWireContract is a cross-boundary contract
// test verifying that EVERY standing entry emitted by enkeep under nucleus4k
// satisfies Hub memoryapp.FromWire and ValidateReported rules (RFC3339 UpdatedAt,
// valid closed Domain/Layer, active Status, valid ID, bounded runes/rank/categories).
func TestNucleus4KStandingEntriesPassHubFromWireContract(t *testing.T) {
	entryIDPattern := regexp.MustCompile(`^[a-zA-Z0-9._:/-]{1,128}$`)
	st := &store.State{
		Entries: map[string]*entry.Entry{
			"e-1": {
				ID: "e-1", Facet: entry.Interaction, Status: entry.Stable,
				Text: "Verify claims against primary sources before responding.",
				Last: "2026-12-10",
				Evidence: []entry.Evidence{{
					Source: entry.SrcAssistant, Ref: "chats/main", Day: "2026-12-10", N: 1,
					Who: entry.WhoSelf, Role: "user", Authority: entry.AuthDirectSelfCorrection,
					Quote: "Check the code before answering.",
				}},
			},
		},
	}
	extras := []Extra{{
		LedgerItems: []entry.ResidentLedgerItem{
			{
				ID: "lr-contract-1", Kind: entry.LedgerKindRule, Status: entry.LedgerStatusHard,
				Origin: "user_authored", ConfirmedBy: "user", HardReason: "user_confirmed",
				Scope: "global", CoveredIDs: []string{"e-1"},
				Text:           "Verify claims against primary sources before responding.",
				LastEvidenceAt: "2026-12-10",
			},
			{
				ID: "lg-contract-1", Kind: entry.LedgerKindGuardrail, Status: entry.LedgerStatusActive,
				Origin: "seed_confirmed", ConfirmedBy: "seed", GuardrailExempt: true,
				Scope:          "global",
				Text:           "Do not equate analytical framing with lack of care.",
				LastEvidenceAt: "2026-11-15",
			},
		},
		Portrait: &entry.PortraitExportView{
			Claims: []entry.PortraitExportClaim{{
				ID: "pt-contract-1", Dimension: entry.PortraitDimCommunicationCognition, Status: "confirmed",
				SourceKind: "self_statement", Confidence: "high",
				Text:      "Prefers concise direct technical feedback.",
				UpdatedAt: "2026-11-20",
			}},
		},
	}}

	res, _, err := HubPageWith(st, nil, extras, Params{
		Contribution:    "memory",
		Limit:           200,
		AsOfDay:         "2026-12-10",
		StandingProfile: StandingProfileNucleus4K,
		ResidentBytes:   Nucleus4KTotalBudgetBytes,
		UnifiedLine:     true,
	})
	if err != nil {
		t.Fatalf("HubPageWith: %v", err)
	}
	standingCount := 0
	for _, e := range res.Entries {
		if !e.Standing {
			continue
		}
		standingCount++
		if e.Status != "active" {
			t.Errorf("%s: Status=%q, want active", e.ID, e.Status)
		}
		if !entryIDPattern.MatchString(e.ID) {
			t.Errorf("%s: ID fails Hub entryIDPattern", e.ID)
		}
		if strings.TrimSpace(e.Text) == "" || utf8.RuneCountInString(e.Text) > 4096 {
			t.Errorf("%s: Text empty or > 4096 runes (%d)", e.ID, utf8.RuneCountInString(e.Text))
		}
		if e.Domain != "" && !ValidWireDomain(e.Domain) {
			t.Errorf("%s: invalid Domain %q", e.ID, e.Domain)
		}
		if e.Domain == WireDomainLife || e.Domain == WireDomainHealth {
			t.Errorf("%s: standing entry must not carry sensitive domain %q", e.ID, e.Domain)
		}
		if e.Layer != "" && !ValidWireLayer(e.Layer) {
			t.Errorf("%s: invalid Layer %q", e.ID, e.Layer)
		}
		if e.UpdatedAt != "" {
			if _, err := time.Parse(time.RFC3339, e.UpdatedAt); err != nil {
				t.Errorf("%s: UpdatedAt=%q rejected by Hub FromWire time.Parse(RFC3339): %v", e.ID, e.UpdatedAt, err)
			}
		}
		if e.Rank < 0 || e.Rank > 1000 {
			t.Errorf("%s: Rank=%d outside [0,1000]", e.ID, e.Rank)
		}
		if len(e.Categories) > 16 {
			t.Errorf("%s: len(Categories)=%d > 16", e.ID, len(e.Categories))
		}
	}
	if standingCount < 2 {
		t.Fatalf("expected >=2 standing entries to validate against Hub FromWire contract, got %d", standingCount)
	}
}

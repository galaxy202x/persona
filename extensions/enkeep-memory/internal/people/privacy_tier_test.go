package people

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
)

func TestExportPersonPortraitWithPrivacy_O5_Commitments_Pending_UnbackedAdvice(t *testing.T) {
	tiers := map[string]entry.PrivacyTier{
		"p-work-fact":  entry.PrivacyWorkOrGeneral,
		"p-life-eval":  entry.PrivacyOwnerLife,
		"p-health-inf": entry.PrivacyOwnerHealth,
		"p-life-comm":  entry.PrivacyOwnerLife,
		"p-health-c":   entry.PrivacyOwnerHealth,
	}
	lookup := func(id string) (entry.PrivacyTier, entry.SourceKind) {
		if t, ok := tiers[id]; ok {
			return t, entry.SourceNormal
		}
		return entry.PrivacyUnset, entry.SourceMissing
	}

	card := &Card{
		Person: "person:alex",
		Name:   "Alex",
		Parts: map[string][]Line{
			SecFacts: {
				{ID: "p-work-fact", Text: "Tech lead on storage engine", Last: "2026-12-20"},
				// Bug #3: Pending line must NOT pollute FactPrivacyTier, while EvidenceIDs stays identical to ExportPersonPortrait.
				{ID: "p-health-inf", Text: "Pending unconfirmed health rumor", Last: "2026-12-20", Pending: true},
			},
			SecUserEval: {{ID: "p-life-eval", Text: "Private personal remark", Last: "2026-12-20", UserEdited: true}},
			SecInferred: {{ID: "p-health-inf", Text: "Health-related personal note", Last: "2026-12-20", Evidence: 1}},
			SecCommitments: {
				// Bug #3: completed commitment (Done != "") must NOT pollute FactPrivacyTier.
				{ID: "p-health-c", Text: "Old completed health errand", Last: "2026-12-19", Commitment: &entry.Commitment{What: "errand", Done: "2026-12-20"}},
			},
		},
	}

	base := ExportPersonPortrait(card, "en")
	if base.FactPrivacyTier != entry.PrivacyOwnerLife || base.PrivatePrivacyTier != entry.PrivacyOwnerLife {
		t.Fatalf("nil-lookup ExportPersonPortrait = (%q, %q), want (owner_life, owner_life)", base.FactPrivacyTier, base.PrivatePrivacyTier)
	}
	got := ExportPersonPortraitWithPrivacy(card, "en", lookup)

	// O5 + Bug #3: pending fact and completed commitment do NOT taint FactPrivacyTier; PrivatePrivacyTier gets health.
	if got.FactPrivacyTier != entry.PrivacyWorkOrGeneral {
		t.Fatalf("O5 FactPrivacyTier = %q, want %q", got.FactPrivacyTier, entry.PrivacyWorkOrGeneral)
	}
	if got.PrivatePrivacyTier != entry.PrivacyOwnerHealth {
		t.Fatalf("O5 PrivatePrivacyTier = %q, want %q", got.PrivatePrivacyTier, entry.PrivacyOwnerHealth)
	}

	// Clearing json:"-" tier fields leaves struct identical (including EvidenceIDs!) to ExportPersonPortrait.
	gotCopy, baseCopy := got, base
	gotCopy.FactPrivacyTier, gotCopy.PrivatePrivacyTier = "", ""
	baseCopy.FactPrivacyTier, baseCopy.PrivatePrivacyTier = "", ""
	if !reflect.DeepEqual(gotCopy, baseCopy) {
		t.Fatalf("ExportPersonPortraitWithPrivacy altered export fields:\n got=%+v\nwant=%+v", gotCopy, baseCopy)
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatalf("json.Marshal: %v", err)
	}
	if strings.Contains(string(raw), "privacy_tier") || strings.Contains(string(raw), "PrivacyTier") {
		t.Fatalf("PersonPortraitExport JSON must omit privacy tiers: %s", string(raw))
	}

	// Missing test #3: active SecCommitments (Done == "") DOES elevate FactPrivacyTier.
	activeCommCard := &Card{
		Person: "person:comm",
		Name:   "Sam",
		Parts: map[string][]Line{
			SecFacts:       {{ID: "p-work-fact", Text: "Ops engineer", Last: "2026-12-20"}},
			SecCommitments: {{ID: "p-life-comm", Text: "Dinner invite", Last: "2026-12-20", Commitment: &entry.Commitment{What: "dinner"}}},
		},
	}
	if gotComm := ExportPersonPortraitWithPrivacy(activeCommCard, "en", lookup); gotComm.FactPrivacyTier != entry.PrivacyOwnerLife {
		t.Fatalf("active life commitment FactPrivacyTier = %q, want %q", gotComm.FactPrivacyTier, entry.PrivacyOwnerLife)
	}

	// Bug #2: non-empty Advice with empty AdviceID fails closed to owner_life.
	unbackedAdviceCard := &Card{
		Person: "person:adv",
		Name:   "Pat",
		Advice: "Prefer async updates before noon",
		Parts: map[string][]Line{
			SecFacts: {{ID: "p-work-fact", Text: "Backend engineer", Last: "2026-12-20"}},
		},
	}
	if gotAdv := ExportPersonPortraitWithPrivacy(unbackedAdviceCard, "en", lookup); gotAdv.FactPrivacyTier != entry.PrivacyOwnerLife {
		t.Fatalf("unbacked Advice FactPrivacyTier = %q, want %q", gotAdv.FactPrivacyTier, entry.PrivacyOwnerLife)
	}

	// Private channel never drops below owner_life even when backed by work entries.
	workOnlyCard := &Card{
		Person: "person:jordan",
		Name:   "Jordan",
		Parts: map[string][]Line{
			SecFacts:    {{ID: "p-work-fact", Text: "Backend engineer", Last: "2026-12-20"}},
			SecUserEval: {{ID: "p-work-fact", Text: "Personal impression", Last: "2026-12-20", UserEdited: true}},
		},
	}
	if gotWork := ExportPersonPortraitWithPrivacy(workOnlyCard, "en", lookup); gotWork.FactPrivacyTier != entry.PrivacyWorkOrGeneral || gotWork.PrivatePrivacyTier != entry.PrivacyOwnerLife {
		t.Fatalf("workOnlyCard tiers = (%q, %q), want (work_or_general, owner_life)", gotWork.FactPrivacyTier, gotWork.PrivatePrivacyTier)
	}

	// Group 4 + R2-MF-3: PortraitSummaryID health elevates PrivatePrivacyTier while Facts stay work.
	summaryHealthCard := &Card{
		Person:            "person:sum-health",
		Name:              "Riley",
		PortraitSummaryID: "p-health-inf",
		Parts: map[string][]Line{
			SecFacts: {{ID: "p-work-fact", Text: "Backend engineer", Last: "2026-12-20"}},
		},
	}
	if got := ExportPersonPortraitWithPrivacy(summaryHealthCard, "en", lookup); got.FactPrivacyTier != entry.PrivacyWorkOrGeneral || got.PrivatePrivacyTier != entry.PrivacyOwnerHealth {
		t.Fatalf("PortraitSummaryID health tiers = (%q, %q), want (work_or_general, owner_health)", got.FactPrivacyTier, got.PrivatePrivacyTier)
	}

	// R2-MF-3: Pending reported fact written into ReportedMentions must elevate PrivatePrivacyTier to health.
	pendingReportedCard := &Card{
		Person: "person:pend-rep",
		Name:   "Casey",
		Parts: map[string][]Line{
			SecFacts: {
				{ID: "p-work-fact", Text: "Tech lead", Last: "2026-12-20"},
				{ID: "p-health-inf", Text: "Hospital visit rumor", Last: "2026-12-20", Pending: true, Reported: 1, ReportedBy: []string{"Bob"}},
			},
		},
	}
	if got := ExportPersonPortraitWithPrivacy(pendingReportedCard, "en", lookup); len(got.ReportedMentions) != 1 || got.FactPrivacyTier != entry.PrivacyWorkOrGeneral || got.PrivatePrivacyTier != entry.PrivacyOwnerHealth {
		t.Fatalf("pending reported health = (mentions=%d, fact=%q, priv=%q), want (1, work_or_general, owner_health)", len(got.ReportedMentions), got.FactPrivacyTier, got.PrivatePrivacyTier)
	}

	// R2-MF-3: Completed reported commitment written into ReportedMentions must elevate PrivatePrivacyTier to health.
	doneReportedCommCard := &Card{
		Person: "person:done-rep",
		Name:   "Morgan",
		Parts: map[string][]Line{
			SecFacts: {{ID: "p-work-fact", Text: "Ops lead", Last: "2026-12-20"}},
			SecCommitments: {{
				ID: "p-health-c", Text: "Clinic pickup", Last: "2026-12-19",
				Reported: 1, ReportedBy: []string{"Bob"},
				Commitment: &entry.Commitment{What: "clinic pickup", Done: "2026-12-20"},
			}},
		},
	}
	if got := ExportPersonPortraitWithPrivacy(doneReportedCommCard, "en", lookup); len(got.ReportedMentions) != 1 || got.FactPrivacyTier != entry.PrivacyWorkOrGeneral || got.PrivatePrivacyTier != entry.PrivacyOwnerHealth {
		t.Fatalf("completed reported health commitment = (mentions=%d, fact=%q, priv=%q), want (1, work_or_general, owner_health)", len(got.ReportedMentions), got.FactPrivacyTier, got.PrivatePrivacyTier)
	}

	// R2-MF-3: Unbacked fact/collab/commitment line (ID == "") alongside work fact must fail closed to owner_life.
	for name, parts := range map[string]map[string][]Line{
		"SecFacts": {SecFacts: {{ID: "p-work-fact", Text: "Backend"}, {ID: "", Text: "Unbacked fact"}}},
		"SecCollab": {
			SecFacts:  {{ID: "p-work-fact", Text: "Backend"}},
			SecCollab: {{ID: "", Text: "Unbacked collab fact"}},
		},
		"SecCommitments": {
			SecFacts:       {{ID: "p-work-fact", Text: "Backend"}},
			SecCommitments: {{ID: "", Text: "Unbacked promise", Commitment: &entry.Commitment{What: "deliver doc"}}},
		},
	} {
		c := &Card{Person: "person:unbacked-" + name, Name: name, Parts: parts}
		if got := ExportPersonPortraitWithPrivacy(c, "en", lookup); got.FactPrivacyTier != entry.PrivacyOwnerLife {
			t.Fatalf("unbacked %s FactPrivacyTier = %q, want owner_life", name, got.FactPrivacyTier)
		}
	}
}

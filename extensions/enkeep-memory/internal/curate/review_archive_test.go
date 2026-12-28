package curate

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestReviewArchiveCorroboration(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	add := func(day string) *store.Proposal {
		return c.propose("pin_fact", "Title", "", "fact/example", Change{}, nil, []store.Evidence{{Day: day}}, "")
	}
	p := add("2026-10-01")
	p.Created = "2026-10-02"
	c.St.Lock()
	defer c.St.Unlock()
	before := c.St.ReadProjection(c.now())
	archive := ReviewArchive("2026-10-31")
	if !archive.Proposal(before.Proposal(p.ID)) {
		t.Fatal("old suggestion still visible")
	}
	add("2026-11-08")
	got := add("2026-10-03")
	if archive.Proposal(got) || !archive.Proposal(before.Proposal(p.ID)) {
		t.Fatal("fresh evidence must revive only the writable proposal")
	}
	raw, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	var saved struct {
		LastEvidenceAt string `json:"last_evidence_at"`
	}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	if len(c.St.S.Proposals) != 1 || saved.LastEvidenceAt != "2026-11-08" {
		t.Fatalf("deduplicated suggestion last evidence = %q, want 2026-11-08", saved.LastEvidenceAt)
	}
}

func TestReviewArchiveProtectsOwnerDecisions(t *testing.T) {
	archive := ReviewArchive("2026-11-01")
	for _, r := range []ledger.LedgerRule{
		{Status: ledger.StatusActive}, {Status: ledger.StatusHard}, {Status: ledger.StatusDemoted},
		{Status: ledger.StatusRetired}, {Status: ledger.StatusProposed, ConfirmedBy: "user"},
		{Status: ledger.StatusProposed, Origin: ledger.OriginSeedConfirmed},
		{Status: ledger.StatusProposed, Origin: ledger.OriginUserAuthored},
		{Status: ledger.StatusProposed, UserEdited: true},
	} {
		r.FirstSeen = "2026-10-01"
		if archive.Rule(&r) {
			t.Errorf("archived protected rule %+v", r)
		}
	}
	for _, status := range []string{"accepted", "blocked", "later", "held", "rejected", "auto", "expired"} {
		if archive.Proposal(&store.Proposal{Status: status, Created: "2026-10-01"}) {
			t.Errorf("archived %s", status)
		}
	}
	for _, day := range []string{"", "2026-02-30", "2026-11-02"} {
		if archive.Proposal(&store.Proposal{Status: "pending", Created: day}) || archive.Rule(&ledger.LedgerRule{Status: ledger.StatusProposed, FirstSeen: day}) {
			t.Errorf("archived missing, invalid or recent date %q", day)
		}
	}
}

func TestReviewArchiveKeepsBatchReversible(t *testing.T) {
	c, _ := newCurator(t, nil, "review")
	p := batchTestProposal(t, c, "K-1")
	p.Created, p.Shown = "2026-10-01", "2026-10-02"
	specs := []BatchSpec{{ID: p.ID, Fingerprint: ProposalFingerprint(p)}}
	c.UpdateConfig(func(cfg *Config) { cfg.ReviewArchiveThrough = "2026-10-31" })
	if got := c.DecideBatch(t.Context(), "reject", specs); got[0].Outcome == BatchApplied {
		t.Fatal("old confirmation decided an archived proposal")
	}
	if n := c.expire(); n != 0 || p.Status != "pending" {
		t.Fatal("archive must survive expiry without a decision")
	}
	c.UpdateConfig(func(cfg *Config) { cfg.ReviewArchiveThrough = "" })
	if got := c.DecideBatch(t.Context(), "reject", specs); got[0].Outcome != BatchApplied {
		t.Fatalf("undo did not restore review: %+v", got)
	}
}

func TestReviewArchiveConfig(t *testing.T) {
	for _, raw := range []string{`{"review_archive_days":-1}`, `{"review_archive_days":3651}`, `{"review_archive_through":"2026-02-29"}`} {
		if _, err := ParseConfig([]byte(raw)); err == nil {
			t.Errorf("accepted invalid config %s", raw)
		}
	}
	c, _ := newCurator(t, nil, "review")
	c.UpdateConfig(func(cfg *Config) { cfg.ReviewArchiveThrough = "2026-10-30"; cfg.ReviewArchiveDays = 14 })
	if got := c.ReviewArchive(); got != "2026-10-30" {
		t.Fatalf("combined cutoff=%s", got)
	}
	c.St.S.Proposals = []*store.Proposal{{ID: "K-1", Kind: "portrait_fact", Status: "pending", Created: "2026-10-29"}}
	if len(c.HighLeveragePending(5)) != 0 {
		t.Fatal("archived suggestion entered weekly review")
	}
}

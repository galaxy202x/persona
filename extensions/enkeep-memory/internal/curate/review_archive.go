package curate

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// ReviewArchive is an inclusive cutoff for the review queue. The zero value
// leaves everything visible. Archiving never records an owner decision.
type ReviewArchive string

func (c *Curator) ReviewArchive() ReviewArchive {
	cfg := c.Config()
	through := cfg.ReviewArchiveThrough
	if cfg.ReviewArchiveDays > 0 {
		rolling := c.now().In(c.loc()).AddDate(0, 0, -cfg.ReviewArchiveDays).Format(time.DateOnly)
		through = max(through, rolling)
	}
	return ReviewArchive(through)
}

func (a ReviewArchive) includes(day string) bool {
	if day == "" || day > string(a) {
		return false
	}
	_, err := time.Parse(time.DateOnly, day)
	return err == nil
}

func (a ReviewArchive) Rule(r *ledger.LedgerRule) bool {
	if a == "" || r == nil || r.Status != ledger.StatusProposed || r.MergedInto != "" || r.UserEdited ||
		r.ConfirmedBy != "" || r.ConfirmedAt != "" || r.Origin == ledger.OriginUserAuthored || r.Origin == ledger.OriginSeedConfirmed {
		return false
	}
	return a.includes(max(r.FirstSeen, r.LastEvidenceAt))
}

func (a ReviewArchive) Proposal(p *store.Proposal) bool {
	if a == "" || p == nil || p.Status != "pending" {
		return false
	}
	// Older records only carry the creation date and the original citations.
	return a.includes(max(p.Created, p.LastEvidenceAt, store.EvidenceDay(p.Evidence)))
}

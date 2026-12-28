package main

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/ledger"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestReviewArchive(t *testing.T) {
	a := v4App(t)
	a.c.Now = func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) }
	a.openLedger(a.c.St.Dir)
	if err := a.led.Update(func(ls *ledger.State) (bool, error) {
		ls.Rules["lr-old"] = &ledger.LedgerRule{ID: "lr-old", Kind: ledger.KindRule, Text: "Old proposal", Status: ledger.StatusProposed, FirstSeen: "2026-12-06"}
		ls.Rules["lr-live"] = &ledger.LedgerRule{ID: "lr-live", Kind: ledger.KindRule, Text: "Recent proposal", Status: ledger.StatusProposed, FirstSeen: "2026-11-01", LastEvidenceAt: "2026-12-07"}
		ls.Rules["lr-kept"] = &ledger.LedgerRule{ID: "lr-kept", Kind: ledger.KindRule, Text: "Owner decision", Status: ledger.StatusActive, ConfirmedBy: "user", FirstSeen: "2026-11-01"}
		return true, nil
	}); err != nil {
		t.Fatal(err)
	}
	a.c.St.S.Proposals = []*store.Proposal{
		{ID: "K-old", Kind: "pin_fact", Status: "pending", Created: "2026-12-06"},
		{ID: "K-fresh", Kind: "pin_fact", Status: "pending", Created: "2026-11-01", Evidence: []store.Evidence{{Day: "2026-12-07"}}},
		{ID: "K-priority", Kind: "portrait_fact", Status: "pending", Created: "2026-11-01"},
		{ID: "K-later", Kind: "pin_fact", Status: "later", Created: "2026-11-01"},
	}
	check := func(archived bool) {
		t.Helper()
		g := a.currentGroups()
		normal, priority := 2, 1
		if archived {
			normal, priority = 1, 0
		}
		if len(g.Normal) != normal || len(g.Priority) != priority || len(g.Later) != 1 || g.Normal[normal-1].ID != "K-fresh" {
			t.Errorf("archive=%t: normal=%d priority=%d later=%d", archived, len(g.Normal), len(g.Priority), len(g.Later))
		}
		_, raw := render(t, a, page{Tab: tabStart, Open: "ledger"}, "en")
		if strings.Contains(raw, "open:lr:lr-old") == archived || !strings.Contains(raw, "open:lr:lr-live") || !strings.Contains(raw, "open:lr:lr-kept") {
			t.Errorf("archive=%t: unexpected ledger rows", archived)
		}
	}
	check(false)
	for _, cfg := range []string{`{"review_archive_days":14}`, `{"review_archive_through":"2026-12-06"}`} {
		if err := a.UpdateConfig([]byte(cfg)); err != nil {
			t.Fatal(err)
		}
		check(true)
		if err := a.UpdateConfig([]byte("{}")); err != nil {
			t.Fatal(err)
		}
		check(false)
	}
}

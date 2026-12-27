package travel

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/settle"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const MaxAssignments = 20

type LedgerSetup struct {
	Names   []string `json:"names"`
	Places  *int     `json:"places"`
	Locale  string   `json:"locale,omitempty"`
	Visible bool     `json:"visible_in_costs,omitempty"`
}

type ExpenseEdit struct {
	PlanID string `json:"plan_id"`
	settle.Rule
}

type LedgerEdit struct {
	Setup       *LedgerSetup    `json:"setup,omitempty"`
	Travelers   *TravelerEdit   `json:"travelers,omitempty"`
	Assignments []ExpenseEdit   `json:"assignments,omitempty"`
	Repayment   *settle.Payment `json:"repayment,omitempty"`
	Void        int             `json:"void_payment,omitempty"`
	Visible     *bool           `json:"visible_in_costs,omitempty"`
}

type ExpenseChange struct {
	Before Expense `json:"before"`
	After  Expense `json:"after"`
}

type LedgerPreview struct {
	Before         CostSummary     `json:"before"`
	After          CostSummary     `json:"after"`
	Changes        []ExpenseChange `json:"changes,omitempty"`
	InstallsFields bool            `json:"installs_fields"`
	Roster         *RosterImpact   `json:"roster_impact,omitempty"`
	Token          string          `json:"preview"`
}

type LedgerReceipt struct {
	CostSummary
	Revision string        `json:"revision"`
	Adjusted int           `json:"adjusted_plans"`
	Roster   *RosterImpact `json:"roster_impact,omitempty"`
}

func (e LedgerEdit) valid() bool {
	n := 0
	for _, present := range []bool{e.Setup != nil, e.Travelers != nil, e.Assignments != nil, e.Repayment != nil, e.Void != 0, e.Visible != nil} {
		if present {
			n++
		}
	}
	return n == 1 && (e.Assignments == nil || len(e.Assignments) > 0 && len(e.Assignments) <= MaxAssignments)
}

func ledgerToken(revision string, change LedgerEdit) string {
	return digest("trip-expenses-v1", revision, change)
}

// Project edits onto a private copy of the space. The kernel's existing
// entity operations use copy-on-write and validate each candidate. Swapping
// the space only after all of them succeed keeps a bad batch atomic.
func (t *Trip) stageCosts(state ledgerSnapshot, change LedgerEdit, now time.Time) (*kernel.Space, Ledger, error) {
	if !change.valid() {
		return nil, Ledger{}, ErrLedgerChange
	}
	next := *t.space
	cfg := state.cfg
	history := state.payments
	if setup := change.Setup; setup != nil {
		if state.report.Configured {
			return nil, Ledger{}, ErrLedgerSetup
		}
		if setup.Places == nil {
			return nil, Ledger{}, settle.ErrGroup
		}
		switch setup.Locale {
		case "", "en", "zh-Hans", "ja":
		default:
			return nil, Ledger{}, ErrLedgerChange
		}
		cfg = savedGroup{TripID: t.record.ID, Unit: t.unit, Group: settle.Group{Names: setup.Names, Places: *setup.Places}, Visible: setup.Visible}
		if !cfg.Group.Valid() {
			return nil, Ledger{}, settle.ErrGroup
		}
		if err := t.installCosts(&next, setup.Locale, now); err != nil {
			return nil, Ledger{}, err
		}
	} else if !state.report.Configured {
		return nil, Ledger{}, ErrLedgerSetup
	}
	var err error
	switch {
	case change.Travelers != nil:
		cfg, err = t.reviseTravelers(&next, cfg, *change.Travelers, now)
	case change.Assignments != nil:
		if err := t.assignExpenses(&next, cfg, change.Assignments, now); err != nil {
			return nil, Ledger{}, err
		}
	case change.Repayment != nil:
		if !state.report.Ready {
			return nil, Ledger{}, ErrLedgerReview
		}
		history, err = cfg.Group.Record(state.charges, history, *change.Repayment)
	case change.Void != 0:
		history, err = settle.Void(history, change.Void)
	case change.Visible != nil:
		if cfg.Visible == *change.Visible {
			return nil, Ledger{}, ErrLedgerChange
		}
		cfg.Visible = *change.Visible
	}
	if err != nil {
		return nil, Ledger{}, err
	}
	if change.Assignments == nil {
		settings, err := encodeCost(cfg)
		if err != nil {
			return nil, Ledger{}, err
		}
		posted, err := encodeCost(journal(cfg, history))
		if err != nil {
			return nil, Ledger{}, err
		}
		if _, err := next.PutEntity(nil, kernel.EntityInput{ID: cfg.TripID, Values: map[string]any{ledgerField: settings, paymentsField: posted}}, now); err != nil {
			return nil, Ledger{}, err
		}
	}
	staged, err := Open(&next, t.record.ID)
	if err != nil {
		return nil, Ledger{}, err
	}
	after, err := staged.Expenses()
	if err != nil {
		return nil, Ledger{}, err
	}
	return &next, after, nil
}

func (t *Trip) assignExpenses(next *kernel.Space, cfg savedGroup, changes []ExpenseEdit, now time.Time) error {
	active := make(map[string]*kernel.Entity, len(t.plans))
	for _, e := range t.plans {
		active[e.ID] = e
	}
	changed := false
	for _, change := range changes {
		plan := active[change.PlanID]
		if plan == nil {
			return ErrLedgerChange
		}
		delete(active, change.PlanID)
		desired := savedAssignment{GroupID: cfg.ID(), PlanID: plan.ID, Price: decimal(plan, "cost")}
		switch change.Method {
		case "clear", "personal":
			if change.Payer != 0 || len(change.Shares) > 0 {
				return ErrLedgerChange
			}
			desired.Personal = true
		default:
			if _, err := cfg.Group.Split(desired.Price, change.Rule); err != nil {
				return err
			}
			desired.Rule = &change.Rule
		}
		var value any
		if change.Method != "clear" {
			raw, err := encodeCost(desired)
			if err != nil {
				return err
			}
			value = raw
		}
		if plan.Values[assignmentField] == value {
			continue
		}
		if _, err := next.PutEntity(nil, kernel.EntityInput{ID: plan.ID, Values: map[string]any{assignmentField: value}}, now); err != nil {
			return err
		}
		changed = true
	}
	if !changed {
		return ErrLedgerChange
	}
	return nil
}

func (t *Trip) PreviewCosts(change LedgerEdit, now time.Time) (LedgerPreview, error) {
	fresh, err := Open(t.space, t.record.ID)
	if err != nil {
		return LedgerPreview{}, err
	}
	state, err := fresh.ledger()
	if err != nil {
		return LedgerPreview{}, err
	}
	_, after, err := fresh.stageCosts(state, change, now)
	if err != nil {
		return LedgerPreview{}, err
	}
	preview := LedgerPreview{Before: state.report.CostSummary, After: after.CostSummary, Token: ledgerToken(state.report.Revision, change)}
	if change.Travelers != nil {
		preview.Roster = rosterImpact(state.report, after)
	}
	if preview.Token == "" {
		return LedgerPreview{}, ErrLedgerData
	}
	if change.Setup != nil {
		installed, err := fresh.costSchema()
		if err != nil {
			return LedgerPreview{}, err
		}
		preview.InstallsFields = !installed
	}
	for _, item := range change.Assignments {
		a, b := entryFor(state.report, item.PlanID), entryFor(after, item.PlanID)
		if a.PlanID == "" || b.PlanID == "" {
			return LedgerPreview{}, ErrLedgerChange
		}
		preview.Changes = append(preview.Changes, ExpenseChange{Before: a, After: b})
	}
	return preview, nil
}

func entryFor(ledger Ledger, id string) Expense {
	for _, entry := range ledger.Entries {
		if entry.PlanID == id {
			return entry
		}
	}
	return Expense{}
}

func (t *Trip) ApplyCosts(change LedgerEdit, preview string, now time.Time) (LedgerReceipt, error) {
	if preview == "" {
		return LedgerReceipt{}, ErrPreviewRequired
	}
	fresh, err := Open(t.space, t.record.ID)
	if err != nil {
		return LedgerReceipt{}, err
	}
	state, err := fresh.ledger()
	if err != nil {
		return LedgerReceipt{}, err
	}
	if ledgerToken(state.report.Revision, change) != preview {
		return LedgerReceipt{}, ErrStale
	}
	next, after, err := fresh.stageCosts(state, change, now)
	if err != nil {
		return LedgerReceipt{}, err
	}
	receipt := LedgerReceipt{CostSummary: after.CostSummary, Revision: after.Revision, Adjusted: len(change.Assignments)}
	if change.Travelers != nil {
		receipt.Roster = rosterImpact(state.report, after)
	}
	*t.space = *next
	return receipt, nil
}

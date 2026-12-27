package travel

import (
	"slices"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/settle"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

type ExpenseStatus string

const (
	Unassigned        ExpenseStatus = "unassigned"
	PriceMissing      ExpenseStatus = "missing_price"
	PriceChanged      ExpenseStatus = "price_changed"
	PriceInvalid      ExpenseStatus = "unsupported_price"
	AssignmentInvalid ExpenseStatus = "check_assignment"
	Personal          ExpenseStatus = "personal"
	Shared            ExpenseStatus = "shared"
	CanceledCost      ExpenseStatus = "canceled"
)

type TravelerShare struct {
	Member int    `json:"member"`
	Amount string `json:"amount"`
}

type Expense struct {
	PlanID   string          `json:"plan_id"`
	Title    string          `json:"title"`
	Date     string          `json:"date,omitempty"`
	Price    string          `json:"price,omitempty"`
	Previous string          `json:"previous_price,omitempty"`
	Status   ExpenseStatus   `json:"status"`
	Rule     *settle.Rule    `json:"rule,omitempty"`
	Portions []TravelerShare `json:"portions,omitempty"`
}

type PaymentReceipt struct {
	Number int `json:"number"`
	settle.Payment
}

type CostSummary struct {
	TripID     string           `json:"trip_id"`
	Unit       string           `json:"unit"`
	Configured bool             `json:"configured"`
	Visible    bool             `json:"visible_in_costs"`
	Group      *settle.Group    `json:"group,omitempty"`
	Active     int              `json:"active_plans"`
	Shared     int              `json:"shared"`
	Personal   int              `json:"personal"`
	Canceled   int              `json:"canceled"`
	Missing    int              `json:"missing_price"`
	Pending    int              `json:"needs_review"`
	Ready      bool             `json:"ready"`
	Account    *settle.Account  `json:"account,omitempty"`
	Payments   []PaymentReceipt `json:"payments,omitempty"`
	CanRecord  bool             `json:"can_record_payment"`
}

type Ledger struct {
	CostSummary
	Revision string    `json:"revision"`
	Entries  []Expense `json:"entries"`
}

type ledgerSnapshot struct {
	report   Ledger
	cfg      savedGroup
	payments []settle.Payment
	charges  []settle.Charge
}

// Expenses needs only the validated trip and current attached prices. A
// malformed assignment leaves its plan visible for repair. Do not suggest
// a settlement until every active plan is reviewed or explicitly personal.
func (t *Trip) Expenses() (Ledger, error) {
	state, err := t.ledger()
	if err != nil {
		return Ledger{}, err
	}
	return state.report, nil
}

func (t *Trip) ledger() (ledgerSnapshot, error) {
	if !t.Enabled() {
		return ledgerSnapshot{}, ErrDisabled
	}
	cfg, payments, err := t.savedCosts()
	if err != nil {
		return ledgerSnapshot{}, err
	}
	state := ledgerSnapshot{cfg: cfg, payments: payments}
	s := &state.report
	s.TripID = t.record.ID
	s.Unit = t.unit
	s.Active = len(t.plans)
	s.Configured = cfg.TripID != ""
	s.Visible = cfg.Visible
	if s.Configured {
		s.Group = &cfg.Group
	}
	for i, payment := range payments {
		s.Payments = append(s.Payments, PaymentReceipt{Number: i + 1, Payment: payment})
	}
	for _, e := range t.plans {
		line, charge := cfg.expense(e)
		switch line.Status {
		case Shared:
			s.Shared++
			state.charges = append(state.charges, charge)
		case Personal:
			s.Personal++
		default:
			s.Pending++
		}
		if line.Price == "" {
			s.Missing++
		}
		s.Entries = append(s.Entries, line)
	}
	canceled := t.canceledCosts()
	s.Canceled = len(canceled)
	for _, e := range canceled {
		line := basicExpense(e)
		line.Status = CanceledCost
		s.Entries = append(s.Entries, line)
	}
	slices.SortFunc(s.Entries, func(a, b Expense) int {
		if (a.Status == CanceledCost) != (b.Status == CanceledCost) {
			if a.Status == CanceledCost {
				return 1
			}
			return -1
		}
		if a.Date != b.Date {
			return strings.Compare(a.Date, b.Date)
		}
		return strings.Compare(a.PlanID, b.PlanID)
	})
	if s.Configured {
		account, err := cfg.Group.Balances(state.charges, payments)
		if err != nil {
			return ledgerSnapshot{}, ErrLedgerData
		}
		if s.Pending == 0 {
			s.Ready = true
			s.Account = &account
			s.CanRecord = len(account.Suggestions) > 0 && len(payments) < settle.MaxPayments
		}
	}
	rev := t.Revision()
	if rev == "" {
		return ledgerSnapshot{}, ErrLedgerData
	}
	s.Revision = digest("cost-snapshot-v1", rev, canceled)
	if s.Revision == "" {
		return ledgerSnapshot{}, ErrLedgerData
	}
	return state, nil
}

func basicExpense(e *kernel.Entity) Expense {
	return Expense{PlanID: e.ID, Title: e.Title, Date: text(e, "date"), Price: decimal(e, "cost")}
}

func (g savedGroup) expense(e *kernel.Entity) (Expense, settle.Charge) {
	line := basicExpense(e)
	raw := text(e, assignmentField)
	var value savedAssignment
	var charge settle.Charge
	switch {
	case raw == "":
		line.Status = Unassigned
		if line.Price == "" {
			line.Status = PriceMissing
		}
	case g.TripID == "" || !decodeCost(raw, &value) || value.GroupID != g.ID() || value.PlanID != e.ID || value.Personal == (value.Rule != nil):
		line.Status = AssignmentInvalid
	case value.Price != line.Price:
		line.Previous = value.Price
		line.Status = PriceChanged
	case value.Personal:
		line.Status = Personal
	default:
		c, err := g.Group.Split(line.Price, *value.Rule)
		if err != nil {
			line.Status = AssignmentInvalid
		} else {
			charge = c
			line.Status = Shared
			line.Rule = value.Rule
			for i, n := range charge.Parts {
				line.Portions = append(line.Portions, TravelerShare{Member: i + 1, Amount: g.Group.Format(n)})
			}
		}
	}
	if raw == "" && line.Price != "" && g.TripID != "" {
		if _, err := g.Group.Price(line.Price); err != nil {
			line.Status = PriceInvalid
		}
	}
	return line, charge
}

// A user can keep the ledger for later without displaying names on the
// itinerary. Decode just the opt-in flag before building a cost section.
func (t *Trip) CostsVisible() bool {
	var cfg savedGroup
	return t.Enabled() && decodeCost(text(t.record, ledgerField), &cfg) && cfg.TripID == t.record.ID && cfg.Visible
}

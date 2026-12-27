package travel

import (
	"errors"
	"slices"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/settle"
)

var ErrMember = errors.New("Choose one traveler by their current number in the trip ledger.")

// StatementRow deliberately has no group rule, list of participants, source
// notes or account totals. A receipt identifies the other party by number.
type StatementRow struct {
	Kind    string `json:"kind"`
	PlanID  string `json:"plan_id,omitempty"`
	Title   string `json:"title,omitempty"`
	Date    string `json:"date,omitempty"`
	Paid    string `json:"paid,omitempty"`
	Share   string `json:"share,omitempty"`
	Receipt int    `json:"receipt,omitempty"`
	Other   int    `json:"other_member,omitempty"`
	Amount  string `json:"amount,omitempty"`
	Voided  bool   `json:"voided,omitempty"`
	Change  string `json:"balance_change"`
}

type MemberStatement struct {
	TripID   string         `json:"trip_id"`
	Unit     string         `json:"unit"`
	Member   int            `json:"member"`
	Name     string         `json:"name"`
	Ready    bool           `json:"ready"`
	Pending  int            `json:"plans_needing_review"`
	Paid     string         `json:"paid"`
	Share    string         `json:"share"`
	Sent     string         `json:"sent"`
	Received string         `json:"received"`
	Net      string         `json:"net,omitempty"`
	Count    int            `json:"count"`
	Rows     []StatementRow `json:"rows"`
	Revision string         `json:"revision"`
}

// Statement includes a shared expense when the traveler paid or took a
// share, even if rounding gave them zero. Preserve the reviewed participant
// list instead of interpreting zero as proof of nonparticipation.
func (t *Trip) Statement(member int) (MemberStatement, error) {
	snapshot, err := t.ledger()
	if err != nil {
		return MemberStatement{}, err
	}
	report, g := snapshot.report, snapshot.cfg.Group
	if !report.Configured {
		return MemberStatement{}, ErrLedgerSetup
	}
	if member < 1 || member > len(g.Names) {
		return MemberStatement{}, ErrMember
	}
	account, err := g.Balances(snapshot.charges, snapshot.payments)
	if err != nil {
		return MemberStatement{}, ErrLedgerData
	}
	person := account.Balances[member-1]
	statement := MemberStatement{
		TripID: report.TripID, Member: member, Name: person.Name, Unit: report.Unit,
		Ready: report.Ready, Pending: report.Pending, Paid: person.Paid, Share: person.Share, Sent: person.Sent, Received: person.Received,
		Rows: []StatementRow{}, Revision: digest("member-statement-v1", report.Revision, member),
	}
	// The known subtotals still help identify what needs attention, but a
	// provisional balance is not an amount someone should settle.
	if report.Ready {
		statement.Net = person.Net
	}
	for _, e := range report.Entries {
		if e.Status != Shared || e.Rule == nil {
			continue
		}
		payer := e.Rule.Payer == member
		if !payer && len(e.Rule.Shares) > 0 && !slices.ContainsFunc(e.Rule.Shares, func(s settle.Share) bool { return s.Member == member }) {
			continue
		}
		price, err := g.Price(e.Price)
		if err != nil {
			return MemberStatement{}, ErrLedgerData
		}
		share, err := g.Price(e.Portions[member-1].Amount)
		if err != nil {
			return MemberStatement{}, ErrLedgerData
		}
		var paid int64
		if payer {
			paid = price
		}
		kind := "expense"
		if price < 0 {
			kind = "refund"
		}
		statement.Rows = append(statement.Rows, StatementRow{Kind: kind, PlanID: e.PlanID, Title: e.Title, Date: e.Date,
			Paid: g.Format(paid), Share: g.Format(share), Change: g.Format(paid - share)})
	}
	for _, payment := range report.Payments {
		if payment.From != member && payment.To != member {
			continue
		}
		row := StatementRow{Kind: "sent", Receipt: payment.Number, Other: payment.To, Amount: payment.Amount, Voided: payment.Voided, Change: payment.Amount}
		if payment.To == member {
			row.Kind = "received"
			row.Other = payment.From
			row.Change = "-" + payment.Amount
		}
		if payment.Voided {
			row.Change = g.Format(0)
		}
		statement.Rows = append(statement.Rows, row)
	}
	statement.Count = len(statement.Rows)
	return statement, nil
}

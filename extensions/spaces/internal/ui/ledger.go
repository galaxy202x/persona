package ui

import (
	"strings"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Only an owner-enabled Costs page may display the roster. Never expose
// the serialized ledger, and keep every payment suggestion informational.
func (c *ctx) sharedCosts(v *wire.View, t *travel.Trip) {
	v.NoCache = true
	ledger, err := t.Expenses()
	overview := wire.Section{Title: c.tr("ledger.title")}
	if err != nil || ledger.Group == nil {
		overview.Items = []wire.Component{caption(c.tr("ledger.safety"))}
		v.Sections = append(v.Sections, overview)
		return
	}
	overview.Footer = c.tr("ledger.coverage", ledger.Shared, ledger.Personal, ledger.Canceled)
	if !ledger.Ready || ledger.Account == nil {
		overview.Items = []wire.Component{
			{Type: wire.ComponentRow, Title: c.tr("ledger.review", ledger.Pending), Subtitle: c.tr("ledger.check")},
		}
		v.Sections = append(v.Sections, overview)
		return
	}
	account := ledger.Account
	overview.Items = []wire.Component{statGrid([]wire.Stat{
		{Label: c.tr("ledger.share"), Value: account.Total + ledger.Unit},
		{Label: c.tr("ledger.open"), Value: account.Outstanding + ledger.Unit},
	})}
	people := wire.Section{Title: c.tr("ledger.people")}
	for _, balance := range account.Balances {
		value := c.tr("ledger.square")
		if strings.HasPrefix(balance.Net, "-") {
			value = c.tr("ledger.owes", strings.TrimPrefix(balance.Net, "-")+ledger.Unit)
		} else if strings.Trim(balance.Net, "0.") != "" {
			value = c.tr("ledger.receives", balance.Net+ledger.Unit)
		}
		people.Items = append(people.Items, wire.Component{Type: wire.ComponentRow, Title: balance.Name,
			Subtitle: c.tr("ledger.details", balance.Paid+ledger.Unit, balance.Share+ledger.Unit), Value: value})
	}
	v.Sections = append(v.Sections, overview, people)
	if len(account.Suggestions) == 0 {
		return
	}
	payments := wire.Section{Title: c.tr("ledger.transfers"), Footer: c.tr("ledger.note")}
	for _, p := range account.Suggestions {
		names := ledger.Group.Names
		payments.Items = append(payments.Items, wire.Component{Type: wire.ComponentRow,
			Title: c.tr("ledger.transfer", names[p.From-1], names[p.To-1]), Value: p.Amount + ledger.Unit})
	}
	v.Sections = append(v.Sections, payments)
}

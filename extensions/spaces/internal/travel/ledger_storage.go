package travel

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/settle"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

var (
	ErrLedgerFields = errors.New("The group cost fields conflict with existing space definitions. No fields were replaced.")
	ErrLedgerData   = errors.New("Check the saved group, unit and reimbursement history before continuing.")
	ErrLedgerSetup  = errors.New("Set up shared costs for this trip once before assigning prices.")
	ErrLedgerChange = errors.New("Choose one change and use each active plan once.")
	ErrLedgerReview = errors.New("Review all active prices before recording a repayment.")
)

const (
	ledgerField     = "trip_split_group"
	paymentsField   = "trip_repayments"
	assignmentField = "trip_cost_share"
	ledgerMarker    = "spaces-cost-v1/"
)

var costFields = []struct{ kind, key string }{
	{"trip", ledgerField}, {"trip", paymentsField}, {"plan", assignmentField},
}

// Setup installs all three fields together. Names are localized once,
// then belong to the owner. Existing definitions are never replaced.
func (t *Trip) costSchema() (bool, error) {
	count := 0
	for _, f := range costFields {
		if old, ok := lookup(t.types[f.kind], f.key); ok {
			if old.Kind != kernel.KindText {
				return false, ErrLedgerFields
			}
			count++
		}
	}
	if count != 0 && count != len(costFields) {
		return false, ErrLedgerFields
	}
	if count == len(costFields) {
		// A coincidentally named custom schema cannot be claimed for a first
		// setup. Require evidence of a complete installation on this space.
		for _, e := range t.space.Entities {
			if e == nil || e.Type != "trip" {
				continue
			}
			var cfg savedGroup
			if decodeCost(text(e, ledgerField), &cfg) && cfg.TripID == e.ID && cfg.Group.Valid() {
				return true, nil
			}
		}
		// A field's display name is owner-editable. After deleting the last
		// group, use the complete key/kind set, never a translated label.
		// Old plans may retain an allocation after losing their trip link.
		// Do not claim columns containing unrelated text.
		for _, e := range t.space.Entities {
			if e == nil {
				continue
			}
			if e.Type == "trip" && (text(e, ledgerField) != "" || text(e, paymentsField) != "") {
				return false, ErrLedgerFields
			}
			if e.Type == "plan" && text(e, assignmentField) != "" {
				var allocation savedAssignment
				if !decodeCost(text(e, assignmentField), &allocation) || allocation.PlanID != e.ID || len(allocation.GroupID) != 64 {
					return false, ErrLedgerFields
				}
			}
		}
		return true, nil
	}
	return false, nil
}

func (t *Trip) installCosts(next *kernel.Space, lang string, now time.Time) error {
	present, err := t.costSchema()
	if err != nil || present {
		return err
	}
	for _, kind := range []string{"trip", "plan"} {
		typ := *t.types[kind]
		typ.Props = slices.Clone(typ.Props)
		for _, f := range costFields {
			if kind == f.kind {
				typ.Props = append(typ.Props, kernel.Prop{Key: f.key, Kind: kernel.KindText, Name: Label(lang, "field."+f.key)})
			}
		}
		if len(typ.Props) > kernel.MaxProps || next.PutType(typ, now) != nil {
			return ErrLedgerFields
		}
	}
	return nil
}

// LedgerField hides the internal representation from ordinary entry forms
// only when this space has installed the complete group-cost schema.
func LedgerField(sp *kernel.Space, typ *kernel.Type, key string) bool {
	if sp == nil || typ == nil {
		return false
	}
	match := false
	for _, f := range costFields {
		if f.kind == typ.Key && f.key == key {
			match = true
			break
		}
	}
	if !match {
		return false
	}
	types, _, _, err := shapes(sp)
	if err != nil {
		return false
	}
	present, err := (&Trip{space: sp, types: types}).costSchema()
	if err != nil || !present {
		return false
	}
	// A matching but empty custom schema stays usable in the ordinary
	// editor until an owner has confirmed setup.
	for _, e := range sp.Entities {
		if e != nil && (e.Type == "trip" && text(e, ledgerField) != "" || e.Type == "plan" && text(e, assignmentField) != "") {
			return true
		}
	}
	return false
}

type savedGroup struct {
	TripID  string       `json:"trip"`
	Unit    string       `json:"unit"`
	Group   settle.Group `json:"group"`
	Visible bool         `json:"visible"`
}

// Changing visibility never changes the identity of an allocation. Its
// roster, precision, trip and unit must still be exactly the original ones.
func (g savedGroup) ID() string { return digest("group-cost-v1", g.TripID, g.Unit, g.Group) }

type savedAssignment struct {
	GroupID  string       `json:"group"`
	PlanID   string       `json:"plan"`
	Price    string       `json:"price"`
	Personal bool         `json:"personal,omitempty"`
	Rule     *settle.Rule `json:"rule,omitempty"`
}

// One journal fits the kernel text limit even with all 32 receipts voided.
// A receipt's position is permanent. Only the void flag can change.
type savedPayment struct {
	From   int    `json:"f"`
	To     int    `json:"t"`
	Amount string `json:"a"`
	Void   bool   `json:"v,omitempty"`
}
type savedJournal struct {
	GroupID  string         `json:"group"`
	Payments []savedPayment `json:"payments"`
}

func journal(g savedGroup, payments []settle.Payment) savedJournal {
	out := savedJournal{GroupID: g.ID(), Payments: []savedPayment{}}
	for _, p := range payments {
		out.Payments = append(out.Payments, savedPayment{p.From, p.To, p.Amount, p.Voided})
	}
	return out
}

func encodeCost(value any) (string, error) {
	body, err := json.Marshal(value)
	if err != nil || len(ledgerMarker)+utf8.RuneCount(body) > kernel.MaxText {
		return "", ErrLedgerData
	}
	return ledgerMarker + string(body), nil
}

func decodeCost(value string, dest any) bool {
	body, found := strings.CutPrefix(value, ledgerMarker)
	if !found || json.Unmarshal([]byte(body), dest) != nil {
		return false
	}
	stored, err := encodeCost(dest)
	return err == nil && stored == value
}

func (t *Trip) savedCosts() (savedGroup, []settle.Payment, error) {
	installed, err := t.costSchema()
	if err != nil {
		return savedGroup{}, nil, err
	}
	cfgText, historyText := text(t.record, ledgerField), text(t.record, paymentsField)
	if !installed || cfgText == "" && historyText == "" {
		return savedGroup{}, nil, nil
	}
	var cfg savedGroup
	var history savedJournal
	if !decodeCost(cfgText, &cfg) || cfg.TripID != t.record.ID || cfg.Unit != t.unit || !cfg.Group.Valid() ||
		!decodeCost(historyText, &history) || history.GroupID != cfg.ID() || history.Payments == nil || len(history.Payments) > settle.MaxPayments {
		return savedGroup{}, nil, ErrLedgerData
	}
	payments := make([]settle.Payment, 0, len(history.Payments))
	for _, p := range history.Payments {
		payments = append(payments, settle.Payment{From: p.From, To: p.To, Amount: p.Amount, Voided: p.Void})
	}
	return cfg, payments, nil
}

// A restored booking rejoins the active plan list with its original
// assignment. A canceled plan never contributes to the live balance.
func (t *Trip) canceledCosts() []*kernel.Entity {
	if _, found := lookup(t.types["plan"], canceledFor); !found {
		return nil
	}
	var canceled []*kernel.Entity
	for _, e := range t.space.Entities {
		if e == nil || e.Type != "plan" {
			continue
		}
		link, _ := e.Values[canceledFor].([]string)
		active, _ := e.Values["trip"].([]string)
		if len(active) == 0 && len(link) == 1 && link[0] == t.record.ID {
			if tag, err := readLink(text(e, calendarLink)); err == nil && tag.Deleted {
				canceled = append(canceled, e)
			}
		}
	}
	return canceled
}

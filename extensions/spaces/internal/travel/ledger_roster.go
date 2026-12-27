package travel

import (
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/settle"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

var ErrTravelers = errors.New("Append travelers or correct one existing name. Keep each member number and use distinct names.")

type TravelerEdit struct {
	Append []string        `json:"append,omitempty"`
	Rename *TravelerRename `json:"rename,omitempty"`
}
type TravelerRename struct {
	Member int    `json:"member"`
	Name   string `json:"name"`
}

type RosterImpact struct {
	Current       int `json:"current_members"`
	Proposed      int `json:"proposed_members"`
	EarlierShared int `json:"previously_shared_plans"`
	Canceled      int `json:"canceled_plans"`
	Receipts      int `json:"payment_receipts"`
}

func rosterImpact(before, after Ledger) *RosterImpact {
	return &RosterImpact{Current: len(before.Group.Names), Proposed: len(after.Group.Names), EarlierShared: before.Shared,
		Canceled: before.Canceled, Receipts: len(before.Payments)}
}

func (edit TravelerEdit) proposed(before savedGroup) (savedGroup, error) {
	if (edit.Append == nil) == (edit.Rename == nil) {
		return savedGroup{}, ErrTravelers
	}
	cfg := before
	cfg.Group.Names = slices.Clone(before.Group.Names)
	if rename := edit.Rename; rename != nil {
		if rename.Member < 1 || rename.Member > len(cfg.Group.Names) || cfg.Group.Names[rename.Member-1] == rename.Name {
			return savedGroup{}, ErrTravelers
		}
		cfg.Group.Names[rename.Member-1] = rename.Name
	} else {
		if len(edit.Append) == 0 || len(edit.Append) > settle.MaxMembers-len(cfg.Group.Names) {
			return savedGroup{}, ErrTravelers
		}
		cfg.Group.Names = append(cfg.Group.Names, edit.Append...)
	}
	if !cfg.Group.Valid() {
		return savedGroup{}, ErrTravelers
	}
	return cfg, nil
}

// Older ledgers used an omitted share list to mean everyone. Pin that
// choice to the original participants before adding someone. A later
// price edit must still surface as a price change, so validate against
// the stored price and never copy today's price into a reviewed rule.
func rebindAssignment(raw, planID string, old, next savedGroup) (string, error) {
	var entry savedAssignment
	if !decodeCost(raw, &entry) || entry.GroupID != old.ID() || entry.PlanID != planID || entry.Personal == (entry.Rule != nil) {
		return "", ErrLedgerData
	}
	if rule := entry.Rule; rule != nil {
		original, err := old.Group.Split(entry.Price, *rule)
		if err != nil {
			return "", ErrLedgerData
		}
		if rule.Method == settle.Equal && len(rule.Shares) == 0 && len(next.Group.Names) > len(old.Group.Names) {
			for member := range old.Group.Names {
				rule.Shares = append(rule.Shares, settle.Share{Member: member + 1})
			}
		}
		expected := append(slices.Clone(original.Parts), make([]int64, len(next.Group.Names)-len(old.Group.Names))...)
		after, err := next.Group.Split(entry.Price, *rule)
		if err != nil || after.Price != original.Price || after.Payer != original.Payer || !slices.Equal(expected, after.Parts) {
			return "", ErrLedgerData
		}
	}
	entry.GroupID = next.ID()
	return encodeCost(entry)
}

// Keep the existing storage format, including the group-bound journal.
// Stage all assignments in one copy-on-write pass. A failing check leaves
// the original maps and the trip's group completely untouched.
func (t *Trip) reviseTravelers(next *kernel.Space, before savedGroup, edit TravelerEdit, now time.Time) (savedGroup, error) {
	proposed, err := edit.proposed(before)
	if err != nil {
		return savedGroup{}, err
	}
	belongs := make(map[string]bool, len(t.plans))
	for _, p := range t.plans {
		belongs[p.ID] = true
	}
	for _, p := range t.canceledCosts() {
		belongs[p.ID] = true
	}
	next.Entities = slices.Clone(t.space.Entities)
	for i, e := range next.Entities {
		if e == nil || !belongs[e.ID] {
			continue
		}
		raw := text(e, assignmentField)
		if raw == "" {
			continue
		}
		rebound, err := rebindAssignment(raw, e.ID, before, proposed)
		if err != nil {
			return savedGroup{}, err
		}
		copy := *e
		copy.Values = maps.Clone(e.Values)
		copy.Values[assignmentField] = rebound
		copy.Updated = now
		next.Entities[i] = &copy
	}
	return proposed, nil
}

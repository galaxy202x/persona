package travel

import (
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

type PackingChanges struct {
	Copy   []string `json:"copy_ids,omitempty"`
	Pack   []string `json:"pack_ids,omitempty"`
	Unpack []string `json:"unpack_ids,omitempty"`
}

type PackingStep struct {
	Action string `json:"action"`
	ID     string `json:"item_id"`
	Source string `json:"source_trip_id,omitempty"`
	Title  string `json:"title"`
	Kind   string `json:"kind,omitempty"`
	Packed bool   `json:"packed_after"`
	NewID  string `json:"new_item_id,omitempty"`
}

type PackingProposal struct {
	TripID   string          `json:"trip_id"`
	Title    string          `json:"title"`
	Revision string          `json:"revision"`
	Preview  string          `json:"preview"`
	Before   PackingProgress `json:"before"`
	After    PackingProgress `json:"after"`
	Changes  []PackingStep   `json:"changes"`
}

type PackingReceipt struct {
	TripID  string          `json:"trip_id"`
	Changes []PackingStep   `json:"changes"`
	After   PackingProgress `json:"after"`
}

func (t *Trip) PreviewPacking(q PackingQuery, revision string, change PackingChanges) (PackingProposal, error) {
	var none PackingProposal
	n := len(change.Copy) + len(change.Pack) + len(change.Unpack)
	if n < 1 || n > MaxPackingSelection {
		return none, ErrPackingChoice
	}
	report, err := t.Packing(q)
	if err != nil {
		return none, err
	}
	if revision == "" || report.Revision != revision {
		return none, ErrStale
	}
	if len(t.space.Entities)+len(change.Copy) > kernel.MaxEntities {
		return none, ErrPackingCapacity
	}
	out := PackingProposal{TripID: report.ID, Title: report.Title, Revision: revision, Before: report.Current}
	chosen := map[string]bool{}
	titles := map[string]bool{}
	after := slices.Clone(report.Items)
	for _, id := range change.Copy {
		index := slices.IndexFunc(report.Candidates, func(c PackingCandidate) bool { return c.ID == id })
		if index < 0 || chosen[id] {
			return none, ErrPackingChoice
		}
		candidate := report.Candidates[index]
		key := packingName(candidate.Title)
		if !candidate.CanCopy || titles[key] {
			return none, ErrPackingChoice
		}
		titles[key], chosen[id] = true, true
		out.Changes = append(out.Changes, PackingStep{Action: "copy", ID: id, Source: candidate.Source,
			Title: candidate.Title, Kind: candidate.Kind})
		after = append(after, PackingItem{Title: candidate.Title, Kind: candidate.Kind})
	}
	for _, set := range []struct {
		action  string
		checked bool
		ids     []string
	}{
		{"pack", true, change.Pack}, {"unpack", false, change.Unpack},
	} {
		for _, id := range set.ids {
			index := slices.IndexFunc(report.Items, func(row PackingItem) bool { return row.ID == id })
			if index < 0 || chosen[id] {
				return none, ErrPackingChoice
			}
			current := report.Items[index]
			if current.Checked == set.checked {
				return none, ErrPackingChoice
			}
			chosen[id] = true
			after[index].Checked = set.checked
			out.Changes = append(out.Changes, PackingStep{Action: set.action, ID: id, Title: current.Title, Kind: current.Kind, Packed: set.checked})
		}
	}
	out.After = progressFor(after)
	out.Preview = digest("trip-packing-approval-v1", out)
	if out.Preview == "" {
		return none, ErrStale
	}
	return out, nil
}

// ApplyPacking runs inside the final storage update. A Trip handle may
// predate another write. Resolve it again and stage the complete batch
// before publishing the new space and sequence counter together.
func (t *Trip) ApplyPacking(b *kernel.Base, now time.Time, q PackingQuery, revision string, change PackingChanges, preview string) (PackingReceipt, error) {
	var none PackingReceipt
	sp, record, err := b.Find(t.record.ID)
	if err != nil || record.Type != "trip" || sp.ID != t.space.ID || preview == "" {
		return none, ErrStale
	}
	current, err := Open(sp, record.ID)
	if err != nil {
		return none, err
	}
	proposal, err := current.PreviewPacking(q, revision, change)
	if err != nil {
		return none, err
	}
	if preview != proposal.Preview {
		return none, ErrStale
	}
	staged := *sp
	trial := *b
	receipt := PackingReceipt{TripID: record.ID}
	for _, step := range proposal.Changes {
		if step.Action == "copy" {
			// Deriving would also bring over compatible optional fields.
			// Only these values belong on the new list.
			values := map[string]any{"trip": []string{record.ID}, "packed": false}
			if step.Kind != "" {
				values["kind"] = step.Kind
			}
			item, err := staged.PutEntity(&trial, kernel.EntityInput{Type: "pack", Title: &step.Title, Values: values}, now)
			if err != nil {
				return none, ErrPackingCapacity
			}
			step.NewID = item.ID
		} else {
			if _, err := staged.PutEntity(nil, kernel.EntityInput{ID: step.ID, Values: map[string]any{"packed": step.Packed}}, now); err != nil {
				return none, ErrPackingChoice
			}
		}
		receipt.Changes = append(receipt.Changes, step)
	}
	saved, err := Open(&staged, record.ID)
	if err != nil {
		return none, err
	}
	after, err := saved.Packing(PackingQuery{})
	if err != nil {
		return none, err
	}
	if after.Current.Items != proposal.After.Items || after.Current.Checked != proposal.After.Checked ||
		after.Current.Unchecked != proposal.After.Unchecked || after.Current.DuplicateNames != proposal.After.DuplicateNames ||
		!slices.Equal(after.Current.Categories, proposal.After.Categories) {
		return none, ErrStale
	}
	receipt.After = after.Current
	*sp = staged
	b.Seq = trial.Seq
	return receipt, nil
}

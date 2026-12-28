package travel

import (
	"maps"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

type DelayReceipt struct {
	TripID   string        `json:"trip_id"`
	Revision string        `json:"revision"`
	Changed  []DelayEffect `json:"changed"`
}

// Keep explicit end dates when present. A stop with an implicit same-day
// end may need an explicit date after a delay crosses local midnight.
// Offsets are stored only when the new wall time repeats in that zone.
func writeDelayTime(e *kernel.Entity, change DelayEffect, z zones) error {
	if e.Type != "plan" || change.Linked || change.Late == 0 || e.Values[calendarLink] != nil ||
		e.Values[calendarSource] != nil || e.Values[canceledFor] != nil {
		return ErrDelayApply
	}
	if change.Pushed > 0 {
		start, err := openingClock(z, change.After.Start, change.StartZone)
		if err != nil {
			return ErrDelayApply
		}
		e.Values["date"] = change.After.Start.Format(time.DateOnly)
		e.Values["start_time"] = start
	}
	end, err := openingClock(z, change.After.End, change.EndZone)
	if err != nil {
		return ErrDelayApply
	}
	e.Values["end_time"] = end
	day := change.After.End.Format(time.DateOnly)
	if day != text(e, "date") || text(e, "end_date") != "" {
		e.Values["end_date"] = day
	}
	return nil
}

func (t *Trip) stageDelay(out DelayReport, now time.Time) (*kernel.Space, DelayReceipt, error) {
	var none DelayReceipt
	changes := map[string]DelayEffect{}
	receipt := DelayReceipt{TripID: t.record.ID}
	for _, effect := range out.Effects {
		if effect.Late > 0 {
			changes[effect.ID] = effect
			receipt.Changed = append(receipt.Changed, effect)
		}
	}
	if len(changes) != out.Moved || out.Moved == 0 {
		return nil, none, ErrDelayApply
	}
	// Check the complete staged space once. Checking canonicalizes value
	// maps, so isolate untouched maps as well before running the check.
	next := *t.space
	next.Entities = make([]*kernel.Entity, len(t.space.Entities))
	cache := zones{}
	for i, original := range t.space.Entities {
		if original == nil {
			return nil, none, ErrDelayApply
		}
		e := *original
		e.Values = maps.Clone(original.Values)
		next.Entities[i] = &e
		if change, ok := changes[e.ID]; ok {
			if err := writeDelayTime(&e, change, cache); err != nil {
				return nil, none, err
			}
			e.Updated = now
		}
	}
	check := kernel.Base{Format: 1, Spaces: []*kernel.Space{&next}}
	if err := check.Check(); err != nil {
		return nil, none, ErrDelayApply
	}
	saved, err := Open(&next, t.record.ID)
	if err != nil {
		return nil, none, err
	}
	report := saved.Report()
	if len(report.Warnings) > 0 || report.Totals.Outside != 0 || report.Totals.Overlaps != 0 || report.Totals.Tight != 0 {
		return nil, none, ErrDelayApply
	}
	for _, p := range report.Plans {
		change, ok := changes[p.ID]
		if !ok {
			continue
		}
		if !p.Timed() || !p.Start.Equal(change.After.Start) || !p.End.Equal(change.After.End) {
			return nil, none, ErrDelayApply
		}
		delete(changes, p.ID)
	}
	receipt.Revision = saved.Revision()
	if len(changes) != 0 || receipt.Revision == "" || receipt.Revision == out.Revision {
		return nil, none, ErrDelayApply
	}
	return &next, receipt, nil
}

// ApplyDelay always reopens from the storage transaction, including
// when a caller retains a Trip handle across another writer's commit.
// No client-provided replacement clock or price reaches the storage path.
func (t *Trip) ApplyDelay(b *kernel.Base, now time.Time, q DelayRequest, revision, preview string) (DelayReceipt, error) {
	var none DelayReceipt
	sp, record, err := b.Find(t.record.ID)
	if err != nil || sp.ID != t.space.ID || record.Type != "trip" || revision == "" || preview == "" {
		return none, ErrStale
	}
	current, err := Open(sp, record.ID)
	if err != nil {
		return none, err
	}
	if current.Revision() != revision {
		return none, ErrStale
	}
	out, err := current.Delay(q)
	if err != nil {
		return none, err
	}
	if !out.CanApply {
		return none, ErrDelayApply
	}
	if preview != out.Preview {
		return none, ErrStale
	}
	staged, receipt, err := current.stageDelay(out, now)
	if err != nil {
		return none, err
	}
	*sp = *staged
	return receipt, nil
}

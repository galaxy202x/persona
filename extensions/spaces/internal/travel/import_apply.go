package travel

import (
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// Impact is a what-if view of accepting the unambiguous rows. Rows that
// require a choice stay as they are. The receipt reports the actual subset.
type Impact struct {
	Before        Totals `json:"before"`
	IfAllAccepted Totals `json:"if_all_nonconflicting_rows_accepted"`
}

func (t *Trip) impact(proposals []proposal) Impact {
	simulated := *t
	simulated.plans = make([]*kernel.Entity, 0, len(t.plans)+len(proposals))
	replaced := make(map[string]bool)
	for _, p := range proposals {
		c := p.change
		if !slices.Contains(c.Decisions, Accept) || c.Kind == Refresh {
			continue
		}
		if c.PlanID != "" {
			replaced[c.PlanID] = true
		}
		if c.WillCancel {
			continue
		}
		id := c.PlanID
		if id == "" {
			id = "preview-" + strconv.Itoa(c.Row)
		}
		simulated.plans = append(simulated.plans, &kernel.Entity{Type: "plan", ID: id, Title: c.Proposed.Title, Values: c.Proposed.values()})
	}
	for _, e := range t.plans {
		if !replaced[e.ID] {
			simulated.plans = append(simulated.plans, e)
		}
	}
	return Impact{Before: t.Report().Totals, IfAllAccepted: simulated.Report().Totals}
}

// ApplyImport runs inside Storage.Update. Rebuild the same preview and
// validate the whole selection before installing any fields or issuing IDs.
// Omitting an event, including one missing from a later file, does nothing.
func (t *Trip) ApplyImport(b *kernel.Base, now time.Time, in Import, preview string, items []Selection) (ImportResult, error) {
	if preview == "" {
		return ImportResult{}, ErrPreviewRequired
	}
	if len(items) == 0 {
		return ImportResult{}, ErrSelection
	}
	fresh, err := Open(t.space, t.record.ID)
	if err != nil {
		return ImportResult{}, err
	}
	prepared, err := fresh.prepare(in)
	if err != nil {
		return ImportResult{}, err
	}
	if preview != prepared.preview.Token {
		return ImportResult{}, ErrStale
	}
	decisions := make(map[int]Decision)
	adds := 0
	for _, item := range items {
		if item.Row < 1 || item.Row > len(prepared.changes) || decisions[item.Row] != "" {
			return ImportResult{}, ErrSelection
		}
		c := prepared.changes[item.Row-1].change
		if !slices.Contains(c.Decisions, item.Decision) {
			return ImportResult{}, ErrSelection
		}
		decisions[item.Row] = item.Decision
		if c.Kind == Add {
			adds++
		}
	}
	if len(t.space.Entities)+adds > kernel.MaxEntities {
		return ImportResult{}, ErrImportLimit
	}
	next, err := fresh.withSchema(prepared.schema, now)
	if err != nil {
		return ImportResult{}, err
	}
	trial := *b
	result := ImportResult{TripID: fresh.record.ID, LeftOut: len(prepared.changes) - len(items)}
	for _, p := range prepared.changes {
		choice, ok := decisions[p.change.Row]
		if !ok {
			continue
		}
		answer, err := p.write(next, &trial, prepared.preview.Calendar, choice, result.TripID, now)
		if err != nil {
			return ImportResult{}, err
		}
		result.Changed = append(result.Changed, answer)
	}
	after, err := Open(next, result.TripID)
	if err != nil {
		return ImportResult{}, err
	}
	if _, _, err = after.links(); err != nil {
		return ImportResult{}, err
	}
	result.Totals = after.Report().Totals
	*t.space = *next
	b.Seq = trial.Seq
	return result, nil
}

type CanceledBooking struct {
	PlanID       string `json:"plan_id"`
	Title        string `json:"title"`
	Calendar     string `json:"calendar"`
	Date         string `json:"date"`
	Cost         string `json:"cost,omitempty"`
	RestoreToken string `json:"restore_preview"`
}

func CanceledRevision(tripID string, rows []CanceledBooking) string {
	return digest("canceled-bookings", tripID, rows)
}

func (t *Trip) restoreToken(e *kernel.Entity) string {
	return digest("restore-booking-v1", t.space.ID, t.record, t.types, e)
}

func (t *Trip) CanceledBookings() ([]CanceledBooking, error) {
	if !t.Enabled() {
		return nil, ErrDisabled
	}
	if _, err := importSchema(t.types["plan"], "en"); err != nil {
		return nil, err
	}
	_, archived, err := t.links()
	if err != nil {
		return nil, err
	}
	out := make([]CanceledBooking, 0, len(archived))
	for _, e := range archived {
		out = append(out, CanceledBooking{PlanID: e.ID, Title: e.Title, Calendar: text(e, calendarSource),
			Date: text(e, "date"), Cost: decimal(e, "cost"), RestoreToken: t.restoreToken(e)})
	}
	return out, nil
}

// RestoreBooking restores a local plan and its costs. It never rebooks a
// ticket. Replaying the same provider cancellation becomes an explicit
// conflicting revision instead of silently hiding the restored plan again.
func (t *Trip) RestoreBooking(now time.Time, id, preview string) (Totals, error) {
	if !t.Enabled() {
		return Totals{}, ErrDisabled
	}
	if id == "" || preview == "" {
		return Totals{}, ErrRestore
	}
	_, archived, err := t.links()
	if err != nil {
		return Totals{}, err
	}
	for _, e := range archived {
		if e.ID != id {
			continue
		}
		if t.restoreToken(e) != preview {
			return Totals{}, ErrStale
		}
		l, err := readLink(text(e, calendarLink))
		if err != nil {
			return Totals{}, err
		}
		l.Deleted = false
		next := *t.space
		_, err = next.PutEntity(nil, kernel.EntityInput{ID: id, Values: map[string]any{
			calendarLink: l.encode(), "trip": t.record.ID, canceledFor: nil,
		}}, now)
		if err != nil {
			return Totals{}, err
		}
		restored, err := Open(&next, t.record.ID)
		if err != nil {
			return Totals{}, err
		}
		*t.space = next
		return restored.Report().Totals, nil
	}
	return Totals{}, ErrRestore
}

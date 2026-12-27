package travel

import (
	"cmp"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/ical"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/localclock"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

// A source is an owner-chosen calendar name, not a network location. The
// document is consumed once per request and never saved in the space.
type Import struct {
	Calendar     string `json:"calendar"`
	Data         string `json:"icalendar"`
	FloatingZone string `json:"floating_zone,omitempty"`
	Locale       string `json:"locale,omitempty"`
}

type ChangeKind string

const (
	Add       ChangeKind = "add"
	Update    ChangeKind = "update"
	Refresh   ChangeKind = "revision_only"
	Cancel    ChangeKind = "cancel"
	Restore   ChangeKind = "restore"
	Conflict  ChangeKind = "conflict"
	Unchanged ChangeKind = "unchanged"
	Stale     ChangeKind = "stale"
	Skipped   ChangeKind = "skipped"
)

type Decision string

const (
	Accept      Decision = "accept"
	UseCalendar Decision = "use_calendar"
	KeepLocal   Decision = "keep_local"
)

type Selection struct {
	Row      int      `json:"row"`
	Decision Decision `json:"decision"`
}

// Change is a projection, never mutation input. Titles and locations are
// untrusted owner data. No external UID, attachment, note or URL is copied
// from another field into this answer.
type Change struct {
	Row         int        `json:"row"`
	Kind        ChangeKind `json:"kind"`
	PlanID      string     `json:"plan_id,omitempty"`
	Reason      string     `json:"reason,omitempty"`
	Changes     []string   `json:"fields,omitempty"`
	Conflicts   []string   `json:"conflicts,omitempty"`
	Before      *Booking   `json:"before,omitempty"`
	Proposed    *Booking   `json:"proposed,omitempty"`
	WasCanceled bool       `json:"was_canceled,omitempty"`
	WillCancel  bool       `json:"will_cancel,omitempty"`
	Decisions   []Decision `json:"decisions,omitempty"`
}

type Preview struct {
	TripID         string             `json:"trip_id"`
	Calendar       string             `json:"calendar"`
	InstallsFields bool               `json:"adds_calendar_fields"`
	Token          string             `json:"preview"`
	Counts         map[ChangeKind]int `json:"counts"`
	Impact         Impact             `json:"impact"`
	Rows           []Change           `json:"rows"`
}

type proposal struct {
	change Change
	next   link
	local  Booking
}

type batch struct {
	preview Preview
	changes []proposal
	schema  bookingSchema
}

func (t *Trip) PreviewImport(in Import) (Preview, error) {
	b, err := t.prepare(in)
	if err != nil {
		return Preview{}, err
	}
	return b.preview, nil
}

func (t *Trip) prepare(in Import) (batch, error) {
	if !t.Enabled() {
		return batch{}, ErrDisabled
	}
	in.Calendar = strings.TrimSpace(in.Calendar)
	if in.Calendar == "" || utf8.RuneCountInString(in.Calendar) > 60 || strings.IndexFunc(in.Calendar, unicode.IsControl) >= 0 ||
		!utf8.ValidString(in.Calendar) || !utf8.ValidString(in.Data) {
		return batch{}, ErrImportSource
	}
	switch in.Locale {
	case "", "en", "zh-Hans", "ja":
	default:
		return batch{}, ErrImportSource
	}
	if in.FloatingZone != "" {
		if _, ok := zone(in.FloatingZone); !ok {
			return batch{}, ErrImportSource
		}
	}
	shape, err := importSchema(t.types["plan"], in.Locale)
	if err != nil {
		return batch{}, err
	}
	existing, archived, err := t.links()
	if err != nil {
		return batch{}, err
	}
	raw, err := ical.Read(strings.NewReader(in.Data), cmp.Or(in.FloatingZone, text(t.record, "trip_zone")))
	if err != nil {
		return batch{}, err
	}
	seen := map[string]int{}
	for _, e := range raw {
		seen[e.UID]++
	}
	exported := make(map[string]Plan)
	for _, p := range t.Report().Plans {
		exported[t.calendarUID(p)] = p
	}
	out := batch{schema: shape, preview: Preview{TripID: t.record.ID, Calendar: in.Calendar, InstallsFields: !shape.present, Counts: map[ChangeKind]int{}}}
	locs := localclock.Cache{}
	for _, e := range raw {
		key := digest("calendar-booking", t.space.ID, t.record.ID, in.Calendar, e.UID)
		var p proposal
		switch {
		case e.Problem != "":
			p = skip(e, string(e.Problem))
		case seen[e.UID] != 1:
			p = skip(e, "duplicate_uid")
		case exported[e.UID].ID != "":
			own := exported[e.UID]
			p = skip(e, "edited_spaces_export")
			p.change.PlanID = own.ID
			if sameExport(own, e) {
				p.change.Kind, p.change.Reason = Unchanged, "spaces_export"
			}
		default:
			p = proposeEvent(e, key, existing[key], locs)
		}
		out.changes = append(out.changes, p)
		out.preview.Rows = append(out.preview.Rows, p.change)
		out.preview.Counts[p.change.Kind]++
	}
	// Bind both the input and its interpretation. A change to the selected
	// calendar, its dates, the trip or its recoverable cancellations requires
	// a new preview, including when another process edited the same store.
	revision := t.Revision()
	if revision == "" {
		return batch{}, ErrBookingLink
	}
	out.preview.Impact = t.impact(out.changes)
	out.preview.Token = digest("import-v1", revision, archived, in, out.preview.Rows, out.preview.Impact)
	if out.preview.Token == "" {
		return batch{}, ErrBookingLink
	}
	return out, nil
}

func sameExport(p Plan, e ical.Event) bool {
	if e.Canceled || p.TimeProblem != "" || p.Title != e.Title || p.Place != e.Place || p.AllowOverlap != e.Transparent {
		return false
	}
	if p.Timed() {
		return !e.Period.AllDay && p.Start.Equal(e.Period.Start) && p.End.Equal(e.Period.End)
	}
	return e.Period.AllDay && p.Date == e.Period.Start.Format(time.DateOnly) &&
		cmp.Or(p.EndDate, p.Date) == e.Period.End.AddDate(0, 0, -1).Format(time.DateOnly)
}

func skip(e ical.Event, reason string) proposal {
	return proposal{change: Change{Row: e.Number, Kind: Skipped, Reason: reason}}
}

func differing(a, b Booking) []string {
	var fields []string
	if a.Title != b.Title {
		fields = append(fields, "title")
	}
	if a.Place != b.Place {
		fields = append(fields, "place")
	}
	if a.Time != b.Time {
		fields = append(fields, "time")
	}
	if a.Transparent != b.Transparent {
		fields = append(fields, "allow_overlap")
	}
	return fields
}

func (l link) compare(e ical.Event) int {
	if e.Sequence != l.Sequence {
		return cmp.Compare(e.Sequence, l.Sequence)
	}
	// A missing timestamp cannot prove a newer change when a known
	// revision exists. Explicit resolution is required for an unordered edit.
	if e.Modified == "" || l.Stamp == "" {
		return 0
	}
	return strings.Compare(e.Modified, l.Stamp)
}

func proposeEvent(e ical.Event, key string, old origin, locs localclock.Cache) proposal {
	p := proposal{next: link{Key: key, Sequence: e.Sequence, Stamp: e.Modified, Deleted: e.Canceled}}
	c := &p.change
	c.Row = e.Number
	if old.entity == nil {
		if e.Canceled {
			return skip(e, "unknown_cancellation")
		}
		created := fromEvent(e, locs)
		p.next.Fields = created.fingerprints()
		c.Kind, c.Proposed, c.Decisions = Add, &created, []Decision{Accept}
		return p
	}
	before := fromPlan(old.entity)
	c.Before, c.PlanID, c.WasCanceled, c.WillCancel = &before, old.entity.ID, old.link.Deleted, e.Canceled
	order := old.link.compare(e)
	if order < 0 {
		c.Kind, c.Reason = Stale, "older_revision"
		return p
	}
	if e.Canceled {
		// Preserve local corrections and the last provider baseline even
		// after a cancellation so an explicit restoration can reconcile them.
		p.next.Fields = old.link.Fields
	} else {
		provider := fromEvent(e, locs)
		p.next.Fields = provider.fingerprints()
		merged, conflicts := combine(before, provider, old.link.Fields, false)
		p.local, _ = combine(before, provider, old.link.Fields, true)
		c.Proposed, c.Conflicts = &merged, conflicts
		c.Changes = differing(before, merged)
	}
	same := p.next.Deleted == old.link.Deleted && p.next.Fields == old.link.Fields
	switch {
	case same && order == 0:
		c.Kind = Unchanged
		return p
	case same:
		c.Kind = Refresh
	case order == 0:
		c.Kind, c.Reason = Conflict, "same_revision"
		c.Decisions = []Decision{UseCalendar}
		return p
	case len(c.Conflicts) > 0:
		c.Kind, c.Reason = Conflict, "local_edits"
		c.Decisions = []Decision{UseCalendar, KeepLocal}
		return p
	case e.Canceled:
		c.Kind = Cancel
	case old.link.Deleted:
		c.Kind = Restore
	default:
		c.Kind = Update
	}
	c.Decisions = []Decision{Accept}
	return p
}

var ErrPreviewRequired = errors.New("Preview this exact calendar and trip before saving any bookings.")

type Applied struct {
	Row      int      `json:"row"`
	PlanID   string   `json:"plan_id"`
	Decision Decision `json:"decision"`
	Canceled bool     `json:"canceled"`
}

type ImportResult struct {
	TripID  string    `json:"trip_id"`
	Changed []Applied `json:"changed"`
	LeftOut int       `json:"left_out"`
	Totals  Totals    `json:"totals"`
}

func (p proposal) write(next *kernel.Space, b *kernel.Base, source string, choice Decision, trip string, now time.Time) (Applied, error) {
	c := p.change
	in := kernel.EntityInput{ID: c.PlanID}
	if c.Kind == Add {
		in.Type = "plan"
	}
	if c.WillCancel || c.Kind == Refresh {
		in.Values = make(map[string]any)
	} else {
		plan := *c.Proposed
		if choice == KeepLocal {
			plan = p.local
		}
		in.Title = &plan.Title
		in.Values = plan.values()
	}
	in.Values[calendarSource], in.Values[calendarLink] = source, p.next.encode()
	if c.WillCancel {
		in.Values["trip"], in.Values[canceledFor] = nil, trip
	} else {
		in.Values["trip"], in.Values[canceledFor] = trip, nil
	}
	changed, err := next.PutEntity(b, in, now)
	if err != nil {
		return Applied{}, err
	}
	return Applied{Row: c.Row, PlanID: changed.ID, Decision: choice, Canceled: c.WillCancel}, nil
}

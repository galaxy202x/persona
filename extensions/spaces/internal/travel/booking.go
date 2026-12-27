package travel

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/ical"
	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/localclock"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

var (
	ErrImportSource  = errors.New("Choose a short calendar name and a supported time zone and field language.")
	ErrBookingFields = errors.New("Check the calendar fields on this space before importing. No fields were replaced.")
	ErrBookingLink   = errors.New("An existing booking has a damaged or duplicate calendar link. Check the linked plan first.")
	ErrSelection     = errors.New("Select each proposed event once and use a permitted decision from its preview.")
	ErrImportLimit   = errors.New("The selection would exceed the record limit for this space.")
	ErrRestore       = errors.New("Choose a canceled booking from this trip.")
)

const (
	calendarLink   = "booking_link"
	calendarSource = "booking_calendar"
	canceledFor    = "booking_canceled_for"
	marker         = "spaces-booking-v1/"
)

type bookingSchema struct {
	present bool
	props   []kernel.Prop
}

func importSchema(typ *kernel.Type, locale string) (bookingSchema, error) {
	shape := bookingSchema{props: []kernel.Prop{
		{Key: calendarSource, Name: Label(locale, "field.booking_calendar"), Kind: kernel.KindText},
		{Key: canceledFor, Name: Label(locale, "field.booking_canceled_for"), Kind: kernel.KindRelation, Target: "trip", Back: Label(locale, "field.canceled_bookings")},
		{Key: calendarLink, Name: Label(locale, "field.booking_link"), Kind: kernel.KindText},
	}}
	count := 0
	for _, p := range shape.props {
		if stored, ok := lookup(typ, p.Key); ok {
			if stored.Kind != p.Kind || stored.Target != p.Target || stored.Many {
				return bookingSchema{}, ErrBookingFields
			}
			count++
		}
	}
	place, ok := lookup(typ, "place")
	if !ok || place.Kind != kernel.KindText || count != 0 && count != len(shape.props) {
		return bookingSchema{}, ErrBookingFields
	}
	shape.present = count != 0
	if !shape.present && len(typ.Props)+len(shape.props) > kernel.MaxProps {
		return bookingSchema{}, ErrBookingFields
	}
	return shape, nil
}

// CalendarField is reserved only on a complete import schema. The owner can
// inspect the calendar name and canceled trip. Internal revision fingerprints
// are not editable form text and never appear on a plan's detail page.
func CalendarField(t *kernel.Type, key string) bool {
	if t == nil || t.Key != "plan" || key != calendarLink && key != canceledFor && key != calendarSource {
		return false
	}
	shape, err := importSchema(t, "en")
	return err == nil && shape.present
}

// Fingerprint only provider-owned fields. Local notes, category and costs
// are outside this structure and cannot be overwritten by calendar updates.
type fingerprints struct {
	Title        string `json:"title"`
	Place        string `json:"place"`
	Time         string `json:"time"`
	Transparency string `json:"transparency"`
}

type link struct {
	Key      string       `json:"key"`
	Sequence int          `json:"sequence"`
	Stamp    string       `json:"stamp,omitempty"`
	Fields   fingerprints `json:"fields"`
	Deleted  bool         `json:"canceled,omitempty"`
}

func (l link) encode() string {
	value, _ := json.Marshal(l)
	return marker + string(value)
}

func readLink(raw string) (link, error) {
	body, ok := strings.CutPrefix(raw, marker)
	var l link
	if !ok || json.Unmarshal([]byte(body), &l) != nil || l.Sequence < 0 || l.encode() != raw {
		return link{}, ErrBookingLink
	}
	for _, field := range []string{l.Key, l.Fields.Title, l.Fields.Place, l.Fields.Time, l.Fields.Transparency} {
		if len(field) != 64 || strings.Trim(field, "0123456789abcdef") != "" {
			return link{}, ErrBookingLink
		}
	}
	if l.Stamp != "" {
		if stamp, err := time.Parse(utcStamp, l.Stamp); err != nil || stamp.Format(utcStamp) != l.Stamp {
			return link{}, ErrBookingLink
		}
	}
	return l, nil
}

type BookingTime struct {
	Date      string `json:"date"`
	Start     string `json:"start_time,omitempty"`
	StartZone string `json:"start_zone,omitempty"`
	EndDate   string `json:"end_date,omitempty"`
	End       string `json:"end_time,omitempty"`
	EndZone   string `json:"end_zone,omitempty"`
}

type Booking struct {
	Title       string      `json:"title"`
	Place       string      `json:"place,omitempty"`
	Time        BookingTime `json:"when"`
	Transparent bool        `json:"allow_overlap,omitempty"`
}

func fromPlan(e *kernel.Entity) Booking {
	return Booking{Title: e.Title, Place: text(e, "place"), Transparent: e.Values["allow_overlap"] == true,
		Time: BookingTime{Date: text(e, "date"), Start: text(e, "start_time"), StartZone: text(e, "start_zone"),
			EndDate: text(e, "end_date"), End: text(e, "end_time"), EndZone: text(e, "end_zone")}}
}

func (b Booking) fingerprints() fingerprints {
	return fingerprints{Title: digest(b.Title), Place: digest(b.Place), Time: digest(b.Time), Transparency: digest(b.Transparent)}
}

// A duration can end inside the repeated hour. Persist an offset only
// when the local reading would otherwise lose the occurrence on reload.
func clock(at time.Time, name string, locs localclock.Cache) string {
	label := at.Format("15:04")
	if _, problem := locs.Resolve(at.Format(time.DateOnly), label, name); problem == localclock.AmbiguousClock {
		return label + at.Format("-07:00")
	}
	return label
}

func fromEvent(e ical.Event, locs localclock.Cache) Booking {
	p := e.Period
	value := Booking{Title: e.Title, Place: e.Place, Transparent: e.Transparent}
	v := &value.Time
	v.Date = p.Start.Format(time.DateOnly)
	if p.AllDay {
		last := p.End.AddDate(0, 0, -1).Format(time.DateOnly)
		if last != v.Date {
			v.EndDate = last
		}
		return value
	}
	v.Start, v.End = clock(p.Start, p.StartZone, locs), clock(p.End, p.EndZone, locs)
	v.StartZone, v.EndZone = p.StartZone, p.EndZone
	v.EndDate = p.End.Format(time.DateOnly)
	return value
}

func (b Booking) values() map[string]any {
	values := map[string]any{"allow_overlap": b.Transparent}
	for key, value := range map[string]string{
		"date": b.Time.Date, "start_time": b.Time.Start, "start_zone": b.Time.StartZone,
		"end_date": b.Time.EndDate, "end_time": b.Time.End, "end_zone": b.Time.EndZone, "place": b.Place,
	} {
		if value == "" {
			values[key] = nil
		} else {
			values[key] = value
		}
	}
	return values
}

// Apply non-overlapping changes automatically. The user chooses whose
// version to keep only for fields changed on both sides. Treat both endpoints
// of a journey as one value so a merge cannot create an impossible interval.
func combine(local, incoming Booking, base fingerprints, preferLocal bool) (Booking, []string) {
	old, newer := local.fingerprints(), incoming.fingerprints()
	var conflicts []string
	keep := func(key, stored, next, last string) bool {
		if stored == last || stored == next {
			return false
		}
		if next == last {
			return true
		}
		conflicts = append(conflicts, key)
		return preferLocal
	}
	if keep("title", old.Title, newer.Title, base.Title) {
		incoming.Title = local.Title
	}
	if keep("place", old.Place, newer.Place, base.Place) {
		incoming.Place = local.Place
	}
	if keep("time", old.Time, newer.Time, base.Time) {
		incoming.Time = local.Time
	}
	if keep("allow_overlap", old.Transparency, newer.Transparency, base.Transparency) {
		incoming.Transparent = local.Transparent
	}
	return incoming, conflicts
}

func linkedTo(e *kernel.Entity, key, id string) bool {
	values, _ := e.Values[key].([]string)
	return len(values) == 1 && values[0] == id
}

type origin struct {
	entity *kernel.Entity
	link   link
}

// The canceled relation is separate from plan.trip. This preserves the
// original record for recovery while the trip's normal rollups omit it.
func (t *Trip) links() (map[string]origin, []*kernel.Entity, error) {
	found := make(map[string]origin)
	var archived []*kernel.Entity
	for _, e := range t.space.Entities {
		if e.Type != "plan" {
			continue
		}
		live, gone := linkedTo(e, "trip", t.record.ID), linkedTo(e, canceledFor, t.record.ID)
		if !live && !gone {
			continue
		}
		if e.Values[calendarLink] == nil && e.Values[calendarSource] == nil && !gone {
			continue
		}
		identity, err := readLink(text(e, calendarLink))
		if err != nil || text(e, calendarSource) == "" || live == gone ||
			gone && e.Values["trip"] != nil || live && e.Values[canceledFor] != nil || identity.Deleted != gone {
			return nil, nil, ErrBookingLink
		}
		if _, dup := found[identity.Key]; dup {
			return nil, nil, ErrBookingLink
		}
		found[identity.Key] = origin{entity: e, link: identity}
		if gone {
			archived = append(archived, e)
		}
	}
	return found, archived, nil
}

func (t *Trip) withSchema(shape bookingSchema, now time.Time) (*kernel.Space, error) {
	next := *t.space
	if !shape.present {
		typ := *t.types["plan"]
		typ.Props = append(slices.Clone(typ.Props), shape.props...)
		if err := next.PutType(typ, now); err != nil {
			return nil, ErrBookingFields
		}
	}
	return &next, nil
}

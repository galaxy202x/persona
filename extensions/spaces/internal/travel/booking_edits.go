package travel

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

var errCalendarLink = errors.New("Calendar links are managed by booking import and recovery.")

func isCostKey(key string) bool {
	return key == ledgerField || key == paymentsField || key == assignmentField
}

func isCostField(typeKey, key string) bool {
	for _, f := range costFields {
		if f.kind == typeKey && f.key == key {
			return true
		}
	}
	return false
}

func isHiddenPayload(key string, raw any) bool {
	var prefix string
	switch key {
	case ledgerField, paymentsField, assignmentField:
		prefix = ledgerMarker
	case calendarLink:
		prefix = marker
	default:
		return false
	}
	s, ok := raw.(string)
	return ok && strings.HasPrefix(s, prefix)
}

func hiddenLedgerField(sp *kernel.Space, t *kernel.Type, key string) bool {
	if sp == nil || t == nil || !isCostKey(key) {
		return false
	}
	if LedgerField(sp, t, key) {
		return true
	}
	for _, e := range sp.Entities {
		if e != nil && e.Type == t.Key && isHiddenPayload(key, e.Values[key]) {
			return true
		}
	}
	if !isCostField(t.Key, key) {
		return false
	}
	if p, ok := lookup(t, key); !ok || p.Kind != kernel.KindText {
		return false
	}
	for _, e := range sp.Entities {
		if e == nil {
			continue
		}
		for _, f := range costFields {
			if e.Type == f.kind && isHiddenPayload(f.key, e.Values[f.key]) {
				return true
			}
		}
	}
	return false
}

func hiddenCalendarField(sp *kernel.Space, t *kernel.Type, key string) bool {
	if t == nil || key != calendarLink {
		return false
	}
	if InternalCalendarValue(t, key) {
		return true
	}
	if sp == nil {
		return false
	}
	for _, e := range sp.Entities {
		if e != nil && e.Type == t.Key && isHiddenPayload(key, e.Values[key]) {
			return true
		}
	}
	return false
}

// InternalCalendarValue identifies the opaque linkage without reserving a
// name on unrelated spaces or partially matching custom plan types.
func InternalCalendarValue(t *kernel.Type, key string) bool {
	return key == calendarLink && CalendarField(t, key)
}

// HiddenField reports whether key holds internal travel bookkeeping whose raw
// serialized value must stay out of general queries, search, and generic views.
// Detection fails closed so deleting sibling or base travel fields never
// exposes surviving serialized payloads.
func HiddenField(sp *kernel.Space, t *kernel.Type, key string) bool {
	return hiddenCalendarField(sp, t, key) || hiddenLedgerField(sp, t, key)
}

// CheckPublicField refuses queries or manual edits targeting hidden internal
// travel bookkeeping fields, failing closed after partial schema edits.
func CheckPublicField(sp *kernel.Space, t *kernel.Type, key string) error {
	if hiddenLedgerField(sp, t, key) {
		return ErrLedgerFields
	}
	if hiddenCalendarField(sp, t, key) {
		return errCalendarLink
	}
	return nil
}

// PublicSpace returns a read-only shallow view of sp with hidden bookkeeping
// values omitted from entity value maps so generic queries, full-text search,
// cards, and tables never match or display internal ledger or calendar payloads.
// Spaces without hidden values are returned unchanged.
func PublicSpace(sp *kernel.Space) *kernel.Space {
	if sp == nil {
		return nil
	}
	var hidden map[string][]string
	for _, t := range sp.Types {
		if t == nil {
			continue
		}
		for i := range t.Props {
			key := t.Props[i].Key
			if HiddenField(sp, t, key) {
				if hidden == nil {
					hidden = map[string][]string{}
				}
				hidden[t.Key] = append(hidden[t.Key], key)
			}
		}
	}
	out := *sp
	var cloned bool
	for i, e := range sp.Entities {
		if e == nil || len(e.Values) == 0 {
			continue
		}
		keys := hidden[e.Type]
		redact := false
		for _, k := range keys {
			if _, ok := e.Values[k]; ok {
				redact = true
				break
			}
		}
		if !redact {
			for k, v := range e.Values {
				if isHiddenPayload(k, v) {
					redact = true
					break
				}
			}
		}
		if !redact {
			continue
		}
		if !cloned {
			out.Entities = slices.Clone(sp.Entities)
			cloned = true
		}
		ne := *e
		ne.Values = maps.Clone(e.Values)
		for _, k := range keys {
			delete(ne.Values, k)
		}
		for k, v := range ne.Values {
			if isHiddenPayload(k, v) {
				delete(ne.Values, k)
			}
		}
		if len(ne.Values) == 0 {
			ne.Values = nil
		}
		out.Entities[i] = &ne
	}
	if !cloned {
		return sp
	}
	return &out
}

// ManualValues keeps ordinary notes, prices and dates editable. Moving a
// plan to another trip detaches its calendar identity: a later import for
// the old trip must never follow the move and change the other itinerary.
func ManualValues(sp *kernel.Space, t *kernel.Type, e *kernel.Entity, values map[string]any) error {
	if len(values) == 0 {
		return nil
	}
	for k := range values {
		if err := CheckPublicField(sp, t, k); err != nil {
			return err
		}
		if CalendarField(t, k) {
			return errCalendarLink
		}
	}
	raw, changesTrip := values["trip"]
	if !changesTrip || e == nil {
		return nil
	}
	booking := hiddenCalendarField(sp, t, calendarLink) && e.Values[calendarLink] != nil
	allocation := hiddenLedgerField(sp, t, assignmentField) && e.Values[assignmentField] != nil
	if !booking && !allocation {
		return nil
	}
	prop, ok := lookup(t, "trip")
	if !ok || prop.Kind != kernel.KindRelation || prop.Many || prop.Target != "trip" {
		return ErrBookingFields
	}
	kind, _ := kernel.KindOf(prop.Kind)
	parsed, err := kind.Parse(&prop, raw)
	if err != nil {
		return err
	}
	if !slices.Equal(kind.Refs(parsed), kind.Refs(e.Values["trip"])) {
		if booking {
			values[calendarLink] = nil
			if CalendarField(t, calendarSource) {
				values[calendarSource] = nil
			}
			if CalendarField(t, canceledFor) {
				values[canceledFor] = nil
			}
		}
		if allocation {
			values[assignmentField] = nil
		}
	}
	return nil
}

// A derived plan is a separate local entry. The linked booking remains
// owned by the original plan even when both entries have the same title.
func DetachCopy(sp *kernel.Space, typ *kernel.Type, e *kernel.Entity, now time.Time) (*kernel.Entity, error) {
	if typ == nil || e == nil {
		return e, nil
	}
	values := map[string]any{}
	for _, key := range []string{calendarLink, calendarSource, canceledFor, assignmentField, ledgerField, paymentsField} {
		if _, declared := lookup(typ, key); !declared {
			continue
		}
		if e.Values[key] != nil && (CalendarField(typ, key) || HiddenField(sp, typ, key) || isHiddenPayload(key, e.Values[key])) {
			values[key] = nil
		}
	}
	if len(values) == 0 {
		return e, nil
	}
	return sp.PutEntity(nil, kernel.EntityInput{ID: e.ID, Values: values}, now)
}

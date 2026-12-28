package travel

import (
	"cmp"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	MaxDelayMinutes = 2880
	MaxDelayStops   = 12
	maxDelayRows    = 40
)

var (
	ErrDelay      = errors.New("Choose one timed itinerary stop, a delay of 1 to 2880 minutes and distinct later flexible stops.")
	ErrDelayApply = errors.New("The proposed times cannot be safely applied. Check the itinerary and linked bookings.")
)

type DelayLimit struct {
	PlanID  string `json:"plan_id"`
	Minutes int    `json:"max_delay_minutes"`
}

type DelayRequest struct {
	PlanID   string       `json:"plan_id"`
	Mode     string       `json:"mode,omitempty"`
	Minutes  int          `json:"delay_minutes"`
	Flexible []DelayLimit `json:"flexible,omitempty"`
}

type DelayInterval struct {
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type DelayTransfer struct {
	BeforeID      string `json:"previous_id"`
	AfterID       string `json:"projected_previous_id"`
	Before        int64  `json:"original_gap_minutes"`
	After         int64  `json:"projected_gap_minutes"`
	Spare         int64  `json:"minutes_above_minimum"`
	Short         int64  `json:"minutes_needed"`
	OriginalShort int64  `json:"original_minutes_needed"`
	Worse         bool   `json:"worse"`
}

type DelayEffect struct {
	ID          string         `json:"plan_id"`
	Title       string         `json:"title"`
	StartZone   string         `json:"start_zone"`
	EndZone     string         `json:"end_zone"`
	Before      DelayInterval  `json:"original"`
	After       DelayInterval  `json:"proposed"`
	Transfer    *DelayTransfer `json:"connection,omitempty"`
	Pushed      int            `json:"start_delay_minutes"`
	Late        int            `json:"end_delay_minutes"`
	Limit       int            `json:"flex_minutes,omitempty"`
	Linked      bool           `json:"calendar_linked,omitempty"`
	Outside     bool           `json:"outside_trip,omitempty"`
	Conditional bool           `json:"depends_on_unresolved_connection,omitempty"`
}

type DelayHeadroom struct {
	Unchanged int64  `json:"fixed_minutes"`
	Flexible  int64  `json:"flexible_minutes"`
	LimitID   string `json:"limiting_plan_id"`
}

type DelayReport struct {
	TripID        string         `json:"trip_id"`
	Mode          string         `json:"mode"`
	Minutes       int            `json:"delay_minutes"`
	Buffer        int            `json:"minimum_connection_minutes"`
	Parallel      int            `json:"parallel_plans"`
	Incomplete    int            `json:"unresolved_times"`
	Existing      int            `json:"existing_connection_issues"`
	NewRisks      int            `json:"new_or_worse_connections"`
	FirstRisk     string         `json:"first_new_or_worse_id,omitempty"`
	RecoveredAt   string         `json:"delay_absorbed_at,omitempty"`
	Moved         int            `json:"changed_stops"`
	Outside       int            `json:"proposed_outside_trip"`
	LinkedChanges int            `json:"linked_changes"`
	Omitted       int            `json:"omitted_effects"`
	Headroom      *DelayHeadroom `json:"connection_headroom,omitempty"`
	Effects       []DelayEffect  `json:"effects"`
	Blocks        []string       `json:"save_blockers"`
	Revision      string         `json:"revision"`
	CanApply      bool           `json:"can_apply"`
	Preview       string         `json:"preview,omitempty"`
}

type delaySequence struct {
	report            Report
	stops             []*Plan
	source            int
	limits            map[string]int
	linked            map[string]bool
	unknown, parallel int
}

func validDelayID(s string) bool {
	return len(s) > 0 && len(s) <= 128 && strings.IndexFunc(s, func(r rune) bool {
		return unicode.IsControl(r) || unicode.IsSpace(r) || unicode.Is(unicode.Cf, r)
	}) < 0
}

func (t *Trip) delaySequence(q DelayRequest) (delaySequence, error) {
	var none delaySequence
	if !t.Enabled() {
		return none, ErrDisabled
	}
	if !validDelayID(q.PlanID) || q.Mode != "arrival" && q.Mode != "whole" ||
		q.Minutes < 1 || q.Minutes > MaxDelayMinutes || len(q.Flexible) > MaxDelayStops {
		return none, ErrDelay
	}
	seq := delaySequence{report: t.Report(), linked: map[string]bool{}, limits: map[string]int{}}
	if len(seq.report.Warnings) != 0 {
		return none, ErrDelay
	}
	seq.stops = seq.report.timedSequence()
	seq.source = slices.IndexFunc(seq.stops, func(p *Plan) bool { return p.ID == q.PlanID })
	if seq.source < 0 {
		return none, ErrDelay
	}
	for _, p := range seq.report.Plans {
		if p.AllowOverlap {
			seq.parallel++
		} else if !p.Timed() {
			seq.unknown++
		}
	}
	for _, e := range t.plans {
		if e.Values[calendarLink] != nil || e.Values[calendarSource] != nil || e.Values[canceledFor] != nil {
			seq.linked[e.ID] = true
		}
	}
	for _, limit := range q.Flexible {
		if !validDelayID(limit.PlanID) || limit.Minutes < 1 || limit.Minutes > MaxDelayMinutes || seq.limits[limit.PlanID] != 0 ||
			!slices.ContainsFunc(seq.stops[seq.source+1:], func(p *Plan) bool { return p.ID == limit.PlanID }) {
			return none, ErrDelay
		}
		seq.limits[limit.PlanID] = limit.Minutes
	}
	for _, p := range seq.stops {
		// Historical offsets containing seconds cannot be represented
		// with the minute precision of the itinerary's stored clocks.
		if p.Start.Unix()%60 != 0 || p.End.Unix()%60 != 0 {
			return none, ErrDelay
		}
	}
	return seq, nil
}

// A new delay can use each connection's spare time once. At a later
// stop the remaining delay must fit its own shift allowance, regardless
// of how much flexibility earlier activities had. The smallest bound
// over these prefixes is the maximum tolerable connection-only delay.
func (s delaySequence) headroom() *DelayHeadroom {
	if s.source+1 >= len(s.stops) || s.unknown > 0 || s.report.Totals.Overlaps+s.report.Totals.Tight > 0 {
		return nil
	}
	var result DelayHeadroom
	var spare int64
	for i := s.source + 1; i < len(s.stops); i++ {
		stop := s.stops[i]
		gap := (stop.Start.Unix() - s.stops[i-1].End.Unix()) / 60
		spare += gap - int64(s.report.Buffer)
		bound := spare + int64(s.limits[stop.ID])
		if i == s.source+1 {
			result.Unchanged = spare
		}
		if result.LimitID == "" || bound < result.Flexible {
			result.Flexible, result.LimitID = bound, stop.ID
		}
	}
	return &result
}

func (t *Trip) Delay(q DelayRequest) (DelayReport, error) {
	q.Mode = cmp.Or(q.Mode, "arrival")
	seq, err := t.delaySequence(q)
	if err != nil {
		return DelayReport{}, err
	}
	out, err := seq.project(q)
	if err != nil {
		return DelayReport{}, err
	}
	out.Revision = t.Revision()
	if out.Revision == "" {
		return DelayReport{}, ErrStale
	}
	if len(out.Blocks) == 0 {
		out.Preview = digest("trip-delay-v1", out.Revision, q, out.Effects)
		out.CanApply = out.Preview != ""
	}
	if data, err := json.Marshal(out); err != nil || len(data) > 60<<10 {
		return DelayReport{}, ErrDelay
	}
	return out, nil
}

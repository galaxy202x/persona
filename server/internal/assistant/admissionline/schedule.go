package admissionline

import (
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
)

// Opt-in local-time admission windows (#26889): an optional list of windows, global or per computer, each naming a
// local start and end (24-hour HH:MM, a start after the end wrapping over midnight), optional ISO weekdays (1 Monday
// through 7 Sunday, empty for every day) and an optional IANA time zone. A window only overrides the limits it names;
// every other line keeps the static value it would have without windows. Nothing here reads a clock or the store:
// evaluation takes the instant, so a window boundary is the caller's to choose and a test's to pin.

// MaxWindowsPerLevel bounds how many windows one level (the global list or one computer's) may carry.
const MaxWindowsPerLevel = 16

var clockTime = lazyre.New(`^(?:[01][0-9]|2[0-3]):[0-5][0-9]$`)

// loadIANALocation loads a named IANA zone, rejecting Go's "Local" sentinel so machine-local
// time never slips past explicit timezone validation or evaluation.
func loadIANALocation(tz string) (*time.Location, bool) {
	if strings.TrimSpace(tz) == "" || strings.EqualFold(strings.TrimSpace(tz), "local") {
		return nil, false
	}
	loc, err := time.LoadLocation(tz)
	if err != nil {
		return nil, false
	}
	return loc, true
}

// ValidateTimezone accepts an empty value or an IANA zone this machine knows.
func ValidateTimezone(tz, field string) error {
	if strings.TrimSpace(tz) == "" {
		return nil
	}
	if _, ok := loadIANALocation(tz); !ok {
		return fmt.Errorf("%s: %q is not an IANA time zone", field, tz)
	}
	return nil
}

// ValidateWindows rejects malformed times, zero-length windows, invalid days or zones, non-positive lines, more than
// MaxWindowsPerLevel windows, duplicate names and windows that overlap at the same level.
func ValidateWindows(windows []assistantwire.AdmissionWindow, field string) error {
	if len(windows) > MaxWindowsPerLevel {
		return fmt.Errorf("%s accepts at most %d windows", field, MaxWindowsPerLevel)
	}
	names := map[string]bool{}
	for i := range windows {
		w := &windows[i]
		where := fmt.Sprintf("%s[%d]", field, i)
		if name := strings.TrimSpace(w.Name); name != "" {
			if names[name] {
				return fmt.Errorf("%s: the window name %q is used twice", field, name)
			}
			names[name] = true
		}
		if !clockTime.MatchString(w.Start) {
			return fmt.Errorf("%s.start must be a 24-hour HH:MM time, got %q", where, w.Start)
		}
		if !clockTime.MatchString(w.End) {
			return fmt.Errorf("%s.end must be a 24-hour HH:MM time, got %q", where, w.End)
		}
		if w.Start == w.End {
			return fmt.Errorf("%s: start and end are both %s, so the window is empty", where, w.Start)
		}
		for _, d := range w.Days {
			if d < 1 || d > 7 {
				return fmt.Errorf("%s.days: %d is not a weekday from 1 (Monday) to 7 (Sunday)", where, d)
			}
		}
		if err := ValidateTimezone(w.Timezone, where+".timezone"); err != nil {
			return err
		}
		if w.MinMemoryBytes != nil && *w.MinMemoryBytes <= 0 {
			return fmt.Errorf("%s.min_memory_bytes must be a positive number when set", where)
		}
		if w.MaxClaudeProcs != nil && *w.MaxClaudeProcs <= 0 {
			return fmt.Errorf("%s.max_claude_procs must be a positive number when set", where)
		}
		if w.LoadPerCore != nil && *w.LoadPerCore <= 0 {
			return fmt.Errorf("%s.load_per_core must be a positive number when set", where)
		}
		if w.MaxSwapPercent != nil && (*w.MaxSwapPercent <= 0 || *w.MaxSwapPercent > 100) {
			return fmt.Errorf("%s.max_swap_percent must be in (0, 100] when set", where)
		}
		if w.MinFreeDiskBytes != nil && *w.MinFreeDiskBytes <= 0 {
			return fmt.Errorf("%s.min_free_disk_bytes must be a positive number when set", where)
		}
	}
	for i := range windows {
		for j := i + 1; j < len(windows); j++ {
			if WindowsOverlap(&windows[i], &windows[j]) {
				return fmt.Errorf("%s: windows %s and %s overlap", field, windowLabel(&windows[i], i), windowLabel(&windows[j], j))
			}
		}
	}
	return nil
}

func windowLabel(w *assistantwire.AdmissionWindow, i int) string {
	if name := strings.TrimSpace(w.Name); name != "" {
		return fmt.Sprintf("%q", name)
	}
	return fmt.Sprintf("#%d", i)
}

const weekMinutes = 7 * 24 * 60

var (
	overlapYearStart = time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	overlapYearEnd   = time.Date(2027, time.January, 1, 0, 0, 0, 0, time.UTC)
)

type windowSpec struct {
	start, end int
	days       uint8 // bitmask indexed by ISO weekday 1..7
	valid      bool
}

func parseWindowSpec(w *assistantwire.AdmissionWindow) windowSpec {
	if w == nil || !clockTime.MatchString(w.Start) || !clockTime.MatchString(w.End) || w.Start == w.End {
		return windowSpec{}
	}
	var days uint8
	if len(w.Days) == 0 {
		days = 0b11111110 // bits 1..7
	} else {
		for _, d := range w.Days {
			if d >= 1 && d <= 7 {
				days |= 1 << d
			}
		}
	}
	return windowSpec{
		start: clockMinutes(w.Start),
		end:   clockMinutes(w.End),
		days:  days,
		valid: true,
	}
}

func (s windowSpec) matches(day, minutes int) bool {
	if !s.valid {
		return false
	}
	if s.start < s.end {
		return s.days&(1<<day) != 0 && minutes >= s.start && minutes < s.end
	}
	if s.days&(1<<day) != 0 && minutes >= s.start {
		return true
	}
	return s.days&(1<<prevWeekday(day)) != 0 && minutes < s.end
}

func (s windowSpec) matchesTime(now time.Time, loc *time.Location) bool {
	local := now.In(loc)
	return s.matches(isoWeekday(local), local.Hour()*60+local.Minute())
}

// WindowsOverlap reports whether a and b are both active at any minute of the reference year. Both windows are
// evaluated in their own zones (an empty zone follows UTC here), stepping across every ZoneBounds transition so
// seasonal DST-gap overlaps are detected without reloading tzdata on every minute.
func WindowsOverlap(a, b *assistantwire.AdmissionWindow) bool {
	specA, specB := parseWindowSpec(a), parseWindowSpec(b)
	if !specA.valid || !specB.valid {
		return false
	}
	locA, ok := loadIANALocation(a.Timezone)
	if !ok {
		locA = time.UTC
	}
	locB, ok := loadIANALocation(b.Timezone)
	if !ok {
		locB = time.UTC
	}
	seenDelta := make(map[int]bool, 4)
	for t := overlapYearStart; t.Before(overlapYearEnd); {
		aAt := t.In(locA)
		bAt := t.In(locB)
		_, offA := aAt.Zone()
		_, endA := aAt.ZoneBounds()
		_, offB := bAt.Zone()
		_, endB := bAt.ZoneBounds()

		segEnd := overlapYearEnd
		if !endA.IsZero() && endA.Before(segEnd) {
			segEnd = endA
		}
		if !endB.IsZero() && endB.Before(segEnd) {
			segEnd = endB
		}
		if !segEnd.After(t) {
			break
		}
		if segEnd.Sub(t) >= 7*24*time.Hour && offA%60 == 0 && offB%60 == 0 {
			delta := ((offB-offA)/60%weekMinutes + weekMinutes) % weekMinutes
			if !seenDelta[delta] {
				seenDelta[delta] = true
				for mA := range weekMinutes {
					mB := mA + delta
					if mB >= weekMinutes {
						mB -= weekMinutes
					}
					if specA.matches(mA/1440+1, mA%1440) && specB.matches(mB/1440+1, mB%1440) {
						return true
					}
				}
			}
		} else {
			for cur := t; cur.Before(segEnd); cur = cur.Add(time.Minute) {
				if specA.matchesTime(cur, locA) && specB.matchesTime(cur, locB) {
					return true
				}
			}
		}
		t = segEnd
	}
	return false
}

// MatchWindow returns the first window active at now, in list order; false when none is. fallbackLoc is the computer's
// resolved local zone, used by a window that names none.
func MatchWindow(windows []assistantwire.AdmissionWindow, now time.Time, fallbackLoc *time.Location) (assistantwire.AdmissionWindow, bool) {
	if fallbackLoc == nil {
		fallbackLoc = time.UTC
	}
	for i := range windows {
		if windowMatches(&windows[i], now, fallbackLoc) {
			return windows[i], true
		}
	}
	return assistantwire.AdmissionWindow{}, false
}

// windowMatches reports whether w is active at now. The window belongs to the day it starts on: a window that wraps
// over midnight is active after Start on one of its Days, or before End on the day after one of them.
func windowMatches(w *assistantwire.AdmissionWindow, now time.Time, fallbackLoc *time.Location) bool {
	spec := parseWindowSpec(w)
	if !spec.valid {
		return false
	}
	loc := fallbackLoc
	if named, ok := loadIANALocation(w.Timezone); ok {
		loc = named
	}
	if loc == nil {
		loc = time.UTC
	}
	return spec.matchesTime(now, loc)
}

func isoWeekday(t time.Time) int {
	if wd := int(t.Weekday()); wd != 0 {
		return wd
	}
	return 7
}

func prevWeekday(day int) int {
	if day == 1 {
		return 7
	}
	return day - 1
}

func clockMinutes(v string) int {
	if len(v) != 5 {
		return 0
	}
	return int(v[0]-'0')*10*60 + int(v[1]-'0')*60 + int(v[3]-'0')*10 + int(v[4]-'0')
}

// Timezone sources, as the settings API reports them.
const (
	TimezoneWindow    = "window"
	TimezoneMachine   = "machine"
	TimezoneNode      = "node"
	TimezoneSettings  = "settings"
	TimezoneAssistant = "assistant"
	TimezoneUTC       = "utc"
)

// ResolveLocation picks the zone one computer's windows are evaluated in: the window's own, then the computer's
// configured zone, then the zone the node reported, then the setting's zone, then the assistant's, then UTC. The
// source is one of the Timezone* names.
func ResolveLocation(windowTZ, machineTZ, nodeTZ, cfgTZ string, assistant *time.Location) (*time.Location, string) {
	for _, named := range []struct {
		tz     string
		source string
	}{{windowTZ, TimezoneWindow}, {machineTZ, TimezoneMachine}, {nodeTZ, TimezoneNode}, {cfgTZ, TimezoneSettings}} {
		if strings.TrimSpace(named.tz) == "" {
			continue
		}
		if loc, ok := loadIANALocation(named.tz); ok {
			return loc, named.source
		}
	}
	if assistant != nil {
		return assistant, TimezoneAssistant
	}
	return time.UTC, TimezoneUTC
}

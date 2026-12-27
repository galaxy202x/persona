package travel

import (
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel/localclock"
)

func zone(name string) (*time.Location, bool) { return localclock.Load(name) }

type zones localclock.Cache

func (z zones) instant(day, clock, name string) (time.Time, Problem) {
	at, reason := localclock.Cache(z).Resolve(day, clock, name)
	return at, Problem(reason)
}

// Dates are civil days even when a daylight-saving change makes a local day
// shorter or longer than 24 hours. Use Unix seconds to cover the entire date
// range without overflowing time.Duration.
func civil(day string) (time.Time, bool) {
	d, err := time.Parse(time.DateOnly, day)
	return d, err == nil && d.Year() > 0
}

func shiftDay(value string, days int) (string, error) {
	if value == "" {
		return "", nil
	}
	d, ok := civil(value)
	out := d.AddDate(0, 0, days)
	if !ok || out.Year() < 1 || out.Year() > 9999 {
		return "", ErrDates
	}
	return out.Format(time.DateOnly), nil
}

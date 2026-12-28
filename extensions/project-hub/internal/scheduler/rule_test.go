package scheduler

import (
	"testing"
	"time"
)

func TestRules(t *testing.T) {
	now := time.Date(2026, 2, 1, 10, 2, 0, 0, time.FixedZone("sample", 8*3600))
	for rule, want := range map[string]int{"5m": 5, "1h": 60, "*/15 * * * *": 13, "0 11 * * *": 58, "* * * * *": 0, "bad": 0, "-5m": 0, "1m": 0, "61 24 * * *": 0, "0 0 30 2 *": 0} {
		t.Run(rule, func(t *testing.T) {
			next, e := Next(rule, now)
			if want == 0 && e == nil || want > 0 && (e != nil || next.Sub(now) != time.Duration(want)*time.Minute) {
				t.Fatal(next, e)
			}
		})
	}
}

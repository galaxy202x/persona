package scheduler

import (
	"errors"
	"strings"
	"time"

	"github.com/robfig/cron/v3"
)

// Fixed intervals use Go duration syntax; Cron uses standard 5-field syntax evaluated in the Hub owner's timezone.
func Next(rule string, now time.Time) (time.Time, error) {
	rule = strings.TrimSpace(rule)
	if d, e := time.ParseDuration(rule); e == nil && d >= 5*time.Minute && d%time.Minute == 0 {
		return now.Add(d), nil
	}
	bad := errors.New("请输入至少 5 分钟的整数分钟间隔（如 30m）或五段 Cron")
	if len(strings.Fields(rule)) != 5 {
		return time.Time{}, bad
	}
	c, e := cron.ParseStandard(rule)
	if e != nil {
		return time.Time{}, bad
	}
	next := c.Next(now)
	if next.IsZero() {
		return time.Time{}, bad
	}
	a := next
	for i := 0; i < 60; i++ {
		b := c.Next(a)
		if b.Sub(a) < 5*time.Minute {
			return time.Time{}, bad
		}
		a = b
	}
	return next, nil
}

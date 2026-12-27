// Package sync pulls each machine's token usage from the hub into the local store and sends the budget alerts. The
// hub keeps about a week; the store keeps 400 days, so the pull is what makes the longer history possible.
package sync

import (
	"context"
	"log"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/hub"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
)

const (
	// Every is how often the loop pulls. The hub's own rollup is coarser than this, so nothing is missed.
	Every         = 10 * time.Minute
	recentRange   = "24h"
	backfillRange = "7d"
	// The hub's 24h series includes the current ten-minute step, so it covers
	// only 143 complete steps before that one.
	recentCoverage = 24*time.Hour - 10*time.Minute
)

func pullRange(last, now time.Time) string {
	if last.IsZero() || now.Before(last) || now.Sub(last) >= recentCoverage {
		return backfillRange
	}
	return recentRange
}

// Loop pulls every machine's usage into st and sends the alerts, once soon after it starts and then every `Every`,
// until ctx ends. Each machine asks for the available week on startup and after a gap too long for the 24h series.
// loc is the hub's time zone.
func Loop(ctx context.Context, c *hub.Client, st *store.Store, bf *budget.File, loc *time.Location, every time.Duration) {
	if !c.Usable() || ctx.Err() != nil {
		return
	}
	if every <= 0 {
		every = Every
	}
	t := time.NewTimer(time.Second)
	defer t.Stop()
	lastSuccess := map[string]time.Time{}
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		pull(ctx, c, st, bf, loc, lastSuccess)
		if ctx.Err() != nil {
			return
		}
		t.Reset(every)
	}
}

// pull records when each successful read started, so a slow read or save cannot mask a gap.
// A failed read or merge leaves that machine's previous time intact for the next round.
func pull(ctx context.Context, c *hub.Client, st *store.Store, bf *budget.File, loc *time.Location, lastSuccess map[string]time.Time) {
	if ctx.Err() != nil {
		return
	}
	machines, err := c.Machines(ctx)
	if err != nil {
		if ctx.Err() != nil {
			return
		}
		log.Printf("token-usage: 读取机器列表失败：%s", hub.LogText(err))
		c.ReportPull(hub.PullReport{At: time.Now(), Err: err})
		return
	}
	report := hub.PullReport{Total: len(machines)}
	for _, m := range machines {
		if ctx.Err() != nil {
			return
		}
		name := m.Name
		if name == "" {
			name = m.ID
		}
		started := time.Now().UTC() // Use wall time so time asleep counts toward the gap.
		buckets, err := c.Pull(ctx, m.ID, pullRange(lastSuccess[m.ID], started))
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("token-usage: 读取机器 %s 的用量失败：%s", m.ID, hub.LogText(err))
			report.Failed = append(report.Failed, hub.FailedMachine{Name: name, Err: err})
			continue
		}
		if _, err := st.Merge(m.ID, buckets, loc); err != nil {
			log.Printf("token-usage: 保存机器 %s 的用量失败：%v", m.ID, err)
			report.Failed = append(report.Failed, hub.FailedMachine{Name: name, Err: err})
			continue
		}
		if lastSuccess != nil {
			lastSuccess[m.ID] = started
		}
	}
	if ctx.Err() != nil {
		return
	}
	report.At = time.Now()
	c.ReportPull(report)
	alert(ctx, c, st, bf, loc)
}

// alert sends each alert the budgets produced. A failed send is logged; the alert was already remembered, so it is not
// retried the same day.
func alert(ctx context.Context, c *hub.Client, st *store.Store, bf *budget.File, loc *time.Location) {
	if ctx.Err() != nil {
		return
	}
	var notes []budget.Notice
	err := st.View(func(s *store.State) error {
		var err error
		notes, err = bf.Alerts(s, time.Now(), loc)
		return err
	})
	if err != nil {
		log.Printf("token-usage: 检查预算失败：%v", err)
		return
	}
	for _, n := range notes {
		if ctx.Err() != nil {
			return
		}
		if err := c.Notify(ctx, n.Title, n.Body, "token-usage-"+n.Key); err != nil {
			log.Printf("token-usage: 发送提醒失败：%s", hub.LogText(err))
		}
	}
}

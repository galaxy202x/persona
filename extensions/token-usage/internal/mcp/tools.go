package mcp

import (
	"encoding/json"
	"fmt"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/usage"
)

const monthToDate = "month_to_date"

// readUsage takes one clock reading so a rollover cannot change the end date
// between choosing the length of the month and reading the snapshot.
func (s *server) readUsage(name string) (usage.Range, error) {
	now := s.now()
	var days int
	switch name {
	case "today":
		days = 1
	case "7d":
		days = 7
	case "30d":
		days = 30
	case monthToDate:
		days = now.In(s.loc).Day()
	default:
		return usage.Range{}, fmt.Errorf("range must be today, 7d, 30d or month_to_date")
	}
	var r usage.Range
	err := s.st.View(func(st *store.State) error {
		r = usage.Summarize(st, now, days, s.loc, usage.Filter{})
		return nil
	})
	return r, err
}

func (s *server) period(name string, r usage.Range) map[string]any {
	out := map[string]any{"range": name}
	if name == monthToDate {
		out["start_date"] = r.Trend[0].Date
		out["end_date"] = r.Trend[len(r.Trend)-1].Date
		out["time_zone"] = s.loc.String()
	}
	return out
}

// Keep the original wire shape for existing ranges.
func rankedUsage(name string, shares []usage.Share) any {
	if name != monthToDate {
		return shares
	}
	type entry struct {
		usage.Share
		TokenCount int64 `json:"token_count"`
	}
	rows := make([]entry, len(shares))
	for i, share := range shares {
		rows[i] = entry{Share: share, TokenCount: share.Total()}
	}
	return rows
}

// summary answers usage_summary.
func (s *server) summary(args json.RawMessage) (any, error) {
	var p struct {
		Range   string  `json:"range"`
		GroupBy *string `json:"group_by"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return nil, fmt.Errorf("参数不是合法的 JSON")
	}
	if p.GroupBy != nil {
		switch *p.GroupBy {
		case "model", "machine", "launcher", "day":
		default:
			return nil, fmt.Errorf("group_by 只能是 model、machine、launcher 或 day")
		}
	}
	r, err := s.readUsage(p.Range)
	if err != nil {
		return nil, err
	}
	out := s.period(p.Range, r)
	out["total"] = r.Total
	if p.Range == monthToDate {
		// The preceding equal-length window is not the same dates last month.
		out["token_count"] = r.Total.Total()
	} else {
		out["before"] = r.Before
	}
	want := func(dim string) bool { return p.GroupBy == nil || *p.GroupBy == dim }
	if want("model") {
		out["by_model"] = rankedUsage(p.Range, r.Models)
	}
	if want("machine") {
		out["by_machine"] = rankedUsage(p.Range, r.Machines)
	}
	if want("launcher") {
		out["by_launcher"] = rankedUsage(p.Range, r.Launchers)
	}
	if want("day") {
		out["by_day"] = r.Trend
	}
	return out, nil
}

// top answers usage_top.
func (s *server) top(args json.RawMessage) (any, error) {
	var p struct {
		Range string `json:"range"`
		Dim   string `json:"dim"`
		N     int    `json:"n"`
	}
	p.N = 8
	if err := json.Unmarshal(args, &p); err != nil {
		return nil, fmt.Errorf("参数不是合法的 JSON")
	}
	if p.N < 1 || p.N > 50 {
		return nil, fmt.Errorf("n must be between 1 and 50")
	}
	if p.Dim != "model" && p.Dim != "machine" && p.Dim != "launcher" {
		return nil, fmt.Errorf("dim must be model, machine or launcher")
	}
	r, err := s.readUsage(p.Range)
	if err != nil {
		return nil, err
	}
	var shares []usage.Share
	switch p.Dim {
	case "model":
		shares = r.Models
	case "machine":
		shares = r.Machines
	case "launcher":
		shares = r.Launchers
	}
	if len(shares) > p.N {
		shares = shares[:p.N]
	}
	out := s.period(p.Range, r)
	out["dim"] = p.Dim
	out["top"] = rankedUsage(p.Range, shares)
	return out, nil
}

// status answers budget_status.
func (s *server) status() (any, error) {
	var out []budget.Status
	err := s.st.View(func(st *store.State) error {
		var err error
		out, err = s.bf.Statuses(st, s.now(), s.loc)
		return err
	})
	return map[string]any{"budgets": out}, err
}

// set answers budget_set.
func (s *server) set(args json.RawMessage) (any, error) {
	var p struct {
		Model string `json:"model"`
		Span  string `json:"span"`
		Limit int64  `json:"limit"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return nil, fmt.Errorf("参数不是合法的 JSON")
	}
	b := budget.Budget{Model: p.Model, Span: p.Span, Limit: p.Limit}
	if err := s.bf.Set(b); err != nil {
		return nil, err
	}
	return map[string]any{"saved": b}, nil
}

// del answers budget_delete.
func (s *server) del(args json.RawMessage) (any, error) {
	var p struct {
		Model string `json:"model"`
		Span  string `json:"span"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return nil, fmt.Errorf("参数不是合法的 JSON")
	}
	if p.Span != budget.Daily && p.Span != budget.Weekly {
		return nil, budget.ErrInvalidSpan
	}
	deleted, err := s.bf.DeleteIfPresent(p.Span, p.Model)
	if err != nil {
		return nil, err
	}
	return map[string]any{"deleted": deleted}, nil
}

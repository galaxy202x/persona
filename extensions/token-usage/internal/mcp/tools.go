package mcp

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/budget"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/usage"
)

const (
	monthToDate = "month_to_date"
	lastMonth   = "last_month"
)

var (
	// Store and budget file errors can contain host paths and raw file snippets; keep them out of MCP replies.
	errUsageUnavailable   = errors.New("usage history is unavailable, check the saved data and retry")
	errBudgetsUnavailable = errors.New("budgets are unavailable, check the saved data and retry")
)

func calendarMonth(name string) bool {
	return name == monthToDate || name == lastMonth
}

// readUsage takes one clock reading so a rollover cannot change the end date
// between choosing the length of the month and reading the snapshot.
func (s *server) readUsage(name string, fields map[string]*string) (usage.Range, error) {
	// A map preserves case. A misspelled or null field must never silently
	// broaden the request to all computers, models or launchers.
	if fields != nil {
		if len(fields) == 0 {
			return usage.Range{}, fmt.Errorf("provide a model, machine or launcher, or omit filter")
		}
		allowed := usageFilterFields()
		for k, v := range fields {
			if _, ok := allowed[k]; !ok || v == nil {
				return usage.Range{}, fmt.Errorf("filter accepts only model, machine and launcher names")
			}
		}
	}
	filter := usage.ExactFilter{Machine: fields["machine"], Model: fields["model"], Launcher: fields["launcher"]}
	if err := filter.Validate(); err != nil {
		return usage.Range{}, err
	}

	end := s.now().In(s.loc)
	var days int
	switch name {
	case "today":
		days = 1
	case "7d":
		days = 7
	case "30d":
		days = 30
	case monthToDate:
		days = end.Day()
	case lastMonth:
		// Day zero is the previous month's last date. Subtracting a month
		// from March 31 can land back in March. Use noon to avoid midnight gaps.
		end = time.Date(end.Year(), end.Month(), 0, 12, 0, 0, 0, s.loc)
		days = end.Day()
	default:
		return usage.Range{}, fmt.Errorf("range must be today, 7d, 30d, month_to_date or last_month")
	}
	var r usage.Range
	err := s.st.View(func(st *store.State) error {
		r = usage.Summarize(st, end, days, s.loc, filter)
		return nil
	})
	if err != nil {
		return usage.Range{}, errUsageUnavailable
	}
	return r, nil
}

func (s *server) period(name string, r usage.Range, fields map[string]*string) map[string]any {
	out := map[string]any{"range": name}
	if calendarMonth(name) {
		out["start_date"] = r.Trend[0].Date
		out["end_date"] = r.Trend[len(r.Trend)-1].Date
		out["time_zone"] = s.loc.String()
	}
	if fields != nil {
		out["filter"] = fields
	}
	if name == lastMonth || fields != nil {
		out["recorded_days"] = r.RecordedDays
	}
	return out
}

// Keep the original wire shape for existing ranges.
func rankedUsage(name string, shares []usage.Share) any {
	if !calendarMonth(name) {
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
		Range   string             `json:"range"`
		Filter  map[string]*string `json:"filter"`
		GroupBy *string            `json:"group_by"`
	}
	if err := json.Unmarshal(args, &p); err != nil {
		return nil, fmt.Errorf("invalid usage_summary arguments")
	}
	if p.GroupBy != nil {
		switch *p.GroupBy {
		case "model", "machine", "launcher", "day":
		default:
			return nil, fmt.Errorf("group_by 只能是 model、machine、launcher 或 day")
		}
	}
	r, err := s.readUsage(p.Range, p.Filter)
	if err != nil {
		return nil, err
	}
	out := s.period(p.Range, r, p.Filter)
	out["total"] = r.Total
	if calendarMonth(p.Range) {
		// The preceding equal-length window can straddle calendar months.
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
		Range  string             `json:"range"`
		Filter map[string]*string `json:"filter"`
		Dim    string             `json:"dim"`
		N      int                `json:"n"`
	}
	p.N = 8
	if err := json.Unmarshal(args, &p); err != nil {
		return nil, fmt.Errorf("invalid usage_top arguments")
	}
	if p.N < 1 || p.N > 50 {
		return nil, fmt.Errorf("n must be between 1 and 50")
	}
	if p.Dim != "model" && p.Dim != "machine" && p.Dim != "launcher" {
		return nil, fmt.Errorf("dim must be model, machine or launcher")
	}
	r, err := s.readUsage(p.Range, p.Filter)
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
	out := s.period(p.Range, r, p.Filter)
	out["dim"] = p.Dim
	out["top"] = rankedUsage(p.Range, shares)
	return out, nil
}

// status answers budget_status.
func (s *server) status() (any, error) {
	var out []budget.Status
	var budgetErr error
	err := s.st.View(func(st *store.State) error {
		out, budgetErr = s.bf.Statuses(st, s.now(), s.loc)
		return nil
	})
	if err != nil {
		return nil, errUsageUnavailable
	}
	if budgetErr != nil {
		return nil, errBudgetsUnavailable
	}
	return map[string]any{"budgets": out, "time_zone": s.loc.String()}, nil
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
		if errors.Is(err, budget.ErrInvalidSpan) || errors.Is(err, budget.ErrInvalidLimit) {
			return nil, err
		}
		return nil, errBudgetsUnavailable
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
		return nil, errBudgetsUnavailable
	}
	return map[string]any{"deleted": deleted}, nil
}

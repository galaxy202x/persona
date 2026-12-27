package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestConnectorExposesForecastOnlyAsARead(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	a.st.Cards["secret-key"] = &Card{ID: "secret-key", Front: "Private prompt", Back: "Private response", Created: t0}
	if err := saveState(a.path, a.st); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(a.path)
	if err != nil {
		t.Fatal(err)
	}
	exposed := func(method string) []tool {
		t.Helper()
		out, err := a.connector(t.Context(), method, nil)
		if err != nil {
			t.Fatal(err)
		}
		return out.(map[string]any)["tools"].([]tool)
	}
	tools := exposed("tools.list")
	named := func(x tool) bool { return x.Name == forecastTool }
	i := slices.IndexFunc(tools, named)
	if i < 0 || slices.ContainsFunc(exposed("actions.list"), named) {
		t.Fatal("forecast discovery")
	}
	props := tools[i].InputSchema["properties"].(map[string]any)
	if len(props) != 8 || tools[i].InputSchema["additionalProperties"] != false {
		t.Fatal(tools[i])
	}
	raw := json.RawMessage(`{"contribution":"study","name":"study_forecast","args":{"days":10,"new_per_day":0,"compare_limits":[2,5,10],"days_off":["2026-11-27"]}}`)
	call := func() string {
		t.Helper()
		data, err := a.connector(t.Context(), "tools.call", raw)
		if err != nil {
			t.Fatal(err)
		}
		return data.(map[string]any)["text"].(string)
	}
	result := call()
	if result != call() || strings.Contains(result, "secret-key") || strings.Contains(result, "Private") || len(result) > 32<<10 {
		t.Fatal("forecast changed, exposed content or grew unbounded")
	}
	var report forecastReport
	if err := json.Unmarshal([]byte(result), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Days) != 10 || len(report.Scenarios) != 5 || report.Assumptions.Selected != 0 || report.Now.New != 1 || !report.Days[1].DayOff || report.Assumptions.Fuzz {
		t.Fatal(report)
	}
	for _, method := range []string{"actions.describe", "actions.do"} {
		if _, err := a.connector(t.Context(), method, json.RawMessage(`{"name":"study_forecast","request_id":"test","args":{}}`)); err == nil {
			t.Fatal(method)
		}
	}
	after, err := os.ReadFile(a.path)
	if err != nil || string(after) != string(before) || a.cfg.NewPerDay != 20 || !a.sched.f.EnableFuzz || len(a.st.Reviews) != 0 || a.st.Cards["secret-key"].FSRS.Reps != 0 {
		t.Fatal("forecast changed saved data or scheduler", err)
	}
}

func TestForecastStopsAtDayBoundaryEvenForAnExactFit(t *testing.T) {
	now := mustForecastDate(t, "2026-11-26T23:59:00Z")
	st := emptyState()
	st.Cards["one"] = freshCard("one", t0)
	st.Cards["two"] = freshCard("two", t0)
	st.Cards["tomorrow"] = dueCard("tomorrow", now.Add(time.Minute))
	s := sampleForecast(t, st, now, time.UTC, 2)
	report := projectSample(t, s, mustOptions(t, `{"days":2,"rating":"easy","session_time":"09:00","minutes":1,"seconds_per_answer":30}`))
	first, next := report.Days[0], report.Days[1]
	if first.Introduced != 1 || first.Unused != 30 || first.DueAtEnd != 0 || first.DueTonight != 0 || next.DueAtStart != 1 || next.Introduced != 1 {
		t.Fatal(first, next)
	}
}

// Trigger cancellation only after the app lock is available again. The
// test needs no timing threshold or sleeps and cannot depend on CPU speed.
type forecastInterrupt struct {
	context.Context
	a     *app
	calls int
}

func (c *forecastInterrupt) Err() error {
	if c.a.mu.TryLock() {
		c.a.mu.Unlock()
		c.calls++
		if c.calls > 8 {
			return context.Canceled
		}
	}
	return c.Context.Err()
}

func TestForecastReleasesTheAppBeforeSimulatingAndChecksCancellation(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	for i := range 60 {
		id := fmt.Sprint(i)
		a.st.Cards[id] = freshCard(id, t0)
	}
	ctx := &forecastInterrupt{Context: t.Context(), a: a}
	result, err := a.forecast(ctx, json.RawMessage(`{"days":28,"compare_limits":[5,15,200]}`))
	if result != "" || !errors.Is(err, context.Canceled) || ctx.calls <= 8 {
		t.Fatal("no cancellation after snapshot", err, ctx.calls)
	}
}

func TestForecastHandlesTheDeckLimitWithoutSerializingTheDeck(t *testing.T) {
	a := testApp(t, &fakeHub{}, defaults())
	for i := range maxCards {
		id := fmt.Sprintf("private-card-%d", i)
		a.st.Cards[id] = dueCard(id, t0)
	}
	raw, err := a.forecast(t.Context(), json.RawMessage(`{"days":28,"minutes":1,"seconds_per_answer":30,"new_per_day":10,"compare_limits":[1,2,3]}`))
	if err != nil || len(raw) > 32<<10 || strings.Contains(raw, "private-card") {
		t.Fatal(len(raw), err)
	}
	var report forecastReport
	if err := json.Unmarshal([]byte(raw), &report); err != nil {
		t.Fatal(err)
	}
	if report.Now.Total != maxCards || report.Best != nil || len(report.Scenarios) != 6 || len(report.Days) != 28 {
		t.Fatal(report.Now, len(report.Days))
	}
	for _, scenario := range report.Scenarios {
		if scenario.Introduced != 0 || scenario.Answers != 56 || scenario.CarryDays != 28 {
			t.Fatal(scenario)
		}
	}
}

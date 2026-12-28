package main

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestConcurrentMeetingToolCallsStayRaceFree(t *testing.T) {
	now := instant(t, "2028-01-01T00:00:00Z")
	svc := &service{now: func() time.Time { return now }}
	if _, err := svc.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Hub: wire.HubInfo{Locale: "en"}}}, nil); err != nil {
		t.Fatal(err)
	}
	people := []participant{{Zone: "UTC"}, {Zone: "Europe/Paris"}}
	calls := []struct {
		tool string
		args any
	}{
		{findTool, request{People: people, From: "2028-02-28", Days: 3, Minutes: 30, Step: 30, Limit: 3}},
		{checkTool, request{People: people, Start: "2028-02-28T12:00:00Z", Minutes: 30}},
		{seriesTool, seriesRequest{seriesRules: seriesRules{People: people, From: "2028-03-06", At: "15:00", Count: 3, Interval: 1, Minutes: 30}}},
		{individualTool, individualRequest{individualRules: individualRules{
			People: []participant{
				{Zone: "UTC", Hours: allWeek("09:00", "10:00")},
				{Zone: "UTC", Hours: allWeek("09:00", "10:00")},
				{Zone: "UTC", Hours: allWeek("09:00", "09:30")},
			},
			From: "2028-02-28", Days: 1, Step: 30, Minutes: []int{30, 30},
		}}},
		{busyTool, busyInput{Zone: "UTC", From: "2028-02-28", Days: 1,
			Calendar: calendarText("BEGIN:VEVENT\nDTSTART:20280228T120000Z\nDURATION:PT30M\nEND:VEVENT")}},
	}
	raw := make([][]byte, len(calls))
	for i, c := range calls {
		var err error
		if raw[i], err = json.Marshal(c.args); err != nil {
			t.Fatal(err)
		}
	}
	const copies = 8
	var successes atomic.Int32
	var wg sync.WaitGroup
	failures := make(chan error, len(calls)*copies)
	for copyIndex := 0; copyIndex < copies; copyIndex++ {
		for i, c := range calls {
			wg.Add(1)
			go func(tool string, args []byte) {
				defer wg.Done()
				result, err := svc.call(context.Background(), wire.MCPToolCallParams{
					Contribution: wire.MCPToolName(tool), Args: wire.MCPToolArguments(args),
				})
				if err != nil {
					failures <- err
					return
				}
				var body map[string]any
				if err := json.Unmarshal([]byte(result.Text), &body); err != nil {
					failures <- fmt.Errorf("%s: %w", tool, err)
					return
				}
				if len(body) == 0 {
					failures <- fmt.Errorf("%s: empty result", tool)
					return
				}
				successes.Add(1)
			}(c.tool, raw[i])
		}
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	if want := int32(len(calls) * copies); successes.Load() != want {
		t.Fatalf("completed %d calls, want %d", successes.Load(), want)
	}
}

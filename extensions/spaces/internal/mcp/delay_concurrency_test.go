package mcp

import (
	"encoding/json"
	"errors"
	"sync"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/store"
)

// Two writers can preview and submit the same delay from different store
// handles. The storage lock must let exactly one approval commit.
func TestConcurrentDelayApprovalsHaveOneWinner(t *testing.T) {
	tool, ok := find("trip_delay_apply")
	if !ok || tool.Read {
		t.Fatal("missing delay write tool")
	}
	coverage := map[string]int{}
	for seed := uint64(0); seed < 12; seed++ {
		dir := t.TempDir()
		s, id := travelSession(t, dir)
		train := delayTestStop(t, s, id, "Train", "08:00", "10:00")
		walk := delayTestStop(t, s, id, "Walk", "11:00", "12:00")
		delayTestStop(t, s, id, "Ticket", "13:30", "14:00")
		base := map[string]any{
			"trip_id": id, "plan_id": train, "delay_minutes": 45,
			"flexible": []any{map[string]any{"plan_id": walk, "max_delay_minutes": 30}},
		}
		readPayload, err := json.Marshal(base)
		if err != nil {
			t.Fatal(err)
		}
		preview := s.done("trip_delay", rawArgs(t, base))
		if get(t, preview, "can_apply") != true {
			t.Fatal(seed, preview)
		}
		fields := map[string]any{
			"trip_id": id, "plan_id": train, "delay_minutes": 45,
			"flexible": []any{map[string]any{"plan_id": walk, "max_delay_minutes": 30}},
			"revision": get(t, preview, "revision"),
			"preview":  get(t, preview, "preview"),
		}
		encoded, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		var start sync.WaitGroup
		start.Add(1)
		results := make(chan error, 2)
		for range 2 {
			go func() {
				writer := server{st: store.Open(dir), now: clock()}
				start.Wait()
				_, err := writer.run(tool, encoded)
				results <- err
			}()
		}
		// Concurrent read previews must stay safe with the pending writers.
		readErrors := make(chan error, 1)
		go func() {
			start.Wait()
			reader := server{st: store.Open(dir), now: clock()}
			readTool, _ := find("trip_delay")
			for i := 0; i < 4; i++ {
				if _, err := reader.run(readTool, readPayload); err != nil {
					readErrors <- err
					return
				}
				coverage["reads"]++
			}
			readErrors <- nil
		}()
		start.Done()
		a, b := <-results, <-results
		if (a == nil) == (b == nil) {
			t.Fatalf("seed %d: expected one winner, got %v and %v", seed, a, b)
		}
		loser := a
		if loser == nil {
			loser = b
		}
		if !errors.Is(loser, travel.ErrStale) {
			t.Fatalf("seed %d: loser error = %v, want stale", seed, loser)
		}
		if err := <-readErrors; err != nil {
			t.Fatalf("seed %d: concurrent read failed: %v", seed, err)
		}
		coverage["winners"]++
		// The winner committed the reviewed clocks; replaying the approval fails.
		s.failed("trip_delay_apply", rawArgs(t, fields))
		coverage["replays"]++
		report := s.done("trip_report", rawArgs(t, map[string]any{"trip_id": id}))
		plans := asList(t, get(t, report, "plans"))
		if len(plans) != 3 {
			t.Fatal(seed, report)
		}
		ends := map[string]string{}
		starts := map[string]string{}
		for _, item := range plans {
			title := asStr(t, get(t, item, "title"))
			ends[title] = asStr(t, get(t, item, "end_time"))
			starts[title] = asStr(t, get(t, item, "start_time"))
		}
		if ends["Train"] != "10:45" || starts["Walk"] != "11:20" || ends["Walk"] != "12:20" || starts["Ticket"] != "13:30" {
			t.Fatalf("seed %d: saved times %v %v", seed, starts, ends)
		}
		coverage["seeds"]++
	}
	for _, key := range []string{"seeds", "winners", "replays", "reads"} {
		if coverage[key] == 0 {
			t.Fatalf("vacuous coverage %q: %v", key, coverage)
		}
	}
	if coverage["seeds"] != 12 {
		t.Fatalf("seeds: %v", coverage)
	}
	t.Logf("coverage %v", coverage)
}

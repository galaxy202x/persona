package summarywriter_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	sw "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/summarywriter"
	"github.com/nwverse/persona/sdk/go/kbdoc"
	"pgregory.net/rapid"
)

func TestSetDayRecapTodosPersistsActionTodoIDsInRecapDoc(t *testing.T) {
	ctx := context.Background()
	st := newFakeStore()
	const id = "00000000-0000-4000-8000-000000000019"
	meta := map[string]any{
		"id": id, "name": "Day", "revision": float64(2), "started_at": "2026-11-11T08:00:00Z",
		"duration": 3600.0, "device": "phone", "complete": true, "kind": "day",
		"day": "2026-11-11", "tz": "Asia/Shanghai", "base": float64(2),
	}
	recap := map[string]any{
		"version": 3, "revision": float64(2), "generated_at": "2026-11-11T20:00:00Z",
		"day": "2026-11-11", "covers": map[string]any{"from": 0.0, "to": 3600.0},
		"summary": "summary", "markdown": "# recap",
		"actions": []map[string]any{
			{"id": "a1", "who": "Bo", "what": "Fix build", "at": 120.0},
			{"id": "a2", "who": "Lin", "what": "Send notes", "at": 420.0},
		},
	}
	rawMeta, _ := json.Marshal(meta)
	rawRecap, _ := json.Marshal(recap)
	if _, err := st.Commit(ctx, kbdoc.Commit{
		DomainID: kbdoc.DomainID(id),
		Docs: []kbdoc.DocPart{
			{Kind: kbdoc.DocMeta, Content: rawMeta},
			{Kind: kbdoc.DocRecap, Content: rawRecap},
		},
	}); err != nil {
		t.Fatal(err)
	}

	svc := newTestService(t, st, newFakeModel(), nil)
	got, err := svc.SetDayRecapTodos(ctx, id, 3, []sw.RecapAction{
		{ID: "a1", Who: "Bo", What: "Fix build", At: 120, TodoID: "todo_day_1"},
	})
	if err != nil {
		t.Fatalf("SetDayRecapTodos: %v", err)
	}
	if len(got.Actions) != 2 || got.Actions[0].TodoID != "todo_day_1" {
		t.Fatalf("returned actions = %+v", got.Actions)
	}

	// Reload from durable storage and verify recap.json actually persisted the TodoID.
	persisted, err := svc.ReadRecap(ctx, id)
	if err != nil {
		t.Fatalf("ReadRecap: %v", err)
	}
	if len(persisted.Actions) != 2 || persisted.Actions[0].TodoID != "todo_day_1" || persisted.Actions[1].TodoID != "" {
		t.Fatalf("persisted recap.json lost confirmed TodoID: %+v", persisted.Actions)
	}

	// Repeating the same confirmation is an idempotent no-op (no extra commit).
	revBefore := st.revision(kbdoc.DomainID(id))
	got2, err := svc.SetDayRecapTodos(ctx, id, 3, []sw.RecapAction{
		{ID: "a1", Who: "Bo", What: "Fix build", At: 120, TodoID: "todo_day_1"},
	})
	if err != nil {
		t.Fatalf("repeat SetDayRecapTodos: %v", err)
	}
	if st.revision(kbdoc.DomainID(id)) != revBefore {
		t.Fatalf("idempotent repeat bumped revision from %d to %d", revBefore, st.revision(kbdoc.DomainID(id)))
	}
	if !reflect.DeepEqual(got2.Actions, persisted.Actions) {
		t.Fatalf("repeat actions = %+v, want %+v", got2.Actions, persisted.Actions)
	}
}

func TestRapidSetDayRecapTodosPersistenceInvariants(t *testing.T) {
	ctx := context.Background()
	rapid.Check(t, func(rt *rapid.T) {
		st := newFakeStore()
		const id = "00000000-0000-4000-8000-000000000029"
		nActions := rapid.IntRange(1, 5).Draw(rt, "n_actions")
		actions := make([]map[string]any, nActions)
		for i := 0; i < nActions; i++ {
			actions[i] = map[string]any{
				"id":   fmt.Sprintf("act_%d", i),
				"who":  fmt.Sprintf("Person%d", i),
				"what": fmt.Sprintf("Task %d", i),
				"at":   float64((i + 1) * 300),
			}
		}
		meta := map[string]any{
			"id": id, "name": "Day", "revision": float64(1), "started_at": "2026-11-11T08:00:00Z",
			"duration": 3600.0, "device": "phone", "complete": true, "kind": "day",
			"day": "2026-11-11", "tz": "Asia/Shanghai", "base": float64(1),
		}
		recap := map[string]any{
			"version": 2, "revision": float64(1), "generated_at": "2026-11-11T20:00:00Z",
			"day": "2026-11-11", "covers": map[string]any{"from": 0.0, "to": 3600.0},
			"summary": "summary", "markdown": "# recap", "actions": actions,
		}
		rawMeta, _ := json.Marshal(meta)
		rawRecap, _ := json.Marshal(recap)
		if _, err := st.Commit(ctx, kbdoc.Commit{
			DomainID: kbdoc.DomainID(id),
			Docs: []kbdoc.DocPart{
				{Kind: kbdoc.DocMeta, Content: rawMeta},
				{Kind: kbdoc.DocRecap, Content: rawRecap},
			},
		}); err != nil {
			rt.Fatalf("seed commit: %v", err)
		}

		svc := newTestService(t, st, newFakeModel(), nil)
		steps := rapid.IntRange(1, 8).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			idx := rapid.IntRange(0, nActions-1).Draw(rt, "idx")
			matchVer := rapid.Bool().Draw(rt, "match_version")
			ver := 2
			if !matchVer {
				ver = 1
			}
			todoID := fmt.Sprintf("todo_%d_%d", idx, rapid.IntRange(1, 2).Draw(rt, "todo_variant"))
			confirmed := []sw.RecapAction{{
				ID:     fmt.Sprintf("act_%d", idx),
				Who:    fmt.Sprintf("Person%d", idx),
				What:   fmt.Sprintf("Task %d", idx),
				At:     float64((idx + 1) * 300),
				TodoID: todoID,
			}}
			got, err := svc.SetDayRecapTodos(ctx, id, ver, confirmed)
			if err != nil {
				rt.Fatalf("step %d SetDayRecapTodos: %v", step, err)
			}
			persisted, err := svc.ReadRecap(ctx, id)
			if err != nil {
				rt.Fatalf("step %d ReadRecap: %v", step, err)
			}
			// Core persistence invariant: returned RecapDoc must ALWAYS match durable recap.json.
			if !reflect.DeepEqual(got.Actions, persisted.Actions) {
				rt.Fatalf("step %d returned actions %+v != persisted recap.json actions %+v", step, got.Actions, persisted.Actions)
			}
			if matchVer && persisted.Actions[idx].TodoID != todoID {
				rt.Fatalf("step %d matching-version confirmation not persisted: got %q want %q", step, persisted.Actions[idx].TodoID, todoID)
			}
		}
	})
}

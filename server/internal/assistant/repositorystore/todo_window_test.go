package repositorystore

import (
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/db"
)

func TestTodoWindowPostgres(t *testing.T) {
	st := open(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	cutoff := now.Add(-records.ResidentAge)
	old := cutoff.Add(-time.Hour)
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"open", "recent", "exact", "accepted", "cancelled", "requested", "owner", "human", "other", "pending", "failed", "dependency", "shared", "conflict", "handoff", "followup", "unconfirmed"} {
		row := db.TodoRow{ID: id, Title: "Example task", Notes: "Archived notes", CreatedAt: old, UpdatedAt: old, DoneAt: &old, DoneBy: db.DoneByReview, OwnerRequested: id == "owner", Audience: "autonomous"}
		state := "accepted"
		brief := `{"started_by":"leader"}`
		switch id {
		case "open":
			row.DoneAt = nil
			row.DoneBy = ""
			row.After = []string{"dependency"}
			state = ""
		case "recent":
			row.DoneAt = &now
		case "exact":
			row.DoneAt = &cutoff
		case "cancelled":
			state = "cancelled"
			row.DoneBy = db.DoneByCancelled
		case "requested":
			brief = `{"started_by":"leader","request":{"text":"Example"}}`
		case "human":
			row.Audience = "human"
		case "other":
			brief = `{"started_by":"assistant"}`
		case "pending":
			state = "needs_user"
		case "failed":
			row.StartError = "Try later"
			row.DoneBy = ""
			state = ""
		}
		must(st.CreateTodo(ctx, row))
		ledger := db.TodoSupervisionRow{TodoID: id, Supervisor: "example", State: state, Reviews: []byte("[]"), DoneWhen: []string{"Check results"}, UpdatedAt: old}
		if id == "open" {
			ledger.InvestigationFindings = []byte(`{"items":[{"disposition":{"follow_up_todo_ids":["followup"]}}]}`)
		}
		must(st.PutTodoSupervision(ctx, ledger))
		if state == "accepted" && id != "unconfirmed" {
			_, err := st.SeeTodo(ctx, id, &now)
			must(err)
		}
		key := "brief_" + id
		if id == "shared" {
			key = "brief_open"
		} else {
			_, err := st.CreateTaskBrief(ctx, db.TaskBriefRow{ID: key, Brief: []byte(brief), CreatedAt: old, UpdatedAt: old})
			must(err)
		}
		_, err := st.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{TodoID: id, BriefID: key, LinkedAt: old})
		must(err)
	}
	var value string
	must(st.QueryRow(ctx, `UPDATE todos SET lifecycle='open',close_reason=NULL WHERE id='conflict' RETURNING id`).Scan(&value))
	must(st.QueryRow(ctx, `INSERT INTO todo_context_handoffs(id,operation_id,todo_id) VALUES ('sample','sample','handoff') RETURNING id`).Scan(&value))
	ids, err := st.ResidentTodoIDs(ctx, cutoff)
	must(err)
	want := []string{"conflict", "dependency", "exact", "failed", "followup", "handoff", "open", "pending", "recent", "shared", "unconfirmed"}
	slices.Sort(ids)
	if !slices.Equal(ids, want) {
		t.Fatalf("resident %v, want %v", ids, want)
	}
	selected := db.WithTodoSelection(ctx, ids, false)
	rows, err := st.ListTodos(selected)
	must(err)
	ledgers, err := st.ListTodoSupervision(selected)
	must(err)
	briefs, links, err := st.ListTaskBriefs(selected)
	must(err)
	if len(rows) != len(want) || len(ledgers) != len(want) || len(links) != len(want) || len(briefs) != len(want)-1 {
		t.Fatalf("startup rows %d ledgers %d links %d briefs %d", len(rows), len(ledgers), len(links), len(briefs))
	}
	none, err := st.ListTodos(db.WithTodoSelection(ctx, nil, false))
	must(err)
	if len(none) != 0 {
		t.Fatal("empty selection read all tasks")
	}
	cold, err := st.ColdTodoCount(ctx, ids)
	must(err)
	if cold != 6 {
		t.Fatalf("cold count %d", cold)
	}
	var all []string
	after := ""
	for {
		page, err := st.TodoHistoryPage(ctx, after, ids, 2)
		must(err)
		if len(page) == 0 {
			break
		}
		if page[0] <= after {
			t.Fatal("cursor did not advance")
		}
		all = append(all, page...)
		after = page[len(page)-1]
	}
	if len(all) != cold {
		t.Fatal(all)
	}
	archived := map[string]bool{}
	must(st.VisitColdTodos(ctx, cutoff, append(all, ids...), func(id string, _ int64, _, _ time.Time, leader bool) { archived[id] = leader }))
	if !maps.Equal(archived, map[string]bool{"accepted": true, "cancelled": true, "owner": false, "requested": false, "human": false, "other": false}) {
		t.Fatal(archived)
	}
	got, err := st.TodoGroup(ctx, "accepted")
	must(err)
	if !slices.Equal(got, []string{"accepted"}) {
		t.Fatal(got)
	}
	var window records.Window[db.TodoRow]
	var mu sync.RWMutex
	var gen atomic.Uint64
	hot := map[string]*db.TodoRow{}
	for i := range rows {
		hot[rows[i].ID] = &rows[i]
	}
	window.Bind(st, &mu, &gen, hot, nil, nil)
	must(window.Sweep(ctx, now.Add(time.Minute), func(r *db.TodoRow) *time.Time { return r.DoneAt },
		func(r *db.TodoRow, rev int64, at, ledger time.Time) bool {
			return r.StateRevision == rev && r.UpdatedAt.Equal(at) && ledger.Equal(old)
		},
		func(id string, _ *db.TodoRow, _ bool) { delete(hot, id) }))
	if hot["exact"] != nil || len(hot) != len(want)-1 {
		t.Fatal("boundary did not advance")
	}
	row, err := st.GetTodo(ctx, "exact")
	must(err)
	if row == nil || row.Notes != "Archived notes" {
		t.Fatal("lost cold task")
	}
}

func TestTodoWindowStageMerge(t *testing.T) {
	st := open(t)
	st.EnableProbationOverlay(db.TodoStagesKey)
	defer st.DisableProbationOverlay()
	ctx := t.Context()
	for _, mode := range []string{"0", "1"} {
		t.Setenv("PERSONA_SETTING_MAP_WRITES", mode)
		if err := st.PutSetting(ctx, db.TodoStagesKey, map[string]any{"cold": map[string]any{"future": 17}}); err != nil {
			t.Fatal(err)
		}
		if err := records.SaveStage(ctx, st, "hot", map[string]string{"hot": "review"}, map[string]any{"sample_claim": true}); err != nil {
			t.Fatal(err)
		}
		if ops := st.SnapshotProbationOverlay(); len(ops) != 0 {
			t.Fatal("stages entered probation overlay")
		}
		var selected map[string]string
		if err := st.TodoStagesByID(ctx, []string{"hot"}, &selected); err != nil || !maps.Equal(selected, map[string]string{"hot": "review"}) {
			t.Fatal(selected, err)
		}
		if err := records.SaveStage(ctx, st, "hot", map[string]string{}, nil); err != nil {
			t.Fatal(err)
		}
		var got map[string]map[string]int
		if _, err := st.Setting(ctx, db.TodoStagesKey, &got); err != nil || len(got) != 1 || got["cold"]["future"] != 17 {
			t.Fatal(got, err)
		}
		var claim bool
		if _, err := st.Setting(ctx, "sample_claim", &claim); err != nil || !claim {
			t.Fatal(claim, err)
		}
	}
}

func TestTodoWindowProtectsPendingVerification(t *testing.T) {
	for _, mode := range []string{"0", "1"} {
		t.Run(mode, func(t *testing.T) {
			t.Setenv("PERSONA_SETTING_MAP_WRITES", mode)
			st, ctx := open(t), t.Context()
			must := func(err error) {
				t.Helper()
				if err != nil {
					t.Fatal(err)
				}
			}
			cutoff := time.Now().UTC().Truncate(time.Microsecond).Add(-records.ResidentAge)
			old := cutoff.Add(-time.Hour)
			all := []string{"missing", "zero", "pending", "passed", "withdrawn", "review"}
			for _, id := range all {
				must(st.CreateTodo(ctx, db.TodoRow{ID: id, Title: "Check the result", Audience: "autonomous", CreatedAt: old, UpdatedAt: old, DoneAt: &old, DoneBy: db.DoneByReview}))
				reviews := `[{"verdict":"accepted"}]`
				if id == "review" {
					reviews = `[{"verdict":"accepted","user_check":true}]`
				}
				must(st.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: id, Supervisor: "example", DoneWhen: []string{"Check results"}, State: "accepted", Reviews: []byte(reviews), UpdatedAt: old}))
				_, err := st.SeeTodo(ctx, id, &old)
				must(err)
				_, err = st.CreateTaskBrief(ctx, db.TaskBriefRow{ID: id, Brief: []byte(`{"started_by":"leader","goal":"Check results"}`), CreatedAt: old, UpdatedAt: old})
				must(err)
				_, err = st.LinkTaskBriefTodo(ctx, db.TaskBriefTodoRow{BriefID: id, TodoID: id, LinkedAt: old})
				must(err)
			}
			must(st.PutSetting(ctx, "assistant.acceptance", map[string]any{
				"missing":   map[string]any{"asked_at": old},
				"zero":      map[string]any{"asked_at": old, "accepted_at": time.Time{}, "withdrawn_at": time.Time{}},
				"pending":   map[string]any{"asked_at": old, "accepted_at": nil, "withdrawn_at": nil},
				"passed":    map[string]any{"asked_at": old, "accepted_at": old},
				"withdrawn": map[string]any{"asked_at": old, "withdrawn_at": old},
			}))
			ids, err := st.ResidentTodoIDs(ctx, cutoff)
			must(err)
			slices.Sort(ids)
			if !slices.Equal(ids, []string{"missing", "pending", "review", "zero"}) {
				t.Fatalf("startup residents %v", ids)
			}
			cold := map[string]bool{}
			must(st.VisitColdTodos(ctx, cutoff, all, func(id string, _ int64, _, _ time.Time, leader bool) { cold[id] = leader }))
			if !maps.Equal(cold, map[string]bool{"passed": true, "withdrawn": true}) {
				t.Fatalf("sweep candidates %v", cold)
			}
			for _, transient := range []bool{true, false} {
				selection := []string{"passed"}
				read := records.WithHeaderOnly(db.WithTodoSelection(ctx, selection, transient))
				var attached bool
				must(records.HistoryRows(read, st, transient, selection, map[string]*bool{"passed": &attached},
					func(row db.TaskBriefRow) *db.TaskBriefRow { return &row },
					func(found *bool, brief *db.TaskBriefRow, _ db.TaskBriefHeader, link db.TaskBriefTodoRow, _ *string) {
						*found = link.BriefID == "passed" && (brief == nil) == transient && (brief == nil || brief.ID == "passed")
					}))
				if !attached {
					t.Fatalf("incorrect promotion, transient %t", transient)
				}
			}
		})
	}
}

func TestTodoWindowSessionEvidence(t *testing.T) {
	st, ctx := open(t), t.Context()
	at := time.Now().UTC().Add(-2 * records.ResidentAge)
	for _, id := range []string{"first", "second", "other"} {
		if err := st.CreateTodo(ctx, db.TodoRow{ID: id, Title: "Archived work", Origin: "main", CreatedAt: at, UpdatedAt: at, DoneAt: &at}); err != nil {
			t.Fatal(err)
		}
		machine := "box"
		if id == "other" {
			machine = "elsewhere"
		}
		var got string
		if err := st.QueryRow(ctx, `INSERT INTO todo_agents(todo_id,machine_id,session_id,linked_at,released_at,dismissed_at,cwd) VALUES ($1,$2,'past',$3,$3,$3,$4) RETURNING todo_id`, id, machine, at, "/example/"+id).Scan(&got); err != nil {
			t.Fatal(err)
		}
	}
	ids, err := st.TodoSessionHolders(ctx, "box", "past")
	if err != nil || !slices.Equal(ids, []string{"first", "second"}) {
		t.Fatal(ids, err)
	}
	var window records.Window[string]
	var mu sync.RWMutex
	var gen atomic.Uint64
	value := "/example/live"
	live := map[string]*string{"live": &value}
	window.Bind(st, &mu, &gen, live, nil, nil)
	runs, err := window.SessionRuns(ctx, map[string]bool{"past": true}, &mu, &live, func(dir *string, add func(string, string, string)) { add("past", "box", *dir) })
	if err != nil || !slices.Equal(runs.Todos("past"), []string{"first", "live", "other", "second"}) {
		t.Fatal(runs, err)
	}
	if _, kept := runs.LeaderDirs("elsewhere", "past"); !kept {
		t.Fatal("lost archived directory")
	}
}

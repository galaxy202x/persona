package livesnapshot

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Scoping leaves the cached lists as they were (other messages render them at the same time), filters the tasks
// waiting for the user's nod too, and lists in a scoped index only the open tasks its details do not show.
func TestScopeSnapshotFiltersEveryTaskListAndCopies(t *testing.T) {
	mine, theirs := prompts.SnapshotOwner{Origin: "side"}, prompts.SnapshotOwner{Origin: "other"}
	snap := prompts.Snapshot{
		Tasks:          []prompts.SnapshotTask{{ID: "a", Owner: theirs}, {ID: "b", Owner: mine}},
		OpenTodos:      []prompts.SnapshotOpenTodo{{ID: "a", Owner: theirs}, {ID: "b", Owner: mine}, {ID: "c", Owner: mine}, {ID: "p"}},
		OpenTodosTotal: 4,
		Approvals:      []prompts.SnapshotApproval{{ID: "a", Owner: theirs}, {ID: "b", Owner: mine}},
		Unaccepted:     []prompts.SnapshotAccept{{Title: "a", Owner: theirs}, {Title: "b", Owner: mine}}, UnacceptedTotal: 2,
	}
	got := Scope(snap, "side")
	if !got.Scoped || len(got.Tasks) != 1 || got.Tasks[0].ID != "b" || len(got.Approvals) != 1 || got.Approvals[0].ID != "b" ||
		len(got.Unaccepted) != 1 || got.UnacceptedTotal != 1 || len(got.OpenTodos) != 1 || got.OpenTodos[0].ID != "c" ||
		got.OpenTodosTotal != 0 {
		t.Fatalf("scoped snapshot = %+v", got)
	}
	if snap.Tasks[0].ID != "a" || snap.OpenTodos[0].ID != "a" || snap.Approvals[0].ID != "a" || snap.Unaccepted[0].Title != "a" {
		t.Fatalf("scoping changed the cached lists: %+v", snap)
	}
	if all := Scope(snap, ""); all.Scoped || len(all.Tasks) != 2 || len(all.OpenTodos) != 4 || all.UnacceptedTotal != 2 {
		t.Fatalf("unscoped snapshot = %+v", all)
	}
}

func TestScopeSnapshotCountsUnstartedWhenActiveTasksFillThePreview(t *testing.T) {
	own := prompts.SnapshotOwner{Origin: "side"}
	var snap prompts.Snapshot
	for i := range TaskLimit + 1 {
		id := fmt.Sprintf("todo_active_%02d", i)
		snap.Tasks = append(snap.Tasks, prompts.SnapshotTask{ID: id, Owner: own})
		snap.OpenTodos = append(snap.OpenTodos, prompts.SnapshotOpenTodo{ID: id, Owner: own})
	}
	snap.Tasks = append(snap.Tasks, prompts.SnapshotTask{ID: "todo_unstarted", Owner: own, Unstarted: true})
	snap.OpenTodos = append(snap.OpenTodos, prompts.SnapshotOpenTodo{ID: "todo_unstarted", Owner: own})
	snap.OpenTodosTotal = len(snap.OpenTodos)
	scoped := Scope(snap, "side")
	if scoped.UnstartedHidden != 1 || len(scoped.Tasks) != 12 || scoped.OpenTodosTotal != 0 {
		t.Fatalf("scoped task details/hidden/total = %d/%d/%d, want 12/1/0", len(scoped.Tasks), scoped.UnstartedHidden, scoped.OpenTodosTotal)
	}
	if len(scoped.OpenTodos) != 1 || scoped.OpenTodos[0].ID != "todo_active_12" {
		t.Fatalf("the index should carry the remaining active task: %+v", scoped.OpenTodos)
	}
}

func TestScopeSnapshotLeavesOutPersonalTodos(t *testing.T) {
	index := prompts.Snapshot{OpenTodos: []prompts.SnapshotOpenTodo{{ID: "todo_personal"}}, OpenTodosTotal: 1, OpenTodosLoaded: true}
	if got := Scope(index, "side"); len(got.OpenTodos) != 0 {
		t.Fatalf("a side conversation's index keeps a personal to-do: %+v", got.OpenTodos)
	} else if text := prompts.RenderSnapshot(got); strings.Contains(text, "todo_personal") || strings.Contains(text, "其他开放任务") {
		t.Fatalf("a side conversation's rendered index shows a personal to-do:\n%s", text)
	}
	personal := prompts.Snapshot{
		Tasks:          []prompts.SnapshotTask{{ID: "todo_personal"}},
		OpenTodos:      []prompts.SnapshotOpenTodo{{ID: "todo_personal"}},
		OpenTodosTotal: 1,
		Approvals:      []prompts.SnapshotApproval{{ID: "todo_personal"}},
		Unaccepted:     []prompts.SnapshotAccept{{Title: "todo_personal"}}, UnacceptedTotal: 1,
	}
	got := Scope(personal, "side")
	if len(got.Tasks) != 0 || len(got.OpenTodos) != 0 || len(got.Approvals) != 0 || len(got.Unaccepted) != 0 ||
		got.UnacceptedTotal != 0 || got.OpenTodosTotal != 0 {
		t.Fatalf("a side conversation's snapshot keeps a personal to-do: %+v", got)
	}

}

func TestVisibleRechecksPrivateSpaceWithoutChangingCache(t *testing.T) {
	owner := prompts.SnapshotOwner{Supervisor: "lead"}
	cached := prompts.Snapshot{Tasks: []prompts.SnapshotTask{{Owner: owner}, {Title: "public"}}, OpenTodos: []prompts.SnapshotOpenTodo{{Owner: owner}}, Approvals: []prompts.SnapshotApproval{{Owner: owner}}, Unaccepted: []prompts.SnapshotAccept{{Owner: owner}}, Asked: []prompts.SnapshotAsked{{Asker: "lead"}}, Plans: []prompts.SnapshotPlan{{Supervisors: []string{"lead"}}}, Needs: []prompts.SnapshotAgent{{Space: "space-alpha"}}}
	out := Visible(cached, map[string]bool{"lead": true}, func(space string) bool { return space == "space-alpha" })
	if len(out.Tasks) != 1 || out.Tasks[0].Title != "public" || len(out.OpenTodos)+len(out.Approvals)+len(out.Unaccepted)+len(out.Asked)+len(out.Plans)+len(out.Needs) != 0 {
		t.Fatal(out)
	}
	if got := Visible(cached, nil, nil); len(got.Tasks) != 2 || got.Tasks[0].Owner != owner || len(got.Needs) != 1 {
		t.Fatal("privacy filter changed cached rows")
	}
}

func TestVisiblePrivateAgentWithoutSupervisor(t *testing.T) {
	cached := prompts.Snapshot{Needs: []prompts.SnapshotAgent{{Space: "private"}, {Space: "public"}}, Working: []prompts.SnapshotAgent{{Space: "private"}}}
	got := Visible(cached, nil, func(slug string) bool { return slug == "private" })
	if len(got.Needs) != 1 || got.Needs[0].Space != "public" || len(got.Working) != 0 || len(cached.Needs) != 2 {
		t.Fatal(got)
	}
}

func TestSnapshotHistoryFollowsOpenWorkAndUsesClosureTimeWithinScope(t *testing.T) {
	own := prompts.SnapshotOwner{Supervisor: "lead"}
	older, newer, latest := fitNow.Add(-2*time.Hour), fitNow.Add(-time.Hour), fitNow
	snap := prompts.Snapshot{Tasks: []prompts.SnapshotTask{
		{ID: "other", ClosedAt: &latest},
		{ID: "old", ClosedAt: &older, Owner: own},
		{ID: "done", ClosedAt: &newer, Owner: own},
		{ID: "review", Owner: own},
		{ID: "cancelled", ClosedAt: &latest, Owner: own},
		{ID: "blocked", Owner: own},
	}}
	for scope, want := range map[string][]string{
		"lead": {"review", "blocked", "cancelled", "done"},
		"":     {"review", "blocked", "other", "cancelled"},
	} {
		var got []string
		for _, row := range Scope(snap, scope).Tasks {
			got = append(got, row.ID)
		}
		if !slices.Equal(got, want) {
			t.Errorf("scope %q: got %v, want %v", scope, got, want)
		}
	}
	if snap.Tasks[0].ID != "other" || snap.Tasks[1].ID != "old" {
		t.Fatal("history ranking reordered the shared snapshot")
	}
}

func TestSnapshotCardWindowKeepsStandingRulesAndOpenWork(t *testing.T) {
	card := proto.AssistantEntry{Source: proto.AssistantEntrySource{Card: "choice"}, At: fitNow.Add(-25 * time.Hour)}
	if RecentDecision(card, false, fitNow) || !RecentDecision(card, true, fitNow) || !RecentDecision(card, false, fitNow.Add(-2*time.Hour)) {
		t.Fatal("an unlinked card should expire after one day while an open task keeps its decision")
	}
	card.At = fitNow.Add(-15 * 24 * time.Hour)
	if RecentDecision(card, true, fitNow) {
		t.Fatal("an open task extended its decision past the regular window")
	}
	for _, tag := range []string{"standing", "global", "permanent", proto.RulebookTagPrefix + "release"} {
		card.Tag = []string{tag}
		if !RecentDecision(card, false, fitNow) {
			t.Errorf("lost %q rule", tag)
		}
	}
	card.ExpiresAt = fitNow
	if RecentDecision(card, false, fitNow) {
		t.Fatal("rule outlived its explicit expiry")
	}
}

func TestSnapshotPhoneActivityIsTemporaryAndLocal(t *testing.T) {
	var phone PhoneActivity
	phone.Note("machine", "lead", fitNow)
	if !phone.Active("machine", "lead", fitNow) || phone.Active("other", "lead", fitNow) ||
		phone.Active("machine", "other", fitNow) || phone.Active("machine", "lead", fitNow.Add(30*time.Minute)) {
		t.Fatal("phone activity escaped the conversation or its window")
	}
}

func TestSnapshotUnrelatedActivityDoesNotChangeScopedText(t *testing.T) {
	cached := allSnapshotSections()
	cached.Machines = []prompts.SnapshotMachine{{ID: "server", Online: true}}
	cached.Tasks[0].Owner.Origin = "lead"
	cached.Apps = []prompts.SnapshotApp{{Platform: "iOS", Version: "sample"}}
	cached.Needs = []prompts.SnapshotAgent{{Label: "Outside work"}}
	main := fitSnapshot(Scope(cached, ""))
	scoped := fitSnapshot(Scope(cached, "lead"))
	for _, text := range []string{"- Agents", "Outside work", "Reference notes", "Daily check", "iPhone", "sample", "开放任务：共"} {
		if strings.Contains(scoped, text) || !strings.Contains(main, text) {
			t.Errorf("unexpected scope for %q:\nmain %s\nlead %s", text, main, scoped)
		}
	}
	if !strings.Contains(scoped, "todo_example") || !strings.Contains(scoped, "server") {
		t.Fatalf("lost owned work or machine:\n%s", scoped)
	}
	cached.PhoneOnline, cached.Apps, cached.KB = true, nil, "Other project\n"
	cached.Working, cached.Needs = cached.Needs, nil
	cached.OpenTodosTotal++
	if got := fitSnapshot(Scope(cached, "lead")); got != scoped {
		t.Errorf("unrelated activity changed leader context:\n%s", got)
	}
}

func TestSpaceEngineeringHasOneClockAndSharedLimit(t *testing.T) {
	c := prompts.SpaceContext{Now: time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC), Zone: "UTC", Title: "Team"}
	snap := &prompts.Snapshot{Tasks: []prompts.SnapshotTask{
		{Title: "local-task", Owner: prompts.SnapshotOwner{Origin: "here"}, OriginTitle: "private-title"},
		{Title: "foreign-task", Owner: prompts.SnapshotOwner{Origin: "there"}},
	}}
	for _, lang := range []string{"", "English", "日本語"} {
		c.Language = lang
		got := Space(c, "team", "here", "engineering", []string{"demo"}, snap, 600)
		if strings.Count(got, "03:04") != 1 || !strings.Contains(got, "local-task") || strings.Contains(got, "foreign-task") || strings.Contains(got, "private-title") {
			t.Fatal(got)
		}
		if lang == "English" && (!strings.Contains(got, "Projects: demo") || !strings.Contains(got, "Space activity: ")) {
			t.Fatal(got)
		}
		got = Space(c, "team", "here", "engineering", []string{strings.Repeat("x", 800)}, snap, 600)
		if len([]rune(got)) != 600 || strings.Count(got, "03:04") != 1 {
			t.Fatal(got)
		}
	}
}

// A visitor's snapshot renders none of the owner's own life (their Lark chats and calendar, notifications, questions,
// follow-ups, routines, what the Inbox follows), and keeps the shared work.
func TestVisitorSnapshotLeavesTheOwnersLifeOut(t *testing.T) {
	snap := allSnapshotSections()
	snap.Chats = &prompts.SnapshotChats{AtMe: []prompts.SnapshotChat{{Name: "CHAT-PRIVATE", Unread: 1, Preview: "CHAT-PRIVATE"}}}
	snap.Calendar = &prompts.SnapshotCalendar{Events: []prompts.SnapshotEvent{{Title: "CAL-PRIVATE", Start: fitNow, End: fitNow.Add(time.Hour)}}}
	text := Fit(Visitor(snap, true), snapshotBudget)
	for _, private := range []string{"CHAT-PRIVATE", "CAL-PRIVATE", "Recent notice", "Daily check", "Inbox follow-up", "Reminder", "Choose a date", "Reference notes"} {
		if strings.Contains(text, private) {
			t.Errorf("a visitor's snapshot has %q:\n%s", private, text)
		}
	}
	if !strings.Contains(text, "Example") || !strings.Contains(Fit(Visitor(snap, false), snapshotBudget), "CAL-PRIVATE") {
		t.Errorf("the shared work is gone, or the owner's snapshot lost the calendar:\n%s", text)
	}
}

func TestSnapshotAskedTotalDoesNotLeakThroughScope(t *testing.T) {
	snap := prompts.Snapshot{Asked: []prompts.SnapshotAsked{{TodoID: "todo_ask_public"}, {TodoID: "todo_ask_hidden", Asker: "secret"}}, AskedTotal: 9}
	visible := Visible(snap, map[string]bool{"secret": true}, nil)
	if len(visible.Asked) != 1 {
		t.Fatalf("Visible asked = %d, want 1 after hiding an asker", len(visible.Asked))
	}
	visible.Asked, visible.AskedTotal = prompts.SelectSnapshotAsked(visible.Asked, 8)
	if visible.AskedTotal != 1 {
		t.Fatalf("selected AskedTotal = %d, want 1 after hiding an asker", visible.AskedTotal)
	}
	scoped := Scope(prompts.Snapshot{Asked: []prompts.SnapshotAsked{{TodoID: "todo_ask_a"}}, AskedTotal: 9}, "lead-1")
	scoped.Asked, scoped.AskedTotal = prompts.SelectSnapshotAsked(scoped.Asked, 8)
	if scoped.AskedTotal != 1 {
		t.Fatalf("scoped AskedTotal = %d, want the scoped list count", scoped.AskedTotal)
	}
}

func TestAskRotationReachesOldQuestionsDespiteOtherAskersAndNewArrivals(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	cached := prompts.Snapshot{Now: now, Zone: "UTC"}
	for _, session := range []string{"hidden", "other", "mine"} {
		for i := 0; i < 11; i++ {
			cached.Asked = append(cached.Asked, prompts.SnapshotAsked{TodoID: fmt.Sprintf("%s-%02d", session, i), AskerMachine: "computer", Asker: session, At: now.Add(-time.Duration(130-i) * time.Hour), NeedsRecheck: true})
		}
	}
	var rotation AskRotation
	checks := map[string]bool{}
	for turn := 0; turn < 3; turn++ {
		for i := 0; i < 5; i++ {
			cached.Asked = append(cached.Asked, prompts.SnapshotAsked{TodoID: fmt.Sprintf("new-%d-%d", turn, i), AskerMachine: "computer", Asker: "mine", At: now.Add(-time.Duration(40-turn) * time.Hour), NeedsRecheck: true})
		}
		rotation.Retain(cached.Asked)
		for _, viewer := range [][2]string{{"other-computer", "mine"}, {"computer", "other"}, {"computer", "mine"}} {
			snap := Visible(cached, map[string]bool{"hidden": true}, nil)
			rotation.Select(&snap, viewer[0], viewer[1], 8, false)
			if len(snap.Asked) != 8 || snap.AskedTotal != len(cached.Asked)-11 {
				t.Fatalf("visible: %d/%d", len(snap.Asked), snap.AskedTotal)
			}
			if viewer[0] != "computer" && len(snap.AskChecks()) != 0 {
				t.Fatal("wrong machine selected a check")
			}
			if viewer[1] != "mine" || viewer[0] != "computer" {
				continue
			}
			if len(snap.AskChecks()) != 4 {
				t.Fatalf("checks: %v", snap.AskChecks())
			}
			snap.Omit.Asked = true
			full, direct := prompts.RenderSnapshot(snap), prompts.RenderSnapshotDirect(snap, "English")
			for _, body := range []string{full, direct} {
				if !strings.Contains(body, "ask_unknown") || !strings.Contains(body, "ask_valid") || strings.Contains(body, "hidden-") {
					t.Fatalf("source checks: %s", body)
				}
				for _, id := range snap.AskChecks() {
					if !strings.Contains(body, id) {
						t.Fatalf("lost %s: %s", id, body)
					}
					checks[id] = true
				}
			}
		}
	}
	for i := 0; i < 11; i++ {
		if !checks[fmt.Sprintf("mine-%02d", i)] {
			t.Errorf("question %d was starved: %v", i, checks)
		}
	}
	for _, a := range cached.Asked {
		if a.Mine || !a.NeedsRecheck {
			t.Fatal("selection modified shared cache")
		}
	}
	rotation.Retain(nil)
	if len(rotation.offered) != 0 {
		t.Fatal("forgotten questions remained in the rotation")
	}
}

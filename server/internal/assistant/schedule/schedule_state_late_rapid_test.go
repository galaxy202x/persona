package schedule

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// A model of which scheduled run may write its task's state, and when the write is stored (#42882). The model below
// is the test's own: it never calls the code it checks. The driver applies each step to a real Component through the
// functions the watcher, the recovery and the tool use, then compares the store, the open drafts, the run phases and
// the tool's answer with the model.

// lateStep is one step of a sequence. Indexes are taken modulo what exists, so any sequence is valid input and a
// failing one shrinks well. A step whose precondition does not hold is skipped. Run counts back from the newest run.
// For a write, Session 0 is the run's own conversation and anything else the other one.
type lateStep struct {
	Kind    string // one of lateStepKinds
	Task    int
	Run     int
	Machine int
	Session int
	Minutes int
	Text    string
	Queued  bool // dispatch: the prompt waits in the conversation's queue until a deliver step
}

var lateStepKinds = []string{
	"dispatch",  // a new run of a task starts under watch in a conversation
	"deliver",   // a conversation reaches the oldest prompt waiting in its queue
	"write",     // schedule_state_set with a run's key, from any conversation on any computer
	"timeout",   // the run's watch times out, or reaches its cap
	"needs_you", // the run waits for the owner: its watch ends unconfirmed
	"fail",      // the watcher confirms the turn failed
	"finish",    // the watcher confirms success and commits the draft
	"replaced",  // the watcher sees a newer scheduled prompt in the run's conversation
	"reconcile", // a turn end settles an unconfirmed run after its watch
	"restart",   // the hub restarts: drafts are gone, runs within their cap are watched again
	"edit",      // the owner edits the task's state
	"remove",    // the task is deleted
	"once",      // the task becomes a one-off
	"wait",      // time passes
}

var (
	lateMachines = []string{"mac", "other-mac"} // runs go to the first; the second only ever calls the tool
	lateSessions = []string{"chat-a", "chat-b"}
)

const (
	latePhaseWatched     = "watched"
	latePhaseUnconfirmed = "unconfirmed"
	latePhaseSucceeded   = "succeeded"
	latePhaseFailed      = "failed"
)

// modelDraft is what a run staged, and who staged it.
type modelDraft struct {
	machine, session, text string
	staged                 bool
	bound                  time.Time
}

type modelRun struct {
	id, key  string
	task     int
	session  string
	at       time.Time
	phase    string
	base     uint64 // the state revision the run started from
	saved    uint64 // the revision the run wrote itself, 0 for none
	watchRev uint64 // the revision its watcher holds: the dispatch's, or the task's when the watch was rebuilt
	queued   bool   // its prompt is not in the conversation yet
	draft    *modelDraft
}

type modelTask struct {
	id          string
	exists      bool
	once        bool
	rev         uint64
	text        string
	lastSession string
}

type lateModel struct {
	now      time.Time
	tasks    []*modelTask
	runs     []*modelRun
	sessions map[string][]int // each conversation's scheduled prompts, oldest first, as run indexes
}

// latest is the run whose prompt is the conversation's latest scheduled prompt. A prompt still in the queue is not
// in the conversation.
func (m *lateModel) latest(session string) *modelRun {
	list := m.sessions[session]
	for i := len(list) - 1; i >= 0; i-- {
		if r := m.runs[list[i]]; !r.queued {
			return r
		}
	}
	return nil
}

// superseded: a later run of the same task was sent, whether or not its prompt has left the queue.
func (m *lateModel) superseded(r *modelRun) bool {
	i := slices.Index(m.runs, r)
	return slices.ContainsFunc(m.runs[i+1:], func(later *modelRun) bool { return later.task == r.task })
}

// lateSave is the rule under test: the run saves text when it is still the one entitled to. It reports whether the
// state was stored.
func (m *lateModel) lateSave(r *modelRun, machine, session, text string) bool {
	task := m.tasks[r.task]
	switch {
	case machine != lateMachines[0] || session != r.session:
		return false // another computer or conversation holds the key
	case r.phase != latePhaseWatched && r.phase != latePhaseUnconfirmed:
		return false // confirmed succeeded or failed
	case m.now.Sub(r.at) > 24*time.Hour:
		return false // past the bound
	case !task.exists || task.once:
		return false
	case task.lastSession != session || m.superseded(r):
		return false
	case task.rev != r.base && (r.saved == 0 || task.rev != r.saved):
		return false // someone else saved state since the run started
	}
	task.rev++
	task.text = text
	r.saved = task.rev
	return true
}

// write is the tool's expected answer: "staged", "saved" or "refused".
func (m *lateModel) write(r *modelRun, machine, session, text string) string {
	if latest := m.latest(session); latest == nil || latest != r {
		return "refused" // the key is not the conversation's latest scheduled prompt's
	}
	if r.draft != nil && m.now.Before(r.draft.bound) {
		r.draft.machine, r.draft.session, r.draft.text, r.draft.staged = machine, session, text, true
		return "staged"
	}
	r.draft = nil // a draft past its watch's cap has nobody left to save it
	if m.lateSave(r, machine, session, text) {
		return "saved"
	}
	return "refused"
}

// endWatch closes the run's draft. With save, the watch ended without a verdict and what was staged is saved late.
func (m *lateModel) endWatch(r *modelRun, phase string, save bool) {
	r.phase = phase
	draft := r.draft
	r.draft = nil
	if save && draft != nil && draft.staged {
		m.lateSave(r, draft.machine, draft.session, draft.text)
	}
}

// finish is the watcher's commit for a run it confirmed: true when the run may be recorded as succeeded.
func (m *lateModel) finish(r *modelRun, watchRev uint64) bool {
	task := m.tasks[r.task]
	if r.draft == nil {
		return task.exists && (task.rev != watchRev || r.saved != 0 && r.saved == task.rev)
	}
	draft := r.draft
	if !draft.staged {
		r.draft = nil
		return true
	}
	if draft.session != r.session || draft.machine != lateMachines[0] {
		return false
	}
	if !task.exists || task.once || task.lastSession != r.session || task.rev != watchRev {
		return false
	}
	task.rev++
	task.text = draft.text
	r.saved = task.rev
	r.draft = nil
	return true
}

// lateFataler is what the driver needs of *testing.T and *rapid.T.
type lateFataler interface {
	Fatal(args ...any)
	Fatalf(format string, args ...any)
}

// lateDriver applies steps to the real Component and to the model.
type lateDriver struct {
	t      lateFataler
	c      *Component
	host   *transientTestHost
	model  *lateModel
	device assistantwire.Device
	snaps  map[string]Task   // each watcher's copy of its task
	sent   map[string]string // each run's prompt as it was sent: a conversation's history does not change afterwards
	seq    int
	hits   map[string]int // how often each outcome was reached, so a search that reaches nothing fails
}

func newLateDriver(t *testing.T, tasks int) *lateDriver {
	t.Helper()
	c, host, _ := newTransientHarness(t, "patrol-0", context.Background())
	d := &lateDriver{t: t, c: c, host: host, snaps: map[string]Task{}, sent: map[string]string{}, hits: map[string]int{},
		device: assistantwire.Device{ID: lateMachines[0], Name: "Example computer", Online: true},
		model:  &lateModel{now: time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC), sessions: map[string][]int{}}}
	list := make([]Task, tasks)
	for i := range list {
		list[i] = Task{ID: fmt.Sprintf("patrol-%d", i), Title: fmt.Sprintf("Patrol %d", i), Prompt: "Report only new issues.",
			Repeat: RepeatInterval, EveryMinutes: 60, Enabled: true, MachineID: lateMachines[0]}
		d.model.tasks = append(d.model.tasks, &modelTask{id: list[i].ID, exists: true})
	}
	d.attach()
	sc, err := c.LockedSchedule(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	err = c.SaveLocked(sc, list)
	sc.Mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// attach gives the Component the model's clock.
func (d *lateDriver) attach() {
	d.c.sched.now = func() time.Time { return d.model.now }
}

func (d *lateDriver) task(i int) (Task, bool) {
	tasks, _ := scheduleState(d.c)
	j := slices.IndexFunc(tasks, func(t Task) bool { return t.ID == d.model.tasks[i].id })
	if j < 0 {
		return Task{}, false
	}
	return tasks[j], true
}

func (d *lateDriver) record(r *modelRun) ScheduleRun {
	_, runs := scheduleState(d.c)
	i := slices.IndexFunc(runs, func(run ScheduleRun) bool { return run.ID == r.id })
	if i < 0 {
		d.t.Fatalf("run %s is not recorded", r.id)
	}
	return runs[i]
}

// transcript is the conversation's scheduled prompts as the node pages them.
func (d *lateDriver) transcript(session string) []proto.Item {
	var items []proto.Item
	for n, i := range d.model.sessions[session] {
		r := d.model.runs[i]
		if r.queued {
			continue
		}
		items = append(items,
			proto.Item{ID: "prompt-" + r.id, Seq: 2*n + 1, TS: r.at, Role: "user", Kind: proto.KindText, Text: d.sent[r.id]},
			proto.Item{ID: "reply-" + r.id, Seq: 2*n + 2, TS: r.at, Role: "assistant", Kind: proto.KindText, Text: "Working on it."})
	}
	return items
}

func (d *lateDriver) apply(step lateStep) {
	m := d.model
	ctx := context.Background()
	var r *modelRun
	if len(m.runs) > 0 {
		r = m.runs[len(m.runs)-1-step.Run%len(m.runs)]
	}
	ti := step.Task % len(m.tasks)
	switch step.Kind {
	case "wait":
		m.now = m.now.Add(time.Duration(step.Minutes) * time.Minute)
	case "dispatch":
		mt := m.tasks[ti]
		task, ok := d.task(ti)
		if !mt.exists || mt.once || !ok {
			return
		}
		session := lateSessions[step.Session%len(lateSessions)]
		d.seq++
		run := &modelRun{id: fmt.Sprintf("run_%03d", d.seq), task: ti, session: session, at: m.now,
			phase: latePhaseWatched, base: mt.rev, watchRev: mt.rev, queued: step.Queued}
		// Opening a draft also drops any draft a lost watcher left behind.
		for _, other := range m.runs {
			if other.draft != nil && m.now.Sub(other.draft.bound) >= 30*time.Minute {
				other.draft = nil
			}
		}
		run.key = d.c.OpenTaskStateDraftFor(task.ID, run.id)
		run.draft = &modelDraft{bound: m.now.Add(2 * time.Hour)}
		task.promptRunID, task.StateRunKey = run.id, run.key
		d.snaps[run.id] = task
		d.sent[run.id] = prompts.MessageSourceText(TaskPrompt(task, m.now, m.now, time.UTC, false, false, true), TaskMessageSource(task))
		d.c.RecordRun(ScheduleRun{ID: run.id, Kind: task.Kind(), RefID: task.ID, Title: task.Title, Due: m.now, At: m.now,
			Of: m.now, Status: RunOK, Phase: assistantwire.ScheduleAccepted, MachineID: lateMachines[0], SessionID: session,
			StateClaim: runStateClaim{Bound: true, Base: task.StateNote.Rev()}})
		d.c.holdTaskStateDraft(run.key, d.c.runWatchCapAt(m.now, m.now))
		m.runs = append(m.runs, run)
		m.sessions[session] = append(m.sessions[session], len(m.runs)-1)
		mt.lastSession = session
	case "deliver":
		for _, i := range m.sessions[lateSessions[step.Session%len(lateSessions)]] {
			if m.runs[i].queued {
				m.runs[i].queued = false
				break
			}
		}
	case "write":
		if r == nil {
			return
		}
		machine, session := lateMachines[step.Machine%len(lateMachines)], r.session
		if step.Session != 0 {
			session = lateSessions[(slices.Index(lateSessions, r.session)+1)%len(lateSessions)]
		}
		want := m.write(r, machine, session, step.Text)
		d.host.setItems(d.transcript(session)...)
		result, err := d.c.ToolScheduleStateSet(ctx, machine, session, stateSetArgs(r.key, step.Text))
		got := "refused"
		switch {
		case err == nil && strings.Contains(result, "not yet saved"):
			got = "staged"
		case err == nil && result == "State saved.":
			got = "saved"
		case err == nil:
			d.t.Fatalf("unknown tool answer %q", result)
		case !strings.Contains(err.Error(), "not saved") && !strings.Contains(err.Error(), "must come from the current scheduled turn"):
			d.t.Fatalf("a refusal that does not say the state was not saved: %v", err)
		}
		d.hits["write "+want]++
		if want == "saved" && r.phase == latePhaseWatched {
			d.hits["saved under a watch without a draft"]++
		}
		if got != want {
			d.t.Fatalf("schedule_state_set for %s from %s/%s answered %s (%q, %v), the model says %s", r.id, machine, session, got, result, err, want)
		}
	case "timeout", "needs_you":
		if r == nil || r.phase != latePhaseWatched {
			return
		}
		rec := d.record(r)
		if step.Kind == "timeout" {
			if err := d.c.recordScheduledWatchUnknown(ctx, d.snaps[r.id], rec, &d.device); err != nil {
				d.t.Fatal(err)
			}
		} else {
			rec.Phase = assistantwire.ScheduleUnconfirmed
			if _, err := d.c.UpdateRunResult(rec, RunOK, "", true); err != nil {
				d.t.Fatal(err)
			}
		}
		d.c.closeTaskStateDraft(r.key, rec, true)
		before := m.tasks[r.task].rev
		m.endWatch(r, latePhaseUnconfirmed, true)
		if m.tasks[r.task].rev != before {
			d.hits["staged state saved when the watch ended"]++
		}
	case "fail":
		if r == nil || r.phase != latePhaseWatched {
			return
		}
		rec := d.record(r)
		rec.Phase = assistantwire.ScheduleFailed
		d.c.UpdateRun(rec, RunFailed, "the turn failed", true)
		d.c.closeTaskStateDraft(r.key, rec, false)
		m.endWatch(r, latePhaseFailed, false)
	case "replaced":
		if r == nil || r.phase != latePhaseWatched || m.latest(r.session) == r {
			return
		}
		rec := d.record(r)
		rec.Phase = assistantwire.ScheduleUnconfirmed
		if _, err := d.c.UpdateRunResult(rec, RunOK, "", true); err != nil {
			d.t.Fatal(err)
		}
		d.c.closeTaskStateDraft(r.key, rec, false)
		m.endWatch(r, latePhaseUnconfirmed, false)
	case "finish":
		if r == nil || r.phase != latePhaseWatched || m.latest(r.session) != r {
			return
		}
		rec := d.record(r)
		hadDraft := r.draft != nil
		ok := m.finish(r, r.watchRev)
		d.hits[fmt.Sprintf("finish draft=%t ok=%t", hadDraft, ok)]++
		err := d.c.FinishTaskState(ctx, d.snaps[r.id], rec)
		if (err == nil) != ok {
			d.t.Fatalf("the watcher's commit for %s returned %v, the model says saved=%t", r.id, err, ok)
		}
		if ok {
			if _, err := d.c.UpdateRunResultMissing(rec, RunOK, "", true); err != nil {
				d.t.Fatal(err)
			}
			m.endWatch(r, latePhaseSucceeded, false)
		} else {
			if err := d.c.recordScheduledWatchUnknown(ctx, d.snaps[r.id], rec, &d.device); err != nil {
				d.t.Fatal(err)
			}
			m.endWatch(r, latePhaseUnconfirmed, false)
		}
		d.c.closeTaskStateDraft(r.key, rec, false)
	case "reconcile":
		task, exists := Task{}, false
		if r != nil {
			task, exists = d.task(r.task)
		}
		if r == nil || r.phase != latePhaseUnconfirmed || m.latest(r.session) != r || !exists {
			return
		}
		rec := d.record(r)
		task.StateRunKey = r.key
		ok := m.finish(r, m.tasks[r.task].rev)
		d.hits[fmt.Sprintf("reconcile ok=%t", ok)]++
		err := d.c.FinishTaskState(ctx, task, rec)
		if (err == nil) != ok {
			d.t.Fatalf("settling %s after its watch returned %v, the model says settled=%t", r.id, err, ok)
		}
		if ok {
			rec.Phase = assistantwire.ScheduleSucceeded
			d.c.UpdateRun(rec, RunOK, "", true)
			r.phase = latePhaseSucceeded
		}
	case "restart":
		d.c = NewWithFeatures(d.host, nil, nil, d.host.PushRoutine)
		d.attach()
		for _, run := range m.runs {
			run.draft = nil
			if run.phase != latePhaseWatched {
				continue
			}
			rec := d.record(run)
			mt := m.tasks[run.task]
			capAt := run.at.Add(2 * time.Hour)
			task, exists := d.task(run.task)
			if !exists || !m.now.Before(capAt) {
				if err := d.c.recordScheduledWatchUnknown(ctx, d.snaps[run.id], rec, &d.device); err != nil {
					d.t.Fatal(err)
				}
				run.phase = latePhaseUnconfirmed
				continue
			}
			// Within its cap the watch is rebuilt on the task as it is now, with a draft only at the run's revision.
			task.promptRunID, task.StateRunKey = run.id, run.key
			d.snaps[run.id] = task
			run.watchRev = mt.rev
			if !mt.once && mt.rev == run.base {
				d.c.restoreTaskStateDraft(run.key, task.ID, run.id, capAt)
				run.draft = &modelDraft{bound: capAt}
			}
		}
	case "edit", "remove", "once":
		mt := m.tasks[ti]
		if !mt.exists {
			return
		}
		sc, err := d.c.LockedSchedule(ctx)
		if err != nil {
			d.t.Fatal(err)
		}
		tasks := slices.Clone(sc.Tasks)
		i := sc.IndexLocked(mt.id)
		switch step.Kind {
		case "edit":
			tasks[i].StateNote = NextTaskState(tasks[i].StateNote, step.Text, m.now)
			mt.rev, mt.text = mt.rev+1, step.Text
		case "remove":
			tasks = slices.Delete(tasks, i, i+1)
			mt.exists = false
		case "once":
			tasks[i].Repeat = RepeatOnce
			mt.once = true
		}
		err = d.c.SaveLocked(sc, tasks)
		sc.Mu.Unlock()
		if err != nil {
			d.t.Fatal(err)
		}
	default:
		d.t.Fatalf("unknown step %q", step.Kind)
	}
	d.check(step)
}

// check compares what the hub holds with the model after a step: the stored state of every task, the open drafts and
// each run's phase.
func (d *lateDriver) check(step lateStep) {
	m := d.model
	var stored []Task
	if ok, err := d.host.Store().Setting(context.Background(), TasksKey, &stored); err != nil || !ok {
		d.t.Fatalf("read stored tasks: found=%t err=%v", ok, err)
	}
	for _, mt := range m.tasks {
		i := slices.IndexFunc(stored, func(t Task) bool { return t.ID == mt.id })
		if (i >= 0) != mt.exists {
			d.t.Fatalf("after %+v: task %s stored=%t, the model says exists=%t", step, mt.id, i >= 0, mt.exists)
		}
		if i < 0 {
			continue
		}
		rev, text := stored[i].StateNote.Rev(), ""
		if stored[i].StateNote != nil {
			text = stored[i].StateNote.Text
		}
		if rev != mt.rev || text != mt.text {
			d.t.Fatalf("after %+v: task %s stored state = %q at revision %d, the model says %q at %d", step, mt.id, text, rev, mt.text, mt.rev)
		}
	}
	want := map[string]bool{}
	for _, r := range m.runs {
		if r.draft != nil {
			want[r.key] = r.draft.staged
		}
	}
	got := map[string]bool{}
	d.c.sched.Mu.Lock()
	for key, draft := range d.c.sched.StateDrafts {
		got[key] = draft.Session != ""
	}
	d.c.sched.Mu.Unlock()
	if !maps.Equal(got, want) {
		d.t.Fatalf("after %+v: %d drafts open (staged: %v), the model says %d (%v)", step, len(got), got, len(want), want)
	}
	for _, r := range m.runs {
		rec := d.record(r)
		phase := map[assistantwire.ScheduleRunPhase]string{
			assistantwire.ScheduleAccepted: latePhaseWatched, assistantwire.ScheduleRunning: latePhaseWatched,
			assistantwire.ScheduleUnconfirmed: latePhaseUnconfirmed, assistantwire.ScheduleSucceeded: latePhaseSucceeded,
			assistantwire.ScheduleFailed: latePhaseFailed,
		}[rec.Phase]
		if phase != r.phase {
			d.t.Fatalf("after %+v: run %s is %q, the model says %s", step, r.id, rec.Phase, r.phase)
		}
		if r.draft != nil && r.phase != latePhaseWatched {
			d.t.Fatalf("after %+v: run %s keeps a draft without a watcher", step, r.id)
		}
	}
}

func TestRapidLateTaskState(t *testing.T) {
	// Writes and dispatches are drawn more often than the rest, and mostly from the run's own computer: a uniform
	// draw spends nearly every write on a refusal for the wrong caller.
	kinds := append(slices.Clone(lateStepKinds), "dispatch", "dispatch", "write", "write", "write", "write", "write", "write",
		"timeout", "finish", "finish", "finish", "reconcile", "restart", "restart", "edit", "wait", "wait")
	step := rapid.Custom(func(rt *rapid.T) lateStep {
		return lateStep{
			Kind:    rapid.SampledFrom(kinds).Draw(rt, "kind"),
			Task:    rapid.IntRange(0, 1).Draw(rt, "task"),
			Run:     rapid.SampledFrom([]int{0, 0, 0, 0, 1, 1, 2, 3}).Draw(rt, "run"),
			Machine: rapid.SampledFrom([]int{0, 0, 0, 0, 0, 0, 1}).Draw(rt, "machine"),
			Session: rapid.SampledFrom([]int{0, 0, 0, 0, 0, 1}).Draw(rt, "session"),
			Minutes: rapid.SampledFrom([]int{1, 20, 45, 100, 130, 700, 1500}).Draw(rt, "minutes"),
			Text:    rapid.SampledFrom([]string{"", "cursor-a", "cursor-b", "cursor-c"}).Draw(rt, "text"),
			Queued:  rapid.SampledFrom([]bool{false, false, false, true}).Draw(rt, "queued"),
		}
	})
	hits := map[string]int{}
	rapid.Check(t, func(rt *rapid.T) {
		d := newLateDriver(t, 2)
		d.t = rt
		// A short sequence cannot reach a late write at all, so the lower bound is what makes the search worth running.
		for _, s := range rapid.SliceOfN(step, 60, 120).Draw(rt, "steps") {
			d.apply(s)
		}
		for outcome, n := range d.hits {
			hits[outcome] += n
		}
	})
	// The property says nothing unless the search reached the outcomes it is about. A watcher left without a draft
	// is reached too rarely to demand of a random search: the fixed sequences below cover it.
	for _, outcome := range []string{
		"write staged", "write saved", "write refused", "staged state saved when the watch ended",
		"finish draft=true ok=true", "finish draft=true ok=false", "reconcile ok=true", "reconcile ok=false",
	} {
		if hits[outcome] == 0 {
			t.Errorf("the search never reached %q: %v", outcome, hits)
		}
	}
	t.Logf("outcomes reached: %v", hits)
}

// Sequences worth keeping apart from the random search: the five ways the state used to be lost, the refusals, and
// the sequences the search itself found wrong while this change was written.
func TestLateTaskStateFixedSequences(t *testing.T) {
	dispatch := lateStep{Kind: "dispatch"}
	write := func(text string) lateStep { return lateStep{Kind: "write", Text: text} }
	wait := func(minutes int) lateStep { return lateStep{Kind: "wait", Minutes: minutes} }
	queued := lateStep{Kind: "dispatch", Queued: true}
	writeOlder := func(text string) lateStep { return lateStep{Kind: "write", Run: 1, Text: text} } // the run before the newest
	for name, tc := range map[string]struct {
		steps []lateStep
		text  string // the first task's stored state at the end
		rev   uint64
	}{
		"queued past the deadline, then delivered":       {[]lateStep{queued, wait(31), {Kind: "timeout"}, wait(130), write("early"), {Kind: "deliver"}, write("a")}, "a", 1},
		"a newer run still in the queue":                 {[]lateStep{dispatch, {Kind: "timeout"}, queued, writeOlder("a")}, "", 0},
		"a late write under a watch, then its commit":    {[]lateStep{dispatch, wait(130), write("a"), {Kind: "finish"}, write("b")}, "a", 1},
		"a rebuilt watch without a draft cannot confirm": {[]lateStep{dispatch, {Kind: "edit", Text: "owner"}, wait(45), {Kind: "restart"}, write("a"), {Kind: "finish"}}, "owner", 1},
		"timeout, then a late write":                     {[]lateStep{dispatch, wait(31), {Kind: "timeout"}, write("a")}, "a", 1},
		"needs_you, then a late write hours later":       {[]lateStep{dispatch, {Kind: "needs_you"}, wait(700), write("a")}, "a", 1},
		"past two hours without any watch step":          {[]lateStep{dispatch, wait(130), write("a")}, "a", 1},
		"restart past the cap, then a late write":        {[]lateStep{dispatch, wait(130), {Kind: "restart"}, write("a")}, "a", 1},
		"restart within the cap stages again":            {[]lateStep{dispatch, wait(45), {Kind: "restart"}, write("a"), {Kind: "finish"}}, "a", 1},
		"staged, then the watch times out":               {[]lateStep{dispatch, write("a"), wait(31), {Kind: "timeout"}}, "a", 1},
		"staged, then the turn fails":                    {[]lateStep{dispatch, write("a"), {Kind: "fail"}}, "", 0},
		"a failed run cannot write late":                 {[]lateStep{dispatch, {Kind: "fail"}, write("a")}, "", 0},
		"a confirmed run cannot write late":              {[]lateStep{dispatch, write("a"), {Kind: "finish"}, write("b")}, "a", 1},
		"the same run writes late twice":                 {[]lateStep{dispatch, {Kind: "timeout"}, write("a"), write("b")}, "b", 2},
		"a late write settles the run at its turn end":   {[]lateStep{dispatch, {Kind: "needs_you"}, write("a"), {Kind: "reconcile"}, write("b")}, "a", 1},
		"an owner's edit closes the late write":          {[]lateStep{dispatch, {Kind: "timeout"}, {Kind: "edit", Text: "owner"}, write("a")}, "owner", 1},
		"an owner's edit after the run's own write":      {[]lateStep{dispatch, {Kind: "timeout"}, write("a"), {Kind: "edit", Text: "owner"}, write("b")}, "owner", 2},
		"a newer run in the same conversation":           {[]lateStep{dispatch, {Kind: "timeout"}, dispatch, writeOlder("a")}, "", 0},
		"a newer run in another conversation":            {[]lateStep{dispatch, {Kind: "timeout"}, {Kind: "dispatch", Session: 1}, writeOlder("a")}, "", 0},
		"another conversation holds the key":             {[]lateStep{dispatch, {Kind: "timeout"}, {Kind: "write", Session: 1, Text: "a"}}, "", 0},
		"another computer holds the key":                 {[]lateStep{dispatch, {Kind: "timeout"}, {Kind: "write", Machine: 1, Text: "a"}}, "", 0},
		"more than a day later":                          {[]lateStep{dispatch, {Kind: "timeout"}, wait(1500), write("a")}, "", 0},
		"the task became a one-off":                      {[]lateStep{dispatch, {Kind: "timeout"}, {Kind: "once"}, write("a")}, "", 0},
		"the task was deleted":                           {[]lateStep{dispatch, {Kind: "timeout"}, {Kind: "remove"}, write("a")}, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			d := newLateDriver(t, 2)
			for _, s := range tc.steps {
				d.apply(s)
			}
			if first := d.model.tasks[0]; first.exists && (first.text != tc.text || first.rev != tc.rev) {
				t.Fatalf("the model ends with %q at revision %d, the case expects %q at %d", first.text, first.rev, tc.text, tc.rev)
			}
		})
	}
}

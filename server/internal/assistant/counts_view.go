package assistant

import (
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/fleetlive"
	"github.com/nwverse/persona/server/internal/assistant/kernel/assembly"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/traytell"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/domainkit/opt"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The counts view (docs/protocol/counts.md, step 7a of docs/plans/plan-derived-counts.md): the counts people see, as
// this manager works them out, told the hub (counts.view) for the clients to draw instead of counting themselves.
// The live loop makes it in each round from the agents and cards the Live Activity's state and Persona Link's summary
// are made from, after the state is told, so the three agree and a badge is never ahead of the lists the round
// published. fleetcount decides which Agents rows and Persona cards count. fleetcountadapt writes the view's shape, row
// keys and held reasons. This file adds the view's place in this run: its epoch, rev, as_of and
// build, and when it is told. The view's to-dos count is the to-do list's own (countsTodos): the counts
// GET /api/v1/todos answers, kept from the last whole-list read.

// sessionTitle is an agent's title for people before it is clipped (task_close_work.go).
var sessionTitle = fleetlive.SessionTitle

// liveState is what the live loop's rounds keep in the root: the counts view's and the trays' tellers, and the
// lazily made fleet-live component.
type liveState struct {
	component atomic.Pointer[fleetlive.Component]

	counts countsTeller
	trays  traytell.Teller
}

func (s *Service) fleetLive() *fleetlive.Component {
	l := &s.fleet.live
	if c := l.component.Load(); c != nil {
		return c
	}
	l.component.CompareAndSwap(nil, assembly.NewFleetLive(s, assembly.FleetLivePorts{
		Computers: func() ports.Devices { return s.devs },
		Cutoffs:   func() map[[2]string]time.Time { return s.supersededCutoffs() },
		DecoratedInto: func(machine string, buf []proto.Session, cutoffs map[[2]string]time.Time) []proto.Session {
			return s.decoratedInto(machine, buf, inventoryOption{round: &roundCutoffs{m: cutoffs}})
		},
		FleetMachines: func() []fleetlive.Machine {
			machines := s.fleetMachines()
			out := make([]fleetlive.Machine, len(machines))
			for i, m := range machines {
				out[i] = fleetlive.NewMachine(m.ID, m.Name)
			}
			return out
		},
		FleetOn:                   s.fleetOn,
		ForgetCountsTold:          l.counts.view.ForgetTold,
		HideAgentIntroducedUnread: s.hideAgentIntroducedUnread,
		Hub:                       func() ports.Hub { return s.hub },
		MachineName:               s.machineName,
		MutedAs:                   s.mutedAs,
		PruneRemovedFoldMachines:  s.pruneRemovedFoldMachines,
		TellCounts:                s.tellCounts,
		TellTrays:                 s.tellTrays,
		TodoCounts:                l.counts.todos.kept,
		TurnStarts:                func() func(key string) time.Time { return s.turnsBook().StartOf },
		VisiblePendingCards: func(cutoffs map[[2]string]time.Time) ([]proto.Interaction, map[string]bool) {
			return s.visiblePendingCards(inventoryOption{round: &roundCutoffs{m: cutoffs}})
		},
	}))
	return l.component.Load()
}

// countsTeller is what the live loop keeps of the counts view between rounds: this run's epoch, the rev of the last
// view made, its counts and totals as JSON (to tell a new view from a repeat) and the view as told. A view goes up a
// rev only when its counts or totals change; one the hub was not given (it was away, or it connected again since) is
// told again as it was.
type countsTeller struct {
	view  traytell.CountsViewTeller
	todos countsTodos // the to-do list's counts; the list reads keep them, under a lock of their own
}

// tellCounts tells the hub this round's counts view: a new rev when its counts changed, as_of now, and the view the
// hub was last told again when it was not given it yet (liveChanged(true) after a handshake). A round whose counts did
// not change tells nothing.
func (s *Service) tellCounts(v assistantwire.CountsView) {
	t := &s.fleet.live.counts
	if t.todos.kept().IsNone() {
		s.todosCountSoon() // this run has not counted its to-dos yet, or could not: no change may push them for a while
	}
	view, needTell, err := t.view.Prepare(v, s.build)
	if err != nil {
		s.logf("counts: the view does not encode: %v", err)
		return
	}
	if needTell && s.hub.Tell(assistantwire.EventCountsView, rpc.Marshaled(view)) == nil { // json.Marshal's bytes, as they are
		t.view.MarkTold()
	}
}

// tellTrays tells the apps each conversation's tray that changed this round (traytell, #25810): sorted from the to-dos
// as the list last read them, this round's agents (quiet tasks' too) and cards, and the plans the to-dos name.
func (s *Service) tellTrays(agents, quiet []fleetlive.Input, ixs []proto.Interaction) {
	ctx := context.Background()
	gen, rows := s.fleet.live.counts.todos.tracker.Snapshot()
	cfg := s.settings(ctx)
	in := assistantwire.TrayInput{Main: wireids.ConversationID(cfg.Main), BackgroundSupervisor: wireids.SessionID(cfg.BackgroundSupervisor), Interactions: ixs, Now: time.Now()}
	plans := func(ids []string) map[string]assistantwire.TrayPlan {
		if st := s.store(); st != nil { // a plan is decoded again only once its row changed (#34657)
			return traytell.PlanMap(ctx, &s.fleet.live.trays, ids, st.TaskPlansByID)
		}
		raw, _ := s.planReads().byID(ctx, ids)
		return traytell.PlansFrom(raw, trayPlanFrom)
	}
	for _, ev := range s.fleet.live.trays.Round(gen, rows, plans, in, traytell.Sessions(agents, quiet), zoneOf(cfg.Timezone)) {
		s.conversationEvent(ctx, string(ev.Conversation), assistantwire.ConversationTrayEvent{Type: assistantwire.ConversationTrayChanged, Conversation: ev.Conversation, Tray: ev.Tray})
	}
}

func trayPlanFrom(p *TaskPlan) (assistantwire.TrayPlan, bool) {
	if p == nil {
		return assistantwire.TrayPlan{}, false
	}
	return traytell.BuildPlan(p.ID, p.Conversation, p.State, p.Space, p.CreatedAt, p.Tasks != nil, len(p.Tasks), func(i int) (string, string) {
		return p.Tasks[i].TodoID, p.Tasks[i].Error
	}), true
}

// countsTodos is the to-do list's counts the view carries as todos_needs_you (docs/protocol/counts.md): the Counts() of
// the whole list's projection, the call GET /api/v1/todos answers its counts with (todoProjection.counts), as the
// manager last worked it out. Every whole-list read keeps its counts (todosCounted). Every {"type":"todos"} has each
// app read the list again; once todosCountSettle passed after one that no such read followed, the manager reads the
// list itself (todosCountSoon), so the number follows the list while no app is open too. None until the to-dos are
// first counted: the view then leaves the count out, which reads as unknown, never 0, and each round asks for a count
// until one is kept.
type countsTodos struct {
	tracker traytell.CountsTracker          // kept counts, typed tray-row snapshot, and recount guard
	runs    sync.WaitGroup                  // the recount scheduled or running: the tests' drain waits for it
	after   func(d time.Duration, f func()) // tests: a fake clock's timers
}

// todosCountSettle is how long the manager waits after a {"type":"todos"} for an app's read of the list, which counts
// it, before it reads the list itself.
const todosCountSettle = time.Second

// kept is the to-do list's counts the view carries: the last kept, or none before the to-dos were first counted.
func (t *countsTodos) kept() opt.Option[assistantwire.TodoCounts] { return t.tracker.Kept() }

// todosCounted keeps the counts of p, the whole list's projection of to-dos read while gen {"type":"todos"} had gone
// out (taken before they were read, todoViewGen), for the counts view, and has the live loop make the view again (one
// whose counts did not change tells nothing). Counts of to-dos read before the kept ones' last push are older and
// change nothing.
func (s *Service) todosCounted(gen, writes uint64, p todoProjection, list []listedTodo) {
	s.todosCountedWith(gen, writes, p.counts(), p, list, s.todoViewNow())
}

func (s *Service) todosCountedWith(gen, writes uint64, counts assistantwire.TodoCounts, p todoProjection, list []listedTodo, now time.Time) {
	t := &s.fleet.live.counts.todos
	if t.tracker.Stale(gen) || writes != s.trevision.writes.Load() {
		return
	}
	trayRows := []assistantwire.TrayTodo{}
	if list != nil {
		trayRows = traytell.FromProjection(p.facts, p.views, p.waits, p.primaryWaits, now, func(i int, dst *assistantwire.TrayTodo) {
			if i < len(list) {
				applyTrayExtra(&list[i], dst)
			}
		})
	}
	rows := traytell.CachedRows(&s.fleet.live.trays, gen, func() []assistantwire.TrayTodo { return trayRows })
	if t.tracker.AcceptFenced(gen, counts, rows, func(commit func(bool)) {
		s.trevision.publish.Lock()
		commit(writes == s.trevision.writes.Load())
		s.trevision.publish.Unlock()
	}) {
		s.fleetLive().LiveChanged(false)
	}
}

func applyTrayExtra(row *listedTodo, dst *assistantwire.TrayTodo) {
	traytell.ApplyWireDetails(dst, row.ItemType, row.Audience, row.PrerequisiteBlockers, row.DecisionLater, row.RepoGate, row.ChildSummary)
	if row.Ask != nil && dst.Ask != nil {
		dst.Ask.Questions = traytell.CloneQuestions(row.Ask.Questions)
	}
	if row.Delivery != nil && dst.Delivery != nil {
		dst.Delivery.Unblock = row.Delivery.Unblock
	}
	if row.ResultReport != nil {
		dst.ResultReport = &assistantwire.TrayResultReport{State: assistantwire.TrayReportState(row.ResultReport.State)}
	}
	if row.Check != nil {
		dst.Check = &assistantwire.TrayCheck{Verdict: row.Check.Verdict}
	}
	if row.Brief != nil {
		dst.Brief = &assistantwire.TrayBrief{Goal: row.Brief.Goal}
	}
	if row.Responsible != nil {
		dst.Responsible = &assistantwire.TrayResponsible{Kind: assistantwire.TrayResponsibleKind(row.Responsible.Kind), Name: row.Responsible.Name}
	}
}

// todosCountSoon has the manager count the to-dos itself once todosCountSettle passed (todosRecount), unless a recount
// waits or reads already. Only a running manager that carries the fleet counts them: one without it tells no view, and
// before Run (a test on the real clock) nothing would stop the timer.
func (s *Service) todosCountSoon() {
	t := &s.fleet.live.counts.todos
	if !s.fleetOn() || s.runCtx().Err() != nil || s.running.Load() == nil && t.after == nil {
		return
	}
	t.tracker.Schedule(todosCountSettle, &t.runs, t.after, s.todosRecount)
}

// todosRecount reads the live to-do subset to refresh badge counts and tray rows, unless a
// read of the to-dos since the last {"type":"todos"} counted them already or the manager stopped. It stays armed until
// its read ends: on a slow store that read takes up to its 30 s, and a round or a {"type":"todos"} meanwhile starts no
// second one. A {"type":"todos"} that went out while it waited or read found it armed, so it arms the next recount
// itself once it is done; a round that asked meanwhile asks again the next round.
func (s *Service) todosRecount() {
	s.fleet.live.counts.todos.tracker.Recount(s.todoViewGen, func() bool { return s.runCtx().Err() == nil }, s.todosRead, s.todosCountSoon)
}

// todosRead is a recount's lightweight read of the live to-dos; its failure is logged once, until a count is kept.
func (s *Service) todosRead() {
	ctx, cancel := context.WithTimeout(db.Background(s.runCtx()), 30*time.Second)
	defer cancel()
	if err := s.countTodosLight(ctx); err != nil && s.fleet.live.counts.todos.tracker.MarkFailing() {
		s.logf("counts: the to-dos could not be counted: %v", err)
	}
}

func (s *Service) countTodosLight(ctx context.Context) error {
	gen, writes := s.todoViewGen(), s.trevision.writes.Load()
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return err
	}
	defer s.todos.window.Pin()()
	cfg, _ := s.settingsLastGood(ctx)
	now, loc := s.todoViewNow(), zoneOf(cfg.Timezone)
	lister, _ := s.store().(traytell.CanonicalLifecycleLister)
	stateLister, _ := s.store().(traytell.TodoStateLister)
	nonClosed, err := traytell.LoadNonClosedLifecycles(ctx, lister, stateLister, func() []string {
		s.todos.mu.RLock()
		defer s.todos.mu.RUnlock()
		return traytell.ColdLifecycleCandidates(len(s.todos.todos), now, func(yield func(string, bool, *time.Time)) {
			for _, t := range s.todos.todos {
				if t != nil {
					yield(t.ID, t.closedForGood(), t.DoneAt)
				}
			}
		})
	})
	if err != nil {
		return err
	}
	s.todos.mu.RLock()
	countMissing := s.todos.window.ColdCountLocked()
	liveIDs, coldDone := traytell.SelectLiveIDs(len(s.todos.todos), now, func(yield func(string, bool, *time.Time, string, bool, string, []string)) {
		for _, t := range s.todos.todos {
			if t != nil {
				yield(t.ID, traytell.CanonicalClosed(nonClosed[t.ID], t.closedForGood()), t.DoneAt, t.Origin, len(t.Agents) > 0, t.PartOf, t.After)
			}
		}
	})
	list := make([]listedTodo, 0, len(liveIDs))
	for id := range liveIDs {
		if t := s.todos.todos[id]; t != nil {
			list = append(list, listedTodo{Todo: formatOwnedTodo(copyTodoLocked(t)), hasChildren: len(s.todos.childrenByTodo[id]) > 0})
		}
	}
	s.todos.mu.RUnlock()
	absent, err := countMissing(ctx)
	if err != nil {
		return err
	}
	list, err = s.hydrateTodoReadRows(ctx, list, false, true, true, liveIDs, loc)
	if err != nil {
		return err
	}
	var superseded map[string][2]string
	if slices.ContainsFunc(list, func(row listedTodo) bool { return row.StartError != "" }) {
		superseded = s.todoSupersededFor(list, now)
	}
	s.populateTodoEffectiveDirections(list, s.todoDirectionLabels(ctx, cfg))
	p := s.projectTodoReads(ctx, list, now, superseded, cfg, true, true)
	if p.err != nil {
		return p.err
	}
	applyTodoProjection(list, p)
	if s.todoViewsSeen(gen, writes, p, liveIDs) {
		s.todoViewDiffers()
	}
	if p.taskListErr == nil && writes == s.trevision.writes.Load() && gen == s.todoViewGen() {
		counts := p.counts()
		// Every excluded cold row is closed-for-good beyond LiveWindow with no live parent/dep/agent link, so it belongs strictly to Sections.Done.
		counts.Sections.Done += coldDone + absent
		s.todosCountedWith(gen, writes, counts, p, list, now)
	}
	return nil
}

// todosCountStop stops a recount's timer once Run's context ended (the tests' drain); a recount already running
// finishes, and one that fires later finds the context ended.
func (s *Service) todosCountStop() {
	s.fleet.live.counts.todos.tracker.Stop(&s.fleet.live.counts.todos.runs)
}

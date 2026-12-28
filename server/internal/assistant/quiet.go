package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/cardpolicy"
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// Quiet tasks (#1731, docs/assistant/unified-entry.md "Quiet tasks"): a task the main conversation opened while the user wanted
// those told only there (Settings › Assistant, assistant.main_tasks_quiet) gets no push, Live Activity or badge from the hub.
// What would have been pushed — done, waiting for the user, cut off, did not start — is a message into the main
// conversation instead (prompts/assistant/task_notice.md), and the assistant decides what to tell the user; its
// answer is pushed like any of its answers.
//
// One notice per task at a time: the first change waits quietNoticeDelay, later ones within it replace it (the
// message says the earlier states). A main conversation that is busy gets it after its turn, through the queue
// conversation_send uses; a notice still queued there is replaced, not followed by a second one.

// quietNoticeDelay is how long a task's change waits for the next one before the main conversation is told.
var quietNoticeDelay = 15 * time.Second

// noticeTool marks a queued task notice (relayMsg.Tool); relayMsg.From is then the todo id.
const noticeTool = "task_notice"

type quietNotice struct {
	todo    Todo
	machine string
	state   string // done | needs | interrupted | failed
	earlier []string
	ask     string
	text    string
	files   []taskFile // what a done turn handed over (task_files.go)
	card    string     // needs: the card it stands for (quietCard), whose push goes out if the notice is refused for good
}

type quietBook struct {
	wg      sync.WaitGroup // tracks armed timers and in-flight quiet-notice callbacks so teardown drains them cleanly
	mu      sync.Mutex
	stopped bool
	pending map[string]*quietNotice // by todo id
	timers  map[string]*time.Timer  // by todo id
}

// noticeStates are the words for a state in the notice's "meanwhile it also…".
var noticeStates = map[string]string{"done": "做完过一次", "needs": "等过用户", "interrupted": "被打断过", "user_stopped": "stopped in the agent", "failed": "没开起来过"}

// quietNotify tells the main conversation about quiet task t (a no-op for any other): state, and what it asks (needs)
// or what its agent last said (text); files: what a done turn handed over, on the conversation's computer (task_files.go).
// machine is where its agent runs (a name).
func (s *Service) quietNotify(ctx context.Context, t Todo, machine, state, ask, text string, files []taskFile) {
	if !t.Quiet || t.Origin == "" {
		return
	}
	b := &s.quiet
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return
	}
	if b.pending == nil {
		b.pending = map[string]*quietNotice{}
	}
	n, waiting := b.pending[t.ID]
	if !waiting {
		n = &quietNotice{}
		b.pending[t.ID] = n
	} else if n.state != state {
		n.earlier = appendOnce(n.earlier, noticeStates[n.state])
	}
	n.todo, n.machine, n.state, n.ask, n.text, n.files, n.card = t, machine, state, ask, text, files, ""
	if !waiting {
		id := t.ID
		taskapp.ReplaceTimer(&b.timers, id, quietNoticeDelay, func() { b.wg.Add(1) }, b.wg.Done, func() { s.runQuietNoticeTimer(id) })
	}
	b.mu.Unlock()
}

func appendOnce(list []string, s string) []string { return taskapp.AppendUniqueString(list, s) }

func (s *Service) runQuietNoticeTimer(id string) {
	b := &s.quiet
	b.mu.Lock()
	stopped := b.stopped
	b.mu.Unlock()
	if !stopped {
		s.sendQuietNotice(id)
	}
}

// stopQuietTimers stops new quiet-notice timers from arming, disarms pending timers, and drains in-flight callbacks.
func (s *Service) stopQuietTimers() {
	b := &s.quiet
	b.mu.Lock()
	b.stopped = true
	for id, timer := range b.timers {
		delete(b.timers, id)
		if timer.Stop() {
			b.wg.Done()
		}
	}
	b.mu.Unlock()
	b.wg.Wait()
}

// flushQuietNotices persists any pending in-memory quiet notices into the durable relay queue before shutdown.
func (s *Service) flushQuietNotices(ctx context.Context) {
	b := &s.quiet
	b.mu.Lock()
	pending := taskapp.DrainPendingMap(&b.pending, b.timers, b.wg.Done)
	b.mu.Unlock()
	for id, n := range pending {
		if n != nil {
			if _, to, msg, ok := s.buildQuietNoticeMessage(ctx, id, n); ok && !s.replaceQueuedNotice(to, msg) {
				_ = s.queueRelay(to, msg)
			}
		}
	}
}

func (s *Service) buildQuietNoticeMessage(ctx context.Context, id string, n *quietNotice) (string, string, relayMsg, bool) {
	rm, isRep := s.reporterOf(ctx, n.todo.Origin)
	here := s.settings(ctx)
	machine, to, reporting, ok := taskapp.QuietNoticeTarget(n.todo.Origin, rm, isRep, isRep && s.reporterStopped(ctx, n.todo.Origin), here.MachineID, here.Main)
	if !ok {
		return "", "", relayMsg{}, false
	}
	retryWith := ""
	if n.state == "failed" {
		if _, p, i, err := s.remedyOf(ctx, id); err == nil && len(p.Tasks[i].RetryWith) > 0 {
			retryWith = p.Tasks[i].RetryWith[0]
		}
	}
	msg := relayMsg{From: id, FromTitle: i18n.T(s.lang(ctx), "assistant-conversations.task_notice_source", i18n.Args{"title": n.todo.Title}),
		Tool: noticeTool, Text: renderNotice(n, reporting, retryWith), At: time.Now().UTC(), State: n.state, Card: n.card}
	return machine, to, msg, true
}

// sendQuietNotice puts task id's notice into the main conversation: now, or queued behind its turn.
func (s *Service) sendQuietNotice(id string) {
	b := &s.quiet
	b.mu.Lock()
	n := b.pending[id]
	delete(b.pending, id)
	if timer := b.timers[id]; timer != nil {
		delete(b.timers, id)
		if timer.Stop() {
			b.wg.Done()
		}
	}
	b.mu.Unlock()
	if n == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	if n.state == "needs" {
		if waits, known := s.taskNeedsRecheck(ctx, n.todo); known && !waits {
			return // answered meanwhile (on the phone, the watch, another conversation); an unreachable node keeps it
		}
	}
	// A reporting conversation's task is told there (reporters.go); the main conversation's in the main conversation
	// of now.
	machine, to, msg, ok := s.buildQuietNoticeMessage(ctx, id, n)
	if !ok {
		return
	}
	if s.replaceQueuedNotice(to, msg) {
		s.publish(ctx)
		return
	}
	c, ok := s.session(ctx, machine, to)
	if !ok || c.Status == proto.StatusWorking || c.Starting || s.relayWaits(to, msg) {
		if !s.queueNotice(id, n, to, msg) {
			return
		}
		s.publish(ctx) // shown waiting above the composer
		if ok {
			if c.Status != proto.StatusWorking && !c.Starting {
				s.drainRelays(machine, []proto.Session{c})
			} else {
				s.drainIfIdle(ctx, machine, to)
			}
		}
		return
	}
	if err := s.tryDirectRelay(ctx, machine, to, &msg); err != nil {
		if s.refusedDirect(ctx, machine, to, msg, err) {
			return // refused for good: it is not queued, and a needs or failed notice's push goes out (relayRefused)
		}
		s.logf("task %s: quiet notice: %v; queued", id, err)
		if s.queueNotice(id, n, to, msg) {
			s.publish(ctx)
			s.scheduleQueuedRetry(machine, to, err)
		}
	}
}

// queueNotice queues msg, task id's notice n, behind conversation to's turn. When the relay queue can't be read
// nothing is queued (false): n waits again and is tried after quietNoticeDelay, as a first change is; a newer change
// of the task that came meanwhile goes out in its place and says n's state among the earlier ones.
func (s *Service) queueNotice(id string, n *quietNotice, to string, msg relayMsg) bool {
	if s.queueRelay(to, msg) > 0 {
		return true
	}
	b := &s.quiet
	b.mu.Lock()
	if b.stopped {
		b.mu.Unlock()
		return false
	}
	if b.pending == nil {
		b.pending = map[string]*quietNotice{}
	}
	cur, newer := b.pending[id]
	if newer {
		earlier := slices.Clone(n.earlier)
		if n.state != cur.state {
			earlier = appendOnce(earlier, noticeStates[n.state])
		}
		for _, e := range cur.earlier {
			earlier = appendOnce(earlier, e)
		}
		cur.earlier = earlier
		if len(n.files) > 0 { // the newer state may be one that carries no files (a question): keep what came
			cur.files = n.files
		}
		b.mu.Unlock()
		s.logf("task %s: quiet notice: the relay queue can't be read; a newer one waits", id)
		return false
	}
	b.pending[id] = n
	delay := quietNoticeDelay
	taskapp.ReplaceTimer(&b.timers, id, delay, func() { b.wg.Add(1) }, b.wg.Done, func() { s.runQuietNoticeTimer(id) })
	b.mu.Unlock()
	s.logf("task %s: quiet notice: the relay queue can't be read; trying again in %s", id, delay)
	return false
}

// renderNotice is n's text; reporting: for the reporting conversation that opened the task, not the main one;
// retryWith: a failed start's launcher its card offers instead.
func renderNotice(n *quietNotice, reporting bool, retryWith string) string {
	return prompts.RenderTaskNotice(prompts.TaskNotice{Title: n.todo.Title, Machine: n.machine, State: n.state, Earlier: n.earlier,
		Ask: n.ask, Text: n.text, Files: taskFilePrompts(n.files), Reporting: reporting, RetryWith: retryWith})
}

// replaceQueuedNotice: a quiet notice about the same task still waits in the queue: msg takes its place (true).
// Agent report relays have no quiet-notice state and stay separate, so a later quiet notice cannot erase one.
func (s *Service) replaceQueuedNotice(to string, msg relayMsg) bool {
	b := &s.relays
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return false
	}
	q := b.st.Queue[to]
	for i := range q {
		// An attempted notice may already be in the receiving conversation or its queue.
		if q[i].Tool == noticeTool && q[i].State != "" && q[i].From == msg.From && q[i].TriedAt.IsZero() && (i > 0 || !b.draining[to]) {
			q[i] = msg.replacing(q[i], time.Now()) // it waited since then (relay_drain.go)
			s.saveRelayBestEffortLocked()
			return true
		}
	}
	return false
}

// dropQueuedNeeds forgets a task's waiting notice once its card was dealt with: the notice still in its
// quietNoticeDelay window and needs notices queued behind a busy turn go away. A notice of another state
// (done, interrupted, failed) stays, and a queue head going out right now is left alone. It reports whether a
// notice was actually dropped.
func (s *Service) dropQueuedNeeds(todoID string) bool {
	removed := false
	book := &s.quiet
	book.mu.Lock()
	if n := book.pending[todoID]; n != nil && n.state == "needs" {
		delete(book.pending, todoID)
		removed = true
	}
	book.mu.Unlock()

	r := &s.relays
	r.mu.Lock()
	defer r.mu.Unlock()
	if !s.relayLocked(context.Background()) {
		return removed
	}
	changed := taskapp.DropQueuedMatching(r.st.Queue, r.draining, func(m relayMsg) bool {
		return m.Tool == noticeTool && m.State == "needs" && m.From == todoID
	})
	if changed {
		s.saveRelayBestEffortLocked()
	}
	return removed || changed
}

// prepareAgentTask records an assistant agent_start before the node is called (#5732, #13657). The calling conversation
// stays its origin; a calling lead or live assistant side conversation supervises its own work, otherwise main does.
// Quiet controls notification behavior, never whether the work is tracked. The supervisor also gets a card when it differs
// from the origin.
func (s *Service) prepareAgentTask(ctx context.Context, conversation string, m Device, cwd, prompt string, tab any, origin briefRecord, distinct []TaskDistinctFrom, binding taskCardBody) (Todo, string, bool) {
	supervisor := s.settings(ctx).Main
	source := ""
	if s.supervisionRoleOf(ctx, conversation).IsLeader() || s.liveSideSupervisor(ctx, conversation) {
		supervisor, source = conversation, "plan"
	}
	tabName, _ := tab.(string)
	title, retitle := s.taskTitle(ctx, "", prompt)
	if title == "" {
		title, retitle = tabName, false
	}
	todo, err := s.newTodo(ctx, title, prompt, conversation, "", s.quietTask(ctx, conversation))
	if err != nil {
		s.logf("agent_start on %s: todo: %v", m.ID, err)
		return Todo{}, "", false
	}
	if retitle {
		s.nameTodoLater(ctx, todo.ID, title, prompt)
	}
	if supervisor != "" {
		if err := s.superviseTodo(ctx, todo.ID, supervisor, nil, 0, source); err != nil {
			s.dropAdoption(ctx, todo.ID, err)
			return Todo{}, "", false
		}
	}
	if len(distinct) == 0 {
		s.briefFor(ctx, origin, todo, nil, 0)
	} else {
		origin.DistinctFrom, origin.Goal = distinct, todo.Title
		if _, err := s.putTaskBrief(ctx, origin, todo.ID); err != nil {
			s.dropAdoption(ctx, todo.ID, err)
			return Todo{}, "", false
		}
	}
	if _, err := s.appendFeed(ctx, conversation, feedTask, todo.ID, binding); err != nil {
		s.logf("task %s: feed: %v", todo.ID, err)
	}
	told := startToldHere
	if supervisor != "" && supervisor != conversation {
		if _, err := s.appendFeed(ctx, supervisor, feedTask, todo.ID, binding); err != nil {
			s.logf("task %s: main feed: %v", todo.ID, err)
		}
		told = startToldMain
	}
	if current, ok := s.todoNow(todo.ID); ok {
		todo = current
	}
	return todo, told, true
}

// prepareAgentTaskForStart reuses an explicitly associated to-do without replacing its ledger, supervisor or cards.
func (s *Service) prepareAgentTaskForStart(ctx context.Context, conversation string, m Device, cwd, prompt string, tab any, origin briefRecord,
	distinct []TaskDistinctFrom, binding taskCardBody, existing Todo) (Todo, string, bool) {
	if existing.ID == "" {
		return s.prepareAgentTask(ctx, conversation, m, cwd, prompt, tab, origin, distinct, binding)
	}
	if current, ok := s.todoNow(existing.ID); ok {
		current.SomedayUntil = existing.SomedayUntil // as it was when the start was asked for (linkPreparedAgentTask)
		existing = current
	}
	return existing, "it is linked to the existing task " + existing.ID, true
}

// linkPreparedAgentTask attaches the node's answered session and its actual agent kind to the task made before its start.
func (s *Service) linkPreparedAgentTask(ctx context.Context, todo Todo, m Device, cwd, sid, agent string, runs ...*db.TodoRun) error {
	if sid == "" {
		return fmt.Errorf("empty session id")
	}
	s.recordAgentIntroduced(m.ID, sid)
	if err := s.linkTodoAgentMembership(ctx, todo.ID, m.ID, sid, todo.Title, cwd, agent, "", "manual", "", todoAgentLinkMode{handedOver: func(t Todo) bool {
		return todo.SomedayUntil != nil && todo.SomedayUntil.Equal(*t.SomedayUntil) // one put on since the start was asked for stays
	}}, runs...); err != nil {
		s.logf("agent_start %s: link %s: %v", short(sid), todo.ID, err)
		return err
	}
	return nil
}

// startToldHere / startToldMain: who hears of an agent_start task, in the tool's answer: the conversation that started it, or
// the main conversation that supervises it for a conversation that does not supervise (agent_tasks.go).
const (
	startToldHere = "you are told here when it is done or waits for the user, nothing else notifies the user"
	startToldMain = "the main conversation supervises it and is told when it is done or waits for the user, nothing else notifies the user"
)

// InteractionRaised: an agent of a quiet task asks the user something; the hub pushed nothing of it, but for a plan (pushQuietPlan).
func (s *Service) InteractionRaised(ctx context.Context, r InteractionRaised) {
	ix := r.Interaction
	s.taskPlanApproval()
	t, ok := s.taskOf(ctx, ix.MachineID, ix.SessionID)
	if !ok || !t.Quiet && t.Supervision == nil {
		return
	}
	name := ix.MachineID
	if m, ok := s.device(ctx, ix.MachineID); ok {
		name = m.Name
	}
	s.taskNotice(ctx, t, name, "needs", noticeAsk(ix)+cardpolicy.AlertedNote(ix), "")
	s.quietCard(t.ID, ix.ID)
	if t.Quiet { // any other task's card is in the next report already (taskAsks)
		s.taskReport(t, reportNeeds, name, [2]string{ix.MachineID, ix.SessionID}, noticeAsk(ix), &ix)
	}
}

// quietCard notes card as the one task id's waiting needs notice stands for: the card whose push the notice replaced,
// pushed after all if the notice is refused for good (quietNoticeRefused).
func (s *Service) quietCard(id, card string) {
	b := &s.quiet
	b.mu.Lock()
	defer b.mu.Unlock()
	if n := b.pending[id]; n != nil && n.state == "needs" {
		n.card = card
	}
}

// noticeAsk is what the card asks, for the notice: the questions with their options, the plan, the tool.
func noticeAsk(ix proto.Interaction) string {
	var b strings.Builder
	switch {
	case len(ix.Questions) > 0:
		for _, q := range ix.Questions {
			fmt.Fprintf(&b, "- %s", q.Question)
			if len(q.Options) > 0 {
				labels := make([]string, 0, len(q.Options))
				for _, o := range q.Options {
					labels = append(labels, o.Label)
				}
				fmt.Fprintf(&b, "（选项：%s）", strings.Join(labels, " / "))
			}
			b.WriteByte('\n')
		}
	case supervisedScreen(ix):
		if title := clip(oneLine(ix.SessionTitle), 70); title != "" {
			b.WriteString(title + " · ")
		}
		b.WriteString(ownercard.TerminalQuestionText(ix))
	case ix.Kind == proto.IxPlan:
		b.WriteString("批准它的计划：\n" + clipMarkdown(ix.Plan, 1200))
	default:
		b.WriteString(cardanswer.Question(i18n.Default, ix)) // for the model: Chinese as the rest of the notice
		if ix.Reason != "" {
			b.WriteString("（" + clip(oneLine(ix.Reason), 200) + "）")
		}
	}
	return strings.TrimSpace(b.String())
}

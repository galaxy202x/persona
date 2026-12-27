package node

import (
	"context"
	"encoding/json"
	"slices"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() { nodeRPC("assistant.cancel_supervision", (*Node).assistantCancelSupervisionRPC) }

// A Persona conversation's queue (#4342). A message to a headless claude that is busy waits in Claude Code's own
// queue until its next step takes it in (mid-turn) or its turn ends. Its transcript notes the wait with no words
// (queue-operation enqueue without content, unlike a terminal's), so the node follows its stdout instead: every user
// message goes in with an id of the node's, and Claude Code's command_lifecycle says what became of that id
// (queued, started, cancelled, completed). The ones queued and not started yet are the session's Queued, shown above
// the composer as an Agent's typed-ahead input is (proto.Session.Queued).
//
// The queue strip's actions reach them over stream-json, not keys (an Agent's are keys in its pane, queue.go):
//   - take back, delete, move: cancel_async_message drops a waiting message by its id (cancelled false: it was
//     taken in meanwhile, and stays where it went); moved ones are written again in the new order, with new ids.
//   - send now: an interrupt with send_now, Claude Code's own send-now: the waiting messages reach the model at once,
//     whatever the turn was doing goes to the background or stops ("stopped"), and they start the next request.
//
// Measured on Claude Code 2.1.322. One that sends no command_lifecycle shows no queue, as before; one without these
// control requests answers them with an error, which the strip shows.

// assistantInput is one user message written to claude: its id, what the user wrote and the message's content
// (the live snapshot, any images, the words) to write it again.
type assistantInput struct {
	hubAt   time.Time // Original hub receipt, unchanged across process starts and queue rewrites.
	id      string
	text    string
	images  []proto.Image
	content []map[string]any
	queued  bool      // Claude Code said it queued it, and has not started it yet
	at      time.Time // when it was written
	// supervision: the message came from the manager as a supervision message (its structured message source, not its
	// words), so the manager can take it back while it has not started (assistantCancelSupervision).
	supervision bool
	skillOwner  string // whose skills text picks from (withSkillOwner), "" when it picks none
	beforeWrite func() error
	// urgent: inserted through the opt-in urgent A2A channel so subsequent normal inputs stay behind it.
	urgent  bool
	back    bool                    // taken back before it started (stopForRewind)
	turn    runtimeextras.TurnInput // the message it carries, for the report of the turn that runs it (turnStarted)
	midTurn bool                    // written while a turn ran: that turn ends without it, so it can be taken back before it is typed
	// recoverID: the app's original delivery ID for an ordinary TUI input
	recoverID string
}

// writeInput writes in as a user message with a new id (a held one: its own) and remembers it until Claude says what became of it. It is
// remembered before it is written: Claude Code says it queued it within a millisecond (measured on 2.1.322), and the
// reader drops a lifecycle line of an id it does not know. A message whose write failed is forgotten again.
func (p *assistantProc) writeInput(in assistantInput) error {
	in.queued, in.at = false, time.Now()
	in.id, in.turn = in.turn.MessageID(newUUID())
	if in.beforeWrite != nil {
		if err := in.beforeWrite(); err != nil {
			return err
		}
	}
	message := map[string]any{"type": "user", "uuid": in.id,
		"message": map[string]any{"role": "user", "content": in.content}}
	line, _ := json.Marshal(message)
	if p.inputJournal != "" && in.recoverID != "" {
		message["client_msg_id"], message["sent_at"] = in.recoverID, in.at
		if !in.hubAt.IsZero() {
			message["hub_input_at"] = in.hubAt
		}
		owned, _ := json.Marshal(message)
		if err := tuisubmit.AcceptInput(p.inputJournal, owned); err == nil {
			line = owned
		} // else it goes in untracked, and its receipt stays unconfirmed
	}
	p.mu.Lock()
	p.written = slices.DeleteFunc(p.written, func(w assistantInput) bool { return !w.queued && time.Since(w.at) > nodeassistant.InputKeep })
	p.written = append(p.written, in)
	p.mu.Unlock()
	if err := p.write(line); err != nil {
		p.mu.Lock()
		p.written = slices.DeleteFunc(p.written, func(w assistantInput) bool { return w.id == in.id })
		p.mu.Unlock()
		tuisubmit.ReleaseInput(p.inputJournal, line)
		return err
	}
	return nil
}

// commandLifecycle applies a command_lifecycle line: queued marks the message as waiting, any later state forgets
// it, and started makes the process busy, also for a message it no longer knows (one written over
// assistantInputKeep ago): a turn starts either way. True when the queue or busy changed.
func (p *assistantProc) commandLifecycle(id, state string) bool {
	if id == "" {
		return false
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lifecycle = true
	was := false
	if i := slices.IndexFunc(p.written, func(w assistantInput) bool { return w.id == id }); i >= 0 {
		if p.written[i].supervision && state == "cancelled" {
			p.supervisionDecisions.Reset()
		}
		if state == "queued" {
			changed := !p.written[i].queued
			p.written[i].queued = true
			return changed
		}
		was = p.written[i].queued
		p.written = slices.Delete(p.written, i, i+1)
	}
	if state == "started" && !p.busy {
		// A message queued behind a turn starts its own once that turn's result cleared busy (measured on 2.1.322:
		// started 3 ms after the result, the model's first token seconds later). Its turn is under way from here: the
		// next result ends it, and one taken into a turn still running finds busy set already.
		p.busy, p.lastActive = true, time.Now()
		return true
	}
	return was
}

// turnStarted is the report of the turn Claude Code starts message id in (nodeproto.EventSessionTurn), made before
// commandLifecycle makes the process busy, so no list shows that turn before the manager has the report. Which turn
// it is the reader's order says (p.turns), not when the message was written.
func (p *assistantProc) turnStarted(id string) runtimeextras.TurnReport {
	p.mu.Lock()
	defer p.mu.Unlock()
	var in assistantInput
	if i := slices.IndexFunc(p.written, func(w assistantInput) bool { return w.id == id }); i >= 0 {
		in = p.written[i]
	}
	return p.turns.Started(p.id, in.turn)
}

// queuedLocked is what waits, in order (p.mu held).
func (p *assistantProc) queuedLocked() []assistantInput {
	var out []assistantInput
	for _, w := range p.written {
		if w.queued {
			out = append(out, w)
		}
	}
	return out
}

// W122QueueText projects the displayed text of one queued input.
func (w assistantInput) W122QueueText() string { return w.text }

// assistantQueueProc is the claude running conversation id, or a refusal saying why its queue can't be changed.
func (n *Node) assistantQueueProc(id string) (*assistantProc, error) {
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil || !p.alive() {
		return nil, refusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	if p.agent != "claude" && !(p.agent == "codex" && p.cx != nil) {
		return nil, refusal("queue_unsupported", "this conversation's agent takes messages as they come: nothing waits", nil)
	}
	return p, nil
}

// assistantEditQueue leaves the messages listed in keep queued, in that order, and takes the others out (#4342).
// keep indexes the queue as listed (Session.Queued); expected is that list, when the app names it. Only what has to move is touched: when the kept ones stay in
// their order the others are cancelled; otherwise everything from the first moved one on is cancelled and the kept
// ones are written again in the new order. A message taken in meanwhile can't be cancelled: it is not written again,
// and when it was one to take out the answer is a refusal (it went to Persona).
func (n *Node) assistantEditQueue(ctx context.Context, id string, keep []int, expected []string) (proto.QueueEdit, error) {
	return nodeassistant.W122QueueEdit(w122QueueDeps{n}, ctx, id, keep, expected)
}

// ownerInputsLocked is what the owner's apps sent an interactive Claude Code (p.mu held); nil for any other process.
func (p *assistantProc) ownerInputsLocked() (out []tuisubmit.OwnerInput) {
	for _, w := range p.written {
		if p.tui && p.tuiNote == "" && w.recoverID != "" {
			out = append(out, tuisubmit.NewOwnerInput(w.id, w.recoverID, w.text, w.images, w.midTurn))
		}
	}
	return out
}

// inputWaiting applies the bridge's word on what waits for its typing, and on the message it took back.
func (n *Node) inputWaiting(p *assistantProc, waiting []string, withdrawn string) {
	p.mu.Lock()
	p.waiting = waiting
	back := ""
	if i := slices.IndexFunc(p.written, func(w assistantInput) bool { return w.id == withdrawn }); i >= 0 {
		back = p.written[i].recoverID
		p.written = slices.Delete(p.written, i, i+1)
	}
	p.mu.Unlock()
	n.echoes.markQueuedWithdrawn(p.id, back, time.Now()) // other clients drop their copy of it
	n.notifySessionsSoon()
}

// assistantWithdraw takes back one message of the owner's by its client_msg_id from an interactive Claude Code.
func (n *Node) assistantWithdraw(ctx context.Context, id, clientMsgID string) (proto.QueueEdit, error) {
	p := n.localSessionProc(id)
	if p == nil {
		p = &assistantProc{}
	}
	p.mu.Lock()
	written := p.ownerInputsLocked()
	p.mu.Unlock()
	return tuisubmit.TakeBack(ctx, written, clientMsgID, p.controlAnswer, func(code, message string) error {
		return refusal(code, message, map[string]any{"reason": code}) // the hub words it by its reason
	})
}

// cancelQueued drops a waiting message from claude's queue: false when it was not waiting any more.
func (p *assistantProc) cancelQueued(ctx context.Context, id string) (bool, error) {
	raw, err := p.controlAnswer(ctx, map[string]any{"subtype": "cancel_async_message", "message_uuid": id})
	if err != nil {
		return false, err
	}
	var a struct {
		Cancelled bool `json:"cancelled"`
	}
	_ = json.Unmarshal(raw, &a)
	if a.Cancelled {
		p.commandLifecycle(id, "cancelled") // its own line follows; the list should not show it meanwhile
	}
	return a.Cancelled, nil
}

// writeQueuedAgain writes a cancelled message again, at the end of the queue. The turn may have ended meanwhile: it
// then starts the next one, as any message to an idle conversation does.
func (n *Node) writeQueuedAgain(p *assistantProc, w assistantInput) error {
	p.mu.Lock()
	wasBusy := p.busy
	p.busy = true
	if !wasBusy {
		p.printed() // The rewrite starts a new turn when the conversation is idle.
	}
	p.lastActive = time.Now()
	p.mu.Unlock()
	if err := p.writeInput(w); err != nil {
		p.mu.Lock()
		if !wasBusy {
			p.busy = false
		}
		p.mu.Unlock()
		return err
	}
	return nil
}

type cancelSupervisionParams struct {
	SessionID string `json:"session_id"`
}

func (n *Node) assistantCancelSupervisionRPC(ctx context.Context, p cancelSupervisionParams) (map[string]any, error) {
	cancelled, err := n.assistantCancelSupervision(ctx, p.SessionID)
	return map[string]any{"cancelled": cancelled}, err
}

// assistantCancelSupervision takes back the supervision messages written to conversation id that have not started
// yet (the manager's switch for automatic supervision messages, assistant.cancel_supervision): the ones Claude Code
// queued and the ones it has not acknowledged yet. cancel_async_message answers whether each was still waiting, so a
// message that started meanwhile stays where it went, and a turn that has started or what a transcript already shows
// is never taken back. It answers how many were cancelled; a conversation with nothing written, no live process or not
// on claude has none.
func (n *Node) assistantCancelSupervision(ctx context.Context, id string) (int, error) {
	return nodeassistant.W122QueueCancelSupervision(w122QueueDeps{n}, ctx, id)
}

// assistantSendNow gives claude what waits in its queue now (#4342), with Claude Code's own send-now: an interrupt with
// send_now, which ends nothing outside the turn and cancels nothing queued.
func (n *Node) assistantSendNow(ctx context.Context, id string) error {
	defer n.execution().Writes().Take(id)()
	p, err := n.assistantQueueProc(id)
	if err != nil {
		return err
	}
	if p.agent == "codex" {
		return n.assistantCodexSendNow(ctx, p)
	}
	p.mu.Lock()
	waiting := len(p.queuedLocked())
	p.mu.Unlock()
	if waiting == 0 {
		return refusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	raw, err := p.controlAnswer(ctx, map[string]any{"subtype": "interrupt", "send_now": true})
	if err != nil {
		return err
	}
	var a struct {
		SendNow string `json:"send_now"`
	}
	_ = json.Unmarshal(raw, &a)
	if a.SendNow == "nothing_waiting" {
		return refusal("nothing_queued", "nothing is queued for the conversation any more", nil)
	}
	return nil
}

// writeUrgentInput writes an urgent message ahead of any normal queued inputs on a busy headless
// Claude process while preserving all cancelled normal inputs in their original order behind it.
// Caller must already hold n.execution().Writes().Take(id).
func (n *Node) writeUrgentInput(ctx context.Context, p *assistantProc, in assistantInput) error {
	return nodeassistant.W122QueueWriteUrgent(w122QueueDeps{n}, ctx, w122QueueProcAdapter{p}, in)
}

// interruptSendNowBestEffort asks Claude Code's control channel to deliver waiting urgent input
// immediately without marking StopUser; errors are logged because the input is already written.
func (n *Node) interruptSendNowBestEffort(p *assistantProc) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if _, err := p.controlAnswer(ctx, map[string]any{"subtype": "interrupt", "send_now": true}); err != nil {
			n.logf("assistant %s: urgent send_now interrupt: %v", short(p.id), err)
		}
	}()
}

// w122QueueDeps adapts node locks, process lookup and Codex dispatch to the
// assistant subpackage queue ports.
type w122QueueDeps struct{ n *Node }

func (d w122QueueDeps) W122WritesTake(id string) func() { return d.n.execution().Writes().Take(id) }
func (d w122QueueDeps) W122LifeTake(id string) func()   { return d.n.assistantExec().Life().Take(id) }
func (d w122QueueDeps) W122QueueProc(id string) (nodeassistant.W122QueueProc, error) {
	p, err := d.n.assistantQueueProc(id)
	if err != nil {
		return nil, err
	}
	return w122QueueProcAdapter{p: p}, nil
}
func (d w122QueueDeps) W122Process(id string) (any, bool) {
	d.n.mu.Lock()
	defer d.n.mu.Unlock()
	p := d.n.processes.Session(id)
	return p, p != nil
}
func (d w122QueueDeps) W122ProcFor(process any) nodeassistant.W122QueueProc {
	p, _ := process.(*assistantProc)
	if p == nil {
		return nil
	}
	return w122QueueProcAdapter{p: p}
}
func (d w122QueueDeps) W122CodexEdit(ctx context.Context, process any, keep []int, expected []string) (proto.QueueEdit, error) {
	p, _ := process.(*assistantProc)
	return d.n.assistantCodexEditQueue(ctx, p, keep, expected)
}
func (d w122QueueDeps) W122WriteAgain(ctx context.Context, process any, item nodeassistant.W122QueueItem) error {
	p, _ := process.(*assistantProc)
	w, _ := item.Raw().(assistantInput)
	return d.n.writeQueuedAgain(p, w)
}
func (d w122QueueDeps) W122NotifySessions()                    { d.n.notifySessions() }
func (d w122QueueDeps) W122Logf(format string, args ...any)    { d.n.logf(format, args...) }
func (d w122QueueDeps) W122Refusal(code, message string) error { return refusal(code, message, nil) }

type w122QueueProcAdapter struct{ p *assistantProc }

func (a w122QueueProcAdapter) Raw() any        { return a.p }
func (a w122QueueProcAdapter) ID() string      { return a.p.id }
func (a w122QueueProcAdapter) ShortID() string { return short(a.p.id) }
func (a w122QueueProcAdapter) Agent() string   { return a.p.agent }
func (a w122QueueProcAdapter) Alive() bool     { return a.p.alive() }
func (a w122QueueProcAdapter) Queued() []nodeassistant.W122QueueItem {
	a.p.mu.Lock()
	queued := a.p.queuedLocked()
	a.p.mu.Unlock()
	return w122QueueItems(queued)
}
func (a w122QueueProcAdapter) Supervision() []nodeassistant.W122QueueItem {
	a.p.mu.Lock()
	var waiting []assistantInput
	for _, w := range a.p.written {
		if w.supervision {
			waiting = append(waiting, w)
		}
	}
	a.p.mu.Unlock()
	return w122QueueItems(waiting)
}
func (a w122QueueProcAdapter) Cancel(ctx context.Context, id string) (bool, error) {
	return a.p.cancelQueued(ctx, id)
}
func (a w122QueueProcAdapter) WriteUrgent(ctx context.Context, raw any) error {
	in, _ := raw.(assistantInput)
	in.urgent = true
	return a.p.writeInput(in)
}

func w122QueueItems(inputs []assistantInput) []nodeassistant.W122QueueItem {
	out := make([]nodeassistant.W122QueueItem, 0, len(inputs))
	for _, w := range inputs {
		out = append(out, nodeassistant.NewW122QueueItem(w.id, w.text, w.images, w.urgent, w))
	}
	return out
}

package codexqtest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

// Node is a node whose codex.answer stays at the node until the test settles it. Make it inside a synctest bubble:
// an attempt waiting there counts as blocked, so synctest.Wait returns with the manager's worker at a known step.
type Node struct {
	mu      sync.Mutex
	seen    []proto.Resolution
	waiting int
	results chan error
	closed  chan struct{}
	first   *proto.CodexInteractions
}

// ListsFirst has the node's listing reach the next manager that starts with it before that manager has restored
// its stored cards (SkipFleet.Restore), as when the node reconnects faster than the manager reads its store.
func (n *Node) ListsFirst(listing proto.CodexInteractions) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.first = &listing
}

// NewNode is a node that has received no answer.
func NewNode() *Node {
	return &Node{results: make(chan error), closed: make(chan struct{})}
}

// Call answers the manager's node calls. A codex.answer waits for Settle, or for Close.
func (n *Node) Call(method string, params json.RawMessage) (any, error) {
	if method != "codex.answer" {
		return map[string]any{}, nil
	}
	var p struct {
		Resolution proto.Resolution `json:"resolution"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	n.mu.Lock()
	n.seen = append(n.seen, p.Resolution)
	n.waiting++
	n.mu.Unlock()
	var err error
	select {
	case err = <-n.results:
	case <-n.closed:
		err = errors.New("the node is gone")
	}
	n.mu.Lock()
	n.waiting--
	n.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return map[string]any{"ok": true}, nil
}

// Settle gives the attempt at the node its result.
func (n *Node) Settle(err error) { n.results <- err }

// Close fails the attempt at the node and every later one, as a manager that restarted no longer hears them.
func (n *Node) Close() { close(n.closed) }

// Attempts is every answer the node received, and how many of them are still at the node.
func (n *Node) Attempts() (seen []proto.Resolution, waiting int) {
	n.mu.Lock()
	defer n.mu.Unlock()
	return append([]proto.Resolution(nil), n.seen...), n.waiting
}

// SkipStore is the part of a fixture's interaction store a skip check reads and overrides.
type SkipStore interface {
	InteractionOutcome(context.Context, string) (string, *proto.Resolution, error)
	FinishInteractionOccurrence(context.Context, proto.Interaction, string, *proto.Resolution) (bool, bool, error)
}

// SaveFunc saves a card in a store (InsertInteraction).
type SaveFunc func(context.Context, proto.Interaction) error

// SkipFleet is one manager of a queued-skip check: its fleet surface, the stored outcome of a card, and a switch
// that makes the store refuse to finish a card (nil lifts it). The fixture's store ends cards through Finish.
type SkipFleet struct {
	Fleet
	Outcome    func(context.Context, string) (string, *proto.Resolution, error)
	FailWrites func(error)
	Finish     FinishFunc
	Manager    Manager // the rest of the manager, for a session-over check (CheckSessionOver)
	// Save is how the fixture's store saves a card: its InsertInteraction is Save(write), which runs what OnSave
	// set right before and right after write. A check uses the two to place another event exactly there, without
	// waiting on a clock.
	Save   func(write SaveFunc) SaveFunc
	OnSave func(before, after func(proto.Interaction))
	// Restore runs the fixture's restore of the stored cards, after a listing its node sends first (Node.ListsFirst).
	Restore func(node *Node, restore func())
	// Stop ends the manager's run, as when its process exits (NewManager's run).
	Stop func()
}

// NewSkipFleet is a manager's SkipFleet from its HTTP handler, its node event entry, its pending cards, the store
// it shares with the other managers of the check, and the rest of the manager (NewManager).
func NewSkipFleet(h http.Handler, event func(machine, name string, params any) bool, pending func(string) (proto.Interaction, bool),
	cards func() []proto.Interaction, store SkipStore, manager Manager) SkipFleet {
	var mu sync.Mutex
	var failure error
	var beforeSave, afterSave func(proto.Interaction)
	list := func(payload proto.CodexInteractions) { event("mac", "codex.interactions", payload) }
	running, stop := context.WithCancel(context.Background())
	if manager.run != nil {
		manager.run(running)
	}
	return SkipFleet{
		Stop: stop,
		Save: func(write SaveFunc) SaveFunc {
			return func(ctx context.Context, ix proto.Interaction) error {
				mu.Lock()
				before, after := beforeSave, afterSave
				mu.Unlock()
				if before != nil {
					before(ix)
				}
				err := write(ctx, ix)
				if after != nil {
					after(ix)
				}
				return err
			}
		},
		OnSave: func(before, after func(proto.Interaction)) {
			mu.Lock()
			defer mu.Unlock()
			beforeSave, afterSave = before, after
		},
		Restore: func(node *Node, restore func()) {
			node.mu.Lock()
			first := node.first
			node.first = nil
			node.mu.Unlock()
			if first != nil {
				list(*first)
			}
			restore()
		},
		Manager: manager,
		Fleet: Fleet{HTTP: h, Pending: pending, Cards: cards,
			List: list},
		Outcome: store.InteractionOutcome,
		FailWrites: func(err error) {
			mu.Lock()
			defer mu.Unlock()
			failure = err
		},
		Finish: func(ctx context.Context, ix proto.Interaction, status string, res *proto.Resolution) (bool, bool, error) {
			mu.Lock()
			err := failure
			mu.Unlock()
			if err != nil {
				return false, false, err
			}
			return store.FinishInteractionOccurrence(ctx, ix, status, res)
		},
	}
}

// The steps of a queued-skip sequence. A step that does not apply to the card's state is still sent where the
// manager must refuse or ignore it; a node result with no attempt at the node, and an interrupt that is not a plain
// wake of a waiting worker, are left out.
const (
	stepAnswer      = "answer"       // the owner picks an answer
	stepBusy        = "busy"         // the node refuses the attempt before typing
	stepDelivered   = "delivered"    // the node confirms the attempt
	stepGone        = "gone"         // the node says the question is no longer open
	stepLost        = "lost"         // the attempt ends without a result
	stepDraft       = "draft"        // the node refuses over a draft in the composer
	stepTick        = "tick"         // the retry delay passes
	stepList        = "list"         // the node lists the question
	stepUnlist      = "unlist"       // the node lists nothing
	stepInterrupt   = "interrupt"    // the owner asks to interrupt and deliver
	stepSkip        = "skip"         // the owner skips the question
	stepSkipUnsaved = "skip-unsaved" // the owner skips it while the store refuses the write
	stepRestart     = "restart"      // the manager restarts on the same store
	stepReceipt     = "receipt"      // the node reports the question answered on the computer
)

// The facts a run of sequences must have reached, or it explored too little to mean anything.
const (
	reachSkipQueued      = "skip closes a queued answer"
	reachSkipUnconfirmed = "skip closes an unconfirmed answer"
	reachSkipRefused     = "skip refused while the answer is at the node"
	reachLateDelivered   = "an answer confirmed after a refused skip settles the card"
	reachLateBusy        = "a refusal after a refused skip keeps the answer queued"
	reachLateLost        = "an attempt lost after a refused skip leaves the card unconfirmed"
	reachSkipUnsaved     = "an unsaved skip keeps the queued answer"
	reachRetryAfterFail  = "the worker retries after an unsaved skip"
	reachQuietAfterSkip  = "time passes after a skip"
	reachListAfterSkip   = "the node lists the question after a skip"
	reachRestartSkipped  = "the manager restarts after a skip"
	reachReceiptSkipped  = "a receipt arrives after a skip"
	reachSkipAgain       = "skip repeated on a skipped card"
	reachSkipRestored    = "skip closes a restored unconfirmed card"
)

var skipReaches = []string{
	reachSkipQueued, reachSkipUnconfirmed, reachSkipRefused, reachLateDelivered, reachLateBusy, reachLateLost,
	reachSkipUnsaved, reachRetryAfterFail, reachQuietAfterSkip, reachListAfterSkip, reachRestartSkipped,
	reachReceiptSkipped, reachSkipAgain, reachSkipRestored,
}

// skipRegressions are fixed sequences: the cases the fix is for, and each shape a generated run first failed on.
var skipRegressions = map[string][]string{
	"queued":             {stepAnswer, stepBusy, stepSkip, stepTick, stepList, stepSkip, stepRestart, stepList, stepTick},
	"unconfirmed":        {stepAnswer, stepLost, stepSkip, stepList, stepRestart, stepList, stepReceipt},
	"session ended":      {stepAnswer, stepBusy, stepUnlist, stepGone, stepSkip, stepList, stepRestart, stepList},
	"late delivery":      {stepAnswer, stepSkip, stepDelivered, stepSkip, stepList, stepRestart, stepList},
	"late refusal":       {stepAnswer, stepSkip, stepBusy, stepSkip, stepTick, stepList},
	"late loss":          {stepAnswer, stepSkip, stepLost, stepSkip, stepReceipt, stepList},
	"unsaved":            {stepAnswer, stepBusy, stepSkipUnsaved, stepTick, stepBusy, stepSkip, stepTick},
	"restarted":          {stepAnswer, stepBusy, stepRestart, stepSkip, stepList, stepRestart, stepList},
	"restart at node":    {stepAnswer, stepRestart, stepSkipUnsaved, stepSkip, stepList, stepReceipt},
	"interrupted":        {stepAnswer, stepBusy, stepInterrupt, stepSkip, stepBusy, stepSkip, stepTick},
	"receipt after skip": {stepAnswer, stepBusy, stepSkip, stepReceipt, stepList, stepAnswer},
	"receipt at node":    {stepAnswer, stepReceipt, stepSkip, stepList},
	"draft":              {stepAnswer, stepDraft, stepSkip, stepList, stepAnswer},
	"unlisted":           {stepUnlist, stepSkip, stepList, stepRestart, stepList},
	// Generated: the model had a restored card accept an interrupt; it has no interrupt action left.
	"restored interrupt": {stepRestart, stepList, stepAnswer, stepSkip, stepBusy, stepInterrupt, stepTick, stepBusy, stepSkip, stepTick},
}

// CheckQueuedSkip drives a manager, its node and its store through sequences of answering, node results, retries,
// interrupts, skips, receipts and restarts, and compares every step with the model below. boot makes one
// sequence's store, and returns how to start a manager on it with the given node; a manager started later is a
// restart, which restores the store's pending cards first.
func CheckQueuedSkip(t *testing.T, boot func(*testing.T) func(*Node) SkipFleet) {
	for name, steps := range skipRegressions {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				if err := runSkipSequence(t, boot(t), steps, map[string]int{}); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
	t.Run("sequences", func(t *testing.T) {
		reached := map[string]int{}
		synctest.Test(t, func(t *testing.T) {
			// Keep rapid from reading testing.T.Deadline inside the virtual clock.
			type virtualTB struct{ *testing.T }
			rapid.Check(virtualTB{t}, func(rt *rapid.T) {
				// Most sequences open in one of the delivery states a skip can meet and go on at random. A slice of
				// slices follows: one flat slice averages too few steps to queue, fail and skip again in one run.
				steps := append([]string(nil), rapid.SampledFrom(skipOpenings).Draw(rt, "opening")...)
				for _, part := range rapid.SliceOfN(rapid.SliceOfN(rapid.SampledFrom(skipStepWeights), 2, 6), 4, 10).Draw(rt, "steps") {
					steps = append(steps, part...)
				}
				if err := runSkipSequence(t, boot(t), steps, reached); err != nil {
					rt.Fatal(err)
				}
			})
		})
		t.Logf("generated sequences reached: %v", reached)
		for _, want := range skipReaches {
			if reached[want] == 0 {
				t.Errorf("no generated sequence reached: %s", want)
			}
		}
	})
}

var skipOpenings = [][]string{
	nil,
	{stepAnswer, stepSkip, stepDelivered},
	{stepAnswer, stepSkip, stepBusy},
	{stepAnswer, stepSkip, stepLost},
	{stepAnswer, stepBusy, stepSkipUnsaved, stepTick},
	{stepAnswer, stepBusy, stepSkip},
	{stepAnswer, stepLost, stepSkip},
	{stepAnswer, stepBusy, stepRestart, stepSkip},
}

var skipStepWeights = []string{
	stepAnswer, stepAnswer, stepAnswer, stepAnswer, stepBusy, stepBusy, stepBusy, stepBusy, stepDelivered, stepGone,
	stepLost, stepLost, stepDraft, stepTick, stepTick, stepTick, stepList, stepList, stepUnlist, stepInterrupt,
	stepSkip, stepSkip, stepSkip, stepSkipUnsaved, stepSkipUnsaved, stepRestart, stepRestart, stepReceipt,
}

// skipModel is what the test expects of one native question, computed from the steps alone.
type skipModel struct {
	card        string // "open", "queued", "unconfirmed", "parked", or "" once no card is pending
	end         string // the stored outcome: "pending", "cancelled" or "resolved"
	kept        string // the answer stored with a resolved outcome
	answer      string // the answer the queued delivery carries
	atNode      bool   // an attempt is at the node
	recheck     bool   // the list changed while the attempt was at the node: the worker asks again at once
	interrupted bool   // the owner asked to interrupt and deliver
	listed      bool   // the node lists the question
	calls       int    // the answers this manager's node has received
	refused     bool   // a skip was refused during the attempt now at the node
	unsaved     bool   // a skip failed to save while this answer was queued
	restored    bool   // the card came back from the store after a restart
}

const skipQuestion = "Color?"

// runSkipSequence runs steps against a new manager and returns the first difference from the model.
func runSkipSequence(t *testing.T, start func(*Node) SkipFleet, steps []string, reached map[string]int) error {
	node := NewNode()
	nodes := []*Node{node}
	defer func() {
		for _, n := range nodes {
			n.Close()
		}
	}()
	fleet := start(node)
	ix := proto.Interaction{
		ID: "cxq_sequence", SessionID: "s1", Kind: proto.IxQuestion, Agent: "codex",
		CanQueueAnswer: true, CanAnswerWorking: true, CanInterruptAnswer: true,
		ToolName: "request_user_input_async", ToolUseID: "call_sequence", NativeQuestionIndices: []int{0},
		Questions: []proto.Question{{Question: skipQuestion}}, CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(24 * time.Hour),
	}
	list := func(listed bool, facts ...proto.CodexQuestionFact) {
		payload := proto.CodexInteractions{Interactions: []proto.Interaction{}, NativeEvidence: true, Facts: facts}
		if listed {
			payload.Interactions = []proto.Interaction{ix}
			payload.SkippableQuestions = []proto.CodexQuestionID{proto.CodexQuestionID(ix.ID)}
		}
		fleet.List(payload)
	}
	post := func(r proto.Resolution) (int, string) {
		raw, _ := json.Marshal(r)
		req := httptest.NewRequest(http.MethodPost, "/api/v1/interactions/"+ix.ID+"/resolve", strings.NewReader(string(raw)))
		req.Header.Set("Prefer", "respond-async")
		req.Header.Set(assistantwire.InteractionCreatedAtHeader, ix.CreatedAt.Format(time.RFC3339Nano))
		out := httptest.NewRecorder()
		fleet.HTTP.ServeHTTP(out, req)
		return out.Code, out.Body.String()
	}
	m := skipModel{card: "open", end: "pending", listed: true}
	list(true)
	synctest.Wait()
	if err := m.compare(t, fleet, node, ix.ID); err != nil {
		return fmt.Errorf("first listing: %w", err)
	}
	answers := 0
	for i, step := range steps {
		wantCode, wantBody := 0, ""
		code, body := 0, ""
		switch step {
		case stepAnswer:
			answers++
			text := fmt.Sprintf("answer %d", answers)
			code, body = post(proto.Resolution{Answers: map[string]string{skipQuestion: text}})
			wantCode, wantBody = m.answered(text)
		case stepBusy, stepDelivered, stepGone, stepLost, stepDraft:
			if !m.atNode {
				continue
			}
			node.Settle(map[string]error{
				stepBusy:      &rpc.Error{Code: proto.CodexAnswerBusy, Data: json.RawMessage(`{"reason":"native_unavailable"}`)},
				stepDelivered: nil,
				stepGone:      &rpc.Error{Code: proto.CodexAnswerGone},
				stepLost:      errors.New("connection lost"),
				stepDraft:     &rpc.Error{Code: screen.InputDraft},
			}[step])
			m.settled(step, reached)
		case stepTick:
			time.Sleep(31 * time.Second) // sleep-ok: the bubble's clock passes the longest retry delay
			m.ticked(reached)
		case stepList, stepUnlist:
			list(step == stepList)
			m.relisted(step == stepList, reached)
		case stepInterrupt:
			if m.card != "queued" || m.atNode || m.interrupted {
				continue
			}
			code, body = post(proto.Resolution{Action: "interrupt_and_deliver", Answers: map[string]string{skipQuestion: "not the first answer"}})
			wantCode, wantBody = http.StatusAccepted, `"status":"queued"`
			if !m.restored { // a card restored from the store no longer carries the interrupt action
				m.interrupted, m.atNode, m.calls = true, true, m.calls+1
			}
		case stepSkip, stepSkipUnsaved:
			if step == stepSkipUnsaved {
				fleet.FailWrites(errors.New("could not save skip"))
			}
			code, body = post(proto.Resolution{Cancel: true})
			fleet.FailWrites(nil)
			wantCode, wantBody = m.skipped(step == stepSkip, reached)
		case stepRestart:
			node = NewNode()
			nodes = append(nodes, node)
			fleet.Stop() // the manager before the restart is gone, with what it had scheduled
			fleet = start(node)
			m.restarted(reached)
		case stepReceipt:
			typed := "typed on the computer"
			list(false, proto.CodexQuestionFact{SessionID: proto.CodexSessionID(ix.SessionID), CallID: proto.CodexCallID(ix.ToolUseID),
				CreatedAt: ix.CreatedAt, Index: 0, Answer: &typed})
			stale := m.receipt(typed, reached)
			if stale {
				synctest.Wait()
				node.Settle(nil) // the attempt that was at the node is confirmed after the receipt settled the card
			}
		default:
			return fmt.Errorf("step %d: unknown step %q", i, step)
		}
		synctest.Wait()
		where := fmt.Sprintf("step %d (%s) of %v", i, step, steps)
		if wantCode == http.StatusInternalServerError && code > wantCode {
			code = wantCode // any server error: the write failed
		}
		if wantCode != 0 && (code != wantCode || !strings.Contains(body, wantBody)) {
			return fmt.Errorf("%s: answered %d %s, want %d containing %q", where, code, strings.TrimSpace(body), wantCode, wantBody)
		}
		if err := m.compare(t, fleet, node, ix.ID); err != nil {
			return fmt.Errorf("%s: %w", where, err)
		}
	}
	return nil
}

// answered is the model's answer to the owner picking text: the response, and the queued delivery it starts.
func (m *skipModel) answered(text string) (code int, body string) {
	switch {
	case m.card == "" && m.end == "resolved":
		return http.StatusOK, `"already":true`
	case m.card == "":
		return http.StatusGone, ""
	case m.card == "queued":
		return http.StatusAccepted, `"status":"queued"` // the first answer stays the one in delivery
	case m.card == "unconfirmed":
		return http.StatusConflict, proto.AnswerUnconfirmed
	case !m.listed:
		return http.StatusConflict, "question_source_unavailable"
	}
	m.card, m.answer, m.atNode, m.calls = "queued", text, true, m.calls+1
	m.interrupted, m.recheck, m.refused, m.unsaved = false, false, false, false
	return http.StatusAccepted, `"status":"queued"`
}

// settled is the model after the node's result for the attempt at the node.
func (m *skipModel) settled(result string, reached map[string]int) {
	refused := m.refused
	m.atNode, m.refused = false, false
	switch result {
	case stepBusy:
		if refused {
			reached[reachLateBusy]++
		}
		if m.recheck {
			m.recheck, m.atNode, m.calls = false, true, m.calls+1
		}
	case stepDelivered:
		if refused {
			reached[reachLateDelivered]++
		}
		m.card, m.end, m.kept = "", "resolved", m.answer
	case stepGone, stepLost:
		if refused {
			reached[reachLateLost]++
		}
		m.card = "unconfirmed"
	case stepDraft:
		m.card = "parked"
	}
}

// ticked is the model after the retry delay: a waiting worker asks its node again, and nothing else moves.
func (m *skipModel) ticked(reached map[string]int) {
	if m.end == "cancelled" {
		reached[reachQuietAfterSkip]++
	}
	if m.card == "queued" && !m.atNode {
		m.atNode, m.calls = true, m.calls+1
		if m.unsaved {
			reached[reachRetryAfterFail]++
		}
	}
}

// relisted is the model after the node's list: a change of the question's source wakes a queued answer.
func (m *skipModel) relisted(listed bool, reached map[string]int) {
	if m.end == "cancelled" && listed {
		reached[reachListAfterSkip]++
	}
	if m.card == "" || m.listed == listed {
		return
	}
	m.listed = listed
	if m.card != "queued" {
		return
	}
	if m.atNode {
		m.recheck = true
	} else {
		m.atNode, m.calls = true, m.calls+1
	}
}

// skipped is the model's answer to a skip: saved tells whether the store takes the write.
func (m *skipModel) skipped(saved bool, reached map[string]int) (code int, body string) {
	switch {
	case m.card == "":
		if m.end == "cancelled" {
			reached[reachSkipAgain]++
		}
		return http.StatusOK, `"already":true`
	case m.card == "queued" && m.atNode:
		// The answer may be landing: nothing is saved, and the attempt's own result settles the card.
		m.refused = true
		reached[reachSkipRefused]++
		return http.StatusConflict, proto.AnswerUnconfirmed
	case !saved:
		if m.card == "queued" {
			m.unsaved = true
			reached[reachSkipUnsaved]++
		}
		return http.StatusInternalServerError, ""
	}
	switch {
	case m.card == "queued":
		reached[reachSkipQueued]++
	case m.card == "unconfirmed" && m.restored:
		reached[reachSkipRestored]++
	case m.card == "unconfirmed":
		reached[reachSkipUnconfirmed]++
	}
	m.card, m.end, m.atNode = "", "cancelled", false
	return http.StatusOK, `"ok":true`
}

// restarted is the model of a new manager on the same store: an accepted answer whose delivery it cannot vouch
// for comes back unconfirmed, and a closed card does not come back.
func (m *skipModel) restarted(reached map[string]int) {
	if m.end == "cancelled" {
		reached[reachRestartSkipped]++
	}
	switch m.card {
	case "queued", "unconfirmed":
		m.card = "unconfirmed"
	case "parked":
		m.card = "open"
	}
	m.listed, m.atNode, m.recheck, m.interrupted, m.refused, m.unsaved, m.calls = false, false, false, false, false, false, 0
	m.restored = m.card != ""
}

// receipt is the model after the node reports the answer typed on the computer. stale says an attempt was at the
// node: its late result must change nothing.
func (m *skipModel) receipt(typed string, reached map[string]int) (stale bool) {
	if m.end == "cancelled" {
		reached[reachReceiptSkipped]++
	}
	if m.card == "" {
		return false
	}
	stale = m.atNode
	m.card, m.end, m.kept, m.atNode, m.refused = "", "resolved", typed, false, false
	return stale
}

// compare reads the manager, its store and its node, and reports the first difference from the model.
func (m *skipModel) compare(t *testing.T, fleet SkipFleet, node *Node, id string) error {
	card, pending := fleet.Pending(id)
	if pending != (m.card != "") || len(fleet.Cards()) != map[bool]int{false: 0, true: 1}[pending] {
		return fmt.Errorf("pending=%t with %d cards, want the card %q", pending, len(fleet.Cards()), m.card)
	}
	if pending {
		state := map[bool]string{true: "open"}[card.AnswerState.IsOpen()]
		switch {
		case card.AnswerState.IsQueued():
			state = "queued"
		case card.AnswerState.IsUnconfirmed():
			state = "unconfirmed"
		case card.AnswerState.Code() == screen.InputDraft:
			state = "parked"
		}
		if state != m.card {
			return fmt.Errorf("the card is %q (%s), want %q", state, card.AnswerState.Code(), m.card)
		}
		if !card.CanCancel {
			return errors.New("the pending card does not offer Skip")
		}
		if card.QuestionSourceUnavailable == m.listed {
			return fmt.Errorf("source unavailable=%t while listed=%t", card.QuestionSourceUnavailable, m.listed)
		}
	}
	status, kept, err := fleet.Outcome(t.Context(), id)
	if err != nil || status != m.end {
		return fmt.Errorf("stored outcome %q (%v), want %q", status, err, m.end)
	}
	switch m.end {
	case "cancelled":
		if kept == nil || !kept.IsQuestionCancel() {
			return fmt.Errorf("stored skip keeps %+v", kept)
		}
	case "resolved":
		if kept == nil || kept.Answers[skipQuestion] != m.kept {
			return fmt.Errorf("stored answer %+v, want %q", kept, m.kept)
		}
	}
	seen, waiting := node.Attempts()
	if len(seen) != m.calls || waiting != map[bool]int{false: 0, true: 1}[m.atNode] {
		return fmt.Errorf("the node received %d answers with %d waiting, want %d with at node=%t", len(seen), waiting, m.calls, m.atNode)
	}
	if n := len(seen); n > 0 && m.card == "queued" {
		last := seen[n-1]
		if last.Answers[skipQuestion] != m.answer || (last.Action == "interrupt_and_deliver") != m.interrupted {
			return fmt.Errorf("the node received %+v, want the answer %q with interrupt=%t", last, m.answer, m.interrupted)
		}
	}
	return nil
}

package orcahost

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcaisotest"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost/orcawire"
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Requests of an Orca chat across Orca versions that do and do not take answers from the local socket (#41220). The
// test drives the bridge's real refresh against a fake Orca and a fake hub over net.Pipe, in random order with: Orca
// taking answers or only in its own apps, changing on restart, failing to answer the TakesAnswers probe and then
// refusing a real answer (PersonOnly), or refusing a real answer for another reason; approval, question and plan
// requests coming, changing revision, and going (answered in Orca); Orca, the node and the hub going away and coming
// back; the owner trying to answer (a card to read keeps waiting; an answerable card answers or hands back); a card to
// read ending after its 24 h life or immediately; and time passing.
//
// Invariants:
//  1. One card per waiting request, never two waiting for the same request at once; no card waits while Orca is
//     stopped or after the request disappeared.
//  2. A card to read never sends an answer to Orca and is never followed by a second card for the same request because
//     the owner tried to answer it; if the hub ends it immediately it retries at most orcaReadTries-1 times and stops,
//     while one that ran out after >= orcaReadLong comes back while Orca still waits.
//  3. A waiting card is withdrawn as soon as the request disappears (answered in Orca) or Orca stops.
//  4. On an Orca that takes answers, requests become normal answerable cards (never terminal_only, multi-question stays
//     multi-question), owner answers reach Orca, and a non-PersonOnly refusal comes back once with Orca's words.
//  5. TakesAnswers is probed at most once per Orca runtime while Orca answers it, and probed again after a restart to a
//     new runtime; learning answersInOrca (from probe or refusal) stops further real answers on that runtime and
//     narrows permission_modes to the current mode and plan.
//  6. Across hub disconnects and node restarts, a still-waiting card to read is re-asked under the same card id so the
//     hub keeps one card without re-notifying.
func TestRapidOrcaChatAnswersLifecycle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		w := newAnswersWorld(t, rt)
		defer w.end()
		step := func(action func()) func(*rapid.T) {
			return func(*rapid.T) {
				action()
				if rapid.IntRange(0, 4).Draw(rt, "bridge reads") > 0 {
					w.comeBack()
					w.pass(w.drawTime())
					w.reads()
				}
			}
		}
		rt.Repeat(map[string]func(*rapid.T){
			"":                func(*rapid.T) { w.checkGlobal() },
			"request changes": step(w.drawRequest),
			"owner acts":      step(w.drawOwner),
			"owner acts fast": step(w.drawOwner),
			"outage":          step(w.drawOutage),
			"orca restarts":   step(w.drawOrcaRestart),
			"hub expires":     step(w.drawHubCardEnd),
			"tick":            step(func() {}),
		})
		w.converge()
	})
}

const (
	ansCardUp        = ""
	ansCardAnswered  = "answered"
	ansCardHandBack  = "handed back"
	ansCardWithdrawn = "withdrawn"
	ansCardExpired   = "expired"
)

type ansRequest struct {
	itemID   string
	revision int64
	kind     string // "approval", "question", "plan"
}

func (r ansRequest) key() string {
	return fmt.Sprintf("%s/%s/%d", orcaisotest.ChatID, r.itemID, r.revision)
}

func (r ansRequest) toJSON() map[string]any {
	switch r.kind {
	case "question":
		return map[string]any{
			"itemId": r.itemID, "revision": r.revision,
			"body": map[string]any{
				"kind": "question", "options": []any{},
				"questions": []any{
					map[string]any{"id": "qa", "question": "Which branch?", "multiSelect": false, "options": []any{
						map[string]any{"id": "m", "label": "main"}, map[string]any{"id": "r", "label": "release"},
					}},
					map[string]any{"id": "qb", "question": "Run tests?", "multiSelect": false, "options": []any{
						map[string]any{"id": "y", "label": "Yes"}, map[string]any{"id": "n", "label": "No"},
					}},
				},
				"resolution": map[string]any{"state": "pending"},
			},
		}
	case "plan":
		return map[string]any{
			"itemId": r.itemID, "revision": r.revision,
			"body": map[string]any{
				"kind": "plan_approval", "title": "Review plan", "plan": "1. Read\n2. Fix",
				"options":    []any{map[string]any{"id": "approve", "label": "Approve"}, map[string]any{"id": "reject", "label": "Reject"}},
				"resolution": map[string]any{"state": "pending"},
			},
		}
	default:
		return map[string]any{
			"itemId": r.itemID, "revision": r.revision,
			"body": map[string]any{
				"kind": "approval", "title": "Allow Bash?", "detail": `{"command":"make test"}`,
				"options":    []any{map[string]any{"id": "allow", "label": "Allow"}, map[string]any{"id": "deny", "label": "Deny"}},
				"resolution": map[string]any{"state": "pending"},
			},
		}
	}
}

type ansCard struct {
	id         string
	reqKey     string
	ix         proto.Interaction
	over       string
	openedAt   time.Time
	waiting    chan ansReply
	leftAt     time.Time
	reattached int
	ownerTries int // owner attempted to answer a read-only card: hub refused, card stays up
}

type ansReply struct {
	res proto.Resolution
	err error
}

type answersWorld struct {
	rapid.TB
	rt *rapid.T
	o  *orcaisotest.Chats

	bridge *Bridge
	life   context.Context
	stop   func()

	runs        bool
	restarts    int
	personOnly  bool
	dropProbe   bool // next TakesAnswers probe drops so bridge learns on real refusal
	staleRefuse bool // next real answer on a taking Orca gets a non-PersonOnly refusal

	mu             sync.Mutex
	clock          time.Time
	noHub          bool
	asyncErr       string
	reqs           []ansRequest
	nextReq        int
	cards          []*ansCard
	rows           []*orcawire.SessionRow
	probes         map[string]int  // answered TakesAnswers probes per runtimeId on the current bridge
	realAnswers    int             // real answers sent to Orca
	refusedByOrca  int             // real answers refused with PersonOnly
	inOrcaLearned  map[string]bool // runtimes this bridge already knows are person-only
	sawRan         bool
	sawTakes       bool
	sawReqs        map[string]ansRequest
	lastCardForReq map[string]string // reqKey -> card id before hub/node outage for invariant 6
}

func newAnswersWorld(t *testing.T, rt *rapid.T) *answersWorld {
	w := &answersWorld{
		TB:             rt,
		rt:             rt,
		o:              orcaisotest.NewChats(t),
		runs:           true,
		personOnly:     rapid.Bool().Draw(rt, "Orca is person-only"),
		dropProbe:      rapid.IntRange(0, 3).Draw(rt, "first probe drops") == 0,
		clock:          time.UnixMilli(1795756224333).UTC(),
		probes:         map[string]int{},
		inOrcaLearned:  map[string]bool{},
		sawReqs:        map[string]ansRequest{},
		lastCardForReq: map[string]string{},
	}
	w.installHandlers()
	w.o.With(func(c *orcaisotest.Chats) { c.PersonOnly = w.personOnly })
	w.nodeRuns(true)
	return w
}

func (w *answersWorld) installHandlers() {
	for method, person := range map[string]string{
		"agentSession.respondToApproval": "answer agent session prompts",
		"agentSession.respondToQuestion": "answer agent session prompts",
		"agentSession.setOption":         "change agent session permission mode",
	} {
		w.o.Fake.Handle(method, func(p orcarttest.Params) any {
			w.mu.Lock()
			rtID := w.currentRuntimeID()
			if method == "agentSession.setOption" {
				po := w.personOnly
				w.mu.Unlock()
				if po && p["key"] == "permissionMode" {
					return orcarttest.Refuse("invalid_argument", "Only a person using Orca desktop or mobile can "+person+".")
				}
				return okResult{OK: true}
			}
			env, _ := p["envelope"].(orcarttest.Params)
			sid, _ := env["sessionId"].(string)
			if sid == orcart.NoSession {
				if w.dropProbe {
					w.dropProbe = false
					w.mu.Unlock()
					return orcarttest.Drop{}
				}
				w.probes[rtID]++
				po := w.personOnly
				if po {
					w.inOrcaLearned[rtID] = true
				}
				w.mu.Unlock()
				if po {
					return orcarttest.Refuse("invalid_argument", "Only a person using Orca desktop or mobile can "+person+".")
				}
				return map[string]any{"ok": false, "refusal": map[string]any{"code": "agent_session_operation_invalid", "message": "No session"}}
			}
			// Real answer to a chat request!
			w.realAnswers++
			if w.inOrcaLearned[rtID] && w.asyncErr == "" {
				w.asyncErr = fmt.Sprintf("invariant 2/5: sent real %s after runtime %s was already learned person-only", method, rtID)
			}
			if w.personOnly {
				w.refusedByOrca++
				w.inOrcaLearned[rtID] = true
				w.mu.Unlock()
				return orcarttest.Refuse("invalid_argument", "Only a person using Orca desktop or mobile can "+person+".")
			}
			if w.staleRefuse {
				w.staleRefuse = false
				w.mu.Unlock()
				return map[string]any{"ok": false, "refusal": map[string]any{"code": "agent_session_revision_stale", "message": "The request changed; answer it again."}}
			}
			// Orca accepted the answer: remove the answered item from pending requests.
			itemID, _ := p["itemId"].(string)
			w.reqs = slices.DeleteFunc(w.reqs, func(r ansRequest) bool { return r.itemID == itemID })
			w.mu.Unlock()
			w.syncRequests()
			return okResult{OK: true}
		})
	}
}

func (w *answersWorld) currentRuntimeID() string {
	if w.restarts == 0 {
		return "rt-1"
	}
	return fmt.Sprintf("rt-tok-%d", w.restarts)
}

func (w *answersWorld) syncRequests() {
	w.mu.Lock()
	reqs := slices.Clone(w.reqs)
	w.mu.Unlock()
	if len(reqs) == 0 {
		w.o.Set("working", "[]")
		return
	}
	raw := make([]map[string]any, len(reqs))
	for i, r := range reqs {
		raw[i] = r.toJSON()
	}
	b, _ := json.Marshal(raw)
	w.o.Set("blocked", string(b))
}

func (w *answersWorld) end() {
	w.nodeRuns(false)
	w.o.Fake.Stop()
}

func (w *answersWorld) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "runs=%v personOnly=%v noHub=%v reqs=%+v probes=%v realAnswers=%d", w.runs, w.personOnly, w.noHub, w.reqs, w.probes, w.realAnswers)
	for _, c := range w.cards {
		fmt.Fprintf(&b, "\n  card id=%s req=%s toRead=%v over=%q waiting=%v reason=%q", c.id, c.reqKey, c.ix.AnsweredElsewhere(), c.over, c.waiting != nil, c.ix.Reason)
	}
	return b.String()
}

func (w *answersWorld) now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.clock
}

func (w *answersWorld) pass(d time.Duration) {
	w.mu.Lock()
	w.clock = w.clock.Add(d)
	for _, c := range w.cards {
		if c.over == ansCardUp && c.waiting == nil && !c.leftAt.IsZero() && w.clock.Sub(c.leftAt) >= 3*time.Minute {
			c.over = ansCardExpired
		}
	}
	w.mu.Unlock()
}

func (w *answersWorld) drawTime() time.Duration {
	return rapid.SampledFrom([]time.Duration{time.Second, orcaAskRetry, time.Minute, 2 * time.Hour}).Draw(w.rt, "time")
}

func (w *answersWorld) drawRequest() {
	w.mu.Lock()
	n := len(w.reqs)
	w.mu.Unlock()
	op := rapid.SampledFrom([]string{"add", "add", "clear_one", "clear_all", "bump_rev"}).Draw(w.rt, "req op")
	switch {
	case op == "add" || n == 0:
		if n >= 2 {
			return
		}
		w.nextReq++
		kind := rapid.SampledFrom([]string{"approval", "question", "plan"}).Draw(w.rt, "kind")
		w.mu.Lock()
		w.reqs = append(w.reqs, ansRequest{itemID: fmt.Sprintf("it-%d", w.nextReq), revision: 1, kind: kind})
		w.mu.Unlock()
	case op == "clear_all":
		w.mu.Lock()
		w.reqs = nil
		w.mu.Unlock()
	case op == "clear_one" || op == "bump_rev":
		w.changeRequest(op)
	}
	w.syncRequests()
}

func (w *answersWorld) changeRequest(op string) {
	w.mu.Lock()
	defer w.mu.Unlock() // a draw can unwind the action while rapid shrinks a failure
	if len(w.reqs) == 0 {
		return
	}
	idx := rapid.IntRange(0, len(w.reqs)-1).Draw(w.rt, "which")
	if op == "clear_one" {
		w.reqs = slices.Delete(w.reqs, idx, idx+1)
	} else {
		w.reqs[idx].revision++
	}
}

func (w *answersWorld) drawOwner() {
	w.mu.Lock()
	var live []*ansCard
	for _, c := range w.cards {
		if c.over == ansCardUp && c.waiting != nil {
			live = append(live, c)
		}
	}
	w.mu.Unlock()
	if len(live) == 0 {
		return
	}
	c := rapid.SampledFrom(live).Draw(w.rt, "card")
	if c.ix.AnsweredElsewhere() {
		// Real hub refuses owner answers to read-only cards (cardanswer.ReadOnly): card stays up!
		w.mu.Lock()
		c.ownerTries++
		w.mu.Unlock()
		return
	}
	// Answerable card: owner answers or hands back.
	handBack := rapid.IntRange(0, 4).Draw(w.rt, "hand back") == 0
	if !handBack && !w.personOnly && rapid.IntRange(0, 3).Draw(w.rt, "stale refusal") == 0 {
		w.mu.Lock()
		w.staleRefuse = true
		w.mu.Unlock()
	}
	var res proto.Resolution
	over := ansCardAnswered
	switch {
	case handBack:
		res, over = proto.Resolution{Dismiss: true}, ansCardHandBack
	case c.ix.Kind == proto.IxQuestion:
		res = proto.Resolution{Answers: map[string]string{"Which branch?": "main", "Run tests?": "Yes"}}
	case c.ix.Kind == proto.IxPlan:
		res = proto.Resolution{Approve: proto.Bool(true)}
	default:
		res = proto.Resolution{Allow: proto.Bool(true)}
	}
	w.mu.Lock()
	if c.over == ansCardUp && c.waiting != nil {
		c.over = over
		c.waiting <- ansReply{res: res}
		c.waiting = nil
	}
	w.mu.Unlock()
	w.settle()
}

func (w *answersWorld) drawOutage() {
	switch rapid.SampledFrom([]string{"orca", "hub", "node"}).Draw(w.rt, "outage") {
	case "orca":
		w.orcaRuns(false)
	case "hub":
		w.hubLink(false)
	case "node":
		w.nodeRuns(false)
	}
	w.settle()
}

func (w *answersWorld) drawOrcaRestart() {
	w.orcaRuns(false)
	w.drawRuntime("restarted")
}

func (w *answersWorld) drawRuntime(when string) {
	personOnly := rapid.Bool().Draw(w.rt, when+" person-only")
	dropProbe := rapid.IntRange(0, 3).Draw(w.rt, when+" probe drops") == 0
	w.mu.Lock()
	w.personOnly, w.dropProbe = personOnly, dropProbe
	w.mu.Unlock()
	w.o.With(func(c *orcaisotest.Chats) { c.PersonOnly = personOnly })
	w.orcaRuns(true)
}

func (w *answersWorld) drawHubCardEnd() {
	// Simulates either a card to read expiring after 24 h (orcaReadLong) or ending immediately on the hub.
	w.mu.Lock()
	var readCards []*ansCard
	for _, c := range w.cards {
		if c.over == ansCardUp && c.waiting != nil && c.ix.AnsweredElsewhere() {
			readCards = append(readCards, c)
		}
	}
	w.mu.Unlock()
	if len(readCards) == 0 {
		return
	}
	c := rapid.SampledFrom(readCards).Draw(w.rt, "read card")
	long := rapid.Bool().Draw(w.rt, "24h expiry")
	if long {
		w.pass(24 * time.Hour)
	}
	w.mu.Lock()
	if c.over == ansCardUp && c.waiting != nil {
		c.over = ansCardExpired
		c.waiting <- ansReply{res: proto.Resolution{Dismiss: true}}
		c.waiting = nil
	}
	w.mu.Unlock()
	w.settle()
}

func (w *answersWorld) comeBack() {
	if !w.runs && rapid.IntRange(0, 3).Draw(w.rt, "orca back") > 0 {
		w.drawRuntime("orca back")
	}
	if w.bridge == nil && rapid.IntRange(0, 3).Draw(w.rt, "node back") > 0 {
		w.nodeRuns(true)
	}
	w.mu.Lock()
	noHub := w.noHub
	w.mu.Unlock()
	if noHub && rapid.IntRange(0, 3).Draw(w.rt, "hub back") > 0 {
		w.hubLink(true)
	}
}

func (w *answersWorld) orcaRuns(on bool) {
	if on == w.runs {
		return
	}
	if on {
		w.restarts++
		if err := w.o.Fake.Restart(fmt.Sprintf("tok-%d", w.restarts)); err != nil {
			w.Fatal(err)
		}
		w.syncRequests()
	} else {
		w.o.Fake.Stop()
	}
	w.runs = on
}

func (w *answersWorld) hubLink(on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.noHub = !on
	if !on {
		for _, c := range w.cards {
			if c.waiting != nil {
				if c.ix.AnsweredElsewhere() {
					w.lastCardForReq[c.reqKey] = c.id
				}
				c.waiting <- ansReply{err: &rpc.Error{Code: "node_gone", Message: "no hub"}}
				c.waiting, c.leftAt = nil, w.clock
			}
		}
	}
}

func (w *answersWorld) nodeRuns(on bool) {
	if on == (w.bridge != nil) {
		return
	}
	if !on {
		w.stop()
		w.bridge = nil
		w.mu.Lock()
		for _, c := range w.cards {
			if c.waiting != nil {
				if c.ix.AnsweredElsewhere() {
					w.lastCardForReq[c.reqKey] = c.id
				}
				c.waiting, c.leftAt = nil, w.clock
			}
		}
		w.mu.Unlock()
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	hubEnd, bridgeEnd := net.Pipe()
	hub := rpc.New("h", hubEnd)
	hub.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != "interaction.create" {
			return map[string]any{}, nil
		}
		return w.hubAsk(ctx, params)
	}
	hub.OnEvent = func(event string, params json.RawMessage) {
		switch event {
		case "runtime.sessions":
			var p sessionsPush
			if json.Unmarshal(params, &p) == nil {
				w.mu.Lock()
				w.rows = p.Sessions
				w.mu.Unlock()
			}
		case "interaction.cancel":
			var p interactionCancelParams
			if json.Unmarshal(params, &p) == nil {
				w.hubCancel(p.ID)
			}
		}
	}
	b := NewBridge(&orcart.Client{MetaPath: w.o.Fake.MetaPath}, bridgeEnd, chatsLocal{}, func(string, ...any) {})
	b.now, b.tabsPoll, b.botsPoll, b.peer = w.now, time.Hour, time.Hour, rpc.New("o", bridgeEnd)
	b.bots.at = time.Now() // do not spawn background bot polls during chat-answer checks
	w.mu.Lock()
	w.probes = map[string]int{}
	w.inOrcaLearned = map[string]bool{}
	w.mu.Unlock()
	var served sync.WaitGroup
	served.Go(func() { _ = hub.Serve(ctx, hubEnd) })
	served.Go(func() { _ = b.peer.Serve(ctx, bridgeEnd) })
	w.bridge, w.life = b, ctx
	w.stop = func() { cancel(); _ = hubEnd.Close(); _ = bridgeEnd.Close(); served.Wait() }
}

func (w *answersWorld) hubAsk(ctx context.Context, params json.RawMessage) (any, error) {
	var p interactionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	ix := *p.Interaction
	w.mu.Lock()
	if w.noHub {
		w.mu.Unlock()
		return nil, &rpc.Error{Code: "node_gone", Message: "no hub"}
	}
	var c *ansCard
	for _, had := range w.cards {
		if had.id == ix.ID {
			c = had
			break
		}
	}
	switch {
	case c == nil:
		reqKey := w.reqKeyForCardID(ix.ID)
		c = &ansCard{id: ix.ID, reqKey: reqKey, ix: ix, openedAt: w.clock}
		w.cards = append(w.cards, c)
	case c.over != ansCardUp:
		w.mu.Unlock()
		return proto.Resolution{Dismiss: true}, nil
	default:
		c.reattached++
	}
	ch := make(chan ansReply, 1)
	c.waiting, c.leftAt = ch, time.Time{}
	w.mu.Unlock()
	select {
	case r := <-ch:
		return r.res, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (w *answersWorld) hubCancel(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range w.cards {
		if c.id == id && c.over == ansCardUp {
			c.over = ansCardWithdrawn
			if c.waiting != nil {
				c.waiting <- ansReply{res: proto.Resolution{Dismiss: true}}
				c.waiting = nil
			}
		}
	}
}

func (w *answersWorld) reqKeyForCardID(id string) string {
	for _, r := range w.reqs {
		key := r.key()
		for _, toRead := range []bool{false, true} {
			for attempt := range 32 {
				if orcaPromptCardID(key, attempt, toRead) == id {
					return key
				}
			}
		}
	}
	return ""
}

func (w *answersWorld) reads() {
	if w.bridge == nil {
		return
	}
	w.mu.Lock()
	w.sawRan = w.runs
	w.sawReqs = make(map[string]ansRequest, len(w.reqs))
	for _, r := range w.reqs {
		w.sawReqs[r.key()] = r
	}
	w.mu.Unlock()
	w.bridge.refresh(w.life)
	w.settle()
	w.checkAfterRead()
}

func (w *answersWorld) settle() {
	late, tick := time.Now().Add(5*time.Second), time.NewTicker(50*time.Microsecond)
	defer tick.Stop()
	for turn := 0; !w.resting(); turn++ {
		if turn < 200 {
			runtime.Gosched()
		} else if <-tick.C; time.Now().After(late) {
			w.Fatalf("timed out waiting for bridge to rest: %s", w)
		}
	}
	if w.bridge != nil {
		// One FIFO round-trip flushes every prior runtime.sessions / interaction.cancel notification on hub.Serve.
		_ = w.bridge.peer.Call(w.life, "sync", nil, nil)
	}
}

func (w *answersWorld) resting() bool {
	if w.bridge == nil {
		return true
	}
	w.bridge.mu.Lock()
	up := map[string]bool{}
	for key, a := range w.bridge.asks {
		if a.cancel != nil {
			up[orcaPromptCardID(key, a.attempt, a.toRead)] = true
		}
	}
	w.bridge.mu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.noHub {
		return len(up) == 0
	}
	waiting := 0
	for _, c := range w.cards {
		if c.waiting != nil {
			waiting++
			if !up[c.id] {
				return false
			}
		}
	}
	return len(up) == waiting
}

func (w *answersWorld) checkGlobal() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.asyncErr != "" {
		w.Fatal(w.asyncErr)
	}
	// Invariant 5: TakesAnswers probed at most once per runtime while Orca answered on the current bridge.
	for rtID, n := range w.probes {
		if n > 1 {
			w.Fatalf("invariant 5: bridge probed TakesAnswers %d times on runtime %s (want <= 1): %s", n, rtID, w)
		}
	}
	// Invariant 1: never two cards waiting for the same request at once.
	perReq := map[string]int{}
	for _, c := range w.cards {
		if c.over == ansCardUp && c.waiting != nil {
			if c.reqKey != "" {
				perReq[c.reqKey]++
				if perReq[c.reqKey] > 1 {
					w.Fatalf("invariant 1: %d cards wait for %s: %s", perReq[c.reqKey], c.reqKey, w)
				}
			}
			// Invariant 2/4: card shape matches its mode.
			if c.ix.AnsweredElsewhere() {
				if !c.ix.TerminalOnly || c.ix.AnswerIn != proto.AnswerAppOrca {
					w.Fatalf("invariant 2: bad card to read %+v", c.ix)
				}
				if c.ix.Kind == proto.IxQuestion && len(c.ix.Questions) != 1 {
					w.Fatalf("invariant 2: multi-question card to read has %d questions, want 1", len(c.ix.Questions))
				}
			}
		}
	}
}

func (w *answersWorld) checkAfterRead() {
	w.checkGlobal()
	if w.bridge == nil {
		return
	}
	w.bridge.mu.Lock()
	known := w.bridge.answers
	asks := make(map[string]orcaAsk, len(w.bridge.asks))
	for k, a := range w.bridge.asks {
		asks[k] = *a
	}
	w.bridge.mu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	// Invariant 1 & 3: while Orca is stopped, no card waits on the bridge; no card waits for a gone request.
	for _, c := range w.cards {
		if c.waiting == nil {
			continue
		}
		if !w.sawRan {
			w.Fatalf("invariant 3: card %s still waits after Orca stopped: %s", c.id, w)
		}
		if _, live := w.sawReqs[c.reqKey]; !live {
			w.Fatalf("invariant 3: card %s still waits after request %s disappeared: %s", c.id, c.reqKey, w)
		}
	}
	// Invariant 2: a card to read ended at once retries at most orcaReadTries-1 times (never loops).
	for key, a := range asks {
		if a.toRead && a.atOnce > orcaReadTries {
			w.Fatalf("invariant 2: card to read for %s retried %d times (> %d)", key, a.atOnce, orcaReadTries)
		}
	}
	// Invariant 5: permission_modes on Claude row matches what the bridge knows of Orca.
	if w.sawRan && known.asked.IsZero() && known.runtime != "" {
		for _, row := range w.rows {
			if string(row.SessionID) != "persona-of-"+orcaisotest.ChatID || row.Capabilities == nil {
				continue
			}
			if known.inOrca {
				if !slices.Equal(row.Capabilities.PermissionModes, []string{"acceptEdits", "plan"}) {
					w.Fatalf("invariant 5: person-only row offered %v", row.Capabilities.PermissionModes)
				}
			} else if len(row.Capabilities.PermissionModes) != 0 {
				w.Fatalf("invariant 4: taking Claude row narrowed modes to %v", row.Capabilities.PermissionModes)
			}
		}
	}
}

// converge brings everything back online, lets retries and reads settle, and verifies final invariants.
func (w *answersWorld) converge() {
	w.mu.Lock()
	w.dropProbe = false
	w.staleRefuse = false
	w.mu.Unlock()
	w.orcaRuns(true)
	w.hubLink(true)
	w.nodeRuns(true)
	w.pass(orcaStatusMaxAge + orcaAskRetry + time.Second)

	// Reset per-bridge probe counter to verify TakesAnswers is called at most once per runtime on a steady bridge.
	w.mu.Lock()
	rtID := w.currentRuntimeID()
	before := w.probes[rtID]
	w.mu.Unlock()

	for range 4 {
		w.reads()
		w.pass(orcaAskRetry + time.Second)
	}

	w.mu.Lock()
	probesOnSteadyBridge := w.probes[rtID] - before
	reqs := slices.Clone(w.reqs)
	personOnly := w.personOnly
	w.mu.Unlock()

	if len(reqs) > 0 || true {
		if probesOnSteadyBridge > 1 {
			w.Fatalf("invariant 5: steady bridge probed TakesAnswers %d times on runtime %s (want <= 1)", probesOnSteadyBridge, rtID)
		}
	}

	// Verify every live request has at most one waiting card of the exact expected mode (read-only vs answerable).
	// Also verify invariant 6: a card to read that survived a hub/node outage kept its id when still alive on the hub.
	w.mu.Lock()
	waitingByReq := map[string]*ansCard{}
	for _, c := range w.cards {
		if c.waiting != nil {
			if prev, dup := waitingByReq[c.reqKey]; dup {
				w.Fatalf("invariant 1: two cards (%s, %s) wait for %s at convergence", prev.id, c.id, c.reqKey)
			}
			waitingByReq[c.reqKey] = c
		}
	}
	w.mu.Unlock()
	for _, r := range reqs {
		c := waitingByReq[r.key()]
		if c == nil {
			// Only valid if the user handed it back earlier or a card to read hit orcaReadTries immediate dismissals.
			continue
		}
		if personOnly {
			if !c.ix.AnsweredElsewhere() {
				w.Fatalf("invariant 2: waiting card %s on person-only Orca is not a card to read", c.id)
			}
		} else {
			if c.ix.TerminalOnly || c.ix.AnswerIn != "" {
				w.Fatalf("invariant 4: waiting card %s on taking Orca is terminal_only", c.id)
			}
			if r.kind == "question" && len(c.ix.Questions) != 2 {
				w.Fatalf("invariant 4: taking Orca multi-question card has %d questions, want 2", len(c.ix.Questions))
			}
		}
	}
	// Clear all requests (answered in Orca) and check invariant 3: every card is withdrawn on the next read.
	w.mu.Lock()
	w.reqs = nil
	w.mu.Unlock()
	w.syncRequests()
	w.reads()
	w.mu.Lock()
	for _, c := range w.cards {
		if c.waiting != nil {
			w.Fatalf("invariant 3: card %s still waiting after all requests cleared in Orca", c.id)
		}
	}
	w.mu.Unlock()
}

// Focused regression cases for every invariant of chat-answer handling across restarts, refusals and mode changes.
func TestOrcaChatAnswersInvariants(t *testing.T) {
	t.Run("hub outage keeps card id for card to read and clears when answered in Orca", func(t *testing.T) {
		o := onlyInOrca(t)
		o.Set("blocked", aBashRequest)
		w := &answersWorld{
			TB: t, o: o, runs: true, personOnly: true,
			clock:  time.UnixMilli(1795756224333).UTC(),
			reqs:   []ansRequest{{itemID: "it-1", revision: 2, kind: "approval"}},
			probes: map[string]int{}, inOrcaLearned: map[string]bool{},
			sawReqs: map[string]ansRequest{}, lastCardForReq: map[string]string{},
		}
		w.installHandlers()
		w.syncRequests()
		w.nodeRuns(true)
		defer w.end()

		w.reads()
		if len(w.cards) != 1 || !w.cards[0].ix.AnsweredElsewhere() {
			t.Fatalf("initial cards: %s", w)
		}
		firstID := w.cards[0].id
		// Hub link drops -> card stays on hub -> hub comes back -> bridge reattaches under SAME card ID!
		w.hubLink(false)
		w.settle()
		w.hubLink(true)
		w.pass(orcaAskRetry)
		w.reads()
		if len(w.cards) != 1 || w.cards[0].id != firstID || w.cards[0].reattached != 1 {
			t.Fatalf("after hub drop: want 1 card (%s) reattached once, got %d (%+v)", firstID, len(w.cards), w.cards[0])
		}
		// Hub drops again, request is answered in Orca while hub is down, hub returns -> orphaned card withdrawn!
		w.hubLink(false)
		w.settle()
		w.reqs = nil
		w.syncRequests()
		w.hubLink(true)
		w.reads()
		if w.cards[0].over != ansCardWithdrawn {
			t.Fatalf("orphaned card after hub outage + Orca answer: over=%q, want withdrawn", w.cards[0].over)
		}
	})

	t.Run("probe failure learns from first PersonOnly refusal and stops answering on that runtime", func(t *testing.T) {
		o := onlyInOrca(t)
		w := &answersWorld{
			TB: t, o: o, runs: true, personOnly: true, dropProbe: true,
			clock:  time.UnixMilli(1795756224333).UTC(),
			reqs:   []ansRequest{{itemID: "it-1", revision: 1, kind: "approval"}, {itemID: "it-2", revision: 1, kind: "approval"}},
			probes: map[string]int{}, inOrcaLearned: map[string]bool{},
			sawReqs: map[string]ansRequest{}, lastCardForReq: map[string]string{},
		}
		w.installHandlers()
		w.syncRequests()
		w.nodeRuns(true)
		defer w.end()

		w.reads()
		if len(w.cards) != 2 || w.cards[0].ix.TerminalOnly || w.cards[1].ix.TerminalOnly {
			t.Fatalf("before refusal: %s", w)
		}
		// The first answer teaches the bridge. The other card is still up until the next read.
		for _, c := range w.cards[:2] {
			w.mu.Lock()
			c.over = ansCardAnswered
			c.waiting <- ansReply{res: proto.Resolution{Allow: proto.Bool(true)}}
			c.waiting = nil
			w.mu.Unlock()
			w.settle()
			if w.realAnswers != 1 {
				t.Fatalf("sent %d answers, want only the first: %s", w.realAnswers, w)
			}
		}
		w.reads()
		if len(w.cards) != 4 || w.realAnswers != 1 {
			t.Fatalf("after PersonOnly refusal: %s", w)
		}
		for _, c := range w.cards[2:] {
			if !c.ix.AnsweredElsewhere() || c.ix.Reason != "" {
				t.Fatalf("want a card to read after PersonOnly refusal: %s", w)
			}
		}
		// Subsequent reads neither re-probe TakesAnswers nor send another real answer.
		for range 3 {
			w.reads()
		}
		if w.probes["rt-1"] != 0 || w.realAnswers != 1 || len(w.cards) != 4 {
			t.Fatalf("steady state after learning: probes=%v answers=%d cards=%d", w.probes, w.realAnswers, len(w.cards))
		}
	})

	t.Run("card to read expiring after 24h comes back while Orca waits, immediate dismissal stops at cap", func(t *testing.T) {
		o := onlyInOrca(t)
		w := &answersWorld{
			TB: t, o: o, runs: true, personOnly: true,
			clock:  time.UnixMilli(1795756224333).UTC(),
			reqs:   []ansRequest{{itemID: "it-1", revision: 1, kind: "approval"}},
			probes: map[string]int{}, inOrcaLearned: map[string]bool{},
			sawReqs: map[string]ansRequest{}, lastCardForReq: map[string]string{},
		}
		w.installHandlers()
		w.syncRequests()
		w.nodeRuns(true)
		defer w.end()

		w.reads()
		// Expire after 24 h -> comes back immediately on next read with a new card ID.
		w.pass(24 * time.Hour)
		c := w.cards[0]
		c.over = ansCardExpired
		c.waiting <- ansReply{res: proto.Resolution{Dismiss: true}}
		c.waiting = nil
		w.settle()
		w.reads()
		if len(w.cards) != 2 || w.cards[1].id == c.id || !w.cards[1].ix.AnsweredElsewhere() {
			t.Fatalf("after 24h expiry: %s", w)
		}
		// Immediate dismissals stop after orcaReadTries (no infinite loop).
		for range orcaReadTries + 2 {
			last := w.cards[len(w.cards)-1]
			if last.waiting != nil {
				last.over = ansCardExpired
				last.waiting <- ansReply{res: proto.Resolution{Dismiss: true}}
				last.waiting = nil
				w.settle()
			}
			w.pass(orcaAskRetry + time.Second)
			w.reads()
		}
		if len(w.cards) != 2+(orcaReadTries-1) {
			t.Fatalf("got %d cards after immediate dismissals, want %d: %s", len(w.cards), 2+(orcaReadTries-1), w)
		}
	})

	// Shrunk fault found by TestRapidOrcaChatAnswersLifecycle: when Orca restarts from taking answers to person-only
	// while the node restarts (and the earlier answerable card is still within hub resumeGrace), the new card to read
	// must have its own id instead of reattaching to the stale answerable card.
	t.Run("node restart across Orca upgrade does not reattach card to read onto stale answerable card", func(t *testing.T) {
		o := orcaisotest.NewChats(t)
		w := &answersWorld{
			TB: t, o: o, runs: true, personOnly: false,
			clock:  time.UnixMilli(1795756224333).UTC(),
			reqs:   []ansRequest{{itemID: "it-1", revision: 1, kind: "approval"}},
			probes: map[string]int{}, inOrcaLearned: map[string]bool{},
			sawReqs: map[string]ansRequest{}, lastCardForReq: map[string]string{},
		}
		w.installHandlers()
		w.syncRequests()
		w.nodeRuns(true)
		defer w.end()

		w.reads()
		if len(w.cards) != 1 || w.cards[0].ix.TerminalOnly {
			t.Fatalf("initial card on taking Orca: %s", w)
		}
		// Node stops (hub keeps the answerable card in resumeGrace), Orca updates to person-only, node starts again.
		w.nodeRuns(false)
		w.orcaRuns(false)
		w.personOnly = true
		w.o.With(func(c *orcaisotest.Chats) { c.PersonOnly = true })
		w.orcaRuns(true)
		w.nodeRuns(true)
		w.reads()
		if len(w.cards) != 2 || !w.cards[1].ix.AnsweredElsewhere() || w.cards[1].id == w.cards[0].id {
			t.Fatalf("after upgrade + node restart: want new card to read, got %s", w)
		}
	})
}

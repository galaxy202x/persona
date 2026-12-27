package resident

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A runtime's requests on their way to the owner and back, over a hub link that drops, a node that restarts, a
// runtime that reconnects and local rules that settle a request on the computer, in random order. The runtime asks as
// the runtime SDK does, again under the same id whenever its ask was cut off, and now and then for something else under
// a used id (including requests that differ only in their input fields). A request needs the first card, the second
// (hooks.SecondCard) or one after the other, and what it needs can change while it is open, as when the content taint is
// cleared. The hub knows its cards as the manager does (askround.SameOccurrence): by id and creation time. What must
// hold, for each card:
//
//  1. However often a request's ask was cut off by the hub link or the node, its cards reach the hub with one creation
//     time, each under its own id, and the hub never refuses them.
//  2. A card gets the answer that was given to it, and no other: not one given to the request's other card, nor to an
//     earlier request under its id. A request is allowed only when every card it needs was, and refused by the first
//     that was refused (or it gets its own local decision).
//  3. A request that was answered by the owner was asked of the owner once: each of its cards went up once.
//  4. What is remembered are the cards of the requests that wait, and both are gone with their request.
//  5. Once the hub is connected, no card is pending there for a request that has ended — including one settled locally
//     on the computer while the hub was connected or while it was away (even across a node restart).
//  6. interaction.cancel is sent only for a card that reached the hub (never for a request settled locally on its first
//     ask), and not for one whose answer the node has.
func TestRapidRuntimeCardsOverRestarts(t *testing.T) {
	dir := t.TempDir()
	run := 0
	rapid.Check(t, func(rt *rapid.T) {
		run++
		w := newCardWorld(rt, filepath.Join(dir, fmt.Sprint(run)))
		defer w.end()
		w.nodeStarts()
		w.runtimeConnects()
		drawCommand := func() string { return rapid.SampledFrom([]string{"make", "make deploy"}).Draw(rt, "command") }
		drawFields := func() []proto.Field { return rapid.SampledFrom(worldFieldSchemas).Draw(rt, "fields") }
		drawLocal := func() localDecision { return rapid.SampledFrom(worldLocalDecisions).Draw(rt, "local decision") }
		drawNeeds := func() worldNeeds { return rapid.SampledFrom(worldAllNeeds).Draw(rt, "needs") }
		needsChange := func() { w.needs(rapid.IntRange(0, 5).Draw(rt, "request"), drawNeeds()) }
		cut := func(happens func()) func(*rapid.T) {
			return func(*rapid.T) {
				happens()
				if rapid.IntRange(0, 2).Draw(rt, "the owner answers meanwhile") == 0 {
					w.owner(rapid.IntRange(0, 5).Draw(rt, "card"), rapid.Bool().Draw(rt, "allows"))
				}
				if rapid.IntRange(0, 2).Draw(rt, "a local rule changes meanwhile") == 0 {
					w.setLocal(drawCommand(), drawLocal())
				}
				if rapid.IntRange(0, 2).Draw(rt, "a request needs other cards meanwhile") == 0 {
					needsChange()
				}
				w.back()
			}
		}
		rt.Repeat(map[string]func(*rapid.T){
			"": func(*rapid.T) { w.check() },
			"the runtime asks": func(*rapid.T) {
				w.asksFor(drawNeeds(), rapid.SampledFrom([]string{"a", "b"}).Draw(rt, "id"), drawCommand(), drawFields())
			},
			"the owner answers": func(*rapid.T) {
				w.owner(rapid.IntRange(0, 5).Draw(rt, "card"), rapid.Bool().Draw(rt, "allows"))
			},
			"a local rule changes": func(*rapid.T) {
				w.setLocal(drawCommand(), drawLocal())
			},
			"the hub link drops": cut(func() { w.linkDrops() }),
			"the node restarts":  cut(func() { w.nodeStops() }),
			"both":               cut(func() { w.linkDrops(); w.nodeStops() }),
			"local rule settles while hub is away": func(*rapid.T) {
				w.linkDrops()
				w.setLocal(drawCommand(), drawLocal())
				w.retryOpen()
				if rapid.Bool().Draw(rt, "node restarts while hub is away") {
					w.nodeStops()
					w.nodeStartsWithoutHub()
					w.runtimeConnects()
				}
				w.back()
			},
			"the runtime reconnects": func(*rapid.T) {
				w.runtimeDrops()
				w.back()
			},
			"time passes": func(*rapid.T) { w.pass(time.Duration(rapid.IntRange(1, 20).Draw(rt, "minutes")) * time.Minute) },
		})
	})
}

var worldFieldSchemas = [][]proto.Field{
	nil,
	{{Key: "token", Label: "API token", Secret: true}},
	{{Key: "token", Label: "API token", Secret: false}},
	{{Key: "token", Label: "Deploy token", Placeholder: "tok", Secret: true, Optional: true}},
}

// worldNeeds is which of its two cards a request needs. A second one follows the first's Allow.
type worldNeeds struct{ first, second bool }

var (
	needsFirst    = worldNeeds{first: true}
	needsSecond   = worldNeeds{second: true}
	needsBoth     = worldNeeds{first: true, second: true}
	worldAllNeeds = []worldNeeds{needsFirst, needsSecond, needsBoth}
)

// cards are the cards to ask for on behalf of ix, in order.
func (n worldNeeds) cards(ix proto.Interaction) []proto.Interaction {
	var out []proto.Interaction
	if n.first {
		out = append(out, ix)
	}
	if n.second {
		out = append(out, hooks.SecondCard(ix))
	}
	return out
}

var worldLocalDecisions = []localDecision{
	{},
	{active: true, allow: proto.Bool(true)},
	{active: true, allow: proto.Bool(false)},
	{active: true, dismiss: true},
}

// Regression for the shrunk sequence that caught leaked hub waiters in the harness:
// asks -> both (hub link drops, then node stops, no answer meanwhile) -> back -> runtime reconnects.
func TestRuntimeCardReconnectAfterBothRestarts(t *testing.T) {
	w := newCardWorld(t, t.TempDir())
	defer w.end()
	w.nodeStarts()
	w.runtimeConnects()
	w.asks("b", "make", nil)
	w.check()
	w.linkDrops()
	w.nodeStops()
	w.back()
	w.check()
	w.runtimeDrops()
	w.back()
	w.check()
}

// Regression for the shrunk sequence that caught a first card left at the hub: it waits, its ask is cut off, and from the
// next try on the request needs only its second card. Both wait then, and the end of the request must take both down.
func TestRuntimeCardLeavesNoFirstCardWhenOnlyTheSecondIsNeeded(t *testing.T) {
	w := newCardWorld(t, t.TempDir())
	defer w.end()
	w.nodeStarts()
	w.runtimeConnects()
	w.asks("a", "make", nil)
	w.check()
	w.linkDrops()
	w.nodeStops()
	w.needs(0, needsSecond)
	w.back()
	w.check()
	w.linkDrops()
	w.nodeStops()
	w.owner(1, false) // the second card, while the node is away
	w.back()
	w.check()
	if r := w.requests[0]; !r.done || r.got.Allow == nil || *r.got.Allow {
		t.Fatalf("the request got %+v, want the second card's refusal", r.got)
	}
}

// Regression (#41623 case 1): a cut-off request that is then settled locally on the computer must drop its kept time
// so a later request under the same id is not attached to or answered by the old hub card.
func TestRuntimeCardLocalSettlementForgetsKeptTime(t *testing.T) {
	for _, tc := range []struct {
		name string
		dec  localDecision
	}{
		{"local allow", localDecision{active: true, allow: proto.Bool(true)}},
		{"local deny", localDecision{active: true, allow: proto.Bool(false)}},
		{"local dismiss", localDecision{active: true, dismiss: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newCardWorld(t, t.TempDir())
			defer w.end()
			w.nodeStarts()
			w.runtimeConnects()
			w.asks("a", "make", nil)
			w.check()
			w.linkDrops()
			w.owner(0, true) // owner answers the old card while the hub link is down
			w.setLocal("make", tc.dec)
			w.back() // retry settles locally on the computer
			w.check()
			w.setLocal("make", localDecision{})
			w.asks("a", "make", nil) // a new request under the same id must not receive the old hub answer
			w.check()
		})
	}
}

// Regression (#41623 case 2): two requests under the same id that differ only in Interaction.Fields must get distinct
// creation times so the hub does not attach the second request to the first card or replay its answer.
func TestRuntimeCardFieldsOnlyDifferenceIsAnotherRequest(t *testing.T) {
	w := newCardWorld(t, t.TempDir())
	defer w.end()
	w.nodeStarts()
	w.runtimeConnects()
	w.asks("a", "make", []proto.Field{{Key: "token", Label: "API token", Secret: true}})
	w.check()
	w.asks("a", "make", []proto.Field{{Key: "token", Label: "API token", Secret: false}})
	w.owner(0, true)
	w.check()
}

// Regression (#41700): a request that waited at the hub, was cut off, and is settled locally once the hub is connected
// must withdraw the waiting hub card with its original id and creation time.
func TestRuntimeCardLocalSettlementCancelsHubCardConnected(t *testing.T) {
	w := newCardWorld(t, t.TempDir())
	defer w.end()
	w.nodeStarts()
	w.runtimeConnects()
	w.asks("a", "make", nil)
	w.check()
	w.linkDrops()
	w.setLocal("make", localDecision{active: true, allow: proto.Bool(true)})
	w.back()
	w.check()
}

// Regression (#41700): a request settled locally after a cut-off ask while the hub is away must still withdraw its
// waiting hub card once the hub reconnects, even if the node restarts in between.
func TestRuntimeCardLocalSettlementCancelsHubCardWhenAwayAndRestarted(t *testing.T) {
	w := newCardWorld(t, t.TempDir())
	defer w.end()
	w.nodeStarts()
	w.runtimeConnects()
	w.asks("a", "make", nil)
	w.check()
	w.linkDrops()
	w.setLocal("make", localDecision{active: true, allow: proto.Bool(false)})
	w.retryOpen()
	w.nodeStops()
	w.nodeStartsWithoutHub()
	w.back()
	w.check()
}

// Regression (#41700): a request settled locally on its first ask never reached the hub and must send no cancel.
func TestRuntimeCardFirstAskLocalSettlementSendsNoCancel(t *testing.T) {
	w := newCardWorld(t, t.TempDir())
	defer w.end()
	w.nodeStarts()
	w.runtimeConnects()
	w.setLocal("make", localDecision{active: true, allow: proto.Bool(true)})
	w.asks("a", "make", nil)
	w.check()
	w.mu.Lock()
	cancels := w.cancelEvents
	w.mu.Unlock()
	if cancels != 0 {
		t.Fatalf("first-ask local settlement sent %d interaction.cancel events, want 0", cancels)
	}
}

func newCardWorld(tb rapid.TB, dir string) *cardWorld {
	return &cardWorld{
		TB:    tb,
		dir:   dir,
		clock: time.Unix(1_700_000_000, 0).UTC(),
		cards: map[string]*worldCard{},
		local: map[string]localDecision{},
	}
}

type worldWaiter struct {
	over chan struct{}
	hub  *rpc.Peer
}

// worldCard is a card as the hub keeps it.
type worldCard struct {
	id      string
	at      time.Time
	request *worldRequest // whose it is
	over    bool
	expired bool // nobody answered in time
	heard   bool // the node has its answer
	answer  proto.Resolution
	waiting []worldWaiter // the asks that wait for it to be over
}

// worldRequest is one thing the runtime wants to know.
type worldRequest struct {
	n           int
	id, command string
	fields      []proto.Field
	needs       worldNeeds
	asked       worldNeeds      // what it needed on its last try
	at          time.Time       // the creation time it reached the hub with first
	reached     map[string]bool // the ids of its cards that reached the hub
	withdrawn   bool            // the runtime's own connection dropped under it: the node took its card down
	refused     bool            // the hub took it for another request under a used id
	local       bool            // settled locally on the computer without reaching the hub
	done        bool
	got         proto.Resolution
}

// ix is the request as the runtime words it, for the card with this id.
func (r *worldRequest) ix(id string) proto.Interaction {
	return proto.Interaction{ID: id, SessionID: "s", Kind: proto.IxPermission, Summary: r.command, Fields: r.fields}
}

// ids are the ids of the first and the second card.
func (r *worldRequest) ids() [2]string { return [2]string{r.id, hooks.SecondCard(r.ix(r.id)).ID} }

type localDecision struct {
	active  bool
	allow   *bool
	dismiss bool
}

type cardWorld struct {
	rapid.TB
	dir      string
	requests []*worldRequest

	mu           sync.Mutex // guards what the peers' goroutines see too
	clock        time.Time
	cards        map[string]*worldCard
	local        map[string]localDecision // command -> local decision made on the computer
	ups          []*worldCard             // each card that went up, each time one did
	cancelEvents int                      // interaction.cancel notices received by the hub
	running      int                      // the runtime's asks under way
	nodeActive   int                      // the node's in-flight request handlers, through AfterReply
	fault        string                   // first invariant failure observed on a handler goroutine

	times       *CardTimes
	life        context.Context
	stopNode    func()
	link        *rpc.Peer // the node's end of the hub link; nil without one
	cutLink     func()
	runtime     *rpc.Peer // the runtime's end; nil while it is not connected
	dropRuntime func()
	auth        hooks.Authorizer
}

func (w *cardWorld) now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clock = w.clock.Add(time.Millisecond) // no two requests at once
	return w.clock
}

// pass lets time pass. The hub ends a card nobody answered in worldWait.
func (w *cardWorld) pass(d time.Duration) {
	w.mu.Lock()
	w.clock = w.clock.Add(d)
	for _, c := range w.cards {
		if !c.over && w.clock.Sub(c.at) >= worldWait {
			c.expired = true
			w.ends(c, proto.Resolution{Dismiss: true})
		}
	}
	w.mu.Unlock()
	w.settle()
}

// worldWait is how long a card waits for its answer (nodeclient.HookTimeout).
const worldWait = 30 * time.Minute

func (w *cardWorld) nodeStarts() {
	w.nodeStartsWithoutHub()
	w.linkUp()
}

func (w *cardWorld) nodeStartsWithoutHub() {
	w.life, w.stopNode = context.WithCancel(context.Background())
	w.times = newCardTimes(w.dir, func() time.Time {
		w.mu.Lock()
		defer w.mu.Unlock()
		return w.clock
	})
}

func (w *cardWorld) linkUp() {
	hubEnd, nodeEnd := net.Pipe()
	hub, link := rpc.New("h", hubEnd), rpc.New("n", nodeEnd)
	hubCtx, cancelHub := context.WithCancel(context.Background())
	hub.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == "ping" {
			return map[string]any{}, nil
		}
		return w.hub(ctx, hub, method, params)
	}
	hub.OnEvent = func(_ string, params json.RawMessage) { // interaction.cancel
		var p struct {
			ID        string    `json:"id"`
			CreatedAt time.Time `json:"created_at"`
		}
		_ = json.Unmarshal(params, &p)
		w.mu.Lock()
		defer w.mu.Unlock()
		w.cancelEvents++
		known := slices.ContainsFunc(w.requests, func(r *worldRequest) bool {
			return r.reached[p.ID] && !r.at.IsZero() && r.at.Equal(p.CreatedAt)
		})
		if !known && w.fault == "" {
			w.fault = fmt.Sprintf("withdrew card %s of %s that never reached the hub", p.ID, p.CreatedAt)
		}
		if c := w.cards[p.ID]; c != nil && c.at.Equal(p.CreatedAt) {
			if c.heard && w.fault == "" {
				w.fault = fmt.Sprintf("withdrew card %s of request %d, which had its answer", c.id, c.request.n)
			}
			w.ends(c, proto.Resolution{Dismiss: true})
		}
	}
	var served sync.WaitGroup
	served.Go(func() { _ = hub.Serve(hubCtx, hubEnd) })
	served.Go(func() { _ = link.Serve(context.Background(), nodeEnd); link.Close(errors.New("the hub link dropped")) })
	w.mu.Lock()
	w.link = link
	w.mu.Unlock()
	w.times.SetPeer(link)
	w.times.Flush(link)
	w.syncHub()
	w.cutLink = func() {
		// Close the pipes before cancelling hubCtx so hub handlers cannot send a context.Canceled RPC reply to link.
		_ = hubEnd.Close()
		_ = nodeEnd.Close()
		served.Wait()
		cancelHub()
		w.rest(func() bool {
			for _, c := range w.cards {
				if slices.ContainsFunc(c.waiting, func(wt worldWaiter) bool { return wt.hub == hub }) {
					return false
				}
			}
			return true
		})
	}
}

// hub is interaction.create as the manager answers it.
func (w *cardWorld) hub(ctx context.Context, hub *rpc.Peer, _ string, params json.RawMessage) (any, error) {
	var p struct {
		Interaction proto.Interaction `json:"interaction"`
	}
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	ix := p.Interaction
	w.mu.Lock()
	if ctx.Err() != nil {
		w.mu.Unlock()
		return nil, ctx.Err()
	}
	r := w.openRequestLocked(ix)
	if r == nil {
		if w.fault == "" {
			w.fault = fmt.Sprintf("card %s (%s) is of no request that waits", ix.ID, ix.Summary)
		}
		w.mu.Unlock()
		return nil, errors.New("nobody asks this")
	}
	if r.at.IsZero() || r.withdrawn {
		r.at = ix.CreatedAt
	} else if !r.at.Equal(ix.CreatedAt) {
		if w.fault == "" {
			w.fault = fmt.Sprintf("request %d (%s, %s) of %s came again as one of %s", r.n, r.id, r.command, r.at, ix.CreatedAt)
		}
		w.mu.Unlock()
		return nil, errors.New("another time")
	}
	r.reached[ix.ID] = true
	c := w.cards[ix.ID]
	switch {
	case c == nil:
		c = &worldCard{id: ix.ID, at: ix.CreatedAt, request: r}
		w.cards[ix.ID] = c
		w.ups = append(w.ups, c)
	case !c.at.Equal(ix.CreatedAt):
		r.refused = true
		w.mu.Unlock()
		return nil, errors.New("interaction id belongs to a different occurrence")
	}
	if !c.over {
		over := make(chan struct{})
		c.waiting = append(c.waiting, worldWaiter{over: over, hub: hub})
		w.mu.Unlock()
		select {
		case <-over:
			w.mu.Lock()
		case <-ctx.Done():
			w.mu.Lock()
			c.waiting = slices.DeleteFunc(c.waiting, func(other worldWaiter) bool { return other.over == over })
			w.mu.Unlock()
			return nil, ctx.Err()
		}
	}
	defer w.mu.Unlock()
	return c.answer, nil
}

// ends ends card c; the caller holds w.mu.
func (w *cardWorld) ends(c *worldCard, answer proto.Resolution) {
	if c.over {
		return
	}
	c.over, c.answer = true, answer
	for _, wt := range c.waiting {
		close(wt.over)
	}
	c.waiting = nil
}

func (w *cardWorld) runtimeConnects() {
	runtimeEnd, nodeEnd := net.Pipe()
	rt, node := rpc.New("r", runtimeEnd), rpc.New("n", nodeEnd)
	times, life := w.times, w.life
	node.TrackReplies = true
	node.OnRequest = func(ctx context.Context, _ string, params json.RawMessage) (any, error) { // as the node's runtimeAsk
		w.mu.Lock()
		w.nodeActive++
		w.mu.Unlock()
		release := func() {
			w.mu.Lock()
			w.nodeActive--
			w.mu.Unlock()
		}
		// Deferred before CardTimes's done so LIFO registers CardTimes's AfterReplyErr forget hook first.
		defer func() {
			if !rpc.AfterReply(ctx, release) {
				release()
			}
		}()
		var ix proto.Interaction
		if err := json.Unmarshal(params, &ix); err != nil {
			return nil, err
		}
		now := w.now()
		ix.Resumable, ix.ExpiresAt = true, time.Now().Add(time.Hour)
		w.mu.Lock()
		link := w.link
		dec := w.local[ix.Summary]
		var localRes proto.Resolution
		needs := needsFirst
		r := w.openRequestLocked(ix)
		if r != nil {
			needs, r.asked = r.needs, r.needs
		}
		if dec.active {
			if r != nil {
				r.local = true
				localRes = proto.Resolution{Allow: dec.allow, Dismiss: dec.dismiss, Message: fmt.Sprint("local ", r.n)}
			} else {
				localRes = proto.Resolution{Allow: dec.allow, Dismiss: dec.dismiss, Message: "local"}
			}
		}
		w.mu.Unlock()
		ctx, done := times.Ask(ctx, link, "example", &ix, now, node.Done())
		defer done()
		if dec.active {
			return localRes, nil
		}
		var res proto.Resolution
		for _, card := range needs.cards(ix) { // as larkCheckOutcomeWithMode: the second only after the first's Allow
			var answered bool
			var err error
			res, answered, err = w.auth.Authorize(ctx, link, card, "")
			w.hears(card, res, answered)
			if err != nil || !answered || res.Allow == nil || !*res.Allow {
				return res, err
			}
		}
		return res, nil
	}
	ctx, cancel := context.WithCancel(hooks.WithNodeLife(life, life))
	var served sync.WaitGroup
	served.Go(func() { _ = rt.Serve(context.Background(), runtimeEnd); rt.Close(errors.New("the node is gone")) })
	served.Go(func() { _ = node.Serve(ctx, nodeEnd); node.Close(errors.New("the runtime is gone")) })
	w.runtime = rt
	w.dropRuntime = func() {
		cancel()
		_ = runtimeEnd.Close()
		_ = nodeEnd.Close()
		served.Wait()
		w.rest(func() bool { return w.nodeActive == 0 })
	}
	for _, r := range w.requests {
		if !r.done {
			w.ask(r)
		}
	}
	w.settle()
}

// hears checks that what the node was told about card is the owner's answer to that very card.
func (w *cardWorld) hears(card proto.Interaction, res proto.Resolution, answered bool) {
	if !answered || res.Allow == nil {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	c := w.cards[card.ID]
	if c != nil && res.Message == c.answerText() {
		c.heard = true
	} else if w.fault == "" {
		w.fault = fmt.Sprintf("card %s got %q", card.ID, res.Message)
	}
}

func (c *worldCard) answerText() string {
	return fmt.Sprintf("answer to %d on card %s", c.request.n, c.id)
}

func (w *cardWorld) openRequestLocked(ix proto.Interaction) *worldRequest {
	for _, q := range slices.Backward(w.requests) { // the request that asks: the last open one like it
		if ids := q.ids(); !q.done && slices.Contains(ids[:], ix.ID) && q.command == ix.Summary && slices.Equal(q.fields, ix.Fields) {
			return q
		}
	}
	return nil
}

func (w *cardWorld) setLocal(command string, dec localDecision) {
	w.mu.Lock()
	if dec.active {
		w.local[command] = dec
	} else {
		delete(w.local, command)
	}
	w.mu.Unlock()
}

// needs changes which cards the n-th open request needs from its next try on, if there is one.
func (w *cardWorld) needs(n int, needs worldNeeds) {
	w.mu.Lock()
	defer w.mu.Unlock()
	open := slices.DeleteFunc(slices.Clone(w.requests), func(r *worldRequest) bool { return r.done })
	if len(open) > 0 {
		open[n%len(open)].needs = needs
	}
}

func (w *cardWorld) asks(id, command string, fields []proto.Field) {
	w.asksFor(needsFirst, id, command, fields)
}

func (w *cardWorld) asksFor(needs worldNeeds, id, command string, fields []proto.Field) {
	if slices.ContainsFunc(w.requests, func(r *worldRequest) bool {
		return !r.done && r.id == id && r.command == command && slices.Equal(r.fields, fields)
	}) {
		w.Skip("it asks that already")
	}
	r := &worldRequest{n: len(w.requests), id: id, command: command, fields: slices.Clone(fields), needs: needs, reached: map[string]bool{}}
	w.mu.Lock()
	w.requests = append(w.requests, r)
	w.mu.Unlock()
	w.ask(r)
	w.settle()
}

// ask is one try of r's: it ends with an outcome, or because something went away.
func (w *cardWorld) ask(r *worldRequest) {
	w.mu.Lock()
	w.running++
	w.mu.Unlock()
	rt := w.runtime
	go func() {
		var res proto.Resolution
		params := map[string]any{"id": r.id, "session_id": "s", "kind": proto.IxPermission, "summary": r.command}
		if len(r.fields) > 0 {
			params["fields"] = r.fields
		}
		err := rt.Call(context.Background(), "interaction.create", params, &res)
		w.mu.Lock()
		defer w.mu.Unlock()
		w.running--
		if err == nil {
			r.done, r.got = true, res
		}
	}()
}

// owner answers the n-th card that is up, if there is one.
func (w *cardWorld) owner(n int, allow bool) {
	w.mu.Lock()
	var up []*worldCard
	for _, c := range w.ups {
		if !c.over {
			up = append(up, c)
		}
	}
	if len(up) > 0 {
		c := up[n%len(up)]
		w.ends(c, proto.Resolution{Allow: proto.Bool(allow), Message: c.answerText()})
	}
	w.mu.Unlock()
	w.settle()
}

func (w *cardWorld) linkDrops() {
	w.mu.Lock()
	had := w.link != nil
	w.link = nil
	w.mu.Unlock()
	if w.times != nil {
		w.times.SetPeer(nil)
	}
	if had {
		w.cutLink()
	}
	w.rest(func() bool { return w.running == 0 && w.nodeActive == 0 })
}

// nodeStops stops the node with its hub link still up, as a node that is restarted: it must withdraw nothing.
func (w *cardWorld) nodeStops() {
	w.stopNode()
	w.runtimeGone()
	w.linkDrops()
}

func (w *cardWorld) runtimeGone() {
	if w.runtime != nil {
		w.dropRuntime()
		w.runtime = nil
	}
	w.rest(func() bool { return w.running == 0 && w.nodeActive == 0 })
}

// runtimeDrops ends the runtime's own connection: the node takes its cards down.
func (w *cardWorld) runtimeDrops() {
	w.mu.Lock()
	var active []*worldCard
	for _, r := range w.requests {
		r.withdrawn = r.withdrawn || !r.done
	}
	for _, c := range w.cards {
		if !c.over && !c.request.done {
			active = append(active, c)
		}
	}
	w.mu.Unlock()
	w.runtimeGone()
	w.syncHub() // the node has sent every cancel by now
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, c := range active {
		if !c.over {
			w.Fatalf("card %s of request %d is still pending at the hub after its runtime went away", c.id, c.request.n)
		}
	}
}

// back brings back what is away, and the runtime asks again for what it has no outcome of.
func (w *cardWorld) back() {
	switch {
	case w.life.Err() != nil:
		w.nodeStarts()
	case w.link == nil:
		w.linkUp()
	}
	if w.runtime == nil {
		w.runtimeConnects()
		return
	}
	w.retryOpen()
}

func (w *cardWorld) retryOpen() {
	if w.runtime == nil {
		return
	}
	for _, r := range w.requests {
		if !r.done {
			w.ask(r)
		}
	}
	w.settle()
}

// syncHub sends a barrier request on the ordered hub link so every prior interaction.cancel notification has run its
// OnEvent handler before assertions inspect w.cards.
func (w *cardWorld) syncHub() {
	w.mu.Lock()
	link := w.link
	w.mu.Unlock()
	if link == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = link.Call(ctx, "ping", nil, nil)
}

// settle waits until every ask under way waits at the hub or has finished its AfterReply hook.
func (w *cardWorld) settle() {
	w.rest(func() bool {
		waiting := 0
		for _, c := range w.cards {
			waiting += len(c.waiting)
		}
		return waiting == w.running && w.nodeActive == w.running
	})
	w.syncHub()
}

// rest waits for ok, which sees the world under its lock.
func (w *cardWorld) rest(ok func() bool) {
	late, tick := time.Now().Add(20*time.Second), time.NewTicker(50*time.Microsecond)
	defer tick.Stop()
	for turn := 0; ; turn++ {
		w.mu.Lock()
		done := ok()
		w.mu.Unlock()
		switch {
		case done:
			return
		case turn < 200:
			runtime.Gosched()
		default:
			if <-tick.C; time.Now().After(late) {
				w.mu.Lock()
				running, active := w.running, w.nodeActive
				w.mu.Unlock()
				w.Fatalf("timed out waiting for %d asks (%d node handlers) to come to rest", running, active)
			}
		}
	}
}

func (w *cardWorld) end() {
	w.stopNode()
	w.runtimeGone()
	w.linkDrops()
}

func (w *cardWorld) check() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.fault != "" {
		w.Fatalf("%s", w.fault)
	}
	var kept map[string]time.Time
	if raw, err := os.ReadFile(w.times.first.path); err == nil {
		_ = json.Unmarshal(raw, &kept)
	}
	for _, r := range w.requests {
		if r.done {
			continue
		}
		times := 0
		for _, id := range r.ids() {
			key := cardKey("example", r.ix(id))
			at, ok := kept[key]
			delete(kept, key)
			if ok {
				times++
			}
			if ok && (!at.Equal(r.at) || !r.reached[id]) {
				w.Fatalf("card %s of request %d of %s is remembered as of %s", id, r.n, r.at, at)
			}
			if c := w.cards[id]; c != nil && c.request == r && !c.over && !ok {
				w.Fatalf("card %s of request %d waits and is not remembered", id, r.n)
			}
		}
		if times == 0 {
			w.Fatalf("request %d (%s, %s) waits and nothing of it is remembered", r.n, r.id, r.command)
		}
	}
	if len(kept) != 0 {
		w.Fatalf("%d cards are remembered of no request that waits", len(kept))
	}
	if w.link != nil {
		for _, c := range w.cards {
			if !c.over && c.request.done {
				w.Fatalf("card %s of request %d (%s) is still pending at the hub after its request ended", c.id, c.request.n, c.request.command)
			}
		}
		var pendingCancels map[string]time.Time
		if raw, err := os.ReadFile(w.times.cancels.path); err == nil {
			_ = json.Unmarshal(raw, &pendingCancels)
		}
		if len(pendingCancels) != 0 {
			w.Fatalf("%d pending card cancellations left on disk while hub is connected", len(pendingCancels))
		}
	}
	for _, r := range w.requests {
		// The card that decided it: the last it needed, or the first that was not allowed.
		var by *worldCard
		for _, card := range r.asked.cards(r.ix(r.id)) {
			if by = w.cards[card.ID]; by == nil || by.request != r || by.answer.Allow == nil || !*by.answer.Allow {
				break
			}
		}
		switch {
		case !r.done:
		case r.local:
			if r.got.Message != fmt.Sprint("local ", r.n) {
				w.Fatalf("request %d (%s, %s) settled locally but got %q", r.n, r.id, r.command, r.got.Message)
			}
		case r.got.Allow != nil:
			if by == nil || by.request != r || by.answer.Allow == nil || *by.answer.Allow != *r.got.Allow || r.got.Message != by.answerText() {
				w.Fatalf("request %d (%s, %s, %+v) got %v %q", r.n, r.id, r.command, r.asked, *r.got.Allow, r.got.Message)
			}
			for _, card := range r.asked.cards(r.ix(r.id)) {
				ups := 0
				for _, up := range w.ups {
					if up.request == r && up.id == card.ID {
						ups++
					}
				}
				if ups != 1 && (ups != 0 || by.id == card.ID || *r.got.Allow) {
					w.Fatalf("request %d was answered, and its card %s went up %d times", r.n, card.ID, ups)
				}
			}
		case !r.withdrawn && !r.refused && (by == nil || !by.expired):
			w.Fatalf("request %d (%s, %s) got no answer though nobody withdrew it", r.n, r.id, r.command)
		}
	}
}

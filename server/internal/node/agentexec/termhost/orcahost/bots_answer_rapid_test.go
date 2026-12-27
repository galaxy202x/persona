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
	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The owner's answer to a bot's question on its way to the bot, whatever happens in between. The test runs the
// bridge's own refresh, as its poll does, against a fake Orca and a fake phone, in random order with: the owner
// answering (a pick, words, both), handing back, answering a card that is gone or going; Orca taking a comment or a
// message, losing it, taking it and losing the reply, turning it down or not saying; Orca, the node and the hub going
// away and coming back, also with an answer in Orca's hands; the bot's chats changing; the item asking something else
// or not waiting any more; and time passing. What must hold:
//
//  1. An answered card reaches the bot once at most, as a message in its chat or as a comment on the item.
//  2. An answer that did not arrive is not lost quietly: while the item still waits on the question, the question is
//     back on the phone as another card, which says so.
//  3. Every try of one answer goes under one id, with the same words.
//  4. No card waits for a question the item does not wait on, or while Orca is stopped; never two cards wait at once;
//     each new question gets a card of its own, and one the bridge took down comes back while the item waits.
//  5. The tries are bounded: an answer Orca does not say it took is sent three times at most (a comment once), and with
//     Orca answering again every answer is settled after a few reads, and nothing is sent or asked after that.
//  6. The bot's row asks for the question for as long as the item waits on it, until the bridge knows that the bot has
//     the owner's answer; then it asks no more, whatever Orca lists, in a node that has just started too (#41425).
func TestRapidOrcaItemAnswerLifecycle(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		w := newItemWorld(t, rt, rapid.Bool().Draw(rt, "Orca takes no comment"))
		defer w.end()
		w.rt = rt
		// An event, and mostly a read of the bridge's after it, as its poll makes one every few seconds.
		event := func(happens func()) func(*rapid.T) {
			return func(*rapid.T) {
				happens()
				if rapid.IntRange(0, 3).Draw(rt, "the bridge reads") > 0 {
					w.comeBack()
					w.pass(w.drawTime())
					w.drawLastMoment()
					w.reads()
				}
			}
		}
		rt.Repeat(map[string]func(*rapid.T){ // the owner's three times: it happens more often
			"":                    func(*rapid.T) { w.checkOnce(); w.checkRow() },
			"the owner acts":      event(w.drawOwner),
			"the owner is quick":  event(w.drawOwner),
			"the owner is there":  event(w.drawOwner),
			"something goes away": event(func() { w.goesAway(w.draw("what", "Orca", "the node", "the hub")) }),
			"the item moves on":   event(func() { w.moveOn(w.drawMove()) }),
			"the bot's chats": event(func() {
				w.chats(w.draw("chats", "a reset", "no Home Chat", "a Home Chat again", "closed ones not listed"))
			}),
			"nothing": event(func() {}),
		})
		w.converge()
	})
}

// The cases the property test found, and the ways an answer meets a restart, step by step. Each ends with everything
// back and the invariants checked.
func TestOrcaItemAnswerMeetsARestart(t *testing.T) {
	const stopped, unclear = "because Orca wasn’t running on that computer", "It’s not clear whether the bot got your last answer"
	for _, tc := range []struct {
		name  string
		takes bool // Orca takes the owner's comment
		steps func(w *itemWorld)
		says  []string // how each card's text starts, in order
		sent  int      // the messages and comments that arrive
	}{
		{"answered while Orca is stopped, then the node restarts", false, func(w *itemWorld) {
			w.goesAway("Orca")
			w.answers("words 1")
			w.goesAway("the node")
		}, []string{"**Find latency wins**", "The bot didn’t get your last answer, " + stopped}, 0},
		{"the node stops with a lost message in Orca's hands", false, func(w *itemWorld) {
			w.fates = []itemFate{{"nothing", "answered"}, {"the node stops", "lost"}}
			w.answers("words 1")
		}, []string{"**Find latency wins**"}, 1},
		{"the node stops with a taken message in Orca's hands", false, func(w *itemWorld) {
			w.fates = []itemFate{{"nothing", "answered"}, {"the node stops", "taken, the reply lost"}}
			w.answers("words 1")
		}, []string{"**Find latency wins**"}, 1},
		{"the node stops with a comment in Orca's hands", true, func(w *itemWorld) {
			w.fates = []itemFate{{"the node stops", "taken, the reply lost"}}
			w.answers("words 1")
		}, []string{"**Find latency wins**", unclear}, 1},
		{"answered as Orca stops and the card is taken down", false, func(w *itemWorld) {
			w.goesAway("Orca")
			w.last, w.lastWords, w.lastAnswer = w.cards[0], "words 1", proto.Resolution{Text: "words 1"}
			w.reads()
		}, []string{"**Find latency wins**", "The bot didn’t get your last answer, " + stopped}, 0},
		{"taken down as Orca stops, then the node restarts", false, func(w *itemWorld) {
			w.goesAway("Orca")
			w.reads()
			w.goesAway("the node")
		}, []string{"**Find latency wins**", "**Find latency wins**"}, 0},
		{"turned down, then the node restarts", false, func(w *itemWorld) {
			w.fates = []itemFate{{"nothing", "answered"}, {"nothing", "turned down"}}
			w.answers("words 1")
			w.goesAway("the node")
		}, []string{"**Find latency wins**", "The bot didn’t get your last answer. Orca turned it down"}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := newItemWorld(t, t, !tc.takes)
			defer w.end()
			w.reads()
			tc.steps(w)
			w.converge()
			if len(w.cards) != len(tc.says) || len(w.orca.Took())+len(w.orca.Commented()) != tc.sent {
				t.Fatalf("want %d cards and %d answers: %s", len(tc.says), tc.sent, w)
			}
			for i, c := range w.cards {
				if !strings.HasPrefix(c.text, tc.says[i]) {
					t.Fatalf("card %d asks %q, want it to start with %q", i, c.text, tc.says[i])
				}
			}
		})
	}
}

// The owner has done their part once the bot has the answer: the bot's row asks no more and the manager is told, although
// Orca lists the question until the bot has recorded the answer on its item, and it stays so in a node that starts
// again. The item's next question asks at once, and goes on asking when its card is handed back.
func TestAnsweredOrcaItemLeavesTheBotsRow(t *testing.T) {
	w := newItemWorld(t, t, true)
	defer w.end()
	row := func(when string, want int) {
		t.Helper()
		if needs, asks := w.row(); needs != want || (asks != "") != (want > 0) {
			t.Fatalf("%s: %d wait and it asks %q, want %d", when, needs, asks, want)
		}
	}
	w.reads()
	row("the card is up", 1)
	told := func() int {
		w.local.mu.Lock()
		defer w.local.mu.Unlock()
		return w.local.told
	}
	before := told()
	w.answers("words 1")
	row("the bot has the answer", 0)
	// The bridge tells the manager after it has kept the answer, so this may still be on its way when all else rests.
	w.until("the manager to be told to read the bots again", func() bool { return told() > before })
	w.goesAway("the node")
	row("the node restarts", 0)
	w.nodeRuns(true)
	w.reads()
	row("the new node has read the bots", 0)
	w.moveOn("")
	row("the bot asks something else", 1)
	w.reads()
	w.owner(w.cards[len(w.cards)-1], itemHandedBack, "", proto.Resolution{Dismiss: true})
	row("its card was handed back", 1)
}

const (
	itemUp         = ""
	itemAnswered   = "answered"
	itemHandedBack = "handed back"
	itemTakenDown  = "taken down"
	itemEnded      = "ended by the hub"

	itemMessageMethod = "agentSession.send"
	itemCommentMethod = "bots.items.owner.comment"
	// itemSaysWhy is in every reason a card gives for coming back.
	itemSaysWhy = "your last answer"
	// itemGrace is how long the hub keeps a card up that no node waits on.
	itemGrace = 3 * time.Minute
)

// itemReply is what the hub answers to a bridge's ask.
type itemReply struct {
	res proto.Resolution
	err error
}

// itemCard is one card on the owner's phone, as the hub keeps it.
type itemCard struct {
	id       string
	question string // the question (its event) the item waited on when the card went up
	text     string // what it asks
	over     string // how it ended; itemUp while it is up
	words    string // the owner's answer
	answer   proto.Resolution
	waiting  chan itemReply    // the ask of a bridge that waits for the answer; nil: the hub keeps the answer for the next
	left     time.Time         // when nobody waited any more
	given    bool              // a bridge got the answer
	sent     map[string]string // the id the answer went to Orca under, by method
	tries    map[string]int    // how often it did, the node still running afterwards
	silent   bool              // Orca never says what became of it (drawFate)
	known    bool              // a bridge heard from Orca that the bot has it
}

// itemCall is a comment or a message in Orca's hands: the test says what becomes of it.
type itemCall struct {
	method, id, text string
	params           orcarttest.Params
	reply            chan any
}

// itemFate is what happens while Orca has a call, and what becomes of the call.
type itemFate struct{ meanwhile, fate string }

// itemWorld is the bot's item in Orca, the node's bridge and the owner's phone.
type itemWorld struct {
	rapid.TB
	rt     *rapid.T // draws what happens; nil: as the test says, with fates for what becomes of the next answers
	fates  []itemFate
	orca   *orcaisotest.Bots
	local  *listLocal
	calls  chan *itemCall
	over   chan struct{}
	bridge *Bridge // nil while the node is stopped
	life   context.Context
	stop   func()
	runs   bool   // Orca runs
	starts int    // how often it started
	asked  int    // how many questions the bot asked
	said   int    // how many answers the owner gave
	ran    bool   // Orca ran when the bridge last read
	saw    string // the question the bridge saw then

	mu         sync.Mutex // guards what the bridge's goroutines see too
	clock      time.Time
	question   string // the event of the question the item waits on; "" while it waits on none
	noHub      bool
	cards      []*itemCard
	last       *itemCard // the card the owner will answer just before it is taken down
	lastWords  string
	lastAnswer proto.Resolution
}

func newItemWorld(t *testing.T, tb rapid.TB, ownerOnly bool) *itemWorld {
	w := &itemWorld{TB: tb, orca: orcaisotest.NewBots(t), local: &listLocal{}, calls: make(chan *itemCall), over: make(chan struct{}),
		runs: true, clock: time.UnixMilli(1795756224333)}
	for _, method := range []string{itemMessageMethod, itemCommentMethod} {
		w.orca.Fake.Handle(method, func(p orcarttest.Params) any { return w.hold(method, p) })
	}
	w.orca.Set(func(o *orcaisotest.Bots) { o.OwnerOnly = ownerOnly })
	w.moveOn("")
	w.nodeRuns(true)
	return w
}

func (w *itemWorld) end() {
	close(w.over)
	w.nodeRuns(false)
	w.orca.Fake.Stop()
}

func (w *itemWorld) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "the item waits on %q; cards:", w.question)
	for _, c := range w.cards {
		fmt.Fprintf(&b, "\n  %s for %s, %q, words %q, given %v, sent %v, asks %q", c.id, c.question, c.over, c.words, c.given, c.sent, c.text)
	}
	fmt.Fprintf(&b, "\nmessages %+v\ncomments %+v", w.orca.Took(), w.orca.Commented())
	return b.String()
}

// ---- what is drawn ----

func (w *itemWorld) draw(what string, from ...string) string {
	return rapid.SampledFrom(from).Draw(w.rt, what)
}

func (w *itemWorld) drawTime() time.Duration {
	return rapid.SampledFrom([]time.Duration{time.Second, orcaAskRetry, time.Hour}).Draw(w.rt, "passes")
}

// drawMove is what the item does instead of waiting on its question: mostly it asks another.
func (w *itemWorld) drawMove() string {
	return w.draw("instead", "", "", "", "", "working", "done", "gone")
}

// drawAnswer is a pick, words of the owner's own, both, or nothing.
func (w *itemWorld) drawAnswer(question string) (words string, res proto.Resolution) {
	w.said++
	own := fmt.Sprintf("words %d", w.said)
	switch w.draw("says", "own words", "a pick", "a pick and words", "typed instead", "own words", "nothing") {
	case "own words":
		words = own
	case "a pick":
		words = "Front end"
	case "a pick and words":
		words = "Not now, " + own
	case "typed instead":
		return own, proto.Resolution{Text: own}
	case "nothing":
		return "", proto.Resolution{Answers: map[string]string{}}
	}
	return words, proto.Resolution{Answers: map[string]string{question: words}}
}

// drawOwner has the owner answer the last card or hand it back. With none up it is an older one, which takes nothing
// any more; or the bot, which got the answer or was told in Orca, asks something else. If it still waits, nothing on the
// phone must not last: not with an Orca that never says what became of the answer, and not with everything back.
func (w *itemWorld) drawOwner() {
	if len(w.cards) == 0 {
		w.Skip("no card yet")
	}
	c := w.cards[len(w.cards)-1]
	if c.over != itemUp {
		if rapid.IntRange(0, 3).Draw(w.rt, "a card that is gone") > 0 {
			switch {
			case c.silent && w.bridge != nil && w.runs:
				for range 3 {
					w.reads()
				}
			case c.over == itemTakenDown || c.over == itemAnswered && !w.arrived(c):
				w.converge()
			default:
				w.moveOn("")
			}
			return
		}
		c = rapid.SampledFrom(w.cards).Draw(w.rt, "which")
	}
	over, words, res := itemHandedBack, "", proto.Resolution{Dismiss: true}
	if rapid.IntRange(0, 5).Draw(w.rt, "hands back") < 5 {
		if words, res = w.drawAnswer(c.text); words != "" {
			over = itemAnswered
		}
	}
	w.owner(c, over, words, res)
}

// drawLastMoment prepares an answer only for the current card. Another may be up by the next withdrawal.
func (w *itemWorld) drawLastMoment() {
	w.last = nil
	if len(w.cards) == 0 || w.cards[len(w.cards)-1].over != itemUp || !rapid.Bool().Draw(w.rt, "answered as it is taken down") {
		return
	}
	c := w.cards[len(w.cards)-1]
	if words, res := w.drawAnswer(c.text); words != "" {
		w.last, w.lastWords, w.lastAnswer = c, words, res
	}
}

// drawFate is what becomes of c, one of card's tries. To some cards Orca says nothing at all.
func (w *itemWorld) drawFate(c *itemCall, card *itemCard) itemFate {
	if card.tries[c.method] == 0 {
		card.silent = rapid.IntRange(0, 2).Draw(w.rt, "Orca says nothing") == 0
	}
	if card.silent {
		return itemFate{w.draw("meanwhile", "nothing", "nothing", "nothing", "a read", "Orca restarts"), w.draw("fate", "lost", "taken, the reply lost")}
	}
	meanwhile := w.draw("meanwhile", "nothing", "nothing", "a read", "the item moves on", "the node stops", "Orca goes", "Orca restarts")
	switch {
	case strings.HasPrefix(meanwhile, "Orca"):
		return itemFate{meanwhile, w.draw("fate", "lost", "taken, the reply lost")}
	case c.method == itemCommentMethod:
		return itemFate{meanwhile, w.draw("fate", "answered", "lost", "taken, the reply lost", "unknown", "turned down")}
	}
	return itemFate{meanwhile, w.draw("fate", "answered", "lost", "taken, the reply lost", "unknown", "turned down", "conflict")}
}

// comeBack: what is away is so for one read, and seldom for more.
func (w *itemWorld) comeBack() {
	back := func(away bool, what string) bool { return away && rapid.IntRange(0, 3).Draw(w.rt, what+" is back") > 0 }
	if back(!w.runs, "Orca") {
		if rapid.Bool().Draw(w.rt, "updated") {
			w.orca.Set(func(o *orcaisotest.Bots) { o.OwnerOnly = true })
		}
		w.orcaRuns(true)
	}
	if back(w.bridge == nil, "the node") {
		w.nodeRuns(true)
	}
	if back(w.noHub, "the hub") {
		w.hubLink(true)
	}
}

// ---- the phone and the hub ----

func (w *itemWorld) card(id string) *itemCard {
	for _, c := range w.cards {
		if c.id == id {
			return c
		}
	}
	return nil
}

var errItemNoHub = &rpc.Error{Code: "node_gone", Message: "no hub connected"}

// ask is interaction.create as the node and the hub answer it: a new id is a new card; an id whose card is up is that
// card, asked for again after a restart; an answer given while no node waited goes to the next that asks; and an id whose
// card has ended is refused, which the node answers as handed back.
func (w *itemWorld) ask(ctx context.Context, params json.RawMessage) (any, error) {
	var p interactionParams
	if err := json.Unmarshal(params, &p); err != nil {
		return nil, err
	}
	w.mu.Lock()
	if w.noHub {
		w.mu.Unlock()
		return nil, errItemNoHub
	}
	c := w.card(p.Interaction.ID)
	switch {
	case c == nil:
		c = &itemCard{id: p.Interaction.ID, question: w.question, text: p.Interaction.Questions[0].Question, sent: map[string]string{}, tries: map[string]int{}}
		w.cards = append(w.cards, c)
	case c.over == itemAnswered && !c.given:
		c.given = true
		w.mu.Unlock()
		return c.answer, nil
	case c.over != itemUp:
		w.mu.Unlock()
		return proto.Resolution{Dismiss: true}, nil
	}
	waiting := make(chan itemReply, 1)
	c.waiting = waiting
	w.mu.Unlock()
	select {
	case r := <-waiting:
		return r.res, r.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ends ends card c; the caller holds w.mu.
func (w *itemWorld) ends(c *itemCard, over, words string, res proto.Resolution) {
	c.over, c.words, c.answer = over, words, res
	if c.waiting != nil {
		c.waiting <- itemReply{res: res}
		c.waiting, c.given = nil, true
	}
}

// takenDown is interaction.cancel: the bridge withdraws a card, which the owner may have answered a moment before.
func (w *itemWorld) takenDown(id string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	switch c := w.card(id); {
	case c == nil || c.over != itemUp:
	case w.last == c:
		w.ends(c, itemAnswered, w.lastWords, w.lastAnswer)
		w.last = nil
	default:
		w.ends(c, itemTakenDown, "", proto.Resolution{Dismiss: true})
	}
}

// owner ends card c as the owner does; one that has ended takes nothing any more.
func (w *itemWorld) owner(c *itemCard, over, words string, res proto.Resolution) {
	w.mu.Lock()
	if c.over == itemUp {
		w.ends(c, over, words, res)
	}
	w.mu.Unlock()
	w.settle()
}

func (w *itemWorld) answers(words string) {
	c := w.cards[len(w.cards)-1]
	w.owner(c, itemAnswered, words, proto.Resolution{Answers: map[string]string{c.text: words}})
}

// unwaited: nobody waits on the cards any more; a bridge still there is told err. The caller holds w.mu.
func (w *itemWorld) unwaited(err error) {
	for _, c := range w.cards {
		if c.waiting != nil {
			if err != nil {
				c.waiting <- itemReply{err: err}
			}
			c.waiting, c.left = nil, w.clock
		}
	}
}

// ---- what happens ----

func (w *itemWorld) now() time.Time {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.clock
}

// pass lets time pass. The hub ends a card nobody has waited on for itemGrace.
func (w *itemWorld) pass(d time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.clock = w.clock.Add(d)
	for _, c := range w.cards {
		if c.over == itemUp && c.waiting == nil && w.clock.Sub(c.left) >= itemGrace {
			w.ends(c, itemEnded, "", proto.Resolution{Dismiss: true})
		}
	}
}

// goesAway stops Orca or the node, or cuts the node off its hub.
func (w *itemWorld) goesAway(what string) {
	switch what {
	case "Orca":
		w.orcaRuns(false)
	case "the hub":
		w.hubLink(false)
	case "the node":
		w.nodeRuns(false)
	}
	w.settle()
}

func (w *itemWorld) orcaRuns(on bool) {
	switch {
	case on == w.runs:
	case on:
		w.starts++
		if err := w.orca.Fake.Restart(fmt.Sprintf("token-%d", w.starts)); err != nil {
			w.Fatal(err)
		}
	default:
		w.orca.Fake.Stop()
	}
	w.runs = on
}

// nodeRuns stops the node, or starts it with what the one before it kept and no memory of its own.
func (w *itemWorld) nodeRuns(on bool) {
	if on == (w.bridge != nil) {
		return
	}
	if !on {
		w.stop()
		w.bridge = nil
		w.mu.Lock()
		defer w.mu.Unlock()
		w.unwaited(nil)
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	hubEnd, bridgeEnd := net.Pipe()
	hub := rpc.New("h", hubEnd)
	hub.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method != "interaction.create" {
			return okResult{OK: true}, nil
		}
		return w.ask(ctx, params)
	}
	hub.OnEvent = func(event string, params json.RawMessage) {
		var p interactionCancelParams
		if event == "interaction.cancel" && json.Unmarshal(params, &p) == nil {
			w.takenDown(p.ID)
		}
	}
	b := NewBridge(&orcart.Client{MetaPath: w.orca.Fake.MetaPath}, bridgeEnd, w.local, func(string, ...any) {})
	b.now, b.tabsPoll, b.peer = w.now, time.Hour, rpc.New("o", bridgeEnd)
	var served sync.WaitGroup
	served.Go(func() { _ = hub.Serve(ctx, hubEnd) })
	served.Go(func() { _ = b.peer.Serve(ctx, bridgeEnd) })
	w.bridge, w.life = b, ctx
	w.stop = func() {
		cancel()
		_ = hubEnd.Close()
		_ = bridgeEnd.Close()
		served.Wait()
		b.bots.wg.Wait() // like Run, finish keeping answers before the next bridge starts
	}
}

func (w *itemWorld) hubLink(on bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.noHub = !on
	if !on {
		w.unwaited(errItemNoHub)
	}
}

// moveOn has the item wait on another question, or on none (instead: what it does; "gone": the bot was removed).
func (w *itemWorld) moveOn(instead string) {
	status, question := instead, ""
	if instead == "" {
		w.asked++
		status, question = "needs_you", fmt.Sprintf("e%d", w.asked)
	}
	w.mu.Lock()
	w.question = question
	w.mu.Unlock()
	w.orca.Set(func(o *orcaisotest.Bots) { o.Status, o.Question, o.Gone = status, question, status == "gone" })
}

func (w *itemWorld) chats(change string) {
	switch change {
	case "a reset":
		w.orca.Set(func(o *orcaisotest.Bots) { o.Home, o.Closed = orcaisotest.BotNewHome, true })
	case "no Home Chat", "a Home Chat again":
		w.orca.Set(func(o *orcaisotest.Bots) { o.NoHome = change == "no Home Chat" })
	case "closed ones not listed":
		w.local.forget()
	}
}

// reads has the bridge read once, as its poll does, and everything come to rest after it.
func (w *itemWorld) reads() {
	w.read()
	w.settle()
	w.checkCards()
}

func (w *itemWorld) read() {
	if w.bridge == nil {
		return
	}
	w.ran, w.saw = w.runs, w.question
	w.bridge.refresh(w.life)
	w.until("the bots to be read", func() bool {
		w.bridge.bots.mu.Lock()
		defer w.bridge.bots.mu.Unlock()
		return !w.bridge.bots.running
	})
}

// until waits for ok: at first in turns with the bridge's goroutines, then a little less eagerly. It asks in one place,
// so a failure in it looks the same each time, and rapid can shrink it.
func (w *itemWorld) until(what string, ok func() bool) {
	late, tick := time.Now().Add(20*time.Second), time.NewTicker(50*time.Microsecond)
	defer tick.Stop()
	for turn := 0; !ok(); turn++ {
		if turn < 200 {
			runtime.Gosched()
		} else if <-tick.C; time.Now().After(late) {
			w.Fatalf("timed out waiting for %s: %s", what, w)
		}
	}
}

// settle lets everything under way come to rest: cards going up and down, and answers on their way, each decided as it
// reaches Orca.
func (w *itemWorld) settle() {
	w.until("the bridge to come to rest", func() bool {
		select {
		case c := <-w.calls:
			w.decide(c)
			return false
		default:
			return w.resting()
		}
	})
}

// resting: the bridge does nothing until its next read or until the owner answers.
func (w *itemWorld) resting() bool {
	if w.bridge == nil {
		return true
	}
	st := &w.bridge.bots
	st.keeping.Lock()
	defer st.keeping.Unlock()
	st.mu.Lock()
	defer st.mu.Unlock()
	up := map[string]bool{}
	for key, a := range st.asks {
		switch {
		case a.cancel != nil:
			up[orcaItemCardID(key, a.attempt)] = true
		case !a.done && a.retryAt.IsZero():
			return false
		}
	}
	waiting := w.waiting()
	return !st.running && len(up) == len(waiting) && !slices.ContainsFunc(waiting, func(c *itemCard) bool { return !up[c.id] })
}

// waiting are the cards a bridge waits on.
func (w *itemWorld) waiting() []*itemCard {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []*itemCard
	for _, c := range w.cards {
		if c.waiting != nil {
			out = append(out, c)
		}
	}
	return out
}

// ---- Orca ----

func (w *itemWorld) hold(method string, p orcarttest.Params) any {
	c := &itemCall{method: method, params: p, reply: make(chan any, 1)}
	if method == itemCommentMethod {
		c.id, _ = p["requestId"].(string)
		c.text, _ = p["text"].(string)
	} else {
		envelope, _ := p["envelope"].(orcarttest.Params)
		c.id, _ = envelope["clientOperationId"].(string)
		body, _ := p["body"].(orcarttest.Params)
		blocks, _ := body["blocks"].([]any)
		first, _ := blocks[0].(orcarttest.Params)
		c.text, _ = first["text"].(string)
	}
	select {
	case w.calls <- c:
		return <-c.reply
	case <-w.over:
		return orcarttest.Drop{}
	}
}

// decide says what becomes of c, and what happens while Orca has it.
func (w *itemWorld) decide(c *itemCall) {
	card := w.checkTry(c)
	f := itemFate{"nothing", "answered"}
	switch {
	case w.rt != nil:
		f = w.drawFate(c, card)
	case len(w.fates) > 0:
		f, w.fates = w.fates[0], w.fates[1:]
	}
	switch f.meanwhile {
	case "a read":
		w.pass(time.Minute)
		w.read()
	case "the item moves on":
		w.moveOn(w.drawMove())
		w.read()
	case "the node stops":
		w.nodeRuns(false)
	case "Orca goes":
		w.orcaRuns(false)
	case "Orca restarts":
		w.orcaRuns(false)
		w.orcaRuns(true)
	}
	take := w.orca.Send
	if c.method == itemCommentMethod {
		take = w.orca.Comment
	}
	refuse := func(code string) any {
		if c.method == itemCommentMethod {
			return orcarttest.Fail{Code: code}
		}
		w.orca.Set(func(o *orcaisotest.Bots) { o.SendCodes = []string{code} })
		defer w.orca.Set(func(o *orcaisotest.Bots) { o.SendCodes = nil })
		return take(c.params) // what it took before it still replays
	}
	var reply any
	switch f.fate {
	case "answered":
		reply = take(c.params)
	case "taken, the reply lost":
		take(c.params)
		reply = orcarttest.Drop{}
	case "lost":
		reply = orcarttest.Drop{}
	case "turned down":
		reply = refuse("agent_session_conflict")
	case "unknown":
		reply = refuse("agent_session_operation_unknown")
	case "conflict":
		reply = refuse("agent_session_operation_conflict")
	default:
		w.Fatalf("no such fate: %q", f.fate)
	}
	if w.bridge != nil { // else the next node does not know of this try
		card.tries[c.method]++
		_, lost := reply.(orcarttest.Drop)
		card.known = card.known || !lost && w.arrived(card)
	}
	c.reply <- reply
}

// ---- what must hold ----

// Two questions can get the same pick. The older answer can reach Orca after the owner has given both.
func TestOrcaItemAnswersWithTheSameWords(t *testing.T) {
	w := &itemWorld{TB: t}
	for _, id := range []string{"orcaitem_1", "orcaitem_2"} {
		w.cards = append(w.cards, &itemCard{id: id, over: itemAnswered, given: true, words: "Front end", sent: map[string]string{}})
	}
	for _, card := range w.cards {
		call := &itemCall{method: itemMessageMethod, id: orcart.OperationID(time.UnixMilli(0), card.id), text: "Which first? → Front end"}
		if got := w.checkTry(call); got != card {
			t.Fatalf("message for %s attributed to %s", card.id, got.id)
		}
	}
}

// checkTry is invariant 3, and 5's bound: c carries an answer the owner gave, under the one id that answer has.
func (w *itemWorld) checkTry(c *itemCall) *itemCard {
	w.mu.Lock()
	defer w.mu.Unlock()
	var card *itemCard
	for _, had := range w.cards {
		if had.over != itemAnswered || !had.given {
			continue
		}
		id := had.id // a comment uses the card id directly
		if c.method == itemMessageMethod {
			id = orcart.OperationID(time.UnixMilli(0), had.id)
		}
		if c.id == id {
			card, had.sent[c.method] = had, c.id
			break
		}
	}
	most := map[string]int{itemMessageMethod: 3, itemCommentMethod: 1}[c.method]
	switch {
	case card == nil:
		w.Fatalf("%s sent %q under %s: no answer waits to be sent like that, or it has another id already", c.method, c.text, c.id)
	case !strings.HasSuffix(c.text, card.words):
		w.Fatalf("%s %s sent %q for the answer %q", c.method, c.id, c.text, card.words)
	case card.tries[c.method] >= most:
		w.Fatalf("%s sent %q more than %d times", c.method, c.text, most)
	}
	return card
}

// checkOnce is invariant 1.
func (w *itemWorld) checkOnce() {
	answers, arrived := map[string]int{}, map[string]int{}
	for _, c := range w.cards {
		if c.over == itemAnswered {
			answers[c.words]++
		}
	}
	for _, m := range w.orca.Took() {
		_, words, _ := strings.Cut(m.Text, " → ")
		arrived[words]++
	}
	for _, c := range w.orca.Commented() {
		arrived[c.Text]++
	}
	for words, n := range arrived {
		if n > answers[words] {
			w.Fatalf("%q arrived %d times for %d answers: %s", words, n, answers[words], w)
		}
	}
}

// checkCards is invariant 4 after a read, the cards being those of what it saw, and 2: one that is back after an answer
// that did not arrive says so.
func (w *itemWorld) checkCards() {
	waiting := w.waiting()
	if len(waiting) > 1 || !w.ran && len(waiting) > 0 {
		w.Fatalf("%d cards wait (Orca ran: %v): %s", len(waiting), w.ran, w)
	}
	for _, c := range waiting {
		if c.question != w.saw {
			w.Fatalf("a card waits for %s, and the item for %q: %s", c.question, w.saw, w)
		}
	}
	for i, c := range w.cards {
		for _, had := range slices.Backward(w.cards[:i]) {
			if had.question == c.question && had.over == itemAnswered {
				if !strings.Contains(c.text, itemSaysWhy) && !w.arrived(had) {
					w.Fatalf("%s does not say that the answer %q did not arrive: %s", c.id, had.words, w)
				}
				break
			}
		}
	}
}

// row is what the bot's row asks, read by a node that remembers nothing itself: how many items wait, and the question.
func (w *itemWorld) row() (needs int, asks string) {
	got, err := new(BotRoster).Read(context.Background(), &orcart.Client{MetaPath: w.orca.Fake.MetaPath}, nil, w.local.BotQuestions())
	if err != nil {
		w.Fatal(err)
	}
	for _, b := range got.Bots { // none while Orca is stopped, or once the bot was removed
		needs, asks = needs+b.NeedsYou, asks+b.Ask
	}
	return needs, asks
}

// checkRow is invariant 6.
func (w *itemWorld) checkRow() {
	want := 0
	if w.runs && w.question != "" && !slices.ContainsFunc(w.cards, func(c *itemCard) bool { return c.question == w.question && c.known }) {
		want = 1
	}
	if needs, asks := w.row(); needs != want || (asks != "") != (want > 0) {
		w.Fatalf("%d items wait on the bot's row, which asks %q, want %d: %s", needs, asks, want, w)
	}
}

// arrived: Orca has the answer to card c.
func (w *itemWorld) arrived(c *itemCard) bool {
	return slices.ContainsFunc(w.orca.Took(), func(m orcaisotest.BotMessage) bool { return m.OperationID == c.sent[itemMessageMethod] }) ||
		slices.ContainsFunc(w.orca.Commented(), func(m orcaisotest.BotComment) bool { return m.RequestID == c.sent[itemCommentMethod] })
}

// converge brings everything back, lets the bridge read on, and checks invariants 2, 4 and 5.
func (w *itemWorld) converge() {
	defer func(rt *rapid.T) { w.rt = rt }(w.rt)
	w.rt, w.fates, w.last = nil, nil, nil // Orca takes what reaches it, and nothing else happens
	w.orcaRuns(true)
	w.hubLink(true)
	w.nodeRuns(true)
	w.chats("a Home Chat again")
	reads := func(n int) {
		for range n {
			w.pass(time.Minute)
			w.reads()
			w.checkOnce()
			w.checkRow()
		}
	}
	done := func() [3]int {
		return [3]int{w.orca.Fake.Count(itemMessageMethod), w.orca.Fake.Count(itemCommentMethod), len(w.cards)}
	}
	reads(6)
	before := done()
	reads(2)
	if after := done(); after != before {
		w.Fatalf("messages, comments and cards still grow, %v to %v: %s", before, after, w)
	}
	if last := len(w.cards) - 1; w.question != "" && (last < 0 || w.cards[last].question != w.question || w.cards[last].over == itemTakenDown) {
		w.Fatalf("the question %s waits without a card: %s", w.question, w)
	}
	for i, c := range w.cards {
		back := slices.ContainsFunc(w.cards[i+1:], func(later *itemCard) bool { return later.question == c.question })
		if c.over == itemAnswered && c.question == w.question && !back && !w.arrived(c) { // checkCards has read the card back
			w.Fatalf("the answer %q to %s did not arrive and nothing says so: %s", c.words, c.id, w)
		}
	}
}

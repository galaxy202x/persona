package channelpace_test

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
	"pgregory.net/rapid"
)

// asking is one asking of a question in the model of TestRapidPresses.
type asking struct {
	ix      proto.Interaction
	token   string
	state   string // up, away, moved (away, and its terminal went on: nothing says so) or ended
	booked  bool   // the chat still has it
	step    int
	at      time.Time // its step was asked
	since   time.Time // it is away
	answers map[string]string
	message int  // the one with its buttons now
	given   bool // an answer of the channel was taken
	typed   bool // and it was typed
}

// shown is a message with buttons: whose, for which step, and whether it says how that ended.
type shown struct {
	of   *asking
	step int
	over bool
}

func (a *asking) String() string {
	return fmt.Sprintf("%s %s of %s (%s, step %d, in the book %v)", a.ix.Kind, a.ix.ID, a.ix.CreatedAt.Format(time.TimeOnly), a.state, a.step, a.booked)
}

func (a *asking) buttons() (ids []string) {
	switch a.ix.Kind {
	case proto.IxPermission:
		return []string{"allow", "deny", "always"}
	case proto.IxScreen:
		return []string{"o0", "o1"}
	}
	for _, id := range []string{"o0", "o1", "dismiss"} {
		if a.step > 0 {
			id = fmt.Sprintf("q%d_%s", a.step, id)
		}
		ids = append(ids, id)
	}
	return ids
}

// press is what a press of button does to a now, by what the owner can see: nothing is changed.
func (a *asking) press(button string, confirmed bool) string {
	switch {
	case a.state == "away" && a.booked:
		return "refused"
	case a.state != "up" || !slices.Contains(a.buttons(), button):
		return "over"
	case button == "always" && !confirmed:
		return "confirm"
	}
	return "answered"
}

// reads: text is one of the ways to answer a in words.
func (a *asking) reads(text string) bool {
	if a.ix.Kind == proto.IxPermission {
		return text == "allow"
	}
	return text == "1" || text == "2"
}

// However presses, typed answers, endings elsewhere, terminals that cannot be read for a while and restarts follow each other
// or fall into one another, an asking of a question takes one answer at most, the one its owner gave last and whole; an old
// button, one of another card and one that wants confirming give none; and a message whose question is over, or whose step is,
// says so once and for good.
func TestRapidPresses(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type virtualTB struct{ *testing.T } // rapid must not read T.Deadline inside the bubble
		rapid.Check(virtualTB{t}, func(rt *rapid.T) { rapidPresses(t, rt) })
	})
}

func rapidPresses(t *testing.T, rt *rapid.T) {
	ctx := t.Context()
	chat := newPressChat()
	var book, all []*asking // the latest one last
	var messages []*shown
	type event struct {
		ix  proto.Interaction
		how string
	}
	var events []event // endings the chat has not been told
	var taken []string // the answers the hub should have
	yes, no := true, false

	drop := func(a *asking) { // the chat is done with a: its message says how it ended
		if a.booked {
			a.booked, messages[a.message].over = false, true
			book = slices.DeleteFunc(book, func(x *asking) bool { return x == a })
		}
	}
	drawn := func(a *asking) { // a message with the buttons of a's step was sent
		messages = append(messages, &shown{of: a, step: a.step})
		a.message = len(messages) - 1
	}
	advance := func(a *asking, answer string) {
		a.answers[a.ix.Questions[a.step].Question] = answer
		messages[a.message].over = true
		a.step, a.at = a.step+1, chat.now
		drawn(a)
	}
	accept := func(a *asking, r proto.Resolution) {
		raw, _ := json.Marshal(r)
		taken = append(taken, a.ix.ID+a.ix.CreatedAt.String()+string(raw))
		a.state, a.given = "ended", true
		if chat.quiet {
			events = append(events, event{a.ix, "Done here"})
		} else {
			drop(a)
		}
	}
	last := func(a *asking) bool { return a.step == len(a.ix.Questions)-1 }
	give := func(a *asking, button string) { // the press counts
		answer, dismiss := map[string]string{"o0": "Red", "o1": "Blue"}[button[strings.LastIndexByte(button, '_')+1:]], strings.HasSuffix(button, "dismiss")
		switch {
		case button == "allow":
			accept(a, proto.Resolution{Allow: &yes})
		case button == "deny":
			accept(a, proto.Resolution{Allow: &no})
		case button == "always":
			accept(a, proto.Resolution{Allow: &yes, Always: true})
		case a.ix.Kind == proto.IxScreen:
			accept(a, proto.Resolution{Option: map[string]string{"o0": "k1", "o1": "k2"}[button]})
		case dismiss:
			accept(a, proto.Resolution{Dismiss: true})
		case !last(a):
			advance(a, answer)
		default:
			a.answers[a.ix.Questions[a.step].Question] = answer
			accept(a, proto.Resolution{Answers: a.answers})
		}
	}
	tell := func(e event) { channelpace.InteractionEnded(ctx, chat, e.ix, e.how, false) }
	told := func(ix proto.Interaction) {
		for _, a := range slices.Clone(book) {
			if a.ix.ID == ix.ID && a.ix.CreatedAt.Equal(ix.CreatedAt) {
				drop(a)
			}
		}
	}
	gone := func(ix proto.Interaction) { // the hub has it no more
		chat.mu.Lock()
		chat.up = slices.DeleteFunc(chat.up, func(x proto.Interaction) bool {
			return x.ID == ix.ID && x.CreatedAt.Equal(ix.CreatedAt)
		})
		chat.mu.Unlock()
	}
	// endDuring ends a elsewhere while an answer to it is being read, and returns the rest of it, for after the answer.
	endDuring := func(a *asking, quiet bool) {
		gone(a.ix)
		if e := (event{a.ix, "On the phone"}); quiet {
			events = append(events, e)
		} else {
			tell(e)
		}
	}

	var press func(nested bool)
	var typed func(nested bool)
	press = func(nested bool) {
		if len(messages) == 0 {
			return
		}
		m := messages[rapid.IntRange(0, len(messages)-1).Draw(rt, "message")]
		if rapid.Bool().Draw(rt, "the latest message") {
			m = messages[len(messages)-1]
		}
		a := m.of
		ids := []string{"allow", "always", "dismiss", "o0", "q1_o0", "q1_o1", "q2_o1", "nothing"}
		if rapid.IntRange(0, 3).Draw(rt, "a button of another") > 0 {
			ids = (&asking{ix: a.ix, step: m.step}).buttons()
		}
		button, confirmed := rapid.SampledFrom(ids).Draw(rt, "button"), rapid.Bool().Draw(rt, "confirmed")
		in := assistantwire.ChannelPress{Channel: buttonChat, MessageID: "m", Token: a.token, Button: button, Confirmed: confirmed, Action: "act"}
		first := a.press(button, confirmed)
		if rapid.IntRange(0, 9).Draw(rt, "the token of another chat") == 0 {
			in.Token, first = channel.AskToken("otherchat", a.ix.ID, a.ix.CreatedAt), "over"
		}
		during := ""
		if !nested {
			during = rapid.SampledFrom([]string{"", "", "", "press", "typed", "end", "end unsaid"}).Draw(rt, "meanwhile")
		}
		ran, tries := false, chat.tries
		if during != "" {
			chat.between = func() {
				ran = true
				switch during {
				case "press":
					press(true)
				case "typed":
					typed(true)
				default:
					if a.state == "up" {
						endDuring(a, during == "end unsaid")
					}
				}
				synctest.Wait()
			}
		}
		got := string(channelpace.Press(ctx, chat, in).Status)
		chat.between = nil
		synctest.Wait()
		if ran && strings.HasPrefix(during, "end") && a.state == "up" {
			if a.state = "ended"; during == "end" {
				drop(a)
			}
		}
		want := first
		if first == "answered" {
			dismiss := strings.HasSuffix(button, "dismiss")
			switch want = a.press(button, confirmed); {
			case want == "answered":
			case dismiss && a.state == "up": // the step went on meanwhile, and this is for the whole question
				want = "answered"
			case ran && a.state == "ended" && a.booked && a.ix.Kind == proto.IxQuestion && !last(a) && !dismiss && slices.Contains(a.buttons(), button):
				want = "answered" // the chat has not been told of the end: a step between counts, and the end follows
			}
			if want == "answered" {
				give(a, button)
			}
		}
		if got != want {
			rt.Fatalf("press of %s (confirmed %v, meanwhile %q) on %v at step %d: %s, want %s", button, confirmed, during, a, m.step, got, want)
		}
		if !ran && want != "answered" && chat.tries != tries {
			rt.Fatalf("press of %s on %v is %s and sent an answer in", button, a, want)
		}
	}
	typed = func(nested bool) {
		chat.now = chat.now.Add(11 * time.Minute) // what ended before is no longer what a reply can be late for
		text := rapid.SampledFrom([]string{"1", "2", "allow", "green"}).Draw(rt, "text")
		var lost []*asking // the chat finds that these ended
		for _, a := range book {
			if a.state == "ended" || (a.state == "away" || a.state == "moved") && chat.now.Sub(a.since) >= 24*time.Hour {
				lost = append(lost, a)
			}
		}
		during := ""
		if !nested && len(book) > 0 {
			during = rapid.SampledFrom([]string{"", "", "press", "end", "end unsaid"}).Draw(rt, "meanwhile")
		}
		ran := false
		var ending *asking
		if during != "" {
			chat.looked = func() {
				if ran = true; during == "press" {
					press(true)
				} else if a := book[len(book)-1]; a.state == "up" {
					ending = a
					endDuring(a, during == "end unsaid")
				}
				synctest.Wait()
			}
		}
		_, err := channelpace.AnswerAsk(ctx, chat, channelpace.NewBinding(buttonChat, "", 0, 0, 0), channel.Message{Text: text}, text, "act", func(string) {}, nil)
		chat.looked = nil
		synctest.Wait()
		if err != nil {
			rt.Fatalf("typed %q: %v", text, err)
		}
		if ending != nil && during == "end" {
			ending.state = "ended"
			lost = append(lost, ending)
		}
		if !ran && len(book) == 0 {
			return
		}
		var late []*asking
		for _, a := range lost {
			if a.state == "ended" && a.reads(text) {
				late = append(late, a)
			}
			drop(a)
		}
		var to *asking
		for _, a := range slices.Backward(book) {
			away := a.state == "away" || a.state == "moved"
			if a.reads(text) || a.ix.Kind == proto.IxQuestion {
				to = a
				break
			}
			if !away {
				break // the owner saw this one last, and it takes its buttons only
			}
		}
		if to != nil && !slices.ContainsFunc(late, func(l *asking) bool { return l.at.After(to.at) }) {
			answer := map[string]string{"1": "Red", "2": "Blue", "allow": "allow", "green": "green"}[text]
			switch {
			case to.state == "moved":
				drop(to)
			case to.ix.Kind != proto.IxQuestion:
			case !last(to):
				advance(to, answer)
			case to.state == "ended" || to == ending:
				drop(to) // too late: it did not count
			default:
				to.answers[to.ix.Questions[to.step].Question] = answer
				accept(to, proto.Resolution{Answers: to.answers})
				to.typed = true
				drop(to)
			}
		}
		if ending != nil {
			ending.state = "ended"
		}
	}
	ask := func() {
		n := rapid.IntRange(0, 5).Draw(rt, "number") // asked again under it, a question is of the same kind
		id := fmt.Sprintf("ix_%d", n)
		if slices.ContainsFunc(all, func(a *asking) bool { return a.ix.ID == id && (a.state == "up" || a.state == "away") }) {
			return
		}
		ix := permission(id)
		switch n {
		case 1, 2:
			ix = proto.Interaction{ID: id, Kind: proto.IxScreen, Dialog: &screen.Dialog{Question: "Go on?", Options: []screen.Option{{Key: "k1", Label: "Yes"}, {Key: "k2", Label: "No"}}}}
		case 3:
			ix = choices(id, "A?")
		case 4, 5:
			ix = choices(id, "A?", "B?", "C?")
		}
		ix.CreatedAt = chat.now
		for _, a := range slices.Clone(book) { // asked anew: what is left of it is past
			if a.ix.ID == id && a.state == "moved" {
				drop(a)
			}
		}
		chat.up = append(chat.up, ix)
		channelpace.InteractionFanout(ctx, chat, ix)
		a := &asking{ix: ix, state: "up", booked: true, at: chat.now, answers: map[string]string{}}
		book, all = append(book, a), append(all, a)
		drawn(a)
	}
	pick := func(state string) *asking {
		of := slices.DeleteFunc(slices.Clone(all), func(a *asking) bool { return a.state != state || !a.booked })
		if len(of) == 0 {
			return nil
		}
		return of[rapid.IntRange(0, len(of)-1).Draw(rt, "of those "+state)]
	}
	steps := map[string]func(){
		"ask": ask, "press": func() { press(false) }, "typed": func() { typed(false) },
		"end": func() {
			if a := pick("up"); a != nil {
				quiet := rapid.Bool().Draw(rt, "said later")
				endDuring(a, quiet)
				if a.state = "ended"; !quiet {
					drop(a)
				}
			}
		},
		"say": func() {
			if len(events) > 0 {
				e := events[0]
				events = events[1:]
				tell(e)
				told(e.ix)
			}
		},
		"away": func() {
			// Not while the chat still has an asking before it under its number: that one passes for away too until its end is told.
			if a := pick("up"); a != nil && a.ix.Kind == proto.IxScreen && !slices.ContainsFunc(book, func(x *asking) bool { return x != a && x.ix.ID == a.ix.ID }) {
				gone(a.ix)
				if a.state, a.since = "away", chat.now; chat.away == nil {
					chat.away = map[string]bool{}
				}
				chat.away[a.ix.ID] = true
				channelpace.InteractionAway(ctx, chat, a.ix)
			}
		},
		"back": func() {
			if a := pick("away"); a != nil {
				again := &asking{ix: a.ix, state: "up", booked: true, at: chat.now, answers: map[string]string{}}
				again.ix.CreatedAt = chat.now
				chat.up = append(chat.up, again.ix)
				delete(chat.away, a.ix.ID)
				channelpace.InteractionBack(ctx, chat, again.ix)
				a.state = "ended"
				drop(a)
				book, all = append(book, again), append(all, again)
				drawn(again)
			}
		},
		"move on": func() {
			if a := pick("away"); a != nil {
				delete(chat.away, a.ix.ID)
				a.state = "moved"
			}
		},
		"a day": func() { chat.now = chat.now.Add(24 * time.Hour) },
		"restart": func() {
			raw, _ := json.Marshal(chat.asks)
			chat.asks, chat.Ledger = nil, channelpace.Ledger{}
			if err := json.Unmarshal(raw, &chat.asks); err != nil {
				rt.Fatal(err)
			}
		},
	}
	check := func(after string) {
		synctest.Wait()
		var got []string
		for i, r := range chat.given {
			raw, _ := json.Marshal(r)
			got = append(got, chat.givenTo[i].ID+chat.givenTo[i].CreatedAt.String()+string(raw))
		}
		if !slices.Equal(got, taken) {
			rt.Fatalf("after %s the hub took %q, want %q", after, got, taken)
		}
		if len(chat.cards) != len(messages) || len(chat.texts)+len(chat.told) != 0 {
			rt.Fatalf("after %s: %d messages with buttons and %d without, want %d", after, len(chat.cards), len(chat.texts)+len(chat.told), len(messages))
		}
		for i, m := range messages {
			card := chat.cards[i]
			if m.of.token == "" {
				if m.of.token = card.ask.Token; slices.ContainsFunc(all, func(a *asking) bool { return a != m.of && a.token == card.ask.Token }) {
					rt.Fatalf("two askings have the token of %v", m.of)
				}
			}
			var ids []string
			for _, b := range card.ask.Actions {
				ids = append(ids, b.ID)
			}
			if want := (&asking{ix: m.of.ix, step: m.step}).buttons(); card.ask.Token != m.of.token || !slices.Equal(ids, want) {
				rt.Fatalf("message %d has buttons %q, want %q", i+1, ids, want)
			}
			var says []string
			for _, e := range chat.edits {
				if text, ok := strings.CutPrefix(e, fmt.Sprintf("m%d: ", i+1)); ok {
					says = append(says, text)
				}
			}
			if len(says) != map[bool]int{true: 1}[m.over] {
				rt.Fatalf("after %s message %d of %v says %q, over %v", after, i+1, m.of, says, m.over)
			}
			if len(says) > 0 && (strings.HasPrefix(says[0], "Answered.") && !m.of.typed || strings.HasPrefix(says[0], "Done here") && !m.of.given) {
				rt.Fatalf("message %d of %v says %q, and no such answer was taken", i+1, m.of, says[0])
			}
		}
		if len(chat.asks) != len(book) {
			rt.Fatalf("after %s the chat has %d asks, want %d", after, len(chat.asks), len(book))
		}
	}
	names := []string{"ask", "ask", "ask", "press", "press", "press", "press", "press", "press", "typed", "typed", "end", "say", "away", "away", "back", "move on", "a day", "restart"}
	for range rapid.IntRange(15, 50).Draw(rt, "steps") {
		chat.now = chat.now.Add(time.Second)
		chat.quiet = rapid.Bool().Draw(rt, "endings are said later")
		name := rapid.SampledFrom(names).Draw(rt, "step")
		steps[name]()
		check(name)
	}
	chat.quiet = false
	for len(events) > 0 {
		steps["say"]()
	}
	for _, a := range slices.Clone(book) {
		if a.state == "up" {
			endDuring(a, false)
			a.state = "ended"
			drop(a)
		}
	}
	check("the end")
	for _, m := range messages {
		if m.of.state == "away" {
			continue
		}
		for _, button := range (&asking{ix: m.of.ix, step: m.step}).buttons() {
			if got := channelpace.Press(ctx, chat, assistantwire.ChannelPress{Channel: buttonChat, MessageID: "m", Token: m.of.token, Button: button, Confirmed: true, Action: "act"}).Status; got != "over" {
				rt.Fatalf("%s of %v once it is over: %s", button, m.of, got)
			}
		}
	}
	check("presses once all is over")
}

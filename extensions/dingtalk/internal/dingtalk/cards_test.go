package dingtalk

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/dingtalk/internal/dingtalk/api"
	"github.com/nwverse/persona-extensions/extensions/dingtalk/internal/dingtalk/api/apitest"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

const cardToken = "abcdefghij-lmnopqrst_vwx" // as long as the hub's, with the characters it may have

func question() wire.ChannelSendParams {
	return wire.ChannelSendParams{Contribution: ID, Ref: "ask:1", Text: "Run it?\n\n`make all`", Kind: wire.ChannelSendKindAsk, Ask: &wire.ChannelAsk{Token: cardToken,
		Actions: []wire.MessagingAction{{ID: "allow", Title: "Allow"}, {ID: "deny", Title: "Deny", Destructive: true}, {ID: "always", Title: "Always allow", Confirm: "Sure?"}}}}
}

// ask is channel.send of p through the program, as the hub calls it.
func (r *rig) ask(p wire.ChannelSendParams) (wire.ChannelSendResult, error) {
	r.t.Helper()
	raw, _ := json.Marshal(p)
	got, err := (&program{bot: r.bot}).channel(context.Background(), "send", raw)
	res, _ := got.(wire.ChannelSendResult)
	return res, err
}

// asked is the card of a question that went out.
func (r *rig) asked() string {
	r.t.Helper()
	res, err := r.ask(question())
	if err != nil || res.MessageID == "" {
		r.t.Fatalf("asked %+v, %v", res, err)
	}
	return res.MessageID
}

func (r *rig) edit(id, text string) {
	r.t.Helper()
	raw, _ := json.Marshal(wire.ChannelEditParams{Contribution: ID, MessageID: id, Text: text})
	if _, err := (&program{bot: r.bot}).channel(context.Background(), "edit", raw); err != nil {
		r.t.Fatal(err)
	}
}

// answers has the hub answer every press with status and text.
func (h *memHub) answers(status wire.ChannelPressStatus, text string, err error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.answer = func(wire.ChannelPressParams) (wire.ChannelPressResult, error) {
		return wire.ChannelPressResult{Status: status, Text: text}, err
	}
}

func texts(buttons []apitest.CardButton) (out []string) {
	for _, b := range buttons {
		out = append(out, b.Text)
	}
	return out
}

func codeOf(err error) string {
	var e *ext.Error
	if errors.As(err, &e) {
		return e.Code
	}
	return ""
}

func confirming(title string) string { return t("", "button.confirm", "title", title) }

func quickRetries(t *testing.T) {
	sendRetryWait = time.Millisecond
	t.Cleanup(func() { sendRetryWait = time.Second })
}

func TestQuestionIsACard(t *testing.T) {
	r := newButtonRig(t)
	id := r.asked()
	c := r.f.Card(id)
	want := []apitest.CardButton{{Text: "Allow", Color: "blue", ID: "allow", Request: true}, {Text: "Deny", Color: "blue", ID: "deny", Request: true},
		{Text: "Always allow", Color: "blue", ID: "always", Request: true}}
	if c.StaffID != ownerID || c.Forward || c.Text() != question().Text || c.Params["flowStatus"] != "3" || !slices.Equal(c.Buttons(), want) {
		t.Fatalf("the card is %+v with %+v", c, c.Buttons())
	}
	if len(r.f.Sent()) != 0 {
		t.Errorf("also sent %+v", r.f.Sent())
	}
	r.edit(id, "Allowed on the phone\n\nRun it?")
	if c := r.f.Card(id); c.Text() != "Allowed on the phone\n\nRun it?" || len(c.Buttons()) != 0 || c.Title() != "" {
		t.Errorf("taken down as %+v with %+v", c, c.Buttons())
	}
	// the same question asked once more is another card: DingTalk ignores what a used id is created with
	p := question()
	p.Ref = "ask:2"
	if res, err := r.ask(p); err != nil || res.MessageID == id || res.MessageID == "" {
		t.Errorf("asked once more: %+v, %v", res, err)
	}
	if _, err := (&program{bot: r.bot}).channel(t.Context(), "edit", []byte(`{"message_id":"nope","text":"x"}`)); err == nil {
		t.Error("a message that is not a card was edited")
	}
}

// A card DingTalk surely did not show is no_buttons, so the hub asks in text. One that may be there is not sent again, by
// the robot or for the hub's retry.
func TestCardsThatAreNotTaken(t *testing.T) {
	quickRetries(t)
	busy, forbidden, lost := apitest.CardAnswer{Status: 429, Code: "Throttling"}, apitest.CardAnswer{Status: 403, Code: "Forbidden.AccessDenied.AccessTokenPermissionDenied"}, apitest.CardAnswer{Lose: true}
	for name, c := range map[string]struct {
		creates, draws []apitest.CardAnswer
		change         func(*wire.ChannelSendParams)
		noButtons, ok  bool
		created        int // requests to create
	}{
		"busy at first":            {creates: []apitest.CardAnswer{busy, busy}, ok: true, created: 3},
		"busy":                     {creates: []apitest.CardAnswer{busy, busy, busy}, noButtons: true, created: 3},
		"without the permission":   {creates: []apitest.CardAnswer{forbidden}, noButtons: true, created: 1},
		"not delivered":            {creates: []apitest.CardAnswer{{Not: true}}, noButtons: true, created: 1},
		"created, no answer":       {creates: []apitest.CardAnswer{lost}, created: 1},
		"created, a gateway error": {creates: []apitest.CardAnswer{{Status: 502}}, created: 1},
		"created, says nothing":    {creates: []apitest.CardAnswer{{Vague: true}}, created: 1},
		"drawn at the second try":  {draws: []apitest.CardAnswer{lost}, ok: true, created: 1},
		"drawing refused":          {draws: []apitest.CardAnswer{forbidden}, noButtons: true, created: 1},
		"drawing not done":         {draws: []apitest.CardAnswer{{Not: true}}, noButtons: true, created: 1},
		"drawing never answered":   {draws: []apitest.CardAnswer{lost, lost, lost}, created: 1},
		"drawing lost, refused":    {draws: []apitest.CardAnswer{lost, forbidden}, created: 1},
		"a question over 1 KB":     {change: func(p *wire.ChannelSendParams) { p.Text = strings.Repeat("长", 342) }, noButtons: true}, // i18n-ignore: three bytes each
		"buttons over 1 KB":        {change: func(p *wire.ChannelSendParams) { p.Ask.Actions[0].Title = strings.Repeat("x", 1000) }, noButtons: true},
	} {
		t.Run(name, func(t *testing.T) {
			r := newButtonRig(t)
			r.f.AnswerCreates(c.creates...)
			r.f.AnswerDraws(c.draws...)
			p := question()
			if c.change != nil {
				c.change(&p)
			}
			prog := &program{bot: r.bot}
			raw, _ := json.Marshal(p)
			_, err := prog.channel(t.Context(), "send", raw)
			if (err == nil) != c.ok || (codeOf(err) == wire.ChannelErrorCodeNoButtons) != c.noButtons {
				t.Fatalf("answered %v", err)
			}
			if !c.noButtons {
				if _, again := prog.channel(t.Context(), "send", raw); (again == nil) != c.ok {
					t.Errorf("the same ref again: %v", again)
				}
			}
			if n, _ := r.f.CardRequests(); n != c.created {
				t.Errorf("asked for %d cards, want %d", n, c.created)
			}
			if c.noButtons { // the hub's question in text
				if err := r.send(prog, "ask:1:text", "Run it? Reply 1 or 2."); err != nil || len(r.f.Sent()) != 1 {
					t.Errorf("in text: %v, %+v", err, r.f.Sent())
				}
				_, draws := r.f.CardRequests()
				if ids := r.f.Cards(); len(ids) == 0 && draws != 0 {
					t.Errorf("drew a card that is not there %d times", draws)
				} else if len(ids) == 1 && r.f.Card(ids[0]).Params["flowStatus"] != "5" {
					t.Errorf("an empty card was left as %+v", r.f.Card(ids[0]).Params)
				}
			}
		})
	}
}

// DingTalk is answered before the hub is asked: it waits two seconds, and the hub may take longer.
func TestPressIsAnsweredFirst(t *testing.T) {
	r := newButtonRig(t)
	id := r.asked()
	release := make(chan struct{})
	r.hub.answer = func(wire.ChannelPressParams) (wire.ChannelPressResult, error) {
		<-release
		return wire.ChannelPressResult{Status: wire.ChannelPressStatusAnswered, Text: "Allowed"}, nil
	}
	r.f.PressCard(t, "p1", id, ownerID, "allow")
	apitest.Eventually(t, "the answer to DingTalk", func() bool { return r.f.AckOf("p1") != nil })
	apitest.Eventually(t, "the press at the hub", func() bool { return len(r.hub.presses()) == 1 })
	if a := r.f.AckOf("p1"); a["code"] != float64(200) || a["data"] != `{"response":null}` {
		t.Errorf("answered %v", a)
	}
	if got, want := r.hub.presses()[0], (wire.ChannelPressParams{MessageID: wire.ChannelMessageID(id), Token: cardToken, Action: "allow", Owner: true}); got != want {
		t.Errorf("handed over %+v, want %+v", got, want)
	}
	r.f.PushMessage(t, "f1", dm("m-1", ownerID, ownerNick, "hello", r.f)) // a message does not wait for the press
	apitest.Eventually(t, "a message meanwhile", func() bool { return len(r.hub.messages()) == 1 })
	close(release)
	apitest.Eventually(t, "the result on the card", func() bool { return r.f.Card(id).Title() == "Allowed" })
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// Only the owner's press of a button this robot drew reaches the hub. Anything else is answered to DingTalk, refused and
// logged without what it carried.
func TestPressesThatAreRefused(t *testing.T) {
	r := newButtonRig(t)
	r.hub.answers(wire.ChannelPressStatusAnswered, "Allowed", nil)
	id := r.asked()
	var logged lockedBuffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)
	content := func(ids ...string) string {
		raw, _ := json.Marshal(map[string]any{"cardPrivateData": map[string]any{"actionIds": ids, "params": map[string]string{"note": "PRIVATE"}}})
		return string(raw)
	}
	press := func(change map[string]any) map[string]any {
		data := map[string]any{"type": "actionCallback", "outTrackId": id, "userId": ownerID, "content": content("allow")}
		for k, v := range change {
			if data[k] = v; v == nil {
				delete(data, k)
			}
		}
		return data
	}
	for name, change := range map[string]map[string]any{
		"someone else":          {"userId": "PRIVATE-someone"},
		"nobody named":          {"userId": nil},
		"another type":          {"type": "PRIVATE-type"},
		"no type":               {"type": nil},
		"no card":               {"outTrackId": nil},
		"not our card":          {"outTrackId": "PRIVATE-card"},
		"no content":            {"content": nil},
		"content does not read": {"content": "PRIVATE"},
		"no button":             {"content": content()},
		"two buttons":           {"content": content("allow", "deny")},
		"a button not drawn":    {"content": content("private_other")},
		"not an action":         {"content": content("PRIVATE action")},
		"confirms nothing":      {"content": content("confirm:")},
	} {
		before := len(strings.Split(logged.String(), "\n"))
		frame := "r-" + strings.ReplaceAll(name, " ", "-")
		r.f.PushCard(t, frame, press(change))
		apitest.Eventually(t, name+": the answer to DingTalk", func() bool { return r.f.AckOf(frame) != nil })
		apitest.Eventually(t, name+": a log line", func() bool { return len(strings.Split(logged.String(), "\n")) > before })
	}
	if got := r.hub.presses(); len(got) != 0 {
		t.Errorf("reached the hub: %+v", got)
	}
	if s := logged.String(); strings.Contains(strings.ToLower(s), "private") || strings.Contains(s, ownerID) || strings.Contains(s, cardToken) {
		t.Errorf("the log has what a press carried: %s", s)
	}
	if c := r.f.Card(id); c.Title() != "" || len(c.Buttons()) != 3 {
		t.Errorf("the card changed: %+v", c)
	}
	r.f.PushCard(t, "good", press(nil))
	apitest.Eventually(t, "the owner's press", func() bool { return len(r.hub.presses()) == 1 })
}

func TestPressShowsWhatBecameOfIt(t *testing.T) {
	for name, c := range map[string]struct {
		status  wire.ChannelPressStatus
		err     error
		buttons int
	}{
		"answered":   {status: wire.ChannelPressStatusAnswered},
		"processing": {status: wire.ChannelPressStatusProcessing, buttons: 3},
		"refused":    {status: wire.ChannelPressStatusRefused, buttons: 3},
		"over":       {status: wire.ChannelPressStatusOver},
		"no answer":  {err: errors.New("cut off"), buttons: 3},
	} {
		t.Run(name, func(t *testing.T) {
			r := newButtonRig(t)
			r.hub.answers(c.status, "What happened", c.err)
			id, want := r.asked(), "What happened"
			if c.err != nil {
				want = msg("chat.press_failed")
			}
			r.f.PressCard(t, "p1", id, ownerID, "allow")
			apitest.Eventually(t, "the result", func() bool { return r.f.Card(id).Title() == want })
			if got := r.f.Card(id); got.Text() != question().Text || len(got.Buttons()) != c.buttons {
				t.Errorf("the card is %+v with %+v", got, got.Buttons())
			}
			if n := len(r.hub.presses()); n != 1 {
				t.Errorf("handed over %d times", n)
			}
			r.bot.mu.Lock()
			again := queuedPress{c: r.bot.client, gen: r.bot.sessionGen, p: api.CardPress{Card: id, User: ownerID, Button: "deny"}}
			r.bot.mu.Unlock()
			r.bot.press(t.Context(), again)
			if n := len(r.hub.presses()); (n == 2) != (c.buttons > 0) {
				t.Errorf("after another tap: handed over %d times", n)
			}
		})
	}
	r := newButtonRig(t) // the card cannot say it: a message does
	r.hub.answers(wire.ChannelPressStatusRefused, "What happened", nil)
	id := r.asked()
	r.f.AnswerDraws(apitest.CardAnswer{Status: 403, Code: "Forbidden"})
	r.f.PressCard(t, "p1", id, ownerID, "allow")
	apitest.Eventually(t, "a message", func() bool { return len(r.f.Sent()) == 1 && r.f.Sent()[0].Text == "What happened" })
}

// A choice to confirm counts only on the second tap, on that button of the same card.
func TestConfirmIsASecondTap(t *testing.T) {
	r := newButtonRig(t)
	id := r.asked()
	r.hub.answers(wire.ChannelPressStatusConfirm, "Sure?", nil)
	r.f.PressCard(t, "p1", id, ownerID, "always")
	apitest.Eventually(t, "the question to confirm", func() bool { return r.f.Card(id).Title() == "Sure?" })
	c := r.f.Card(id)
	want := confirming("Always allow")
	if got := texts(c.Buttons()); !slices.Equal(got, []string{"Allow", "Deny", want}) || c.Text() != question().Text {
		t.Fatalf("shows %q under %q", got, c.Text())
	}
	r.hub.answers(wire.ChannelPressStatusAnswered, "Always allowed", nil)
	r.f.PressCard(t, "p2", id, ownerID, c.Buttons()[2].ID)
	apitest.Eventually(t, "the result", func() bool { return r.f.Card(id).Title() == "Always allowed" })
	if got := r.hub.presses(); len(got) != 2 || got[0].Confirmed || !got[1].Confirmed || got[1].Action != "always" || got[1].Token != cardToken {
		t.Fatalf("pressed %+v", got)
	}
}

// After a restart the robot no longer knows a card's buttons: the hub decides as before, and one button confirms.
func TestConfirmAfterARestart(t *testing.T) {
	r := newButtonRig(t)
	id := r.asked()
	r.cancel()
	r.start()
	r.f.WaitConnected(t)
	r.hub.answers(wire.ChannelPressStatusConfirm, "Sure?", nil)
	r.f.PressCard(t, "p1", id, ownerID, "always")
	apitest.Eventually(t, "the question to confirm", func() bool { return r.f.Card(id).Title() == "Sure?" })
	c := r.f.Card(id)
	if got := texts(c.Buttons()); len(got) != 1 {
		t.Fatalf("shows %q", got)
	}
	r.hub.answers(wire.ChannelPressStatusAnswered, "Done", nil)
	r.f.PressCard(t, "p2", id, ownerID, c.Buttons()[0].ID)
	apitest.Eventually(t, "the second tap", func() bool { return len(r.hub.presses()) == 2 })
	if p := r.hub.presses()[1]; !p.Confirmed || p.Action != "always" {
		t.Fatalf("second tap %+v", p)
	}
}

// When the question to confirm cannot be shown, nothing was decided and the owner hears so.
func TestConfirmThatCannotBeShown(t *testing.T) {
	r := newButtonRig(t)
	id := r.asked()
	r.hub.answers(wire.ChannelPressStatusConfirm, "Sure?", nil)
	r.f.AnswerDraws(apitest.CardAnswer{Status: 400, Code: "param.error"})
	r.f.PressCard(t, "p1", id, ownerID, "always")
	apitest.Eventually(t, "a message", func() bool { return len(r.f.Sent()) == 1 && r.f.Sent()[0].Text == msg("chat.card_stuck") })
}

// A press delivered or tapped twice counts once, and once the hub has said how the question ended, nothing a press brings
// late is written over it.
func TestTheEndStays(t *testing.T) {
	r := newButtonRig(t)
	id := r.asked()
	entered, release := make(chan struct{}, 4), make(chan struct{})
	r.hub.answer = func(wire.ChannelPressParams) (wire.ChannelPressResult, error) {
		entered <- struct{}{}
		<-release
		return wire.ChannelPressResult{Status: wire.ChannelPressStatusProcessing, Text: "Working on it"}, nil
	}
	r.f.PressCard(t, "p1", id, ownerID, "allow")
	r.f.PressCard(t, "p1", id, ownerID, "allow") // DingTalk did not get the answer
	<-entered
	r.edit(id, "Answered in the app")
	close(release)
	r.f.PressCard(t, "p2", id, ownerID, "deny")
	r.f.PushMessage(t, "f1", dm("m-1", ownerID, ownerNick, "hello", r.f))
	apitest.Eventually(t, "all of them taken", func() bool { return r.f.AckOf("p2") != nil && len(r.hub.messages()) == 1 })
	other := question() // presses are handled in order: one on another card comes last
	other.Ref = "ask:2"
	res, err := r.ask(other)
	if err != nil {
		t.Fatal(err)
	}
	r.f.PressCard(t, "p3", res.MessageID, ownerID, "allow")
	apitest.Eventually(t, "the last press", func() bool { return r.f.Card(res.MessageID).Title() == "Working on it" })
	if c := r.f.Card(id); c.Text() != "Answered in the app" || c.Title() != "" || len(c.Buttons()) != 0 {
		t.Errorf("the end became %+v", c)
	}
	if got := r.hub.presses(); len(got) != 2 || got[1].MessageID != wire.ChannelMessageID(res.MessageID) {
		t.Errorf("handed over %+v", got)
	}
}

// What a card says when it is over fits a card, whole characters only.
func TestALongEndIsCut(t *testing.T) {
	r := newButtonRig(t)
	id := r.asked()
	r.edit(id, "Allowed\n\n"+strings.Repeat("长", 1200)) // i18n-ignore: three bytes each
	got := r.f.Card(id).Text()
	if len(got) > 1024 || !utf8.ValidString(got) || !strings.HasPrefix(got, "Allowed\n\n长") || !strings.HasSuffix(got, "…") { // i18n-ignore: as above
		t.Errorf("cut to %d bytes: %q", len(got), got)
	}
}

// A press of the owner before does not count for the one paired now, and signing out forgets the cards.
func TestPressAfterSigningOut(t *testing.T) {
	r := newButtonRig(t)
	r.hub.answers(wire.ChannelPressStatusAnswered, "Allowed", nil)
	id := r.asked()
	r.bot.mu.Lock()
	c, gen := r.bot.client, r.bot.sessionGen
	r.bot.mu.Unlock()
	if err := r.bot.Logout(t.Context()); err != nil {
		t.Fatal(err)
	}
	r.bot.press(t.Context(), queuedPress{c: c, gen: gen, p: api.CardPress{Card: id, User: ownerID, Button: "allow"}})
	if len(r.hub.presses()) != 0 || len(r.bot.cards) != 0 {
		t.Errorf("after signing out: %d presses, %d cards", len(r.hub.presses()), len(r.bot.cards))
	}
	r.bot.mu.Lock()
	r.bot.st.Owner = &owner{StaffID: ownerID} // paired again
	r.bot.mu.Unlock()
	r.bot.press(t.Context(), queuedPress{c: c, gen: gen, p: api.CardPress{Card: id, User: ownerID, Button: "allow"}})
	if len(r.hub.presses()) != 0 {
		t.Error("a press under the binding before counted")
	}
}

// Until the manifest declares asks: buttons, the robot asks DingTalk for nothing new and draws no card.
func TestTextChannelIsUnchanged(t *testing.T) {
	if Channel().Capabilities.Asks != "text" {
		t.Skip("the channel declares buttons")
	}
	var opt Options
	exttest.CheckChannels(t, testManifest(t), exttest.Serve(t, newProgram("0.0.0-test", func(o *Options) { opt = *o })))
	if opt.Buttons {
		t.Error("the program takes presses its channel does not declare")
	}
	r := newRig(t, nil)
	r.pair()
	if got := r.f.Topics(); !slices.Equal(got, []string{api.BotTopic}) {
		t.Errorf("subscribed to %q", got)
	}
	if _, err := r.ask(question()); codeOf(err) != wire.ChannelErrorCodeNoButtons {
		t.Errorf("a question with buttons: %v", err)
	}
	if n, _ := r.f.CardRequests(); n != 0 {
		t.Errorf("asked for %d cards", n)
	}
}

// The program as a channel with asks: buttons, held to the channel protocol over the SDK's own pipe: bound, asked with
// buttons, pressed and taken down.
func TestAChannelWithButtons(t *testing.T) {
	f := apitest.New(t)
	prog := newProgram("0.0.0-test", func(o *Options) {
		o.Buttons = true
		o.NewClient = func(id, secret string) (*api.Client, error) {
			return api.New(api.Options{ClientID: id, ClientSecret: secret, BaseURL: f.URL(), HTTP: f.Client()})
		}
		o.Code = func() string { return code }
	})
	manifest := bytes.Replace(testManifest(t), []byte(`"asks":"text"`), []byte(`"asks":"buttons"`), 1)
	h := exttest.CheckChannels(t, manifest, exttest.Serve(t, prog))
	var p wire.ConnectorPrompt
	if err := h.Call(ext.ConnectorNamespace+".login.step", wire.ConnectorLoginParams{Contribution: ID, Step: stepCreds,
		Values: map[string]string{"client_id": apitest.ClientID, "client_secret": apitest.ClientSecret}}, &p); err != nil || p.UserCode != code {
		t.Fatalf("binding: %+v, %v", p, err)
	}
	f.WaitConnected(t)
	if got := f.Topics(); !slices.Equal(got, []string{api.BotTopic, api.CardTopic}) {
		t.Errorf("subscribed to %q", got)
	}
	f.PushMessage(t, "fp", dm("m-pair", ownerID, ownerNick, code, f))
	apitest.Eventually(t, "the pairing", func() bool { return len(f.Replies()) == 1 })
	var pressed wire.ChannelPressParams
	h.Answer(ext.ChannelNamespace+".press", func(raw json.RawMessage) (any, error) {
		return wire.ChannelPressResult{Status: wire.ChannelPressStatusAnswered, Text: "Allowed"}, json.Unmarshal(raw, &pressed)
	})
	var sent wire.ChannelSendResult
	if err := h.Call(ext.ChannelNamespace+".send", question(), &sent); err != nil || sent.MessageID == "" {
		t.Fatalf("asked %+v, %v", sent, err)
	}
	f.PressCard(t, "p1", sent.MessageID, ownerID, "allow")
	apitest.Eventually(t, "the result", func() bool { return f.Card(sent.MessageID).Title() == "Allowed" })
	if want := (wire.ChannelPressParams{Contribution: ID, MessageID: wire.ChannelMessageID(sent.MessageID), Token: cardToken, Action: "allow", Owner: true}); pressed != want {
		t.Errorf("the hub got %+v, want %+v", pressed, want)
	}
	if err := h.Call(ext.ChannelNamespace+".edit", wire.ChannelEditParams{Contribution: ID, MessageID: sent.MessageID, Text: "Allowed"}, nil); err != nil {
		t.Error(err)
	}
}

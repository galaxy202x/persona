package tgbot

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// buttonBot is a bound bot in front of a Telegram that records its calls and fails the methods in fail.
type buttonBot struct {
	*Bot
	c     *Client
	creds credentials
	hub   *pressHub
	calls []string // "method body"
	fail  map[string]string
}

type pressHub struct {
	fakeHub
	pressed []wire.ChannelPressParams
	answer  wire.ChannelPressResult
	err     error
}

func (h *pressHub) Press(_ context.Context, p wire.ChannelPressParams) (wire.ChannelPressResult, error) {
	h.pressed = append(h.pressed, p)
	return h.answer, h.err
}

func newButtonBot(t *testing.T) *buttonBot {
	t.Helper()
	b := &buttonBot{hub: &pressHub{}, fail: map[string]string{}, creds: credentials{Token: validTestToken, OwnerID: 7, ChatID: 7}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		var body json.RawMessage
		_ = json.NewDecoder(r.Body).Decode(&body)
		b.calls = append(b.calls, method+" "+string(body))
		if f := b.fail[method]; f != "" {
			_, _ = w.Write([]byte(f))
			return
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":501}}`))
	}))
	t.Cleanup(srv.Close)
	b.Bot = New(Options{Hub: b.hub, BaseURL: srv.URL, Lang: "en", Buttons: true}, &memSecrets{})
	b.st.Creds, b.loaded = &b.creds, true
	c, err := b.ensureClient(&b.creds)
	if err != nil {
		t.Fatal(err)
	}
	b.c = c
	return b
}

func (b *buttonBot) called(method string) (out []string) {
	for _, c := range b.calls {
		if rest, ok := strings.CutPrefix(c, method+" "); ok {
			out = append(out, rest)
		}
	}
	return out
}

const cardToken = "abcdefghijklmnopqrstuvwx" // as long as the hub's

func question() wire.ChannelSendParams {
	return wire.ChannelSendParams{Contribution: ID, Ref: "ask:1", Text: "Run it?", Kind: wire.ChannelSendKindAsk, Ask: &wire.ChannelAsk{Token: cardToken,
		Actions: []wire.MessagingAction{{ID: "allow", Title: "Allow"}, {ID: "deny", Title: "Deny", Destructive: true}, {ID: "always", Title: "Always allow", Confirm: "Sure?"}}}}
}

func press(from, chat int64, data string) CallbackQuery {
	return CallbackQuery{ID: "q1", From: User{ID: from}, Data: data, Message: &Message{MessageID: 501, Chat: Chat{ID: chat, Type: "private"},
		ReplyMarkup: keyboardOf(question().Ask)}}
}

func TestQuestionIsDrawnAndTakenDown(t *testing.T) {
	b := newButtonBot(t)
	res, err := b.Send(t.Context(), question())
	if err != nil || res.MessageID != "501" {
		t.Fatalf("sent %+v, %v", res, err)
	}
	want := `"reply_markup":{"inline_keyboard":[[{"text":"Allow","callback_data":"0` + cardToken + `:allow"}],[{"text":"Deny","callback_data":"0` + cardToken +
		`:deny","style":"danger"}],[{"text":"Always allow","callback_data":"0` + cardToken + `:always"}]]}`
	if got := b.called("sendMessage"); len(got) != 1 || !strings.Contains(got[0], want) {
		t.Fatalf("drew %q, want %s", got, want)
	}
	if err := b.Edit(t.Context(), wire.ChannelEditParams{MessageID: "501", Text: "Allowed on the phone"}); err != nil {
		t.Fatal(err)
	}
	if got := b.called("editMessageText"); len(got) != 1 || !strings.Contains(got[0], `"inline_keyboard":[]`) || !strings.Contains(got[0], "Allowed on the phone") {
		t.Fatalf("taken down with %q", got)
	}
	b.fail["editMessageText"] = `{"ok":false,"error_code":400,"description":"Bad Request: message is not modified"}`
	if err := b.Edit(t.Context(), wire.ChannelEditParams{MessageID: "501", Text: "x"}); err != nil {
		t.Errorf("the same end again: %v", err)
	}
	if b.Edit(t.Context(), wire.ChannelEditParams{MessageID: "nope", Text: "x"}) == nil {
		t.Error("a message that is not one was edited")
	}
	plain := question()
	plain.Ask = nil
	if _, err := b.Send(t.Context(), plain); err != nil || strings.Contains(b.called("sendMessage")[1], "reply_markup") {
		t.Errorf("a message without buttons: %q, %v", b.called("sendMessage")[1], err)
	}
}

// Only the bound owner's press in the bound private chat reaches the hub, whatever the button says.
func TestOnlyTheOwnersPressCounts(t *testing.T) {
	data := buttonData(cardToken, "allow", false)
	group := press(7, 7, data)
	group.Message.Chat.Type = "group"
	noMessage := press(7, 7, data)
	noMessage.Message = nil
	for name, q := range map[string]CallbackQuery{"someone else": press(8, 7, data), "another chat": press(7, 8, data), "a group": group, "no message": noMessage, "not our data": press(7, 7, "hello")} {
		b := newButtonBot(t)
		b.handleCallback(t.Context(), b.c, b.creds, q)
		if len(b.hub.pressed) != 0 || len(b.called("answerCallbackQuery")) != 1 {
			t.Errorf("%s: %d presses, answered %q", name, len(b.hub.pressed), b.called("answerCallbackQuery"))
		}
	}
	b := newButtonBot(t)
	old := b.creds
	b.st.Creds = &credentials{Token: validTestToken, OwnerID: 9, ChatID: 9}
	b.handleCallback(t.Context(), b.c, old, press(7, 7, data))
	if len(b.hub.pressed) != 0 {
		t.Error("a press of the owner before counted")
	}
}

func TestPressShowsWhatBecameOfIt(t *testing.T) {
	for name, c := range map[string]struct {
		status       wire.ChannelPressStatus
		err          error
		alert, plain bool // a window; the buttons taken off
	}{
		"answered":   {status: wire.ChannelPressStatusAnswered},
		"processing": {status: wire.ChannelPressStatusProcessing},
		"refused":    {status: wire.ChannelPressStatusRefused, alert: true},
		"over":       {status: wire.ChannelPressStatusOver, alert: true, plain: true},
		"no answer":  {err: errors.New("cut off"), alert: true},
	} {
		b := newButtonBot(t)
		b.hub.answer, b.hub.err = wire.ChannelPressResult{Status: c.status, Text: "What happened"}, c.err
		b.handleCallback(t.Context(), b.c, b.creds, press(7, 7, buttonData(cardToken, "allow", false)))
		if len(b.hub.pressed) != 1 || b.hub.pressed[0] != (wire.ChannelPressParams{MessageID: "501", Token: cardToken, Action: "allow", Owner: true}) {
			t.Errorf("%s: handed over %+v", name, b.hub.pressed)
		}
		said, want := b.called("answerCallbackQuery"), "What happened"
		if c.err != nil {
			want = "Check the app"
		}
		if len(said) != 1 || !strings.Contains(said[0], want) || strings.Contains(said[0], `"show_alert":true`) != c.alert {
			t.Errorf("%s: said %q", name, said)
		}
		edits := b.called("editMessageReplyMarkup")
		if (len(edits) == 1) != c.plain || c.plain && !strings.Contains(edits[0], `"inline_keyboard":[]`) {
			t.Errorf("%s: buttons %q", name, edits)
		}
	}
	b := newButtonBot(t) // Telegram no longer takes the answer: what matters is said in the chat
	b.fail["answerCallbackQuery"] = `{"ok":false,"error_code":400,"description":"Bad Request: query is too old"}`
	b.hub.answer = wire.ChannelPressResult{Status: wire.ChannelPressStatusRefused, Text: "What happened"}
	b.handleCallback(t.Context(), b.c, b.creds, press(7, 7, buttonData(cardToken, "allow", false)))
	if got := b.called("sendMessage"); len(got) != 1 || !strings.Contains(got[0], "What happened") {
		t.Errorf("said in the chat: %q", got)
	}
}

// A choice to confirm counts only on the second tap, on the same button of the same message.
func TestConfirmIsASecondTap(t *testing.T) {
	b := newButtonBot(t)
	b.hub.answer = wire.ChannelPressResult{Status: wire.ChannelPressStatusConfirm, Text: "Sure?"}
	b.handleCallback(t.Context(), b.c, b.creds, press(7, 7, buttonData(cardToken, "always", false)))
	edits := b.called("editMessageReplyMarkup")
	if len(edits) != 1 || b.hub.pressed[0].Confirmed {
		t.Fatalf("edits %q, pressed %+v", edits, b.hub.pressed)
	}
	var shown struct {
		Markup Keyboard `json:"reply_markup"`
	}
	if err := json.Unmarshal([]byte(edits[0]), &shown); err != nil || len(shown.Markup.Rows) != 3 || shown.Markup.Rows[0][0].Text != "Allow" {
		t.Fatalf("shown %+v, %v", shown, err)
	}
	again := shown.Markup.Rows[2][0]
	if again.Text != "Tap again: Always allow" || len(again.Data) > maxCallbackData {
		t.Fatalf("the button is now %+v", again)
	}
	if said := b.called("answerCallbackQuery"); !strings.Contains(said[0], "Sure?") {
		t.Fatalf("said %q", said)
	}
	b.hub.answer.Status = wire.ChannelPressStatusAnswered
	b.handleCallback(t.Context(), b.c, b.creds, press(7, 7, again.Data))
	if p := b.hub.pressed[1]; !p.Confirmed || p.Action != "always" || p.Token != cardToken {
		t.Fatalf("second tap %+v", p)
	}
	if k := toConfirm("en", nil, buttonData(cardToken, "always", false)); len(k.Rows) != 1 || k.Rows[0][0].Data != again.Data {
		t.Fatalf("without the message's buttons: %+v", k)
	}
}

// Buttons Telegram turns down, or never saw, are no_buttons, so the hub asks in text. When the message may be there, it is
// an ordinary failure.
func TestButtonsThatAreNotTaken(t *testing.T) {
	for name, c := range map[string]struct {
		answer    string
		change    func(*wire.ChannelSendParams)
		noButtons bool
	}{
		"turned down":    {answer: `{"ok":false,"error_code":400,"description":"Bad Request: BUTTON_DATA_INVALID"}`, noButtons: true},
		"too many calls": {answer: `{"ok":false,"error_code":429,"description":"Too Many Requests"}`, noButtons: true},
		"gateway error":  {answer: `{"ok":false,"error_code":502,"description":"Bad Gateway"}`},
		"not an answer":  {answer: `<html>`},
		"data too long":  {change: func(p *wire.ChannelSendParams) { p.Ask.Token = strings.Repeat("t", 64) }, noButtons: true},
	} {
		b := newButtonBot(t)
		b.fail["sendMessage"] = c.answer
		p := question()
		if c.change != nil {
			c.change(&p)
		}
		raw, _ := json.Marshal(p)
		_, err := (&program{bot: b.Bot}).channel(t.Context(), "send", raw)
		var e *ext.Error
		if err == nil || (errors.As(err, &e) && e.Code == wire.ChannelErrorCodeNoButtons) != c.noButtons {
			t.Errorf("%s: %v", name, err)
		}
	}
	gone := httptest.NewServer(http.NotFoundHandler())
	gone.Close()
	b := New(Options{BaseURL: gone.URL, Lang: "en", Buttons: true}, &memSecrets{})
	b.st.Creds, b.loaded = &credentials{Token: validTestToken, OwnerID: 7, ChatID: 7}, true
	if _, err := b.Send(t.Context(), question()); !errors.Is(err, errNoButtons) {
		t.Errorf("Telegram not reached: %v", err)
	}
}

func TestButtonDataReadsBack(t *testing.T) {
	for _, confirmed := range []bool{false, true} {
		token, action, sure, ok := readButtonData(buttonData("a:b", "q1_o0", confirmed))
		if !ok || token != "a:b" || action != "q1_o0" || sure != confirmed {
			t.Errorf("%q %q %v %v", token, action, sure, ok)
		}
	}
	for _, bad := range []string{"", "0", "0:", "0:a", "0a:", "xa:b"} {
		if _, _, _, ok := readButtonData(bad); ok {
			t.Errorf("%q was read", bad)
		}
	}
	if n := len(buttonData(cardToken, strings.Repeat("a", 32), true)); n > maxCallbackData {
		t.Errorf("the longest data has %d bytes", n)
	}
}

// tapping is a Telegram whose owner is bound and has tapped a button; it records what is asked of it.
func tapping(t *testing.T) (url string, calls func(method string) []string) {
	t.Helper()
	var mu sync.Mutex
	got := map[string][]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndexByte(r.URL.Path, '/')+1:]
		body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		mu.Lock()
		got[method] = append(got[method], string(body))
		first := len(got[method]) == 1
		mu.Unlock()
		switch {
		case method == "getUpdates" && first:
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "result": []Update{{UpdateID: 1, CallbackQuery: new(press(7, 7, buttonData(cardToken, "allow", false)))},
				{UpdateID: 2, Message: &Message{MessageID: 9, From: &User{ID: 7}, Chat: Chat{ID: 7, Type: "private"}, Text: "hello"}}}})
		case method == "getUpdates":
			select {
			case <-r.Context().Done():
			case <-time.After(20 * time.Millisecond):
			}
			_, _ = w.Write([]byte(`{"ok":true,"result":[]}`))
		default:
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":501}}`))
		}
	}))
	t.Cleanup(srv.Close)
	return srv.URL, func(method string) []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(got[method])
	}
}

// hosted is a program in the SDK's test host, its channel declaring asks; bind gives its bot the owner.
func hosted(t *testing.T, asks string, options func(*Options)) (h *exttest.Host, p *program, bind func()) {
	t.Helper()
	p = &program{options: options}
	channel := Channel()
	channel.Capabilities.Asks = asks
	cmd, _ := json.Marshal("telegram-bot")
	manifest, err := json.Marshal(wire.Manifest{ManifestVersion: 1, ID: ExtID, Name: Name, Version: "0.0.0-test",
		Engines: &wire.Engines{ExtensionProtocol: ext.Protocol}, Runtime: &wire.Runtime{Command: cmd}, Permissions: &wire.Permissions{Network: Network},
		Contributes: &wire.Contributes{Connectors: []wire.ConnectorItem{Item()}, Channel: []wire.ChannelItem{channel}}})
	if err != nil {
		t.Fatal(err)
	}
	h = exttest.CheckChannels(t, manifest, exttest.Serve(t, p.serve("0.0.0-test")))
	return h, p, func() {
		p.bot.mu.Lock()
		p.bot.st.Creds, p.bot.loaded = &credentials{Token: validTestToken, OwnerID: 7, ChatID: 7}, true
		p.bot.mu.Unlock()
		select {
		case p.bot.wake <- struct{}{}:
		default:
		}
	}
}

// The program as a channel with asks: buttons, over the SDK's own pipe: a tap at Telegram reaches the hub as this
// channel's.
func TestAChannelWithButtons(t *testing.T) {
	url, calls := tapping(t)
	pressed := make(chan wire.ChannelPressParams, 1)
	h, _, bind := hosted(t, "buttons", func(o *Options) { o.Buttons, o.BaseURL = true, url })
	h.Answer(ext.ChannelNamespace+".press", func(raw json.RawMessage) (any, error) {
		var p wire.ChannelPressParams
		err := json.Unmarshal(raw, &p)
		pressed <- p
		return wire.ChannelPressResult{Status: wire.ChannelPressStatusAnswered, Text: "Allowed"}, err
	})
	bind()
	select {
	case got := <-pressed:
		if want := (wire.ChannelPressParams{Contribution: ID, MessageID: "501", Token: cardToken, Action: "allow", Owner: true}); got != want {
			t.Errorf("the hub got %+v, want %+v", got, want)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("no press reached the hub")
	}
	if got := calls("getUpdates"); !strings.Contains(got[0], `"allowed_updates":["message","callback_query"]`) {
		t.Errorf("asked for %s", got[0])
	}
}

// Until the manifest declares asks: buttons, the bot asks Telegram for nothing new and draws no buttons.
func TestTextChannelIsUnchanged(t *testing.T) {
	if Channel().Capabilities.Asks != "text" {
		t.Skip("the channel declares buttons")
	}
	url, calls := tapping(t)
	h, p, bind := hosted(t, "text", func(o *Options) { o.BaseURL = url })
	bind()
	deadline := time.Now().Add(10 * time.Second)
	for len(h.Received()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := h.Received(); len(got) != 1 || got[0].Message.Text != "hello" {
		t.Fatalf("received %+v", got)
	}
	if got := calls("getUpdates"); !strings.Contains(got[0], `"allowed_updates":["message"]`) {
		t.Errorf("asked for %s", got[0])
	}
	if got := calls("answerCallbackQuery"); len(got) != 0 {
		t.Errorf("took a tap: %q", got)
	}
	if _, err := p.bot.Send(t.Context(), question()); !errors.Is(err, errNoButtons) || len(calls("sendMessage")) != 0 {
		t.Errorf("a question with buttons: %v, %q", err, calls("sendMessage"))
	}
}

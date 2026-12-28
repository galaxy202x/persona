package dingtalk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/dingtalk/internal/dingtalk/api"
	"github.com/nwverse/persona-extensions/extensions/dingtalk/internal/dingtalk/api/apitest"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Redelivering the same Stream callback frame while a card is not yet over (Processing / Confirm / error)
// must not invoke Hub.Press a second time.
func TestDuplicatePressFrameIsDeduplicatedWhenNotOver(t *testing.T) {
	r := newButtonRig(t)
	id1 := r.asked()
	other := question()
	other.Ref = "ask:2"
	res2, err := r.ask(other)
	if err != nil {
		t.Fatal(err)
	}

	r.hub.answers(wire.ChannelPressStatusProcessing, "Working on it", nil)
	r.f.PressCard(t, "dup-frame-1", id1, ownerID, "allow")
	r.f.PressCard(t, "dup-frame-1", id1, ownerID, "allow") // Stream redelivery of same frame
	r.f.PressCard(t, "sentinel-2", res2.MessageID, ownerID, "allow")

	apitest.Eventually(t, "sentinel processed", func() bool {
		return r.f.Card(res2.MessageID).Title() == "Working on it"
	})
	presses := r.hub.presses()
	countID1 := 0
	for _, p := range presses {
		if string(p.MessageID) == id1 {
			countID1++
		}
	}
	if countID1 != 1 {
		t.Fatalf("duplicate frame delivered %d presses to hub for card 1, want 1 (%+v)", countID1, presses)
	}
}

// Creating cards past cardsMost must not wipe active in-flight card locks so a concurrent Edit and
// in-flight press share the same card state and never resurrect buttons on an ended card.
func TestCardEvictionDoesNotSplitActiveCardLock(t *testing.T) {
	r := newButtonRig(t)

	// Fill b.cards to cardsMost-1 before creating the target active card.
	for i := range cardsMost - 1 {
		p := question()
		p.Ref = fmt.Sprintf("fill:%d", i)
		p.Ask.Token = fmt.Sprintf("tok-fill-%d", i)
		if _, err := r.ask(p); err != nil {
			t.Fatalf("fill card %d: %v", i, err)
		}
	}
	target := question()
	target.Ref = "ask:target"
	targetRes, err := r.ask(target)
	if err != nil {
		t.Fatalf("target ask: %v", err)
	}
	targetID := targetRes.MessageID

	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	r.hub.mu.Lock()
	r.hub.answer = func(wire.ChannelPressParams) (wire.ChannelPressResult, error) {
		entered <- struct{}{}
		<-release
		return wire.ChannelPressResult{Status: wire.ChannelPressStatusConfirm, Text: "Sure?"}, nil
	}
	r.hub.mu.Unlock()

	r.f.PressCard(t, "p-target", targetID, ownerID, "always")
	<-entered

	// Trigger one more card creation to exceed cardsMost while target press is in flight.
	overflow := question()
	overflow.Ref = "ask:overflow"
	overflow.Ask.Token = "tok-overflow"
	if _, err := r.ask(overflow); err != nil {
		t.Fatalf("overflow ask: %v", err)
	}

	// End target card via channel.edit while the press is still in flight.
	r.edit(targetID, "Ended in App")
	close(release)

	r.hub.answers(wire.ChannelPressStatusProcessing, "Flushed", nil)
	barrier := question()
	barrier.Ref = "ask:barrier"
	barrier.Ask.Token = "tok-barrier"
	barrierRes, err := r.ask(barrier)
	if err != nil {
		t.Fatal(err)
	}
	r.f.PressCard(t, "p-barrier", barrierRes.MessageID, ownerID, "allow")
	apitest.Eventually(t, "barrier processed", func() bool {
		return r.f.Card(barrierRes.MessageID).Title() == "Flushed"
	})

	c := r.f.Card(targetID)
	if c.Text() != "Ended in App" || c.Title() != "" || len(c.Buttons()) != 0 {
		t.Fatalf("ended card was resurrected after eviction: text=%q title=%q buttons=%+v", c.Text(), c.Title(), c.Buttons())
	}
}

// An in-flight press must not mutate the DingTalk card after Logout runs.
func TestPressDoesNotMutateCardAfterLogout(t *testing.T) {
	r := newButtonRig(t)
	id := r.asked()
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	r.hub.mu.Lock()
	r.hub.answer = func(wire.ChannelPressParams) (wire.ChannelPressResult, error) {
		entered <- struct{}{}
		<-release
		return wire.ChannelPressResult{Status: wire.ChannelPressStatusAnswered, Text: "Allowed"}, nil
	}
	r.hub.mu.Unlock()

	r.bot.mu.Lock()
	c, gen := r.bot.client, r.bot.sessionGen
	r.bot.mu.Unlock()

	pressDone := make(chan struct{})
	go func() {
		defer close(pressDone)
		r.bot.press(context.Background(), queuedPress{
			c:   c,
			gen: gen,
			p:   api.CardPress{Card: id, User: ownerID, Button: "allow"},
		})
	}()

	<-entered
	if err := r.bot.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(release)
	<-pressDone

	if card := r.f.Card(id); card.Title() != "" || len(card.Buttons()) != 3 {
		t.Fatalf("in-flight press mutated card after logout: title=%q buttons=%+v", card.Title(), card.Buttons())
	}
}

// Sending confirm:<action> on a tracked card before the hub ever returned Confirm must be refused,
// and refused presses must not update Status().LastEvent.
func TestForgedConfirmPrefixBeforeConfirmStepIsRefused(t *testing.T) {
	r := newButtonRig(t)
	r.hub.answers(wire.ChannelPressStatusAnswered, "Always allowed", nil)
	id := r.asked()

	if !r.bot.Status(context.Background()).LastEvent.IsZero() {
		t.Fatalf("expected zero LastEvent before valid owner event")
	}

	r.bot.mu.Lock()
	c, gen := r.bot.client, r.bot.sessionGen
	r.bot.mu.Unlock()
	r.bot.press(context.Background(), queuedPress{
		c:       c,
		gen:     gen,
		frameID: "forged-confirm",
		p:       api.CardPress{Card: id, User: ownerID, Button: confirmMark + "always"},
	})
	if !r.bot.Status(context.Background()).LastEvent.IsZero() {
		t.Fatalf("refused forged confirm mutated LastEvent")
	}
	if len(r.hub.presses()) != 0 {
		t.Fatalf("forged confirm:<action> reached hub without prior Confirm step: %+v", r.hub.presses())
	}
}

// Expanding a confirmable button on a valid multi-button card near DingTalk's 1 KB layout limit
// must still fit and update the card instead of failing permanently with chat.card_stuck.
func TestConfirmLayoutOverflowFallsBackToSingleConfirmButton(t *testing.T) {
	r := newButtonRig(t)
	p := wire.ChannelSendParams{
		Contribution: ID,
		Ref:          "ask:wide",
		Text:         "Pick one?",
		Kind:         wire.ChannelSendKindAsk,
		Ask: &wire.ChannelAsk{
			Token: cardToken,
			Actions: []wire.MessagingAction{
				{ID: "opt_aaaaaaaaaaaaaaaaaaaaaaaaaaa1", Title: "<a&b><a&b><a&b>" + strings.Repeat("甲", 4)},
				{ID: "opt_aaaaaaaaaaaaaaaaaaaaaaaaaaa2", Title: "<a&b><a&b><a&b>" + strings.Repeat("乙", 4)},
				{ID: "opt_aaaaaaaaaaaaaaaaaaaaaaaaaaa3", Title: "<a&b><a&b><a&b>" + strings.Repeat("丙", 4)},
				{ID: "opt_aaaaaaaaaaaaaaaaaaaaaaaaaaa4", Title: "<a&b><a&b><a&b>" + strings.Repeat("丁", 4)},
				{ID: "opt_aaaaaaaaaaaaaaaaaaaaaaaaaaa5", Title: "<a&b><a&b><a&b>" + strings.Repeat("戊", 4)},
				{ID: "opt_aaaaaaaaaaaaaaaaaaaaaaaaaaa6", Title: "<a&b><a&b><a&b><>" + strings.Repeat("己", 2), Confirm: "Sure?"},
			},
		},
	}
	res, err := r.ask(p)
	if err != nil || res.MessageID == "" {
		t.Fatalf("initial 6-button card failed: %+v, %v", res, err)
	}

	r.hub.answers(wire.ChannelPressStatusConfirm, "Sure?", nil)
	r.f.PressCard(t, "p-wide-1", res.MessageID, ownerID, "opt_aaaaaaaaaaaaaaaaaaaaaaaaaaa6")
	apitest.Eventually(t, "confirm shown or stuck", func() bool {
		return r.f.Card(res.MessageID).Title() == "Sure?" || len(r.f.Sent()) > 0
	})
	if len(r.f.Sent()) > 0 {
		t.Fatalf("confirm overflowed 1 KB and fell back to stuck message: %+v", r.f.Sent())
	}
	btns := r.f.Card(res.MessageID).Buttons()
	if len(btns) != 1 || btns[0].ID != confirmMark+"opt_aaaaaaaaaaaaaaaaaaaaaaaaaaa6" {
		t.Fatalf("expected single fallback confirm button on card, got %+v", btns)
	}
}

// Malformed ask payloads (empty token, no actions, invalid action ID) must return errNoButtons
// before creating an unclickable card.
func TestSendCardRejectsMalformedAsk(t *testing.T) {
	r := newButtonRig(t)
	cases := map[string]wire.ChannelAsk{
		"empty token":       {Token: "", Actions: []wire.MessagingAction{{ID: "allow", Title: "Allow"}}},
		"no actions":        {Token: cardToken, Actions: nil},
		"invalid action id": {Token: cardToken, Actions: []wire.MessagingAction{{ID: "BAD ACTION", Title: "Allow"}}},
	}
	for name, ask := range cases {
		t.Run(name, func(t *testing.T) {
			p := question()
			p.Ref = "malformed:" + name
			p.Ask = &ask
			if _, err := r.ask(p); codeOf(err) != wire.ChannelErrorCodeNoButtons {
				t.Fatalf("ask(%s) = %v, want no_buttons", name, err)
			}
		})
	}
	if creates, _ := r.f.CardRequests(); creates != 0 {
		t.Fatalf("malformed asks created %d card(s)", creates)
	}
}

// An in-flight attachment download must not deliver the logged-out owner's message to the hub after Logout.
func TestForwardDoesNotDeliverMessageAfterLogoutDuringDownload(t *testing.T) {
	downloadEntered := make(chan struct{}, 1)
	releaseDownload := make(chan struct{})
	var srvURL string
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			_, _ = w.Write([]byte(`{"accessToken":"tok-1","expireIn":7200}`))
		case "/v1.0/robot/messageFiles/download":
			_, _ = w.Write([]byte(`{"downloadUrl":"` + srvURL + `/blob"}`))
		case "/blob":
			downloadEntered <- struct{}{}
			<-releaseDownload
			_, _ = w.Write([]byte("secret-attachment"))
		}
	}))
	defer srv.Close()
	srvURL = srv.URL

	store := &memStore{}
	initial, _ := json.Marshal(state{
		ClientID:     "app-1",
		ClientSecret: "sec-1",
		Owner:        &owner{StaffID: ownerID, Name: ownerNick, PairedAt: time.Now()},
	})
	store.data = initial

	hub := &memHub{}
	c, err := api.New(api.Options{ClientID: "app-1", ClientSecret: "sec-1", BaseURL: srv.URL, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	b := New(Options{Hub: hub}, store)
	if err := b.load(context.Background()); err != nil {
		t.Fatal(err)
	}
	b.mu.Lock()
	gen := b.sessionGen
	b.mu.Unlock()

	content, _ := json.Marshal(map[string]string{"downloadCode": "dc-1", "fileName": "report.txt"})
	m := api.Message{
		ID:               "m-file-1",
		ConversationType: api.ConversationSingle,
		SenderStaffID:    ownerID,
		SenderNick:       ownerNick,
		Kind:             api.KindFile,
		Content:          content,
	}

	done := make(chan bool, 1)
	go func() {
		done <- b.handle(context.Background(), c, gen, m)
	}()

	<-downloadEntered
	if err := b.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(releaseDownload)
	<-done

	if msgs := hub.messages(); len(msgs) != 0 {
		t.Fatalf("message downloaded before logout reached hub after logout: %+v", msgs)
	}
}

// Connector Status().Error must never expose the Stream authentication ticket when dialing fails.
func TestStatusRedactsStreamTicketOnDialFailure(t *testing.T) {
	const secretTicket = "status-secret-stream-ticket-555"

	dead := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	deadHost := strings.TrimPrefix(dead.URL, "https://")
	dead.Close()

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			_, _ = w.Write([]byte(`{"accessToken":"tok","expireIn":7200}`))
		case "/v1.0/gateway/connections/open":
			_, _ = w.Write([]byte(`{"endpoint":"wss://` + deadHost + `/connect","ticket":"` + secretTicket + `"}`))
		}
	}))
	defer srv.Close()

	store := &memStore{}
	initial, _ := json.Marshal(state{
		ClientID:     "app-1",
		ClientSecret: "sec-1",
		Owner:        &owner{StaffID: ownerID, Name: ownerNick, PairedAt: time.Now()},
	})
	store.data = initial

	b := New(Options{
		Hub: &memHub{},
		NewClient: func(id, secret string) (*api.Client, error) {
			return api.New(api.Options{ClientID: id, ClientSecret: secret, BaseURL: srv.URL, HTTP: srv.Client(), DialTimeout: time.Second})
		},
	}, store)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)

	apitest.Eventually(t, "stream error surfaced in status", func() bool {
		st := b.Status(context.Background())
		return st.State == wire.ConnectorStateError && st.Error != msg("dingtalk.connecting")
	})
	st := b.Status(context.Background())
	if strings.Contains(st.Error, secretTicket) || strings.Contains(st.Error, "ticket=") {
		t.Fatalf("Status().Error leaked Stream ticket: %q", st.Error)
	}
}

// Multi-chunk Send must stop before sending chunk 1 if Logout runs while chunk 0 is in flight.
func TestSendMultiChunkStopsAfterLogout(t *testing.T) {
	var sent atomic.Int32
	chunk0In := make(chan struct{}, 1)
	releaseChunk0 := make(chan struct{})

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/v1.0/oauth2/accessToken":
			_, _ = w.Write([]byte(`{"accessToken":"tok","expireIn":7200}`))
		case "/v1.0/robot/oToMessages/batchSend":
			n := sent.Add(1)
			if n == 1 {
				chunk0In <- struct{}{}
				<-releaseChunk0
			}
			_, _ = w.Write([]byte(`{}`))
		}
	}))
	defer srv.Close()

	c, err := api.New(api.Options{ClientID: "app-1", ClientSecret: "sec-1", BaseURL: srv.URL, HTTP: srv.Client()})
	if err != nil {
		t.Fatal(err)
	}
	store := &memStore{}
	b := New(Options{Hub: &memHub{}}, store)
	b.mu.Lock()
	b.loaded = true
	b.client = c
	b.st = state{ClientID: "app-1", ClientSecret: "sec-1", Owner: &owner{StaffID: ownerID, Name: ownerNick}}
	b.mu.Unlock()

	long := strings.Repeat("line of text\n", MaxText/10)
	sendErr := make(chan error, 1)
	go func() {
		_, e := b.Send(context.Background(), wire.ChannelSendParams{Ref: "multi-logout", Text: long, Kind: wire.ChannelSendKindAnswer})
		sendErr <- e
	}()

	<-chunk0In
	if err := b.Logout(context.Background()); err != nil {
		t.Fatal(err)
	}
	close(releaseChunk0)
	err = <-sendErr
	if !errors.Is(err, errCannotSend) {
		t.Fatalf("multi-chunk send after logout = %v, want errCannotSend", err)
	}
	if got := sent.Load(); got != 1 {
		t.Fatalf("sent %d chunks after logout, want 1", got)
	}
}

// A panic inside sentRefs.do must clean up the in-flight entry and wake waiters instead of deadlocking.
func TestSentRefsPanicDoesNotDeadlockWaitersOrPoisonRef(t *testing.T) {
	var sr sentRefs
	started := make(chan struct{})
	release := make(chan struct{})
	panicked := make(chan any, 1)

	go func() {
		defer func() {
			panicked <- recover()
		}()
		_, _ = sr.do(context.Background(), "1:ref-panic", func() (wire.ChannelSendResult, error) {
			close(started)
			<-release
			panic("boom")
		})
	}()
	<-started

	waiterDone := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err := sr.do(ctx, "1:ref-panic", func() (wire.ChannelSendResult, error) {
			return wire.ChannelSendResult{}, errors.New("waiter should have joined in-flight ref")
		})
		waiterDone <- err
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		sr.mu.Lock()
		ref := sr.sent["1:ref-panic"]
		joined := ref != nil && ref.waiters == 1
		sr.mu.Unlock()
		if joined {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("timed out waiting for duplicate ref waiter to join")
		}
		runtime.Gosched()
	}

	close(release)
	if p := <-panicked; p != "boom" {
		t.Fatalf("expected panic boom, got %v", p)
	}
	if err := <-waiterDone; !errors.Is(err, errSendAborted) {
		t.Fatalf("waiter got %v after panic, want errSendAborted", err)
	}

	// A subsequent retry with the same ref must execute cleanly rather than hang forever.
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	var ran atomic.Int32
	if _, err := sr.do(ctx, "1:ref-panic", func() (wire.ChannelSendResult, error) {
		ran.Add(1)
		return wire.ChannelSendResult{MessageID: "ok"}, nil
	}); err != nil || ran.Load() != 1 {
		t.Fatalf("retry after panic failed: err=%v ran=%d", err, ran.Load())
	}
}

// A pre-canceled channel.send context before any piece is sent must not poison sentRefs as sentUncertain.
func TestPreCanceledSendDoesNotPoisonSentRefs(t *testing.T) {
	r := newButtonRig(t)
	prog := &program{bot: r.bot}
	raw, _ := json.Marshal(wire.ChannelSendParams{Contribution: ID, Ref: "ref-pre-cancel", Text: "hello", Kind: wire.ChannelSendKindAnswer})

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := prog.channel(canceled, "send", raw); !errors.Is(err, context.Canceled) {
		t.Fatalf("pre-canceled send = %v, want context.Canceled", err)
	}
	if len(r.f.Sent()) != 0 {
		t.Fatalf("pre-canceled send delivered %d message(s)", len(r.f.Sent()))
	}
	if _, err := prog.channel(context.Background(), "send", raw); err != nil {
		t.Fatalf("retry with live context failed (ref was poisoned): %v", err)
	}
	if len(r.f.Sent()) != 1 {
		t.Fatalf("expected 1 delivered message on retry, got %d", len(r.f.Sent()))
	}
}

// A transient initial Load failure in Run must not clobber Status().Error once a concurrent LoginStep succeeds.
type racedSecrets struct {
	mu          sync.Mutex
	loadCalls   int
	firstIn     chan struct{}
	releaseFail chan struct{}
	data        []byte
}

func (s *racedSecrets) Load(context.Context) ([]byte, error) {
	s.mu.Lock()
	s.loadCalls++
	n := s.loadCalls
	s.mu.Unlock()
	if n == 1 {
		close(s.firstIn)
		<-s.releaseFail
		return nil, errors.New("transient load error")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]byte(nil), s.data...), nil
}

func (s *racedSecrets) Save(_ context.Context, d []byte) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = append([]byte(nil), d...)
	return nil
}

func (s *racedSecrets) Delete(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.data = nil
	return nil
}

func TestRunTransientLoadFailureDoesNotClobberLoadedState(t *testing.T) {
	f := apitest.New(t)
	sec := &racedSecrets{firstIn: make(chan struct{}), releaseFail: make(chan struct{})}
	b := New(Options{
		Hub: &memHub{},
		NewClient: func(id, secret string) (*api.Client, error) {
			return api.New(api.Options{ClientID: id, ClientSecret: secret, BaseURL: f.URL(), HTTP: f.Client()})
		},
		Code: func() string { return code },
	}, sec)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go b.Run(ctx)

	<-sec.firstIn
	if _, err := b.LoginStep(context.Background(), stepCreds, map[string]string{
		"client_id":     apitest.ClientID,
		"client_secret": apitest.ClientSecret,
	}); err != nil {
		t.Fatalf("LoginStep: %v", err)
	}
	close(sec.releaseFail)
	f.WaitConnected(t)
	b.mu.Lock()
	problem := b.problem
	b.mu.Unlock()
	if problem != "" {
		t.Fatalf("stale failed load overwrote problem on loaded bot: %q", problem)
	}
}

// Re-binding the same app credentials must clear stale cards, replied cache, and last-event timestamp,
// and press with nil Hub must not panic.
func TestRebindSameAppClearsStaleSessionState(t *testing.T) {
	r := newButtonRig(t)
	_ = r.asked()
	r.f.PushMessage(t, "f-owner", dm("m-owner", ownerID, ownerNick, "hi", r.f))
	apitest.Eventually(t, "owner message", func() bool { return len(r.hub.messages()) == 1 })
	r.f.PushMessage(t, "f-stranger", dm("m-stranger", "staff-other", "Other", "hi", r.f))
	apitest.Eventually(t, "stranger reply", func() bool { return len(r.f.Replies()) == 2 })

	// Re-bind with the SAME ClientID.
	r.login(apitest.ClientSecret)
	b := r.bot
	b.mu.Lock()
	cardsN := len(b.cards)
	cardOrderN := len(b.cardOrder)
	seenPressN := len(b.seenPresses)
	repliedN := len(b.replied)
	last := b.last
	b.mu.Unlock()
	if cardsN != 0 || cardOrderN != 0 || seenPressN != 0 || repliedN != 0 || !last.IsZero() {
		t.Fatalf("same-app rebind retained stale state: cards=%d order=%d seenPress=%d replied=%d last=%v",
			cardsN, cardOrderN, seenPressN, repliedN, last)
	}

	// Nil hub press must return safely without panicking.
	nilHubBot := New(Options{}, &memStore{})
	nilHubBot.press(context.Background(), queuedPress{p: api.CardPress{Card: "tok.1", User: ownerID, Button: "allow"}})
}

// Bounded seeded property test with an independent reference model oracle and anti-vacuity gates
// covering interactive card lifecycle, button confirmation fencing, frame deduplication, FIFO card
// eviction, and session generation isolation across Logout and re-binding.
func TestCardAndGenerationStateMachineSeededProperty(t *testing.T) {
	type modelCard struct {
		over        bool
		buttons     []string
		confirmable map[string]bool
	}
	type pressRecord struct {
		cardID string
		gen    uint64
		c      *api.Client
	}

	var (
		cardsCreated         int
		confirmSteps         int
		confirmedAnswered    int
		forgedConfirmBlocked int
		dupFramesBlocked     int
		staleGenBlocked      int
		nonOwnerBlocked      int
		editsEnded           int
		postOverBlocked      int
		logouts              int
		rebinds              int
		evictions            int
	)

	seeds := [][2]uint64{
		{11, 1001}, {22, 2002}, {33, 3003}, {44, 4004}, {55, 5005}, {66, 6006},
		{77, 7007}, {88, 8008}, {99, 9009}, {110, 11011}, {121, 12012}, {132, 13013},
		{143, 14014}, {154, 15015}, {165, 16016}, {176, 17017},
	}
	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed[0], seed[1]))
		f := apitest.New(t)
		hub := &memHub{}
		store := &memStore{}
		c, err := api.New(api.Options{ClientID: apitest.ClientID, ClientSecret: apitest.ClientSecret, BaseURL: f.URL(), HTTP: f.Client()})
		if err != nil {
			t.Fatal(err)
		}
		b := New(Options{
			Hub:     hub,
			Buttons: true,
			NewClient: func(id, secret string) (*api.Client, error) {
				return api.New(api.Options{ClientID: id, ClientSecret: secret, BaseURL: f.URL(), HTTP: f.Client()})
			},
			Code: func() string { return code },
		}, store)

		bind := func(staff string) uint64 {
			b.mu.Lock()
			defer b.mu.Unlock()
			b.loaded = true
			b.sessionGen++
			b.st = state{ClientID: apitest.ClientID, ClientSecret: apitest.ClientSecret, Owner: &owner{StaffID: staff, Name: "User"}}
			b.clearSessionCachesLocked()
			b.client = c
			b.live = true
			return b.sessionGen
		}

		// Independent model state.
		curOwner := ownerID
		curGen := bind(curOwner)
		mCards := map[string]*modelCard{}
		mCardOrder := []string{}
		mSeenFrames := map[string]struct{}{}
		mSeenOrder := []string{}
		allCards := []pressRecord{}
		refSeq := 0
		frameSeq := 0

		resetModel := func(newGen uint64, newOwner string) {
			curGen = newGen
			curOwner = newOwner
			clear(mCards)
			mCardOrder = nil
			clear(mSeenFrames)
			mSeenOrder = nil
		}

		addModelCard := func(id string, buttons []string) {
			if _, ok := mCards[id]; !ok {
				if len(mCards) >= cardsMost {
					delete(mCards, mCardOrder[0])
					mCardOrder = mCardOrder[1:]
					evictions++
				}
				mCards[id] = &modelCard{buttons: buttons, confirmable: map[string]bool{}}
				mCardOrder = append(mCardOrder, id)
			}
		}

		addModelFrame := func(fid string) {
			if _, ok := mSeenFrames[fid]; ok {
				return
			}
			mSeenFrames[fid] = struct{}{}
			mSeenOrder = append(mSeenOrder, fid)
			for len(mSeenOrder) > maxSeen {
				delete(mSeenFrames, mSeenOrder[0])
				mSeenOrder = mSeenOrder[1:]
			}
		}

		for step := range 140 {
			// Periodically exercise FIFO eviction past cardsMost while bound.
			if step == 70 {
				if curOwner == "" {
					curGen = bind(ownerID)
					resetModel(curGen, ownerID)
					rebinds++
				}
				for range cardsMost + 5 {
					refSeq++
					p := question()
					p.Ref = fmt.Sprintf("evict-ref-%d", refSeq)
					p.Ask.Token = fmt.Sprintf("evict_tok_%d", refSeq)
					res, err := b.Send(context.Background(), p)
					if err != nil {
						t.Fatalf("seed=%v burst Send failed: %v", seed, err)
					}
					addModelCard(res.MessageID, []string{"allow", "deny", "always"})
					allCards = append(allCards, pressRecord{cardID: res.MessageID, gen: curGen, c: c})
					cardsCreated++
				}
			}

			op := rng.IntN(20)
			switch {
			case op < 4: // Send a new card (if bound)
				if curOwner == "" {
					continue
				}
				refSeq++
				p := question()
				p.Ref = fmt.Sprintf("prop-ref-%d", refSeq)
				p.Ask.Token = fmt.Sprintf("prop_tok_%d", refSeq)
				res, err := b.Send(context.Background(), p)
				if err != nil || res.MessageID == "" {
					t.Fatalf("seed=%v step=%d: Send card failed: %+v, %v", seed, step, res, err)
				}
				addModelCard(res.MessageID, []string{"allow", "deny", "always"})
				allCards = append(allCards, pressRecord{cardID: res.MessageID, gen: curGen, c: c})
				cardsCreated++

			case op < 15: // Press a button (valid, confirm, forged confirm, dup frame, stale gen, non-owner, post-over)
				if len(allCards) == 0 {
					continue
				}
				var rec pressRecord
				if len(mCardOrder) > 0 && rng.IntN(4) != 0 {
					cid := mCardOrder[rng.IntN(len(mCardOrder))]
					rec = pressRecord{cardID: cid, gen: curGen, c: c}
				} else {
					rec = allCards[rng.IntN(len(allCards))]
				}
				gen := rec.gen
				if rng.IntN(8) == 0 && curGen > 1 {
					gen = curGen - 1 // stale generation
				}
				user := curOwner
				if user == "" || rng.IntN(8) == 0 {
					user = "staff-stranger"
				}
				action := []string{"allow", "deny", "always"}[rng.IntN(3)]
				confirmed := false
				if mc := mCards[rec.cardID]; mc != nil && len(mc.confirmable) > 0 && rng.IntN(2) == 0 {
					for a := range mc.confirmable {
						action = a
						confirmed = true
						break
					}
				} else if rng.IntN(5) == 0 {
					confirmed = true // potentially forged confirm prefix
				}
				button := action
				if confirmed {
					button = confirmMark + action
				}
				var fid string
				if len(mSeenOrder) > 0 && rng.IntN(4) == 0 {
					fid = mSeenOrder[rng.IntN(len(mSeenOrder))]
				} else {
					frameSeq++
					fid = fmt.Sprintf("prop-frame-%d", frameSeq)
				}

				// Choose hub response if the press is accepted.
				statuses := []wire.ChannelPressStatus{
					wire.ChannelPressStatusProcessing,
					wire.ChannelPressStatusRefused,
					wire.ChannelPressStatusConfirm,
					wire.ChannelPressStatusAnswered,
					wire.ChannelPressStatusOver,
				}
				respStatus := statuses[rng.IntN(len(statuses))]
				if confirmed {
					respStatus = wire.ChannelPressStatusAnswered
				} else if action == "always" {
					respStatus = wire.ChannelPressStatusConfirm
				}
				hub.answers(respStatus, "Resp-"+string(respStatus), nil)

				// Predict acceptance from the reference model.
				beforeHub := len(hub.presses())
				expectAccept := true
				mc := mCards[rec.cardID]
				switch {
				case curOwner == "" || gen != curGen:
					expectAccept = false
					staleGenBlocked++
				case user != curOwner:
					expectAccept = false
					nonOwnerBlocked++
				case mc != nil && mc.over:
					expectAccept = false
					postOverBlocked++
				case mc != nil && (!slices.Contains(mc.buttons, action) || (confirmed && !mc.confirmable[action])):
					expectAccept = false
					if confirmed {
						forgedConfirmBlocked++
					}
				case fid != "" && func() bool { _, ok := mSeenFrames[fid]; return ok }():
					expectAccept = false
					dupFramesBlocked++
				}

				b.press(context.Background(), queuedPress{
					c:       rec.c,
					gen:     gen,
					frameID: fid,
					p:       api.CardPress{Card: rec.cardID, User: user, Button: button},
				})

				afterHub := len(hub.presses())
				gotAccept := afterHub == beforeHub+1
				if gotAccept != expectAccept {
					t.Fatalf("seed=%v step=%d: press accept mismatch got=%v want=%v (card=%s gen=%d/%d user=%s/%s btn=%s fid=%s mc=%+v)",
						seed, step, gotAccept, expectAccept, rec.cardID, gen, curGen, user, curOwner, button, fid, mc)
				}
				if gotAccept {
					if fid != "" {
						addModelFrame(fid)
					}
					if mc == nil {
						addModelCard(rec.cardID, nil)
						mc = mCards[rec.cardID]
					}
					switch respStatus {
					case wire.ChannelPressStatusConfirm:
						mc.confirmable[action] = true
						confirmSteps++
					case wire.ChannelPressStatusAnswered, wire.ChannelPressStatusOver:
						mc.over = true
						if confirmed {
							confirmedAnswered++
						}
						if len(f.Card(rec.cardID).Buttons()) != 0 {
							t.Fatalf("seed=%v step=%d: ended card %s still shows buttons", seed, step, rec.cardID)
						}
					}
				}

			case op < 18: // Edit a card to end it
				if curOwner == "" || len(mCardOrder) == 0 {
					continue
				}
				cid := mCardOrder[rng.IntN(len(mCardOrder))]
				if err := b.Edit(context.Background(), wire.ChannelEditParams{Contribution: ID, MessageID: cid, Text: "Ended"}); err != nil {
					t.Fatalf("seed=%v step=%d: Edit(%s) failed: %v", seed, step, cid, err)
				}
				mCards[cid].over = true
				editsEnded++
				if len(f.Card(cid).Buttons()) != 0 {
					t.Fatalf("seed=%v step=%d: edited card %s still has buttons", seed, step, cid)
				}

			case op == 18: // Logout
				if err := b.Logout(context.Background()); err != nil {
					t.Fatalf("seed=%v step=%d: Logout failed: %v", seed, step, err)
				}
				b.mu.Lock()
				newGen := b.sessionGen
				b.mu.Unlock()
				resetModel(newGen, "")
				logouts++

			default: // Rebind (same or new owner)
				nextOwner := ownerID
				if rng.IntN(2) == 0 {
					nextOwner = "staff-owner-2"
				}
				newGen := bind(nextOwner)
				resetModel(newGen, nextOwner)
				rebinds++
			}

			// Global structural invariants after every quiescent step.
			b.mu.Lock()
			if len(b.cards) != len(b.cardOrder) {
				b.mu.Unlock()
				t.Fatalf("seed=%v step=%d: cards=%d != cardOrder=%d", seed, step, len(b.cards), len(b.cardOrder))
			}
			if len(b.cards) > cardsMost {
				b.mu.Unlock()
				t.Fatalf("seed=%v step=%d: cards=%d exceeds cardsMost=%d", seed, step, len(b.cards), cardsMost)
			}
			if len(b.seenPresses) != len(b.seenPressOrder) || len(b.seenPresses) > maxSeen {
				b.mu.Unlock()
				t.Fatalf("seed=%v step=%d: seenPresses=%d seenPressOrder=%d", seed, step, len(b.seenPresses), len(b.seenPressOrder))
			}
			for id, card := range b.cards {
				if card.refs != 0 {
					b.mu.Unlock()
					t.Fatalf("seed=%v step=%d: card %s leaked refcount %d", seed, step, id, card.refs)
				}
			}
			if curOwner == "" {
				if len(b.cards) != 0 || len(b.seenPresses) != 0 || b.client != nil || b.live || !b.last.IsZero() {
					b.mu.Unlock()
					t.Fatalf("seed=%v step=%d: logged-out bot retained state", seed, step)
				}
			}
			b.mu.Unlock()
		}
	}

	// Anti-vacuity gate: every modeled state transition must have been exercised.
	if cardsCreated == 0 || confirmSteps == 0 || confirmedAnswered == 0 ||
		forgedConfirmBlocked == 0 || dupFramesBlocked == 0 || staleGenBlocked == 0 ||
		nonOwnerBlocked == 0 || editsEnded == 0 || postOverBlocked == 0 ||
		logouts == 0 || rebinds == 0 || evictions == 0 {
		t.Fatalf("vacuous property test coverage: cards=%d confirm=%d confirmedAns=%d forgedConfirm=%d dupFrame=%d staleGen=%d nonOwner=%d edits=%d postOver=%d logouts=%d rebinds=%d evictions=%d",
			cardsCreated, confirmSteps, confirmedAnswered, forgedConfirmBlocked, dupFramesBlocked,
			staleGenBlocked, nonOwnerBlocked, editsEnded, postOverBlocked, logouts, rebinds, evictions)
	}
}

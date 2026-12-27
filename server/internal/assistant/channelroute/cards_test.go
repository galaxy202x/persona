package channelroute

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/rpc"
)

// app is the hub's channels app: it records the calls and fails those whose number is in fail.
type app struct {
	calls []string // "method params"
	fail  map[int]error
}

func (a *app) call(_ context.Context, method string, params, result any) error {
	raw, _ := json.Marshal(params)
	a.calls = append(a.calls, method+" "+string(raw))
	if err := a.fail[len(a.calls)]; err != nil {
		return err
	}
	if result != nil {
		return json.Unmarshal(fmt.Appendf(nil, `{"message_id":"m%d"}`, len(a.calls)), result)
	}
	return nil
}

func TestSendCard(t *testing.T) {
	view := channel.View{ID: "bot", Capabilities: channel.Capabilities{MaxText: 20}}
	ask := &wire.ChannelAsk{Token: "tok", Actions: []wire.MessagingAction{{ID: "allow", Title: "Allow"}}}
	a := &app{}
	id, err := SendCard(t.Context(), a.call, view, "ask:1", "Go on?", "m0", ask)
	if err != nil || id != "m1" || len(a.calls) != 1 {
		t.Fatalf("sent %q, %v: %q", id, err, a.calls)
	}
	if call := a.calls[0]; !strings.HasPrefix(call, `channels.send {"channel":"bot","ref":"ask:1","text":"Go on?","kind":"ask","reply_to":"m0"`) || !strings.Contains(call, `"token":"tok"`) {
		t.Errorf("sent %s", call)
	}
	// More than one message: nothing is sent, so that the question can go in text without a part of it being there twice.
	a = &app{}
	if id, err := SendCard(t.Context(), a.call, view, "ask:1", "The first line\nThe second line", "m0", ask); !errors.Is(err, channel.ErrNoButtons) || id != "" || len(a.calls) != 0 {
		t.Errorf("a long question: %q, %v, sent %q", id, err, a.calls)
	}
	away := errors.New("away")
	for name, c := range map[string]struct{ err, want error }{
		"no buttons": {&rpc.Error{Code: "no_buttons"}, channel.ErrNoButtons},
		"another":    {away, away},
	} {
		a := &app{fail: map[int]error{1: c.err}}
		if _, err := SendCard(t.Context(), a.call, view, "ask:1", "Short", "", ask); !errors.Is(err, c.want) || len(a.calls) != 1 {
			t.Errorf("%s: %v after %d calls", name, err, len(a.calls))
		}
	}
}

func TestEditCard(t *testing.T) {
	var logged []string
	logf := func(f string, args ...any) { logged = append(logged, fmt.Sprintf(f, args...)) }
	a := &app{fail: map[int]error{2: errors.New("away")}}
	EditCard(a.call, logf, "bot", "m1", "Allowed")
	if len(a.calls) != 1 || a.calls[0] != `channels.edit {"channel":"bot","message_id":"m1","text":"Allowed"}` || len(logged) != 0 {
		t.Errorf("edited with %q, logged %q", a.calls, logged)
	}
	EditCard(a.call, logf, "bot", "m1", "Allowed")
	if len(logged) != 1 || strings.Contains(logged[0], "Allowed") {
		t.Errorf("logged %q", logged)
	}
}

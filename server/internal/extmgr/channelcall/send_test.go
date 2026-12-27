package channelcall

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/rpc"
)

// failing is a program that fails its first calls with err; it notes when each came and with what.
type failing struct {
	left  int
	err   error
	start time.Time
	at    []time.Duration
	got   []any
}

func (f *failing) call(_ context.Context, method string, params, result any) error {
	f.at, f.got = append(f.at, time.Since(f.start)), append(f.got, params)
	if f.left--; f.left >= 0 {
		return Failure(f.err)
	}
	if out, ok := result.(*channel.SendResult); ok && method == channel.MSend {
		out.MessageID = "m1"
	}
	return nil
}

var (
	ask     = &wire.ChannelAsk{Token: "t", Actions: []wire.MessagingAction{{ID: "allow", Title: "Allow"}}}
	buttons = channel.Capabilities{Asks: channel.AsksButtons, ImagesOut: true, MaxText: 10}
)

// A send that fails goes again after 1, 2 and 4 s with the same ref; a question with buttons goes once, whatever its call
// says, and so does one the program has nowhere to send to.
func TestSendAgain(t *testing.T) {
	for name, c := range map[string]struct {
		fails int
		err   error
		ask   *wire.ChannelAsk
		want  []time.Duration
		is    error
	}{
		"at once":           {want: []time.Duration{0}},
		"the third time":    {fails: 2, err: errors.New("timeout"), want: []time.Duration{0, time.Second, 3 * time.Second}},
		"never":             {fails: 9, err: rpc.ErrClosed, want: []time.Duration{0, time.Second, 3 * time.Second, 7 * time.Second}, is: rpc.ErrClosed},
		"nowhere to send":   {fails: 9, err: &rpc.Error{Code: channel.CodeCannotSend}, want: []time.Duration{0}, is: ErrCannotSend},
		"buttons, in doubt": {fails: 9, err: rpc.ErrClosed, ask: ask, want: []time.Duration{0}, is: rpc.ErrClosed},
		"buttons":           {ask: ask, want: []time.Duration{0}},
	} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				f := &failing{left: c.fails, err: c.err, start: time.Now()}
				out, err := Send(t.Context(), f.call, buttons, channel.SendParams{Contribution: "x", Ref: "r", Text: "x", Ask: c.ask})
				if !errors.Is(err, c.is) || (out.MessageID == "m1") != (c.is == nil) || !slices.Equal(f.at, c.want) {
					t.Fatalf("%+v, %v, called at %v", out, err, f.at)
				}
				for _, p := range f.got {
					if p := p.(channel.SendParams); p.Ref != "r" || p.Contribution != "" || p.Ask != c.ask {
						t.Errorf("sent %+v", p)
					}
				}
			})
		})
	}
}

// A channel gets only what it says it takes (#11986 for pictures).
func TestSendGivesWhatTheChannelTakes(t *testing.T) {
	p := channel.SendParams{Ref: "r", Text: "look", Images: []channel.Blob{{MIME: "image/png"}}, Ask: ask}
	for _, caps := range []channel.Capabilities{{Asks: channel.AsksText}, {Asks: channel.AsksText, ImagesOut: true}, {Asks: channel.AsksButtons}, buttons} {
		f := &failing{}
		if _, err := Send(t.Context(), f.call, caps, p); err != nil {
			t.Fatal(err)
		}
		if got := f.got[0].(channel.SendParams); (len(got.Images) == 1) != caps.ImagesOut || (got.Ask != nil) != (caps.Asks == channel.AsksButtons) || got.Text != "look" {
			t.Errorf("%+v got %+v", caps, got)
		}
	}
}

// The end of a question goes again until the program has it, cut to what the channel takes.
func TestEdit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		raw := json.RawMessage(`{"channel":"examplechat","message_id":"m1","text":"Allowed on the phone"}`)
		f := &failing{left: 1, err: errors.New("timeout"), start: time.Now()}
		if err := Edit(t.Context(), f.call, buttons, raw); err != nil || !slices.Equal(f.at, []time.Duration{0, time.Second}) {
			t.Fatalf("%v, called at %v", err, f.at)
		}
		if got := f.got[1].(channel.EditParams); got.MessageID != "m1" || got.Contribution != "" || got.Text != channel.Clip("Allowed on the phone", 10) {
			t.Errorf("edited %+v", got)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 1500*time.Millisecond)
		defer cancel()
		f = &failing{left: 9, err: errors.New("timeout"), start: time.Now()}
		if err := Edit(ctx, f.call, buttons, raw); !errors.Is(err, context.DeadlineExceeded) || len(f.at) != 2 {
			t.Errorf("given up: %v after %v", err, f.at)
		}
		if Edit(t.Context(), f.call, buttons, json.RawMessage(`[]`)) == nil {
			t.Error("params that do not read were taken")
		}
	})
}

func TestFailure(t *testing.T) {
	other := &rpc.Error{Code: channel.CodeNoButtons, Message: "no"}
	for _, c := range []struct {
		err, is error
		says    string
	}{
		{channel.ErrCannotSend, ErrCannotSend, "cannot send yet"},
		{fmt.Errorf("%w: say hello first", channel.ErrCannotSend), ErrCannotSend, "nowhere to send to yet: say hello first"},
		{&rpc.Error{Code: channel.CodeCannotSend, Message: " say hello first "}, ErrCannotSend, "say hello first"},
		{&rpc.Error{Code: channel.CodeCannotSend}, ErrCannotSend, "cannot send yet"},
		{other, other, other.Error()},
	} {
		if got := Failure(c.err); !errors.Is(got, c.is) || got.Error() != c.says {
			t.Errorf("%v means %v", c.err, got)
		}
	}
	if Failure(nil) != nil {
		t.Error("no failure became one")
	}
}

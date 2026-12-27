// Package channelcall is what the hub and the program of a channel an extension contributes say to each other about a
// message: sending one, changing the message of a question that is over, and the owner's press of a button.
//
//persona:layer application
package channelcall

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/rpc"
)

// tries: a call that fails (not ErrCannotSend) goes again after 1, 2, 4 s, with the same ref.
var tries = [...]time.Duration{time.Second, 2 * time.Second, 4 * time.Second}

// ErrCannotSend: the channel has nowhere to send to yet (WeChat before the owner's first message).
var ErrCannotSend = errors.New("cannot send yet")

type cannotSendError struct{ msg string }

func (e cannotSendError) Error() string {
	if e.msg != "" {
		return e.msg
	}
	return ErrCannotSend.Error()
}

func (e cannotSendError) Unwrap() error { return ErrCannotSend }

// Failure is what a failed call of a channel's program means: ErrCannotSend in the program's words where it said so, else
// err itself.
func Failure(err error) error {
	var re *rpc.Error
	switch {
	case errors.Is(err, channel.ErrCannotSend):
		msg := strings.TrimSpace(err.Error())
		if msg == channel.ErrCannotSend.Error() {
			msg = ""
		}
		return cannotSendError{msg: msg}
	case errors.As(err, &re) && re.Code == channel.CodeCannotSend:
		return cannotSendError{msg: strings.TrimSpace(re.Message)}
	}
	return err
}

// Program calls a method of a channel's program; its errors are Failure's.
type Program func(ctx context.Context, method string, params, result any) error

// Send sends one piece to the owner of a channel that can do caps, again on a failure with the same ref. A question with
// buttons goes once: it may be there although the call failed, and a second one would ask twice.
func Send(ctx context.Context, program Program, caps channel.Capabilities, p channel.SendParams) (channel.SendResult, error) {
	if !caps.ImagesOut {
		p.Images = nil // only a channel that says it sends pictures gets them (#11986)
	}
	if caps.Asks != channel.AsksButtons {
		p.Ask = nil
	}
	p.Contribution = ""
	var out channel.SendResult
	err := repeat(ctx, p.Ask == nil, func() error {
		out = channel.SendResult{}
		return program(ctx, channel.MSend, p, &out)
	})
	return out, err
}

// Edit replaces the text of a message sent before and takes its buttons off (channels.edit's params): again on a failure,
// since the same edit twice changes nothing.
func Edit(ctx context.Context, program Program, caps channel.Capabilities, params json.RawMessage) error {
	var p channel.EditParams
	if err := json.Unmarshal(params, &p); err != nil {
		return err
	}
	p.Contribution = ""
	if caps.MaxText > 0 {
		p.Text = channel.Clip(p.Text, caps.MaxText)
	}
	return repeat(ctx, true, func() error { return program(ctx, channel.MEdit, p, nil) })
}

// repeat does do, and with again does it once more after each of tries while it fails.
func repeat(ctx context.Context, again bool, do func() error) error {
	for attempt := 0; ; attempt++ {
		err := do()
		if err == nil || !again || errors.Is(err, ErrCannotSend) || attempt >= len(tries) {
			return err
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(tries[attempt]):
		}
	}
}

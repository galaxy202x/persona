package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/channelcall"
	"github.com/nwverse/persona/server/internal/extmgr/guestdm"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// The channels plugins contribute (the channel extension point, docs/extensions/channels.md "Contributing a channel"),
// the hub's part: the program talks to its chat app — it hands the hub the owner's messages (channel.receive), which go
// to the assistant (channels.receive), and sends what the assistant gives it (channels.send → channel.send). Commands,
// where a message goes, the turn, what is asked in text, pushes and the sync mirror are the assistant's.

// extensionCall calls channel id's program.
func (h *Manager) extensionCall(ctx context.Context, id, method string, params, out any) error {
	if call := h.channels.call; call != nil { // tests: a program of their own
		return channelcall.Failure(call(ctx, id, method, params, out))
	}
	pc, ok := h.extensionChannel(id)
	if !ok || h.extensions == nil {
		return fmt.Errorf("no channel %s", id)
	}
	hp := h.extensions.get(pc.extension.Record.ID)
	if hp == nil || hp.proc == nil {
		return errors.New(i18n.T(h.botLang(ctx), "hub-channels_extension.not_running", i18n.Args{"name": pc.item.Name}))
	}
	p, err := extension.Targeted(params, id)
	if err != nil {
		return err
	}
	return channelcall.Failure(hp.proc.Call(ctx, channel.InPlugin(method), p, out))
}

// channelProgram calls channel id's program for channelcall.
func (h *Manager) channelProgram(id string) channelcall.Program {
	return func(ctx context.Context, method string, params, result any) error {
		return h.extensionCall(ctx, id, method, params, result)
	}
}

// channelSendPiece sends one piece to channel id's owner (channels.send), retrying the same ref on failure. card is the tone card a mention channel's ledger row names.
func (h *Manager) channelSendPiece(ctx context.Context, id string, p channel.SendParams, card proto.ToneCardRef) (channel.SendResult, error) {
	if p.ReplyTo != "" {
		resolved, err := h.guestDM.ResolveReply(p.ReplyTo, id)
		if err != nil {
			return channel.SendResult{}, err
		}
		id = resolved
	}
	pc, ok := h.extensionChannel(id)
	if !ok && h.channels.call == nil {
		return channel.SendResult{}, fmt.Errorf("no channel %s", id)
	}
	out, err := channelcall.Send(ctx, h.channelProgram(id), pc.item.Capabilities, p)
	if errors.Is(err, channelcall.ErrCannotSend) {
		return out, &rpc.Error{Code: assistantwire.CodeCannotSend, Message: err.Error()}
	}
	if err == nil && ok && pc.item.Kind == channel.KindMention {
		h.recordMentionSent(ctx, pc, p, out, card) // a mention channel answers as the owner (#28305)
	}
	return out, err
}

// handPress hands the owner's press of a button to the assistant (channelcall.Hand).
func (h *Manager) handPress(p assistantwire.ChannelPress, out *wire.ChannelPressResult) (undelivered, inDoubt bool, err error) {
	if err = h.callAssistantWaiting(assistantwire.MethodChannelPress, p, out, time.Now().Add(channelcall.PressWait), channelcall.PressWait); err != nil {
		h.logf("channels: %s: hand the press to the assistant: %v", p.Channel, err)
	}
	return assistantCallNotDelivered(err), assistantCallInDoubt(err), err
}

// channelTell sends a line to channel id's owner, logging a failure (never the text): what the hub says itself.
func (h *Manager) channelTell(ctx context.Context, id, replyTo, text, kind string) {
	if _, err := h.channelSendPiece(ctx, id, channel.SendParams{Ref: "hub-" + randomHex(8), Text: text, Kind: kind, ReplyTo: replyTo}, proto.ToneCardRef{}); err != nil {
		h.logf("channels: %s: send: %v", id, err)
	}
}

// extensionChannelCall answers a plugin's calls in the channel namespace (extensions.go): method without it.
func (h *Manager) extensionChannelCall(extensionID, method string, params json.RawMessage) (any, error) {
	id := contributionOf(params)
	p := h.extensions.reg.Get(extensionID)
	if p == nil {
		return nil, &rpc.Error{Code: extension.CodeNoContribution, Message: "no plugin " + extensionID}
	}
	items := p.Manifest.Channels()
	if id == "" && len(items) == 1 {
		id = items[0].ID
	}
	i := slices.IndexFunc(items, func(it channel.Item) bool { return it.ID == id })
	if i < 0 {
		return nil, &rpc.Error{Code: extension.CodeNoContribution, Message: "no channel " + id}
	}
	switch method {
	case channel.MReceive:
		var envelope struct {
			Message json.RawMessage `json:"message"`
		}
		if err := json.Unmarshal(params, &envelope); err != nil {
			return nil, err
		}
		identity, err := guestdm.ClassifyMessage(envelope.Message)
		if err != nil {
			return nil, err
		}
		switch identity {
		case guestdm.IdentityGuest:
			handled, err := h.guestDM.Receive(context.Background(), guestHost{h: h, extension: p, channelID: id}, id, envelope.Message)
			if err != nil {
				return nil, err
			}
			if !handled { // no policy assembled for this contribution: refuse and end before owner receive
				return nil, &rpc.Error{Code: assistantwire.CodeGuestIgnored, Message: "visitor messages are not accepted for this channel"}
			}
			return struct{}{}, nil
		case guestdm.IdentityInvalid:
			return nil, &rpc.Error{Code: assistantwire.CodeGuestIgnored, Message: "invalid visitor identity"}
		}
		var in channel.ReceiveParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, err
		}
		if strings.TrimSpace(in.Message.ID) == "" {
			return nil, errors.New("a message without an id")
		}
		in.Message.ChatKind = in.Message.ChatKind.Known()
		if err := h.channelReceive(id, in.Message); err != nil {
			return nil, err
		}
		return struct{}{}, nil
	case channel.MPress:
		return channelcall.Press(items[i], params, &h.chans.in.actions, h.handPress, h.userLang())
	case channel.MStatus:
		var in channel.StatusParams
		if err := json.Unmarshal(params, &in); err != nil {
			return nil, err
		}
		c := &h.channels
		c.mu.Lock()
		if c.statuses == nil {
			c.statuses = map[string]*channel.StatusParams{}
		}
		c.statuses[id] = &in
		c.mu.Unlock()
		return struct{}{}, nil
	}
	return nil, &rpc.Error{Code: extension.CodeUnknownMethod, Message: "unknown method channel." + method}
}

// channelStatus is what a channel without a connector last said of itself (nil before it said anything).
func (h *Manager) channelStatus(id string) *channel.StatusParams {
	c := &h.channels
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.statuses[id]
}

// channelMessageMost is the most a channel's message brings for the assistant, its pictures and files together: the
// bus carries a message of at most 64 MiB, the data as base64 in it.
const channelMessageMost = 40 << 20

// channelReceive waits for the assistant's admission receipt before replying to
// the plugin. The assistant delivers the committed message in the background.
func (h *Manager) channelReceive(id string, m channel.Message) error {
	total := 0
	keep := func(kind string) func(channel.Blob) bool {
		return func(b channel.Blob) bool {
			if total+len(b.Data) <= channelMessageMost {
				total += len(b.Data)
				return false
			}
			m.Unsupported = append(m.Unsupported, kind+"「"+firstNonEmpty(b.Name, "未命名")+"」（太大）")
			return true
		}
	}
	m.Images = slices.DeleteFunc(m.Images, keep("图片"))
	m.Files = slices.DeleteFunc(m.Files, keep("文件"))
	raw, err := json.Marshal(m)
	if err != nil {
		return err
	}
	// The owner wrote it (the channel's program only hands over the owner's): what it answers, it answers once, in
	// this channel, and only a card the channel takes a typed answer for.
	action := h.chans.in.actions.Message(id, channel.TypedAnswerKinds...)
	err = h.toAssistant(assistantwire.MethodChannelReceive, assistantwire.ChannelReceive{Channel: id, Message: raw, Action: action})
	if err == nil {
		return nil
	}
	if !errors.Is(err, errAssistantOffline) {
		h.logf("channels: %s: hand the message to the assistant: %v", id, err)
	}
	if h.claimOfflineNote(id + "-" + m.ID) {
		// The plugin can finish the request before it has to handle channel.send.
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
			defer cancel()
			h.channelTell(ctx, id, m.ID, i18n.T(h.userLang(), "hub-channels_extension.not_sent",
				i18n.Args{"error": clip(oneLine(err.Error()), 200)}), channel.OutNote)
		}()
	}
	if errors.Is(err, errAssistantOffline) {
		return &rpc.Error{Code: assistantwire.CodeTryAgain, Message: err.Error()}
	}
	return err
}

// claimOfflineNote: the first time the hub tells the owner about this message (a chat app delivers some again).
func (h *Manager) claimOfflineNote(key string) bool {
	b := &h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	if slices.Contains(b.seen, key) {
		return false
	}
	b.seen = append(b.seen, key)
	if len(b.seen) > botSeenKeep {
		b.seen = b.seen[len(b.seen)-botSeenKeep:]
	}
	return true
}

type guestHost struct {
	h         *Manager
	extension *extension.Extension
	channelID string
}

func (h *Manager) guestHostForRequest(requestID string) (guestHost, error) {
	channelID, err := h.guestDM.ResolveCallback(requestID)
	if err != nil {
		return guestHost{}, err
	}
	pc, found := h.extensionChannel(channelID)
	if !found {
		return guestHost{}, errors.New("guest channel is not installed")
	}
	return guestHost{h: h, extension: pc.extension, channelID: channelID}, nil
}

func (h guestHost) ConfigRaw() json.RawMessage {
	if h.extension == nil || h.h.extensions == nil || h.h.extensions.reg == nil {
		return nil
	}
	return h.h.extensions.reg.Config(h.extension)
}

func (h guestHost) Audit(action, reason string, fields map[string]any) {
	if fields == nil {
		fields = map[string]any{}
	}
	if reason != "" {
		fields["reason"] = reason
	}
	h.h.audit(context.Background(), h.channelID, h.channelID+"_dm_"+action, "", fields)
}

func (h guestHost) CallAssistant(ctx context.Context, turn assistantwire.LarkxDMGuestTurn) error {
	method := assistantwire.MethodLarkxDMGuest
	if turn.Guarded {
		method = assistantwire.MethodGuardedGuest
	}
	return h.h.callAssistantWaitingCtx(ctx, method, turn, nil, time.Now().Add(20*time.Second), 20*time.Second)
}

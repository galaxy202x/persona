package tgbot

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	doneMost     = 256
	sendDeadline = 2 * time.Minute
)

// Program constructs the ext.Program for the Telegram Bot extension.
func Program(version string) ext.Program { return (&program{}).serve(version) }

func (p *program) serve(version string) ext.Program {
	return ext.Program{
		ID:      ExtID,
		Version: version,
		Init:    p.init,
		Namespaces: map[string]ext.Handler{
			ext.ConnectorNamespace: p.connector,
			ext.ChannelNamespace:   p.channel,
		},
	}
}

type program struct {
	options func(*Options)

	mu   sync.Mutex
	bot  *Bot
	sent sentRefs
}

func (p *program) init(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
	if in == nil {
		return nil, errors.New("missing initialize parameters")
	}
	if hub == nil {
		return nil, errors.New("missing hub handle")
	}
	if ctx == nil {
		ctx = context.Background()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.bot == nil {
		opt := Options{Hub: channelHub{hub}, Lang: in.Hub.Locale, Buttons: Channel().Capabilities.Asks == "buttons"}
		if p.options != nil {
			p.options(&opt)
		}
		p.bot = New(opt, hubSecrets{hub})
		go p.bot.Run(ctx)
	}
	return map[string]any{"connectors": []wire.ConnectorItem{Item()}}, nil
}

type contributionParam struct {
	Contribution string `json:"contribution"`
}

func decodeParams(raw json.RawMessage, dst any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil
	}
	if trimmed[0] != '{' {
		return errors.New("params must be a JSON object")
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	if err := dec.Decode(dst); err != nil {
		return err
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF {
		return errors.New("trailing data in params")
	}
	return nil
}

func (p *program) theBot() (*Bot, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.bot == nil {
		return nil, &ext.Error{Code: wire.ErrorCodeNotInitialized, Message: "not initialized"}
	}
	return p.bot, nil
}

func (p *program) connector(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var cp contributionParam
	if err := decodeParams(params, &cp); err != nil {
		return nil, err
	}
	if cp.Contribution != "" && cp.Contribution != ID {
		return nil, ext.NoContribution(cp.Contribution)
	}
	b, err := p.theBot()
	if err != nil {
		return nil, err
	}
	switch method {
	case "manifest":
		return wire.ConnectorManifest{Protocol: 2, ID: ID, Name: Name, Capabilities: Capabilities}, nil
	case "status":
		return b.Status(ctx), nil
	case "login.step":
		var lp wire.ConnectorLoginParams
		if err := decodeParams(params, &lp); err != nil {
			return nil, err
		}
		return b.LoginStep(ctx, lp.Step, lp.Values)
	case "logout":
		return ext.Empty{}, b.Logout(ctx)
	case "tools.list", "actions.list":
		return wire.ConnectorTools{}, nil
	}
	if c, ok := wire.Calls[ext.ConnectorNamespace+"."+method]; ok && c.From == "hub" {
		return nil, &ext.Error{Code: wire.ErrorCodeNoCapability, Message: fmt.Sprintf("%s has no %s", Name, method)}
	}
	return nil, ext.UnknownMethod(ext.ConnectorNamespace + "." + method)
}

func (p *program) channel(ctx context.Context, method string, params json.RawMessage) (any, error) {
	var cp contributionParam
	if err := decodeParams(params, &cp); err != nil {
		return nil, err
	}
	if cp.Contribution != "" && cp.Contribution != ID {
		return nil, &ext.Error{Code: wire.ErrorCodeNoContribution, Message: "no channel " + cp.Contribution}
	}
	b, err := p.theBot()
	if err != nil {
		return nil, err
	}
	switch method {
	case "send":
		var sp wire.ChannelSendParams
		if err := decodeParams(params, &sp); err != nil {
			return nil, err
		}
		ref := strings.TrimSpace(sp.Ref)
		if ref == "" {
			return nil, errors.New("channel.send without a ref")
		}
		sendCtx, cancel := context.WithTimeout(ctx, sendDeadline)
		defer cancel()
		if err := b.load(sendCtx); err != nil {
			if sendCtx.Err() != nil {
				return nil, sendCtx.Err()
			}
			return nil, errors.New(t(b.lang(), "chat.send_failed"))
		}
		gen := b.sendGeneration()
		res, err := p.sent.do(sendCtx, ref, sendKey(gen, sp), func() (wire.ChannelSendResult, error) {
			return b.sendIn(sendCtx, gen, sp)
		})
		switch {
		case errors.Is(err, errCannotSend), errors.Is(err, errRebound):
			return nil, ext.CannotSend(err.Error())
		case errors.Is(err, errNoButtons):
			return nil, ext.NoButtons(err.Error())
		case err != nil && b.sendGeneration() != gen:
			log.Printf("telegram-bot: send ref=%q failed after binding changed: %v", ref, err)
			return nil, ext.CannotSend(errRebound.Error())
		case errors.Is(err, errStillSending):
			log.Printf("telegram-bot: send ref=%q timed out waiting for earlier send", ref)
			return nil, errors.New(t(b.lang(), "chat.send_failed"))
		}
		return res, err
	case "edit":
		var ep wire.ChannelEditParams
		if err := decodeParams(params, &ep); err != nil {
			return nil, err
		}
		if err := b.Edit(ctx, ep); errors.Is(err, errCannotSend) {
			return nil, ext.CannotSend(err.Error())
		} else if err != nil {
			return nil, err
		}
		return ext.Empty{}, nil
	case "typing":
		var tp wire.ChannelTypingParams
		if err := decodeParams(params, &tp); err != nil {
			return nil, err
		}
		return ext.Empty{}, b.Typing(ctx, tp.On)
	}
	return nil, ext.UnknownMethod("channel." + method)
}

type channelHub struct{ hub *ext.Hub }

func (c channelHub) Receive(ctx context.Context, m wire.ChannelMessage) error {
	return c.hub.ChannelReceive(ctx, ID, m)
}

func (c channelHub) Press(ctx context.Context, p wire.ChannelPressParams) (wire.ChannelPressResult, error) {
	p.Contribution = ID
	return c.hub.ChannelPress(ctx, p)
}

type hubSecrets struct{ hub *ext.Hub }

func (s hubSecrets) Load(ctx context.Context) ([]byte, error) { return s.hub.LoadSecret(ctx, ID) }
func (s hubSecrets) Save(ctx context.Context, data []byte) error {
	return s.hub.SaveSecret(ctx, ID, data)
}
func (s hubSecrets) Delete(ctx context.Context) error { return s.hub.DeleteSecret(ctx, ID) }

type sentRefs struct {
	mu      sync.Mutex
	sent    map[string]*sentRef
	order   []string
	waiting func(ref string)
}

type sentRef struct {
	key  string
	done chan struct{}
	res  wire.ChannelSendResult
	err  error
}

var errStillSending = errors.New("an earlier send of the ref is still running")

func (r *sentRefs) do(ctx context.Context, ref, key string, send func() (wire.ChannelSendResult, error)) (wire.ChannelSendResult, error) {
	r.mu.Lock()
	for {
		if r.sent == nil {
			r.sent = map[string]*sentRef{}
		}
		e := r.sent[ref]
		if e == nil {
			break
		}
		done := e.done
		same := e.key == key
		select {
		case <-done:
			if same && e.err == nil {
				res := e.res
				r.mu.Unlock()
				return res, nil
			}
			delete(r.sent, ref)
			if i := indexOf(r.order, ref); i >= 0 {
				r.order = append(r.order[:i], r.order[i+1:]...)
			}
			continue
		default:
		}
		waiting := r.waiting
		r.mu.Unlock()
		if waiting != nil {
			waiting(ref)
		}
		select {
		case <-done:
		case <-ctx.Done():
			return wire.ChannelSendResult{}, errStillSending
		}
		if same && e.err == nil {
			return e.res, nil
		}
		r.mu.Lock()
		if r.sent[ref] == e {
			delete(r.sent, ref)
			if i := indexOf(r.order, ref); i >= 0 {
				r.order = append(r.order[:i], r.order[i+1:]...)
			}
		}
	}
	e := &sentRef{key: key, done: make(chan struct{})}
	r.sent[ref] = e
	r.mu.Unlock()

	var (
		res      wire.ChannelSendResult
		err      error
		finished bool
	)
	defer func() {
		if !finished {
			r.mu.Lock()
			e.err = errors.New("send aborted")
			if r.sent[ref] == e {
				delete(r.sent, ref)
			}
			close(e.done)
			r.mu.Unlock()
		}
	}()
	res, err = send()

	r.mu.Lock()
	e.res, e.err = res, err
	finished = true
	if err == nil {
		r.order = append(r.order, ref)
		for len(r.order) > doneMost {
			old := r.order[0]
			r.order = r.order[1:]
			if cur := r.sent[old]; cur != nil && cur != e && cur.err == nil {
				select {
				case <-cur.done:
					delete(r.sent, old)
				default:
				}
			}
		}
	} else if r.sent[ref] == e {
		delete(r.sent, ref)
	}
	close(e.done)
	r.mu.Unlock()
	return res, err
}

func indexOf(s []string, target string) int {
	for i, v := range s {
		if v == target {
			return i
		}
	}
	return -1
}

func writeLenField(h io.Writer, s string) {
	_, _ = io.WriteString(h, strconv.Itoa(len(s)))
	_, _ = h.Write([]byte{':'})
	_, _ = io.WriteString(h, s)
	_, _ = h.Write([]byte{0})
}

func sendKey(gen uint64, p wire.ChannelSendParams) string {
	h := sha256.New()
	writeLenField(h, strconv.FormatUint(gen, 10))
	writeLenField(h, p.Kind)
	writeLenField(h, p.ReplyTo)
	writeLenField(h, p.Text)
	writeLenField(h, strconv.Itoa(len(p.Images)))
	for _, img := range p.Images {
		writeLenField(h, img.Name)
		writeLenField(h, img.Mime)
		writeLenField(h, img.Data)
	}
	if p.Ask != nil {
		ask, _ := json.Marshal(p.Ask)
		writeLenField(h, string(ask))
	}
	return hex.EncodeToString(h.Sum(nil))
}

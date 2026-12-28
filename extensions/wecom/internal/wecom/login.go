package wecom

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math/big"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/wecom/internal/wecom/api"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Binding is the connector's sign-in, two steps: the robot's BotID and long-connection Secret (checked by subscribing
// once), then a pairing code the app shows (a device_code step, asked again every pairInterval) that the owner sends
// the robot in a one-to-one chat. Whoever sends it is the owner; new credentials always pair again.

const (
	stepCreds    = "creds"
	stepPair     = "pair"
	pairInterval = 3
	pairFor      = 10 * time.Minute
	pairTries    = 5
)

// pairing is the pairing under way; only in memory (a restart starts over with a new code).
type pairing struct {
	code    string
	expires time.Time
	wrong   int
}

func randomCode() string {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		panic(err)
	}
	return fmt.Sprintf("%06d", n.Int64())
}

func (b *Bot) LoginStep(ctx context.Context, step string, values map[string]string) (wire.ConnectorPrompt, error) {
	b.mu.Lock()
	authGen := b.authGen
	b.mu.Unlock()
	if err := b.load(ctx); err != nil {
		return wire.ConnectorPrompt{}, err
	}
	l := b.lang()
	switch step {
	case stepCreds:
		id, secret := strings.TrimSpace(values["bot_id"]), strings.TrimSpace(values["secret"])
		if id == "" || secret == "" {
			return credsPrompt(l, t(l, "login.creds_missing")), nil
		}
		if b.authChanged(authGen) {
			return wire.ConnectorPrompt{}, errors.New(t(l, "login.canceled"))
		}
		// WeCom keeps one connection per robot: the check must not compete with the robot's own connection (it
		// would close it), so that one is ended first and started again after the check
		b.pause(ctx)
		paused := true
		defer func() {
			if !paused {
				return
			}
			b.mu.Lock()
			resumed := b.unpauseLocked()
			b.mu.Unlock()
			if resumed {
				b.kick()
			}
		}()
		if b.authChanged(authGen) {
			return wire.ConnectorPrompt{}, errors.New(t(l, "login.canceled"))
		}
		if err := ctx.Err(); err != nil {
			return wire.ConnectorPrompt{}, err
		}
		c, err := b.opt.NewClient(id, secret)
		if err == nil {
			err = c.Subscribe(ctx)
		}
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				return wire.ConnectorPrompt{}, ctxErr
			}
			return credsPrompt(l, t(l, "login.creds_refused", "error", api.ErrText(err))), nil
		}
		b.secretsMu.Lock()
		defer b.secretsMu.Unlock()
		if err := ctx.Err(); err != nil {
			return wire.ConnectorPrompt{}, err
		}
		b.mu.Lock()
		if b.authGen != authGen {
			b.mu.Unlock()
			return wire.ConnectorPrompt{}, errors.New(t(l, "login.canceled"))
		}
		next := state{BotID: id, Secret: secret}
		if b.st.BotID == id && !b.unreadable {
			next.Seen = slices.Clone(b.st.Seen)
		}
		b.mu.Unlock()
		data, err := json.Marshal(next)
		if err != nil {
			return wire.ConnectorPrompt{}, err
		}
		if err := b.secrets.Save(ctx, data); err != nil {
			return wire.ConnectorPrompt{}, err
		}
		b.mu.Lock()
		merged := false
		if b.st.BotID == id && !b.unreadable && !slices.Equal(next.Seen, b.st.Seen) {
			next.Seen = mergeSeen(next.Seen, b.st.Seen)
			merged = true
		}
		b.unreadable = false // binding again replaces a stored state that did not read
		b.advanceGenLocked()
		b.st = next
		b.session = nil
		b.last = time.Time{}
		b.replied = map[string]time.Time{}
		b.hubErrorTold = map[string]bool{}
		b.problem = ""
		b.pairing = &pairing{code: b.opt.Code(), expires: b.opt.Now().Add(pairFor)}
		p := b.pairing.prompt(l)
		var mergedData []byte
		var marshalErr error
		if merged {
			mergedData, marshalErr = json.Marshal(b.st)
		} else {
			b.unpauseLocked()
			paused = false
			b.reconnectLocked()
		}
		b.mu.Unlock()
		if merged {
			saveCtx := ctx
			if saveCtx.Err() != nil {
				b.mu.Lock()
				if b.genCtx != nil {
					saveCtx = b.genCtx
				}
				b.mu.Unlock()
			}
			if marshalErr == nil {
				marshalErr = b.secrets.Save(saveCtx, mergedData)
			}
			if marshalErr != nil {
				log.Printf("wecom: saving the state: %s", api.Redact(marshalErr))
			}
			b.mu.Lock()
			b.unpauseLocked()
			paused = false
			b.reconnectLocked()
			b.mu.Unlock()
		}
		return p, nil
	case stepPair:
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.st.Owner != nil && b.pairing == nil {
			return wire.ConnectorPrompt{Done: true, Account: t(l, "wecom.account")}, nil
		}
		if b.pairing == nil || !b.opt.Now().Before(b.pairing.expires) {
			b.pairing = nil
			return wire.ConnectorPrompt{}, errors.New(t(l, "login.pair_expired"))
		}
		return b.pairing.prompt(l), nil
	}
	return credsPrompt(l, ""), nil
}

// authChanged reports whether a sign-out completed since authGen was captured.
func (b *Bot) authChanged(authGen uint64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.authGen != authGen
}

// pause ends the robot's connection, if any, and holds Run back until unpauseLocked drops the refcount to zero.
func (b *Bot) pause(ctx context.Context) {
	b.mu.Lock()
	b.pauseCount++
	b.paused = true
	restart, serving := b.restart, b.serving
	b.restart = nil
	b.mu.Unlock()
	if restart != nil {
		restart()
	}
	if serving != nil {
		tm := time.NewTimer(10 * time.Second)
		defer tm.Stop()
		select {
		case <-serving:
		case <-ctx.Done():
		case <-tm.C:
		}
	}
}

func (b *Bot) unpauseLocked() bool {
	if b.pauseCount > 0 {
		b.pauseCount--
	}
	b.paused = b.pauseCount > 0
	return !b.paused
}

// mergeSeen preserves ids from snapshot plus any newer ids recorded in current,
// deduplicated in chronological order and capped to the latest maxSeen entries.
func mergeSeen(snapshot, current []string) []string {
	out := make([]string, 0, min(len(snapshot)+len(current), maxSeen))
	seen := make(map[string]struct{}, len(snapshot)+len(current))
	appendUnique := func(ids []string) {
		for _, id := range ids {
			if id == "" {
				continue
			}
			if _, dup := seen[id]; dup {
				continue
			}
			seen[id] = struct{}{}
			out = append(out, id)
		}
	}
	appendUnique(snapshot)
	appendUnique(current)
	if len(out) > maxSeen {
		out = slices.Clone(out[len(out)-maxSeen:])
	}
	return out
}

func credsPrompt(l, errText string) wire.ConnectorPrompt {
	return wire.ConnectorPrompt{Step: stepCreds, Hint: t(l, "login.creds_hint"), Error: errText, Fields: []wire.ConnectorField{
		{Name: "bot_id", Label: t(l, "login.bot_id_label"), Placeholder: t(l, "login.bot_id_placeholder")},
		{Name: "secret", Label: t(l, "login.secret_label"), Secret: true},
	}}
}

func (p *pairing) prompt(l string) wire.ConnectorPrompt {
	return wire.ConnectorPrompt{Step: stepPair, Kind: wire.ConnectorPromptKindDeviceCode, UserCode: p.code,
		Interval: pairInterval, Hint: t(l, "login.pair_hint")}
}

// tryPairLocked takes a message from someone who is not the owner while a pairing is under way: the code makes them
// the owner. It answers what to tell them, and whether the message was about pairing at all; b.mu is held.
func (b *Bot) tryPairLocked(userID, text string) (reply string, handled bool) {
	l := b.lang()
	p := b.pairing
	if p == nil {
		return "", false
	}
	if !b.opt.Now().Before(p.expires) {
		b.pairing = nil
		return "", false
	}
	text = strings.TrimSpace(text)
	if !looksLikeCode(text) {
		return "", false
	}
	if subtle.ConstantTimeCompare([]byte(text), []byte(p.code)) != 1 {
		p.wrong++
		if p.wrong >= pairTries {
			b.pairing = nil
			return t(l, "chat.code_void"), true
		}
		return t(l, "chat.wrong_code"), true
	}
	b.pairing = nil
	b.st.Owner = &owner{UserID: userID, PairedAt: b.opt.Now()}
	return t(l, "chat.paired"), true
}

// looksLikeCode says text is a pairing attempt: six digits.
func looksLikeCode(text string) bool {
	if len(text) != 6 {
		return false
	}
	for _, r := range text {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// Logout forgets the robot's credentials and the owner, and ends the connection.
func (b *Bot) Logout(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := b.load(ctx); err != nil {
		return err
	}
	b.secretsMu.Lock()
	defer b.secretsMu.Unlock()
	b.pause(ctx)
	paused := true
	defer func() {
		if !paused {
			return
		}
		b.mu.Lock()
		resumed := b.unpauseLocked()
		b.mu.Unlock()
		if resumed {
			b.kick()
		}
	}()
	if err := b.secrets.Delete(ctx); err != nil {
		return err
	}
	b.mu.Lock()
	b.unpauseLocked()
	paused = false
	b.advanceGenLocked()
	b.authGen++
	b.st, b.pairing, b.problem, b.unreadable = state{}, nil, "", false
	b.session = nil
	b.last = time.Time{}
	b.replied = map[string]time.Time{}
	b.hubErrorTold = map[string]bool{}
	b.reconnectLocked()
	b.mu.Unlock()
	return nil
}

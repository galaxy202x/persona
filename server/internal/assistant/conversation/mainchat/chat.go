package mainchat

import (
	"context"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// historyTimeout bounds a read of the main conversation's history and what follows a rotation.
const historyTimeout = 5 * time.Second

// Chat owns the main conversation. Its lock covers every change and what must not cross one; no caller reaches it, and
// Hold is the only way to keep the main conversation still from outside.
type Chat struct {
	core     Core
	profiles Profiles
	sessions Sessions
	starter  Starter
	activity Activity
	archive  Archive
	work     Work
	models   Models

	mu sync.Mutex // held through a start, a replacement, a clear's change and a rotation's commit

	keptMu sync.Mutex
	kept   handoff // the handoff with no database

	execution executionBook
}

// New is the main conversation on its providers.
func New(core Core, profiles Profiles, sessions Sessions, starter Starter, activity Activity, archive Archive, work Work, m Models) *Chat {
	return &Chat{core: core, profiles: profiles, sessions: sessions, starter: starter, activity: activity, archive: archive, work: work, models: m}
}

// Held keeps the main conversation from changing until Release. The zero Held is not usable: Hold makes one.
type Held struct{ chat *Chat }

// Hold waits for a change under way and keeps the next ones out: a deletion's check and commit, or a hand-off that
// opens the main conversation, must not cross one.
func (c *Chat) Hold() Held {
	c.mu.Lock()
	return Held{chat: c}
}

// Release lets changes through again, once.
func (h Held) Release() { h.chat.mu.Unlock() }

// refusal is a refused change, in the user's language.
func (c *Chat) refusal(ctx context.Context, code, key string) error {
	return &rpc.Error{Code: code, Message: i18n.T(c.core.Lang(ctx), key)}
}

func (c *Chat) changed(ctx context.Context) error {
	return c.refusal(ctx, "main_changed", "assistant-start.main_changed")
}

func (c *Chat) busy(ctx context.Context) error {
	return c.refusal(ctx, "busy", "assistant-start.main_busy")
}

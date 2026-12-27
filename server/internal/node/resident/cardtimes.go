package resident

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// cardTimeKeep is how long a waiting card's time is kept while nobody asks for
// the card again: longer than any card waits (nodeclient.HookTimeout, and
// runtimeextras.ReadCardWait — 24 h — for a card to read, #41220), so what is
// left is of a runtime that never came back.
const cardTimeKeep = 25 * time.Hour

// CardTimes keeps when each waiting card of the runtimes was first asked for,
// and any pending local-settlement cancellations that still have to reach the
// hub. A runtime whose ask was cut off, because the hub link dropped or the
// node stopped, asks again under the same id. The hub takes that for the card
// it shows only when it was created at the same time (askround.SameOccurrence);
// otherwise it is another request under a used id, and the hub refuses it. The
// time is kept from before the hub hears of the card until the runtime has the
// outcome, over a restart of the node too, and a request that asks for
// something else under an old id gets a time of its own (#41354). If a retry of
// a waiting card settles locally on the computer without reaching the hub,
// CardTimes withdraws the waiting hub occurrence (or persists the cancellation
// under run/ to flush on the next hub connection, #41700).
type CardTimes struct {
	first   *occurrenceStore
	cancels *occurrenceStore

	peerMu sync.Mutex
	peer   *rpc.Peer // current attached hub peer, tracked by RuntimeHost
}

// NewCardTimes keeps the times and any pending cancellations in the node's data
// directory, for the node that starts after this one; "" keeps them in memory
// only.
func NewCardTimes(dataDir string) *CardTimes {
	return newCardTimes(dataDir, time.Now)
}

func newCardTimes(dataDir string, now func() time.Time) *CardTimes {
	var firstPath, cancelsPath string
	if dataDir != "" {
		firstPath = filepath.Join(dataDir, "run", "runtime-cards.json")
		cancelsPath = filepath.Join(dataDir, "run", "runtime-card-cancels.json")
	}
	return &CardTimes{
		first:   newOccurrenceStore(firstPath, cardTimeKeep, now),
		cancels: newOccurrenceStore(cancelsPath, cardTimeKeep, now),
	}
}

// SetPeer records the currently attached hub peer (or nil on detach) without
// performing I/O, so RuntimeHost can keep it ordered under its lock and call
// Flush after unlocking.
func (c *CardTimes) SetPeer(peer *rpc.Peer) {
	if c == nil {
		return
	}
	c.peerMu.Lock()
	c.peer = peer
	c.peerMu.Unlock()
}

func (c *CardTimes) currentPeer() *rpc.Peer {
	c.peerMu.Lock()
	peer := c.peer
	c.peerMu.Unlock()
	return peer
}

// Flush sends any pending local-settlement cancellations to peer in creation
// order, forgetting each one once written. A write failure stops the pass and
// leaves the remaining entries persisted for the next hub connection.
func (c *CardTimes) Flush(peer *rpc.Peer) {
	if c == nil || peer == nil {
		return
	}
	pending := c.cancels.snapshot()
	if len(pending) == 0 {
		return
	}
	for _, entry := range pending {
		id, ok := parseCancelKey(entry.key)
		if !ok {
			c.cancels.forget(entry.key)
			continue
		}
		if err := hooks.Withdraw(peer, proto.Interaction{ID: id, CreatedAt: entry.at}); err != nil {
			return
		}
		c.cancels.forget(entry.key)
	}
}

func (c *CardTimes) withdraw(peer *rpc.Peer, id string, at time.Time) {
	at = at.UTC()
	key := cancelKey(id, at)
	if peer != nil && hooks.Withdraw(peer, proto.Interaction{ID: id, CreatedAt: at}) == nil {
		c.cancels.forget(key)
		return
	}
	if cur := c.currentPeer(); cur != nil && cur != peer && hooks.Withdraw(cur, proto.Interaction{ID: id, CreatedAt: at}) == nil {
		c.cancels.forget(key)
		return
	}
	c.cancels.remember(key, at)
	// Recheck after persisting so a concurrent SetPeer+Flush on a replacement
	// hub connection cannot miss this entry.
	if cur := c.currentPeer(); cur != nil && cur != peer {
		c.Flush(cur)
	}
}

// Ask gives ix, a card a runtime asks for now, its creation time: when it was
// first asked for if it still waits, else now. A card without a lasting id (not
// Resumable) is a new one each time. peer is the current hub RPC peer (nil when
// away). ctx is the runtime's request; the one returned carries the card to
// where the hub is asked (hooks.Authorize). gone is closed when the runtime's
// connection ends. The caller defers the returned function so every end of the
// request drops its kept time, except a cut-off ask (hooks.ErrDisconnected) or
// an outcome whose reply did not reach the runtime. When a retry with a kept
// time settles without asking for a waiting hub card again, that card is
// withdrawn once the local reply reaches the runtime (or queued durably until
// the hub reconnects).
func (c *CardTimes) Ask(ctx context.Context, peer *rpc.Peer, runtime string, ix *proto.Interaction, now time.Time, gone <-chan struct{}) (context.Context, func()) {
	ix.CreatedAt = now
	if !ix.Resumable {
		return ctx, func() {}
	}
	// Each of a request's two cards (hooks.SecondCard) has an entry while it may wait at the hub. Both can: what the
	// request needs may have changed between two asks that were cut off.
	id, second := ix.ID, hooks.SecondCard(*ix)
	key, secondKey := cardKey(runtime, *ix), cardKey(runtime, second)
	at, firstWaits := c.first.recall(key)
	secondAt, secondWaits := c.first.recall(secondKey)
	switch {
	case !firstWaits && secondWaits:
		at = secondAt
	case !firstWaits:
		at = now
	}
	ix.CreatedAt = at
	var left []string // the cards that waited and were not asked for again
	if firstWaits {
		left = append(left, id)
	}
	if secondWaits {
		left = append(left, second.ID)
	}
	var (
		mu       sync.Mutex
		asked    bool
		cutOff   bool
		answered bool
		ended    bool
	)
	ctx = hooks.WithWaiting(ctx, func(card proto.Interaction) {
		if p := peer; p != nil {
			c.Flush(p)
		} else {
			c.Flush(c.currentPeer())
		}
		mu.Lock()
		firstAnswered := asked && card.ID == second.ID // the second follows only the first's answer
		left = slices.DeleteFunc(left, func(waited string) bool { return waited == card.ID })
		mu.Unlock()
		if card.ID != second.ID {
			c.first.remember(key, at)
			return
		}
		c.first.remember(secondKey, at)
		if firstAnswered {
			c.first.forgetAt(key, at)
		}
	}, func(ans bool, err error) {
		mu.Lock()
		asked = true
		cutOff = errors.Is(err, hooks.ErrDisconnected)
		answered = ans
		mu.Unlock()
	})
	return ctx, func() {
		mu.Lock()
		if ended {
			mu.Unlock()
			return
		}
		ended = true
		keepCutOff := cutOff
		withdrawOld := slices.Clone(left)
		keepOnReplyFail := !asked || answered
		mu.Unlock()
		if keepCutOff {
			return
		}
		forget := func(writeErr error) {
			if keepOnReplyFail {
				if writeErr != nil {
					return // the answer did not get to the runtime: it asks again, and the hub has it
				}
				select {
				case <-gone:
					return
				default:
				}
			}
			for _, waited := range withdrawOld {
				c.withdraw(peer, waited, at)
			}
			c.first.forgetAt(secondKey, at)
			c.first.forgetAt(key, at)
		}
		if !rpc.AfterReplyErr(ctx, forget) {
			forget(nil)
		}
	}
}

// cancelKey uniquely names one card occurrence (id and creation time) with a
// printable separator. RFC3339Nano never contains a space, so strings.Cut
// recovers id unambiguously.
func cancelKey(id string, at time.Time) string {
	return at.UTC().Format(time.RFC3339Nano) + " " + id
}

func parseCancelKey(key string) (id string, ok bool) {
	ts, id, ok := strings.Cut(key, " ")
	return id, ok && ts != "" && id != ""
}

// cardKey names one request of a runtime: the card's id, and what it asks, so
// that another request under an old id is not taken for it. A tool call without
// its input is known by its summary. Input fields contribute their schema only
// (never values). Fields, and that a card is only to be read (#41220), have a
// part only where there is one, so every other card keeps its pre-#41683 key
// across node upgrades.
func cardKey(runtime string, ix proto.Interaction) string {
	input := strings.TrimSpace(string(ix.ToolInput))
	if input == "" || input == "null" {
		input = ix.Summary
	}
	questions, _ := json.Marshal(ix.Questions)
	form, _ := json.Marshal(ix.Elicitation)
	parts := []string{runtime, ix.SessionID, ix.ID, ix.Kind, ix.ToolName, input, ix.Plan, string(questions), string(form)}
	if len(ix.Fields) > 0 {
		schema := make([]struct {
			Key         string `json:"k"`
			Label       string `json:"l"`
			Placeholder string `json:"p,omitempty"`
			Secret      bool   `json:"s,omitempty"`
			Optional    bool   `json:"o,omitempty"`
		}, len(ix.Fields))
		for i, f := range ix.Fields {
			schema[i].Key, schema[i].Label, schema[i].Placeholder, schema[i].Secret, schema[i].Optional = f.Key, f.Label, f.Placeholder, f.Secret, f.Optional
		}
		fields, _ := json.Marshal(schema)
		parts = append(parts, string(fields))
	}
	if ix.TerminalOnly || ix.AnswerIn != "" { // a card to read is another than the one that could be answered
		parts = append(parts, strconv.FormatBool(ix.TerminalOnly), string(ix.AnswerIn))
	}
	sum := sha256.Sum256(fmt.Appendf(nil, "%q", parts))
	return hex.EncodeToString(sum[:])
}

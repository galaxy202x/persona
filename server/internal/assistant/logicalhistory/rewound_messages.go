package logicalhistory

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// What a rewind takes out of a conversation does not get lost with it: the task signals of a supervision message are raised again
// while they stand, and the conversation that sent a message sees that it is gone.
//
// Before a rewind reaches the computer, the relayed messages from its target on are written down (rewindsKey), and taken off again when
// the computer refuses it. Its answer may be lost, or come to a manager that has ended, so SettleRewinds compares what is written down
// with the transcript until each message is settled. The signals come from toldKey: each is kept with the one message that told it last,
// whichever conversation that is in, and is taken off when it is raised again. So each is told once, also when its task has another
// supervisor by then, one beside it still waits, or the manager ends in between.
const (
	rewindsKey = "assistant.rewinds"     // the conversations whose rewind is not settled, by id
	toldKey    = "assistant.rewind_told" // the signals supervision messages told, by the slot a newer one of the same task, kind and Agent takes
	// rewindSoon is how long the computer may take to say what it left out and what it holds.
	rewindSoon = 10 * time.Second
	// rewindSettles is how long a rewind that was asked for can still take a message out: longer than a turn takes to stop.
	rewindSettles = 5 * time.Minute
	rewindForget  = 30 * 24 * time.Hour
	toldMax       = 500
)

var errRewoundUnread = errors.New("the conversation could not be read to its rewound part")

type unsettledRewind struct {
	Machine  string           `json:"machine"`
	Asked    time.Time        `json:"asked"`
	Messages []relayedMessage `json:"messages"`
}

// relayedMessage is a message another conversation (From) or task supervision (From is "") put into a conversation.
type relayedMessage struct {
	ID    string    `json:"id"`
	From  string    `json:"from,omitempty"`
	At    time.Time `json:"at"`
	Noted time.Time `json:"noted,omitzero"` // when the first rewind that takes it out was asked for
}

// toldSignal is a signal and the relay id of the supervision message that told it last.
type toldSignal struct {
	Message string          `json:"message"`
	At      time.Time       `json:"at"`
	Signal  json.RawMessage `json:"signal"`
}

type rewoundMessages struct {
	mu      sync.Mutex // the two settings values are read, changed and written under it
	digests sync.Locker
	raise   func(ctx context.Context, conversation string, signal json.RawMessage, told time.Time) bool
	tell    func(ctx context.Context, sender, conversation, id string, sent time.Time) bool
}

// WithRewound supplies what becomes of a message a rewind took out: raise raises one signal of a supervision message again, tell leaves
// the sender of a relayed one a notice. Each says whether that is kept; what is not is tried again. No supervision message is made
// while digests is locked: a signal is compared with the later messages and raised under it.
func WithRewound(digests sync.Locker, raise func(ctx context.Context, conversation string, signal json.RawMessage, told time.Time) bool, tell func(ctx context.Context, sender, conversation, id string, sent time.Time) bool) Option {
	return func(c *Component) { c.rewound.digests, c.rewound.raise, c.rewound.tell = digests, raise, tell }
}

// editSetting changes the settings value key; change says whether it did.
func editSetting[T any](ctx context.Context, c *Component, key string, change func(*T) bool) error {
	st := c.host.Store()
	if st == nil {
		return nil
	}
	c.rewound.mu.Lock()
	defer c.rewound.mu.Unlock()
	var v T
	if _, err := st.Setting(ctx, key, &v); err != nil || !change(&v) {
		return err
	}
	return st.PutSetting(ctx, key, v)
}

// NoteTold keeps which signals supervision message id told conversation sid.
func (c *Component) NoteTold(ctx context.Context, sid, id string, at time.Time, signals map[string]json.RawMessage) {
	if err := editSetting(ctx, c, toldKey, func(told *map[string]toldSignal) bool {
		if *told == nil {
			*told = map[string]toldSignal{}
		}
		for slot, signal := range signals {
			(*told)[slot] = toldSignal{Message: id, At: at, Signal: signal}
		}
		newest := slices.SortedFunc(maps.Keys(*told), func(a, b string) int { return (*told)[b].At.Compare((*told)[a].At) })
		for i, slot := range newest {
			if i >= toldMax || time.Since((*told)[slot].At) > rewindForget {
				delete(*told, slot)
			}
		}
		return true
	}); err != nil {
		c.host.Logf("what supervision told %s: %v", textfmt.Short(sid), err)
	}
}

// relayedID is the relay id of a message Persona put into the conversation, "" for any other item.
func relayedID(it proto.Item) string {
	if it.Role != "user" || it.Kind != proto.KindText {
		return ""
	}
	return prompts.RelayMessageID(it.Text)
}

// relayedMessages are the messages other conversations and task supervision put among items that can be settled, and whether that is
// all of them: one without a relay id cannot be, nor one that no conversation sent, as a group chat's request.
func relayedMessages(items []proto.Item) (found []relayedMessage, all bool) {
	all = true
	for _, it := range items {
		src := prompts.ItemSource(it)
		if it.Role != "user" || it.Kind != proto.KindText || src == nil {
			continue
		}
		m := relayedMessage{ID: relayedID(it), At: it.TS}
		switch src.Kind {
		case proto.SourceConversation, proto.SourceSideConversation:
			if m.From = src.ConversationID; m.From == "" {
				m.ID = ""
			}
		case proto.SourceSupervision:
		default:
			continue
		}
		if m.ID == "" {
			all = false
			continue
		}
		found = append(found, m)
	}
	return found, all
}

// tellsAgain says whether what a rewind of conversation sid takes out, as preview has it, is told again: whether SettleRewinds can
// settle every one of the messages. The sender of a relayed one sees it. A supervision message needs its record (toldKey), and one from
// before the oldest record has none: nobody kept it yet, or not any more. With such a one among them the promise would not hold, nor
// when a newer message told everything since.
func (c *Component) tellsAgain(ctx context.Context, machine, sid string, preview assistantwire.RewindPreview) bool {
	st := c.host.Store()
	if st == nil || c.rewound.raise == nil || preview.Supervision+preview.Relayed == 0 {
		return false
	}
	var told map[string]toldSignal
	if _, err := st.Setting(ctx, toldKey, &told); err != nil {
		return false
	}
	var conv *db.LogicalConversation
	if st, ok := st.(ports.LogicalConversationStore); ok {
		var err error
		if conv, err = c.host.LogicalConversation(ctx, st, machine, sid); err != nil {
			return false
		}
	}
	at := -1
	items, _, _ := c.readBack(ctx, machine, sid, conv, false, func(items []proto.Item, _ bool) bool {
		at = locateRewindTargetIndex(items, rewindCallParams{TargetItemID: preview.TargetItemID})
		return at >= 0
	})
	if at < 0 {
		return false
	}
	recorded, oldest := map[string]bool{}, time.Now()
	for _, t := range told {
		recorded[t.Message] = true
		if t.At.Before(oldest) {
			oldest = t.At
		}
	}
	found, all := relayedMessages(items[lineStart(items, at):])
	supervision, some := false, false
	for _, m := range found {
		if m.From == "" && !recorded[m.ID] && m.At.Before(oldest) {
			return false
		}
		supervision, some = supervision || m.From == "", some || recorded[m.ID]
	}
	return all && (some || !supervision && len(found) > 0)
}

// noteRewind writes down the relayed messages among items, which a rewind of conversation sid takes out.
func (c *Component) noteRewind(ctx context.Context, machine, sid string, items []proto.Item) error {
	found, _ := relayedMessages(items)
	if len(found) == 0 || c.rewound.raise == nil {
		return nil
	}
	return editSetting(ctx, c, rewindsKey, func(all *map[string]unsettledRewind) bool {
		if *all == nil {
			*all = map[string]unsettledRewind{}
		}
		r := (*all)[sid]
		r.Machine, r.Asked = machine, time.Now().UTC()
		for _, m := range found {
			m.Noted = r.Asked
			if !slices.ContainsFunc(r.Messages, func(x relayedMessage) bool { return x.ID == m.ID }) {
				r.Messages = append(r.Messages, m)
			}
		}
		(*all)[sid] = r
		return true
	})
}

// refusedRewind says err is the computer's word that a rewind did nothing. rewind_failed is not: some of those come after it did.
func refusedRewind(err error) bool {
	e, ok := errors.AsType[*rpc.Error](err)
	return ok && strings.HasPrefix(e.Code, "rewind_") && e.Code != "rewind_failed"
}

// dropRewind takes off what was written down since asked for a rewind of conversation sid that was refused. What an earlier one took
// out, whose answer was lost, stays.
func (c *Component) dropRewind(ctx context.Context, sid string, asked time.Time) error {
	return c.takeOff(ctx, sid, func(_ unsettledRewind, m relayedMessage) bool { return !m.Noted.Before(asked) })
}

func (c *Component) takeOff(ctx context.Context, sid string, off func(unsettledRewind, relayedMessage) bool) error {
	return editSetting(ctx, c, rewindsKey, func(all *map[string]unsettledRewind) bool {
		r, ok := (*all)[sid]
		r.Messages = slices.DeleteFunc(r.Messages, func(m relayedMessage) bool { return off(r, m) })
		if len(r.Messages) == 0 {
			delete(*all, sid)
		} else {
			(*all)[sid] = r
		}
		return ok
	})
}

// SettleRewinds raises and tells what the rewinds asked for so far took out. The supervision watch calls it again and again, and waits
// for it: computers that do not answer hold up all of one look for no longer than settleBranchTimeout.
func (c *Component) SettleRewinds(ctx context.Context) {
	st := c.host.Store()
	if st == nil || c.rewound.raise == nil {
		return
	}
	var all map[string]unsettledRewind
	if _, err := st.Setting(ctx, rewindsKey, &all); err != nil {
		c.host.Logf("rewinds to settle: %v", err)
		return
	}
	reads, cancel := context.WithTimeout(ctx, settleBranchTimeout)
	defer cancel()
	for sid, r := range all {
		if time.Since(r.Asked) < rewindSoon {
			continue
		}
		settled := map[string]bool{}
		gone, err := c.goneMessages(reads, sid, r)
		if err == nil {
			settled, err = c.settleRewind(ctx, sid, r, gone)
		}
		if err != nil && !errors.Is(err, errRewoundUnread) { // the computer may be off for days
			c.host.Logf("what a rewind of %s took out: %v", textfmt.Short(sid), err)
		}
		if time.Since(r.Asked) <= rewindForget && !slices.Contains(slices.Collect(maps.Values(settled)), true) {
			continue
		}
		if err := c.takeOff(ctx, sid, func(now unsettledRewind, m relayedMessage) bool {
			// Another rewind may have been asked for since: what was still there may have gone with that one.
			return settled[m.ID] && (gone[m.ID] || now.Asked.Equal(r.Asked)) || time.Since(now.Asked) > rewindForget
		}); err != nil {
			c.host.Logf("rewind of %s settled: %v", textfmt.Short(sid), err)
		}
	}
}

// settleRewind returns the messages of r there is nothing more to do for: the ones that went, once that is told, and the ones that are
// still there when no rewind can take them out any more.
func (c *Component) settleRewind(ctx context.Context, sid string, r unsettledRewind, gone map[string]bool) (map[string]bool, error) {
	c.rewound.digests.Lock()
	defer c.rewound.digests.Unlock()
	var told map[string]toldSignal
	if _, err := c.host.Store().Setting(ctx, toldKey, &told); err != nil {
		return nil, err
	}
	settled, raised := map[string]bool{}, map[string]string{}
	for _, m := range r.Messages {
		went, known := gone[m.ID]
		switch {
		case !known:
		case !went:
			settled[m.ID] = time.Since(r.Asked) > rewindSettles
		case m.From != "":
			settled[m.ID] = c.rewound.tell(ctx, m.From, sid, m.ID, m.At)
		default:
			settled[m.ID] = true
			for slot, t := range told {
				if t.Message != m.ID {
					continue
				} else if c.rewound.raise(ctx, sid, t.Signal, t.At) {
					raised[slot] = m.ID
				} else {
					settled[m.ID] = false
				}
			}
		}
	}
	if len(raised) == 0 {
		return settled, nil
	}
	return settled, editSetting(ctx, c, toldKey, func(told *map[string]toldSignal) bool {
		maps.DeleteFunc(*told, func(slot string, t toldSignal) bool { return raised[slot] == t.Message })
		return true
	})
}

// goneMessages says for each message of r whether conversation sid does not have it any more. One the computer holds to send it once
// more is in neither: it goes in again, or is given up.
func (c *Component) goneMessages(ctx context.Context, sid string, r unsettledRewind) (map[string]bool, error) {
	gone := map[string]bool{}
	machine, holder, session := r.Machine, r.Machine, sid
	var conv *db.LogicalConversation
	if st, ok := c.host.Store().(ports.LogicalConversationStore); ok {
		var err error
		if conv, err = c.host.LogicalConversation(ctx, st, machine, sid); err != nil {
			return nil, err
		}
		if conv != nil && conv.Deleted {
			for _, m := range r.Messages {
				gone[m.ID] = false // nobody is left to tell
			}
			return gone, nil
		} else if conv != nil {
			machine, holder = conv.MachineID, conv.MachineID
			if active, ok := conv.Active(); ok { // it may have gone on on another computer
				holder, session = active.MachineID, active.SessionID
			}
		}
	}
	var held []assistantwire.RewindHeld // read before the transcript: one that goes in meanwhile is in one of them
	if st, ok := c.host.Store().(interface {
		NodeSessionStop(ctx context.Context, machine, id string) (db.NodeSession, bool, error)
	}); ok {
		row, _, err := st.NodeSessionStop(ctx, holder, session)
		if err != nil {
			return nil, err
		}
		if len(row.RewindHeld) > 0 {
			if err := json.Unmarshal(row.RewindHeld, &held); err != nil {
				return nil, err
			}
		}
	}
	oldest := slices.MinFunc(r.Messages, func(a, b relayedMessage) int { return a.At.Compare(b.At) }).At
	partial := false
	// What the owner cleared since is read as well: a message from before that is hidden, not rewound.
	items, _, whole := c.readBack(ctx, machine, sid, conv, true, func(items []proto.Item, lacks bool) bool {
		partial = partial || lacks
		return len(items) > 0 && !items[0].TS.IsZero() && items[0].TS.Before(oldest)
	})
	if partial || !whole && (len(items) == 0 || !items[0].TS.Before(oldest)) {
		return nil, errRewoundUnread
	}
	for _, m := range r.Messages {
		waits := func(h assistantwire.RewindHeld) bool { // an A2A delivery has its id as client_msg_id, any other as once_id
			return h.Refused == "" && (string(h.OnceID) == m.ID || string(h.ClientMsgID) == m.ID)
		}
		there := slices.ContainsFunc(items, func(it proto.Item) bool { return relayedID(it) == m.ID })
		if there || !slices.ContainsFunc(held, waits) {
			gone[m.ID] = !there
		}
	}
	return gone, nil
}

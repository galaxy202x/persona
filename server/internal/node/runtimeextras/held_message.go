package runtimeextras

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Hold is the message in carries, held until a rewind is done.
func (in TurnInput) Hold(text string, images []proto.Image, supervision bool, skillOwner string) assistantwire.RewindHeld {
	return assistantwire.RewindHeld{ID: newHeldID(), Text: text, Images: images, Supervision: supervision, SkillOwner: skillOwner, ClientMsgID: wireids.ClientMsgID(in.clientMsgID), OnceID: in.onceID}
}

// newHeldID is a held message's id, a UUID: Claude Code takes the message in under it (TurnInput.MessageID).
func newHeldID() assistantwire.RewindHeldID {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	return assistantwire.RewindHeldID(fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]))
}

// HeldTurnInput is m as its first send named it.
func HeldTurnInput(m assistantwire.RewindHeld) TurnInput {
	return InputNamed(string(m.ClientMsgID), m.OnceID)
}

type sendingHeldKey struct{}

// SendingHeld says ctx is a held message's send (SendHeld), which waits for none of them.
func SendingHeld(ctx context.Context) bool { return heldIDOf(ctx) != "" }

func heldIDOf(ctx context.Context) assistantwire.RewindHeldID {
	id, _ := ctx.Value(sendingHeldKey{}).(assistantwire.RewindHeldID)
	return id
}

// HeldEdit runs one change of a conversation's held messages, which are stored when it says that it changed them.
type HeldEdit func(change func(held *[]assistantwire.RewindHeld) bool)

// A held message ends in one of two ways, once: it went in, or the manager lists it as not delivered. Until then the stored list has
// it. The steps, in this order:
//
//  1. It is sent while it has no Refused, in its order (Send).
//  2. Giving it up is a decision of the store: only once the manager has stored it (stored) does anything behind it move on, and is
//     the manager asked to list it. A later node that reads the store decides the same.
//  3. The manager is asked apart from that (GiveBack), for as long as it takes. No message waits for it.

// next is the first message still to be sent. A message from before they had ids gets one.
func (edit HeldEdit) next() (m assistantwire.RewindHeld, ok bool) {
	edit(func(held *[]assistantwire.RewindHeld) (named bool) {
		for i := range *held {
			if (*held)[i].ID == "" {
				if !named {
					*held = slices.Clone(*held)
				}
				(*held)[i].ID, named = newHeldID(), true
			}
		}
		if i := slices.IndexFunc(*held, func(h assistantwire.RewindHeld) bool { return h.Refused == "" }); i >= 0 {
			m, ok = (*held)[i], true
		}
		return named
	})
	return m, ok
}

// change edits message id with with, or drops it. It says whether the message is held.
func (edit HeldEdit) change(id assistantwire.RewindHeldID, with func(*assistantwire.RewindHeld) (changed, drop bool)) (held bool) {
	edit(func(list *[]assistantwire.RewindHeld) bool {
		i := slices.IndexFunc(*list, func(h assistantwire.RewindHeld) bool { return h.ID == id })
		if held = i >= 0; !held {
			return false
		}
		m := (*list)[i]
		changed, drop := with(&m)
		if drop {
			*list = slices.Concat((*list)[:i], (*list)[i+1:])
		} else if changed {
			*list = slices.Clone(*list)
			(*list)[i] = m
		}
		return changed || drop
	})
	return held
}

func (edit HeldEdit) has(id assistantwire.RewindHeldID) bool {
	return edit.change(id, func(*assistantwire.RewindHeld) (bool, bool) { return false, false })
}

// drop forgets message id: it went in, or the manager has it.
func (edit HeldEdit) drop(id assistantwire.RewindHeldID) {
	edit.change(id, func(*assistantwire.RewindHeld) (bool, bool) { return false, true })
}

// heldGiveUp is how long a message that keeps failing holds up the ones behind it, from its first try on.
const heldGiveUp = 5 * time.Minute

// deadline is until when m may be sent, once a try has failed.
func deadline(m assistantwire.RewindHeld) time.Time { return time.Unix(m.FailedAt, 0).Add(heldGiveUp) }

// failed notes that a try of m, begun at started, failed for reason, and says whether m is given up: it was the last one (final), or
// its time is up. The first failure and when that was are kept for a node that has only them to go by.
func (edit HeldEdit) failed(m assistantwire.RewindHeld, started time.Time, reason string, final bool) (over bool) {
	edit.change(m.ID, func(m *assistantwire.RewindHeld) (changed, _ bool) {
		if m.FailedAt == 0 {
			m.FailedAt, m.Failure, changed = started.Unix(), reason, true
		}
		if over = final || !time.Now().Before(deadline(*m)); over {
			if !final {
				reason = m.Failure // the last try may only say that there was no time left
			}
			m.Refused, changed = cmp.Or(reason, "refused"), true
		}
		return changed, false
	})
	return over
}

// refused is every message that is given up.
func (edit HeldEdit) refused() (out []assistantwire.RewindHeld) {
	edit(func(held *[]assistantwire.RewindHeld) bool {
		out = slices.DeleteFunc(slices.Clone(*held), func(m assistantwire.RewindHeld) bool { return m.Refused == "" })
		return false
	})
	return out
}

// HeldWaits says whether any of held is still to be sent.
func HeldWaits(held []assistantwire.RewindHeld) bool {
	return slices.ContainsFunc(held, func(m assistantwire.RewindHeld) bool { return m.Refused == "" })
}

// BeginBehindHeld is begin, the turn of a newer message at conversation's input, once nothing is held any more: messages may
// be held again while it waits for its turn. replay sends them and says whether one is left that it has to stay behind; then it is
// refused as busy, which the manager keeps for later. waits says whether one came since.
func BeginBehindHeld(waits func() bool, replay func() error, begin func() (func(), error), lang i18n.Lang) (func(), error) {
	for {
		if err := replay(); err != nil {
			data, _ := json.Marshal(map[string]any{"delivered": "none", "reason": assistantwire.BusyReasonTurn, "retryable": true})
			return nil, &rpc.Error{Code: assistantwire.CodeConversationBusy, Message: i18n.T(lang, "rpc-errors.assistant_held_ahead"), Data: data}
		}
		release, err := begin()
		if err != nil || !waits() {
			return release, err
		}
		release()
	}
}

// PopHeld takes the message ctx sends out of held, in the write that says it went in. It says whether ctx sends one.
func PopHeld(ctx context.Context, held *[]assistantwire.RewindHeld) (popped bool) {
	if id := heldIDOf(ctx); id != "" {
		HeldEdit(func(change func(*[]assistantwire.RewindHeld) bool) { popped = change(held) }).drop(id)
	}
	return popped
}

const (
	heldSendTimeout  = 150 * time.Second // as a lost task's message
	heldStoreTimeout = 20 * time.Second  // as state.load
	heldKeepTimeout  = 30 * time.Second
)

var errNoManager = errors.New("no manager to keep the refused messages")

// Send sends conversation session its held messages, one at a time and in order, while the connection conn lasts (nil: the node never
// served). It returns nil once each went in or is given up; after an error the caller tries again (sessionexec.Again), and what is
// newer waits. send returns nil for a message that is in already, and its context ends when the message's time is up, so a try after
// that only finds out whether it went in. Never sent are Persona's own automatic "Continue", since the rewind cut or stopped the turn
// it is for and nobody's words are lost with it, and one that the conversation refuses for good or that may have arrived.
func (edit HeldEdit) Send(conn context.Context, peer *rpc.Peer, session string, send func(context.Context, assistantwire.RewindHeld) error) error {
	if conn == nil {
		conn = context.Background()
	}
	for sure := []assistantwire.RewindHeldID(nil); ; {
		m, more := edit.next()
		var err error
		if sure, err = edit.stored(conn, peer, session, sure); err != nil || !more {
			return err
		}
		if conn.Err() != nil {
			return conn.Err()
		}
		if strings.HasPrefix(string(m.ClientMsgID), "model-retry:") {
			edit.drop(m.ID)
			continue
		}
		started := time.Now()
		until := started.Add(heldSendTimeout)
		if m.FailedAt != 0 && deadline(m).Before(until) {
			until = deadline(m)
		}
		ctx, cancel := context.WithDeadline(context.WithValue(conn, sendingHeldKey{}, m.ID), until)
		err = send(ctx, m)
		cancel()
		switch {
		case err == nil, !edit.has(m.ID): // recorded as in, whatever failed after that
			edit.drop(m.ID)
		case conn.Err() != nil:
			return conn.Err()
		case !edit.failed(m, started, reasonOf(err), heldRefused(err) || sessionexec.MaybeDelivered(err)):
			return err
		}
	}
}

// stored returns the messages that are given up once the manager's store says so too, or an error. sure are the ones it said so of
// before. state.put has no answer, but state.load reads what was put before it (as saveStopCause goes by). A stored message whose
// time is up is given up for whoever reads it, with or without Refused.
func (edit HeldEdit) stored(conn context.Context, peer *rpc.Peer, session string, sure []assistantwire.RewindHeldID) ([]assistantwire.RewindHeldID, error) {
	var ids []assistantwire.RewindHeldID
	for _, m := range edit.refused() {
		ids = append(ids, m.ID)
	}
	if !slices.ContainsFunc(ids, func(id assistantwire.RewindHeldID) bool { return !slices.Contains(sure, id) }) {
		return ids, nil
	}
	if peer == nil {
		return nil, errNoManager
	}
	ctx, cancel := context.WithTimeout(conn, heldStoreTimeout)
	defer cancel()
	var saved struct {
		Sessions map[string]struct {
			Held []assistantwire.RewindHeld `json:"rewind_held"`
		} `json:"sessions"`
	}
	if err := peer.Call(ctx, "state.load", map[string]string{"stop_session_id": session}, &saved); err != nil {
		return nil, fmt.Errorf("whether a given up message is stored: %w", err)
	}
	held := saved.Sessions[session].Held
	for _, id := range ids {
		i := slices.IndexFunc(held, func(m assistantwire.RewindHeld) bool { return m.ID == id })
		if i < 0 && !edit.has(id) {
			continue // the manager listed it, and it was forgotten since
		}
		// One the list does not have is not stored either: the write that added it failed, and is tried again.
		if i < 0 || held[i].Refused == "" && (held[i].FailedAt == 0 || time.Now().Before(deadline(held[i]))) {
			return nil, errors.New("the manager has not stored yet that a message is given up")
		}
	}
	return ids, nil
}

// Run is Send for one caller at a time, waiting for its turn while ctx lasts. What did not go in is tried again as long as conn lasts,
// by itself, and so is having the manager list what is given up: that is apart (GiveBack), and Run does not wait for it.
func (edit HeldEdit) Run(ctx, conn context.Context, peer *rpc.Peer, x *sessionexec.Directory, session string, logf func(string, ...any), send func(context.Context, assistantwire.RewindHeld) error) error {
	release, err := x.Held().Enter(ctx, session)
	if err != nil {
		return err
	}
	err = edit.Send(conn, peer, session, send)
	release()
	if err != nil {
		logf("assistant %s: messages held for a rewind did not go in again yet: %v", session, err)
		x.HeldAgain().Run(conn, session, func() bool { return edit.Run(conn, conn, peer, x, session, logf, send) == nil })
	}
	if len(edit.refused()) > 0 {
		x.HeldAgain().Now(conn, "given up: "+session, func() bool {
			err := edit.GiveBack(conn, peer, session)
			if err != nil {
				logf("assistant %s: %v", session, err)
			}
			return err == nil
		})
	}
	return err
}

// GiveBack has the manager on peer list every message that is given up, and forgets it. The manager knows one it has already by its id,
// so a call whose answer was lost is made again.
func (edit HeldEdit) GiveBack(conn context.Context, peer *rpc.Peer, session string) error {
	if conn == nil {
		conn = context.Background()
	}
	ids, err := edit.stored(conn, peer, session, nil)
	if err != nil {
		return err
	}
	for _, m := range edit.refused() {
		if !slices.Contains(ids, m.ID) { // given up since: whoever did that asks again
			continue
		}
		q := assistantwire.HeldRefused{SessionID: wireids.SessionID(session), Message: m, Reason: m.Refused}
		ctx, cancel := context.WithTimeout(conn, heldKeepTimeout)
		err := peer.Call(ctx, assistantwire.NodeHeldRefused, q, nil)
		cancel()
		if err != nil {
			return fmt.Errorf("the manager did not keep a refused message: %w", err)
		}
		edit.drop(m.ID)
	}
	return nil
}

// heldRefused says err refuses the message itself, and would every time: the conversation takes no more input, a file or skill
// it names is gone, or the refusal says that a retry does not help. Anything else (a start that failed, a manager that does not
// answer) passes, and the message waits.
func heldRefused(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) {
		return false
	}
	switch re.Code {
	case "conversation_retired", "file_unavailable", "skill_unavailable", proto.CodeLauncherIncompatible:
		return true
	}
	var data struct {
		Retryable *bool `json:"retryable"`
	}
	return json.Unmarshal(re.Data, &data) == nil && data.Retryable != nil && !*data.Retryable
}

func reasonOf(err error) string {
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Message
	}
	return err.Error()
}

// Package owneraction keeps the owner actions the hub hands the assistant with what the owner did in a channel: a press
// on a card or a message. Answering a card in a channel needs one (interactions.resolve), so the assistant can't approve
// a plan, allow a tool or type into a terminal by itself. An action is used once, within its time, and only for what it
// was issued for. They live in memory: a restart voids them.
//
//persona:layer application
package owneraction

import (
	"crypto/rand"
	"encoding/hex"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Ledger holds the actions issued and not used yet. Its zero value is ready.
type Ledger struct {
	mu      sync.Mutex
	actions map[string]action
}

// action is an owner's press or message the hub handed the assistant: what it may answer with it. It answers
// only in the channel it came from: a card's press that card alone, of any kind; a message (no card) only a card of
// one of kinds, those the channel takes a typed answer for.
type action struct {
	channel     string
	interaction string   // a card's press: that card only ("" for a message)
	token       string   // a press on a card with buttons: channel.AskToken of the one asking it answers
	kinds       []string // a message, or a press with a token: the kinds of card it may answer (none: no card at all)
	approval    *assistantwire.OwnerApprovalProof
	expires     time.Time
}

// For is how long an action may be used.
const For = 10 * time.Minute

// Press records the owner's press on interaction's card in channel and returns its id for the assistant.
func (l *Ledger) Press(channel, interaction string) string {
	return l.record(action{channel: channel, interaction: interaction})
}

// CardPress records the owner's press on the card token names in channel ch (channel.AskToken) and returns its id
// for the assistant: it answers that one asking alone, not a later one under the same number. The token only narrows it;
// the caller has checked that the owner pressed. Without a token there is no action.
func (l *Ledger) CardPress(ch, token string) string {
	if token == "" {
		return ""
	}
	return l.record(action{channel: ch, token: token, kinds: channel.TypedAnswerKinds})
}

// Message records one of the owner's messages in channel and returns its id for the assistant: it answers
// a card of one of kinds, the channel's typed answers (it can't know which card the message answers).
func (l *Ledger) Message(channel string, kinds ...string) string {
	return l.record(action{channel: channel, kinds: kinds})
}

// Reply retains the ordinary question-answer capability and independently vouches for this exact owner message's text
// and direct-parent location. It does not name an interaction: the assistant must find the pending proposal whose posted
// card is ParentID, then present that target here.
func (l *Ledger) Reply(channel string, proof assistantwire.OwnerApprovalProof) string {
	return l.record(action{channel: channel, kinds: []string{proto.IxQuestion}, approval: &proof})
}

func (l *Ledger) record(a action) string {
	var b [12]byte
	_, _ = rand.Read(b[:])
	id := "oa_" + hex.EncodeToString(b[:])
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	for k, a := range l.actions {
		if now.After(a.expires) {
			delete(l.actions, k)
		}
	}
	if l.actions == nil {
		l.actions = map[string]action{}
	}
	a.expires = now.Add(For)
	l.actions[id] = a
	return id
}

// ErrNone: an answer to a card from a channel without the owner's action behind it.
var ErrNone = i18n.Err("hub-assistant_inbound.no_owner_action")

// Take uses up the owner action id for an answer in channel to interaction, a card of kind asked at (once). The
// action must be one issued in that channel, and be that card's press or a message that answers its kind; anything
// else is refused, and the action stays unused. at may be zero but for a press with a token.
func (l *Ledger) Take(id, channel, interaction, kind string, at time.Time) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	a, ok := l.actions[id]
	if !ok || id == "" || time.Now().After(a.expires) || !a.answers(channel, interaction, kind, at) {
		return ErrNone
	}
	delete(l.actions, id)
	return nil
}

// TakeApproval is the strict permission-reply counterpart of Take. The expected proof comes from the event and the
// assistant's direct-parent card lookup; every field must equal the hub-issued original.
func (l *Ledger) TakeApproval(id, channel, interaction, kind string, expected assistantwire.OwnerApprovalProof) (assistantwire.OwnerApprovalProof, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	a, ok := l.actions[id]
	if !ok || id == "" || time.Now().After(a.expires) || a.channel == "" || a.channel != channel ||
		interaction == "" || kind != proto.IxPermission || a.approval == nil || *a.approval != expected ||
		expected.MessageID == "" || expected.ParentID == "" || expected.ChatID == "" {
		return assistantwire.OwnerApprovalProof{}, ErrNone
	}
	delete(l.actions, id)
	return *a.approval, nil
}

// answers: the action may answer interaction, a card of kind asked at, in channel ch.
func (a action) answers(ch, interaction, kind string, at time.Time) bool {
	switch {
	case ch == "" || a.channel != ch || interaction == "":
		return false
	case a.token != "" && (at.IsZero() || a.token != channel.AskToken(ch, interaction, at)):
		return false
	case a.interaction != "":
		return a.interaction == interaction
	}
	return kind != "" && slices.Contains(a.kinds, kind)
}

// Len is how many actions are held, those past their time and not dropped yet included.
func (l *Ledger) Len() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.actions)
}

// Package botguard provides inbound delayed-recall verification, bounded Contact
// display-name caching, and message idempotency keys for the extension manager's bot transport.
//
//persona:layer application
package botguard

import (
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/botcard"
)

// ClientIdentity exposes the stable app and API domain identity of a bot client.
// Credentials refreshes and same-app reconnects allocate a new client instance with
// the same (AppID, Domain); switching apps or domains changes the identity.
type ClientIdentity interface {
	AppID() string
	Domain() string
}

// SameClientIdentity reports whether a and b are both non-nil clients for the same
// (AppID, Domain) pair, independent of pointer equality.
func SameClientIdentity(a, b ClientIdentity) bool {
	return a != nil && b != nil && a.AppID() == b.AppID() && a.Domain() == b.Domain()
}

// MessageRef stably identifies one inbound message by bot app, API domain, owner, chat, and message ID.
// Keeping the identity independent of client pointers preserves pending ownership and recall tracking
// across same-app credential refreshes while isolating different apps and API domains.
type MessageRef struct {
	bot, domain     string
	owner, chat, id string
}

// NewMessageRef constructs a stable MessageRef from client identity and message coordinates.
// A nil client yields the zero MessageRef.
func NewMessageRef(client ClientIdentity, owner, chat, id string) MessageRef {
	if client == nil {
		return MessageRef{}
	}
	return MessageRef{bot: client.AppID(), domain: client.Domain(), owner: owner, chat: chat, id: id}
}

// MessageID returns the platform message ID carried by r.
func (r MessageRef) MessageID() string { return r.id }

// MessageInOtherContext reports whether m contains any entry for the same platform
// message ID under a different (Bot, Domain, Owner, Chat) context than ref.
func MessageInOtherContext[V any](m map[MessageRef]V, ref MessageRef) bool {
	for known := range m {
		if known.id == ref.id && known != ref {
			return true
		}
	}
	return false
}

// MentionsBot reports whether mentions includes botOpenID.
func MentionsBot(mentions []botcard.Mention, botOpenID string) bool {
	if botOpenID == "" {
		return false
	}
	for _, m := range mentions {
		if m.ID.OpenID == botOpenID {
			return true
		}
	}
	return false
}

// IsExecutableTopicsCommand reports whether ev is a non-forward text or rich-text /topics
// command that the hub executes directly in a non-blocked group (opted-in or unlisted) even
// without a thread_id or @-mention (for example, "/topics", "/topics on", "/topics off",
// "/topics home", "/topics space <slug>", or their Chinese and full-width slash equivalents).
func IsExecutableTopicsCommand(ev botcard.MessageEvent) bool {
	msg := ev.Message
	if msg.MessageType != "text" && msg.MessageType != "post" {
		return false
	}
	content := botcard.ParseContent(msg.MessageType, msg.Content, msg.Mentions)
	if content.Forward {
		return false
	}
	return isTopicsCommandText(content.Text, msg.Mentions)
}

func isTopicsCommandText(text string, mentions []botcard.Mention) bool {
	t := strings.TrimSpace(text)
	for stripped := true; stripped; {
		stripped = false
		for _, m := range mentions {
			for _, tok := range []string{m.Key, "@" + m.Name} {
				if tok != "" && tok != "@" && strings.HasPrefix(t, tok) {
					t, stripped = strings.TrimSpace(strings.TrimPrefix(t, tok)), true
				}
			}
		}
	}
	if after, found := strings.CutPrefix(t, "／"); found { // i18n-ignore: the full-width slash
		t = "/" + after
	}
	word, ok := strings.CutPrefix(t, "/")
	if !ok {
		return false
	}
	fields := strings.Fields(word)
	if len(fields) == 0 || len(fields) > 3 {
		return false
	}
	switch strings.ToLower(fields[0]) {
	case "topics", "话题群": // i18n-ignore: the command's own name
	default:
		return false
	}
	if len(fields) == 3 {
		switch strings.ToLower(fields[1]) {
		case "space", "空间": // i18n-ignore: the command's own words
			return strings.TrimSpace(fields[2]) != ""
		}
		return false
	}
	switch strings.ToLower(strings.Join(fields[1:], "")) {
	case "", "on", "开", "off", "关", "关闭", "home", "主群": // i18n-ignore: the command's own words
		return true
	}
	return false
}

// ShouldQueueOwnerMessage reports whether an owner message must be tracked in the pending
// recall queue. Blocked chats are never queued. In allowed chats (the owner DM and opted-in
// topic groups), it tracks DMs, threaded group messages, messages that @-mention the bot,
// and executable /topics commands. In non-blocked unlisted groups (!chatAllowed && !chatBlocked),
// it tracks only executable /topics commands so a recall while queued or during the
// delayed-recall API await blocks hub-side opt-in or command execution without broadening
// tracking to ordinary group messages.
func ShouldQueueOwnerMessage(ev botcard.MessageEvent, botOpenID string, chatAllowed, chatBlocked bool) bool {
	msg := ev.Message
	if chatBlocked || ev.Sender.SenderType != "user" {
		return false
	}
	if !chatAllowed {
		return msg.ChatType != "p2p" && msg.ChatID != "" && IsExecutableTopicsCommand(ev)
	}
	if msg.ChatType == "p2p" || msg.ThreadID != "" || MentionsBot(msg.Mentions, botOpenID) {
		return true
	}
	return IsExecutableTopicsCommand(ev)
}

// ShouldAcceptRecall reports whether an inbound recall event may be processed for a chat.
// Allowed chats (the owner DM and opted-in topic groups) always enter recall handling;
// unlisted chats are accepted only when an exact unhanded-off queued owner message reference
// matches so pending hub-side /topics commands can be canceled locally without forwarding
// recalls to the assistant or relaxing gating for ordinary unlisted-group messages.
func ShouldAcceptRecall(chatAllowed, hasQueued bool) bool {
	return chatAllowed || hasQueued
}

// PostAwaitAllowed decides whether an inbound message may continue after VerifyInboundGate's
// delayed-recall check completes with apiRecalled == false.
//
// For tracked owner messages (hasQueued == true), identity is checked by stable (AppID, Domain)
// MessageRef equality rather than client pointer equality so same-app credential refreshes and
// reconnects preserve live delivery while cross-app switches, unpairing, and concurrent recalls
// remain strictly fail-closed.
//
// For untracked messages (hasQueued == false, such as pairing or guest messages), delivery is
// preserved across same-app client refreshes while disabled bots and cross-app switches are blocked.
func PostAwaitAllowed(
	hasQueued, queuedRecalled, canceled bool,
	queuedRef MessageRef,
	current, original ClientIdentity,
	currentOwner, chatID, messageID string,
) bool {
	if current == nil {
		return false
	}
	if !hasQueued {
		return SameClientIdentity(current, original)
	}
	if queuedRecalled || canceled || currentOwner == "" || chatID == "" || messageID == "" {
		return false
	}
	return queuedRef == NewMessageRef(current, currentOwner, chatID, messageID)
}

const (
	// LateRecallThreshold is the minimum message age before inbound dispatch verifies whether a
	// redelivered message was already recalled or deleted while the hub was disconnected or restarting.
	LateRecallThreshold = 60 * time.Second
	// DefaultLateRecallTimeout bounds the single message-existence check for late redeliveries.
	DefaultLateRecallTimeout = 5 * time.Second
)

// MessageReader reads a single message's items from the open platform.
type MessageReader interface {
	Message(ctx context.Context, messageID string) ([]botcard.Item, error)
}

// LateMessageRecalled verifies a delayed (>60s) inbound message against the open platform so a
// message recalled during a disconnect or restart never wakes the assistant. Real-time messages
// (<=60s or zero timestamp) incur zero API calls. Any non-recall failure (timeout, network error,
// 5xx, missing read permission, empty items) fails open so live messages are never dropped.
func LateMessageRecalled(baseCtx context.Context, client MessageReader, ev botcard.MessageEvent, now time.Time, timeout time.Duration, logf func(string, ...any)) bool {
	msgID := ev.Message.MessageID
	if client == nil || msgID == "" {
		return false
	}
	at := ev.At()
	if at.IsZero() || now.Sub(at) <= LateRecallThreshold {
		return false
	}
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	if timeout <= 0 {
		timeout = DefaultLateRecallTimeout
	}
	checkCtx, cancel := context.WithTimeout(baseCtx, timeout)
	defer cancel()
	items, err := client.Message(checkCtx, msgID)
	if err != nil {
		if botcard.MessageGone(err) {
			if logf != nil {
				logf("bots: dropping late recalled message %s (age=%s, code=%d)", msgID, now.Sub(at).Round(time.Second), botcard.ErrorCode(err))
			}
			return true
		}
		if logf != nil {
			logf("bots: late recall check for %s failed open (age=%s): %v", msgID, now.Sub(at).Round(time.Second), err)
		}
		return false
	}
	for _, it := range items {
		if (it.MessageID == msgID || (it.MessageID == "" && len(items) == 1)) && it.Deleted {
			if logf != nil {
				logf("bots: dropping late deleted message %s (age=%s)", msgID, now.Sub(at).Round(time.Second))
			}
			return true
		}
	}
	return false
}

// VerifyInboundGate runs the delayed (>60s) recall check outside any lock and then atomically commits
// the decision through commit under the caller's lock:
//   - when apiRecalled is true, commit marks any pending record canceled and returns false (drop);
//   - when apiRecalled is false (real-time, live item, or fail-open error), commit rechecks live
//     cancellation and identity validity so a recall arriving while the API call was in flight
//     blocks both assistant handoff and hub-side slash commands (such as /topics off).
//
// Returns true iff the message remains live and may proceed.
func VerifyInboundGate(
	baseCtx context.Context,
	client MessageReader,
	ev botcard.MessageEvent,
	now time.Time,
	timeout time.Duration,
	logf func(string, ...any),
	commit func(apiRecalled bool) (proceed bool),
) bool {
	apiRecalled := LateMessageRecalled(baseCtx, client, ev, now, timeout, logf)
	if commit == nil {
		return !apiRecalled
	}
	return commit(apiRecalled)
}

// Package channelroute picks the route key a channel message is bound by (#18002, #29174): from the channel's saved
// thread mode and the message's chat, topic and plugin thread identifiers. The assistant keeps one conversation per
// route key; a message without one goes to the channel's target.
//
//persona:layer library
package channelroute

import (
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/channel"
)

// Routing selects a route from the channel's saved choice and the message's available identifiers.
// An empty mode keeps the plugin's established thread routes, including groups with only an opaque thread key.
// A complete topic pair announces structured topic routing for a thread-capable plugin. Only per_chat_and_topic routes
// direct chats: each one, and each topic inside one, keeps its own conversation; the other modes send them to the
// channel's target. The zero Routing is the empty mode of a plugin without threads.
type Routing struct {
	mode          channel.ThreadMode
	legacyThreads bool
	policy        *policyConfig
}

// For is the routing of the channel v with the saved thread mode configured.
func For(v channel.View, configured channel.ThreadMode) Routing {
	return Routing{mode: configured, legacyThreads: v.Capabilities.Threads}
}

// Keys are a message's route keys: the primary one, an alias that reaches the same conversation, and the structured
// topic key when it is one of those two. The zero Keys has no route: the message goes to the channel's target.
type Keys struct {
	primary, alias string
	topic          string
	groupPrimary   bool // the primary and its alias are stable group and topic keys
	// directChat is the chat id of a bare top-level direct message (no topic) resolved under the empty legacy mode,
	// whose primary is the producer's unique per-message thread. It enables a pinned stable direct-chat route.
	directChat string
}

// Primary is the key the message's conversation is bound by; "" sends it to the channel's target.
func (k Keys) Primary() string { return k.primary }

// Alias is another key that reaches the same conversation, "" when there is none.
func (k Keys) Alias() string { return k.alias }

// Topic is the structured topic key when the primary key or the alias is one, else "".
func (k Keys) Topic() string { return k.topic }

// DirectChat is the chat id of a bare top-level direct message under legacy routing, else "".
func (k Keys) DirectChat() string { return k.directChat }

// Keys are the route keys of the message m.
func (r Routing) Keys(m channel.Message) Keys {
	if r.policy != nil {
		if legacyEquivalent(r.policy.private, r.policy.group) && !r.matchesGroupOverride(m) {
			// For a legacy-equivalent channel policy, a message that matches no group override keeps the exact legacy
			// keys (including the guest window and incomplete identifier fallbacks); a matched group message still uses
			// the override policy.
			return Routing{mode: ProjectMode(r.policy.private, r.policy.group), legacyThreads: r.legacyThreads}.legacyKeys(m)
		}
		if m.GuestWindowRoute && r.policy.private != channel.PrivatePolicyPerChat() {
			// The full-session visitor anchor is an internal legacy mechanism. Under the target private policy it keeps
			// the shipped empty-mode behavior (opaque thread primary rewritten to the stable direct-chat key); the
			// per-chat policy already owns that key natively and must not collapse topics into the window.
			return Routing{mode: "", legacyThreads: r.legacyThreads}.legacyKeys(m)
		}
		return r.policyKeys(m)
	}
	return r.legacyKeys(m)
}

// matchesGroupOverride reports whether m is a group-like message whose chat has a per-group override.
func (r Routing) matchesGroupOverride(m channel.Message) bool {
	if r.policy == nil || !isGroupLike(m.ChatKind.Known()) {
		return false
	}
	_, ok := r.policy.overrides[strings.TrimSpace(m.ChatID)]
	return ok
}

func (r Routing) legacyKeys(m channel.Message) Keys {
	legacy := strings.TrimSpace(m.Thread)
	chatID, topicID := strings.TrimSpace(m.ChatID), strings.TrimSpace(m.TopicID)
	kind := m.ChatKind.Known()
	var topic string
	perChat := r.mode == channel.ThreadModePerChatAndTopic
	if (kind != channel.ChatKindDirect || perChat) && chatID != "" && topicID != "" {
		topic = TopicKey(chatID, topicID)
	}
	var primary, directChat string
	switch r.mode {
	case "":
		if r.legacyThreads {
			primary = legacy
			if topic != "" {
				primary = topic
			}
			// A bare top-level direct message (no original topic id) keeps its unique per-message thread as primary;
			// remember its chat so a pinned stable direct-chat route can take it after MatchingKeys. A message carrying
			// a topic id stays on its stable chat:root thread even though legacy routing renders topic as empty here.
			if topicID == "" && chatID != "" && kind == channel.ChatKindDirect {
				directChat = chatID
			}
		}
	case channel.ThreadModePerGroupAndTopic, channel.ThreadModePerTopic:
		switch {
		case kind == channel.ChatKindDirect:
		case topic != "":
			primary = topic
		case kind == channel.ChatKindGroup && topicID == "":
			if r.mode == channel.ThreadModePerGroupAndTopic && chatID != "" {
				primary = GroupKey(chatID)
			}
		default:
			primary = legacy
		}
	case channel.ThreadModePerChatAndTopic:
		switch {
		case topic != "":
			primary = topic
		case topicID != "" || chatID == "":
			primary = legacy
		case kind == channel.ChatKindGroup:
			primary = GroupKey(chatID)
		case kind == channel.ChatKindDirect:
			primary = DirectKey(chatID)
		default:
			primary = legacy
		}
	}
	keys := Keys{primary: primary, directChat: directChat}
	if legacy != "" && topic != "" && legacy != topic {
		switch primary {
		case legacy:
			keys.alias = topic
		case topic:
			keys.alias = legacy
		}
	}
	if keys.primary == topic || keys.alias == topic {
		keys.topic = topic
	}
	if m.GuestWindowRoute && r.mode == "" && r.legacyThreads && chatID != "" && kind == channel.ChatKindDirect && keys.Primary() != "" {
		// Full-session visitor anchor on the shipped default legacy routing: bind the stable private-chat window key
		// as primary and the answer thread's own chat:root key as alias, so the main window and the answer topic share
		// one conversation through the ordinary dual-key path. In per_chat_and_topic the product semantics already
		// keep a chat window and each topic separate, so that explicit mode is left untouched. This in-process hint is
		// set only by the guest binder and never accepted from a plugin payload.
		keys.alias = keys.primary
		keys.primary = DirectKey(chatID)
		keys.directChat = ""
	}
	return keys
}

// TopicKey is the route key of the topic topicID in the chat chatID. The length prefix keeps chat and topic identifiers
// unambiguous even when they contain colons.
func TopicKey(chatID, topicID string) string {
	return "v2:topic:" + strconv.Itoa(len(chatID)) + ":" + chatID + ":" + topicID
}

// GroupKey is the route key of the group chat chatID.
func GroupKey(chatID string) string { return "v2:group:" + chatID }

// DirectKey is the route key of the direct chat chatID.
func DirectKey(chatID string) string { return "v2:direct:" + chatID }

// GuestThreadMessage is the owner-style message a full-session visitor answer roots in: the answer topic root is
// rootID (the visitor request id, or an extension-verified older topic root), so the owner's in-topic reply resolves
// to the same keys whether the channel uses the legacy thread key or structured topic routing.
func GuestThreadMessage(chatID, rootID string) channel.Message {
	return channel.Message{ChatID: chatID, ChatKind: channel.ChatKindDirect, TopicID: rootID, Thread: chatID + ":" + rootID, GuestWindowRoute: true}
}

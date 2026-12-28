// Package larkxdm admits allowlisted Lark private-DM guest requests before they reach the assistant.
//
//persona:layer application
package larkxdm

import (
	"context"
	"encoding/json"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/extmgr/guestdm"
)

const (
	// channelID is this policy's own channel contribution id. The manager root
	// never names it; the composition root registers this service for it.
	channelID        = "larkx"
	guestVersion     = 1
	modeOff          = "off"
	modeShadow       = "shadow"
	modeConfirm      = "all_confirm"
	modeAuto         = "auto"
	defaultHourly    = 8
	defaultDaily     = 30
	questionMax      = 2000
	answerMax        = 3000
	defaultIdleHours = 24
	maxSummarySlugs  = 32
	guestBusy        = "guest_busy"
)

type topicRule struct {
	Sender string `json:"sender_id"`
	Allow  string `json:"allow"`
	Deny   string `json:"deny"`
}

type guestPolicy struct {
	Plain     bool        `json:"guest_dm_plain"`
	Scope     string      `json:"guest_group_scope"`
	Groups    []string    `json:"guest_groups"`
	Excluded  []string    `json:"guest_excluded_groups"`
	Allow     string      `json:"guest_topic_allow"`
	Deny      string      `json:"guest_topic_deny"`
	Overrides []topicRule `json:"guest_topic_overrides"`
}

type config struct {
	rules            guestRules
	policy           guestPolicy
	enabled          bool
	mode             string
	senders          map[string]bool
	chats            map[string]bool
	projects         []string
	topics           []string
	memory           []string
	mainSummaries    []string
	ownerNote        string
	visitorRules     []visitorRule
	readonlyTools    bool
	fullSession      bool
	review           string
	reviewError      string
	reviewPrompt     string
	guestPrompt      string
	holdNotice       string
	hourly           int
	daily            int
	questionMax      int
	answerMax        int
	idleHours        int
	workspaceEnabled bool
	workspaceGrants  []workspaceGrant
}

// visitorRule is one sender+chat-specific rules text. An empty Chat matches every direct chat of that sender.
type visitorRule struct {
	Sender string `json:"sender_id"`
	Chat   string `json:"chat_id"`
	Rules  string `json:"rules"`
}

type descriptor struct {
	Version   int    `json:"version"`
	SenderID  string `json:"sender_id"`
	ChatID    string `json:"chat_id"`
	Trigger   string `json:"trigger"`
	RequestID string `json:"request_id"`
}

type message struct {
	ID       string      `json:"id"`
	Text     string      `json:"text"`
	ChatID   string      `json:"chat_id"`
	ChatKind string      `json:"chat_kind"`
	Owner    *bool       `json:"owner"`
	Guest    *descriptor `json:"guest"`
	Context  string      `json:"context"`
	Quote    string      `json:"quote"`
	Forward  string      `json:"forward"`
	Thread   string      `json:"thread"`
	Topic    string      `json:"topic"`
	// TopicRoot is the existing topic root a verified in-topic visitor request was written under. It is routing
	// metadata only; admission still rejects thread/context/quote bundles that could carry owner context.
	TopicRoot string            `json:"topic_root"`
	Images    []json.RawMessage `json:"images"`
	Files     []json.RawMessage `json:"files"`
}

// Host is the manager surface needed by admission and hand-over. It is the
// neutral guestdm port, aliased so this component's call sites and tests keep
// their package-local name.
type Host = guestdm.Host

// seenRequest records the result of the most recent hand-over attempt for a message id. A retry must recover
// the positive receipt after a lost response without starting another turn, while a topic-gate miss stays silent.
const (
	seenPending  = "pending"
	seenAdmitted = "admitted"
	seenIgnored  = "ignored"
)

type seenRequest struct {
	at      time.Time
	outcome string
	channel string
}

// NewService assembles the larkx visitor policy for its own channel contribution. The composition root calls this
// without naming the channel id; the manager root selects it generically by the call's contribution.
func NewService() guestdm.Service {
	return guestdm.NewRegistry(map[string]guestdm.Policy{channelID: &Service{}})
}

// Service owns process-local duplicate, busy and rate-limit state.
type Service struct {
	mu        sync.Mutex
	seen      map[string]seenRequest
	hours     map[string][]time.Time
	days      map[string][]time.Time
	running   map[string]bool
	workspace map[context.Context]context.CancelFunc
}

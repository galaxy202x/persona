package historyadapt

import (
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

// Private POST /step v1 over the installed program's existing HTTP slot.
// A round has one live installation and one outstanding page. Each response
// echoes Version and Round and names exactly one operation. Reject mismatched
// versions (update required), unknown fields, stale or foreign references,
// changed authority and operations with fields from another operation.
// References are opaque, local to this round and never checkpointed.
const stepVersion = 1

type stepRequest struct {
	Version int          `json:"version"`
	Round   string       `json:"round"`
	Now     time.Time    `json:"now"`
	Sources []stepSource `json:"sources"`
	Page    *stepPage    `json:"page,omitempty"` // only until commit or end of round
}

type stepSource struct {
	Ref         string                  `json:"ref"`
	State       string                  `json:"state,omitempty"`
	Requeue     bool                    `json:"requeue,omitempty"`
	ModeChanged bool                    `json:"mode_changed,omitempty"`
	Anchors     bool                    `json:"anchors,omitempty"`
	Local       bool                    `json:"local,omitempty"`
	Limit       int                     `json:"limit"`
	Settings    history.KBHistorySource `json:"settings"` // RunLast and DeferChats contain chat refs only
	Chats       []stepChat              `json:"chats"`
}

type stepChat struct {
	Ref          string                 `json:"ref"`
	Plan         history.ReadPlan       `json:"plan"`
	Cutoff       time.Time              `json:"cutoff,omitzero"`
	State        string                 `json:"state,omitempty"`
	Before       string                 `json:"before,omitempty"`    // reference to the current backward boundary
	Positions    *history.PositionState `json:"positions,omitempty"` // zero-based relative message positions
	Ring         []stepMessage          `json:"ring,omitempty"`      // buffered messages, newest first
	Older        int                    `json:"older,omitempty"`
	OlderMention int                    `json:"older_mention,omitempty"`
	RetryAt      time.Time              `json:"retry_at,omitzero"`
	Retries      int                    `json:"retries,omitempty"`
	Stalls       int                    `json:"stalls,omitempty"`
	ZeroYield    int                    `json:"zero_yield,omitempty"`
	RetryLast    int64                  `json:"retry_last,omitempty"`
}

type stepMessage struct {
	Ref      string    `json:"ref"`
	Position *int64    `json:"position,omitempty"` // absent for an opaque position
	At       time.Time `json:"at"`
	Mine     bool      `json:"mine,omitempty"`
	Mention  bool      `json:"mention,omitempty"` // effective after exclusions
}

type stepPage struct {
	Ref          string        `json:"ref"`
	Chat         string        `json:"chat"`
	Op           string        `json:"op"`
	Messages     []stepMessage `json:"messages,omitempty"` // oldest first for read, connector order for anchors
	More         bool          `json:"more,omitempty"`
	Next         string        `json:"next,omitempty"` // opaque boundary ref, never a cursor
	Stuck        bool          `json:"stuck,omitempty"`
	Unreadable   bool          `json:"unreadable,omitempty"`
	Deferred     bool          `json:"deferred,omitempty"`
	Reason       string        `json:"reason,omitempty"` // closed code, never connector prose
	Retry        bool          `json:"retry,omitempty"`
	Remaining    int64         `json:"remaining,omitempty"`
	ProvenLo     *int64        `json:"proven_lo,omitempty"`
	ProvenHi     *int64        `json:"proven_hi,omitempty"`
	LocalOnly    bool          `json:"local_only,omitempty"`
	Order        string        `json:"order,omitempty"`
	Stop         bool          `json:"stop,omitempty"`
	RetryAfterMS int64         `json:"retry_after_ms,omitempty"`
}

type stepResponse struct {
	Version int    `json:"version"`
	Round   string `json:"round"`
	Op      string `json:"op"`

	// read and anchors require no pending page, an approved chat and
	// 0 <= limit <= source limit. read uses the chat's exact Before
	// reference (empty on first read), OR a positional query with direction
	// before/after/around and a position within an authorized anchor window
	// or its adjacent exclusive boundary. A positional read cannot advance
	// the backward cursor. anchors requires search support, an in-scope
	// [since,until] and optional local support. Continue only with the last
	// search Next in that same window (as before). No raw cursor input.
	Chat      string    `json:"chat,omitempty"`
	Limit     int       `json:"limit,omitempty"`
	Before    string    `json:"before,omitempty"`
	Direction string    `json:"direction,omitempty"`
	Position  *int64    `json:"position,omitempty"`
	Since     time.Time `json:"since,omitzero"`
	Until     time.Time `json:"until,omitzero"`
	Local     bool      `json:"local,omitempty"`

	// commit consumes exactly the pending page. For read, partition every
	// message and prior ring ref exactly once. Keep direct matches, prove
	// context from real anchors, buffer only the unresolved edge and drop
	// only exclusions. For anchors, omit all four lists to record actual
	// hits only. Cover is an optional inclusive positional interval proved
	// by this read. Finish requires complete coverage or a terminal backward
	// page, never a search result, stall, wait or retry. Only the host
	// derives cursors, counts, identity and body from the original page.
	Page    string    `json:"page,omitempty"`
	Keep    []string  `json:"keep,omitempty"`
	Context []string  `json:"context,omitempty"`
	Buffer  []string  `json:"buffer,omitempty"`
	Drop    []string  `json:"drop,omitempty"`
	Cover   *[2]int64 `json:"cover,omitempty"`
	Finish  bool      `json:"finish,omitempty"`

	// wait ends the round without advancing. wake_at must be in the future.
	// Echo Page if pending (retry that checkpoint), otherwise omit Page.
	// done ends a round with no pending page and changes no chat state.
	UntilWait time.Time `json:"wake_at,omitzero"`
}

// One page (sources shortened to the fields needed for this example):
//
//	{"version":1,"round":"r","now":"2026-01-01T00:00:00Z","sources":[{"ref":"s","limit":20,"settings":{},"chats":[{"ref":"c","plan":{"read":true,"whole":true}}]}]}
//	{"version":1,"round":"r","op":"read","chat":"c","limit":20}
//
// The next request carries the same facts plus this page:
//
//	{"ref":"p","chat":"c","op":"read","messages":[{"ref":"m","at":"2025-12-31T12:00:00Z","mine":true}]}
//	{"version":1,"round":"r","op":"commit","page":"p","keep":["m"],"finish":true}
//
// On success the next request has no page and c.state is "done".

package agy

import (
	"strings"
	"sync"

	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
)

// CompactionCursor tracks observed AGY transcript checkpoints and pending
// explicit /compact commands so native compactions arm context recovery once
// without double-firing on explicit /compact checkpoints.
type CompactionCursor struct {
	mu              sync.Mutex
	seen            map[string]struct{}
	lastInput       string
	explicitPending int // accepted commands whose checkpoints have not been observed yet
}

// NewCompactionCursor creates a CompactionCursor sized for initial checkpoints.
func NewCompactionCursor(initialCap int) *CompactionCursor {
	return &CompactionCursor{seen: make(map[string]struct{}, initialCap)}
}

// IsLocalCompactionRuntime reports whether a runtime hello describes a local
// Antigravity CLI runtime (default or managed profile), excluding daemons,
// remote agents, and desktop runtimes.
func IsLocalCompactionRuntime(agent, runtimeID, daemon string, remoteAgent bool) bool {
	if agent == "" {
		agent = runtimeID
	}
	return agent == "agy" && daemon == "" && !remoteAgent &&
		runtimeID != "antigravity-desktop" && runtimeID != "desktop-agy" && runtimeID != "agy-remote"
}

// ResolveCompactionRoot returns dir when it contains conversation, otherwise
// falls back to knownRoot(conversation).
func ResolveCompactionRoot(dir, conversation string, knownRoot func(string) string) string {
	if dir != "" && HasConversation(dir, conversation) {
		return dir
	}
	if knownRoot != nil {
		return knownRoot(conversation)
	}
	return ""
}

// ObserveCompaction initializes or advances the compaction cursor for id under
// mu and reports whether an unanticipated native compaction requires recovery.
func ObserveCompaction(mu *sync.Mutex, cursors *map[string]*CompactionCursor, id string, startedNew, readable bool, checkpoints []agytranscript.AgyCheckpoint, lastInput string) (*CompactionCursor, bool) {
	if mu == nil || cursors == nil {
		return nil, false
	}
	mu.Lock()
	defer mu.Unlock()
	cursor := (*cursors)[id]
	known := cursor != nil
	if !known && (readable || startedNew) {
		cursor = NewCompactionCursor(len(checkpoints))
		if *cursors == nil {
			*cursors = make(map[string]*CompactionCursor)
		}
		(*cursors)[id] = cursor
	}
	if !readable {
		return cursor, false
	}
	return cursor, cursor.Observe(checkpoints, lastInput, known)
}

// CompactionSessionEligible reports whether a session should participate in
// native AGY compaction recovery.
func CompactionSessionEligible(remoteAgent, assistant, runtimeAssistant, taskExecution, isMain bool) bool {
	return !remoteAgent && (assistant || runtimeAssistant || taskExecution || isMain)
}

// CompactionConversationID extracts the valid AGY conversation UUID from a
// default companion session ID ("agy-<uuid>").
func CompactionConversationID(id string, validID func(string) bool) (string, bool) {
	return CompactionConversationIDForRuntime(id, "", validID)
}

// CompactionConversationIDForRuntime extracts the valid AGY conversation UUID
// from a companion session ID belonging to runtimeID ("<runtimeID>-<uuid>"),
// falling back to the default "agy-" prefix when runtimeID is empty.
func CompactionConversationIDForRuntime(id, runtimeID string, validID func(string) bool) (string, bool) {
	prefix := "agy-"
	if runtimeID != "" {
		prefix = runtimeID + "-"
	}
	conversation, ok := strings.CutPrefix(id, prefix)
	if !ok || (validID != nil && !validID(conversation)) {
		return "", false
	}
	return conversation, true
}

// Observe processes the latest transcript checkpoints and lastInput, returning
// true when an unanticipated native compaction requires context recovery.
// When known is false, the first readable transcript establishes the baseline
// without arming recovery.
func (c *CompactionCursor) Observe(checkpoints []agytranscript.AgyCheckpoint, lastInput string, known bool) bool {
	if c == nil {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.seen == nil {
		c.seen = make(map[string]struct{}, len(checkpoints))
	}
	var unmarkedBeforeNextInput int
	needsRecovery := false
	for _, checkpoint := range checkpoints {
		if _, seen := c.seen[checkpoint.Key()]; seen {
			continue
		}
		c.seen[checkpoint.Key()] = struct{}{}
		if checkpoint.AfterInput() == c.lastInput && c.explicitPending > 0 {
			if checkpoint.Explicit() {
				c.explicitPending--
			} else {
				unmarkedBeforeNextInput++
			}
		} else if !checkpoint.Explicit() {
			needsRecovery = true
		}
	}
	// If the export omits the /compact input, match one unmarked checkpoint to each accepted
	// command from the same turn, after accounting for the checkpoints with an explicit marker.
	needsRecovery = needsRecovery || unmarkedBeforeNextInput > c.explicitPending
	c.explicitPending = max(0, c.explicitPending-unmarkedBeforeNextInput)
	if lastInput != c.lastInput {
		c.lastInput, c.explicitPending = lastInput, 0
	}
	return known && needsRecovery
}

// MarkExplicitPending records an accepted explicit /compact command whose
// transcript checkpoint has not yet been observed.
func (c *CompactionCursor) MarkExplicitPending() {
	if c == nil {
		return
	}
	c.mu.Lock()
	c.explicitPending++
	c.mu.Unlock()
}

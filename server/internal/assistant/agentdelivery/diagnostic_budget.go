package agentdelivery

import (
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/textfmt"
)

const (
	// DefaultDiagnosticExcerptBytes caps oversized tool/diagnostic text embedded in delivery and supervision prompts.
	DefaultDiagnosticExcerptBytes = 3000

	// DefaultCompactionEscalationThreshold is the compaction cycle count after which a worker should checkpoint and
	// hand off to a fresh session instead of continuing to thrash near context limits.
	DefaultCompactionEscalationThreshold = 2
)

// BoundDiagnosticExcerpt bounds text to at most maxBytes UTF-8 bytes using head+tail preservation when oversized.
// If artifactPath is non-empty and truncation occurs, an artifact pointer notice is preserved within maxBytes.
func BoundDiagnosticExcerpt(text, artifactPath, label string, maxBytes int) string {
	text = strings.ToValidUTF8(text, "")
	if maxBytes <= 0 {
		maxBytes = DefaultDiagnosticExcerptBytes
	}
	if len(text) <= maxBytes {
		return text
	}
	artifactPath = strings.TrimSpace(artifactPath)
	var suffix string
	if artifactPath != "" {
		suffix = fmt.Sprintf("\n[full output artifact: %s]", artifactPath)
		if len(suffix) >= maxBytes-64 {
			maxPath := max(8, maxBytes/3)
			suffix = fmt.Sprintf("\n[full output artifact: %s]", textfmt.ClipBytes(artifactPath, maxPath))
		}
	}
	avail := maxBytes - len(suffix)
	if avail <= 32 {
		return textfmt.ClipBytes(text+suffix, maxBytes)
	}
	shaped := textfmt.ShapeHeadTail(text, avail, label)
	if len(shaped) > avail {
		shaped = textfmt.ClipBytes(shaped, avail)
	}
	out := shaped + suffix
	if len(out) > maxBytes {
		return textfmt.ClipBytes(out, maxBytes)
	}
	return out
}

type compactionEntry struct {
	count      int
	compacting bool
	lastAt     time.Time
}

// CompactionCycleTracker tracks per-session compaction cycles so repeated compactions trigger clean checkpoint-handoff advice.
type CompactionCycleTracker struct {
	mu        sync.Mutex
	threshold int
	sessions  map[[2]string]*compactionEntry
}

// NewCompactionCycleTracker creates a tracker with threshold (defaults to DefaultCompactionEscalationThreshold when <= 0).
func NewCompactionCycleTracker(threshold int) *CompactionCycleTracker {
	if threshold <= 0 {
		threshold = DefaultCompactionEscalationThreshold
	}
	return &CompactionCycleTracker{threshold: threshold}
}

func (t *CompactionCycleTracker) effectiveThreshold() int {
	if t == nil || t.threshold <= 0 {
		return DefaultCompactionEscalationThreshold
	}
	return t.threshold
}

// RecordCompaction increments the compaction count for (machineID, sessionID) and returns the updated count.
func (t *CompactionCycleTracker) RecordCompaction(machineID, sessionID string, at time.Time) int {
	if t == nil || machineID == "" || sessionID == "" {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.sessions == nil {
		t.sessions = make(map[[2]string]*compactionEntry)
	}
	key := [2]string{machineID, sessionID}
	e := t.sessions[key]
	if e == nil {
		e = &compactionEntry{}
		t.sessions[key] = e
	}
	e.count++
	e.compacting = true
	e.lastAt = at
	return e.count
}

// ObserveSession updates compaction state from periodic fleet snapshots, incrementing only on compacting=false -> true transitions.
func (t *CompactionCycleTracker) ObserveSession(machineID, sessionID string, compacting bool, at time.Time) (int, bool) {
	if t == nil || machineID == "" || sessionID == "" {
		return 0, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if !compacting {
		if e := t.sessions[[2]string{machineID, sessionID}]; e != nil {
			e.compacting = false
			return e.count, false
		}
		return 0, false
	}
	if t.sessions == nil {
		t.sessions = make(map[[2]string]*compactionEntry)
	}
	key := [2]string{machineID, sessionID}
	e := t.sessions[key]
	if e == nil {
		e = &compactionEntry{}
		t.sessions[key] = e
	}
	if e.compacting {
		return e.count, false
	}
	e.compacting = true
	e.count++
	e.lastAt = at
	return e.count, true
}

// Count returns the observed compaction cycles for (machineID, sessionID).
func (t *CompactionCycleTracker) Count(machineID, sessionID string) int {
	if t == nil || machineID == "" || sessionID == "" {
		return 0
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if e := t.sessions[[2]string{machineID, sessionID}]; e != nil {
		return e.count
	}
	return 0
}

// NeedsCheckpointHandoff reports whether (machineID, sessionID) has reached the compaction escalation threshold.
func (t *CompactionCycleTracker) NeedsCheckpointHandoff(machineID, sessionID string) bool {
	return t.Count(machineID, sessionID) >= t.effectiveThreshold()
}

// Reset removes tracking state for a closed or retired session.
func (t *CompactionCycleTracker) Reset(machineID, sessionID string) {
	if t == nil || machineID == "" || sessionID == "" {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	delete(t.sessions, [2]string{machineID, sessionID})
}

// CheckpointHandoffAdvice returns structured escalation guidance once a session hits the threshold, or "" otherwise.
func (t *CompactionCycleTracker) CheckpointHandoffAdvice(machineID, sessionID string) string {
	count := t.Count(machineID, sessionID)
	threshold := t.effectiveThreshold()
	if count < threshold {
		return ""
	}
	sid := sessionID
	if len(sid) > 12 {
		sid = sid[:12]
	}
	return fmt.Sprintf("Compaction cycle escalation: worker session %s has compacted %d time(s) (>= %d) and is at risk of repeating context-limit thrashing. Checkpoint progress to files/artifacts and hand off remaining steps to a fresh worker session.",
		sid, count, threshold)
}

// AppendCheckpointHandoffAdvice appends escalation advice to note when (machineID, sessionID) reached the compaction threshold.
func AppendCheckpointHandoffAdvice(note string, tracker *CompactionCycleTracker, machineID, sessionID string) string {
	advice := tracker.CheckpointHandoffAdvice(machineID, sessionID)
	if advice == "" || strings.Contains(note, "Compaction cycle escalation:") {
		return note
	}
	if strings.TrimSpace(note) == "" {
		return advice
	}
	return note + "\n" + advice
}

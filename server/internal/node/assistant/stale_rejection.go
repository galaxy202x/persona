package assistant

import (
	"crypto/sha256"
	"sync"
	"time"
)

// The reason identifies the first failed guard. Runtime and transcript
// values never become log fields.
const (
	StaleAllowed uint8 = iota
	StaleRecovering
	staleTasks
	staleNotWorking
	staleSilent
	staleRecordUnknown
	staleRecordActive
	staleRecordRecent
	staleTranscriptMissing
	staleTranscriptUnknown
	staleTranscriptOpen
	StaleStateChanged
)

var rejectionNames = [...]string{
	StaleRecovering:        "recovering",
	staleTasks:             "background_tasks",
	staleNotWorking:        "not_turn_work",
	staleRecordUnknown:     "record_unknown",
	staleRecordActive:      "record_active",
	staleRecordRecent:      "record_recent",
	staleTranscriptMissing: "transcript_missing",
	staleTranscriptUnknown: "transcript_unknown",
	staleTranscriptOpen:    "transcript_open",
	StaleStateChanged:      "state_changed",
}

func StaleProbeRejection(anyWorking, staleWorking, recovering bool, tasks int, quiet time.Duration, now, last time.Time, timing StaleTurnTiming) uint8 {
	switch {
	case !anyWorking || quiet < timing.Quiet():
		return staleSilent
	case recovering:
		return StaleRecovering
	case StaleCheckDue(staleWorking, quiet, now, last, timing):
		return StaleAllowed
	case tasks != 0:
		return staleTasks
	case !staleWorking:
		return staleNotWorking
	default:
		return staleSilent
	}
}

// Resolve the path only after the original idle check passes.
func ClaudeEvidenceRejection(status string, since, now time.Time, ok bool, timing StaleTurnTiming, id string, pathFor func(string) string) uint8 {
	if !ClaudeRuntimeRecordIdle(status, since, now, ok, timing) {
		switch {
		case !ok:
			return staleRecordUnknown
		case status != "idle" && status != "shell":
			return staleRecordActive
		case since.IsZero():
			return staleRecordUnknown
		default:
			return staleRecordRecent
		}
	}
	path := pathFor(id)
	if path == "" {
		return staleTranscriptMissing
	}
	over, known := TranscriptTurnOver(path)
	if !known {
		return staleTranscriptUnknown
	}
	if !over {
		return staleTranscriptOpen
	}
	return StaleAllowed
}

type rejectionKey struct {
	session [sha256.Size]byte
	reason  uint8
}

const maxRejectionKeys = 4096

type rejectionLog struct {
	mu    sync.Mutex
	until map[rejectionKey]time.Time
	sweep time.Time
}

// Keep the window across process replacements and node reconnects.
var staleRejections rejectionLog

func LogStaleRejection(id string, reason uint8, quiet time.Duration, logf func(string, ...any)) {
	staleRejections.log(id, reason, quiet, logf)
}

func (l *rejectionLog) log(id string, reason uint8, quiet time.Duration, logf func(string, ...any)) {
	if logf == nil || int(reason) >= len(rejectionNames) || rejectionNames[reason] == "" {
		return
	}
	key := rejectionKey{sha256.Sum256([]byte(id)), reason}
	if l.allow(key) {
		logf("assistant %x: stale turn rejected reason=%s quiet=%s", key.session[:6], rejectionNames[reason], quiet.Round(time.Second))
	}
}

func (l *rejectionLog) allow(key rejectionKey) bool {
	const window = 5 * time.Minute
	l.mu.Lock()
	defer l.mu.Unlock()
	now := time.Now()
	if now.Before(l.until[key]) {
		return false
	}
	if !now.Before(l.sweep) {
		l.sweep = now.Add(window)
		atCapacity := len(l.until) == maxRejectionKeys
		for k, expiry := range l.until {
			if !now.Before(expiry) {
				delete(l.until, k)
			} else if atCapacity && expiry.Before(l.sweep) {
				l.sweep = expiry
			}
		}
		if len(l.until) == 0 {
			l.until = nil
		}
	}
	// Preserve live windows at capacity. Drop new diagnostics until a slot expires.
	if len(l.until) >= maxRejectionKeys {
		return false
	}
	if l.until == nil {
		l.until = make(map[rejectionKey]time.Time)
	}
	l.until[key] = now.Add(window)
	if len(l.until) == maxRejectionKeys {
		l.sweep = time.Time{} // Sweep on the next miss, even within the window.
	}
	return true
}

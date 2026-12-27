package runtimereg

import (
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// AwayOf is what a runtime that left still lists: its rows whose conversation
// is a transcript here, as not-running rows, the transcript of each by session
// id, the sessions each ran in before it (earlier_transcripts), and when its
// last connection left.
type awayOf struct {
	// CodexThreads only vetoes stop probes. These IDs must not become away
	// display rows or addresses for the Claude transcript reader.
	CodexThreads map[string]bool
	Rows         []proto.Session
	Transcripts  map[string]string
	Earlier      map[string][]string
	Gone         time.Time
}

// Away is the node kernel's retained away-runtime record.
type Away = awayOf

// awayRow turns a row of a runtime that left into the not-running row the node
// keeps listing: no work the runtime said it ran, no takeover under way, and
// only read/send controls.
func awayRow(s proto.Session) proto.Session {
	s.Status, s.Queued, s.Background = proto.StatusOffline, nil, nil
	if s.Hierarchy != nil && len(s.Hierarchy.QueuedUnconfirmed) > 0 {
		h := *s.Hierarchy
		h.QueuedUnconfirmed = nil
		s.Hierarchy = &h
	}
	s.Starting, s.StartError = false, ""
	if p := s.AskingParentSessionID(); p != "" {
		s.SetAskingParentSessionID("")
		s.IsSubagent, s.ParentSessionID = true, p
	}
	if c := s.Capabilities; c != nil {
		cp := *c
		cp.SupervisionPolicy = false
		cp.Fork = false
		cp.Interrupt, cp.Close, cp.Rename, cp.Modes, cp.Model = false, proto.CanModes(false), proto.CanModes(false), proto.CanModes(false), proto.CanModes(false)
		cp.Rewind, cp.RewindCode = proto.CanModes(false), proto.CanModes(false)
		cp.EditInPlace = false
		cp.QueueEdit, cp.QueueSendNow = cp.Close, cp.Close
		s.Capabilities = &cp
	}
	return s
}

// BuildAway collects h's transcript-backed rows into an Away record. daemon
// runtimes have no transcripts on this machine, so they produce nothing.
func BuildAway(daemon string, sessions []proto.Session, transcripts map[string]string, earlier map[string][]string, now time.Time) (Away, bool) {
	var a Away
	if daemon != "" {
		return a, false
	}
	for _, s := range sessions {
		t := transcripts[s.SessionID]
		if t == "" {
			continue
		}
		if a.Transcripts == nil {
			a.Transcripts = map[string]string{}
		}
		a.Rows = append(a.Rows, awayRow(s))
		a.Transcripts[s.SessionID] = t
		if e := earlier[s.SessionID]; e != nil {
			if a.Earlier == nil {
				a.Earlier = map[string][]string{}
			}
			a.Earlier[s.SessionID] = e
		}
	}
	if len(a.Rows) == 0 {
		return a, false
	}
	a.Gone = now
	return a, true
}

// withinRetention reports whether gone is at or before now and within keep.
// Negative elapsed durations (backward wall-clock steps) are treated as expired.
func withinRetention(gone, now time.Time, keep time.Duration) bool {
	elapsed := now.Sub(gone)
	return elapsed >= 0 && elapsed <= keep
}

// activeAwayIDs returns the runtimes that left within keep, id-sorted, without
// mutating away.
func activeAwayIDs(away map[string]Away, now time.Time, keep time.Duration) []string {
	ids := make([]string, 0, len(away))
	for id, a := range away {
		if withinRetention(a.Gone, now, keep) {
			ids = append(ids, id)
		}
	}
	sort.Strings(ids)
	return ids
}

// awayIDs returns the runtimes that left within keep, id-sorted, and drops
// those past the window.
func awayIDs(away map[string]Away, now time.Time, keep time.Duration) []string {
	ids := make([]string, 0, len(away))
	for id, a := range away {
		if !withinRetention(a.Gone, now, keep) {
			delete(away, id)
			continue
		}
		ids = append(ids, id)
	}
	sort.Strings(ids)
	return ids
}

// AppendAway appends the rows of runtimes that left within keep that are not
// owned by any connected runtime, deduplicated by session id.
func AppendAway(dst []proto.Session, away map[string]Away, owned func(string) bool, now time.Time, keep time.Duration) []proto.Session {
	if len(away) == 0 {
		return dst
	}
	var seen map[string]bool
	for _, id := range awayIDs(away, now, keep) {
		for i := range away[id].Rows {
			sid := away[id].Rows[i].SessionID
			if (owned != nil && owned(sid)) || seen[sid] {
				continue
			}
			if seen == nil {
				seen = map[string]bool{}
			}
			seen[sid] = true
			dst = append(dst, away[id].Rows[i])
		}
	}
	return dst
}

// AwayEarlier returns the earlier sessions of id when it is a transcript row
// of a runtime that left within keep, using the same runtime-id order as
// AppendAway.
func AwayEarlier(away map[string]Away, id string, now time.Time, keep time.Duration) []string {
	for _, rtID := range activeAwayIDs(away, now, keep) {
		a := away[rtID]
		if a.Transcripts[id] != "" {
			return a.Earlier[id]
		}
	}
	return nil
}

// AwayTranscript returns the transcript of id when it is a row of a runtime
// that left within keep, "" otherwise, using the same runtime-id order as
// AppendAway.
func AwayTranscript(away map[string]Away, id string, now time.Time, keep time.Duration) string {
	for _, rtID := range activeAwayIDs(away, now, keep) {
		if t := away[rtID].Transcripts[id]; t != "" {
			return t
		}
	}
	return ""
}

// RetainCodexThreads remembers local ownership across a runtime disconnect
// until the runtime republishes its inventory or the normal away window ends.
func RetainCodexThreads(a Away, daemon string, threads map[string]string, now time.Time) Away {
	if daemon == "" && len(threads) > 0 {
		a.CodexThreads = make(map[string]bool, len(threads))
		for _, id := range threads {
			a.CodexThreads[id] = true
		}
		a.Gone = now
	}
	return a
}

// NamesNativeThread checks the reverse mapping, including claims shared by
// multiple runtime rows. Picking a single display owner can hide a live claim.
func NamesNativeThread(id, thread string, claims, transcripts map[string]string) bool {
	for _, raw := range claims {
		if raw == thread {
			return true
		}
	}
	for _, raw := range transcripts {
		if raw == id || raw == thread {
			return true
		}
	}
	return false
}

// AwayHoldsThread includes a disconnected runtime until its retention window expires.
func AwayHoldsThread(away map[string]Away, id, thread string, now time.Time, keep time.Duration) bool {
	for _, a := range away {
		if withinRetention(a.Gone, now, keep) && (a.CodexThreads[thread] || NamesNativeThread(id, thread, nil, a.Transcripts)) {
			return true
		}
	}
	return false
}

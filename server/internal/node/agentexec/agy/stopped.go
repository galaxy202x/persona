package agy

import (
	"cmp"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const (
	// StopGrace: what the conversation does in the minute after the close is
	// the close's own (agy ending its turn, herdr taking the pane away), not new work.
	StopGrace    = time.Minute
	StopMarksMax = 256
)

// StopMark is the pane row the user closed or stopped a conversation in, and when.
type StopMark struct {
	row string
	at  time.Time
}

// NewStopMark constructs a StopMark value.
func NewStopMark(row string, at time.Time) StopMark {
	return StopMark{row: row, at: at}
}

// Row is the pane session row that was closed or stopped.
func (m StopMark) Row() string { return m.row }

// At is when the stop mark was recorded.
func (m StopMark) At() time.Time { return m.at }

// NoteStopMark records a user-stop mark for conversation and evicts the oldest
// entries once marks exceeds StopMarksMax.
func NoteStopMark(marks *map[string]StopMark, conversation, row string, now time.Time) {
	if marks == nil || conversation == "" {
		return
	}
	if *marks == nil {
		*marks = map[string]StopMark{}
	}
	(*marks)[conversation] = StopMark{row: row, at: now}
	if over := len(*marks) - StopMarksMax; over > 0 {
		oldest := slices.SortedFunc(maps.Keys(*marks), func(a, b string) int {
			return cmp.Or((*marks)[a].at.Compare((*marks)[b].at), strings.Compare(a, b))
		})
		for _, c := range oldest[:over] {
			delete(*marks, c)
		}
	}
}

func isLowerUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < 36; i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
				return false
			}
		}
	}
	return true
}

func isDesktopAgyPrefix(pfx string) bool {
	return pfx == "antigravity-desktop" || pfx == "desktop-agy"
}

func stopMarkConversation(id, runtimeID string, allowDesktop bool) (string, bool) {
	if id == "" || runtimeID == "agy-remote" || (!allowDesktop && isDesktopAgyPrefix(runtimeID)) {
		return "", false
	}
	if runtimeID != "" {
		if c, ok := strings.CutPrefix(id, runtimeID+"-"); ok && c != "" {
			return c, true
		}
	}
	if len(id) > 37 && (id[len(id)-37] == '-' || id[len(id)-37] == '_') {
		pfx, tail := id[:len(id)-37], id[len(id)-36:]
		if pfx == "agy-remote" || (!allowDesktop && isDesktopAgyPrefix(pfx)) {
			return "", false
		}
		if pfx != "" && !strings.ContainsAny(pfx, "@/\\ \t") && !strings.Contains(pfx, "..") && isLowerUUID(tail) {
			return tail, true
		}
	}
	if runtimeID == "" {
		if c, ok := strings.CutPrefix(id, "agy-"); ok && c != "" && !strings.HasPrefix(id, "agy-remote-") {
			return c, true
		}
	}
	return "", false
}

// ClearStopMark forgets a user-stop mark on companion session id when recorded
// at or before at, preserving newer concurrent user closes.
func ClearStopMark(marks map[string]StopMark, id string, at time.Time) bool {
	conversation, ok := stopMarkConversation(id, "", true)
	if !ok || conversation == "" {
		return false
	}
	st, ok := marks[conversation]
	if !ok || st.at.After(at) {
		return false
	}
	delete(marks, conversation)
	return true
}

func stopMarkExpired(at, now time.Time) bool {
	elapsed := now.Sub(at)
	return elapsed < 0 || elapsed > StopGrace
}

// ApplyStopMarks projects user-stopped AGY conversations as StatusOffline with
// StopUser onto companion rows in list, and forgets marks once the conversation
// runs again in a pane or after StopGrace.
func ApplyStopMarks(marks map[string]StopMark, list []proto.Session, live map[string]string, now time.Time) {
	if len(marks) == 0 {
		return
	}
	for row, own := range live {
		// A pane runs it again: another one, or the same one once the close had time to take it away (it did not).
		conversation, ok := stopMarkConversation(own, "", false)
		if !ok {
			conversation = strings.TrimPrefix(own, "agy-")
		}
		if st, ok := marks[conversation]; ok && (row != st.row || stopMarkExpired(st.at, now)) {
			delete(marks, conversation)
		}
	}
	for i := range list {
		s := &list[i]
		if s.PaneID != "" || (s.Agent != "" && s.Agent != "agy") {
			continue
		}
		conversation, ok := stopMarkConversation(s.SessionID, s.SourceInstanceID, false)
		if !ok {
			continue
		}
		st, ok := marks[conversation]
		if !ok {
			continue
		}
		busy := s.Status == proto.StatusWorking || s.Status == proto.StatusBlocked
		if busy && stopMarkExpired(st.at, now) || s.UpdatedAt.After(st.at.Add(StopGrace)) {
			delete(marks, conversation) // it runs again
			continue
		}
		caps := proto.SessionCapabilities{} // the row's own are shared with its other copies: a new one
		if s.Capabilities != nil {
			caps = *s.Capabilities
		}
		caps.StopCause = proto.StopUser
		s.Status, s.Capabilities = proto.StatusOffline, &caps
		s.Background = nil
	}
}

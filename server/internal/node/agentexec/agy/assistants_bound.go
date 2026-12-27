package agy

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// QuietAssistantRow reports whether nothing on s is under way or waiting for the owner.
func QuietAssistantRow(s *proto.Session) bool {
	if s == nil {
		return false
	}
	switch s.Status {
	case proto.StatusWorking, proto.StatusBlocked:
		return false
	}
	return !s.Starting && !s.UnseenResult && s.PendingInteractions == 0 && len(s.Background) == 0 &&
		len(s.Queued) == 0 && (s.Undelivered == nil || len(*s.Undelivered) == 0)
}

// BoundQuietAssistants drops from rows the Antigravity assistant conversations that are quiet, eligible for bounding,
// and older than offlineWindow or past the newest maxOffline quiet ones (unless swarmWorks reports active workers);
// every other row stays, in its order, filtered in place.
func BoundQuietAssistants(
	rows []proto.Session,
	now time.Time,
	agent string,
	offlineWindow time.Duration,
	maxOffline int,
	isEligible func(s *proto.Session) bool,
	swarmWorks func(id string) bool,
) []proto.Session {
	if isEligible == nil {
		return rows
	}
	var quiet []int
	for i := range rows {
		s := &rows[i]
		if s.Agent == agent && QuietAssistantRow(s) && isEligible(s) {
			quiet = append(quiet, i)
		}
	}
	if len(quiet) == 0 {
		return rows
	}
	slices.SortStableFunc(quiet, func(a, b int) int { return rows[b].UpdatedAt.Compare(rows[a].UpdatedAt) })
	drop := make(map[int]bool)
	for rank, i := range quiet {
		if old := now.Sub(rows[i].UpdatedAt) > offlineWindow; old || rank >= maxOffline && (swarmWorks == nil || !swarmWorks(rows[i].SessionID)) {
			drop[i] = true
		}
	}
	if len(drop) == 0 {
		return rows
	}
	j := 0
	for i := range rows {
		if drop[i] {
			continue
		}
		if j != i {
			rows[j] = rows[i]
		}
		j++
	}
	clear(rows[j:])
	return rows[:j]
}

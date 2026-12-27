package taskapp

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestSupersededAgentsWithOfflineAndCleanTakeover(t *testing.T) {
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	type link struct {
		m, sid string
		active bool
		sub    bool
		at     time.Time
	}
	links := []link{
		{m: "box", sid: "parent", active: true, sub: false, at: base},
		{m: "box", sid: "child", active: true, sub: true, at: base.Add(time.Minute)},
		{m: "box2", sid: "worker2", active: true, sub: false, at: base.Add(2 * time.Minute)},
	}
	agentAt := func(i int) (string, string, bool, bool, time.Time) {
		l := links[i]
		return l.m, l.sid, l.active, l.sub, l.at
	}

	t.Run("offline_retained_idle_superseded_by_newer_live_main", func(t *testing.T) {
		rows := []proto.Session{
			{MachineID: "box", SessionID: "parent", Status: proto.StatusOffline, State: proto.StateOffline},
			{MachineID: "box", SessionID: "child", Status: proto.StatusIdle, State: proto.StateIdle, IsSubagent: true},
			{MachineID: "box2", SessionID: "worker2", Status: proto.StatusIdle, State: proto.StateIdle},
		}
		fresh := func(m string) bool { return m == "box2" }
		gone := SupersededAgentsWith(len(links), agentAt, rows, fresh, nil)
		if !gone[[2]string{"box", "parent"}] || !gone[[2]string{"box", "child"}] || gone[[2]string{"box2", "worker2"}] {
			t.Fatalf("gone = %v, want box/parent and box/child superseded", gone)
		}
		if !CurrentAgentsReached(false, len(links), func(i int) (string, string, bool) {
			return links[i].m, links[i].sid, links[i].active
		}, rows[2:], gone, fresh) {
			t.Fatal("CurrentAgentsReached must be true once every unsuperseded link is fresh and present")
		}
	})

	t.Run("offline_superseded_by_newer_stopped_clean_worker", func(t *testing.T) {
		worker2Stopped := proto.Session{
			MachineID: "box2", SessionID: "worker2", Status: proto.StatusOffline, State: proto.StateOffline,
			SourceKind: "codex_history", Capabilities: &proto.SessionCapabilities{Read: true},
		}
		fresh := func(m string) bool { return m == "box2" }
		// Without cleanTakeover proof, a stopped worker does not supersede offline predecessors.
		if gone := SupersededAgentsWith(len(links), agentAt, []proto.Session{worker2Stopped}, fresh, nil); len(gone) != 0 {
			t.Fatalf("unproven stopped worker must not supersede: gone=%v", gone)
		}
		// With cleanTakeover proof (clean native end in this round), it supersedes older offline links.
		gone := SupersededAgentsWith(len(links), agentAt, []proto.Session{worker2Stopped}, fresh, func(c proto.Session) bool {
			return c.MachineID == "box2" && c.SessionID == "worker2"
		})
		if !gone[[2]string{"box", "parent"}] || !gone[[2]string{"box", "child"}] {
			t.Fatalf("clean stopped takeover must supersede older offline links: gone=%v", gone)
		}
	})

	t.Run("spawned_subagent_does_not_supersede_offline_live_main", func(t *testing.T) {
		subLinks := []link{
			{m: "box", sid: "main", active: true, sub: false, at: base},
			{m: "box2", sid: "sub", active: true, sub: true, at: base.Add(time.Minute)},
		}
		rows := []proto.Session{
			{MachineID: "box", SessionID: "main", Status: proto.StatusIdle, State: proto.StateIdle},
			{MachineID: "box2", SessionID: "sub", Status: proto.StatusIdle, State: proto.StateIdle, IsSubagent: true},
		}
		fresh := func(m string) bool { return m == "box2" }
		gone := SupersededAgentsWith(len(subLinks), func(i int) (string, string, bool, bool, time.Time) {
			l := subLinks[i]
			return l.m, l.sid, l.active, l.sub, l.at
		}, rows, fresh, nil)
		if gone[[2]string{"box", "main"}] {
			t.Fatalf("spawned subagent must not supersede an offline main session whose retained row was live: %v", gone)
		}
		if CurrentAgentsReached(false, len(subLinks), func(i int) (string, string, bool) {
			return subLinks[i].m, subLinks[i].sid, subLinks[i].active
		}, rows[1:], gone, fresh) {
			t.Fatal("CurrentAgentsReached must remain false while unsuperseded main link is offline")
		}
	})

	t.Run("stopped_clean_subagent_never_supersedes_main", func(t *testing.T) {
		subLinks := []link{
			{m: "box", sid: "main", active: true, sub: false, at: base},
			{m: "box2", sid: "sub", active: true, sub: true, at: base.Add(time.Minute)},
		}
		subAgentAt := func(i int) (string, string, bool, bool, time.Time) {
			l := subLinks[i]
			return l.m, l.sid, l.active, l.sub, l.at
		}
		mainStopped := proto.Session{
			MachineID: "box", SessionID: "main", Status: proto.StatusOffline, State: proto.StateOffline,
			SourceKind: "codex_history", Capabilities: &proto.SessionCapabilities{Read: true},
		}
		subStopped := proto.Session{
			MachineID: "box2", SessionID: "sub", Status: proto.StatusOffline, State: proto.StateOffline,
			IsSubagent: true, SourceKind: "codex_history", Capabilities: &proto.SessionCapabilities{Read: true},
		}
		alwaysClean := func(proto.Session) bool { return true }
		// Online: a stopped clean sub-agent must never supersede a stopped main session.
		if gone := SupersededAgentsWith(len(subLinks), subAgentAt, []proto.Session{mainStopped, subStopped}, func(string) bool { return true }, alwaysClean); len(gone) != 0 {
			t.Fatalf("stopped clean subagent must not supersede stopped main: gone=%v", gone)
		}
		// Offline: a stopped or live sub-agent on box2 must never supersede an offline main on box.
		if gone := SupersededAgentsWith(len(subLinks), subAgentAt, []proto.Session{mainStopped, subStopped}, func(m string) bool { return m == "box2" }, alwaysClean); len(gone) != 0 {
			t.Fatalf("stopped clean subagent must not supersede offline main: gone=%v", gone)
		}
		subLive := proto.Session{
			MachineID: "box2", SessionID: "sub", Status: proto.StatusIdle, State: proto.StateIdle, IsSubagent: true,
		}
		if gone := SupersededAgentsWith(len(subLinks), subAgentAt, []proto.Session{mainStopped, subLive}, func(m string) bool { return m == "box2" }, nil); len(gone) != 0 {
			t.Fatalf("live subagent must not supersede offline main even with retained stopped row: gone=%v", gone)
		}
	})

	t.Run("newer_offline_worker_never_superseded_by_older_online", func(t *testing.T) {
		revLinks := []link{
			{m: "box", sid: "parent", active: true, sub: false, at: base},
			{m: "box2", sid: "child", active: true, sub: true, at: base.Add(time.Minute)},
		}
		rows := []proto.Session{
			{MachineID: "box", SessionID: "parent", Status: proto.StatusIdle, State: proto.StateIdle},
		}
		fresh := func(m string) bool { return m == "box" }
		gone := SupersededAgentsWith(len(revLinks), func(i int) (string, string, bool, bool, time.Time) {
			l := revLinks[i]
			return l.m, l.sid, l.active, l.sub, l.at
		}, rows, fresh, nil)
		if len(gone) != 0 {
			t.Fatalf("older link must not supersede newer offline link: gone=%v", gone)
		}
		if CurrentAgentsReached(false, len(revLinks), func(i int) (string, string, bool) {
			return revLinks[i].m, revLinks[i].sid, revLinks[i].active
		}, rows, gone, fresh) {
			t.Fatal("CurrentAgentsReached must be false when newer link is on offline machine")
		}
	})
}

func TestReplacedRoundAgentsAndWatchFallbackCandidates(t *testing.T) {
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	type link struct {
		m, sid string
		active bool
		sub    bool
		at     time.Time
	}
	links := []link{
		{m: "box", sid: "parent", active: true, sub: false, at: base},
		{m: "box", sid: "interrupted", active: true, sub: true, at: base.Add(time.Minute)},
		{m: "box2", sid: "worker2", active: true, sub: false, at: base.Add(2 * time.Minute)},
		{m: "box2", sid: "newer-helper", active: true, sub: true, at: base.Add(3 * time.Minute)},
	}
	agentAt := func(i int) (string, string, bool, bool, time.Time) {
		l := links[i]
		return l.m, l.sid, l.active, l.sub, l.at
	}
	gone := map[[2]string]bool{{"box", "parent"}: true}
	interrupted := func(m, sid string) bool { return m == "box" && sid == "interrupted" }
	last := proto.Session{MachineID: "box2", SessionID: "worker2"}
	got := ReplacedRoundAgents(len(links), agentAt, last, gone, interrupted)
	if len(got) != 2 || got[0] != 0 || got[1] != 1 {
		t.Fatalf("ReplacedRoundAgents = %v, want [0 1]", got)
	}
	// A spawned subagent cannot release an earlier interrupted main session unless already in gone.
	subLast := proto.Session{MachineID: "box2", SessionID: "newer-helper", IsSubagent: true}
	gotSub := ReplacedRoundAgents(len(links), agentAt, subLast, nil, func(m, sid string) bool { return sid == "parent" })
	if len(gotSub) != 0 {
		t.Fatalf("spawned subagent must not release earlier main link: got %v", gotSub)
	}

	// WatchFallbackCandidates appends peers only when interrupted.
	a1 := proto.Session{MachineID: "box", SessionID: "interrupted"}
	a2 := proto.Session{MachineID: "box2", SessionID: "worker2"}
	if cands := WatchFallbackCandidates(a1, []proto.Session{a1, a2}, false); len(cands) != 1 || cands[0].SessionID != "interrupted" {
		t.Fatalf("non-interrupted fallback = %+v, want only last", cands)
	}
	if cands := WatchFallbackCandidates(a1, []proto.Session{a1, a2}, true); len(cands) != 2 || cands[1].SessionID != "worker2" {
		t.Fatalf("interrupted fallback = %+v, want both sessions", cands)
	}
}

func TestCrossMachineSupersessionAndReplacementProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
		machines := []string{"box", "box2", "box3"}
		online := map[string]bool{}
		for _, m := range machines {
			online[m] = rapid.Bool().Draw(rt, "online_"+m)
		}
		n := rapid.IntRange(1, 5).Draw(rt, "workers")
		type worker struct {
			m, sid      string
			active      bool
			sub         bool
			linkedAt    time.Time
			status      string
			cleanRound  bool
			interrupted bool
			listed      bool
		}
		ws := make([]worker, n)
		var rows []proto.Session
		cleanSet := map[[2]string]bool{}
		intSet := map[[2]string]bool{}
		for i := range n {
			m := rapid.SampledFrom(machines).Draw(rt, "machine")
			sid := "w" + string(rune('0'+i))
			active := rapid.Bool().Draw(rt, "active")
			sub := rapid.Bool().Draw(rt, "sub")
			status := rapid.SampledFrom([]string{proto.StatusIdle, proto.StatusDone, proto.StatusOffline}).Draw(rt, "status")
			cleanRound := status == proto.StatusOffline && rapid.Bool().Draw(rt, "cleanRound")
			interrupted := !cleanRound && rapid.Bool().Draw(rt, "interrupted")
			listed := rapid.Bool().Draw(rt, "listed")
			w := worker{
				m: m, sid: sid, active: active, sub: sub,
				linkedAt: base.Add(time.Duration(i+1) * time.Minute),
				status:   status, cleanRound: cleanRound, interrupted: interrupted, listed: listed,
			}
			ws[i] = w
			if cleanRound {
				cleanSet[[2]string{m, sid}] = true
			}
			if interrupted {
				intSet[[2]string{m, sid}] = true
			}
			if listed {
				row := proto.Session{
					MachineID: m, SessionID: sid, Status: status, State: status,
					IsSubagent: sub, UpdatedAt: w.linkedAt,
				}
				if status == proto.StatusOffline {
					row.SourceKind = "codex_history"
					row.Capabilities = &proto.SessionCapabilities{Read: true}
				}
				rows = append(rows, row)
			}
		}
		agentAt := func(i int) (string, string, bool, bool, time.Time) {
			w := ws[i]
			return w.m, w.sid, w.active, w.sub, w.linkedAt
		}
		fresh := func(m string) bool { return online[m] }
		cleanTakeover := func(c proto.Session) bool { return cleanSet[[2]string{c.MachineID, c.SessionID}] }
		gone := SupersededAgentsWith(n, agentAt, rows, fresh, cleanTakeover)

		// Property 1: an active live worker on an online machine is never superseded, and an
		// offline main worker is only superseded when a later active fresh main worker exists.
		for _, w := range ws {
			if w.active && online[w.m] && w.listed && w.status != proto.StatusOffline {
				if gone[[2]string{w.m, w.sid}] {
					rt.Fatalf("live online worker %s/%s was superseded", w.m, w.sid)
				}
			}
			if w.active && !online[w.m] && !w.sub && gone[[2]string{w.m, w.sid}] {
				hasLaterMain := false
				for _, other := range ws {
					if other.active && !other.sub && online[other.m] && other.listed && other.linkedAt.After(w.linkedAt) &&
						(other.status != proto.StatusOffline || other.cleanRound) {
						hasLaterMain = true
						break
					}
				}
				if !hasLaterMain {
					rt.Fatalf("offline main worker %s/%s superseded without a later fresh main worker", w.m, w.sid)
				}
			}
		}

		// Property 2: CurrentAgentsReached(false, ...) is true iff there is >=1 unsuperseded
		// active link and EVERY unsuperseded active link is on an online machine and present in cur.
		var cur []proto.Session
		for _, r := range rows {
			if online[r.MachineID] && !gone[[2]string{r.MachineID, r.SessionID}] {
				cur = append(cur, r)
			}
		}
		gotReached := CurrentAgentsReached(false, n, func(i int) (string, string, bool) {
			return ws[i].m, ws[i].sid, ws[i].active
		}, cur, gone, fresh)
		wantUnsup := 0
		wantReached := true
		for _, w := range ws {
			if !w.active || gone[[2]string{w.m, w.sid}] {
				continue
			}
			wantUnsup++
			if !online[w.m] || !w.listed {
				wantReached = false
			}
		}
		if gotReached != (wantUnsup > 0 && wantReached) {
			rt.Fatalf("CurrentAgentsReached=%v, want=%v", gotReached, wantUnsup > 0 && wantReached)
		}

		// Property 3: ReplacedRoundAgents never releases last itself, never releases a link
		// at/after last, never releases an active non-interrupted peer not in gone, and a
		// subagent never releases an earlier non-subagent main worker outside gone.
		pickIdx := rapid.IntRange(0, n-1).Draw(rt, "pickIdx")
		lastW := ws[pickIdx]
		lastSess := proto.Session{MachineID: lastW.m, SessionID: lastW.sid, IsSubagent: lastW.sub}
		replaced := ReplacedRoundAgents(n, agentAt, lastSess, gone, func(m, sid string) bool {
			return intSet[[2]string{m, sid}]
		})
		for _, idx := range replaced {
			w := ws[idx]
			if !lastW.active {
				rt.Fatalf("inactive last produced replacements: %v", replaced)
			}
			if idx == pickIdx || !w.active || !w.linkedAt.Before(lastW.linkedAt) {
				rt.Fatalf("invalid replacement idx=%d for lastIdx=%d", idx, pickIdx)
			}
			inGone := gone[[2]string{w.m, w.sid}]
			if !inGone && !intSet[[2]string{w.m, w.sid}] {
				rt.Fatalf("released active non-interrupted collaborator %s/%s not in gone", w.m, w.sid)
			}
			if !inGone && lastW.sub && !w.sub {
				rt.Fatalf("spawned subagent released earlier main worker %s/%s not in gone", w.m, w.sid)
			}
		}
	})
}

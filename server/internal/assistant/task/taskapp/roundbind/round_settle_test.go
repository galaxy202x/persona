package roundbind

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

func TestRoundProofsLiveInterruptedRanking(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	idleInterruptedSub := proto.Session{
		MachineID: "box", SessionID: "child", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle,
		IsSubagent: true, UpdatedAt: now.Add(5 * time.Minute), Rev: 8,
	}
	idleInterruptedMain := proto.Session{
		MachineID: "box", SessionID: "main-int", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle,
		UpdatedAt: now.Add(5 * time.Minute), Rev: 8,
	}
	earlierParent := historyRow("parent", false, now)
	otherLive := proto.Session{
		MachineID: "box2", SessionID: "worker2", Agent: "codex", Status: proto.StatusIdle, State: proto.StateIdle,
		UpdatedAt: now.Add(time.Minute), Rev: 5, // older clock than child
	}
	otherStoppedClean := proto.Session{
		MachineID: "box2", SessionID: "worker2-stop", Agent: "codex", SourceKind: "codex_history",
		Status: proto.StatusOffline, State: proto.StateOffline,
		Capabilities: &proto.SessionCapabilities{Read: true}, UpdatedAt: now.Add(time.Minute), Rev: 5,
	}
	cleanSub := proto.Session{
		MachineID: "box2", SessionID: "sub-clean", Agent: "codex", SourceKind: "codex_history",
		Status: proto.StatusOffline, State: proto.StateOffline, IsSubagent: true,
		Capabilities: &proto.SessionCapabilities{Read: true}, UpdatedAt: now.Add(time.Minute), Rev: 5,
	}
	link := func(c proto.Session, end string) (bool, RoundStart) {
		return c.IsSubagent, RoundStart{end: end, base: "r1", known: true}
	}

	t.Run("interrupted_idle_alone_beats_earlier_round_parent", func(t *testing.T) {
		p := NewRoundProofs([]proto.Session{idleInterruptedSub, earlierParent}, link, func(c proto.Session) (bool, bool, string) {
			if c.SessionID == "parent" {
				return true, false, "r1"
			}
			return false, true, "abort-2"
		})
		if p.Rank(idleInterruptedSub) != 0 || p.Rank(earlierParent) != 2 {
			t.Fatalf("ranks: child=%d parent=%d, want 0 and 2", p.Rank(idleInterruptedSub), p.Rank(earlierParent))
		}
		if pick, ok := SelectRankedSession([]proto.Session{earlierParent, idleInterruptedSub}, p.Rank); !ok || pick.SessionID != "child" {
			t.Fatalf("picked %q, want interrupted idle child over round-1 parent", pick.SessionID)
		}
	})

	t.Run("interrupted_idle_yields_to_newer_live_worker_despite_clock_skew", func(t *testing.T) {
		p := NewRoundProofs([]proto.Session{idleInterruptedSub, otherLive}, link, func(c proto.Session) (bool, bool, string) {
			if c.SessionID == "child" {
				return false, true, "abort-2"
			}
			return false, false, ""
		})
		if !p.Interrupted(idleInterruptedSub) || p.Rank(idleInterruptedSub) != 4 || p.Rank(otherLive) != 0 {
			t.Fatalf("ranks: child=%d worker2=%d", p.Rank(idleInterruptedSub), p.Rank(otherLive))
		}
		if pick, ok := SelectRankedSession([]proto.Session{idleInterruptedSub, otherLive}, p.Rank); !ok || pick.SessionID != "worker2" {
			t.Fatalf("picked %q, want worker2", pick.SessionID)
		}
	})

	t.Run("interrupted_idle_yields_to_stopped_clean_in_round_worker", func(t *testing.T) {
		p := NewRoundProofs([]proto.Session{idleInterruptedSub, otherStoppedClean}, link, func(c proto.Session) (bool, bool, string) {
			if c.SessionID == "child" {
				return false, true, "abort-2"
			}
			return true, false, "r2-done"
		})
		if !p.CleanFor(otherStoppedClean) || p.CleanFor(earlierParent) {
			t.Fatalf("CleanFor unexpected: other=%v earlier=%v", p.CleanFor(otherStoppedClean), p.CleanFor(earlierParent))
		}
		if pick, ok := SelectRankedSession([]proto.Session{idleInterruptedSub, otherStoppedClean}, p.Rank); !ok || pick.SessionID != "worker2-stop" {
			t.Fatalf("picked %q, want worker2-stop", pick.SessionID)
		}
	})

	t.Run("interrupted_main_does_not_yield_to_spawned_subagent", func(t *testing.T) {
		p := NewRoundProofs([]proto.Session{idleInterruptedMain, cleanSub}, link, func(c proto.Session) (bool, bool, string) {
			if c.SessionID == "main-int" {
				return false, true, "abort-2"
			}
			return true, false, "r2-sub"
		})
		if p.Rank(idleInterruptedMain) != 0 {
			t.Fatalf("interrupted main must stay rank 0 next to subagent only, got %d", p.Rank(idleInterruptedMain))
		}
		if pick, ok := SelectRankedSession([]proto.Session{cleanSub, idleInterruptedMain}, p.Rank); !ok || pick.SessionID != "main-int" {
			t.Fatalf("picked %q, want main-int", pick.SessionID)
		}
	})

	t.Run("stopped_aborted_main_not_released_by_stopped_clean_main", func(t *testing.T) {
		abortedMain := historyRow("main-aborted", false, now.Add(2*time.Minute))
		p := NewRoundProofs([]proto.Session{abortedMain, otherStoppedClean}, link, func(c proto.Session) (bool, bool, string) {
			if c.SessionID == "main-aborted" {
				return false, true, "abort-2"
			}
			return true, false, "r2-done"
		})
		if p.Released(abortedMain) || p.Releasable(abortedMain) || p.Proven(abortedMain) || !p.Holds([]proto.Session{abortedMain, otherStoppedClean}) {
			t.Fatalf("stopped clean main must not release an interrupted main session: released=%v releasable=%v proven=%v holds=%v",
				p.Released(abortedMain), p.Releasable(abortedMain), p.Proven(abortedMain), p.Holds([]proto.Session{abortedMain, otherStoppedClean}))
		}
	})

	t.Run("live_earlier_round_parent_does_not_outrank_interrupted_child", func(t *testing.T) {
		liveEarlierParent := proto.Session{
			MachineID: "box", SessionID: "parent-live", Agent: "claude", Status: proto.StatusIdle, State: proto.StateIdle,
			UpdatedAt: now, Rev: 4,
		}
		p := NewRoundProofs([]proto.Session{idleInterruptedSub, liveEarlierParent}, link, func(c proto.Session) (bool, bool, string) {
			if c.SessionID == "parent-live" {
				return true, false, "r1"
			}
			return false, true, "abort-2"
		})
		if p.Rank(idleInterruptedSub) != 0 || p.Rank(liveEarlierParent) != 2 {
			t.Fatalf("ranks: child=%d parent=%d, want 0 and 2", p.Rank(idleInterruptedSub), p.Rank(liveEarlierParent))
		}
		if pick, ok := SelectRankedSession([]proto.Session{liveEarlierParent, idleInterruptedSub}, p.Rank); !ok || pick.SessionID != "child" {
			t.Fatalf("picked %q, want child", pick.SessionID)
		}
	})
}

func TestSelectUninterruptedTurnAndLedgerProof(t *testing.T) {
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	w1 := proto.Session{MachineID: "box", SessionID: "w1", Status: proto.StatusIdle, UpdatedAt: now.Add(time.Minute), Rev: 8}
	w2 := proto.Session{MachineID: "box2", SessionID: "w2", Status: proto.StatusIdle, UpdatedAt: now, Rev: 5}
	abortedItems := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "go", TS: now},
		{ID: "n1", Role: "system", Kind: proto.KindNotice, Text: transcript.InterruptedNotice, TS: now.Add(time.Second)},
	}
	cleanItems := []proto.Item{
		{ID: "u2", Role: "user", Kind: proto.KindText, Text: "go", TS: now},
		{ID: "a2", Role: "assistant", Kind: proto.KindText, Text: "done", TS: now.Add(time.Second)},
		{ID: "d2", Kind: "turn_duration", TS: now.Add(2 * time.Second)},
	}
	if ok, key := LedgerInterruptedProof(true, "interrupted", "interrupted", "box", "w1", "n1", 8, now, w1); !ok || key != "n1" {
		t.Fatalf("LedgerInterruptedProof(same rev) = (%v, %q), want (true, n1)", ok, key)
	}
	w1Moved := w1
	w1Moved.Rev = 12
	if ok, _ := LedgerInterruptedProof(true, "interrupted", "interrupted", "box", "w1", "n1", 8, now, w1Moved); ok {
		t.Fatal("LedgerInterruptedProof must reject a moved revision")
	}

	p := NewRoundProofs([]proto.Session{w1, w2}, func(c proto.Session, end string) (bool, RoundStart) {
		return false, RoundStart{end: end, base: "r1", known: true}
	}, func(proto.Session) (bool, bool, string) { return false, false, "" })
	noted := 0
	gotLast, gotItems, gotRead := SelectUninterruptedTurn(
		[]proto.Session{w1, w2}, &p, w1, abortedItems, true, false, nil,
		func(string) (uint64, time.Time) { return 1, now },
		func(proto.Session, time.Time, uint64, bool, string) { noted++ },
		func(c proto.Session) ([]proto.Item, bool) {
			if c.SessionID == "w2" {
				return cleanItems, true
			}
			return abortedItems, true
		},
		func(_ proto.Session, its []proto.Item) string { return RoundEnd(its) },
	)
	if !gotRead || gotLast.SessionID != "w2" || len(gotItems) != len(cleanItems) || noted != 1 {
		t.Fatalf("SelectUninterruptedTurn = (%s, read=%v, noted=%d), want w2", gotLast.SessionID, gotRead, noted)
	}

	// An earlier-round clean idle peer must never swallow a current-round interruption.
	earlierItems := []proto.Item{
		{ID: "u1", Role: "user", Kind: proto.KindText, Text: "round 1", TS: now.Add(-time.Minute)},
		{ID: "a1", Role: "assistant", Kind: proto.KindText, Text: "round 1 done", TS: now.Add(-30 * time.Second)},
		{ID: "r1", Kind: "turn_duration", TS: now.Add(-20 * time.Second), TurnDuration: &proto.TurnDuration{TurnID: "r1"}},
	}
	parentIdle := proto.Session{MachineID: "box", SessionID: "parent", Agent: "claude", Status: proto.StatusIdle, UpdatedAt: now, Rev: 3}
	childInt := proto.Session{MachineID: "box", SessionID: "child", Agent: "claude", IsSubagent: true, Status: proto.StatusIdle, UpdatedAt: now.Add(time.Minute), Rev: 8}
	pEarlier := NewRoundProofs([]proto.Session{parentIdle, childInt}, func(c proto.Session, end string) (bool, RoundStart) {
		return c.IsSubagent, RoundStart{end: end, base: "r1", known: true}
	}, func(proto.Session) (bool, bool, string) { return false, false, "" })
	gotLast, _, gotRead = SelectUninterruptedTurn(
		[]proto.Session{parentIdle, childInt}, &pEarlier, childInt, abortedItems, true, false, nil,
		func(string) (uint64, time.Time) { return 1, now },
		func(proto.Session, time.Time, uint64, bool, string) {},
		func(c proto.Session) ([]proto.Item, bool) {
			if c.SessionID == "parent" {
				return earlierItems, true
			}
			return abortedItems, true
		},
		func(_ proto.Session, its []proto.Item) string { return RoundEnd(its) },
	)
	if !gotRead || gotLast.SessionID != "child" {
		t.Fatalf("earlier-round live peer swallowed interruption: got %s, want child", gotLast.SessionID)
	}

	// A live clean sub-agent must never swallow an interrupted main session.
	mainInt := proto.Session{MachineID: "box", SessionID: "main", Agent: "codex", Status: proto.StatusIdle, UpdatedAt: now.Add(time.Minute), Rev: 8}
	subClean := proto.Session{MachineID: "box2", SessionID: "sub", Agent: "codex", IsSubagent: true, Status: proto.StatusIdle, UpdatedAt: now, Rev: 5}
	pSub := NewRoundProofs([]proto.Session{mainInt, subClean}, func(c proto.Session, end string) (bool, RoundStart) {
		return c.IsSubagent, RoundStart{end: end, base: "r1", known: true}
	}, func(proto.Session) (bool, bool, string) { return false, false, "" })
	gotLast, _, gotRead = SelectUninterruptedTurn(
		[]proto.Session{mainInt, subClean}, &pSub, mainInt, abortedItems, true, false, nil,
		func(string) (uint64, time.Time) { return 1, now },
		func(proto.Session, time.Time, uint64, bool, string) {},
		func(c proto.Session) ([]proto.Item, bool) {
			if c.SessionID == "sub" {
				return cleanItems, true
			}
			return abortedItems, true
		},
		func(_ proto.Session, its []proto.Item) string { return RoundEnd(its) },
	)
	if !gotRead || gotLast.SessionID != "main" {
		t.Fatalf("clean sub-agent swallowed interrupted main: got %s, want main", gotLast.SessionID)
	}
}

func TestRoundSettleStateMachineProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
		n := rapid.IntRange(2, 5).Draw(rt, "workers")
		type kind int
		const (
			kLiveClean kind = iota
			kLiveInterrupted
			kStoppedCleanCurrent
			kStoppedCleanEarlier
			kStoppedAborted
			kStoppedUnproven
		)
		sessions := make([]proto.Session, n)
		kinds := make([]kind, n)
		for i := range n {
			k := kind(rapid.IntRange(int(kLiveClean), int(kStoppedUnproven)).Draw(rt, "kind"))
			sub := rapid.Bool().Draw(rt, "sub")
			skew := time.Duration(rapid.IntRange(-600, 600).Draw(rt, "skew")) * time.Second
			sid := "s" + string(rune('0'+i))
			m := "box"
			if i > 0 && rapid.Bool().Draw(rt, "otherBox") {
				m = "box2"
			}
			s := proto.Session{
				MachineID: m, SessionID: sid, Agent: "codex", IsSubagent: sub,
				UpdatedAt: base.Add(skew), Rev: int64(i + 1),
			}
			switch k {
			case kLiveClean, kLiveInterrupted:
				s.Status, s.State = proto.StatusIdle, proto.StateIdle
				s.Capabilities = &proto.SessionCapabilities{Read: true, Send: true}
			default:
				s.Status, s.State = proto.StatusOffline, proto.StateOffline
				s.SourceKind = "codex_history"
				s.Capabilities = &proto.SessionCapabilities{Read: true}
			}
			sessions[i] = s
			kinds[i] = k
		}
		link := func(c proto.Session, end string) (bool, RoundStart) {
			return c.IsSubagent, RoundStart{end: end, base: "r1", known: true}
		}
		p := NewRoundProofs(sessions, link, func(c proto.Session) (bool, bool, string) {
			for i, s := range sessions {
				if s.MachineID == c.MachineID && s.SessionID == c.SessionID {
					switch kinds[i] {
					case kLiveInterrupted:
						return false, true, "abort"
					case kStoppedCleanCurrent:
						return true, false, "r2"
					case kStoppedCleanEarlier:
						return true, false, "r1"
					case kStoppedAborted:
						return false, true, "abort"
					}
				}
			}
			return false, false, ""
		})

		rep, ok := SelectRankedSession(sessions, p.Rank)
		if !ok {
			rt.Fatal("SelectRankedSession returned !ok on non-empty sessions")
		}
		repIdx := -1
		for i, s := range sessions {
			if s.MachineID == rep.MachineID && s.SessionID == rep.SessionID {
				repIdx = i
				break
			}
		}

		// Check if any live-clean or stopped-clean-current main worker exists.
		hasLiveClean := false
		hasCleanCurrent := false
		hasCleanMain := false
		hasLiveInterruptedMain := false
		for i := range n {
			switch kinds[i] {
			case kLiveClean:
				hasLiveClean = true
				if !sessions[i].IsSubagent {
					hasCleanMain = true
				}
			case kStoppedCleanCurrent:
				hasCleanCurrent = true
				if !sessions[i].IsSubagent {
					hasCleanMain = true
				}
			case kLiveInterrupted:
				if !sessions[i].IsSubagent {
					hasLiveInterruptedMain = true
				}
			}
		}

		// Invariant 1: when a non-subagent live-clean or stopped-clean-current worker exists,
		// SelectRankedSession never picks an earlier-round, unproven, aborted, or live-interrupted worker.
		if hasCleanMain {
			if kinds[repIdx] != kLiveClean && kinds[repIdx] != kStoppedCleanCurrent {
				rt.Fatalf("clean main worker existed, but picked kind=%d (%s)", kinds[repIdx], rep.SessionID)
			}
		}
		// Invariant 2: if a live-interrupted main worker exists and NO clean main worker exists,
		// a subagent never outranks it (so interrupted main is not displaced by a subagent alone).
		if hasLiveInterruptedMain && !hasCleanMain {
			for i := range n {
				if kinds[i] == kLiveInterrupted && !sessions[i].IsSubagent && p.Rank(sessions[i]) != 0 {
					rt.Fatalf("interrupted main lost rank 0 without any clean main worker: rank=%d", p.Rank(sessions[i]))
				}
			}
		}
		// Invariant 3: if no live-clean or stopped-clean-current worker exists at all,
		// a live-interrupted worker strictly outranks earlier-round / unproven / aborted stopped rows.
		if !hasLiveClean && !hasCleanCurrent {
			for i := range n {
				if kinds[i] == kLiveInterrupted && p.Rank(sessions[i]) != 0 {
					rt.Fatalf("sole interrupted live worker rank=%d, want 0", p.Rank(sessions[i]))
				}
			}
		}
		// Invariant 4: CleanFor holds iff kind == kStoppedCleanCurrent.
		for i := range n {
			want := kinds[i] == kStoppedCleanCurrent
			if got := p.CleanFor(sessions[i]); got != want {
				rt.Fatalf("CleanFor(%s) = %v, want %v", sessions[i].SessionID, got, want)
			}
		}
	})
}

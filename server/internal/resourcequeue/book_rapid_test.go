package resourcequeue

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestRapidResourceQueueBookInvariants(t *testing.T) {
	holders := []Holder{
		{Machine: "computer-a", Session: "s1"},
		{Machine: "computer-a", Session: "s2"},
		{Machine: "computer-b", Session: "s3"},
	}
	commits := []string{
		strings.Repeat("a", 40),
		strings.Repeat("b", 40),
		strings.Repeat("c", 40),
		strings.Repeat("d", 40),
		strings.Repeat("e", 40),
	}

	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
		var rows []Lease
		var nextSeq int64 = 1

		steps := rapid.IntRange(1, 30).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			now = now.Add(time.Duration(rapid.IntRange(0, 45).Draw(rt, fmt.Sprintf("dt_%d", step))) * time.Second)

			switch rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("op_%d", step)) {
			case 0: // Acquire (new or cached)
				h := holders[rapid.IntRange(0, len(holders)-1).Draw(rt, "holder")]
				commit := commits[rapid.IntRange(0, len(commits)-1).Draw(rt, "commit")]
				useCached := rapid.Bool().Draw(rt, "cached")
				id := fmt.Sprintf("req-%d", nextSeq)
				req := Request{Resource: "ci.example", Project: "example", Commit: commit, ID: id, Holder: h}
				if useCached {
					req.Cached = &Outcome{Exit: 0, Run: "run-" + id, FinishedAt: now.Add(-time.Minute)}
				}
				queuedBefore := 0
				for _, l := range rows {
					if l.State == "queued" && l.Holder.Owner() == h.Owner() {
						queuedBefore++
					}
				}
				key, _ := Key(req.Project, req.Commit, nil)
				hasActiveForKey := false
				hasCachedForKey := false
				for _, l := range rows {
					if l.Key != key {
						continue
					}
					if l.State == "queued" || l.State == "granted" {
						hasActiveForKey = true
					}
					if l.State == "released" && CacheOK(l.Outcome, now) {
						hasCachedForKey = true
					}
				}
				rep, err := Acquire(&rows, req, now, id, nextSeq)
				nextSeq++
				if err != nil {
					rt.Fatalf("fresh Acquire failed: %v", err)
				}
				if useCached && !hasActiveForKey && !hasCachedForKey {
					if rep.Status != "cached" {
						rt.Fatalf("valid in.Cached must not be refused (queuedBefore=%d): got %+v", queuedBefore, rep)
					}
				}
				queuedAfter := 0
				for _, l := range rows {
					if l.State == "queued" && l.Holder.Owner() == h.Owner() {
						queuedAfter++
					}
				}
				if useCached && queuedAfter != queuedBefore {
					rt.Fatalf("cached Acquire changed queued count: %d -> %d", queuedBefore, queuedAfter)
				}
				if queuedBefore <= 2 && queuedAfter > 2 {
					rt.Fatalf("holder queued leases exceeded 2: %d", queuedAfter)
				}

			case 1: // Replay an existing active ID (including after injecting an earlier external row on the same key)
				var activeIdxs []int
				for i, l := range rows {
					if (l.State == "queued" || l.State == "granted") && !l.External {
						activeIdxs = append(activeIdxs, i)
					}
				}
				if len(activeIdxs) == 0 {
					continue
				}
				idx := activeIdxs[rapid.IntRange(0, len(activeIdxs)-1).Draw(rt, "replay_idx")]
				target := rows[idx]
				if rapid.Bool().Draw(rt, "prepend_external") {
					ext := Lease{
						ID:             fmt.Sprintf("ext-%d", nextSeq),
						Seq:            nextSeq,
						Resource:       target.Resource,
						Key:            target.Key,
						State:          "granted",
						External:       true,
						Holder:         Holder{Machine: "runner", Session: fmt.Sprintf("runner:%d", nextSeq)},
						HeartbeatUntil: now.Add(2 * time.Minute),
						HoldUntil:      now.Add(time.Hour),
					}
					nextSeq++
					rows = append([]Lease{ext}, rows...)
					idx++
				}
				// Find matching commit for target.Key
				var commit string
				for _, c := range commits {
					if k, _ := Key("example", c, nil); k == target.Key {
						commit = c
						break
					}
				}
				if commit == "" {
					continue
				}
				joinersBefore := make([][]string, len(rows))
				for i := range rows {
					joinersBefore[i] = slices.Clone(rows[i].Joiners)
				}
				rep, err := Acquire(&rows, Request{Resource: target.Resource, Project: "example", Commit: commit, ID: target.ID, Holder: target.Holder}, now, "unused", nextSeq)
				nextSeq++
				if err != nil || rep.Status != target.State || rep.Lease == nil || rep.Lease.ID != target.ID {
					rt.Fatalf("active ID replay mismatch: got (%+v, %v), want state=%q id=%q", rep, err, target.State, target.ID)
				}
				for i := range rows {
					if !slices.Equal(rows[i].Joiners, joinersBefore[i]) {
						rt.Fatalf("active ID replay mutated row %d Joiners: %v -> %v", i, joinersBefore[i], rows[i].Joiners)
					}
				}

			case 2: // Advance with potentially negative external count
				capacity := rapid.IntRange(0, 4).Draw(rt, "capacity")
				external := rapid.IntRange(-4, 3).Draw(rt, "external")
				beforeGranted := 0
				for _, l := range rows {
					if l.State == "granted" || l.Reserved() {
						beforeGranted++
					}
				}
				Advance(rows, capacity, external, now)
				afterHeld, _ := Order(rows)
				effExternal := max(external, 0)
				if afterHeld > beforeGranted && afterHeld+effExternal > capacity {
					rt.Fatalf("Advance(cap=%d, ext=%d) over-admitted: afterHeld=%d beforeGranted=%d", capacity, external, afterHeld, beforeGranted)
				}

			case 3: // Inject uncapped lease (zero HoldUntil or WaitUntil) and verify Expire agrees with Mutate
				h := holders[rapid.IntRange(0, len(holders)-1).Draw(rt, "uncapped_holder")]
				commit := commits[rapid.IntRange(0, len(commits)-1).Draw(rt, "uncapped_commit")]
				key, _ := Key("example", commit, nil)
				id := fmt.Sprintf("uncapped-%d", nextSeq)
				if rapid.Bool().Draw(rt, "uncapped_granted") {
					rows = append(rows, Lease{
						ID: id, Seq: nextSeq, Resource: "ci.example", Key: key, State: "granted", Token: nextSeq,
						Holder: h, HeartbeatUntil: now.Add(time.Minute),
					})
					nextSeq++
					Expire(rows, now)
					if rows[len(rows)-1].State != "granted" {
						rt.Fatalf("Expire expired granted lease with zero HoldUntil and live HeartbeatUntil")
					}
				} else {
					var hb time.Time
					if rapid.Bool().Draw(rt, "uncapped_has_hb") {
						hb = now.Add(time.Minute)
					}
					rows = append(rows, Lease{
						ID: id, Seq: nextSeq, Resource: "ci.example", Key: key, State: "queued",
						Holder: h, HeartbeatUntil: hb,
					})
					nextSeq++
					Expire(rows, now)
					if rows[len(rows)-1].State != "queued" {
						rt.Fatalf("Expire changed queued lease with zero WaitUntil and live/zero HeartbeatUntil: %+v", rows[len(rows)-1])
					}
				}

			case 4: // Expire directly
				Expire(rows, now)

			case 5: // Mutate a random row
				if len(rows) == 0 {
					continue
				}
				idx := rapid.IntRange(0, len(rows)-1).Draw(rt, "mutate_idx")
				l := rows[idx]
				actions := []string{"renew", "cancel", "release", "get"}
				act := actions[rapid.IntRange(0, len(actions)-1).Draw(rt, "action")]
				req := Request{Action: act, ID: l.ID, Holder: l.Holder, Token: l.Token}
				if act == "release" {
					req.Outcome = &Outcome{Exit: 0, Run: "rel-" + l.ID}
				}
				_, _ = Mutate(rows, req, now)
			}

			// Global invariant: unique IDs across rows.
			seen := make(map[string]bool, len(rows))
			for _, l := range rows {
				if seen[l.ID] {
					rt.Fatalf("duplicate lease ID %q", l.ID)
				}
				seen[l.ID] = true
			}
		}
	})
}

package app

import (
	"context"
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/cards"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/i18n"
	"github.com/nwverse/persona-extensions/extensions/persona-cards/internal/store"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// propHub is a deterministic, thread-safe in-memory style hub for bounded seeded property testing of the
// proposal / pending-save / background-scan concurrency protocol.
type propHub struct {
	mu          sync.Mutex
	set         wire.StyleSet
	history     map[int64]wire.StyleSet
	approvals   map[string]wire.StyleProposalStatus
	nextID      int
	proposeErr  *ext.Error
	onPropose   func()
	notFoundIDs map[string]bool
	proposedCnt int
}

func newPropHub() *propHub {
	set := wire.StyleSet{
		Revision: 1,
		At:       testNow,
		Cards: []wire.StyleCard{{
			ID:         "tc_0000000000000001",
			Version:    1,
			Name:       "To me",
			Rules:      "- Lead with conclusion",
			Source:     "from_history",
			DefaultUse: "owner",
		}},
		Bindings: []wire.StyleBinding{{Audience: "owner", Card: "tc_0000000000000001"}},
	}
	return &propHub{
		set:         set,
		history:     map[int64]wire.StyleSet{1: set},
		approvals:   map[string]wire.StyleProposalStatus{},
		notFoundIDs: map[string]bool{},
	}
}

func (h *propHub) Call(_ context.Context, method string, params, out any) error {
	switch method {
	case "style.current":
		q := params.(wire.StyleCurrentQuery)
		h.mu.Lock()
		defer h.mu.Unlock()
		if q.Revision == 0 {
			*out.(*wire.StyleSet) = h.set
			return nil
		}
		s, ok := h.history[q.Revision]
		if !ok {
			return &ext.Error{Code: "not_found", Message: "no revision"}
		}
		*out.(*wire.StyleSet) = s
		return nil
	case "style.propose":
		h.mu.Lock()
		hook := h.onPropose
		perr := h.proposeErr
		h.mu.Unlock()
		if hook != nil {
			hook()
		}
		if perr != nil {
			return perr
		}
		p := params.(wire.StyleProposal)
		h.mu.Lock()
		defer h.mu.Unlock()
		if p.Base != h.set.Revision {
			return &ext.Error{Code: wire.StyleErrorCodeToneConflict, Message: "stale base"}
		}
		h.nextID++
		h.proposedCnt++
		id := wire.StyleApprovalID(fmt.Sprintf("ix_prop_%d", h.nextID))
		st := wire.StyleProposalStatus{ApprovalID: id, Status: "pending"}
		h.approvals[string(id)] = st
		*out.(*wire.StyleProposalStatus) = st
		return nil
	case "style.proposal":
		q := params.(wire.StyleProposalQuery)
		h.mu.Lock()
		defer h.mu.Unlock()
		if h.notFoundIDs[string(q.ApprovalID)] {
			return &ext.Error{Code: "not_found", Message: "pruned"}
		}
		st, ok := h.approvals[string(q.ApprovalID)]
		if !ok {
			return &ext.Error{Code: "not_found", Message: "unknown"}
		}
		*out.(*wire.StyleProposalStatus) = st
		return nil
	default:
		return fmt.Errorf("unexpected method %s", method)
	}
}

func (h *propHub) settle(id string, outcome wire.StyleProposalState) {
	h.mu.Lock()
	defer h.mu.Unlock()
	st, ok := h.approvals[id]
	if !ok || st.Status != "pending" {
		return
	}
	st.Status = outcome
	if outcome == "applied" {
		next := h.set
		next.Revision++
		h.set = next
		h.history[next.Revision] = next
		st.Revision = next.Revision
	}
	h.approvals[id] = st
}

// TestProposalPendingStateMachineProperty runs a bounded seeded property test across the hardened proposal,
// pending-save, and background-scan concurrency protocol and checks anti-vacuity counters so every critical
// transition class is exercised.
func TestProposalPendingStateMachineProperty(t *testing.T) {
	const (
		numSeeds = 20
		steps    = 45
	)
	var (
		totalDeclines             int
		totalAccepts              int
		totalApplied              int
		totalReopenedByDecline    int
		totalReopenedByNotFound   int
		totalEvictedAppliedKept   int
		totalDupAcceptRejected    int
		totalConcurrentDeclineOK  int
		totalRefusedNoGhostDraft  int
		totalScanOverlapPrevented int
	)

	for seed := int64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewSource(seed))
		dir := t.TempDir()
		st, err := store.Open(dir)
		if err != nil {
			t.Fatal(err)
		}
		hub := newPropHub()
		curNow := testNow
		var nowMu sync.Mutex
		pl := New(nil)
		pl.now = func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return curNow
		}
		pl.mu.Lock()
		pl.ctx = context.Background()
		pl.hub = hub
		pl.st = st
		pl.lang = i18n.En
		pl.tz = time.UTC
		pl.granted = map[string]bool{"style.read": true, "style.write": true, "models": true}
		pl.styleOK = true
		pl.mu.Unlock()

		// Seed the to_owner draft (keep as_owner_casual absent so refused-save ghost-draft checks stay active).
		if err := st.Save(store.Card(cards.ToOwner), &cards.Draft{
			Key: cards.ToOwner, Name: "To me", Lang: "en", Source: "from_history",
			DefaultUse: "owner", RulesText: "- Lead with conclusion", Saved: "tc_0000000000000001", At: testNow,
		}); err != nil {
			t.Fatal(err)
		}
		s, err := pl.state()
		if err != nil {
			t.Fatal(err)
		}

		// Track declined keys and when they were declined to assert quiet-window preservation across merges.
		declinedAt := map[string]time.Time{}
		ruleSeq := 0
		nextProposal := func(longTerm bool) proposal {
			ruleSeq++
			txt := fmt.Sprintf("Keep rule %d concise", ruleSeq)
			return proposal{
				Card:     cards.ToOwner,
				Kind:     "add",
				Rule:     cards.Rule{Text: txt},
				Created:  pl.now(),
				Status:   "pending",
				LongTerm: longTerm,
			}
		}

		for step := 0; step < steps; step++ {
			nowMu.Lock()
			curNow = curNow.Add(time.Minute)
			stepNow := curNow
			nowMu.Unlock()

			switch rng.Intn(9) {
			case 0:
				// Merge a fresh proposal while concurrently declining an existing pending proposal.
				all := loadProposals(st)
				var declineTarget string
				for _, pr := range all.Items {
					if pr.Status == "pending" {
						declineTarget = pr.ID
						break
					}
				}
				incoming := []proposal{nextProposal(false)}
				if declineTarget != "" {
					var wg sync.WaitGroup
					wg.Add(2)
					go func() {
						defer wg.Done()
						_, _ = pl.mergeProposals(st, incoming, stepNow)
					}()
					go func() {
						defer wg.Done()
						_, _ = declineProposals(pl, s, []string{declineTarget})
					}()
					wg.Wait()
					after := loadProposals(st)
					for _, pr := range after.Items {
						if pr.ID == declineTarget {
							if pr.Status != "declined" {
								t.Fatalf("seed=%d step=%d: concurrent mergeProposals clobbered decline of %s to %q", seed, step, declineTarget, pr.Status)
							}
							declinedAt[pr.Key] = pr.Decided
							totalDeclines++
							totalConcurrentDeclineOK++
						}
					}
				} else {
					_, _ = pl.mergeProposals(st, incoming, stepNow)
				}

			case 1:
				// Re-propose a recently declined non-LongTerm rule: must stay suppressed within 30 days.
				all := loadProposals(st)
				for _, pr := range all.Items {
					if pr.Status == "declined" && stepNow.Sub(pr.Decided) < declineQuiet {
						dup := proposal{Card: pr.Card, Kind: "add", Rule: pr.Rule, Created: stepNow, Status: "pending"}
						n, err := pl.mergeProposals(st, []proposal{dup}, stepNow)
						if err != nil {
							t.Fatalf("seed=%d step=%d: mergeProposals: %v", seed, step, err)
						}
						if n != 0 {
							t.Fatalf("seed=%d step=%d: declined rule %s resurrected inside quiet window", seed, step, pr.Key)
						}
						break
					}
				}

			case 2:
				// Single accept of a pending proposal.
				pend := pendingProposals(loadProposals(st))
				if len(pend) == 0 {
					_, _ = pl.mergeProposals(st, []proposal{nextProposal(false)}, stepNow)
					pend = pendingProposals(loadProposals(st))
				}
				if len(pend) > 0 && len(waiting(loadPending(st))) < maxWaiting {
					target := pend[rng.Intn(len(pend))]
					if _, err := pl.acceptProposals(context.Background(), s, []string{target.ID}, ""); err == nil {
						totalAccepts++
					}
				}

			case 3:
				// Concurrent double-accept race on the same pending proposal with barrier inside style.propose.
				pend := pendingProposals(loadProposals(st))
				if len(pend) == 0 {
					_, _ = pl.mergeProposals(st, []proposal{nextProposal(false)}, stepNow)
					pend = pendingProposals(loadProposals(st))
				}
				if len(pend) > 0 && len(waiting(loadPending(st))) == 0 {
					target := pend[0]
					entered := make(chan struct{})
					release := make(chan struct{})
					var once sync.Once
					hub.mu.Lock()
					beforeProp := hub.proposedCnt
					hub.onPropose = func() {
						once.Do(func() { close(entered) })
						<-release
					}
					hub.mu.Unlock()

					errs := make(chan error, 2)
					go func() {
						_, err := pl.acceptProposals(context.Background(), s, []string{target.ID}, "")
						errs <- err
					}()
					<-entered
					go func() {
						_, err := pl.acceptProposals(context.Background(), s, []string{target.ID}, "")
						errs <- err
					}()
					close(release)
					e1, e2 := <-errs, <-errs
					hub.mu.Lock()
					hub.onPropose = nil
					afterProp := hub.proposedCnt
					hub.mu.Unlock()
					if afterProp-beforeProp != 1 {
						t.Fatalf("seed=%d step=%d: concurrent duplicate accept sent %d hub proposals, want 1", seed, step, afterProp-beforeProp)
					}
					if (e1 == nil) == (e2 == nil) {
						t.Fatalf("seed=%d step=%d: expected 1 ok and 1 rejection, got (%v, %v)", seed, step, e1, e2)
					}
					totalAccepts++
					totalDupAcceptRejected++
				}

			case 4:
				// Settle one waiting approval as applied, declined, or expired; then refreshPending.
				w := waiting(loadPending(st))
				if len(w) > 0 {
					ps := w[rng.Intn(len(w))]
					switch rng.Intn(3) {
					case 0:
						hub.settle(ps.ApprovalID, "applied")
						pl.refreshPending(context.Background(), s)
						totalApplied++
					case 1:
						hub.settle(ps.ApprovalID, "declined")
						pl.refreshPending(context.Background(), s)
						if len(ps.Proposals) > 0 {
							totalReopenedByDecline++
						}
					case 2:
						hub.settle(ps.ApprovalID, "expired")
						pl.refreshPending(context.Background(), s)
						if len(ps.Proposals) > 0 {
							totalReopenedByDecline++
						}
					}
				}

			case 5:
				// Simulate hub pruning an expired pending approval (style.proposal returns not_found).
				w := waiting(loadPending(st))
				if len(w) > 0 {
					ps := w[0]
					hub.mu.Lock()
					hub.notFoundIDs[ps.ApprovalID] = true
					hub.mu.Unlock()
					pl.refreshPending(context.Background(), s)
					if len(ps.Proposals) > 0 {
						totalReopenedByNotFound++
					}
				}

			case 6:
				// Evict an applied approval's revision from the 50-entry version window and mark it not_found on hub.
				allPend := loadPending(st)
				for _, ps := range allPend {
					if ps.Status == "applied" && ps.Revision > 0 {
						vs := make([]versionEntry, 0, maxVersions)
						baseRev := ps.Revision + 10
						for k := int64(0); k < maxVersions; k++ {
							vs = append(vs, versionEntry{Revision: baseRev + k, At: stepNow, How: "outside"})
						}
						if err := st.Save(store.Versions, vs); err != nil {
							t.Fatal(err)
						}
						hub.mu.Lock()
						hub.notFoundIDs[ps.ApprovalID] = true
						hub.mu.Unlock()
						pl.refreshPending(context.Background(), s)
						afterPend := loadPending(st)
						for _, ap := range afterPend {
							if ap.ApprovalID == ps.ApprovalID {
								if ap.Status != "applied" {
									t.Fatalf("seed=%d step=%d: evicted applied save %s downgraded to %q", seed, step, ap.ApprovalID, ap.Status)
								}
								totalEvictedAppliedKept++
							}
						}
						break
					}
				}

			case 7:
				// Refused save targeting an undrafted outward key must not persist a ghost draft on disk.
				if _, statErr := os.Stat(filepath.Join(dir, "cards", "as_owner_casual.json")); os.IsNotExist(statErr) {
					hub.mu.Lock()
					hub.proposeErr = &ext.Error{Code: wire.StyleErrorCodeToneInvalid, Message: "rejected"}
					hub.mu.Unlock()
					_, _, err := pl.proposeSave(context.Background(), s, saveArgs{
						Cards:  []cardEdit{{ID: cards.AsOwnerCasual, Name: "Ghost", Rules: "- brief"}},
						Reason: "refused check",
					}, nil)
					hub.mu.Lock()
					hub.proposeErr = nil
					hub.mu.Unlock()
					if err == nil {
						t.Fatalf("seed=%d step=%d: expected refused save error", seed, step)
					}
					if _, statErr := os.Stat(filepath.Join(dir, "cards", "as_owner_casual.json")); !os.IsNotExist(statErr) {
						t.Fatalf("seed=%d step=%d: refused save created ghost draft on disk", seed, step)
					}
					totalRefusedNoGhostDraft++
				}

			case 8:
				// Verify scan/refresh mutual exclusion: while a refresh slot is active, startScan refuses with busy.
				gate := make(chan struct{})
				var active atomic.Int32
				pl.mu.Lock()
				alreadyBusy := jobRunning(pl.job) || jobRunning(pl.refresh)
				if !alreadyBusy {
					job := &scanJob{done: make(chan struct{})}
					pl.refresh = job
					active.Add(1)
					go func() {
						defer func() {
							active.Add(-1)
							close(job.done)
						}()
						<-gate
					}()
				}
				pl.mu.Unlock()
				if !alreadyBusy {
					if _, err := pl.startScan(s, 3, []string{cards.ToOwner}); err == nil || errCode(err) != "busy" {
						close(gate)
						t.Fatalf("seed=%d step=%d: startScan during active refresh = %v, want busy", seed, step, err)
					}
					if active.Load() > 1 {
						close(gate)
						t.Fatalf("seed=%d step=%d: concurrent background slots > 1", seed, step)
					}
					totalScanOverlapPrevented++
					close(gate)
					pl.mu.Lock()
					rj := pl.refresh
					pl.mu.Unlock()
					<-rj.done
				}
			}

			// Check global invariants after every step.
			assertStateMachineInvariants(t, seed, step, st, declinedAt, stepNow)
		}
	}

	// Anti-vacuity assertions: fail if any critical state-machine transition class went unexercised.
	checks := []struct {
		name  string
		count int
	}{
		{"declines", totalDeclines},
		{"accepts", totalAccepts},
		{"applied", totalApplied},
		{"reopened_by_decline_or_expire", totalReopenedByDecline},
		{"reopened_by_not_found", totalReopenedByNotFound},
		{"evicted_applied_preserved", totalEvictedAppliedKept},
		{"duplicate_accept_rejected", totalDupAcceptRejected},
		{"concurrent_decline_preserved", totalConcurrentDeclineOK},
		{"refused_save_no_ghost_draft", totalRefusedNoGhostDraft},
		{"scan_refresh_overlap_blocked", totalScanOverlapPrevented},
	}
	for _, c := range checks {
		if c.count == 0 {
			t.Errorf("anti-vacuity failure: transition %q was exercised 0 times", c.name)
		}
	}
}

func assertStateMachineInvariants(t *testing.T, seed int64, step int, st *store.Store, declinedAt map[string]time.Time, now time.Time) {
	t.Helper()
	allPend := loadPending(st)
	if w := waiting(allPend); len(w) > maxWaiting {
		t.Fatalf("seed=%d step=%d: %d waiting saves exceeds maxWaiting=%d", seed, step, len(w), maxWaiting)
	}
	pendByID := make(map[string]pendingSave, len(allPend))
	for _, ps := range allPend {
		pendByID[ps.ApprovalID] = ps
	}
	allProps := loadProposals(st)
	seenIDs := make(map[string]bool, len(allProps.Items))
	for _, pr := range allProps.Items {
		if seenIDs[pr.ID] {
			t.Fatalf("seed=%d step=%d: duplicate proposal id %q", seed, step, pr.ID)
		}
		seenIDs[pr.ID] = true
		if pr.Status == "accepted" {
			ps, ok := pendByID[pr.ApprovalID]
			if ok && (ps.Status == "declined" || ps.Status == "expired" || ps.Status == "failed") {
				t.Fatalf("seed=%d step=%d: zombie accepted proposal %s linked to %s save %s", seed, step, pr.ID, ps.Status, ps.ApprovalID)
			}
		}
		if dAt, wasDeclined := declinedAt[pr.Key]; wasDeclined && now.Sub(dAt) < declineQuiet && !pr.LongTerm {
			if pr.Status == "pending" && !slices.Contains([]string{"declined", "accepted", "applied"}, pr.Status) {
				t.Fatalf("seed=%d step=%d: declined key %s reappeared as pending inside quiet window", seed, step, pr.Key)
			}
		}
	}
}

// TestWatermarkCommitStateMachineProperty runs a bounded seeded property test over mixed full scans, partial
// failures across to_owner / casual / formal, legacy watermark upgrades, and incremental weekly passes, verifying
// that failed sources never advance committed watermarks or hide unprocessed history from future weekly recovery.
func TestWatermarkCommitStateMachineProperty(t *testing.T) {
	const (
		numSeeds = 20
		steps    = 25
	)
	var (
		totalMixedToOwnerFailOutwardOK int
		totalMixedToOwnerOKOutwardFail int
		totalPartialOutwardTierFail    int
		totalWeeklyRecoveredAssistant  int
		totalWeeklyRecoveredFormal     int
		totalWeeklyClassifyFailed      int
		totalWeeklyVoiceFailed         int
		totalLegacyBackfill            int
		totalFullScanAllOK             int
	)

	for seed := int64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewSource(1000 + seed))
		hub := newSinceAwareHub()
		curNow := at("2026-10-01", 12)
		pl, s := newTestPluginWithHub(t, hub, func() time.Time { return curNow })

		// Optional legacy watermarks seed on half the seeds to cover legacy migration paths.
		if seed%2 == 0 {
			legacyAt := curNow.AddDate(0, 0, -2)
			if err := s.st.Save(store.Watermarks, watermarks{
				FirstScan: legacyAt,
				LastScan:  legacyAt,
			}); err != nil {
				t.Fatal(err)
			}
			totalLegacyBackfill++
		}

		// Reference model: oldest unprocessed assistant message time and formal chat day (zero/empty if none).
		var pendingAssistantAt time.Time
		pendingFormalDay := ""
		var lastWM watermarks
		msgSeq := 0
		ruleSeq := 0
		prevFamDay, prevFormDay := "", ""

		appendAssistant := func(day time.Time) {
			msgSeq++
			hub.convs = []wire.AssistantConversation{{ID: "conv-main", Origin: "user", Updated: day}}
			hub.msgs["conv-main"] = append(hub.msgs["conv-main"], wire.AssistantMessage{
				Seq: msgSeq, At: day, Role: "user", Text: fmt.Sprintf("always keep replies concise %d", msgSeq),
			})
			if pendingAssistantAt.IsZero() {
				pendingAssistantAt = day
			}
		}
		appendChats := func(day time.Time) {
			dayStr := day.Format(time.DateOnly)
			if dayStr == prevFormDay {
				return
			}
			hub.chats = []wire.KBEntry{
				{Kind: "chats", ID: "chat-dm", Name: "Friend", Extra: "dm", Source: "lark", Updated: day},
				{Kind: "chats", ID: "chat-group", Name: "Work", Extra: "group", Source: "lark", Updated: day},
			}
			hub.addChatLines("chat-dm", dayStr, prevFamDay, 18, "fam "+dayStr)
			hub.addChatLines("chat-group", dayStr, prevFormDay, 18, "form "+dayStr)
			prevFamDay = dayStr
			prevFormDay = dayStr
			if pendingFormalDay == "" {
				pendingFormalDay = dayStr
			}
		}

		// Seed initial history on day 0 and day 1.
		appendAssistant(curNow.Add(-24 * time.Hour))
		appendChats(curNow.Add(-24 * time.Hour))
		appendAssistant(curNow.Add(-time.Hour))
		appendChats(curNow)

		for step := 0; step < steps; step++ {
			curNow = curNow.AddDate(0, 0, 1)
			ruleSeq++
			hub.groupRule = fmt.Sprintf("Keep replies concise v%d", ruleSeq)
			hub.voiceRule["familiar"] = fmt.Sprintf("Stay casual v%d", ruleSeq)
			hub.voiceRule["formal"] = fmt.Sprintf("Stay direct v%d", ruleSeq)
			hub.failClassifyAll = false
			hub.failClassifyAt = 0
			hub.failGroup = false
			hub.failVoice["familiar"] = false
			hub.failVoice["formal"] = false

			// Inject fresh history on most steps so failures actually leave unprocessed items behind.
			if rng.Intn(3) != 0 {
				appendAssistant(curNow.Add(-2 * time.Hour))
				appendChats(curNow.Add(-2 * time.Hour))
			}

			switch rng.Intn(7) {
			case 0:
				// Full mixed scan: all cards succeed.
				if err := pl.runScan(context.Background(), s, &scanJob{done: make(chan struct{})}, 3, cards.Keys); err != nil {
					t.Fatalf("seed=%d step=%d: full scan failed: %v", seed, step, err)
				}
				pendingAssistantAt = time.Time{}
				pendingFormalDay = ""
				totalFullScanAllOK++

			case 1:
				// Mixed scan: to_owner fails in classify/group while outward succeeds.
				if rng.Intn(2) == 0 {
					hub.failClassifyAll = true
				} else {
					hub.failGroup = true
				}
				if err := pl.runScan(context.Background(), s, &scanJob{done: make(chan struct{})}, 3, cards.Keys); err != nil {
					t.Fatalf("seed=%d step=%d: mixed scan (to_owner fail) error: %v", seed, step, err)
				}
				// Formal succeeded; assistant did NOT succeed so pendingAssistantAt remains unprocessed.
				pendingFormalDay = ""
				totalMixedToOwnerFailOutwardOK++

			case 2:
				// Mixed scan: to_owner succeeds while outward fails completely.
				hub.failVoice["familiar"] = true
				hub.failVoice["formal"] = true
				if err := pl.runScan(context.Background(), s, &scanJob{done: make(chan struct{})}, 3, cards.Keys); err != nil {
					t.Fatalf("seed=%d step=%d: mixed scan (outward fail) error: %v", seed, step, err)
				}
				// Assistant succeeded; formal did NOT succeed so pendingFormalDay remains unprocessed.
				pendingAssistantAt = time.Time{}
				totalMixedToOwnerOKOutwardFail++

			case 3:
				// Partial outward failure: casual succeeds while formal fails.
				hub.failVoice["formal"] = true
				job := &scanJob{done: make(chan struct{})}
				if err := pl.runScan(context.Background(), s, job, 3, cards.Outward); err != nil {
					t.Fatalf("seed=%d step=%d: partial outward scan error: %v", seed, step, err)
				}
				if job.report.Error == "" {
					t.Fatalf("seed=%d step=%d: partial outward failure swallowed error", seed, step)
				}
				totalPartialOutwardTierFail++

			case 4:
				// Healthy incremental weekly pass: recovers any pending assistant / formal history.
				hadPendingAssistant := !pendingAssistantAt.IsZero()
				hadPendingFormal := pendingFormalDay != ""
				formalDraft, _ := loadDraft(s.st, cards.AsOwnerFormal)
				if _, err := pl.findProposals(context.Background(), s); err != nil {
					t.Fatalf("seed=%d step=%d: healthy weekly failed: %v", seed, step, err)
				}
				if baseline(s.st) {
					if hadPendingAssistant {
						pendingAssistantAt = time.Time{}
						totalWeeklyRecoveredAssistant++
					}
					if hadPendingFormal && formalDraft != nil {
						pendingFormalDay = ""
						totalWeeklyRecoveredFormal++
					}
				}

			case 5:
				// Failing weekly pass (classify fails): ensure new assistant work exists so classify is hit.
				if baseline(s.st) {
					if pendingAssistantAt.IsZero() {
						appendAssistant(curNow.Add(-time.Hour))
					}
					hub.failClassifyAll = true
					if _, err := pl.findProposals(context.Background(), s); err == nil {
						t.Fatalf("seed=%d step=%d: expected weekly classify error", seed, step)
					}
					totalWeeklyClassifyFailed++
				}

			case 6:
				// Failing weekly pass during outward voice call (to_owner succeeds, formal voice fails with >=30 lines).
				formalDraft, _ := loadDraft(s.st, cards.AsOwnerFormal)
				if baseline(s.st) && formalDraft != nil {
					dayStr := curNow.Format(time.DateOnly)
					if dayStr != prevFormDay {
						hub.chats = []wire.KBEntry{
							{Kind: "chats", ID: "chat-dm", Name: "Friend", Extra: "dm", Source: "lark", Updated: curNow},
							{Kind: "chats", ID: "chat-group", Name: "Work", Extra: "group", Source: "lark", Updated: curNow},
						}
						hub.addChatLines("chat-dm", dayStr, prevFamDay, 10, "fam "+dayStr)
						hub.addChatLines("chat-group", dayStr, prevFormDay, 40, "form "+dayStr)
						prevFamDay = dayStr
						prevFormDay = dayStr
						if pendingFormalDay == "" {
							pendingFormalDay = dayStr
						}
					}
					hub.failVoice["formal"] = true
					if _, err := pl.findProposals(context.Background(), s); err != nil {
						// Assistant phase committed cleanly; formal phase failed so pendingFormalDay remains unprocessed.
						pendingAssistantAt = time.Time{}
						totalWeeklyVoiceFailed++
					} else {
						pendingAssistantAt = time.Time{}
						pendingFormalDay = ""
					}
				}
			}

			wm := loadWatermarks(s.st)
			// Invariant 1: Monotonicity of committed per-source timestamps and watermarks.
			if wm.LastAssistantScan.Before(lastWM.LastAssistantScan) {
				t.Fatalf("seed=%d step=%d: LastAssistantScan regressed %v -> %v", seed, step, lastWM.LastAssistantScan, wm.LastAssistantScan)
			}
			if wm.LastChatsScan.Before(lastWM.LastChatsScan) {
				t.Fatalf("seed=%d step=%d: LastChatsScan regressed %v -> %v", seed, step, lastWM.LastChatsScan, wm.LastChatsScan)
			}
			for id, prevAt := range lastWM.Assistant {
				if wm.Assistant[id].Before(prevAt) {
					t.Fatalf("seed=%d step=%d: Assistant[%s] regressed %v -> %v", seed, step, id, prevAt, wm.Assistant[id])
				}
			}
			for id, prevDay := range lastWM.Chats {
				if wm.Chats[id] < prevDay {
					t.Fatalf("seed=%d step=%d: Chats[%s] regressed %q -> %q", seed, step, id, prevDay, wm.Chats[id])
				}
			}
			lastWM = wm

			// Invariant 2: Unprocessed assistant history is never hidden by committed watermarks or assistantSince.
			if !pendingAssistantAt.IsZero() {
				if !wm.Assistant["conv-main"].Before(pendingAssistantAt) {
					t.Fatalf("seed=%d step=%d: unprocessed assistant msg at %v hidden by wm.Assistant=%v", seed, step, pendingAssistantAt, wm.Assistant["conv-main"])
				}
				if wm.assistantSince(curNow).After(pendingAssistantAt) {
					t.Fatalf("seed=%d step=%d: unprocessed assistant msg at %v hidden by assistantSince=%v (wm=%+v)", seed, step, pendingAssistantAt, wm.assistantSince(curNow), wm)
				}
			}

			// Invariant 3: Unprocessed formal chat history is never hidden by committed chat watermarks or chatsSince.
			if pendingFormalDay != "" {
				if wm.Chats["chat-group"] >= pendingFormalDay {
					t.Fatalf("seed=%d step=%d: unprocessed formal day %s hidden by wm.Chats=%q", seed, step, pendingFormalDay, wm.Chats["chat-group"])
				}
				if s.day(wm.chatsSince(curNow)) > pendingFormalDay {
					t.Fatalf("seed=%d step=%d: unprocessed formal day %s hidden by chatsSince=%v (wm=%+v)", seed, step, pendingFormalDay, wm.chatsSince(curNow), wm)
				}
			}
		}
	}

	checks := []struct {
		name  string
		count int
	}{
		{"full_scan_all_ok", totalFullScanAllOK},
		{"mixed_to_owner_fail_outward_ok", totalMixedToOwnerFailOutwardOK},
		{"mixed_to_owner_ok_outward_fail", totalMixedToOwnerOKOutwardFail},
		{"partial_outward_tier_fail", totalPartialOutwardTierFail},
		{"weekly_recovered_assistant", totalWeeklyRecoveredAssistant},
		{"weekly_recovered_formal", totalWeeklyRecoveredFormal},
		{"weekly_classify_failed", totalWeeklyClassifyFailed},
		{"weekly_voice_failed", totalWeeklyVoiceFailed},
		{"legacy_backfill", totalLegacyBackfill},
	}
	for _, c := range checks {
		if c.count == 0 {
			t.Errorf("anti-vacuity failure: watermark transition %q was exercised 0 times", c.name)
		}
	}
}

// TestChatWatermarkCommitStateMachineProperty runs a bounded seeded property test over weekly and full-scan chat
// watermark commits: below-threshold settings, silent chats, formal voice failures, incomplete kb.day reads, and
// per-setting commit-map interleavings. It asserts that no unprocessed or failed day ever falls below a committed
// watermark and enforces post-call observation coverage gates so every transition class is actually exercised.
func TestChatWatermarkCommitStateMachineProperty(t *testing.T) {
	const (
		numSeeds   = 16
		steps      = 8
		aboveLines = 100
		belowLines = 1
	)
	var (
		totalFullScans           int
		totalHealthyWeekly       int
		totalBelowBlocked        int
		totalPartialFormalOnly   int
		totalPartialCasualOnly   int
		totalSilentAdvanced      int
		totalIncompleteBlocked   int
		totalVoiceFailureBlocked int
		totalObservedAfterCall   int
	)

	for seed := int64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewSource(5000 + seed))
		hub := newSinceAwareHub()
		simDay := time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)
		curNow := simDay.Add(12 * time.Hour)
		pl, s := newTestPluginWithHub(t, hub, func() time.Time { return curNow })
		chats := []string{"chat-formal", "chat-casual", "chat-silent"}
		lastDay := map[string]string{}
		latestDay := map[string]string{}
		updated := map[string]time.Time{}
		pending := map[string]map[string]bool{"chat-formal": {}, "chat-casual": {}}
		pendingAbove := map[string]bool{}
		seedCounts := map[string]int{}
		observe := func(kind string) {
			seedCounts[kind]++
			totalObservedAfterCall++
		}
		nextDay := func() string {
			simDay = simDay.AddDate(0, 0, 1)
			curNow = simDay.Add(12 * time.Hour)
			return simDay.Format(time.DateOnly)
		}
		refreshChats := func() {
			hub.chats = []wire.KBEntry{
				{Kind: "chats", ID: "chat-formal", Name: "Work", Extra: "group", Source: "lark", Updated: updated["chat-formal"]},
				{Kind: "chats", ID: "chat-casual", Name: "Friend", Extra: "dm", Source: "lark", Updated: updated["chat-casual"]},
				{Kind: "chats", ID: "chat-silent", Name: "Quiet", Extra: "group", Source: "lark", Updated: updated["chat-silent"]},
			}
		}
		addOwnerDay := func(chat, day string, count int, prefix string) {
			hub.addChatLines(chat, day, lastDay[chat], count, prefix)
			lastDay[chat] = day
			latestDay[chat] = day
			updated[chat] = simDay.Add(10 * time.Hour)
			if count > 0 {
				pending[chat][day] = true
				if count >= minNewLines {
					pendingAbove[chat] = true
				}
			}
		}
		addSilentDay := func(day string) {
			if hub.days["chat-silent"] == nil {
				hub.days["chat-silent"] = map[string]wire.KBDayResult{}
			}
			hub.days["chat-silent"][day] = wire.KBDayResult{Day: day, Prev: lastDay["chat-silent"], SentOrigin: "available",
				Messages: []wire.KBDayMessage{{N: 1, Text: "10:00 Riley Sample: quiet " + day}}}
			lastDay["chat-silent"] = day
			latestDay["chat-silent"] = day
			updated["chat-silent"] = simDay.Add(10 * time.Hour)
		}
		clearPending := func(chat, through string) {
			for day := range pending[chat] {
				if day <= through {
					delete(pending[chat], day)
				}
			}
		}
		assertPending := func(step int) {
			wm := loadWatermarks(s.st)
			for chat, days := range pending {
				for day := range days {
					if wm.Chats[chat] >= day {
						t.Fatalf("seed=%d step=%d: unprocessed day %s hidden by wm.Chats[%s]=%q", seed, step, day, chat, wm.Chats[chat])
					}
				}
			}
		}
		healthyWeekly := func(step int) {
			before := loadWatermarks(s.st)
			formalProc := pendingAbove["chat-formal"]
			casualProc := pendingAbove["chat-casual"]
			if _, err := pl.findProposals(context.Background(), s); err != nil {
				t.Fatalf("seed=%d step=%d: healthy weekly failed: %v", seed, step, err)
			}
			after := loadWatermarks(s.st)
			totalHealthyWeekly++
			observe("healthy_weekly")
			for _, item := range []struct {
				chat string
				proc bool
			}{{"chat-formal", formalProc}, {"chat-casual", casualProc}} {
				if item.proc {
					if after.Chats[item.chat] != latestDay[item.chat] {
						t.Fatalf("seed=%d step=%d: processed %s watermark = %q, want latest %q", seed, step, item.chat, after.Chats[item.chat], latestDay[item.chat])
					}
					clearPending(item.chat, after.Chats[item.chat])
					pendingAbove[item.chat] = false
					observe("processed_setting")
					continue
				}
				if after.Chats[item.chat] != before.Chats[item.chat] {
					t.Fatalf("seed=%d step=%d: below-threshold %s watermark advanced %q -> %q", seed, step, item.chat, before.Chats[item.chat], after.Chats[item.chat])
				}
				if hub.kbDayReads[item.chat] == 0 {
					t.Fatalf("seed=%d step=%d: below-threshold %s was never read", seed, step, item.chat)
				}
				totalBelowBlocked++
				observe("below_threshold_blocked")
			}
			if formalProc && !casualProc {
				totalPartialFormalOnly++
				observe("partial_formal_only")
			}
			if casualProc && !formalProc {
				totalPartialCasualOnly++
				observe("partial_casual_only")
			}
			if after.Chats["chat-silent"] != latestDay["chat-silent"] {
				t.Fatalf("seed=%d step=%d: silent chat watermark = %q, want latest %q", seed, step, after.Chats["chat-silent"], latestDay["chat-silent"])
			}
			if after.Chats["chat-silent"] == before.Chats["chat-silent"] {
				t.Fatalf("seed=%d step=%d: complete silent chat did not advance (%q)", seed, step, after.Chats["chat-silent"])
			}
			totalSilentAdvanced++
			observe("silent_advanced")
		}

		initDay := nextDay()
		addOwnerDay("chat-formal", initDay, aboveLines, "init formal")
		addOwnerDay("chat-casual", initDay, aboveLines, "init casual")
		addSilentDay(initDay)
		refreshChats()
		if err := pl.runScan(context.Background(), s, &scanJob{done: make(chan struct{})}, 3, cards.Keys); err != nil {
			t.Fatalf("seed=%d initial full scan: %v", seed, err)
		}
		wm0 := loadWatermarks(s.st)
		for _, chat := range chats {
			if wm0.Chats[chat] != initDay {
				t.Fatalf("seed=%d initial wm.Chats[%s] = %q, want %q", seed, chat, wm0.Chats[chat], initDay)
			}
		}
		for _, chat := range []string{"chat-formal", "chat-casual"} {
			pending[chat] = map[string]bool{}
			pendingAbove[chat] = false
		}
		totalSilentAdvanced++
		observe("silent_advanced")
		lastWM := wm0

		for step := 0; step < steps; step++ {
			scenario := (step + int(seed)) % 8
			hub.failKBDay = map[string]bool{}
			hub.failVoice["familiar"] = false
			hub.failVoice["formal"] = false
			hub.failClassifyAll = false
			hub.failGroup = false
			hub.kbDayReads = map[string]int{}
			hub.kbDayFails = 0
			hub.voiceFails = 0

			switch scenario {
			case 0, 4:
				day := nextDay()
				addOwnerDay("chat-formal", day, aboveLines, "full formal")
				addOwnerDay("chat-casual", day, aboveLines, "full casual")
				addSilentDay(day)
				refreshChats()
				before := loadWatermarks(s.st)
				if err := pl.runScan(context.Background(), s, &scanJob{done: make(chan struct{})}, 3, cards.Keys); err != nil {
					t.Fatalf("seed=%d step=%d: full scan failed: %v", seed, step, err)
				}
				after := loadWatermarks(s.st)
				for _, chat := range chats {
					if after.Chats[chat] != latestDay[chat] {
						t.Fatalf("seed=%d step=%d: full scan wm.Chats[%s] = %q, want %q", seed, step, chat, after.Chats[chat], latestDay[chat])
					}
				}
				if after.Chats["chat-silent"] == before.Chats["chat-silent"] {
					t.Fatalf("seed=%d step=%d: full scan silent chat did not advance", seed, step)
				}
				totalSilentAdvanced++
				observe("silent_advanced")
				for _, chat := range []string{"chat-formal", "chat-casual"} {
					pending[chat] = map[string]bool{}
					pendingAbove[chat] = false
				}
				totalFullScans++
				observe("full_scan")

			case 1:
				fa, ca := rng.Intn(2) == 0, rng.Intn(2) == 0
				day := nextDay()
				countF, countC := belowLines, belowLines
				if fa {
					countF = aboveLines
				}
				if ca {
					countC = aboveLines
				}
				addOwnerDay("chat-formal", day, countF, "healthy formal")
				addOwnerDay("chat-casual", day, countC, "healthy casual")
				addSilentDay(day)
				refreshChats()
				healthyWeekly(step)

			case 2:
				ca := rng.Intn(2) == 0
				day := nextDay()
				addOwnerDay("chat-formal", day, aboveLines, "voice formal")
				countC := belowLines
				if ca {
					countC = aboveLines
				}
				addOwnerDay("chat-casual", day, countC, "voice casual")
				addSilentDay(day)
				refreshChats()
				hub.failVoice["formal"] = true
				before := loadWatermarks(s.st)
				if _, err := pl.findProposals(context.Background(), s); err == nil {
					t.Fatalf("seed=%d step=%d: expected formal voice failure", seed, step)
				}
				if hub.voiceFails == 0 {
					t.Fatalf("seed=%d step=%d: formal voice failure was not hit", seed, step)
				}
				after := loadWatermarks(s.st)
				for _, chat := range chats {
					if after.Chats[chat] != before.Chats[chat] {
						t.Fatalf("seed=%d step=%d: voice-failed weekly advanced wm.Chats[%s] %q -> %q", seed, step, chat, before.Chats[chat], after.Chats[chat])
					}
				}
				totalVoiceFailureBlocked++
				observe("voice_failure_blocked")

			case 3:
				target := chats[rng.Intn(len(chats))]
				fa, ca := rng.Intn(2) == 0, rng.Intn(2) == 0
				countF, countC := belowLines, belowLines
				if fa {
					countF = aboveLines
				}
				if ca {
					countC = aboveLines
				}
				midDay := nextDay()
				switch target {
				case "chat-formal":
					addOwnerDay("chat-formal", midDay, countF, "fail formal mid")
				case "chat-casual":
					addOwnerDay("chat-casual", midDay, countC, "fail casual mid")
				case "chat-silent":
					addSilentDay(midDay)
				}
				currentDay := nextDay()
				addOwnerDay("chat-formal", currentDay, countF, "fail formal cur")
				addOwnerDay("chat-casual", currentDay, countC, "fail casual cur")
				addSilentDay(currentDay)
				hub.failKBDay[target+"|"+midDay] = true
				refreshChats()
				before := loadWatermarks(s.st)
				formalProc := pendingAbove["chat-formal"]
				casualProc := pendingAbove["chat-casual"]
				if _, err := pl.findProposals(context.Background(), s); err != nil {
					t.Fatalf("seed=%d step=%d: weekly with kb.day failure returned %v", seed, step, err)
				}
				after := loadWatermarks(s.st)
				if hub.kbDayFails == 0 {
					t.Fatalf("seed=%d step=%d: injected kb.day failure was not hit", seed, step)
				}
				if hub.kbDayReads[target] == 0 {
					t.Fatalf("seed=%d step=%d: target chat %s was not read", seed, step, target)
				}
				if after.Chats[target] != before.Chats[target] {
					t.Fatalf("seed=%d step=%d: incomplete read advanced wm.Chats[%s] %q -> %q", seed, step, target, before.Chats[target], after.Chats[target])
				}
				if after.Chats[target] >= midDay {
					t.Fatalf("seed=%d step=%d: failed day %s hidden under wm.Chats[%s]=%q", seed, step, midDay, target, after.Chats[target])
				}
				totalIncompleteBlocked++
				observe("incomplete_blocked")
				if target != "chat-formal" {
					if formalProc {
						if after.Chats["chat-formal"] != latestDay["chat-formal"] {
							t.Fatalf("seed=%d step=%d: formal watermark = %q, want %q", seed, step, after.Chats["chat-formal"], latestDay["chat-formal"])
						}
						clearPending("chat-formal", after.Chats["chat-formal"])
						pendingAbove["chat-formal"] = false
						observe("processed_setting")
					} else {
						if after.Chats["chat-formal"] != before.Chats["chat-formal"] {
							t.Fatalf("seed=%d step=%d: below-threshold formal advanced", seed, step)
						}
						totalBelowBlocked++
						observe("below_threshold_blocked")
					}
				}
				if target != "chat-casual" {
					if casualProc {
						if after.Chats["chat-casual"] != latestDay["chat-casual"] {
							t.Fatalf("seed=%d step=%d: casual watermark = %q, want %q", seed, step, after.Chats["chat-casual"], latestDay["chat-casual"])
						}
						clearPending("chat-casual", after.Chats["chat-casual"])
						pendingAbove["chat-casual"] = false
						observe("processed_setting")
					} else {
						if after.Chats["chat-casual"] != before.Chats["chat-casual"] {
							t.Fatalf("seed=%d step=%d: below-threshold casual advanced", seed, step)
						}
						totalBelowBlocked++
						observe("below_threshold_blocked")
					}
				}
				if target != "chat-silent" {
					if after.Chats["chat-silent"] != latestDay["chat-silent"] {
						t.Fatalf("seed=%d step=%d: silent watermark = %q, want %q", seed, step, after.Chats["chat-silent"], latestDay["chat-silent"])
					}
					totalSilentAdvanced++
					observe("silent_advanced")
				}

			case 5:
				day := nextDay()
				addOwnerDay("chat-formal", day, belowLines, "below formal")
				addOwnerDay("chat-casual", day, belowLines, "below casual")
				addSilentDay(day)
				refreshChats()
				healthyWeekly(step)

			case 6:
				day := nextDay()
				addOwnerDay("chat-formal", day, aboveLines, "partial formal")
				addOwnerDay("chat-casual", day, belowLines, "partial formal casual")
				addSilentDay(day)
				refreshChats()
				healthyWeekly(step)

			case 7:
				day := nextDay()
				addOwnerDay("chat-formal", day, belowLines, "partial casual formal")
				addOwnerDay("chat-casual", day, aboveLines, "partial casual")
				addSilentDay(day)
				refreshChats()
				healthyWeekly(step)
			}

			wm := loadWatermarks(s.st)
			for _, chat := range chats {
				if wm.Chats[chat] < lastWM.Chats[chat] {
					t.Fatalf("seed=%d step=%d: wm.Chats[%s] regressed %q -> %q", seed, step, chat, lastWM.Chats[chat], wm.Chats[chat])
				}
			}
			lastWM = wm
			assertPending(step)
		}

		for _, kind := range []string{
			"full_scan", "healthy_weekly", "below_threshold_blocked", "silent_advanced",
			"incomplete_blocked", "voice_failure_blocked", "partial_formal_only", "partial_casual_only",
		} {
			if seedCounts[kind] == 0 {
				t.Fatalf("seed=%d anti-vacuity: post-call observed transition %q 0 times", seed, kind)
			}
		}
	}

	checks := []struct {
		name  string
		count int
	}{
		{"full_scan", totalFullScans},
		{"healthy_weekly", totalHealthyWeekly},
		{"below_threshold_blocked", totalBelowBlocked},
		{"partial_formal_only", totalPartialFormalOnly},
		{"partial_casual_only", totalPartialCasualOnly},
		{"silent_advanced", totalSilentAdvanced},
		{"incomplete_blocked", totalIncompleteBlocked},
		{"voice_failure_blocked", totalVoiceFailureBlocked},
		{"post_call_observations", totalObservedAfterCall},
	}
	for _, c := range checks {
		if c.count == 0 {
			t.Errorf("anti-vacuity failure: observed transition %q was exercised 0 times", c.name)
		}
	}
}

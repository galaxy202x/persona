package proposalbrief

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type modelReplyKind uint8

const (
	modelReplyValid modelReplyKind = iota
	modelReplyTooShort
	modelReplyError
)

type controllableCall struct {
	id      int
	cancel  context.CancelFunc
	release chan modelReplyKind
	done    chan struct{}
	res     wire.OutboundPrepareResult
	err     error
}

type gatedCompleter struct {
	mu      sync.Mutex
	entered chan int
	calls   map[int]*controllableCall
}

func newGatedCompleter() *gatedCompleter {
	return &gatedCompleter{
		entered: make(chan int, 64),
		calls:   make(map[int]*controllableCall),
	}
}

func (g *gatedCompleter) register(call *controllableCall) {
	g.mu.Lock()
	g.calls[call.id] = call
	g.mu.Unlock()
}

func (g *gatedCompleter) ModelComplete(ctx context.Context, p wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	// Extract the deterministic call id tag embedded in Ask.
	id := -1
	if len(p.Messages) > 0 {
		for _, line := range strings.Split(p.Messages[0].Content, "\n") {
			if strings.HasPrefix(line, "ASK: call-") {
				if parsed, err := strconv.Atoi(strings.TrimPrefix(line, "ASK: call-")); err == nil {
					id = parsed
				}
				break
			}
		}
	}
	g.mu.Lock()
	call := g.calls[id]
	g.mu.Unlock()
	if call == nil {
		return wire.ModelCompleteResult{}, errors.New("unexpected unregistered model call")
	}
	g.entered <- id
	select {
	case kind := <-call.release:
		switch kind {
		case modelReplyValid:
			return wire.ModelCompleteResult{Text: validTestBrief(), Model: "model-seed"}, nil
		case modelReplyTooShort:
			return wire.ModelCompleteResult{Text: "## Decision Brief\n\n### Problem\nShort.", Model: "model-seed"}, nil
		default:
			return wire.ModelCompleteResult{}, errors.New("upstream unavailable")
		}
	case <-ctx.Done():
		return wire.ModelCompleteResult{}, ctx.Err()
	}
}

// TestEngineDrainAndLifecycleSeededModel drives the engine's completer
// publication, drain admission gate, cancellation, and schema-valid output
// invariants across bounded deterministic seeds with anti-vacuity coverage
// assertions without fixed sleeps.
func TestEngineDrainAndLifecycleSeededModel(t *testing.T) {
	var (
		nilHubPrepareSkipped       int
		pausedPrepareSkipped       int
		canceledBeforeStartSkipped int
		admittedInflight           int
		drainWhileActiveSawBusy    int
		drainAfterReleaseSawDrain  int
		canceledInflightReleased   int
		resumedAfterDrain          int
		unnegotiatedDrainRejected  int
		validComposedCount         int
		guardRejectedCount         int
		errorFailOpenCount         int
	)

	seeds := []uint64{1, 7, 42, 1337, 20261227, 99991, 314159, 271828}
	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		h := newBriefHandler()
		completer := newGatedCompleter()

		drainEnabled := false
		paused := false
		hubConfigured := false
		nextID := 1
		inflight := make(map[int]*controllableCall)

		assertValidWireResult := func(res wire.OutboundPrepareResult) {
			t.Helper()
			raw, err := json.Marshal(res)
			if err != nil {
				t.Fatalf("seed=%d marshal result: %v", seed, err)
			}
			if err := wire.ValidateJSON("OutboundPrepareResult", raw); err != nil {
				t.Fatalf("seed=%d OutboundPrepareResult schema violation: %v (raw=%s)", seed, err, string(raw))
			}
			if !slices.Contains(res.GuardCodes, "bare_id_in_background") {
				t.Fatalf("seed=%d deterministic precheck code missing: %v", seed, res.GuardCodes)
			}
		}

		checkStatus := func() {
			t.Helper()
			st, err := h.engine.drain.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus})
			if !drainEnabled {
				var coded *ext.Error
				if !errors.As(err, &coded) || coded.Code != wire.ErrorCodeUnknownMethod {
					t.Fatalf("seed=%d unnegotiated status got (%+v, %v), want unknown_method", seed, st, err)
				}
				unnegotiatedDrainRejected++
				return
			}
			if err != nil {
				t.Fatalf("seed=%d drain status error: %v", seed, err)
			}
			wantSafe := len(inflight) == 0
			wantDrained := paused && len(inflight) == 0
			if st.SafeToCutover != wantSafe || st.Drained != wantDrained || st.Resumed {
				t.Fatalf("seed=%d status=%+v, want safe=%v drained=%v paused=%v active=%d",
					seed, st, wantSafe, wantDrained, paused, len(inflight))
			}
			if wantDrained {
				drainAfterReleaseSawDrain++
			}
		}

		pickInflightID := func() int {
			ids := make([]int, 0, len(inflight))
			for id := range inflight {
				ids = append(ids, id)
			}
			slices.Sort(ids)
			return ids[rng.IntN(len(ids))]
		}

		for step := 0; step < 120; step++ {
			switch op := rng.IntN(9); op {
			case 0: // Configure nil hub (exercises typed-nil protection) and toggle drain capability.
				enable := rng.IntN(2) == 1
				h.engine.drain.Enable(enable)
				h.engine.setHub(nil)
				drainEnabled = enable
				if !enable {
					paused = false
				}
				hubConfigured = false

			case 1: // Configure live completer and toggle drain capability.
				enable := rng.IntN(2) == 1
				h.engine.drain.Enable(enable)
				h.engine.setCompleter(completer)
				drainEnabled = enable
				if !enable {
					paused = false
				}
				hubConfigured = true

			case 2, 3: // Eligible Prepare call.
				id := nextID
				nextID++
				params := wire.OutboundPrepareParams{
					Surface: surfaceDocument,
					Purpose: "review",
					Channel: "doc",
					Text:    testProposalBody(),
					Ask:     "call-" + strconv.Itoa(id),
				}
				if !hubConfigured || paused {
					res, err := h.Prepare(t.Context(), params)
					if err != nil {
						t.Fatalf("seed=%d step=%d fail-open prepare errored: %v", seed, step, err)
					}
					assertValidWireResult(res)
					if res.Text != "" || res.Model != "" {
						t.Fatalf("seed=%d step=%d skipped prepare unexpectedly composed: %+v", seed, step, res)
					}
					if !hubConfigured {
						nilHubPrepareSkipped++
					} else {
						pausedPrepareSkipped++
					}
					continue
				}
				if len(inflight) >= 4 {
					continue
				}
				cctx, cancel := context.WithCancel(t.Context())
				call := &controllableCall{
					id:      id,
					cancel:  cancel,
					release: make(chan modelReplyKind, 1),
					done:    make(chan struct{}),
				}
				completer.register(call)
				inflight[id] = call
				admittedInflight++
				go func() {
					defer close(call.done)
					call.res, call.err = h.Prepare(cctx, params)
				}()
				enteredID := <-completer.entered
				if enteredID != id {
					t.Fatalf("seed=%d step=%d entered call %d, want %d", seed, step, enteredID, id)
				}

			case 4: // Pre-canceled Prepare call must never enter ModelComplete or affect drain.
				cctx, cancel := context.WithCancel(t.Context())
				cancel()
				res, err := h.Prepare(cctx, wire.OutboundPrepareParams{
					Surface: surfaceDocument,
					Purpose: "review",
					Text:    testProposalBody(),
					Ask:     "call-canceled",
				})
				if err != nil {
					t.Fatalf("seed=%d step=%d canceled prepare error: %v", seed, step, err)
				}
				assertValidWireResult(res)
				if res.Text != "" {
					t.Fatalf("seed=%d step=%d canceled prepare composed text", seed, step)
				}
				canceledBeforeStartSkipped++

			case 5: // Drain action.
				dr, err := h.engine.drain.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
				if !drainEnabled {
					var coded *ext.Error
					if !errors.As(err, &coded) || coded.Code != wire.ErrorCodeUnknownMethod {
						t.Fatalf("seed=%d step=%d unnegotiated drain got (%+v, %v)", seed, step, dr, err)
					}
					unnegotiatedDrainRejected++
					continue
				}
				if err != nil {
					t.Fatalf("seed=%d step=%d drain error: %v", seed, step, err)
				}
				paused = true
				wantIdle := len(inflight) == 0
				if dr.SafeToCutover != wantIdle || dr.Drained != wantIdle || dr.Resumed {
					t.Fatalf("seed=%d step=%d drain=%+v wantIdle=%v active=%d", seed, step, dr, wantIdle, len(inflight))
				}
				if !wantIdle {
					drainWhileActiveSawBusy++
				} else {
					drainAfterReleaseSawDrain++
				}

			case 6: // Resume action.
				wasPaused := paused
				rs, err := h.engine.drain.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionResume})
				if !drainEnabled {
					var coded *ext.Error
					if !errors.As(err, &coded) || coded.Code != wire.ErrorCodeUnknownMethod {
						t.Fatalf("seed=%d step=%d unnegotiated resume got (%+v, %v)", seed, step, rs, err)
					}
					unnegotiatedDrainRejected++
					continue
				}
				if err != nil {
					t.Fatalf("seed=%d step=%d resume error: %v", seed, step, err)
				}
				paused = false
				if !rs.Resumed || rs.Drained || rs.SafeToCutover != (len(inflight) == 0) {
					t.Fatalf("seed=%d step=%d resume=%+v active=%d", seed, step, rs, len(inflight))
				}
				if wasPaused {
					resumedAfterDrain++
				}

			case 7: // Release one in-flight call with valid / guard-rejected / error reply.
				if len(inflight) == 0 {
					checkStatus()
					continue
				}
				id := pickInflightID()
				call := inflight[id]
				delete(inflight, id)
				kind := modelReplyKind(rng.IntN(3))
				call.release <- kind
				<-call.done
				call.cancel()
				if call.err != nil {
					t.Fatalf("seed=%d step=%d completed prepare errored: %v", seed, step, call.err)
				}
				assertValidWireResult(call.res)
				switch kind {
				case modelReplyValid:
					if !strings.HasPrefix(call.res.Text, docBriefMarker) || call.res.Model != "model-seed" {
						t.Fatalf("seed=%d step=%d valid reply not composed: %+v", seed, step, call.res)
					}
					validComposedCount++
				case modelReplyTooShort:
					if call.res.Text != "" || !slices.Contains(call.res.GuardCodes, "brief_too_short") {
						t.Fatalf("seed=%d step=%d guard-rejected reply mismatch: %+v", seed, step, call.res)
					}
					guardRejectedCount++
				case modelReplyError:
					if call.res.Text != "" {
						t.Fatalf("seed=%d step=%d error reply must fail open: %+v", seed, step, call.res)
					}
					errorFailOpenCount++
				}

			case 8: // Cancel one in-flight call and verify drain releases cleanly.
				if len(inflight) == 0 {
					checkStatus()
					continue
				}
				id := pickInflightID()
				call := inflight[id]
				delete(inflight, id)
				call.cancel()
				<-call.done
				if call.err != nil {
					t.Fatalf("seed=%d step=%d canceled in-flight prepare errored: %v", seed, step, call.err)
				}
				assertValidWireResult(call.res)
				if call.res.Text != "" {
					t.Fatalf("seed=%d step=%d canceled in-flight prepare must not compose", seed, step)
				}
				canceledInflightReleased++
			}
			checkStatus()
		}

		// Cleanly drain all remaining in-flight calls and verify final idle cutover state.
		for id, call := range inflight {
			call.cancel()
			<-call.done
			delete(inflight, id)
		}
		checkStatus()
	}

	// Anti-vacuity assertions: prove every modeled state and transition fired.
	coverage := []struct {
		name  string
		count int
	}{
		{"nilHubPrepareSkipped", nilHubPrepareSkipped},
		{"pausedPrepareSkipped", pausedPrepareSkipped},
		{"canceledBeforeStartSkipped", canceledBeforeStartSkipped},
		{"admittedInflight", admittedInflight},
		{"drainWhileActiveSawBusy", drainWhileActiveSawBusy},
		{"drainAfterReleaseSawDrain", drainAfterReleaseSawDrain},
		{"canceledInflightReleased", canceledInflightReleased},
		{"resumedAfterDrain", resumedAfterDrain},
		{"unnegotiatedDrainRejected", unnegotiatedDrainRejected},
		{"validComposedCount", validComposedCount},
		{"guardRejectedCount", guardRejectedCount},
		{"errorFailOpenCount", errorFailOpenCount},
	}
	for _, c := range coverage {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: modeled transition %s never executed", c.name)
		}
	}
}

type oracleLedgerEntry struct {
	count         int64
	lastWrittenAt time.Time
}

// TestWriteLedgerFIFOSeededModel verifies writeLedger against an independent
// FIFO reference oracle across bounded seeds, out-of-order timestamps, raw vs
// Core-hashed vs percent-encoded document references, and backing-array bounds.
func TestWriteLedgerFIFOSeededModel(t *testing.T) {
	var (
		evictionCount        int
		duplicateHitCount    int
		olderTimestampNoReg  int
		coreHashCollisionHit int
		encodedURLHit        int
	)

	base := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	docs := []struct {
		raw      string
		altForms []string
	}{
		{
			raw: "feishu:docx/doxcnSeed01",
			altForms: []string{
				"feishu:DOCX/doxcnSeed01",
				HashDocKey32("feishu:docx/doxcnSeed01"),
			},
		},
		{
			raw: "https://docs.example.org/documents/seedDoc01/edit",
			altForms: []string{
				"https://docs.example.org/documents/seedDoc01/edit?usp=sharing#top",
				HashDocKey32("https://docs.example.org/documents/seedDoc01/edit"),
			},
		},
		{
			raw: "https://docs.example.org/proposals/spec%3Fdraft",
			altForms: []string{
				HashDocKey32("https://docs.example.org/proposals/spec%3Fdraft"),
			},
		},
		{
			raw: "https://docs.example.org/proposals/spec%253Fdraft",
			altForms: []string{
				HashDocKey32("https://docs.example.org/proposals/spec%253Fdraft"),
			},
		},
		{
			raw: "https://docs.example.org/proposals/spec%20/",
			altForms: []string{
				"https://docs.example.org/proposals/spec",
				HashDocKey32("https://docs.example.org/proposals/spec"),
			},
		},
	}
	for i := 0; i < 20; i++ {
		raw := "https://docs.example.org/proposals/seed-" + strconv.Itoa(i)
		docs = append(docs, struct {
			raw      string
			altForms []string
		}{
			raw:      raw,
			altForms: []string{HashDocKey32(raw)},
		})
	}

	seeds := []uint64{3, 19, 77, 1024, 55555, 88888, 123456, 777777}
	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0xa5a5a5a5a5a5a5a5))
		const maxCap = 8
		l := newWriteLedger(func() time.Time { return base })
		l.maxCap = maxCap

		oracle := make(map[string]oracleLedgerEntry)
		var oracleOrder []string
		var oracleTotal int64

		for step := 0; step < 300; step++ {
			docIdx := rng.IntN(len(docs))
			doc := docs[docIdx]
			ref := doc.raw
			if len(doc.altForms) > 0 && rng.IntN(2) == 1 {
				ref = doc.altForms[rng.IntN(len(doc.altForms))]
			}
			// Mix forward and backward timestamps to exercise monotonic max semantics.
			ts := base.Add(time.Duration(rng.IntN(500)-100) * time.Minute)

			gotKey := l.Record(ref, ts)
			if !isLowerHexOfLen(gotKey, docKeyHashHexLen) {
				t.Fatalf("seed=%d step=%d non-anonymous key %q", seed, step, gotKey)
			}

			normKey := NormalizeDocKey(doc.raw)
			wantKey := hash32(normKey)
			if gotKey != wantKey {
				t.Fatalf("seed=%d step=%d Record(%q) key=%q, want %q", seed, step, ref, gotKey, wantKey)
			}
			if ref == wantKey {
				coreHashCollisionHit++
			}
			if strings.Contains(doc.raw, "%3F") || strings.Contains(doc.raw, "%253F") {
				encodedURLHit++
			}

			oracleTotal++
			if prev, exists := oracle[wantKey]; exists {
				duplicateHitCount++
				prev.count++
				if ts.After(prev.lastWrittenAt) {
					prev.lastWrittenAt = ts
				} else if ts.Before(prev.lastWrittenAt) {
					olderTimestampNoReg++
				}
				oracle[wantKey] = prev
			} else {
				if len(oracleOrder) >= maxCap {
					evict := oracleOrder[0]
					oracleOrder = oracleOrder[1:]
					delete(oracle, evict)
					evictionCount++
				}
				oracleOrder = append(oracleOrder, wantKey)
				oracle[wantKey] = oracleLedgerEntry{count: 1, lastWrittenAt: ts}
			}

			if l.Len() != len(oracle) || l.Len() > maxCap {
				t.Fatalf("seed=%d step=%d len=%d oracle=%d cap=%d", seed, step, l.Len(), len(oracle), maxCap)
			}
			if l.Total() != oracleTotal {
				t.Fatalf("seed=%d step=%d total=%d oracle=%d", seed, step, l.Total(), oracleTotal)
			}
			if cap(l.order) > maxCap*4 {
				t.Fatalf("seed=%d step=%d order cap leaked to %d (maxCap=%d)", seed, step, cap(l.order), maxCap)
			}

			// Verify full equivalence on every document in the universe via both Lookup and LookupNormalized.
			for _, d := range docs {
				nk := NormalizeDocKey(d.raw)
				hk := hash32(nk)
				want, wantOK := oracle[hk]
				gotAt, gotCnt, gotOK := l.Lookup(d.raw)
				if gotOK != wantOK || (wantOK && (gotCnt != want.count || !gotAt.Equal(want.lastWrittenAt))) {
					t.Fatalf("seed=%d step=%d Lookup(%q)=(%v,%d,%v) want (%v,%d,%v)",
						seed, step, d.raw, gotAt, gotCnt, gotOK, want.lastWrittenAt, want.count, wantOK)
				}
				gotAtN, gotCntN, gotOKN := l.LookupNormalized(nk)
				if gotOKN != wantOK || (wantOK && (gotCntN != want.count || !gotAtN.Equal(want.lastWrittenAt))) {
					t.Fatalf("seed=%d step=%d LookupNormalized(%q)=(%v,%d,%v) want (%v,%d,%v)",
						seed, step, nk, gotAtN, gotCntN, gotOKN, want.lastWrittenAt, want.count, wantOK)
				}
			}
		}
	}

	for _, c := range []struct {
		name  string
		count int
	}{
		{"evictionCount", evictionCount},
		{"duplicateHitCount", duplicateHitCount},
		{"olderTimestampNoReg", olderTimestampNoReg},
		{"coreHashCollisionHit", coreHashCollisionHit},
		{"encodedURLHit", encodedURLHit},
	} {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: ledger event %s never executed", c.name)
		}
	}
}

// TestConcurrentInitPrepareObserveDrainRace hammers completer swaps (including
// nil *ext.Hub), Prepare, Observe, and Drain concurrently across goroutines
// without fixed sleeps to confirm race-free synchronization under -race.
func TestConcurrentInitPrepareObserveDrainRace(t *testing.T) {
	h := newBriefHandler()
	h.engine.drain.Enable(true)
	stub := &stubCompleter{}

	const workers = 6
	const iters = 60
	start := make(chan struct{})
	var wg sync.WaitGroup

	// Writer swapping between nil *ext.Hub and live completer.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		for i := 0; i < iters; i++ {
			if i%2 == 0 {
				h.engine.setHub(nil)
			} else {
				h.engine.setCompleter(stub)
			}
		}
	}()

	// Drain controller cycling drain / status / resume.
	wg.Add(1)
	go func() {
		defer wg.Done()
		<-start
		drain := h.engine.drain.Handler()
		actions := []wire.DrainAction{wire.DrainActionDrain, wire.DrainActionStatus, wire.DrainActionResume}
		for i := 0; i < iters; i++ {
			if _, err := drain(t.Context(), wire.DrainParams{Action: actions[i%len(actions)]}); err != nil {
				t.Errorf("drain action %s failed: %v", actions[i%len(actions)], err)
				return
			}
		}
	}()

	// Concurrent Prepare and Observe workers.
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(workerID int) {
			defer wg.Done()
			<-start
			docURL := "https://docs.example.org/proposals/race%3Fw=" + strconv.Itoa(workerID)
			body := "# Proposal\n\n## Background\nSee " + docURL + " and ticket 1002317.\n"
			for i := 0; i < iters; i++ {
				if err := h.Observe(t.Context(), wire.OutboundObserveParams{
					Surface:   surfaceDocument,
					Kind:      kindDocWrite,
					DocRef:    docURL,
					Timestamp: time.Now().Add(-10 * 24 * time.Hour),
				}); err != nil {
					t.Errorf("observe failed: %v", err)
					return
				}
				if _, err := h.Prepare(t.Context(), wire.OutboundPrepareParams{
					Surface: surfaceDocument,
					Purpose: "review",
					Text:    body,
					Ask:     "Approve",
				}); err != nil {
					t.Errorf("prepare failed: %v", err)
					return
				}
			}
		}(w)
	}

	close(start)
	wg.Wait()

	// After all workers finish, drain must report idle cutover safety.
	st, err := h.engine.drain.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus})
	if err != nil || !st.SafeToCutover {
		t.Fatalf("post-stress drain status = %+v %v, want SafeToCutover", st, err)
	}
}

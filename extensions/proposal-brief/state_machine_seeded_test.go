package main

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type seededReplyMode uint8

const (
	seededReplyValid seededReplyMode = iota
	seededReplyGuardRejected
	seededReplyError
)

type seededCompleter struct {
	mode  seededReplyMode
	calls int
}

func (c *seededCompleter) ModelComplete(ctx context.Context, _ wire.ModelCompleteParams) (wire.ModelCompleteResult, error) {
	c.calls++
	if err := ctx.Err(); err != nil {
		return wire.ModelCompleteResult{}, err
	}
	switch c.mode {
	case seededReplyGuardRejected:
		return wire.ModelCompleteResult{Text: "## Decision Brief\n\n### Problem\nShort.", Model: "seeded-model"}, nil
	case seededReplyError:
		return wire.ModelCompleteResult{}, errors.New("seeded model failure")
	default:
		return wire.ModelCompleteResult{Text: validTestBrief(), Model: "seeded-model"}, nil
	}
}

type seededLedgerEntry struct {
	count         int64
	lastWrittenAt time.Time
}

type seededDoc struct {
	canonical   string
	url         string
	refs        []string
	extractable bool
	reserved    bool
}

// TestLedgerAndEngineSeededStateMachineInvariants drives the handler's ledger,
// drain gate, purpose validation and brief composition state machine across
// bounded deterministic seeds. Every modeled transition has an anti-vacuity
// coverage counter that must fire at least once.
func TestLedgerAndEngineSeededStateMachineInvariants(t *testing.T) {
	fixedNow := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	docs := []seededDoc{
		{
			canonical:   "feishu:docx/doxcnSeedA",
			url:         "https://open.feishu.cn/docx/doxcnSeedA",
			refs:        []string{"https://open.feishu.cn/docx/doxcnSeedA", "feishu:docx/doxcnSeedA", "feishu:DOCX/doxcnSeedA", "https://open.feishu.cn/docx/doxcnSeedA?from=share#top"},
			extractable: true,
		},
		{
			canonical:   "feishu:docx/doxcnSeedB",
			url:         "https://open.feishu.cn/open-apis/docx/v1/documents/doxcnSeedB/blocks",
			refs:        []string{"https://open.feishu.cn/open-apis/docx/v1/documents/doxcnSeedB/blocks", "feishu:docx/doxcnSeedB"},
			extractable: true,
		},
		{
			canonical:   "url:team.notion.so/Seed-Proposal-1",
			url:         "https://team.notion.so/Seed-Proposal-1",
			refs:        []string{"https://team.notion.so/Seed-Proposal-1", "https://team.notion.so/Seed-Proposal-1?pvs=4"},
			extractable: true,
		},
		{
			canonical:   "url:docs.example.org/docs/seeddoc",
			url:         "https://docs.example.org/docs/seeddoc",
			refs:        []string{"https://docs.example.org/docs/seeddoc", "url:docs.example.org/docs/seeddoc", "url:DOCS.example.org/docs/seeddoc/"},
			extractable: true,
		},
		{
			canonical: "url:open.feishu.cn/docx/comments",
			url:       "https://open.feishu.cn/docx/comments",
			refs:      []string{"https://open.feishu.cn/docx/comments", "url:OPEN.feishu.cn/docx/comments/"},
			reserved:  true,
		},
		{
			canonical: "url:open.feishu.cn/open-apis/docx/v1/documents/share",
			url:       "https://open.feishu.cn/open-apis/docx/v1/documents/share",
			refs:      []string{"https://open.feishu.cn/open-apis/docx/v1/documents/share"},
			reserved:  true,
		},
		{
			canonical:   "feishu:wiki/wikcnSeedC",
			url:         "https://open.larksuite.com/wiki/wikcnSeedC",
			refs:        []string{"https://open.larksuite.com/wiki/wikcnSeedC/", "url:open.feishu.cn/wiki/wikcnSeedC"},
			extractable: true,
		},
		{
			canonical:   "url:docs.example.org/proposals/spec%3Fdraft",
			url:         "https://docs.example.org/proposals/spec%3Fdraft",
			refs:        []string{"https://docs.example.org/proposals/spec%3Fdraft", "url:docs.example.org/proposals/spec%3Fdraft"},
			extractable: true,
		},
	}
	for i := range docs {
		docs[i].refs = append(docs[i].refs, hash32(docs[i].canonical))
	}

	const (
		ledgerCap = 5
		steps     = 140
	)
	seeds := []uint64{
		2, 5, 11, 17, 23, 29, 31, 37, 41, 43,
		47, 53, 59, 61, 67, 71, 73, 79, 83, 89,
	}
	purposes := []string{"inform", "ask", "review", "signoff", "handoff", "proposal_review"}

	var (
		configureCount            int
		drainPausedCount          int
		drainResumedCount         int
		unnegotiatedDrainCount    int
		observeCount              int
		evictionCount             int
		duplicateHitCount         int
		olderTimestampNoRegress   int
		reservedRouteRecorded     int
		canonicalVariantRecorded  int
		coreHashRefRecorded       int
		composedCount             int
		guardRejectedCount        int
		errorFailOpenCount        int
		skippedPausedCount        int
		skippedDisabledHubCount   int
		skippedOwnerPrivateCount  int
		skippedVerbatimCount      int
		handoffAcceptedCount      int
		nonDecisionPurposeCount   int
		canceledPrepareCount      int
		staleHintSeenCount        int
		staleHintAbsentCount      int
		lookupHitCount            int
		lookupMissCount           int
		reservedRouteLookupHit    int
		canonicalVariantLookupHit int
	)

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		h := newBriefHandler()
		h.now = func() time.Time { return fixedNow }
		h.writes.maxCap = ledgerCap
		completer := &seededCompleter{}

		drainEnabled := false
		paused := false
		completerSet := false

		oracle := make(map[string]seededLedgerEntry)
		var oracleOrder []string
		var oracleTotal int64

		checkDrainStatus := func(step int) {
			t.Helper()
			st, err := h.engine.drain.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionStatus})
			if !drainEnabled {
				var coded *ext.Error
				if !errors.As(err, &coded) || coded.Code != wire.ErrorCodeUnknownMethod {
					t.Fatalf("seed=%d step=%d unnegotiated status got (%+v, %v)", seed, step, st, err)
				}
				unnegotiatedDrainCount++
				return
			}
			if err != nil {
				t.Fatalf("seed=%d step=%d status error: %v", seed, step, err)
			}
			if !st.SafeToCutover || st.Drained != paused || st.Resumed {
				t.Fatalf("seed=%d step=%d status=%+v paused=%v", seed, step, st, paused)
			}
		}

		verifyLedger := func(step int) {
			t.Helper()
			if l := h.writes.Len(); l != len(oracle) || l > ledgerCap {
				t.Fatalf("seed=%d step=%d len=%d oracle=%d cap=%d", seed, step, l, len(oracle), ledgerCap)
			}
			if got := h.writes.Total(); got != oracleTotal {
				t.Fatalf("seed=%d step=%d total=%d oracle=%d", seed, step, got, oracleTotal)
			}
		}

		checkLookup := func(doc seededDoc, ref string, step int) {
			t.Helper()
			wantKey := hash32(doc.canonical)
			want, wantOK := oracle[wantKey]
			gotAt, gotCount, gotOK := h.writes.Lookup(ref)
			if gotOK != wantOK || (wantOK && (gotCount != want.count || !gotAt.Equal(want.lastWrittenAt))) {
				t.Fatalf("seed=%d step=%d Lookup(%q)=(%v,%d,%v) want (%v,%d,%v)",
					seed, step, ref, gotAt, gotCount, gotOK, want.lastWrittenAt, want.count, wantOK)
			}
			gotAtN, gotCountN, gotOKN := h.writes.LookupNormalized(doc.canonical)
			if gotOKN != wantOK || (wantOK && (gotCountN != want.count || !gotAtN.Equal(want.lastWrittenAt))) {
				t.Fatalf("seed=%d step=%d LookupNormalized(%q)=(%v,%d,%v) want (%v,%d,%v)",
					seed, step, doc.canonical, gotAtN, gotCountN, gotOKN, want.lastWrittenAt, want.count, wantOK)
			}
			if wantOK {
				lookupHitCount++
				if doc.reserved {
					reservedRouteLookupHit++
				}
				if ref != doc.url {
					canonicalVariantLookupHit++
				}
			} else {
				lookupMissCount++
			}
		}

		for step := 0; step < steps; step++ {
			switch op := rng.IntN(10); op {
			case 0:
				enable := rng.IntN(2) == 1
				live := rng.IntN(2) == 1
				h.engine.drain.Enable(enable)
				if live {
					h.engine.setCompleter(completer)
				} else {
					h.engine.setHub(nil)
				}
				drainEnabled = enable
				completerSet = live
				if !enable {
					paused = false
				}
				configureCount++

			case 1:
				dr, err := h.engine.drain.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionDrain})
				if !drainEnabled {
					var coded *ext.Error
					if !errors.As(err, &coded) || coded.Code != wire.ErrorCodeUnknownMethod {
						t.Fatalf("seed=%d step=%d unnegotiated drain got (%+v, %v)", seed, step, dr, err)
					}
					unnegotiatedDrainCount++
					break
				}
				if err != nil {
					t.Fatalf("seed=%d step=%d drain error: %v", seed, step, err)
				}
				paused = true
				if !dr.SafeToCutover || !dr.Drained || dr.Resumed {
					t.Fatalf("seed=%d step=%d drain=%+v", seed, step, dr)
				}
				drainPausedCount++

			case 2:
				wasPaused := paused
				rs, err := h.engine.drain.Handler()(t.Context(), wire.DrainParams{Action: wire.DrainActionResume})
				if !drainEnabled {
					var coded *ext.Error
					if !errors.As(err, &coded) || coded.Code != wire.ErrorCodeUnknownMethod {
						t.Fatalf("seed=%d step=%d unnegotiated resume got (%+v, %v)", seed, step, rs, err)
					}
					unnegotiatedDrainCount++
					break
				}
				if err != nil {
					t.Fatalf("seed=%d step=%d resume error: %v", seed, step, err)
				}
				paused = false
				if !rs.Resumed || rs.Drained || !rs.SafeToCutover {
					t.Fatalf("seed=%d step=%d resume=%+v", seed, step, rs)
				}
				if wasPaused {
					drainResumedCount++
				}

			case 3, 4:
				docIdx := rng.IntN(len(docs))
				doc := docs[docIdx]
				refIdx := rng.IntN(len(doc.refs))
				ref := doc.refs[refIdx]
				ts := fixedNow.Add(-time.Duration(rng.IntN(400)+1) * time.Hour)
				if err := h.Observe(t.Context(), wire.OutboundObserveParams{
					Surface: surfaceDocument, Kind: kindDocWrite, Channel: "doc",
					DocRef: ref, Timestamp: ts,
				}); err != nil {
					t.Fatalf("seed=%d step=%d Observe(%q): %v", seed, step, ref, err)
				}
				wantKey := hash32(doc.canonical)
				oracleTotal++
				if prev, exists := oracle[wantKey]; exists {
					duplicateHitCount++
					prev.count++
					if ts.After(prev.lastWrittenAt) {
						prev.lastWrittenAt = ts
					} else if ts.Before(prev.lastWrittenAt) {
						olderTimestampNoRegress++
					}
					oracle[wantKey] = prev
				} else {
					if len(oracleOrder) >= ledgerCap {
						evict := oracleOrder[0]
						oracleOrder = oracleOrder[1:]
						delete(oracle, evict)
						evictionCount++
					}
					oracleOrder = append(oracleOrder, wantKey)
					oracle[wantKey] = seededLedgerEntry{count: 1, lastWrittenAt: ts}
				}
				observeCount++
				if doc.reserved {
					reservedRouteRecorded++
				}
				if refIdx == len(doc.refs)-1 {
					coreHashRefRecorded++
				} else if ref != doc.url {
					canonicalVariantRecorded++
				}
				if gotAt, gotCount, ok := h.writes.Lookup(ref); !ok || gotCount != oracle[wantKey].count || !gotAt.Equal(oracle[wantKey].lastWrittenAt) {
					t.Fatalf("seed=%d step=%d immediate Lookup(%q)=(%v,%d,%v) want (%v,%d,true)",
						seed, step, ref, gotAt, gotCount, ok, oracle[wantKey].lastWrittenAt, oracle[wantKey].count)
				}
				verifyLedger(step)

			case 5, 6:
				purpose := purposes[rng.IntN(len(purposes))]
				ownerPrivate := rng.IntN(8) == 0
				verbatim := !ownerPrivate && rng.IntN(8) == 0
				ask := "Approve the migration"
				if verbatim {
					ask = "原样发送"
				}
				params := wire.OutboundPrepareParams{
					Surface:  surfaceDocument,
					Purpose:  purpose,
					Channel:  "doc",
					Audience: "executive",
					Text:     testProposalBody(),
					Ask:      ask,
				}
				if ownerPrivate {
					params.PrivacyScope = "owner_private"
				}
				mode := seededReplyMode(rng.IntN(3))
				completer.mode = mode
				completer.calls = 0
				res, err := h.Prepare(t.Context(), params)
				if err != nil {
					t.Fatalf("seed=%d step=%d Prepare(purpose=%q ownerPrivate=%v verbatim=%v): %v",
						seed, step, purpose, ownerPrivate, verbatim, err)
				}
				raw, err := json.Marshal(res)
				if err != nil {
					t.Fatalf("seed=%d step=%d marshal result: %v", seed, step, err)
				}
				if err := wire.ValidateJSON("OutboundPrepareResult", raw); err != nil {
					t.Fatalf("seed=%d step=%d OutboundPrepareResult schema violation: %v (raw=%s)", seed, step, err, string(raw))
				}
				if !slices.Contains(res.GuardCodes, "bare_id_in_background") {
					t.Fatalf("seed=%d step=%d deterministic precheck code missing: %v", seed, step, res.GuardCodes)
				}
				decisionPurpose := purpose == "review" || purpose == "signoff" || purpose == "proposal_review"
				shouldCompose := decisionPurpose && !ownerPrivate && !verbatim && completerSet && !paused
				switch {
				case !decisionPurpose:
					nonDecisionPurposeCount++
					if purpose == "handoff" {
						handoffAcceptedCount++
					}
					if completer.calls != 0 {
						t.Fatalf("seed=%d step=%d purpose %q called model %d times", seed, step, purpose, completer.calls)
					}
					if res.Text != "" || res.Model != "" {
						t.Fatalf("seed=%d step=%d purpose %q composed unexpectedly: %+v", seed, step, purpose, res)
					}
				case ownerPrivate:
					skippedOwnerPrivateCount++
					if completer.calls != 0 || res.Text != "" || res.Model != "" {
						t.Fatalf("seed=%d step=%d owner_private must skip model: calls=%d res=%+v", seed, step, completer.calls, res)
					}
				case verbatim:
					skippedVerbatimCount++
					if completer.calls != 0 || res.Text != "" || res.Model != "" {
						t.Fatalf("seed=%d step=%d verbatim must skip model: calls=%d res=%+v", seed, step, completer.calls, res)
					}
				case !completerSet:
					skippedDisabledHubCount++
					if completer.calls != 0 || res.Text != "" || res.Model != "" {
						t.Fatalf("seed=%d step=%d nil hub must skip model: calls=%d res=%+v", seed, step, completer.calls, res)
					}
				case paused:
					skippedPausedCount++
					if completer.calls != 0 || res.Text != "" || res.Model != "" {
						t.Fatalf("seed=%d step=%d paused must skip model: calls=%d res=%+v", seed, step, completer.calls, res)
					}
				default:
					if !shouldCompose || completer.calls != 1 {
						t.Fatalf("seed=%d step=%d expected exactly one model call, got %d", seed, step, completer.calls)
					}
					switch mode {
					case seededReplyValid:
						if !strings.HasPrefix(res.Text, docBriefMarker) || res.Model != "seeded-model" {
							t.Fatalf("seed=%d step=%d valid reply not composed: %+v", seed, step, res)
						}
						composedCount++
					case seededReplyGuardRejected:
						if res.Text != "" || !slices.Contains(res.GuardCodes, "brief_too_short") {
							t.Fatalf("seed=%d step=%d guard-rejected reply mismatch: %+v", seed, step, res)
						}
						guardRejectedCount++
					case seededReplyError:
						if res.Text != "" || res.Model != "" {
							t.Fatalf("seed=%d step=%d model error must fail open: %+v", seed, step, res)
						}
						errorFailOpenCount++
					}
				}

			case 7:
				cctx, cancel := context.WithCancel(t.Context())
				cancel()
				completer.calls = 0
				res, err := h.Prepare(cctx, wire.OutboundPrepareParams{
					Surface: surfaceDocument, Purpose: "review", Text: testProposalBody(), Ask: "Review",
				})
				if err != nil {
					t.Fatalf("seed=%d step=%d canceled Prepare error: %v", seed, step, err)
				}
				if completer.calls != 0 || res.Text != "" || res.Model != "" {
					t.Fatalf("seed=%d step=%d canceled Prepare must skip model: calls=%d res=%+v", seed, step, completer.calls, res)
				}
				if !slices.Contains(res.GuardCodes, "bare_id_in_background") {
					t.Fatalf("seed=%d step=%d canceled Prepare lost deterministic codes: %v", seed, step, res.GuardCodes)
				}
				canceledPrepareCount++

			case 8:
				doc := docs[rng.IntN(len(docs))]
				body := "New proposal referencing " + doc.url + " for context.\n\n## Background\nRollout planning notes."
				res, err := h.Prepare(t.Context(), wire.OutboundPrepareParams{
					Surface: surfaceDocument, Purpose: "inform", Text: body, Ask: "Review",
				})
				if err != nil {
					t.Fatalf("seed=%d step=%d stale Prepare error: %v", seed, step, err)
				}
				entry, recorded := oracle[hash32(doc.canonical)]
				wantStale := doc.extractable && recorded && fixedNow.Sub(entry.lastWrittenAt) > docPrecheckStaleThreshold
				foundStale := false
				for _, a := range res.Annotations {
					if a.Code == "brief.referenced_doc_stale" {
						foundStale = true
					}
					if a.Code == "stale_agent_doc_gt_7d" {
						t.Fatalf("seed=%d step=%d referenced link must not mark current draft stale: %+v", seed, step, a)
					}
				}
				if foundStale != wantStale {
					t.Fatalf("seed=%d step=%d doc=%s stale hint=%v want %v (recorded=%v)", seed, step, doc.canonical, foundStale, wantStale, recorded)
				}
				if foundStale {
					staleHintSeenCount++
				} else {
					staleHintAbsentCount++
				}

			case 9:
				doc := docs[rng.IntN(len(docs))]
				ref := doc.refs[rng.IntN(len(doc.refs))]
				checkLookup(doc, ref, step)
				verifyLedger(step)
			}
			checkDrainStatus(step)
		}
	}

	for _, c := range []struct {
		name  string
		count int
	}{
		{"configureCount", configureCount},
		{"drainPausedCount", drainPausedCount},
		{"drainResumedCount", drainResumedCount},
		{"unnegotiatedDrainCount", unnegotiatedDrainCount},
		{"observeCount", observeCount},
		{"evictionCount", evictionCount},
		{"duplicateHitCount", duplicateHitCount},
		{"olderTimestampNoRegress", olderTimestampNoRegress},
		{"reservedRouteRecorded", reservedRouteRecorded},
		{"canonicalVariantRecorded", canonicalVariantRecorded},
		{"coreHashRefRecorded", coreHashRefRecorded},
		{"composedCount", composedCount},
		{"guardRejectedCount", guardRejectedCount},
		{"errorFailOpenCount", errorFailOpenCount},
		{"skippedPausedCount", skippedPausedCount},
		{"skippedDisabledHubCount", skippedDisabledHubCount},
		{"skippedOwnerPrivateCount", skippedOwnerPrivateCount},
		{"skippedVerbatimCount", skippedVerbatimCount},
		{"handoffAcceptedCount", handoffAcceptedCount},
		{"nonDecisionPurposeCount", nonDecisionPurposeCount},
		{"canceledPrepareCount", canceledPrepareCount},
		{"staleHintSeenCount", staleHintSeenCount},
		{"staleHintAbsentCount", staleHintAbsentCount},
		{"lookupHitCount", lookupHitCount},
		{"lookupMissCount", lookupMissCount},
		{"reservedRouteLookupHit", reservedRouteLookupHit},
		{"canonicalVariantLookupHit", canonicalVariantLookupHit},
	} {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: modeled transition %s never executed", c.name)
		}
	}
}

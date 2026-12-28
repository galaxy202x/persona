package mcp

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/household/internal/safefile"
)

func containsReceiptID(entries []toolReceipt, id string) bool {
	return slices.ContainsFunc(entries, func(r toolReceipt) bool { return r.RequestID == id })
}

func sameReceiptEntries(a, b []toolReceipt) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		x, y := a[i], b[i]
		if x.RequestID != y.RequestID || x.Contribution != y.Contribution ||
			x.ArgsHash != y.ArgsHash || x.ArgsHashV2 != y.ArgsHashV2 || x.HashVersion != y.HashVersion ||
			x.ResultText != y.ResultText || x.Pending != y.Pending || !x.At.Equal(y.At) {
			return false
		}
	}
	return true
}

func alternateReceiptArgs(raw string) string {
	switch raw {
	case `{"amount":1.0}`:
		return `{"amount":1}`
	case `{"amount":1}`:
		return `{"amount":1.0}`
	case `{"amount":9007199254740992}`:
		return `{"amount":9007199254740993}`
	case `{"amount":9007199254740993}`:
		return `{"amount":9007199254740992}`
	case `{"amount":2.5}`:
		return `{"amount":2.50}`
	case `{"amount":2.50}`:
		return `{"amount":2.5}`
	}
	return ""
}

func TestReceiptEvictionBoundedStateMachineProperty(t *testing.T) {
	const seeds = 20
	const steps = 90
	argPool := []string{
		`{"amount":1.0}`,
		`{"amount":1}`,
		`{"amount":9007199254740992}`,
		`{"amount":9007199254740993}`,
		`{"amount":2.5}`,
		`{"amount":2.50}`,
	}
	fixedAt := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	var beginOK, recordOK, recordTooLarge, abortOK, replayOK, reopenOK, pendingKept, trimEvicted, trimTooLarge int
	for seed := range seeds {
		t.Run(fmt.Sprintf("seed-%02d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(uint64(seed+1), uint64(seed*7919+17)))

			// Direct bounded-state-machine checks for trimReceipts.
			for round := range 30 {
				n := rng.IntN(9)
				entries := make([]toolReceipt, 0, n)
				pending := map[string]bool{}
				keep := ""
				for i := range n {
					id := fmt.Sprintf("trim-%d-%d", round, i)
					isPending := rng.IntN(3) == 0
					entries = append(entries, toolReceipt{
						RequestID: id, Contribution: "household_save", ArgsHash: "h",
						ResultText: strings.Repeat("x", rng.IntN(80)), Pending: isPending,
					})
					if isPending {
						pending[id] = true
					} else if rng.IntN(4) == 0 {
						keep = id
					}
				}
				maxCount := 0
				if rng.IntN(2) == 0 {
					maxCount = 1 + rng.IntN(6)
				}
				maxBytes := int64(0)
				if rng.IntN(2) == 0 {
					maxBytes = int64(160 + rng.IntN(400))
				}
				got, err := trimReceipts(entries, maxCount, maxBytes, keep)
				if err != nil {
					if !errors.Is(err, safefile.ErrTooLarge) {
						t.Fatalf("seed=%d round=%d: trim err = %v", seed, round, err)
					}
					trimTooLarge++
					var nonEvictable []toolReceipt
					for _, e := range entries {
						if e.Pending || (keep != "" && e.RequestID == keep) {
							nonEvictable = append(nonEvictable, e)
						}
					}
					raw, merr := encodeReceipts(nonEvictable)
					if merr != nil || maxBytes <= 0 || int64(len(raw)) <= maxBytes {
						t.Fatalf("seed=%d round=%d: ErrTooLarge though non-evictable entries fit (%d <= %d)", seed, round, len(raw), maxBytes)
					}
					continue
				}
				if len(got) < len(entries) {
					trimEvicted++
				}
				for id := range pending {
					if !containsReceiptID(got, id) {
						t.Fatalf("seed=%d round=%d: pending %s evicted: %+v", seed, round, id, got)
					}
				}
				if keep != "" && !containsReceiptID(got, keep) {
					t.Fatalf("seed=%d round=%d: keep %s evicted: %+v", seed, round, keep, got)
				}
				if maxBytes > 0 {
					raw, merr := encodeReceipts(got)
					if merr != nil || int64(len(raw)) > maxBytes {
						t.Fatalf("seed=%d round=%d: bytes %d over %d", seed, round, len(raw), maxBytes)
					}
				}
				if maxCount > 0 && len(got) > maxCount && firstEvictable(got, keep) >= 0 {
					t.Fatalf("seed=%d round=%d: count %d over %d with evictable entries", seed, round, len(got), maxCount)
				}
			}

			// Store state machine with begin, record, abort, replay, and reopen.
			dir := t.TempDir()
			limit := int64(900 + rng.IntN(500))
			countLimit := 4 + rng.IntN(5)
			rs := openReceiptStore(dir)
			rs.maxBytes = limit
			rs.maxCount = countLimit
			pending := map[string]bool{}
			argsOf := map[string]string{}
			seq := 0
			nextID := func(prefix string) string {
				seq++
				return fmt.Sprintf("%s-%d-%d", prefix, seed, seq)
			}
			sortedPending := func() []string {
				out := make([]string, 0, len(pending))
				for id := range pending {
					out = append(out, id)
				}
				sort.Strings(out)
				return out
			}
			checkInvariants := func(stage string) {
				t.Helper()
				for id := range pending {
					rec, found, err := rs.lookup(id)
					if err != nil || !found || !rec.Pending {
						t.Fatalf("seed=%d %s: pending %s = %+v found=%v err=%v", seed, stage, id, rec, found, err)
					}
				}
				for _, e := range rs.entries {
					if e.Pending && !pending[e.RequestID] {
						t.Fatalf("seed=%d %s: unexpected pending %+v", seed, stage, e)
					}
				}
				raw, err := encodeReceipts(rs.entries)
				if err != nil || int64(len(raw)) > limit {
					t.Fatalf("seed=%d %s: memory bytes %d over %d (err=%v)", seed, stage, len(raw), limit, err)
				}
				if len(rs.entries) > countLimit {
					t.Fatalf("seed=%d %s: count %d over %d", seed, stage, len(rs.entries), countLimit)
				}
				fileRaw, err := os.ReadFile(filepath.Join(dir, receiptFileName))
				if err == nil {
					if int64(len(fileRaw)) > limit {
						t.Fatalf("seed=%d %s: file bytes %d over %d", seed, stage, len(fileRaw), limit)
					}
				} else if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("seed=%d %s: read receipt file: %v", seed, stage, err)
				}
			}

			for step := range steps {
				op := rng.IntN(100)
				switch {
				case op < 30:
					if len(pending) < countLimit {
						id := nextID("p")
						rawArgs := argPool[rng.IntN(len(argPool))]
						stored, exact, err := receiptStoredHashes([]byte(rawArgs))
						if err != nil {
							t.Fatal(err)
						}
						entry := toolReceipt{
							RequestID: id, Contribution: "household_save", ArgsHash: stored, ArgsHashV2: exact,
							At: fixedAt,
						}
						before := slices.Clone(rs.entries)
						if err := rs.begin(entry); err != nil {
							if !errors.Is(err, safefile.ErrTooLarge) {
								t.Fatalf("seed=%d step=%d begin: %v", seed, step, err)
							}
							if !slices.Equal(before, rs.entries) {
								t.Fatalf("seed=%d step=%d failed begin mutated memory", seed, step)
							}
						} else {
							beginOK++
							pending[id] = true
							argsOf[id] = rawArgs
						}
					}
				case op < 70:
					id := ""
					isNew := false
					if len(pending) > 0 && (len(pending) >= countLimit || rng.IntN(2) == 0) {
						ids := sortedPending()
						id = ids[rng.IntN(len(ids))]
					} else if len(pending) < countLimit {
						id = nextID("c")
						isNew = true
					} else {
						id = nextID("c")
						isNew = true
					}
					rawArgs := argPool[rng.IntN(len(argPool))]
					if !isNew {
						rawArgs = argsOf[id]
					}
					resultText := strings.Repeat("r", rng.IntN(160))
					if rng.IntN(12) == 0 {
						resultText = strings.Repeat("z", int(limit)+64)
					}
					stored, exact, err := receiptStoredHashes([]byte(rawArgs))
					if err != nil {
						t.Fatal(err)
					}
					entry := toolReceipt{
						RequestID: id, Contribution: "household_save", ArgsHash: stored, ArgsHashV2: exact,
						ResultText: resultText, At: fixedAt,
					}
					before := slices.Clone(rs.entries)
					if err := rs.record(entry); err != nil {
						if !errors.Is(err, safefile.ErrTooLarge) {
							t.Fatalf("seed=%d step=%d record: %v", seed, step, err)
						}
						recordTooLarge++
						if !slices.Equal(before, rs.entries) {
							t.Fatalf("seed=%d step=%d failed record mutated memory", seed, step)
						}
					} else {
						recordOK++
						delete(pending, id)
						argsOf[id] = rawArgs
						if len(pending) > 0 {
							pendingKept++
						}
						if !containsReceiptID(rs.entries, id) {
							t.Fatalf("seed=%d step=%d committed %s evicted", seed, step, id)
						}
					}
				case op < 80:
					if len(pending) > 0 {
						ids := sortedPending()
						id := ids[rng.IntN(len(ids))]
						if err := rs.abort(id); err != nil {
							t.Fatalf("seed=%d step=%d abort: %v", seed, step, err)
						}
						abortOK++
						delete(pending, id)
						delete(argsOf, id)
					}
				case op < 90:
					if len(rs.entries) > 0 {
						e := rs.entries[rng.IntN(len(rs.entries))]
						rawArgs := argsOf[e.RequestID]
						exact, err := canonicalArgsHash([]byte(rawArgs))
						if err != nil {
							t.Fatalf("seed=%d step=%d exact hash: %v", seed, step, err)
						}
						if !receiptArgsMatch(e, []byte(rawArgs), exact) {
							t.Fatalf("seed=%d step=%d receipt %+v rejected own args %s", seed, step, e, rawArgs)
						}
						replayOK++
						if e.ArgsHashV2 != "" {
							if alt := alternateReceiptArgs(rawArgs); alt != "" {
								altExact, err := canonicalArgsHash([]byte(alt))
								if err != nil {
									t.Fatalf("seed=%d step=%d alt hash: %v", seed, step, err)
								}
								if receiptArgsMatch(e, []byte(alt), altExact) {
									t.Fatalf("seed=%d step=%d strict v2 receipt matched %s", seed, step, alt)
								}
							}
						}
					}
				default:
					reloaded := openReceiptStore(dir)
					if reloaded.loadErr != nil {
						t.Fatalf("seed=%d step=%d reopen: %v", seed, step, reloaded.loadErr)
					}
					if !sameReceiptEntries(reloaded.entries, rs.entries) {
						t.Fatalf("seed=%d step=%d reopen mismatch", seed, step)
					}
					reloaded.maxBytes = limit
					reloaded.maxCount = countLimit
					rs = reloaded
					reopenOK++
				}
				checkInvariants(fmt.Sprintf("step %d", step))
			}

			final := openReceiptStore(dir)
			if final.loadErr != nil || !sameReceiptEntries(final.entries, rs.entries) {
				t.Fatalf("seed=%d final reopen: loadErr=%v", seed, final.loadErr)
			}
		})
	}
	if seeds < 16 {
		t.Fatal("property test needs at least 16 seeds")
	}
	for name, count := range map[string]int{
		"begin ok": beginOK, "record ok": recordOK, "record too large": recordTooLarge,
		"abort": abortOK, "replay": replayOK, "reopen": reopenOK,
		"pending kept": pendingKept, "trim eviction": trimEvicted, "trim too large": trimTooLarge,
	} {
		if count == 0 {
			t.Fatalf("property test did not exercise %s", name)
		}
	}
}

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/entry"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/memsrc"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// synthCJKWord builds a deterministic CJK string starting at code point base
// with length runes, staying inside the CJK Unified Ideographs block.
func synthCJKWord(base rune, runes int) string {
	var b strings.Builder
	b.Grow(runes * 3)
	for i := 0; i < runes; i++ {
		b.WriteRune(base + rune(i))
	}
	return b.String()
}

// buildCJK60kEntries constructs a synthetic 60,000-entry corpus populated with
// realistic CJK and mixed CJK+ASCII notes, plus 12 rare target entries matched
// by all three synthetic query profiles (CJK short, CJK long, mixed).
func buildCJK60kEntries() (map[string]*entry.Entry, string, string, string) {
	const totalEntries = 60000
	entries := make(map[string]*entry.Entry, totalEntries+160)
	domains := []string{"work", "work", "work", "life"}
	facets := []entry.Facet{entry.World, entry.Judgement, entry.Interaction, entry.People, entry.Persona}
	statuses := []entry.Status{entry.Stable, entry.Candidate, entry.Dormant}

	// Build a background vocabulary of 120 distinct 4-char CJK words in 0x4e00..0x5300.
	vocab := make([]string, 120)
	for i := range vocab {
		vocab[i] = synthCJKWord(rune(0x4e00+i*11), 4)
	}
	// Build rare target CJK phrases in a disjoint range 0x7000..0x7200.
	targetA := synthCJKWord(0x7000, 6) // yields 5 bigrams
	targetB := synthCJKWord(0x7020, 4) // yields 3 bigrams
	fillerRun1 := synthCJKWord(0x4e00, 26)
	fillerRun2 := synthCJKWord(0x4f00, 22)

	for i := 0; i < totalEntries; i++ {
		id := fmt.Sprintf("cjk-%05d", i)
		w0 := vocab[i%len(vocab)]
		w1 := vocab[(i*7+3)%len(vocab)]
		w2 := vocab[(i*13+5)%len(vocab)]
		w3 := vocab[(i*19+11)%len(vocab)]
		text := w0 + " " + w1 + " " + w2 + " " + w3 + " routine service checklist status note " + fmt.Sprintf("%d", i)
		if i%2 == 0 {
			text += " " + vocab[(i*3+1)%len(vocab)] + " " + vocab[(i*5+2)%len(vocab)]
		}
		if i%5 == 0 {
			text += " verify deployment config " + vocab[(i*11+7)%len(vocab)]
		}
		if i < 12 {
			text = targetA + " " + targetB + " tailnet gateway declarative broker readback " + fmt.Sprintf("%d", i)
		}
		entries[id] = &entry.Entry{
			ID: id, Facet: facets[i%len(facets)], Status: statuses[i%len(statuses)],
			Domain: domains[i%len(domains)], Text: text,
			ActiveDays: []string{"2026-12-10", "2026-12-12"}, Sessions: 2, Count: 2,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}

	// Short CJK query: 6-char run -> 5 CJK bigrams.
	queryShort := targetA
	// Long CJK query: ~50 CJK bigrams combining rare target + longer background CJK runs.
	queryLong := targetA + " " + targetB + " " + fillerRun1 + " " + fillerRun2
	// Mixed CJK + ASCII query: CJK bigrams + ASCII words.
	queryMixed := targetA + " " + targetB + " tailnet gateway declarative broker readback config"

	return entries, queryShort, queryLong, queryMixed
}

func BenchmarkFullEntryRecall60k_CJK(b *testing.B) {
	entries, qShort, qLong, qMixed := buildCJK60kEntries()
	for i := 0; i < 60; i++ {
		id := fmt.Sprintf("wf-hot-%03d", i)
		entries[id] = &entry.Entry{
			ID: id, Facet: entry.Workflow, Status: entry.Stable, Domain: entry.Work,
			TaskType: "incident_debug", TaskHint: fmt.Sprintf("service_%03d triage", i),
			WorkflowKind: "action_flow",
			Steps:        []string{fmt.Sprintf("check service_%03d metrics", i), "isolate root cause"},
			ActiveDays:   []string{"2026-12-10", "2026-12-20"}, Sessions: 3, Count: 3, Pinned: true,
			Last: "2026-12-24", Updated: "2026-12-24T09:00:00Z",
			Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-10"}},
		}
	}

	dir := b.TempDir()
	st, err := store.Open(dir)
	if err != nil {
		b.Fatal(err)
	}
	st.Replace(&store.State{Entries: entries})
	c := &curate.Curator{
		St: st, Cfg: curate.Defaults(), Loc: time.UTC, Live: &curate.Live{},
		Now: func() time.Time { return time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC) },
	}
	c.Publish()

	a := newApp()
	b.Cleanup(a.Close)
	a.dataDir = dir
	a.c = c
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)

	cases := []struct {
		name  string
		query string
	}{
		{name: "CJKShort_5terms", query: qShort},
		{name: "CJKLong_50terms", query: qLong},
		{name: "MixedCJKASCII", query: qMixed},
		{name: "English_10terms", query: "routine service checklist tailnet gateway declarative broker readback deployment config"},
	}

	ctx := context.Background()
	for _, tc := range cases {
		rawReq, _ := json.Marshal(memsrc.RecallRequest{
			Contribution:        memorySourceID,
			Trigger:             memsrc.RecallTriggerTurnOpen,
			Domain:              memsrc.WireDomainWork,
			IsOwnerPrivateSpace: true,
			TaskType:            "solution_design",
			Query:               tc.query,
		})
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			b.ResetTimer()
			for n := 0; n < b.N; n++ {
				res, err := a.memoryRecall(ctx, rawReq)
				if err != nil {
					b.Fatal(err)
				}
				resp := res.(*memsrc.RecallResponse)
				if len(resp.Items) == 0 {
					b.Fatalf("expected non-empty recall items for %s", tc.name)
				}
			}
		})
	}

	// End-to-end first query immediately after CoW Publish (before background
	// inverted-index rebuild swaps in). Must not synchronously rebuild the index.
	b.Run("FirstQueryAfterPublish_CJKLong", func(b *testing.B) {
		rawReq, _ := json.Marshal(memsrc.RecallRequest{
			Contribution:        memorySourceID,
			Trigger:             memsrc.RecallTriggerTurnOpen,
			Domain:              memsrc.WireDomainWork,
			IsOwnerPrivateSpace: true,
			TaskType:            "solution_design",
			Query:               qLong,
		})
		b.ReportAllocs()
		b.ResetTimer()
		for n := 0; n < b.N; n++ {
			b.StopTimer()
			st.Lock()
			st.S.Entries["pub-delta-live"] = &entry.Entry{
				ID: "pub-delta-live", Facet: entry.World, Status: entry.Stable, Domain: entry.Work,
				Text:       fmt.Sprintf("newly published synthetic note %d", n),
				ActiveDays: []string{"2026-12-26"}, Sessions: 1, Count: 1,
				Last: "2026-12-26", Updated: "2026-12-26T10:00:00Z",
				Evidence: []entry.Evidence{{Role: "user", Who: entry.WhoSelf, Day: "2026-12-26"}},
			}
			c.Publish()
			st.Unlock()
			a.invalidateLocalMemoryCaches()
			b.StartTimer()

			res, err := a.memoryRecall(ctx, rawReq)
			if err != nil {
				b.Fatal(err)
			}
			resp := res.(*memsrc.RecallResponse)
			if len(resp.Items) == 0 {
				b.Fatalf("expected non-empty recall items after publish")
			}
		}
	})

	// Re-sync the index to the latest published snapshot before measuring pure
	// LiveDelta withdrawal latency.
	a.rebuildRecallIndexAfterPublish(c.Live.Snapshot().State)

	// End-to-end first query immediately after withdrawal via LiveDelta while
	// holding the old inverted index; withdrawn entry must not be returned.
	b.Run("FirstQueryAfterWithdraw_CJKLong", func(b *testing.B) {
		rawReq, _ := json.Marshal(memsrc.RecallRequest{
			Contribution:        memorySourceID,
			Trigger:             memsrc.RecallTriggerTurnOpen,
			Domain:              memsrc.WireDomainWork,
			IsOwnerPrivateSpace: true,
			TaskType:            "solution_design",
			Query:               qLong,
		})
		b.ReportAllocs()
		b.ResetTimer()
		for n := 0; n < b.N; n++ {
			b.StopTimer()
			targetID := fmt.Sprintf("cjk-%05d", n%6)
			ev, err := c.MarkWrongLiveDelta([]string{targetID}, "user", fmt.Sprintf("bench_withdraw_%d", n))
			if err != nil {
				b.Fatal(err)
			}
			a.invalidateLocalMemoryCaches()
			b.StartTimer()

			res, err := a.memoryRecall(ctx, rawReq)
			if err != nil {
				b.Fatal(err)
			}
			resp := res.(*memsrc.RecallResponse)
			for _, it := range resp.Items {
				if it.ID == targetID {
					b.Fatalf("withdrawn entry %s leaked on first query", targetID)
				}
			}
			if len(resp.Items) == 0 {
				b.Fatalf("expected remaining matching items after withdraw")
			}

			b.StopTimer()
			if _, err := st.LiveDelta().TruncateThrough(ev.Seq); err != nil {
				b.Fatal(err)
			}
		}
	})
}

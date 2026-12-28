package historyconsentadapt_test

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/domainkit/instant"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
	"github.com/nwverse/persona/server/internal/kb/historyconsent"
	"github.com/nwverse/persona/server/internal/kb/historyconsent/historyconsentadapt"
	"pgregory.net/rapid"
)

func drawAdapterRead(rt *rapid.T, label string) historyconsent.Read {
	return historyconsentadapt.ReadOf(
		rapid.Bool().Draw(rt, label+"_read"),
		rapid.Bool().Draw(rt, label+"_whole"),
		rapid.Bool().Draw(rt, label+"_personal"),
		rapid.Bool().Draw(rt, label+"_mine"),
		rapid.Bool().Draw(rt, label+"_mentions"),
		rapid.IntRange(0, 80).Draw(rt, label+"_ctx"),
		rapid.IntRange(0, 80).Draw(rt, label+"_mctx"),
		rapid.IntRange(0, 1000).Draw(rt, label+"_days"),
		rapid.Bool().Draw(rt, label+"_bots"),
	)
}

func TestPlanAdapterPersistenceStateMachineRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		data := t.TempDir()
		const source = "state-src"
		baseTime := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)

		// Independent model state.
		var modelOrder []string
		modelChats := map[string]connectorwire.HistoryChat{}
		modelApproved := false
		modelApprovals := map[string]historyconsent.Read{}
		var modelHasUnlisted bool
		var modelUnlisted historyconsent.Read
		var modelGenAt time.Time
		var modelStop *assistantwire.KBHistoryStop

		rec := historyconsentadapt.StorePlan(historyconsent.NewPlan(historyconsentadapt.SourceID(source)))
		stepCount := rapid.IntRange(4, 10).Draw(rt, "steps")
		chatPool := []string{"c0", "c1", "c2", "c3", "c4", "c5"}

		assertRecordMatchesModel := func(step int, cur historyconsentadapt.Record) {
			if cur.Source != source {
				rt.Fatalf("step %d: source = %q, want %q", step, cur.Source, source)
			}
			if !cur.GeneratedAt.Equal(modelGenAt) {
				rt.Fatalf("step %d: generated_at = %v, want %v", step, cur.GeneratedAt, modelGenAt)
			}
			if (cur.ApprovedAt != nil) != modelApproved {
				rt.Fatalf("step %d: approved = %v, want %v", step, cur.ApprovedAt != nil, modelApproved)
			}
			if len(cur.Chats) != len(modelOrder) {
				rt.Fatalf("step %d: chat count = %d, want %d", step, len(cur.Chats), len(modelOrder))
			}
			for i, wantID := range modelOrder {
				got := cur.Chats[i]
				want := modelChats[wantID]
				if got.ID != wantID || got.Name != want.Name || got.Kind != want.Kind ||
					got.Muted != want.Muted || got.Bot != want.Bot ||
					got.Estimate != max(want.Estimate, 0) || got.FiledAs != want.Source {
					rt.Fatalf("step %d: chat[%d] mismatch: got %+v, want %+v", step, i, got, want)
				}
			}

			// Verify JSON round-trip + RestorePlan + WideningView agreement with model.
			raw, err := json.Marshal(cur)
			if err != nil {
				rt.Fatalf("step %d: json.Marshal: %v", step, err)
			}
			var decoded historyconsentadapt.Record
			if err := json.Unmarshal(raw, &decoded); err != nil {
				rt.Fatalf("step %d: json.Unmarshal: %v", step, err)
			}
			plan, err := historyconsentadapt.RestorePlan(decoded)
			if err != nil {
				rt.Fatalf("step %d: RestorePlan: %v", step, err)
			}
			if plan.IsApproved() != modelApproved {
				rt.Fatalf("step %d: restored IsApproved = %v, want %v", step, plan.IsApproved(), modelApproved)
			}

			// Probe widening with a freshly drawn CurrentReads.
			probeItems := make([]historyconsent.ChatRead, 0, len(modelOrder))
			probeMap := make(map[string]historyconsent.Read, len(modelOrder))
			for _, id := range modelOrder {
				r := drawAdapterRead(rt, fmt.Sprintf("probe_%d_%s", step, id))
				probeItems = append(probeItems, historyconsent.NewChatRead(historyconsentadapt.ChatID(id), r))
				probeMap[id] = r
			}
			probeUnlisted := drawAdapterRead(rt, fmt.Sprintf("probe_u_%d", step))
			gotW := historyconsentadapt.WideningView(plan, historyconsent.NewCurrentReads(probeItems, probeUnlisted))

			wantCount := 0
			wantUnlisted := false
			if modelApproved {
				for _, id := range modelOrder {
					need := probeMap[id]
					if !need.IsRead() {
						continue
					}
					was, ok := modelApprovals[id]
					if !ok || need.Wider(was) {
						wantCount++
					}
				}
				if probeUnlisted.IsRead() {
					if !modelHasUnlisted || probeUnlisted.Wider(modelUnlisted) {
						wantUnlisted = true
					}
				}
			}
			wantChanged := wantCount > 0 || wantUnlisted
			if gotW.Count != wantCount || gotW.Unlisted != wantUnlisted || gotW.Changed != wantChanged {
				rt.Fatalf("step %d: WideningView = %+v, want {Changed:%v Count:%d Unlisted:%v}",
					step, gotW, wantChanged, wantCount, wantUnlisted)
			}
		}

		for step := 0; step < stepCount; step++ {
			ts := baseTime.Add(time.Duration(step+1) * time.Minute)
			op := rapid.SampledFrom([]string{"regenerate", "approve", "discovery", "revoke", "stop_write", "stop_remove"}).Draw(rt, fmt.Sprintf("op_%d", step))

			switch op {
			case "regenerate":
				batchLen := rapid.IntRange(0, 4).Draw(rt, fmt.Sprintf("batch_%d", step))
				batch := make([]connectorwire.HistoryChat, 0, batchLen)
				for j := 0; j < batchLen; j++ {
					id := ""
					if rapid.Bool().Draw(rt, fmt.Sprintf("nonempty_%d_%d", step, j)) {
						id = rapid.SampledFrom(chatPool).Draw(rt, fmt.Sprintf("cid_%d_%d", step, j))
					}
					hc := connectorwire.HistoryChat{
						ID:       id,
						Name:     fmt.Sprintf("n-%d-%d", step, j),
						Kind:     rapid.SampledFrom([]string{"dm", "group", "unlisted", "bot"}).Draw(rt, fmt.Sprintf("kind_%d_%d", step, j)),
						Muted:    rapid.Bool().Draw(rt, fmt.Sprintf("muted_%d_%d", step, j)),
						Bot:      rapid.Bool().Draw(rt, fmt.Sprintf("bot_%d_%d", step, j)),
						Estimate: rapid.IntRange(-5, 100).Draw(rt, fmt.Sprintf("est_%d_%d", step, j)),
						Source:   rapid.SampledFrom([]string{"", "alt"}).Draw(rt, fmt.Sprintf("filed_%d_%d", step, j)),
					}
					batch = append(batch, hc)
					if id != "" {
						if _, exists := modelChats[id]; !exists {
							modelOrder = append(modelOrder, id)
						}
						modelChats[id] = hc
					}
				}
				next, err := historyconsentadapt.Apply(rec, historyconsentadapt.RegenerateCommand(batch, instant.At(ts)))
				if err != nil {
					rt.Fatalf("step %d Apply(Regenerate): %v", step, err)
				}
				rec = next
				modelGenAt = ts

			case "approve":
				items := make([]historyconsent.ChatRead, 0, len(modelOrder))
				nextApprovals := map[string]historyconsent.Read{}
				for _, id := range modelOrder {
					r := drawAdapterRead(rt, fmt.Sprintf("app_%d_%s", step, id))
					items = append(items, historyconsent.NewChatRead(historyconsentadapt.ChatID(id), r))
					if r.IsRead() {
						nextApprovals[id] = r
					}
				}
				u := drawAdapterRead(rt, fmt.Sprintf("app_u_%d", step))
				next, err := historyconsentadapt.Apply(rec, historyconsentadapt.ApproveCommand(historyconsent.NewCurrentReads(items, u), instant.At(ts)))
				if err != nil {
					rt.Fatalf("step %d Apply(Approve): %v", step, err)
				}
				rec = next
				modelApproved = true
				modelApprovals = nextApprovals
				modelHasUnlisted = true
				modelUnlisted = u

			case "discovery":
				// Only pass newly-appended chats that do not already hold an approval so the
				// suffix invariant matches production HistoryPlan.Review.
				prior := len(modelOrder)
				for prior > 0 {
					id := modelOrder[prior-1]
					if _, already := modelApprovals[id]; already {
						break
					}
					prior--
				}
				items := make([]historyconsent.ChatRead, 0, len(modelOrder)-prior)
				defaultsMap := make(map[string]historyconsent.Read, len(modelOrder)-prior)
				for _, id := range modelOrder[prior:] {
					r := drawAdapterRead(rt, fmt.Sprintf("disc_%d_%s", step, id))
					items = append(items, historyconsent.NewChatRead(historyconsentadapt.ChatID(id), r))
					defaultsMap[id] = r
				}
				var zeroRead historyconsent.Read
				next, err := historyconsentadapt.Apply(rec, historyconsentadapt.DiscoveryCommand(prior, historyconsent.NewCurrentReads(items, zeroRead)))
				if err != nil {
					rt.Fatalf("step %d Apply(Discovery): %v", step, err)
				}
				rec = next
				if modelApproved && modelHasUnlisted && modelUnlisted.IsRead() && modelUnlisted.IsPersonal() && !modelUnlisted.IsWhole() {
					for _, id := range modelOrder[prior:] {
						need := defaultsMap[id]
						if need.IsRead() && need.IsPersonal() && !need.IsWhole() && modelUnlisted.Covers(need) {
							modelApprovals[id] = need
						}
					}
				}

			case "revoke":
				next, err := historyconsentadapt.Apply(rec, historyconsent.CommandRevoke())
				if err != nil {
					rt.Fatalf("step %d Apply(Revoke): %v", step, err)
				}
				rec = next
				modelApproved = false
				modelApprovals = map[string]historyconsent.Read{}
				modelHasUnlisted = false
				var zeroRead historyconsent.Read
				modelUnlisted = zeroRead

			case "stop_write":
				st := assistantwire.KBHistoryStop{
					At:     ts,
					Code:   rapid.SampledFrom([]string{"asked", "plan_changed", "stop_file"}).Draw(rt, fmt.Sprintf("scode_%d", step)),
					By:     rapid.SampledFrom([]string{"tool", "driver", ""}).Draw(rt, fmt.Sprintf("sby_%d", step)),
					Source: source,
					Text:   fmt.Sprintf("reason-%d", step),
				}
				if err := historyconsentadapt.WriteStop(data, st); err != nil {
					rt.Fatalf("step %d WriteStop: %v", step, err)
				}
				copySt := st
				modelStop = &copySt

			case "stop_remove":
				if err := historyconsentadapt.RemoveStop(data); err != nil {
					rt.Fatalf("step %d RemoveStop: %v", step, err)
				}
				modelStop = nil
			}

			assertRecordMatchesModel(step, rec)
		}

		// Final persistence & reopen checkpoint: SavePlan twice (idempotent duplicate write),
		// reopen from disk with LoadPlan and LoadRecord, verify STOP state, and confirm zero tmp files.
		finalPlan, err := historyconsentadapt.RestorePlan(rec)
		if err != nil {
			rt.Fatalf("final RestorePlan: %v", err)
		}
		if err := historyconsentadapt.SavePlan(data, finalPlan); err != nil {
			rt.Fatalf("first SavePlan: %v", err)
		}
		if err := historyconsentadapt.SavePlan(data, finalPlan); err != nil {
			rt.Fatalf("duplicate SavePlan: %v", err)
		}

		reopenedRecOpt, err := historyconsentadapt.LoadRecord(data, source)
		if err != nil || reopenedRecOpt.IsNone() {
			rt.Fatalf("reopen LoadRecord: (%v, %v)", reopenedRecOpt, err)
		}
		var reopenedRec historyconsentadapt.Record
		reopenedRecOpt.Match(func(r historyconsentadapt.Record) { reopenedRec = r }, func() {})
		assertRecordMatchesModel(stepCount, reopenedRec)

		reopenedPlanOpt, err := historyconsentadapt.LoadPlan(data, source)
		if err != nil || reopenedPlanOpt.IsNone() {
			rt.Fatalf("reopen LoadPlan: (%v, %v)", reopenedPlanOpt, err)
		}
		var reopenedPlan historyconsent.Plan
		reopenedPlanOpt.Match(func(p historyconsent.Plan) { reopenedPlan = p }, func() {})
		if reopenedPlan.IsApproved() != modelApproved || reopenedPlan.ID().Wire() != source {
			rt.Fatalf("reopened Plan mismatch: approved=%v source=%q", reopenedPlan.IsApproved(), reopenedPlan.ID().Wire())
		}

		stopOpt, err := historyconsentadapt.ReadStop(data)
		if err != nil {
			rt.Fatalf("reopen ReadStop: %v", err)
		}
		if modelStop == nil {
			if !stopOpt.IsNone() {
				rt.Fatalf("expected no STOP on disk, got %v", stopOpt)
			}
		} else {
			if stopOpt.IsNone() {
				rt.Fatalf("expected STOP %+v on disk, got None", *modelStop)
			}
			stopOpt.Match(func(got assistantwire.KBHistoryStop) {
				if got.Code != modelStop.Code || got.By != modelStop.By || got.Text != modelStop.Text || !got.At.Equal(modelStop.At) {
					rt.Fatalf("reopened STOP mismatch: got %+v, want %+v", got, *modelStop)
				}
			}, func() {})
		}

		entries, err := os.ReadDir(filepath.Join(data, "history"))
		if err != nil {
			rt.Fatalf("ReadDir(history): %v", err)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".tmp") {
				rt.Fatalf("leftover temp file in history dir: %s", e.Name())
			}
		}
	})
}

func buildFixturePlan(t *testing.T, source string, chatCount int, approved bool, days int) historyconsent.Plan {
	t.Helper()
	at := instant.At(time.Date(2026, 12, 21, 10, 0, 0, 0, time.UTC))
	chats := make([]connectorwire.HistoryChat, 0, chatCount)
	items := make([]historyconsent.ChatRead, 0, chatCount)
	r := historyconsentadapt.ReadOf(true, false, true, true, true, 10, 4, days, true)
	for i := 0; i < chatCount; i++ {
		id := fmt.Sprintf("c-%d", i)
		chats = append(chats, connectorwire.HistoryChat{ID: id, Name: fmt.Sprintf("Chat %d", i), Kind: "group", Estimate: i + 1})
		items = append(items, historyconsent.NewChatRead(historyconsentadapt.ChatID(id), r))
	}
	p := historyconsent.NewPlan(historyconsentadapt.SourceID(source))
	dec, f := outcome.Unpack(historyconsent.Decide(p, historyconsentadapt.RegenerateCommand(chats, at)))
	if f != nil {
		t.Fatalf("regenerate fixture: %v", f)
	}
	var capPlan planCapture
	dec.Accept(&capPlan)
	if !approved {
		return capPlan.plan
	}
	dec2, f := outcome.Unpack(historyconsent.Decide(capPlan.plan, historyconsentadapt.ApproveCommand(historyconsent.NewCurrentReads(items, r), at)))
	if f != nil {
		t.Fatalf("approve fixture: %v", f)
	}
	dec2.Accept(&capPlan)
	return capPlan.plan
}

func TestStoreConcurrentReadWriteAndMultiSourceIsolation(t *testing.T) {
	t.Run("same source atomic read write consistency", func(t *testing.T) {
		data := t.TempDir()
		const source = "concurrent-src"
		catalog := []historyconsent.Plan{
			buildFixturePlan(t, source, 1, false, 30),
			buildFixturePlan(t, source, 2, true, 90),
			buildFixturePlan(t, source, 3, true, 180),
			buildFixturePlan(t, source, 4, false, 365),
		}
		validChatCounts := []int{1, 2, 3, 4}

		// Seed initial file so readers always observe a valid snapshot.
		if err := historyconsentadapt.SavePlan(data, catalog[0]); err != nil {
			t.Fatal(err)
		}

		const (
			writers = 4
			readers = 4
			iters   = 15
		)
		start := make(chan struct{})
		errs := make(chan error, (writers+readers)*iters)
		var wg sync.WaitGroup

		for w := 0; w < writers; w++ {
			w := w
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for i := 0; i < iters; i++ {
					plan := catalog[(w+i)%len(catalog)]
					if err := historyconsentadapt.SavePlan(data, plan); err != nil {
						errs <- fmt.Errorf("writer %d iter %d SavePlan: %w", w, i, err)
						return
					}
				}
			}()
		}

		probeRead := historyconsentadapt.ReadOf(true, false, true, true, true, 10, 4, 30, true)
		probe := historyconsent.NewCurrentReads(
			[]historyconsent.ChatRead{historyconsent.NewChatRead(historyconsentadapt.ChatID("c-0"), probeRead)},
			probeRead,
		)

		for r := 0; r < readers; r++ {
			r := r
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for i := 0; i < iters; i++ {
					recOpt, err := historyconsentadapt.LoadRecord(data, source)
					if err != nil {
						errs <- fmt.Errorf("reader %d iter %d LoadRecord: %w", r, i, err)
						return
					}
					if recOpt.IsNone() {
						errs <- fmt.Errorf("reader %d iter %d LoadRecord returned None", r, i)
						return
					}
					var rec historyconsentadapt.Record
					recOpt.Match(func(v historyconsentadapt.Record) { rec = v }, func() {})
					if rec.Source != source || !slices.Contains(validChatCounts, len(rec.Chats)) {
						errs <- fmt.Errorf("reader %d iter %d saw torn record: source=%q chats=%d", r, i, rec.Source, len(rec.Chats))
						return
					}
					wantApproved := len(rec.Chats) == 2 || len(rec.Chats) == 3
					if (rec.ApprovedAt != nil) != wantApproved {
						errs <- fmt.Errorf("reader %d iter %d inconsistent approval for chats=%d: approved=%v", r, i, len(rec.Chats), rec.ApprovedAt != nil)
						return
					}

					planOpt, err := historyconsentadapt.LoadPlan(data, source)
					if err != nil || planOpt.IsNone() {
						errs <- fmt.Errorf("reader %d iter %d LoadPlan: opt=%v err=%v", r, i, planOpt, err)
						return
					}
					var p historyconsent.Plan
					planOpt.Match(func(v historyconsent.Plan) { p = v }, func() {})
					if view := historyconsentadapt.WideningView(p, probe); view.Changed {
						errs <- fmt.Errorf("reader %d iter %d narrow probe unexpectedly widened: %+v", r, i, view)
						return
					}
				}
			}()
		}

		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}

		entries, err := os.ReadDir(filepath.Join(data, "history"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".tmp") {
				t.Fatalf("leftover temp file after concurrent writes: %s", e.Name())
			}
		}
	})

	t.Run("concurrent STOP write remove read consistency", func(t *testing.T) {
		data := t.TempDir()
		validCodes := []string{"asked", "plan_changed", "slow"}
		start := make(chan struct{})
		errs := make(chan error, 64)
		var wg sync.WaitGroup

		for w := 0; w < 3; w++ {
			w := w
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for i := 0; i < 15; i++ {
					code := validCodes[(w+i)%len(validCodes)]
					if err := historyconsentadapt.WriteStop(data, assistantwire.KBHistoryStop{
						At:     time.Date(2026, 12, 21, 12, i, 0, 0, time.UTC),
						Code:   code,
						By:     "driver",
						Source: "concurrent-src",
					}); err != nil {
						errs <- fmt.Errorf("WriteStop: %w", err)
						return
					}
					if i%3 == 0 {
						if err := historyconsentadapt.RemoveStop(data); err != nil {
							errs <- fmt.Errorf("RemoveStop: %w", err)
							return
						}
					}
				}
			}()
		}

		for r := 0; r < 3; r++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for i := 0; i < 20; i++ {
					stOpt, err := historyconsentadapt.ReadStop(data)
					if err != nil {
						errs <- fmt.Errorf("ReadStop: %w", err)
						return
					}
					stOpt.Match(func(st assistantwire.KBHistoryStop) {
						if !slices.Contains(validCodes, st.Code) {
							errs <- fmt.Errorf("ReadStop observed torn or unexpected code %q", st.Code)
						}
					}, func() {})
				}
			}()
		}

		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}

		entries, err := os.ReadDir(filepath.Join(data, "history"))
		if err != nil {
			t.Fatal(err)
		}
		for _, e := range entries {
			if strings.HasSuffix(e.Name(), ".tmp") {
				t.Fatalf("leftover STOP temp file: %s", e.Name())
			}
		}
	})

	t.Run("multi-source concurrent isolation", func(t *testing.T) {
		data := t.TempDir()
		const nSources = 6
		plans := make([]historyconsent.Plan, nSources)
		for s := 0; s < nSources; s++ {
			plans[s] = buildFixturePlan(t, fmt.Sprintf("source-%d", s), s+1, s%2 == 0, 30*(s+1))
		}
		start := make(chan struct{})
		errs := make(chan error, nSources*10)
		var wg sync.WaitGroup

		for s := 0; s < nSources; s++ {
			s := s
			plan := plans[s]
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				src := fmt.Sprintf("source-%d", s)
				for i := 0; i < 8; i++ {
					if err := historyconsentadapt.SavePlan(data, plan); err != nil {
						errs <- fmt.Errorf("%s SavePlan: %w", src, err)
						return
					}
					gotOpt, err := historyconsentadapt.LoadPlan(data, src)
					if err != nil || gotOpt.IsNone() {
						errs <- fmt.Errorf("%s LoadPlan: opt=%v err=%v", src, gotOpt, err)
						return
					}
					var got historyconsent.Plan
					gotOpt.Match(func(v historyconsent.Plan) { got = v }, func() {})
					if got.ID().Wire() != src || got.IsApproved() != (s%2 == 0) {
						errs <- fmt.Errorf("%s isolated load mismatch: id=%q approved=%v", src, got.ID().Wire(), got.IsApproved())
						return
					}
					gotRec := historyconsentadapt.StorePlan(got)
					if len(gotRec.Chats) != s+1 {
						errs <- fmt.Errorf("%s chat count = %d, want %d", src, len(gotRec.Chats), s+1)
						return
					}
				}
			}()
		}

		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}
	})

	t.Run("shared immutable Plan concurrent Decide and WideningView", func(t *testing.T) {
		shared := buildFixturePlan(t, "shared-src", 3, true, 90)
		at := instant.At(time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC))
		wider := historyconsentadapt.ReadOf(true, true, false, false, false, 0, 0, 365, false)
		reads := historyconsent.NewCurrentReads(
			[]historyconsent.ChatRead{historyconsent.NewChatRead(historyconsentadapt.ChatID("c-0"), wider)},
			wider,
		)

		start := make(chan struct{})
		errs := make(chan error, 32)
		var wg sync.WaitGroup

		for g := 0; g < 6; g++ {
			g := g
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for i := 0; i < 20; i++ {
					view := historyconsentadapt.WideningView(shared, reads)
					if !view.Changed || view.Count != 1 || !view.Unlisted {
						errs <- fmt.Errorf("goroutine %d unexpected widening view: %+v", g, view)
						return
					}
					var cmd historyconsent.Command
					switch (g + i) % 3 {
					case 0:
						cmd = historyconsentadapt.RegenerateCommand([]connectorwire.HistoryChat{
							{ID: fmt.Sprintf("extra-%d-%d", g, i), Name: "Extra", Kind: "group", Estimate: 1},
						}, at)
					case 1:
						cmd = historyconsentadapt.ApproveCommand(reads, at)
					default:
						cmd = historyconsent.CommandRevoke()
					}
					dec, f := outcome.Unpack(historyconsent.Decide(shared, cmd))
					if f != nil {
						errs <- fmt.Errorf("goroutine %d Decide failed: %v", g, f)
						return
					}
					var out planCapture
					dec.Accept(&out)
					_ = historyconsentadapt.StorePlan(out.plan)
				}
			}()
		}

		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Fatal(err)
		}

		// Shared base plan must remain completely intact after concurrent branching decisions.
		if !shared.IsApproved() || len(historyconsentadapt.StorePlan(shared).Chats) != 3 {
			t.Fatal("shared Plan was mutated by concurrent Decide calls")
		}
	})
}

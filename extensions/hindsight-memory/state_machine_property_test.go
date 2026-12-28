package main

import (
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
)

type smSource struct {
	id          string
	project     string
	present     bool
	uncommitted bool
	purged      bool
	invalidated bool
	revision    uint64
	text        string
}

type smPending struct {
	source   int
	request  retainRequest
	revision uint64
	text     string
}

type smCounters struct {
	steps        int
	retains      int
	asyncSubmits int
	polls        int
	replays      int
	edits        int
	invalidates  int
	purges       int
	purgeReplays int
	reflects     int
	restarts     int
	readChecks   int
	visibleSeen  int
}

func smCalls(f *fakeHindsight) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.calls)
}

func smVisible(sources []*smSource, project string) int {
	count := 0
	for _, src := range sources {
		if src.project == project && src.present && !src.uncommitted && !src.purged && !src.invalidated {
			count++
		}
	}
	return count
}

func smCommitted(sources []*smSource, project string) int {
	count := 0
	for _, src := range sources {
		if src.project == project && src.present && !src.uncommitted && !src.purged {
			count++
		}
	}
	return count
}

func smExpected(reader string, sources []*smSource, globalShared, globalPrivate string) map[string]bool {
	out := map[string]bool{globalShared: true}
	if reader == "owner" {
		out[globalPrivate] = true
	}
	for _, src := range sources {
		if !src.present || src.uncommitted || src.purged || src.invalidated {
			continue
		}
		if reader == "owner" || src.project == reader {
			out[src.text] = true
		}
	}
	return out
}

func smReaderEnvelope(reader string) entriesEnvelope {
	var env entriesEnvelope
	switch reader {
	case "atlas":
		env = entriesV2Params("", []string{"atlas"}, "STATE")
	case "beta":
		env = entriesV2Params("", []string{"beta"}, "STATE")
	case "owner":
		env = entriesV2Params("", nil, "STATE")
		env.Scope = "owner"
		env.Visibility = "private"
	default:
		panic("unknown reader")
	}
	env.Limit = 200
	return env
}

func smAssertReads(t *testing.T, e *engine, reader string, sources []*smSource, globalShared, globalPrivate string, counters *smCounters) {
	t.Helper()
	env := smReaderEnvelope(reader)
	expected := smExpected(reader, sources, globalShared, globalPrivate)
	page, err := e.answerEntries(t.Context(), env)
	if err != nil {
		t.Fatalf("entries (%s): %v", reader, err)
	}
	gotEntries := map[string]bool{}
	for _, entry := range page.Entries {
		if gotEntries[entry.Text] {
			t.Fatalf("entries (%s) duplicated %q", reader, entry.Text)
		}
		gotEntries[entry.Text] = true
	}
	if !smSameSet(gotEntries, expected) {
		t.Fatalf("entries (%s) mismatch:\n got=%v\nwant=%v", reader, smKeys(gotEntries), smKeys(expected))
	}
	a, err := e.entriesAccess(env)
	if err != nil {
		t.Fatal(err)
	}
	recall, err := e.recall(t.Context(), recallRequest{access: a, Query: "STATE", Limit: 200})
	if err != nil || recall.Degraded != "" {
		t.Fatalf("recall (%s): %+v %v", reader, recall, err)
	}
	gotRecall := map[string]bool{}
	for _, c := range recall.Candidates {
		if gotRecall[c.Text] {
			t.Fatalf("recall (%s) duplicated %q", reader, c.Text)
		}
		gotRecall[c.Text] = true
	}
	if !smSameSet(gotRecall, expected) {
		t.Fatalf("recall (%s) mismatch:\n got=%v\nwant=%v", reader, smKeys(gotRecall), smKeys(expected))
	}
	// Cross-reader isolation: a private global fact is only visible to owner.
	if reader != "owner" && gotEntries[globalPrivate] {
		t.Fatalf("reader %s saw private global fact", reader)
	}
	counters.readChecks++
	counters.visibleSeen += len(expected)
}

func smSameSet(a, b map[string]bool) bool {
	if len(a) != len(b) {
		return false
	}
	for key := range a {
		if !b[key] {
			return false
		}
	}
	return true
}

func smKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for key := range set {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func smUnitForDoc(t *testing.T, f *fakeHindsight, e *engine, docID string) (string, providerMemory, bankState, documentRecord) {
	t.Helper()
	part := fixturePartition("default")
	state := loadStateFor(t, e, part)
	doc, ok := state.Documents[docID]
	if !ok {
		t.Fatalf("ledger missing document %s", docID)
	}
	bankID, err := e.bankID(part)
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fbank := f.banks[bankID]
	if fbank == nil {
		t.Fatal("fake bank missing")
	}
	for id, m := range fbank.units {
		if m.DocumentID == docID {
			return id, m, state, doc
		}
	}
	t.Fatalf("provider unit missing for %s", docID)
	return "", providerMemory{}, bankState{}, documentRecord{}
}

func smAssertLedger(t *testing.T, e *engine, sources []*smSource, pending []smPending, lastGeneration *uint64) {
	t.Helper()
	part := fixturePartition("default")
	state := loadStateFor(t, e, part)
	if state.Intent != nil {
		t.Fatalf("completed step left intent: %+v", state.Intent)
	}
	if state.Rebuild {
		t.Fatal("completed step left bank in rebuild")
	}
	if state.Generation < *lastGeneration {
		t.Fatalf("generation moved backwards: %d < %d", state.Generation, *lastGeneration)
	}
	*lastGeneration = state.Generation
	for _, src := range sources {
		docID := sourceRef{ID: src.id}.documentID()
		doc, exists := state.Documents[docID]
		switch {
		case !src.present:
			if exists {
				t.Fatalf("unexpected ledger document for %s", src.id)
			}
		case src.purged:
			if !exists || !doc.Purged || doc.Uncommitted {
				t.Fatalf("purged source %s ledger=%+v exists=%v", src.id, doc, exists)
			}
		case src.uncommitted:
			if !exists || !doc.Uncommitted || doc.Purged || doc.Source.Revision != src.revision {
				t.Fatalf("uncommitted source %s ledger=%+v exists=%v", src.id, doc, exists)
			}
		default:
			if !exists || !doc.committed() || doc.Source.Revision != src.revision {
				t.Fatalf("committed source %s ledger=%+v exists=%v", src.id, doc, exists)
			}
		}
	}
	for _, item := range pending {
		saved, ok := state.Receipts[item.request.OperationID]
		if !ok || saved.Result.Status != "submitted" {
			t.Fatalf("pending receipt %s: %+v ok=%v", item.request.OperationID, saved, ok)
		}
	}
}

func TestBoundedMemoryStateMachineProperty(t *testing.T) {
	seeds := []uint64{11, 23, 37, 41, 53, 67, 71, 83, 97, 101, 113, 127, 139, 149, 157, 163}
	const stepsPerSeed = 20
	actionBag := []string{"retain", "async", "poll", "replay", "edit", "invalidate", "purge", "reflect", "restart", "read"}
	counters := smCounters{}

	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, seed*2654435761+17))
			f, e := newFake(t)
			part := fixturePartition("default")
			globalShared := fmt.Sprintf("SM-GLOBAL-SHARED-%d", seed)
			globalPrivate := fmt.Sprintf("SM-GLOBAL-PRIVATE-%d", seed)
			retainComplete(t, e, fixtureGlobalRetain(fmt.Sprintf("sm-gs-%d", seed), globalShared, "shared_with_workers"))
			retainComplete(t, e, fixtureGlobalRetain(fmt.Sprintf("sm-gp-%d", seed), globalPrivate, "owner_only"))

			sources := []*smSource{
				{id: fmt.Sprintf("sm-atlas-%d-0", seed), project: "atlas"},
				{id: fmt.Sprintf("sm-atlas-%d-1", seed), project: "atlas"},
				{id: fmt.Sprintf("sm-atlas-%d-2", seed), project: "atlas"},
				{id: fmt.Sprintf("sm-beta-%d-0", seed), project: "beta"},
				{id: fmt.Sprintf("sm-beta-%d-1", seed), project: "beta"},
			}
			var completedReqs []retainRequest
			for _, src := range sources {
				text := fmt.Sprintf("SM-INIT-%d-%s", seed, src.id)
				req := fixtureRetain("default", src.id, src.project, text, 1)
				req.OperationID = fmt.Sprintf("sm-init-%d-%s", seed, src.id)
				retainComplete(t, e, req)
				src.present, src.revision, src.text = true, 1, text
				completedReqs = append(completedReqs, req)
			}
			var pending []smPending
			modelRevision := uint64(0)
			var lastGeneration uint64
			lastGeneration = loadStateFor(t, e, part).Generation

			for step := 0; step < stepsPerSeed; step++ {
				if step%len(actionBag) == 0 {
					rng.Shuffle(len(actionBag), func(i, j int) { actionBag[i], actionBag[j] = actionBag[j], actionBag[i] })
				}
				action := actionBag[step%len(actionBag)]
				counters.steps++

				switch action {
				case "retain":
					start := rng.IntN(len(sources))
					picked := -1
					for offset := 0; offset < len(sources); offset++ {
						idx := (start + offset) % len(sources)
						src := sources[idx]
						if src.purged || src.uncommitted {
							continue
						}
						pendingForSource := false
						for _, item := range pending {
							if item.source == idx {
								pendingForSource = true
							}
						}
						if pendingForSource {
							continue
						}
						picked = idx
						break
					}
					if picked < 0 {
						t.Fatal("no retainable source")
					}
					src := sources[picked]
					rev := src.revision + 1
					text := fmt.Sprintf("SM-RETAIN-%d-%d-%s-r%d", seed, step, src.id, rev)
					req := fixtureRetain("default", src.id, src.project, text, rev)
					req.OperationID = fmt.Sprintf("sm-retain-%d-%d-%s", seed, step, src.id)
					r, err := e.retain(t.Context(), req)
					mustComplete(t, r, err)
					if r.DocumentID != req.Source.documentID() || r.Revision != rev || !slices.Contains(r.Verified, "document_readback") {
						t.Fatalf("retain receipt: %+v", r)
					}
					src.present, src.uncommitted, src.purged, src.invalidated = true, false, false, false
					src.revision, src.text = rev, text
					completedReqs = append(completedReqs, req)
					counters.retains++

				case "async":
					start := rng.IntN(len(sources))
					picked := -1
					for offset := 0; offset < len(sources); offset++ {
						idx := (start + offset) % len(sources)
						src := sources[idx]
						if src.purged || src.uncommitted {
							continue
						}
						committedBefore := smCommitted(sources, src.project)
						if src.present && !src.uncommitted && !src.purged {
							committedBefore--
						}
						if committedBefore < 1 {
							continue
						}
						pendingForSource := false
						for _, item := range pending {
							if item.source == idx {
								pendingForSource = true
							}
						}
						if pendingForSource {
							continue
						}
						picked = idx
						break
					}
					if picked >= 0 {
						src := sources[picked]
						rev := src.revision + 1
						text := fmt.Sprintf("SM-ASYNC-%d-%d-%s-r%d", seed, step, src.id, rev)
						req := fixtureRetain("default", src.id, src.project, text, rev)
						req.OperationID = fmt.Sprintf("sm-async-%d-%d-%s", seed, step, src.id)
						req.Async = true
						r, err := e.retain(t.Context(), req)
						if err != nil || r.Status != "submitted" || r.ProviderOperation == "" || r.DocumentID != req.Source.documentID() {
							t.Fatalf("async submit: %+v %v", r, err)
						}
						src.present, src.uncommitted, src.purged, src.invalidated = true, true, false, false
						src.revision, src.text = rev, text
						pending = append(pending, smPending{source: picked, request: req, revision: rev, text: text})
						counters.asyncSubmits++
					}

				case "poll":
					if len(pending) > 0 {
						item := pending[0]
						pending = pending[1:]
						src := sources[item.source]
						r, err := e.retain(t.Context(), item.request)
						mustComplete(t, r, err)
						if r.DocumentID != item.request.Source.documentID() || r.Revision != item.revision || !slices.Contains(r.Verified, "document_readback") {
							t.Fatalf("poll receipt: %+v", r)
						}
						src.uncommitted = false
						src.present, src.purged, src.invalidated = true, false, false
						src.revision, src.text = item.revision, item.text
						completedReqs = append(completedReqs, item.request)
						counters.polls++
					}

				case "replay":
					replayed := false
					for i := len(completedReqs) - 1; i >= 0; i-- {
						req := completedReqs[i]
						var src *smSource
						for _, candidate := range sources {
							if candidate.id == req.Source.ID {
								src = candidate
							}
						}
						if src == nil || !src.present || src.uncommitted || src.purged || src.revision != req.Source.Revision {
							continue
						}
						before := smCalls(f)
						r, err := e.retain(t.Context(), req)
						mustComplete(t, r, err)
						if r.DocumentID != req.Source.documentID() || r.Revision != req.Source.Revision {
							t.Fatalf("replay receipt: %+v", r)
						}
						if smCalls(f) != before {
							t.Fatal("retain replay reached the provider")
						}
						counters.replays++
						replayed = true
						break
					}
					if !replayed {
						t.Fatal("no replayable retain request")
					}

				case "edit":
					start := rng.IntN(len(sources))
					picked := -1
					for offset := 0; offset < len(sources); offset++ {
						idx := (start + offset) % len(sources)
						src := sources[idx]
						if src.present && !src.uncommitted && !src.purged && !src.invalidated {
							picked = idx
							break
						}
					}
					if picked >= 0 {
						src := sources[picked]
						docID := sourceRef{ID: src.id}.documentID()
						unitID, memory, state, doc := smUnitForDoc(t, f, e, docID)
						expected := revisionFor(state, memory, doc)
						text := fmt.Sprintf("SM-EDIT-%d-%d-%s", seed, step, src.id)
						req := mutateRequest{access: fixtureAccess("default", src.project), OperationID: fmt.Sprintf("sm-edit-%d-%d-%s", seed, step, src.id), ID: unitID, Expected: expected, Action: "edit", Text: text}
						r, err := e.mutate(t.Context(), req)
						mustComplete(t, r, err)
						if r.DocumentID != docID || r.Revision != src.revision {
							t.Fatalf("edit receipt: %+v", r)
						}
						src.text = text
						counters.edits++
					}

				case "invalidate":
					start := rng.IntN(len(sources))
					picked := -1
					for offset := 0; offset < len(sources); offset++ {
						idx := (start + offset) % len(sources)
						src := sources[idx]
						if src.present && !src.uncommitted && !src.purged && !src.invalidated {
							picked = idx
							break
						}
					}
					if picked >= 0 {
						src := sources[picked]
						docID := sourceRef{ID: src.id}.documentID()
						unitID, memory, state, doc := smUnitForDoc(t, f, e, docID)
						expected := revisionFor(state, memory, doc)
						req := mutateRequest{access: fixtureAccess("default", src.project), OperationID: fmt.Sprintf("sm-invalidate-%d-%d-%s", seed, step, src.id), ID: unitID, Expected: expected, Action: "invalidate", Reason: "property"}
						r, err := e.mutate(t.Context(), req)
						mustComplete(t, r, err)
						if r.DocumentID != docID || r.Revision != src.revision {
							t.Fatalf("invalidate receipt: %+v", r)
						}
						src.invalidated = true
						counters.invalidates++
					}

				case "purge":
					start := rng.IntN(len(sources))
					picked := -1
					for offset := 0; offset < len(sources); offset++ {
						idx := (start + offset) % len(sources)
						src := sources[idx]
						if src.present && !src.uncommitted && !src.purged && !src.invalidated && smVisible(sources, src.project) >= 2 {
							picked = idx
							break
						}
					}
					if picked >= 0 {
						src := sources[picked]
						req := purgeRequest{
							partition:  part,
							PurgeID:    fmt.Sprintf("sm-purge-%d-%d-%s", seed, step, src.id),
							Source:     sourceRef{ID: src.id, Revision: src.revision},
							Scope:      scope{"project", src.project},
							Visibility: "shared_with_workers",
						}
						r, err := e.purge(t.Context(), req)
						mustComplete(t, r, err)
						docID := sourceRef{ID: src.id}.documentID()
						if r.DocumentID != docID || r.Revision != src.revision {
							t.Fatalf("purge receipt: %+v", r)
						}
						src.purged = true
						if src.project == "atlas" {
							modelRevision = 0
						}
						counters.purges++
						before := smCalls(f)
						replayed, err := e.purge(t.Context(), req)
						mustComplete(t, replayed, err)
						if replayed.DocumentID != docID || replayed.Revision != src.revision {
							t.Fatalf("purge replay receipt: %+v", replayed)
						}
						if smCalls(f) != before {
							t.Fatal("purge replay reached the provider")
						}
						counters.purgeReplays++
					}

				case "reflect":
					req := reflectRequest{
						partition:   part,
						OperationID: fmt.Sprintf("sm-reflect-%d-%d", seed, step),
						ModelID:     fmt.Sprintf("sm-model-%d", seed),
						Scope:       scope{"project", "atlas"},
						Visibility:  "shared_with_workers",
						Revision:    modelRevision + 1,
						Expected:    modelRevision,
						Name:        "State model",
						Query:       "STATE",
					}
					r, err := e.reflect(t.Context(), req)
					mustComplete(t, r, err)
					wantModel := "model-" + digest(req.ModelID)
					if r.ModelID != wantModel || r.Revision != modelRevision+1 || !slices.Contains(r.Verified, "model_readback") {
						t.Fatalf("reflect receipt: %+v", r)
					}
					modelRevision++
					counters.reflects++

				case "restart":
					e = &engine{cfg: e.cfg, client: e.client, dir: e.dir, changed: e.changed}
					counters.restarts++

				case "read":
					readers := []string{"atlas", "beta", "owner"}
					reader := readers[rng.IntN(len(readers))]
					smAssertReads(t, e, reader, sources, globalShared, globalPrivate, &counters)

				default:
					t.Fatalf("unknown action %q", action)
				}

				smAssertLedger(t, e, sources, pending, &lastGeneration)
				if step%3 == 0 {
					readers := []string{"atlas", "beta", "owner"}
					smAssertReads(t, e, readers[step%len(readers)], sources, globalShared, globalPrivate, &counters)
				}
			}

			// Final full cross-reader sweep after the bounded run.
			for _, reader := range []string{"atlas", "beta", "owner"} {
				smAssertReads(t, e, reader, sources, globalShared, globalPrivate, &counters)
			}
		})
	}

	if counters.steps != len(seeds)*stepsPerSeed {
		t.Fatalf("executed %d steps, want %d", counters.steps, len(seeds)*stepsPerSeed)
	}
	minimums := map[string]int{
		"retains":      len(seeds) * 2,
		"async":        len(seeds),
		"polls":        len(seeds),
		"replays":      len(seeds) * 2,
		"edits":        len(seeds) * 2,
		"invalidates":  len(seeds) * 2,
		"purges":       len(seeds),
		"purgeReplays": len(seeds),
		"reflects":     len(seeds) * 2,
		"restarts":     len(seeds) * 2,
		"readChecks":   len(seeds) * 4,
		"visibleSeen":  len(seeds) * 12,
	}
	actuals := map[string]int{
		"retains":      counters.retains,
		"async":        counters.asyncSubmits,
		"polls":        counters.polls,
		"replays":      counters.replays,
		"edits":        counters.edits,
		"invalidates":  counters.invalidates,
		"purges":       counters.purges,
		"purgeReplays": counters.purgeReplays,
		"reflects":     counters.reflects,
		"restarts":     counters.restarts,
		"readChecks":   counters.readChecks,
		"visibleSeen":  counters.visibleSeen,
	}
	var shortfalls []string
	for name, minimum := range minimums {
		if actuals[name] < minimum {
			shortfalls = append(shortfalls, fmt.Sprintf("%s=%d<%d", name, actuals[name], minimum))
		}
	}
	if len(shortfalls) > 0 {
		slices.Sort(shortfalls)
		t.Fatalf("anti-vacuity gate failed: %s", strings.Join(shortfalls, ", "))
	}
}

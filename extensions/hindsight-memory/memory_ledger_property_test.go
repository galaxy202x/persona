package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

const windowsErrorPrivilegeNotHeld = syscall.Errno(1314)

func symlinkCreationUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrPermission) || os.IsPermission(err) {
		return true
	}
	var errno syscall.Errno
	return runtime.GOOS == "windows" && errors.As(err, &errno) && errno == windowsErrorPrivilegeNotHeld
}

func symlinksAvailable(t *testing.T) bool {
	t.Helper()
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "link")); err != nil {
		if symlinkCreationUnavailable(err) {
			return false
		}
		t.Fatalf("symlink probe failed: %v", err)
	}
	return true
}

type propertyCounters struct {
	steps              int
	saves              int
	loads              int
	retired            int
	retiredLegacy      int
	retiredCanonical   int
	kept               int
	sizeRejected       int
	symlinkRejected    int
	legacySpaceRecalls int
	prunedPolls        int
	fenceChecks        int
	fenceAsync         int
	fenceSync          int
	fencePurges        int
	fencePostChecks    int
}

func TestBoundedLedgerSafetyAndRecallCompatibilityProperty(t *testing.T) {
	seeds := []uint64{7, 18, 31, 46, 61, 74, 89, 106, 127, 150, 173, 198, 223, 246, 269, 294}
	symlinkAvailable := symlinksAvailable(t)
	counters := propertyCounters{}
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed-%d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewPCG(seed, seed*2654435761+17))
			counters.steps++

			sharedVisibility := []string{"shared", "shared_with_workers"}[int(seed)%2]
			privateVisibility := []string{"private", "assistant_only", "owner_only"}[rng.IntN(3)]
			project := fmt.Sprintf("prop-atlas-%d", seed)
			keptProject := fmt.Sprintf("prop-keep-%d", seed)
			generation := uint64(1 + rng.IntN(1000))
			initial := bankState{
				Created:    true,
				Generation: generation,
				Documents: map[string]documentRecord{
					"retired-shared":  {Project: project, Source: sourceRef{ID: "project:" + project, Revision: 3}, Scope: scope{"project", project}, Visibility: sharedVisibility},
					"retired-private": {Source: sourceRef{ID: "project:" + project, Revision: 1}, Scope: scope{"global", "main"}, Visibility: privateVisibility},
					"kept-shared":     {Project: keptProject, Source: sourceRef{ID: "project:" + keptProject, Revision: 1}, Scope: scope{"project", keptProject}, Visibility: sharedVisibility},
					"kept-private":    {Source: sourceRef{ID: "project:" + keptProject, Revision: 3}, Scope: scope{"global", "main"}, Visibility: privateVisibility},
					"tombstone":       {Source: sourceRef{ID: "removed", Revision: 2}, Scope: scope{"global", "main"}, Visibility: "private", Purged: true},
				},
				Models: map[string]modelRecord{
					"model-prop": {ID: "model-prop", Scope: scope{"project", project}, Visibility: sharedVisibility, Revision: 2, Digest: "model-digest", Generation: generation},
				},
				Receipts: map[string]savedReceipt{
					"receipt-prop": {Fingerprint: "receipt-fingerprint", Scope: scope{"project", project}, Visibility: sharedVisibility, Result: receipt{OperationID: "receipt-prop", Status: "complete", BankID: "persona-prop-bank", DocumentID: "doc-prop", Revision: 2}},
				},
			}
			b := newLedgerBank(t)
			b.id = "persona-prop-bank"
			raw, err := json.Marshal(initial)
			if err != nil {
				t.Fatal(err)
			}
			writeLedger(t, b.file, raw)
			loaded, err := b.loadState()
			if err != nil {
				t.Fatal(err)
			}
			counters.loads++
			if !loaded.Documents["retired-private"].Superseded {
				t.Fatalf("legacy/canonical shared replacement did not retire private summary: shared=%q private=%q", sharedVisibility, privateVisibility)
			}
			counters.retired++
			if sharedVisibility == "shared_with_workers" {
				counters.retiredLegacy++
			} else {
				counters.retiredCanonical++
			}
			if loaded.Documents["kept-private"].Superseded {
				t.Fatalf("newer private summary wrongly retired: shared=%q private=%q", sharedVisibility, privateVisibility)
			}
			counters.kept++
			if loaded.Documents["retired-shared"].Superseded || loaded.Documents["kept-shared"].Superseded {
				t.Fatal("shared summary was superseded")
			}
			if !loaded.Documents["tombstone"].Purged || loaded.Documents["tombstone"].committed() {
				t.Fatalf("tombstone changed: %+v", loaded.Documents["tombstone"])
			}
			if loaded.Generation != generation || loaded.Receipts["receipt-prop"].Result.Status != "complete" || loaded.Models["model-prop"].Digest != "model-digest" {
				t.Fatalf("ledger reload changed state: %+v", loaded)
			}
			if err := b.update(t.Context(), func() error {
				b.state = loaded
				return b.save()
			}); err != nil {
				t.Fatal(err)
			}
			counters.saves++
			reloaded, err := b.loadState()
			if err != nil {
				t.Fatal(err)
			}
			counters.loads++
			if !reloaded.Documents["retired-private"].Superseded || reloaded.Documents["kept-private"].Superseded || reloaded.Generation != generation {
				t.Fatalf("saved ledger changed retirement: %+v", reloaded)
			}
			info, err := os.Stat(b.file)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := readLedgerFile(b.file, info.Size()-1); err == nil {
				t.Fatal("readLedgerFile accepted file above limit")
			}
			counters.sizeRejected++
			if symlinkAvailable {
				link := filepath.Join(t.TempDir(), "ledger-link.json")
				if err := os.Symlink(b.file, link); err != nil {
					if !symlinkCreationUnavailable(err) {
						t.Fatalf("create symlink: %v", err)
					}
					symlinkAvailable = false
				} else {
					if _, err := readLedgerFile(link, maxLedgerBytes); err == nil {
						t.Fatal("readLedgerFile followed a symlink")
					}
					counters.symlinkRejected++
				}
			}

			f, e := newFake(t)
			spaceSource := fmt.Sprintf("prop-space-%d", seed)
			spaceText := fmt.Sprintf("PROP-SPACE-%d", seed)
			retainComplete(t, e, fixtureGlobalRetain(spaceSource, spaceText, "shared_with_workers"))
			for _, extra := range []map[string]any{
				{"space_id": "main"},
				{"space": "main"},
				{},
			} {
				p := map[string]any{
					"owner_id":   "test-owner",
					"dataset_id": "default",
					"visibility": []string{"shared_with_workers"},
					"scope":      []map[string]string{{"kind": "global", "id": "main"}},
					"query":      "PROP-SPACE",
					"limit":      20,
				}
				for k, v := range extra {
					p[k] = v
				}
				encoded, err := json.Marshal(p)
				if err != nil {
					t.Fatal(err)
				}
				result, err := e.recallRPC(t.Context(), encoded)
				if err != nil {
					t.Fatalf("legacy recall space %v: %v", extra, err)
				}
				recall, ok := result.(recallResult)
				if !ok || len(recall.Candidates) != 1 || recall.Candidates[0].Text != spaceText {
					t.Fatalf("legacy recall space %v = %#v", extra, result)
				}
				counters.legacySpaceRecalls++
			}

			pruned := fixtureGlobalRetain(fmt.Sprintf("prop-pruned-%d", seed), fmt.Sprintf("PROP-PRUNED-%d", seed), "shared_with_workers")
			pruned.OperationID = fmt.Sprintf("prop-pruned-op-%d", seed)
			pruned.Async = true
			submitted, err := e.retain(t.Context(), pruned)
			if err != nil || submitted.Status != "submitted" {
				t.Fatalf("pruned submit: %+v %v", submitted, err)
			}
			bankID, err := e.bankID(pruned.partition)
			if err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			delete(f.banks[bankID].operations, submitted.ProviderOperation)
			f.mu.Unlock()
			completed, err := e.retain(t.Context(), pruned)
			mustComplete(t, completed, err)
			if completed.ProviderOperation != submitted.ProviderOperation {
				t.Fatalf("pruned completion changed operation: %+v", completed)
			}
			counters.prunedPolls++

			fenceSource := fmt.Sprintf("prop-fence-%d", seed)
			retainComplete(t, e, fixtureRetain("default", fenceSource, "atlas", fmt.Sprintf("PROP-FENCE-R1-%d", seed), 1))
			fence := fixtureRetain("default", fenceSource, "atlas", fmt.Sprintf("PROP-FENCE-R2-%d", seed), 2)
			fence.OperationID = fmt.Sprintf("prop-fence-op-%d", seed)
			fence.Async = seed%2 == 0
			retainPendingFixture(t, f, e, fence, "not_found")
			gate := newRequestGate(t)
			gated := gatedEngine(t, e, func(r *http.Request) bool {
				return r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/memories")
			}, gate, false)
			type outcome struct {
				receipt receipt
				err     error
			}
			done := make(chan outcome, 1)
			go func() {
				r, err := gated.retain(t.Context(), fence)
				done <- outcome{r, err}
			}()
			<-gate.entered
			purge := purgeRequest{
				partition:  fence.partition,
				PurgeID:    fmt.Sprintf("prop-fence-purge-%d", seed),
				Source:     fence.Source,
				Scope:      fence.Scope,
				Visibility: fence.Visibility,
			}
			if _, err := e.purge(t.Context(), purge); err != errBusy {
				gate.open()
				<-done
				t.Fatalf("purge during in-flight submission = %v, want busy", err)
			}
			counters.fenceChecks++
			if fence.Async {
				counters.fenceAsync++
			} else {
				counters.fenceSync++
			}
			gate.open()
			out := <-done
			if out.err != nil {
				t.Fatalf("fenced retain retry: %+v %v", out.receipt, out.err)
			}
			wantStatus := "submitted"
			if !fence.Async {
				wantStatus = "complete"
			}
			if out.receipt.Status != wantStatus {
				t.Fatalf("fenced retain receipt = %+v, want %q", out.receipt, wantStatus)
			}
			purged, err := e.purge(t.Context(), purge)
			mustComplete(t, purged, err)
			counters.fencePurges++
			f.mu.Lock()
			_, docExists := f.banks[bankID].docs[fence.Source.documentID()]
			_, opExists := f.banks[bankID].operations[out.receipt.ProviderOperation]
			f.mu.Unlock()
			if docExists || opExists {
				t.Fatalf("provider data survived purge: document=%v operation=%v", docExists, opExists)
			}
			state := loadStateFor(t, e, fence.partition)
			if tombstone := state.Documents[fence.Source.documentID()]; !tombstone.Purged || tombstone.committed() {
				t.Fatalf("missing tombstone after purge: %+v", tombstone)
			}
			if fence.Async {
				replayed, err := e.retain(t.Context(), fence)
				if err != nil || replayed.Status != "cancelled" {
					t.Fatalf("retain after purge = %+v %v", replayed, err)
				}
			} else if _, err := e.retain(t.Context(), fence); err != errConflict {
				t.Fatalf("completed retain after purge = %v, want conflict", err)
			}
			counters.fencePostChecks++
		})
	}
	if counters.steps != len(seeds) {
		t.Fatalf("executed %d seeds, want %d", counters.steps, len(seeds))
	}
	minimums := map[string]int{
		"saves":              len(seeds),
		"loads":              len(seeds) * 2,
		"retired":            len(seeds),
		"retiredLegacy":      len(seeds) / 4,
		"retiredCanonical":   len(seeds) / 4,
		"kept":               len(seeds),
		"sizeRejected":       len(seeds),
		"legacySpaceRecalls": len(seeds) * 3,
		"prunedPolls":        len(seeds),
		"fenceChecks":        len(seeds),
		"fenceAsync":         len(seeds) / 2,
		"fenceSync":          len(seeds) / 2,
		"fencePurges":        len(seeds),
		"fencePostChecks":    len(seeds),
	}
	if symlinkAvailable {
		minimums["symlinkRejected"] = len(seeds)
	}
	actuals := map[string]int{
		"saves":              counters.saves,
		"loads":              counters.loads,
		"retired":            counters.retired,
		"retiredLegacy":      counters.retiredLegacy,
		"retiredCanonical":   counters.retiredCanonical,
		"kept":               counters.kept,
		"sizeRejected":       counters.sizeRejected,
		"symlinkRejected":    counters.symlinkRejected,
		"legacySpaceRecalls": counters.legacySpaceRecalls,
		"prunedPolls":        counters.prunedPolls,
		"fenceChecks":        counters.fenceChecks,
		"fenceAsync":         counters.fenceAsync,
		"fenceSync":          counters.fenceSync,
		"fencePurges":        counters.fencePurges,
		"fencePostChecks":    counters.fencePostChecks,
	}
	for name, minimum := range minimums {
		if actuals[name] < minimum {
			t.Fatalf("anti-vacuity gate failed: %s=%d<%d", name, actuals[name], minimum)
		}
	}
}

package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func newLedgerBank(t *testing.T) *bank {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "banks", "endpoint"), 0700); err != nil {
		t.Fatal(err)
	}
	return &bank{
		id:   "persona-test-bank",
		file: filepath.Join(dir, "banks", "endpoint", "persona-test-bank.json"),
		state: bankState{
			Documents: map[string]documentRecord{},
			Models:    map[string]modelRecord{},
			Receipts:  map[string]savedReceipt{},
		},
	}
}

func writeLedger(t *testing.T, file string, raw []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(file), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, raw, 0600); err != nil {
		t.Fatal(err)
	}
}

func TestLedgerPathLayoutClassifiedByPlatform(t *testing.T) {
	_, e := newFake(t)
	p := fixturePartition("default")
	b, err := e.bankFor(p)
	if err != nil {
		t.Fatal(err)
	}
	sep := string(filepath.Separator)
	if runtime.GOOS == "windows" {
		if !strings.Contains(b.file, `\`) || strings.Contains(b.file, `/`) {
			t.Fatalf("windows ledger path must use backslashes: %q", b.file)
		}
	} else {
		if strings.Contains(b.file, `\`) || !strings.Contains(b.file, "/") {
			t.Fatalf("unix ledger path must use slashes: %q", b.file)
		}
	}
	rel, err := filepath.Rel(e.dir, b.file)
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.Split(rel, sep)
	if len(parts) != 3 || parts[0] != "banks" || parts[1] != digest(e.cfg.Endpoint) || parts[2] != b.id+".json" {
		t.Fatalf("ledger path components = %v", parts)
	}
	if b.path != "/v1/default/banks/"+b.id {
		t.Fatalf("bank API path = %q", b.path)
	}
}

func TestLedgerPersistenceRestartAndAtomicSave(t *testing.T) {
	f, e := newFake(t)
	p := fixtureRetain("default", "restart-source", "atlas", "RESTART-CODE-1", 1)
	r := retainComplete(t, e, p)
	part := fixturePartition("default")
	b, err := e.bankFor(part)
	if err != nil {
		t.Fatal(err)
	}
	state, err := b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	doc, ok := state.Documents[r.DocumentID]
	if !ok || !doc.committed() || doc.ContentHash == "" || doc.Digest == "" {
		t.Fatalf("persisted document: %+v", doc)
	}
	if !state.Created || state.Generation == 0 || state.Intent != nil {
		t.Fatalf("persisted bank state: %+v", state)
	}
	saved, ok := state.Receipts[p.OperationID]
	if !ok || saved.Result.Status != "complete" || saved.Result.DocumentID != r.DocumentID || saved.Scope != p.Scope || saved.Visibility != p.Visibility {
		t.Fatalf("persisted receipt: %+v", saved)
	}
	entries, err := os.ReadDir(filepath.Dir(b.file))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".ledger-") {
			t.Fatalf("save left temporary file %q", entry.Name())
		}
	}
	if runtime.GOOS != "windows" {
		if info, err := os.Stat(filepath.Dir(b.file)); err != nil || info.Mode().Perm() != 0700 {
			t.Fatalf("ledger directory mode = %v, %v", info, err)
		}
		if info, err := os.Stat(b.file); err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("ledger file mode = %v, %v", info, err)
		}
		if info, err := os.Stat(b.file + ".lock"); err != nil || info.Mode().Perm() != 0600 {
			t.Fatalf("lock file mode = %v, %v", info, err)
		}
	}

	f.mu.Lock()
	callsBefore := len(f.calls)
	f.mu.Unlock()
	restarted := &engine{cfg: e.cfg, client: e.client, dir: e.dir}
	replayed, err := restarted.retain(context.Background(), p)
	mustComplete(t, replayed, err)
	if replayed.DocumentID != r.DocumentID || replayed.Revision != r.Revision {
		t.Fatalf("restart replay changed receipt: %+v vs %+v", replayed, r)
	}
	f.mu.Lock()
	callsAfter := len(f.calls)
	f.mu.Unlock()
	if callsAfter != callsBefore {
		t.Fatal("restart replay reached the provider")
	}
	recall := recallFixture(t, restarted, fixtureAccess("default", "atlas"))
	if len(recall.Candidates) != 1 || recall.Candidates[0].Text != "RESTART-CODE-1" {
		t.Fatalf("restart recall: %+v", recall)
	}
	entriesPage, err := restarted.answerEntries(context.Background(), entriesV2Params("", []string{"atlas"}, "RESTART"))
	if err != nil || len(entriesPage.Entries) != 1 {
		t.Fatalf("restart entries: %+v %v", entriesPage, err)
	}
}

func TestLedgerEndpointSeparation(t *testing.T) {
	_, e := newFake(t)
	p := fixtureRetain("default", "endpoint-source", "atlas", "ENDPOINT-CODE-1", 1)
	retainComplete(t, e, p)
	part := fixturePartition("default")
	first, err := e.bankFor(part)
	if err != nil {
		t.Fatal(err)
	}
	cfg2 := e.cfg
	cfg2.Endpoint = "https://other-hindsight.example"
	other := &engine{cfg: cfg2, client: e.client, dir: e.dir}
	second, err := other.bankFor(part)
	if err != nil {
		t.Fatal(err)
	}
	if first.file == second.file || first.id != second.id {
		t.Fatalf("endpoint ledgers collided: %q %q", first.file, second.file)
	}
	state, err := second.loadState()
	if err != nil {
		t.Fatal(err)
	}
	if len(state.Documents) != 0 || len(state.Receipts) != 0 || state.Created {
		t.Fatalf("second endpoint saw first endpoint state: %+v", state)
	}
}

func TestLedgerCorruptionFailsClosedAndRecovers(t *testing.T) {
	cases := map[string]string{
		"truncated":        `{"documents":`,
		"not object":       `[]`,
		"null documents":   `{"documents":null,"models":{},"receipts":{}}`,
		"null models":      `{"documents":{},"models":null,"receipts":{}}`,
		"null receipts":    `{"documents":{},"models":{},"receipts":null}`,
		"wrong value type": `{"documents":{"a":"bad"},"models":{},"receipts":{}}`,
	}
	for name, raw := range cases {
		t.Run(name, func(t *testing.T) {
			b := newLedgerBank(t)
			writeLedger(t, b.file, []byte(raw))
			if _, err := b.loadState(); err == nil {
				t.Fatal("corrupt ledger accepted")
			} else {
				assertErrorCode(t, err, "failed")
			}
			if err := b.acquire(context.Background()); err == nil {
				t.Fatal("corrupt ledger acquired")
			} else {
				assertErrorCode(t, err, "failed")
			}
			if b.lock != nil {
				t.Fatal("failed acquire leaked lock")
			}
			writeLedger(t, b.file, []byte(`{"created":false,"documents":{},"models":{},"receipts":{}}`))
			if err := b.acquire(context.Background()); err != nil {
				t.Fatalf("recovery acquire: %v", err)
			}
			b.release()
		})
	}
	b := newLedgerBank(t)
	state, err := b.loadState()
	if err != nil || state.Documents == nil || state.Models == nil || state.Receipts == nil || state.Created || state.Generation != 0 {
		t.Fatalf("missing ledger state: %+v %v", state, err)
	}
}

func TestBankLockExclusionAndRelease(t *testing.T) {
	_, e := newFake(t)
	p := fixturePartition("default")
	first, err := e.bankFor(p)
	if err != nil {
		t.Fatal(err)
	}
	second, err := e.bankFor(p)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if err := first.acquire(ctx); err != nil {
		t.Fatal(err)
	}
	if err := first.acquire(ctx); err != nil {
		t.Fatalf("same bank re-acquire must be idempotent: %v", err)
	}
	if err := second.acquire(ctx); err != errBusy {
		t.Fatalf("second open must be busy: %v", err)
	}
	ran := false
	if err := second.update(ctx, func() error { ran = true; return nil }); err != errBusy {
		t.Fatalf("update while locked = %v", err)
	}
	if ran {
		t.Fatal("locked update ran callback")
	}
	if _, err := e.openBank(ctx, p, true); err != errBusy {
		t.Fatalf("openBank while locked = %v", err)
	}
	first.release()
	first.release()
	if err := second.acquire(ctx); err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	second.release()

	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if err := second.acquire(canceled); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled acquire = %v", err)
	}
	if _, err := e.openBank(canceled, p, false); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled openBank = %v", err)
	}
	updateErr := errors.New("synthetic update failure")
	if err := second.update(ctx, func() error { return updateErr }); err != updateErr {
		t.Fatalf("update error = %v", err)
	}
	if second.lock != nil {
		t.Fatal("update leaked lock after callback error")
	}
	noWrites := &engine{cfg: e.cfg, client: e.client, dir: e.dir}
	noWrites.cfg.AllowWrites = false
	if _, err := noWrites.openBank(ctx, p, true); err != errDenied {
		t.Fatalf("write open without AllowWrites = %v", err)
	}
	if _, err := noWrites.openBank(ctx, p, false); err != nil {
		t.Fatalf("read open without AllowWrites: %v", err)
	}
}

func TestBankIDValidationAndPartitionSeparation(t *testing.T) {
	_, e := newFake(t)
	base, err := e.bankID(fixturePartition("default"))
	if err != nil || !strings.HasPrefix(base, "persona-") || len(base) != len("persona-")+32 {
		t.Fatalf("bank ID = %q, %v", base, err)
	}
	again, err := e.bankID(fixturePartition("default"))
	if err != nil || again != base {
		t.Fatalf("bank ID not deterministic: %q %v", again, err)
	}
	variants := []partition{
		{OwnerID: "test-owner", SpaceID: "red", DatasetID: "default"},
		{OwnerID: "test-owner", SpaceID: "main", DatasetID: "other"},
	}
	for _, p := range variants {
		id, err := e.bankID(p)
		if err != nil || id == base {
			t.Fatalf("partition %+v collided: %q %v", p, id, err)
		}
	}
	invalid := []partition{
		{OwnerID: "other-owner", SpaceID: "main", DatasetID: "default"},
		{OwnerID: "test-owner", SpaceID: "BAD SPACE", DatasetID: "default"},
		{OwnerID: "test-owner", SpaceID: "main", DatasetID: ""},
		{OwnerID: "test-owner", SpaceID: "main", DatasetID: "bad\x01"},
	}
	for _, p := range invalid {
		if id, err := e.bankID(p); err != errDenied || id != "" {
			t.Fatalf("invalid partition %+v: %q %v", p, id, err)
		}
	}
	disabled := &engine{cfg: e.cfg, client: e.client, dir: e.dir}
	disabled.cfg.Enabled = false
	if _, err := disabled.bankID(fixturePartition("default")); err != errNotReady {
		t.Fatalf("disabled bank ID = %v", err)
	}
	noClient := &engine{cfg: e.cfg, dir: e.dir}
	if _, err := noClient.bankID(fixturePartition("default")); err != errNotReady {
		t.Fatalf("nil client bank ID = %v", err)
	}
}

func TestPreviousReceiptReplayAndIntentFencing(t *testing.T) {
	b := newLedgerBank(t)
	targetScope := scope{"project", "atlas"}
	if _, _, err := b.previous("bad\nid", "fp", targetScope, "shared"); err == nil {
		t.Fatal("invalid operation ID accepted")
	} else {
		assertErrorCode(t, err, "invalid")
	}
	b.state.Receipts["op-1"] = savedReceipt{Fingerprint: "fp", Scope: targetScope, Visibility: "shared", Result: receipt{OperationID: "op-1", Status: "complete", DocumentID: "doc-1"}}
	if r, replay, err := b.previous("op-1", "fp", targetScope, "shared"); err != nil || !replay || r.DocumentID != "doc-1" {
		t.Fatalf("exact replay: %+v %v %v", r, replay, err)
	}
	if _, _, err := b.previous("op-1", "other-fp", targetScope, "shared"); err != errConflict {
		t.Fatalf("fingerprint mismatch = %v", err)
	}
	if _, _, err := b.previous("op-1", "fp", scope{"project", "beta"}, "shared"); err != errConflict {
		t.Fatalf("scope mismatch = %v", err)
	}
	if _, _, err := b.previous("op-1", "fp", targetScope, "assistant_only"); err != errConflict {
		t.Fatalf("visibility mismatch = %v", err)
	}

	rebuild := newLedgerBank(t)
	rebuild.state.Rebuild = true
	if r, replay, err := rebuild.previous("op-new", "fp", targetScope, "shared"); err != nil || !replay || r.Status != "pending" || !r.RebuildRequired || !slices.Equal(r.Pending, []string{"bank_rebuild"}) {
		t.Fatalf("rebuild previous: %+v %v %v", r, replay, err)
	}

	fenced := newLedgerBank(t)
	fenced.state.Intent = &intent{Kind: "purge", ID: "op-a", Fingerprint: "fp-a"}
	if _, _, err := fenced.previous("op-b", "fp-b", targetScope, "shared"); err != errBusy {
		t.Fatalf("foreign intent = %v", err)
	}
	if _, _, err := fenced.previous("op-a", "fp-b", targetScope, "shared"); err != errBusy {
		t.Fatalf("same intent different fingerprint = %v", err)
	}
	if r, replay, err := fenced.previous("op-a", "fp-a", targetScope, "shared"); err != nil || replay || r.Status != "" {
		t.Fatalf("matching intent: %+v %v %v", r, replay, err)
	}
}

func TestIntentBeginPendingFinishPersistence(t *testing.T) {
	b := newLedgerBank(t)
	b.id = "persona-bank-1"
	b.client = nil
	var events []string
	b.changed = func(reason string) { events = append(events, reason) }
	doc := &documentRecord{Source: sourceRef{ID: "intent-source", Revision: 2}}
	in := &intent{Kind: "retain", ID: "op-intent", Fingerprint: "fp", Scope: scope{"project", "atlas"}, Visibility: "shared", DocumentID: "doc-intent", ProviderID: "provider-op", Document: doc}
	if err := b.begin(in); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(events, []string{"retain_pending"}) {
		t.Fatalf("begin events = %v", events)
	}
	loaded, err := b.loadState()
	if err != nil || loaded.Intent == nil || loaded.Intent.ID != "op-intent" || loaded.Intent.Document == nil || loaded.Intent.Document.Source.Revision != 2 {
		t.Fatalf("persisted intent: %+v %v", loaded, err)
	}
	pending := b.pending("drain_operations")
	if pending.OperationID != "op-intent" || pending.Status != "pending" || pending.DocumentID != "doc-intent" || pending.ProviderOperation != "provider-op" || pending.Revision != 2 || !slices.Equal(pending.Pending, []string{"drain_operations"}) {
		t.Fatalf("pending receipt: %+v", pending)
	}
	b.state.Intent.Model = &modelRecord{ID: "model-1", Revision: 4}
	modelPending := b.pending("model_wait")
	if modelPending.ModelID != "model-1" || modelPending.Revision != 4 {
		t.Fatalf("model pending receipt: %+v", modelPending)
	}
	b.state.Intent.Model = nil
	finished, err := b.finish(receipt{DocumentID: "doc-intent", Revision: 2, Verified: []string{"readback"}})
	if err != nil || finished.Status != "complete" || finished.OperationID != "op-intent" || finished.BankID != b.id || !slices.Equal(finished.Verified, []string{"readback"}) {
		t.Fatalf("finish receipt: %+v %v", finished, err)
	}
	if !slices.Equal(events, []string{"retain_pending", "retain_complete"}) {
		t.Fatalf("finish events = %v", events)
	}
	reloaded, err := b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.Intent != nil {
		t.Fatalf("finish left intent: %+v", reloaded.Intent)
	}
	if saved := reloaded.Receipts["op-intent"]; saved.Fingerprint != "fp" || saved.Result.Status != "complete" || saved.Scope != (scope{"project", "atlas"}) || saved.Visibility != "shared" {
		t.Fatalf("persisted finish receipt: %+v", saved)
	}
}

func TestReadableRecallableAndRetirePrivateSummaries(t *testing.T) {
	cases := []struct {
		name       string
		state      bankState
		readable   error
		recallable bool
	}{
		{name: "clean", state: bankState{}, readable: nil, recallable: true},
		{name: "retain intent", state: bankState{Intent: &intent{Kind: "retain"}}, readable: nil, recallable: true},
		{name: "purge intent", state: bankState{Intent: &intent{Kind: "purge"}}, readable: errBusy, recallable: false},
		{name: "reflect intent", state: bankState{Intent: &intent{Kind: "reflect"}}, readable: errBusy, recallable: false},
		{name: "rebuild", state: bankState{Rebuild: true}, readable: errBusy, recallable: false},
		{name: "rebuild overrides retain", state: bankState{Rebuild: true, Intent: &intent{Kind: "retain"}}, readable: errBusy, recallable: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := &bank{state: tc.state}
			if err := b.readable(); err != tc.readable {
				t.Fatalf("readable = %v, want %v", err, tc.readable)
			}
			if got := tc.state.recallable(access{}); got != tc.recallable {
				t.Fatalf("recallable = %v, want %v", got, tc.recallable)
			}
		})
	}

	shared := func(id string, rev uint64, committed bool) documentRecord {
		d := documentRecord{
			Project: "atlas", Source: sourceRef{ID: "project:atlas", Revision: rev}, Scope: scope{"project", "atlas"}, Visibility: "shared",
		}
		if !committed {
			d.Uncommitted = true
		}
		return d
	}
	private := func(rev uint64) documentRecord {
		return documentRecord{Source: sourceRef{ID: "project:atlas", Revision: rev}, Scope: scope{"global", "main"}, Visibility: "assistant_only"}
	}
	state := bankState{Documents: map[string]documentRecord{
		"shared-latest":    shared("shared-latest", 2, true),
		"private-old":      private(1),
		"private-newer":    private(3),
		"private-other":    {Source: sourceRef{ID: "other", Revision: 1}, Scope: scope{"global", "main"}, Visibility: "assistant_only"},
		"shared-global":    {Source: sourceRef{ID: "project:atlas", Revision: 1}, Scope: scope{"global", "main"}, Visibility: "shared"},
		"private-uncommit": func() documentRecord { d := private(1); d.Uncommitted = true; return d }(),
		"private-supersed": func() documentRecord { d := private(1); d.Superseded = true; return d }(),
		"shared-wrong-sc":  {Project: "atlas", Source: sourceRef{ID: "project:atlas", Revision: 5}, Scope: scope{"global", "main"}, Visibility: "shared"},
	}}
	state.retirePrivateSummaries()
	if !state.Documents["private-old"].Superseded {
		t.Fatal("old private summary was not retired")
	}
	for _, id := range []string{"private-newer", "private-other", "shared-global", "private-uncommit"} {
		if state.Documents[id].Superseded {
			t.Fatalf("record %q wrongly retired", id)
		}
	}
	uncommittedLatest := bankState{Documents: map[string]documentRecord{
		"shared-draft": shared("shared-draft", 3, false),
		"private-keep": private(2),
	}}
	uncommittedLatest.retirePrivateSummaries()
	if uncommittedLatest.Documents["private-keep"].Superseded {
		t.Fatal("uncommitted shared summary retired private record")
	}

	b := newLedgerBank(t)
	b.state.Documents = map[string]documentRecord{
		"shared-latest": shared("shared-latest", 2, true),
		"private-old":   private(1),
	}
	if err := b.save(); err != nil {
		t.Fatal(err)
	}
	reloaded, err := b.loadState()
	if err != nil {
		t.Fatal(err)
	}
	if !reloaded.Documents["private-old"].Superseded {
		t.Fatal("save did not persist retired summary")
	}
}

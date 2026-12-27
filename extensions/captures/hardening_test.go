package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/exttest"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestHubRecordStoreHandlesLargeHTMLAndRejectsCorruptRecordsWithoutPanic(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	hub := newMemoryRecordHub()
	store, err := newHubRecordStore(hub, scope)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 27, 10, 0, 0, 0, time.UTC)

	// 16,320 '<' bytes plus classification metadata exceeds 96 KiB when HTML-escaped (6x),
	// which previously panicked inside mustRecordPut; full 32 KiB HTML notes must also fit cleanly.
	for _, size := range []int{16320, textMost} {
		id := CaptureID(fmt.Sprintf("cap_html_%d", size))
		op := OperationID(fmt.Sprintf("op-html-size-%05d", size))
		candidate := testRecordCapture(string(id), string(op), now)
		candidate.Text = strings.Repeat("<", size)
		if _, created, err := store.Insert(ctx, scope, candidate); err != nil || !created {
			t.Fatalf("size %d Insert = created:%v err:%v", size, created, err)
		}
		changed, err := store.SaveClassification(ctx, scope, id, Classification{
			Title:      strings.Repeat("Title", 10),
			Action:     "keep",
			Tagged:     true,
			Categories: []Category{{Name: "health"}},
		}, true, now.Add(time.Minute))
		if err != nil || !changed {
			t.Fatalf("size %d SaveClassification = %v, %v", size, changed, err)
		}
		if err := store.SettleFiling(ctx, scope, id, &FiledTo{Ref: "docs/captures-" + string(id)}, now.Add(2*time.Minute)); err != nil {
			t.Fatalf("size %d SettleFiling: %v", size, err)
		}
	}

	// Control-character payloads whose JSON expansion leaves no headroom for metadata must be
	// rejected on Insert rather than committing an un-updatable record.
	bomb := testRecordCapture("cap_ctrl_bomb", "op-ctrl-bomb-0001", now)
	bomb.Text = strings.Repeat("\x01", 16320) + "a"
	if _, _, err := store.Insert(ctx, scope, bomb); !errors.Is(err, ErrInvalidCapture) {
		t.Fatalf("control-char bomb Insert err = %v, want ErrInvalidCapture", err)
	}

	// Corrupt revision on main or index records must return an error, never panic.
	badRev := testRecordCapture("cap_bad_rev", "op-bad-rev-000001", now)
	if _, _, err := store.Insert(ctx, scope, badRev); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		collection string
		revision   string
	}{
		{"main zero revision", recordCollectionCaptures, "0"},
		{"main invalid revision", recordCollectionCaptures, "not-a-number"},
		{"active empty revision", recordCollectionActive, ""},
		{"pending negative revision", recordCollectionPending, "-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cloneHub := newMemoryRecordHub()
			cloneStore, _ := newHubRecordStore(cloneHub, scope)
			if _, _, err := cloneStore.Insert(ctx, scope, badRev); err != nil {
				t.Fatal(err)
			}
			cloneHub.mu.Lock()
			rec := cloneHub.rows[tc.collection][string(badRev.ID)]
			rec.Revision = tc.revision
			cloneHub.rows[tc.collection][string(badRev.ID)] = rec
			cloneHub.mu.Unlock()

			if _, err := cloneStore.SaveClassification(ctx, scope, badRev.ID, Classification{Tagged: true}, false, now.Add(time.Minute)); err == nil {
				t.Fatalf("%s: SaveClassification succeeded with corrupt revision %q", tc.name, tc.revision)
			}
		})
	}

	// Missing capture ID in JSON must return a clean error without %!w(<nil>).
	emptyJSON := base64.StdEncoding.EncodeToString([]byte(`{}`))
	hub.mu.Lock()
	hub.rows[recordCollectionOperations]["op-empty-link-001"] = wire.StorageRecord{
		Key: "op-empty-link-001", Revision: "1", Seq: "1", DataB64: emptyJSON,
	}
	hub.rows[recordCollectionCaptures]["cap_empty_json"] = wire.StorageRecord{
		Key: "cap_empty_json", Revision: "1", Seq: "1", DataB64: emptyJSON,
	}
	hub.rows[recordCollectionOperations]["op-empty-cap-0001"] = wire.StorageRecord{
		Key: "op-empty-cap-0001", Revision: "1", Seq: "1",
		DataB64: base64.StdEncoding.EncodeToString([]byte(`{"capture_id":"cap_empty_json"}`)),
	}
	hub.mu.Unlock()

	for _, op := range []OperationID{"op-empty-link-001", "op-empty-cap-0001"} {
		_, _, err := store.GetByOperation(ctx, scope, op)
		if err == nil || strings.Contains(err.Error(), "%!w(") {
			t.Fatalf("GetByOperation(%s) err = %v; want clean error without %%!w", op, err)
		}
	}
}

type pagedConflictHub struct {
	*memoryRecordHub
	pageSize         int
	conflictsLeft    int
	repeatCursor     bool
	mu               sync.Mutex
	scanCalls        int
	conflictInjected int
	corruptNilLookup bool
}

func (h *pagedConflictHub) RecordsGet(ctx context.Context, p wire.RecordsGetParams) (wire.RecordsGetResult, error) {
	h.mu.Lock()
	corrupt := h.corruptNilLookup
	h.mu.Unlock()
	if corrupt {
		return wire.RecordsGetResult{
			HighSeq:  "1",
			Consumed: 1,
			Results:  []wire.RecordLookup{{Key: p.Keys[0], Found: true, Record: nil}},
		}, nil
	}
	return h.memoryRecordHub.RecordsGet(ctx, p)
}

func (h *pagedConflictHub) RecordsScan(ctx context.Context, p wire.RecordsScanParams) (wire.RecordsScanResult, error) {
	h.mu.Lock()
	h.scanCalls++
	if p.Cursor != "" && h.conflictsLeft > 0 {
		h.conflictsLeft--
		h.conflictInjected++
		h.mu.Unlock()
		return wire.RecordsScanResult{}, &ext.Error{Code: "storage_conflict", Message: "cursor stale"}
	}
	pageSize := h.pageSize
	repeat := h.repeatCursor
	h.mu.Unlock()

	full, err := h.memoryRecordHub.RecordsScan(ctx, wire.RecordsScanParams{
		Collection: p.Collection, Order: p.Order, LowerB64: p.LowerB64, Limit: recordScanPage,
	})
	if err != nil || pageSize <= 0 {
		return full, err
	}
	offset := 0
	if p.Cursor != "" {
		_, _ = fmt.Sscanf(p.Cursor, "offset:%d", &offset)
	}
	if offset >= len(full.Records) {
		return wire.RecordsScanResult{HighSeq: full.HighSeq}, nil
	}
	end := min(offset+pageSize, len(full.Records))
	hasMore := end < len(full.Records)
	next := ""
	if hasMore {
		if repeat && p.Cursor != "" {
			next = p.Cursor
		} else {
			next = fmt.Sprintf("offset:%d", end)
		}
	}
	return wire.RecordsScanResult{
		HighSeq: full.HighSeq, Records: full.Records[offset:end], HasMore: hasMore, NextCursor: next,
	}, nil
}

func TestHubRecordStoreScanRetriesCursorConflictGuardsLoopAndSortsUnlimitedFiled(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	hub := &pagedConflictHub{memoryRecordHub: newMemoryRecordHub(), pageSize: 2, conflictsLeft: 2}
	store, err := newHubRecordStore(hub, scope)
	if err != nil {
		t.Fatal(err)
	}
	base := time.Date(2026, 12, 27, 8, 0, 0, 0, time.UTC)

	// Insert 5 captures; file them in REVERSE creation order so UpdatedAt != CreatedAt order.
	for i := range 5 {
		id := CaptureID(fmt.Sprintf("cap_order_%d", i))
		op := OperationID(fmt.Sprintf("op-order-000000%d", i))
		if _, _, err := store.Insert(ctx, scope, testRecordCapture(string(id), string(op), base.Add(time.Duration(i)*time.Minute))); err != nil {
			t.Fatal(err)
		}
		if _, err := store.SaveClassification(ctx, scope, id, Classification{Tagged: true, Title: fmt.Sprintf("Item %d", i)}, false, base.Add(time.Hour)); err != nil {
			t.Fatal(err)
		}
		// Older captures get LATER UpdatedAt.
		filedAt := base.Add(2*time.Hour + time.Duration(5-i)*time.Minute)
		if err := store.SettleFiling(ctx, scope, id, &FiledTo{Ref: "docs/captures-" + string(id)}, filedAt); err != nil {
			t.Fatal(err)
		}
	}

	// Multi-page scan must recover from storage_conflict cursor invalidation AND sort unlimited filed rows by CreatedAt DESC.
	rows, err := store.List(ctx, scope, Filter{Statuses: []Status{StatusFiled}, UpdatedSince: base.Add(time.Hour), Limit: 0})
	if err != nil {
		t.Fatalf("List with cursor conflict: %v", err)
	}
	if len(rows) != 5 {
		t.Fatalf("got %d rows, want 5", len(rows))
	}
	if hub.conflictInjected != 2 {
		t.Fatalf("expected 2 injected conflicts, got %d", hub.conflictInjected)
	}
	for i := range 5 {
		wantID := CaptureID(fmt.Sprintf("cap_order_%d", 4-i))
		if rows[i].ID != wantID {
			t.Fatalf("row[%d] = %s, want %s (must be newest CreatedAt first even with Limit=0)", i, rows[i].ID, wantID)
		}
	}

	// Repeating NextCursor must fail with an error rather than looping forever.
	hub.repeatCursor = true
	if _, err := store.List(ctx, scope, Filter{Statuses: []Status{StatusFiled}, UpdatedSince: base.Add(time.Hour)}); err == nil {
		t.Fatal("repeating cursor did not fail")
	}
	hub.repeatCursor = false

	// Found=true with Record=nil must fail closed instead of looking missing.
	hub.corruptNilLookup = true
	if _, _, err := store.GetByOperation(ctx, scope, "op-order-0000000"); err == nil {
		t.Fatal("Found=true with Record=nil was treated as missing instead of corrupt")
	}
}

func TestSaveClassificationPreservesUserRemovedCategories(t *testing.T) {
	ctx := t.Context()
	now := testCurrentTime

	for _, kind := range []string{"hub", "fixture"} {
		t.Run(kind, func(t *testing.T) {
			var store RecordStore
			if kind == "hub" {
				var err error
				store, err = newHubRecordStore(newMemoryRecordHub(), testScope)
				if err != nil {
					t.Fatal(err)
				}
			} else {
				store = newFixtureStore()
			}
			capture := testRecordCapture("cap_removed_cat", "op-removed-cat-01", now)
			if _, _, err := store.Insert(ctx, testScope, capture); err != nil {
				t.Fatal(err)
			}
			// Seed a user-removed "Health" category alongside 32 tombstones to verify tombstones never drop a new live tag.
			tombstones := []Category{{Name: "Health", RemovedByUser: true}}
			for i := range 31 {
				tombstones = append(tombstones, Category{Name: fmt.Sprintf("old_tag_%02d", i), RemovedByUser: true})
			}
			if _, err := store.SaveClassification(ctx, testScope, capture.ID, Classification{
				Tagged: true, Title: "First", Categories: tombstones,
			}, false, now.Add(time.Minute)); err != nil {
				t.Fatal(err)
			}

			// Re-classification tries to add back "health" (different case) only: must stay non-sensitive.
			if _, err := store.SaveClassification(ctx, testScope, capture.ID, Classification{
				Tagged: true, Title: "Second", Categories: []Category{{Name: "health"}},
			}, false, now.Add(2*time.Minute)); err != nil {
				t.Fatal(err)
			}
			got, found, err := store.GetByOperation(ctx, testScope, capture.ClientOperationID)
			if err != nil || !found {
				t.Fatalf("GetByOperation: found=%v err=%v", found, err)
			}
			if got.Sensitive() || len(got.VisibleCategories()) != 0 {
				t.Fatalf("user-removed category was re-added: %+v", got.Classification.Categories)
			}

			// Re-classification with both removed "health" and a NEW live "finance" must still mark "finance" live.
			if _, err := store.SaveClassification(ctx, testScope, capture.ID, Classification{
				Tagged: true, Title: "Third", Categories: []Category{{Name: "health"}, {Name: "finance"}},
			}, false, now.Add(3*time.Minute)); err != nil {
				t.Fatal(err)
			}
			got, _, err = store.GetByOperation(ctx, testScope, capture.ClientOperationID)
			if err != nil {
				t.Fatal(err)
			}
			visible := got.VisibleCategories()
			if !got.Sensitive() || len(visible) != 1 || visible[0].Name != "finance" {
				t.Fatalf("visible categories = %+v (all=%+v), want only finance", visible, got.Classification.Categories)
			}
		})
	}
}

func TestClassifierFailsClosedOnMalformedJSONAndPreservesURLOnLongNote(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"null", "null"},
		{"empty", ""},
		{"empty object", "{}"},
		{"missing categories", `{"action":"keep","title":"Secret diagnosis","deep":false}`},
		{"null categories", `{"action":"keep","title":"Secret diagnosis","deep":false,"categories":null}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			model := &scriptedModel{answer: tc.raw}
			got, err := newModelClassifier(model).Classify(t.Context(), Capture{Source: SourceWeb, Text: "sensitive medical note"})
			if err == nil {
				t.Fatalf("%s accepted as valid classification %+v (would make sensitive capture nameable)", tc.name, got)
			}
		})
	}

	// Long text must not chop off a sensitive URL from the classifier prompt.
	model := &scriptedModel{answer: plainAnswer}
	secretURL := "https://hospital.example.com/patient/lab-results-2026"
	if _, err := newModelClassifier(model).Classify(t.Context(), Capture{
		Source: SourceWeb,
		Text:   strings.Repeat("general notes ", 250),
		URL:    secretURL,
	}); err != nil {
		t.Fatal(err)
	}
	var payload struct {
		Note string `json:"note"`
	}
	if err := json.Unmarshal([]byte(model.calls[0].Messages[0].Content), &payload); err != nil {
		t.Fatal(err)
	}
	if len([]rune(payload.Note)) > noteMost {
		t.Fatalf("note length = %d runes, want <= %d", len([]rune(payload.Note)), noteMost)
	}
	if !strings.Contains(payload.Note, secretURL) {
		t.Fatalf("URL was truncated away from classifier prompt: %q", payload.Note[max(0, len(payload.Note)-100):])
	}

	// Pre-cancelled context must fail without calling the model.
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	before := model.count()
	if _, err := newModelClassifier(model).Classify(cancelled, Capture{Source: SourceWeb, Text: "note"}); !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled Classify err = %v, want context.Canceled", err)
	}
	if model.count() != before {
		t.Fatal("Classify called model after context cancellation")
	}
}

func TestControlOnlyCreateRejectedAndKBFilerAlwaysBuildsValidDoc(t *testing.T) {
	store := newFixtureStore()
	service := newTestService(t, store)

	// Control-char-only text with no URL and invalid UTF-8 must be rejected at Create.
	for _, tc := range []struct {
		name string
		text string
	}{
		{"control only", "\x01\x02\x1b"},
		{"invalid utf8", string([]byte{0xff, 0xfe, 'a'})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := service.Create(t.Context(), validCreate("op-ctrl-create-01", tc.text)); !errors.Is(err, ErrInvalidCapture) {
				t.Fatalf("%s: Create err = %v, want ErrInvalidCapture", tc.name, err)
			}
		})
	}

	// Even for a pre-existing stored capture with control-only text/empty title or non-slug category,
	// captureDocument must produce schema-valid KBPutDocParams while preserving sensitivity.
	for _, tc := range []struct {
		name         string
		capture      Capture
		wantCategory string
		wantSens     bool
	}{
		{
			name: "control-only text and empty title",
			capture: Capture{
				ID: "cap_ctrl_legacy", Text: "\x01\x02", CreatedAt: testCurrentTime,
				Classification: Classification{Tagged: true, Title: "\x00"},
			},
			wantCategory: "", wantSens: false,
		},
		{
			name: "non-slug category omitted while staying sensitive",
			capture: Capture{
				ID: "cap_bad_cat", Text: "private budget", CreatedAt: testCurrentTime,
				Classification: taggedClassification("Personal Finance"),
			},
			wantCategory: "", wantSens: true,
		},
		{
			name: "overlong category omitted while staying sensitive",
			capture: Capture{
				ID: "cap_long_cat", Text: "private record", CreatedAt: testCurrentTime,
				Classification: taggedClassification(strings.Repeat("a", 50)),
			},
			wantCategory: "", wantSens: true,
		},
		{
			name: "uppercase valid slug normalized to lowercase",
			capture: Capture{
				ID: "cap_upper_cat", Text: "checkup", CreatedAt: testCurrentTime,
				Classification: taggedClassification("Health"),
			},
			wantCategory: "health", wantSens: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doc := captureDocument(tc.capture, "en")
			raw, err := json.Marshal(doc)
			if err != nil {
				t.Fatal(err)
			}
			if err := wire.ValidateJSON("KBPutDocParams", raw); err != nil {
				t.Fatalf("invalid KBPutDocParams: %v\n%s", err, raw)
			}
			if doc.Title == "" || strings.TrimSpace(doc.Body) == "" {
				t.Fatalf("empty title or body: %+v", doc)
			}
			if doc.Category != tc.wantCategory || doc.Sensitive != tc.wantSens {
				t.Fatalf("doc category=%q sensitive=%v, want %q %v", doc.Category, doc.Sensitive, tc.wantCategory, tc.wantSens)
			}
		})
	}
}

type stubRuntimeInfo struct {
	info wire.HubInfo
	err  error
}

func (s stubRuntimeInfo) RuntimeInfo(context.Context) (wire.HubInfo, error) {
	return s.info, s.err
}

type stubNotifyClient struct {
	mu    sync.Mutex
	calls int
	err   error
}

func (c *stubNotifyClient) SendNotify(context.Context, ext.NotifyRequest) (ext.NotifyResult, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.err != nil {
		return ext.NotifyResult{}, c.err
	}
	return ext.NotifyResult{Sent: true}, nil
}

func (c *stubNotifyClient) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

func TestHubNotifierUnavailableErrorsDoNotBurnAttempts(t *testing.T) {
	okHub := stubRuntimeInfo{info: wire.HubInfo{Locale: "en", Capabilities: []string{capabilityNotifyOccurrences}}}
	for _, tc := range []struct {
		name      string
		hub       runtimeInfoReader
		sendErr   error
		wantTries int
	}{
		{"hub closed on runtime info", stubRuntimeInfo{err: ext.ErrClosed}, nil, 0},
		{"notify permission revoked 403", okHub, &ext.HubHTTPError{StatusCode: http.StatusForbidden}, 0},
		{"notify receipts unavailable 503", okHub, &ext.HubHTTPError{StatusCode: http.StatusServiceUnavailable}, 0},
		{"transient 500 counts attempt", okHub, &ext.HubHTTPError{StatusCode: http.StatusInternalServerError}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &stubNotifyClient{err: tc.sendErr}
			notifier := &hubNotifier{hub: tc.hub, client: client}
			service, store := newRecordService(t, newMemoryRecordHub(),
				WithClassifier(newModelClassifier(&scriptedModel{answer: plainAnswer})),
				WithNotifier(notifier))
			for _, op := range []string{"op-notify-unavail-1", "op-notify-unavail-2"} {
				if _, err := service.Create(t.Context(), validCreate(op, "milk")); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := service.ClassifyPending(t.Context(), sortBatchMost); err != nil {
				t.Fatal(err)
			}
			if _, err := service.DeliverNotices(t.Context(), sortBatchMost); err != nil {
				t.Fatal(err)
			}
			for _, op := range []string{"op-notify-unavail-1", "op-notify-unavail-2"} {
				row := storedCapture(t, store, op)
				if row.Notice == nil || row.Notice.Attempts != tc.wantTries {
					t.Fatalf("%s: row notice = %+v, want attempts=%d", tc.name, row.Notice, tc.wantTries)
				}
			}
			if tc.wantTries == 0 && tc.sendErr != nil && client.count() != 1 {
				t.Fatalf("%s: hammered unavailable notify endpoint %d times in one batch", tc.name, client.count())
			}
		})
	}
}

func TestServiceCancellationStopsRunAndActiveCountsUnnameableRowAsSensitive(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	store := newFixtureStore()
	// Pre-seed a sorted capture with a pending notice and a new capture that cancels ctx during classify.
	seedRow(store, testScope, 1, StatusNew, "triggers cancel", Classification{}, testCurrentTime)
	sortedWithNotice := Capture{
		ID: "cap_sorted_notice", ClientOperationID: "op-sorted-notice-1",
		Status: StatusSorted, Text: "ready to file", CreatedAt: testCurrentTime, UpdatedAt: testCurrentTime,
		Classification: taggedClassification(), Notice: &Notice{},
	}
	store.put(testScope, sortedWithNotice)

	var filerCalls, notifyCalls atomic.Int32
	kb := newMemoryKB()
	service := newTestService(t, store,
		WithClassifier(classifierFunc(func(context.Context, Capture) (Classification, error) {
			cancel()
			return Classification{}, context.Canceled
		})),
		WithFiler(filerFunc(func(callCtx context.Context, c Capture) (string, error) {
			filerCalls.Add(1)
			return (&kbFiler{kb: kb, locale: "en"}).File(callCtx, c)
		})),
		WithNotifier(notifierFunc(func(context.Context, Capture) error {
			notifyCalls.Add(1)
			return nil
		})),
	)
	done := make(chan struct{})
	go func() {
		service.Run(ctx)
		close(done)
	}()
	service.Kick()
	<-done
	if filerCalls.Load() != 0 || notifyCalls.Load() != 0 {
		t.Fatalf("Run continued after context cancel: filerCalls=%d notifyCalls=%d", filerCalls.Load(), notifyCalls.Load())
	}

	// Direct calls with cancelled context must also stop before invoking filer/notifier.
	if _, err := service.FilePending(ctx, sortBatchMost); !errors.Is(err, context.Canceled) {
		t.Fatalf("FilePending on cancelled ctx = %v", err)
	}
	if _, err := service.DeliverNotices(ctx, sortBatchMost); !errors.Is(err, context.Canceled) {
		t.Fatalf("DeliverNotices on cancelled ctx = %v", err)
	}
	if filerCalls.Load() != 0 || notifyCalls.Load() != 0 {
		t.Fatalf("cancelled FilePending/DeliverNotices called dependencies: filer=%d notify=%d", filerCalls.Load(), notifyCalls.Load())
	}

	// Active must treat a tagged row with no printable title as Sensitive (consistent with Brief).
	activeStore := newFixtureStore()
	activeStore.put(testScope, Capture{
		ID: "cap_unnameable", Status: StatusSorted, Text: "\x01\x02", URL: "",
		CreatedAt: testCurrentTime, UpdatedAt: testCurrentTime,
		Classification: Classification{Tagged: true, Title: "\x00"},
	})
	activeSvc := newTestService(t, activeStore)
	active, err := activeSvc.Active(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if active.Waiting != 1 || active.Sensitive != 1 || active.Safe != 0 || len(active.Entries) != 0 {
		t.Fatalf("Active counts inconsistent for unnameable row: %+v", active)
	}
}

type filerFunc func(context.Context, Capture) (string, error)

func (f filerFunc) File(ctx context.Context, c Capture) (string, error) { return f(ctx, c) }

type notifierFunc func(context.Context, Capture) error

func (f notifierFunc) NotifySorted(ctx context.Context, c Capture) error { return f(ctx, c) }

func TestQuickActionsLegacyHubPrepareAvailabilityAndCallerValidation(t *testing.T) {
	// On a legacy hub with neither storage.records nor quick_actions, quick shortcuts must return unknown_method,
	// never succeed on prepare.
	host := exttest.StartWith(t, manifest, exttest.Serve(t, Program()), func(p *wire.InitializeParams) {
		p.Hub.Capabilities = nil
		p.Granted.Storage = nil
	})
	var res wire.ShortcutResult
	err := host.Call("shortcut.run", wire.ShortcutRunParams{
		Contribution: quickCaptureSave,
		Quick: &wire.QuickRequest{
			Mode:        wire.QuickModePrepare,
			OperationID: "operation-legacy-hub-1",
			Input:       &wire.QuickInput{Text: "hello"},
			Caller: &wire.QuickCaller{
				DeviceID: "phone-1", Role: wire.QuickAudienceFull, Source: wire.QuickSourceShortcut,
				Installation: "inst-1", Owner: "owner-1",
			},
		},
	}, &res)
	var rpcErr *ext.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != "unknown_method" {
		t.Fatalf("legacy hub prepare err = %v (res=%+v), want unknown_method", err, res)
	}

	// Unavailable store must fail prepare, not issue success.
	unavailable := newTestService(t, nil)
	if _, err := unavailable.quickSave(t.Context(), captureQuickRequest(wire.QuickModePrepare, "operation-unavail-01", "note", "full")); err == nil {
		t.Fatal("prepare succeeded with unavailable store")
	}

	// Direct quickSave / quickSummary boundary checks.
	store := newFixtureStore()
	fixedClock := time.Date(2026, 12, 27, 11, 22, 33, 0, time.UTC)
	svc := newTestService(t, store, WithClock(func() time.Time { return fixedClock }))

	if _, err := svc.quickSave(t.Context(), nil); err == nil {
		t.Fatal("nil request accepted")
	}
	// Missing Owner and wrong Source must be rejected.
	badOwner := captureQuickRequest(wire.QuickModeExecute, "operation-bad-owner-1", "hi", "full")
	badOwner.Quick.Caller.Owner = ""
	if _, err := svc.quickSave(t.Context(), badOwner); err == nil {
		t.Fatal("empty caller owner accepted")
	}
	badSource := captureQuickRequest(wire.QuickModeExecute, "operation-bad-src-01", "hi", "full")
	badSource.Quick.Caller.Source = wire.QuickSourceNotification
	if _, err := svc.quickSave(t.Context(), badSource); err == nil {
		t.Fatal("notification source accepted for shortcut-only quick action")
	}
	// Oversized text > 8192 bytes and non-text quick input fields must be rejected.
	tooLong := captureQuickRequest(wire.QuickModePrepare, "operation-too-long-1", strings.Repeat("a", quickSaveTextMost+1), "full")
	if _, err := svc.quickSave(t.Context(), tooLong); err == nil {
		t.Fatal("text exceeding max_text_bytes accepted")
	}
	mixedInput := captureQuickRequest(wire.QuickModePrepare, "operation-mixed-in-1", "hi", "full")
	mixedInput.Quick.Input.OptionID = "opt_1"
	if _, err := svc.quickSave(t.Context(), mixedInput); err == nil {
		t.Fatal("input with OptionID accepted for text-only quick action")
	}
	// Prepare for an already committed operation with different text must conflict.
	if _, err := svc.quickSave(t.Context(), captureQuickRequest(wire.QuickModeExecute, "operation-prep-conf-1", "original", "full")); err != nil {
		t.Fatal(err)
	}
	_, err = svc.quickSave(t.Context(), captureQuickRequest(wire.QuickModePrepare, "operation-prep-conf-1", "different", "full"))
	if !errors.As(err, &rpcErr) || rpcErr.Code != "conflict" {
		t.Fatalf("conflicting prepare err = %v, want conflict", err)
	}
	// Snapshot must use service clock.
	snap, err := svc.quickSummary(t.Context(), &ext.ShortcutRequest{ShortcutRunParams: wire.ShortcutRunParams{
		Quick: &wire.QuickRequest{
			Mode: wire.QuickModeSnapshot,
			Caller: &wire.QuickCaller{
				DeviceID: "phone-1", Role: wire.QuickAudienceFull, Source: wire.QuickSourceShortcut,
				Installation: "installation-a", Owner: "owner-a",
			},
		},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !snap.Quick.Snapshot.ObservedAt.Equal(fixedClock) {
		t.Fatalf("ObservedAt = %v, want %v", snap.Quick.Snapshot.ObservedAt, fixedClock)
	}
}

func TestViewPreservesMintedStatePropagatesCancelAndBoundsEntryKeys(t *testing.T) {
	// 1. UI v5+ failed save with missing/malformed state must return View carrying the newly minted State.
	store := newFixtureStore()
	store.insertErr = errFixtureUnavailable
	service := newTestService(t, store)
	program := programWithService(service)

	res, err := program.UI[InboxPage].Action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: InboxPage, Action: actionSave, Locale: "en", UIVersion: 6,
		State:  "not-json",
		Values: map[string]string{"note": "retry me safely"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if res.View == nil || res.View.State == "" {
		t.Fatalf("v5+ failed save without prior state dropped minted State: %+v", res)
	}
	assertValidView(t, res.View)
	var minted pageState
	if err := json.Unmarshal([]byte(res.View.State), &minted); err != nil || !clientOperationIDPattern.MatchString(minted.Operation) {
		t.Fatalf("invalid minted state: %q (%v)", res.View.State, err)
	}

	// 2. Context cancellation must propagate from renderInbox, renderCard, and actionInbox.
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := program.UI[InboxPage].Render(cancelled, &ext.UIRequest{UIParams: wire.UIParams{Contribution: InboxPage, Locale: "en"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("renderInbox swallowed cancellation: %v", err)
	}
	if _, err := program.UI[ActiveCard].Render(cancelled, &ext.UIRequest{UIParams: wire.UIParams{Contribution: ActiveCard, Locale: "en"}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("renderCard swallowed cancellation: %v", err)
	}
	if _, err := program.UI[InboxPage].Action(cancelled, &ext.UIRequest{UIParams: wire.UIParams{
		Contribution: InboxPage, Action: actionSave, Locale: "en", State: res.View.State,
		Values: map[string]string{"note": "hello"},
	}}); !errors.Is(err, context.Canceled) {
		t.Fatalf("actionInbox swallowed cancellation: %v", err)
	}

	// 3. Long/duplicate entry IDs and unknown status must still produce a wire.CheckView-valid page.
	longID := CaptureID("cap_" + strings.Repeat("x", 160))
	section := activeSection(wordsFor("en"), ActiveList{
		Waiting: 3, Sorted: 3, Safe: 3,
		Entries: []ActiveEntry{
			{ID: longID, Title: "First long", Track: "work", Status: StatusSorted},
			{ID: longID, Title: "Duplicate long", Track: "work", Status: Status("unknown_status")},
			{ID: "", Title: "Empty ID", Status: StatusSorted},
		},
	})
	view := &wire.View{Title: "Quick capture", NoCache: true, Sections: []wire.Section{section}}
	assertValidView(t, view)
	for _, item := range section.Items {
		if strings.HasSuffix(item.Subtitle, " · ") {
			t.Fatalf("dangling subtitle separator: %q", item.Subtitle)
		}
	}
}

func TestCapturesBoundedSeededPropertyAndConcurrency(t *testing.T) {
	ctx := t.Context()
	scope := testRecordScope()
	rng := rand.New(rand.NewPCG(20261227, 41004))

	hub := &pagedConflictHub{memoryRecordHub: newMemoryRecordHub(), pageSize: 4}
	store, err := newHubRecordStore(hub, scope)
	if err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 12, 27, 9, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		clock = clock.Add(time.Second)
		return clock
	}
	service, err := NewService(scope, store, WithClock(nowFn), WithCaptureIDs(idSequence()))
	if err != nil {
		t.Fatal(err)
	}
	program := programWithService(service)

	type oracleRow struct {
		id      CaptureID
		secret  string
		removed map[string]bool
	}
	var ops []OperationID
	byOp := map[OperationID]*oracleRow{}

	// Anti-vacuity counters.
	var (
		nCreated          int
		nDuplicates       int
		nClassified       int
		nFailedCap        int
		nFiled            int
		nFileFailed       int
		nNoticed          int
		nRemovedPreserved int
		nViewsChecked     int
	)

	const steps = 250
	for step := range steps {
		// Inject periodic cursor conflicts during multi-page scans.
		if step%15 == 0 {
			hub.mu.Lock()
			hub.conflictsLeft = 1
			hub.mu.Unlock()
		}

		action := rng.IntN(7)
		switch {
		case action <= 1 || len(ops) == 0:
			// Create a new capture.
			op := OperationID(fmt.Sprintf("prop-op-%06d", step))
			secret := fmt.Sprintf("SECRET_TOKEN_%06d", step)
			receipt, err := service.Create(ctx, CreateInput{
				ClientOperationID: string(op),
				Source:            string(SourceWeb),
				Kind:              string(KindText),
				Text:              secret + " <tag> & note",
			})
			if err != nil || receipt.Duplicate {
				t.Fatalf("step %d create: receipt=%+v err=%v", step, receipt, err)
			}
			ops = append(ops, op)
			byOp[op] = &oracleRow{id: receipt.ID, secret: secret, removed: map[string]bool{}}
			nCreated++

		case action == 2:
			// Duplicate operation retry must return the exact same CaptureID.
			op := ops[rng.IntN(len(ops))]
			receipt, err := service.Create(ctx, CreateInput{
				ClientOperationID: string(op),
				Source:            string(SourceWeb),
				Kind:              string(KindText),
				Text:              "different retry body",
			})
			if err != nil || !receipt.Duplicate || receipt.ID != byOp[op].id {
				t.Fatalf("step %d duplicate: receipt=%+v want id=%s err=%v", step, receipt, byOp[op].id, err)
			}
			nDuplicates++

		case action == 3:
			// Classify one capture, sometimes with user-removed tombstones, sometimes safe, sometimes sensitive.
			op := ops[rng.IntN(len(ops))]
			row := byOp[op]
			mode := rng.IntN(3)
			var cats []Category
			switch mode {
			case 0:
				// Safe (no categories).
			case 1:
				cats = []Category{{Name: "health"}}
			case 2:
				// Seed or re-test a user-removed category.
				if !row.removed["finance"] {
					cats = []Category{{Name: "finance", RemovedByUser: true}}
					row.removed["finance"] = true
				} else {
					// Attempt to re-add the removed category; SaveClassification must keep it removed.
					cats = []Category{{Name: "finance"}}
				}
			}
			changed, err := store.SaveClassification(ctx, scope, row.id, Classification{
				Title:      fmt.Sprintf("SafeTitle_%s", row.id),
				Action:     "keep",
				Tagged:     true,
				Categories: cats,
			}, true, nowFn())
			if err != nil {
				t.Fatalf("step %d SaveClassification: %v", step, err)
			}
			if changed {
				nClassified++
				if mode == 2 && row.removed["finance"] {
					stored, ok, err := store.GetByOperation(ctx, scope, op)
					if err != nil || !ok {
						t.Fatalf("step %d read back: ok=%v err=%v", step, ok, err)
					}
					for _, c := range stored.VisibleCategories() {
						if strings.EqualFold(c.Name, "finance") {
							t.Fatalf("step %d: user-removed finance category resurrected: %+v", step, stored.Classification.Categories)
						}
					}
					nRemovedPreserved++
				}
			}

		case action == 4:
			// Fail classification until cap.
			op := ops[rng.IntN(len(ops))]
			row := byOp[op]
			if err := store.FailClassification(ctx, scope, row.id, nowFn()); err != nil {
				t.Fatalf("step %d FailClassification: %v", step, err)
			}
			stored, _, err := store.GetByOperation(ctx, scope, op)
			if err != nil {
				t.Fatalf("step %d read: %v", step, err)
			}
			if stored.Status == StatusFailed {
				nFailedCap++
			}

		case action == 5:
			// File or fail filing a sorted capture.
			pending, err := store.PendingFilings(ctx, scope, 4)
			if err != nil {
				t.Fatalf("step %d PendingFilings: %v", step, err)
			}
			if len(pending) > 0 {
				target := pending[0]
				if rng.IntN(3) == 0 {
					if err := store.SettleFiling(ctx, scope, target.ID, nil, nowFn()); err != nil {
						t.Fatalf("step %d SettleFiling(nil): %v", step, err)
					}
					nFileFailed++
				} else {
					if err := store.SettleFiling(ctx, scope, target.ID, &FiledTo{Ref: "docs/captures-" + string(target.ID)}, nowFn()); err != nil {
						t.Fatalf("step %d SettleFiling: %v", step, err)
					}
					nFiled++
				}
			}

		case action == 6:
			// Settle a pending notice.
			notices, err := store.PendingNotices(ctx, scope, 4)
			if err != nil {
				t.Fatalf("step %d PendingNotices: %v", step, err)
			}
			if len(notices) > 0 {
				if err := store.SettleNotice(ctx, scope, notices[0].ID, rng.IntN(2) == 0); err != nil {
					t.Fatalf("step %d SettleNotice: %v", step, err)
				}
				nNoticed++
			}
		}

		// Periodically assert every read/privacy/view invariant.
		if step%10 == 0 || step == steps-1 {
			active, err := service.Active(ctx)
			if err != nil {
				t.Fatalf("step %d Active: %v", step, err)
			}
			if active.Waiting != active.New+active.Sorted+active.Failed {
				t.Fatalf("step %d status sum mismatch: %+v", step, active)
			}
			if active.Waiting != active.Sensitive+active.Safe {
				t.Fatalf("step %d privacy sum mismatch: %+v", step, active)
			}
			if active.Safe != len(active.Entries) {
				t.Fatalf("step %d safe count %d != entries %d", step, active.Safe, len(active.Entries))
			}

			brief, err := service.Brief(ctx, nowFn().Add(-briefWindow))
			if err != nil {
				t.Fatalf("step %d Brief: %v", step, err)
			}
			inboxView := renderPage(t, program, InboxPage, "en", "")
			cardView := renderPage(t, program, ActiveCard, "en", "")
			nViewsChecked += 2

			// Raw text secrets must never leak into projections for sensitive captures.
			combinedRaw, _ := json.Marshal(struct {
				Active ActiveList
				Brief  Brief
				Inbox  *wire.View
				Card   *wire.View
			}{active, brief, inboxView, cardView})
			combined := string(combinedRaw)
			for _, op := range ops {
				stored, ok, err := store.GetByOperation(ctx, scope, op)
				if err != nil || !ok {
					t.Fatalf("step %d missing %s", step, op)
				}
				if stored.Sensitive() && strings.Contains(combined, byOp[op].secret) {
					t.Fatalf("step %d sensitive capture %s leaked secret into views/brief", step, stored.ID)
				}
			}
		}
	}

	// Ensure at least one capture hits maxSortAttempts so anti-vacuity checks cover StatusFailed.
	failOp := OperationID("prop-op-failcap-01")
	failReceipt, err := service.Create(ctx, validCreate(string(failOp), "force fail cap"))
	if err != nil {
		t.Fatal(err)
	}
	for range maxSortAttempts {
		if err := store.FailClassification(ctx, scope, failReceipt.ID, nowFn()); err != nil {
			t.Fatal(err)
		}
	}
	if stored, _, err := store.GetByOperation(ctx, scope, failOp); err != nil || stored.Status != StatusFailed {
		t.Fatalf("failed cap row = %+v, err=%v", stored, err)
	}
	nFailedCap++

	// Anti-vacuity assertions: every modelled state transition and check must have executed.
	for name, count := range map[string]int{
		"created":          nCreated,
		"duplicates":       nDuplicates,
		"classified":       nClassified,
		"failedCap":        nFailedCap,
		"filed":            nFiled,
		"fileFailed":       nFileFailed,
		"noticed":          nNoticed,
		"removedPreserved": nRemovedPreserved,
		"viewsChecked":     nViewsChecked,
		"cursorConflicts":  hub.conflictInjected,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity check failed: %s count == 0", name)
		}
	}

	// Concurrent readers + writers under -race against hubRecordStore.
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for worker := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 10 {
				op := fmt.Sprintf("race-op-w%02d-i%02d", id, i)
				if _, err := service.Create(ctx, validCreate(op, fmt.Sprintf("race note %d %d", id, i))); err != nil {
					errs <- err
					return
				}
				if _, err := service.Active(ctx); err != nil {
					errs <- err
					return
				}
				if _, err := service.Brief(ctx, nowFn().Add(-briefWindow)); err != nil {
					errs <- err
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent race check error: %v", err)
	}
}

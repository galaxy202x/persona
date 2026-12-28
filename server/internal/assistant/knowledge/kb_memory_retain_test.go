package knowledge

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	memorypurge "github.com/nwverse/persona/server/internal/assistant/memorycontrols/purge"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type retainTestProvider struct {
	configured     bool
	consumer       kbwire.EventConsumer
	allow          func([]string) bool
	write          func(kbwire.DurableEvent, kbwire.RetainMaterial) error
	beforeDispatch func()
}

func (p *retainTestProvider) MemoryRetainConfigured() bool               { return p.configured }
func (p *retainTestProvider) MemoryRetainConsumer() kbwire.EventConsumer { return p.consumer }
func (p *retainTestProvider) MemoryRetainAllowed(_ context.Context, _ kbwire.EventConsumer, cats []string) (bool, error) {
	return p.allow == nil || p.allow(cats), nil
}
func (p *retainTestProvider) RetainMemorySource(_ context.Context, _ kbwire.EventConsumer, event kbwire.DurableEvent, material kbwire.RetainMaterial, reserve func() (func(), error)) error {
	if p.beforeDispatch != nil {
		p.beforeDispatch()
	}
	release, err := reserve()
	if err != nil {
		return err
	}
	release()
	return p.write(event, material)
}

func retainTestIngest(t *testing.T, e *kb.Engine, thread, id, text string, at time.Time) {
	t.Helper()
	if n, err := e.Ingest(t.Context(), kbSentSource{}, kb.SourceChat{ID: thread, Kind: "dm"}, []kb.SourceMessage{{ID: id, Text: text, SenderName: "Example", At: at}}); err != nil || n != 1 {
		t.Fatalf("ingest: %d, %v", n, err)
	}
}

func consumeRetainTest(t *testing.T, c *Component, e *kb.Engine, store *sourceEventTestStore, consumer kbwire.EventConsumer, now time.Time) (int, error) {
	t.Helper()
	return c.consumeSourceEvents(t.Context(), e, consumer, 8, func(ctx context.Context, event kbwire.DurableEvent) error {
		return c.settleMemoryRetainEvent(ctx, e, store, consumer, event, func() time.Time { return now })
	})
}

func TestMemoryRetainSkipsInvalidChatSegments(t *testing.T) {
	for _, tc := range []struct {
		name, text, reason string
		messages           int
	}{
		{"oversize day", strings.Repeat("synthetic words ", 2000), "exceeding the 1 MiB content limit", 40},
		{"invalid UTF-8", "synthetic\xfftext", "invalid UTF-8 or a NUL character", 1},
		{"NUL", "synthetic\x00text", "invalid UTF-8 or a NUL character", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, e, store, h := newSourceEventHarness(t)
			var skipped bool
			h.setLogf(func(format string, args ...any) {
				skipped = skipped || strings.Contains(fmt.Sprintf(format, args...), tc.reason)
			})
			now := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
			var msgs []kb.SourceMessage
			for i := range tc.messages {
				msgs = append(msgs, kb.SourceMessage{ID: fmt.Sprintf("msg-%d", i), Text: tc.text, SenderName: "Example", At: now.Add(time.Duration(i) * time.Millisecond)})
			}
			if n, err := e.Ingest(t.Context(), kbSentSource{}, kb.SourceChat{ID: "bad-day", Kind: "dm"}, msgs); err != nil || n != len(msgs) {
				t.Fatalf("ingest: %d, %v", n, err)
			}
			retainTestIngest(t, e, "later", "one", "later ordinary message", now)
			stream := sourceEventHead(t, e, 2)
			var sent []kbwire.RetainMaterial
			p := &retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, material kbwire.RetainMaterial) error {
				sent = append(sent, material)
				return nil
			}}
			c.BindExtensions(p)
			if n, err := consumeRetainTest(t, c, e, store, p.consumer, now); n != 2 || err != nil {
				t.Fatalf("retained %d events: %v", n, err)
			}
			pos, err := store.KBEventCheckpoint(t.Context(), stream, p.consumer)
			if err != nil || pos != 2 || len(sent) != 1 || !strings.Contains(sent[0].Content, "later ordinary message") || !skipped {
				t.Fatalf("checkpoint=%d, sends=%d, reason logged=%v, err=%v", pos, len(sent), skipped, err)
			}
		})
	}
}

func TestMemoryRetainClassificationConflictLetsNextEventThrough(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
	var sent []kbwire.RetainMaterial
	p := &retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, material kbwire.RetainMaterial) error {
		sent = append(sent, material)
		first := sent[0]
		if first.Ref.SourceID == material.Ref.SourceID && first.Ref.Day == material.Ref.Day && !slices.Equal(first.Categories, material.Categories) {
			return kbwire.ErrRetainClassifiedConflict
		}
		return nil
	}}
	c.BindExtensions(p)
	retainTestIngest(t, e, "thread", "one", "original ordinary message", now)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now); n != 1 || err != nil {
		t.Fatalf("initial retain: %d, %v", n, err)
	}
	if _, err := e.ApplyUser(kb.KindChat, kb.ChatID("example", "thread"), kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	retainTestIngest(t, e, "thread", "two", "new classified message", now.Add(time.Second))
	retainTestIngest(t, e, "later", "three", "later ordinary message", now)
	stream := sourceEventHead(t, e, 3)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now); n != 2 || err != nil {
		t.Fatalf("conflict stalled later events: %d, %v", n, err)
	}
	pos, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer)
	if err != nil || pos.Position != 3 || pos.Progress != nil || len(sent) != 3 || !slices.Equal(sent[1].Categories, []string{"health"}) ||
		!strings.Contains(sent[2].Content, "later ordinary message") {
		t.Fatalf("checkpoint=%+v, sends=%d, err=%v", pos, len(sent), err)
	}
}

// Notices (a bot's or a system chat, a one-way P3 chat) stay in the archive and never reach the primary writer, and the
// stream goes on past them. A chat the owner writes in, an untagged one, a chat's own summary and a remembered item do.
func TestMemoryRetainSkipsAutomatedFeeds(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	// Archive every fixture so the retain lane, not ingestion defaults, decides what reaches the writer.
	selection := kb.Defaults()
	for _, rule := range []string{kb.RuleOfficial, kb.RuleGroup, kb.RuleBot} {
		selection.Messages.Rules[rule] = kb.MessageRule{On: true}
	}
	e.Selection = func() *kb.Selection { return &selection }
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
	ingest := func(thread, kind, importance string, mine bool) {
		t.Helper()
		msgs := []kb.SourceMessage{{ID: thread + "-1", Text: "text of " + thread, SenderName: "Example", At: now}}
		if mine {
			msgs = append(msgs, kb.SourceMessage{ID: thread + "-2", Text: "reply in " + thread, Mine: true, At: now.Add(time.Minute)})
		}
		if n, err := e.Ingest(t.Context(), kbSentSource{}, kb.SourceChat{ID: thread, Kind: kind}, msgs); err != nil || n != len(msgs) {
			t.Fatalf("ingest %s: %d, %v", thread, n, err)
		}
		chat, ok := e.Store.Chat(kb.ChatID("example", thread))
		if !ok || chat.Mine != mine {
			t.Fatalf("chat %s: %+v", thread, chat)
		}
		chat.Importance = importance
		if err := e.Store.PutChat(chat); err != nil {
			t.Fatal(err)
		}
	}
	ingest("bot", "bot", "P1", true)
	ingest("system", "system", "", false)
	ingest("status", "dm", "P3", false)
	ingest("colleague", "dm", "P3", true)
	ingest("new-person", "dm", "", false)
	ingest("group", "group", "P3", false)
	if _, err := e.ApplyUserWithRetain(kb.KindChat, kb.ChatID("example", "status"), kb.UserUpdate{Update: kb.Update{Summary: "Summary of status."}}); err != nil {
		t.Fatal(err)
	}
	var sent []string
	p := &retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, material kbwire.RetainMaterial) error {
		sent = append(sent, material.Content)
		return nil
	}}
	c.BindExtensions(p)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now); n != 7 || err != nil {
		t.Fatalf("settled %d events: %v", n, err)
	}
	all := strings.Join(sent, "\n")
	for text, want := range map[string]bool{"text of bot": false, "reply in bot": false, "text of system": false, "text of status": false,
		"text of colleague": true, "reply in colleague": true, "text of new-person": true, "text of group": true, "Summary of status.": true} {
		if strings.Contains(all, text) != want {
			t.Errorf("%q sent %v, want %v:\n%s", text, !want, want, all)
		}
	}
	for _, thread := range []string{"bot", "system", "status"} {
		chat, ok := e.Store.Chat(kb.ChatID("example", thread))
		if !ok || chat.Messages == 0 {
			t.Errorf("%s left the archive: %+v", thread, chat)
		}
	}
}

func TestMemoryRetainRechecksClassificationAfterStaging(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
	retainTestIngest(t, e, "thread", "one", "synthetic sensitive source", now)
	retainTestIngest(t, e, "later", "two", "later ordinary message", now)
	stream := sourceEventHead(t, e, 2)
	var sent []kbwire.RetainMaterial
	p := &retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, material kbwire.RetainMaterial) error {
		sent = append(sent, material)
		return nil
	}}
	p.beforeDispatch = func() {
		p.beforeDispatch = nil
		state, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer)
		if err != nil || state.Progress == nil || state.Progress.Pending == nil || len(state.Progress.Pending.Categories) != 0 {
			t.Fatalf("fixture did not stage an ordinary request: %+v, %v", state, err)
		}
		if _, err := e.ApplyUser(kb.KindChat, kb.ChatID("example", "thread"), kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
			t.Fatal(err)
		}
	}
	c.BindExtensions(p)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now); n != 2 || err != nil {
		t.Fatalf("classified source prevented later delivery: %d, %v", n, err)
	}
	if len(sent) != 1 || !strings.Contains(sent[0].Content, "later ordinary message") {
		t.Fatalf("staged ordinary text escaped the final check: %d sends", len(sent))
	}
}

func TestMemoryRetainResumesAfterChatGainsConnector(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
	retainTestIngest(t, e, "thread", "one", "archived example", now)
	id := kb.ChatID("example", "thread")
	if _, err := e.ApplyUserWithRetain(kb.KindChat, id, kb.UserUpdate{Update: kb.Update{Summary: "An owner-written summary."}}); err != nil {
		t.Fatal(err)
	}
	sourceEventHead(t, e, 2)
	var sent []kbwire.RetainMaterial
	p := &retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, material kbwire.RetainMaterial) error {
		sent = append(sent, material)
		if len(sent)%2 == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}}
	c.BindExtensions(p)
	// Both the chat segment and its summary are staged under one connector and retried under another.
	for i, want := range []int{0, 1, 1} {
		chat, ok := e.Store.Chat(id)
		if !ok {
			t.Fatal("missing chat")
		}
		chat.Connector = fmt.Sprintf("connector-%d", i)
		if err := e.Store.PutChat(chat); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Hour)
		if n, err := consumeRetainTest(t, c, e, store, p.consumer, now); n != want || errors.Is(err, errRetainChanged) || (err == nil) != (i == 2) {
			t.Fatalf("round %d settled %d events: %v", i, n, err)
		}
	}
	if len(sent) != 4 || sent[1].Connector != "connector-1" || sent[1].Content != sent[0].Content || sent[3].Connector != "connector-2" || sent[3].Content != sent[2].Content {
		t.Fatalf("staged requests changed on retry: %+v", sent)
	}
}

func TestMemoryRetainPurgeCapturesChatScopeBeforeDeleting(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	ctx := t.Context()
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
	retainTestIngest(t, e, "thread", "one", "archived example", now)
	retainTestIngest(t, e, "thread", "two", "revised example", now.Add(time.Second))
	stream := sourceEventHead(t, e, 2)
	p := &retainTestProvider{configured: true, consumer: "writer", write: func(kbwire.DurableEvent, kbwire.RetainMaterial) error { return nil }}
	c.BindExtensions(p)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now); n != 2 || err != nil {
		t.Fatalf("initial retain: %d, %v", n, err)
	}
	st := memorypurge.StoreOf(store)
	if _, err := memorypurge.Accept(ctx, st, "forget-example", assistantwire.PurgeSelector{Source: "example"}, nil); err != nil {
		t.Fatal(err)
	}
	if counts, err := c.forgetWithIntent(ctx, assistantwire.KBForget{Source: "example", PurgeID: "forget-example"}); err != nil || counts.Chats != 1 {
		t.Fatalf("archive forget: %+v, %v", counts, err)
	}
	ledger, err := memorypurge.Load(ctx, st)
	intent := ledger.Intents["forget-example"]
	if err != nil || !intent.ArchiveDone || intent.ArchiveScope == nil || len(intent.ArchiveScope.Chats) != 1 {
		t.Fatalf("lost source coordinates: %+v, %v", intent, err)
	}
	chatID := kb.ChatID("example", "thread")
	if _, ok := e.Store.Chat(chatID); ok {
		t.Fatal("forgotten chat was still in the archive")
	}
	got, err := store.KBRetainPurgeCandidates(ctx, p.consumer, []string{chatID})
	if err != nil || len(got) != 1 || got[0].RetainPurgeChat != intent.ArchiveScope.Chats[0] || got[0].StreamID != stream || got[0].Revision != 2 {
		t.Fatalf("expected only the newest revision of the selected segment: %+v, %v", got, err)
	}
}

func TestMemoryRetainBindsOptionalProviders(t *testing.T) {
	c := &Component{controls: toolUI{}}
	host := &struct {
		HistoryProvider
		MemoryRetainer
	}{}
	c.BindExtensions(host)
	if c.historyHost == nil || c.memoryRetainer != host {
		t.Fatal("extension binding lost a provider")
	}
	c.BindExtensions(nil)
	if c.historyHost != nil || c.memoryRetainer != nil {
		t.Fatal("extension removal left a provider bound")
	}
}

func TestMemoryRetainLaneRemainsIndependentUnderHeavyCap(t *testing.T) {
	c := &Component{}
	c.BindExtensions(&retainTestProvider{configured: true})
	lanes := c.LaneSet(&Rounds{})
	lanes.startDueAdmitted(func() bool { return true }, func(*Lane, int) bool { return false }, func(*Lane) {})
	for _, name := range []string{"source-events", "memory-retain"} {
		if !slices.ContainsFunc(lanes.lanes, func(l *Lane) bool {
			return l.name == name && !l.heavy && l.running
		}) {
			t.Errorf("%s did not start independently of the heavy lane cap", name)
		}
	}
	if !slices.ContainsFunc(lanes.lanes, func(l *Lane) bool {
		return l.name == "archive" && l.heavy && l.due && !l.running
	}) {
		t.Error("deferred archive work was not retained")
	}
	for countRunning(lanes) > 0 {
		waitEnded(t, lanes)
	}
}

func TestMemoryRetainDisabledHasNoLaneOrCheckpoint(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	p := &retainTestProvider{consumer: "writer", write: func(kbwire.DurableEvent, kbwire.RetainMaterial) error {
		t.Fatal("disabled writer called")
		return nil
	}}
	c.BindExtensions(p)
	if slices.ContainsFunc(c.LaneSet(&Rounds{}).lanes, func(l *Lane) bool {
		return l.name == "memory-retain" || l.name == "source-events" || l.name == "memory-receipts"
	}) {
		t.Fatal("disabled retain scheduled a lane")
	}
	retainTestIngest(t, e, "thread", "one", "first synthetic message", time.Now().UTC())
	stream := sourceEventHead(t, e, 1)
	c.RunLane(t.Context(), e, c.sourceEventsLane())
	if state, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer); err != nil || state.Version != 0 || state.Position != 0 || state.Progress != nil {
		t.Fatalf("disabled retain changed checkpoint: %+v, %v", state, err)
	}
}

func TestMemoryRetainRetrySurvivesRestartAndNewArchiveRevision(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	now := time.Now().UTC()
	var delivered []kbwire.RetainMaterial
	var events []kbwire.DurableEvent
	p := &retainTestProvider{configured: true, consumer: "writer", write: func(event kbwire.DurableEvent, material kbwire.RetainMaterial) error {
		events = append(events, event)
		delivered = append(delivered, material)
		if len(delivered) == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}}
	c.BindExtensions(p)
	if n, err := e.Ingest(t.Context(), kbSentSource{}, kb.SourceChat{ID: "thread", Kind: "dm"}, []kb.SourceMessage{
		{ID: "one", Text: "first synthetic message", SenderName: "Example", At: now.Add(-2 * time.Second)},
		{ID: "three", Text: "third synthetic message", SenderName: "Example", At: now},
	}); err != nil || n != 2 {
		t.Fatalf("initial archive: %d, %v", n, err)
	}
	stream := sourceEventHead(t, e, 1)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now); n != 0 || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("first delivery: %d, %v", n, err)
	}
	state, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer)
	if err != nil || state.Position != 0 || state.Progress == nil || state.Progress.Pending == nil || state.Progress.Attempts != 1 || !state.Progress.RetryAt.Equal(now.Add(time.Minute)) {
		t.Fatalf("lost pending checkpoint: %+v, %v", state, err)
	}
	var stored string
	if err := store.TransactionContext(t.Context(), func(ctx context.Context, tx pgx.Tx) error {
		return tx.QueryRow(ctx, `SELECT retain_progress::text FROM kb_event_checkpoints WHERE stream_id=$1 AND consumer=$2`, stream, p.consumer).Scan(&stored)
	}); err != nil || strings.Contains(stored, "synthetic message") || !strings.Contains(stored, "line_digests") {
		t.Fatalf("checkpoint did not retain references only: %v", err)
	}
	// New archive commits continue while the external writer is unavailable.
	retainTestIngest(t, e, "thread", "two", "second synthetic message", now.Add(-time.Second))
	sourceEventHead(t, e, 2)
	c.Close()
	e = kbEng(t, c)
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now.Add(time.Second)); n != 0 || !errors.Is(err, errRetainBackoff) || len(delivered) != 1 {
		t.Fatalf("early retry: %d, %v, calls=%d", n, err, len(delivered))
	}
	// A lost checkpoint acknowledgement must not replay already settled segments.
	store.failAck = true
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now.Add(time.Minute)); n != 0 || err == nil || len(delivered) != 2 {
		t.Fatalf("lost acknowledgement: %d, %v, calls=%d", n, err, len(delivered))
	}
	store.failAck = false
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now.Add(time.Minute)); n != 2 || err != nil || len(delivered) != 3 {
		t.Fatalf("resume: %d, %v, calls=%d", n, err, len(delivered))
	}
	if !reflect.DeepEqual(delivered[0], delivered[1]) || events[0].EventID != events[1].EventID || events[2].Position <= events[1].Position ||
		!strings.Contains(delivered[2].Content, "second synthetic message") || delivered[2].Ref.SourceID != delivered[0].Ref.SourceID {
		t.Fatal("retry changed the prepared revision or skipped the new archive commit")
	}
	if state, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer); err != nil || state.Position != 2 || state.Progress != nil {
		t.Fatalf("settled checkpoint: %+v, %v", state, err)
	}
	if state, err := store.KBRetainCheckpoint(t.Context(), stream, "another-writer"); err != nil || state.Position != 0 {
		t.Fatalf("unrelated writer checkpoint changed: %+v, %v", state, err)
	}
}

func TestMemoryRetainReconstructsOnlyStillRetainedLines(t *testing.T) {
	const original = "first line\nlast line\nfirst line\n"
	ref := kbwire.DurableSourceRef{Day: "2026-01-01", Digest: fmt.Sprintf("%x", sha256.Sum256([]byte(original)))}
	pending := pendingRetainMaterial(kbwire.RetainMaterial{Ref: ref, Content: original})
	got, ok, err := recoverRetainContent(pending, []byte("first line\nlate arrival\nlast line\nfirst line\n"))
	if err != nil || !ok || got != original {
		t.Fatalf("reordered revision: %q %t %v", got, ok, err)
	}
	if _, ok, err := recoverRetainContent(pending, []byte("first line\nlast line\n")); err != nil || ok {
		t.Fatalf("removed duplicate line was replayable: %t %v", ok, err)
	}
}

func TestMemoryRetainLaneRejectsUnauthorizedSourceAndClearsPurgedPending(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	now := time.Now().UTC()
	var delivered []kbwire.RetainMaterial
	p := &retainTestProvider{configured: true, consumer: "writer", allow: func(cats []string) bool {
		return len(cats) == 0
	}, write: func(_ kbwire.DurableEvent, material kbwire.RetainMaterial) error {
		delivered = append(delivered, material)
		return context.DeadlineExceeded
	}}
	c.BindExtensions(p)
	retainTestIngest(t, e, "sensitive", "one", "synthetic restricted message", now)
	if _, err := e.ApplyUser(kb.KindChat, kb.ChatID("example", "sensitive"), kb.UserUpdate{SensitiveCategories: []string{"health"}}); err != nil {
		t.Fatal(err)
	}
	retainTestIngest(t, e, "ordinary", "two", "synthetic ordinary message", now)
	stream := sourceEventHead(t, e, 2)
	// Use the lane selected by the ordinary scheduler, including its policy fence.
	for _, lane := range c.LaneSet(&Rounds{}).lanes {
		if lane.name == "memory-retain" {
			c.RunLane(t.Context(), e, lane)
		}
	}
	state, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer)
	if err != nil || state.Position != 1 || state.Progress == nil || state.Progress.Pending == nil || len(delivered) != 1 || !strings.Contains(delivered[0].Content, "synthetic ordinary message") || delivered[0].Categories == nil {
		t.Fatalf("authorization or pending state: checkpoint=%+v, calls=%d, err=%v", state, len(delivered), err)
	}
	// Deletion must also erase a pending payload of a disabled consumer.
	p.configured = false
	if counts, err := c.Forget(t.Context(), "example"); err != nil || counts.Chats != 2 {
		t.Fatalf("purge: %+v, %v", counts, err)
	}
	if state, err := store.KBRetainCheckpoint(t.Context(), stream, p.consumer); err != nil || state.Position != 1 || state.Progress != nil {
		t.Fatalf("purge left pending payload: %+v, %v", state, err)
	}
	if err := store.SaveKBRetainProgress(t.Context(), stream, p.consumer, state, *state.Progress); !errors.Is(err, kbwire.ErrSourceEventGap) {
		t.Fatalf("a retired worker resurrected pending material: %v", err)
	}
	p.configured = true
	p.allow = nil
	if n, err := consumeRetainTest(t, c, e, store, p.consumer, now.Add(2*time.Minute)); err != nil || n != 1 || len(delivered) != 1 {
		t.Fatalf("purged source replay: %d, %v, calls=%d", n, err, len(delivered))
	}
	if cp, err := store.KBEventCheckpoint(t.Context(), stream, p.consumer); err != nil || cp != 2 {
		t.Fatalf("purged source settlement: %d, %v", cp, err)
	}
}

func TestMemoryRetainRepliedStatusDay(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	now := time.Now().UTC().Truncate(24 * time.Hour).Add(time.Hour)
	const report = "Post-deploy health check revision 123abc456 failures=12"
	msgs := []kb.SourceMessage{{ID: "one", Text: report, SenderName: "Example", At: now}, {ID: "two", Text: "thanks", Mine: true, At: now.Add(time.Minute)}}
	if n, err := e.Ingest(t.Context(), kbSentSource{}, kb.SourceChat{ID: "notices", Kind: "dm"}, msgs); n != 2 || err != nil {
		t.Fatal(n, err)
	}
	retainTestIngest(t, e, "normal", "one", "Review revision 123abc456 failures=12", now)
	var sent []string
	p := &retainTestProvider{configured: true, consumer: "writer", write: func(_ kbwire.DurableEvent, m kbwire.RetainMaterial) error { sent = append(sent, m.Content); return nil }}
	c.BindExtensions(p)
	if _, err := consumeRetainTest(t, c, e, store, p.consumer, now); err != nil {
		t.Fatal(err)
	}
	if all := strings.Join(sent, " "); strings.Contains(all, report) || !strings.Contains(all, "Review revision") {
		t.Fatal("incorrect status filtering")
	}
}

type submittedProvider struct {
	*retainTestProvider
	polls int
}

func (p *submittedProvider) PollMemoryRetain(_ context.Context, _ kbwire.EventConsumer, r kbwire.RetainSubmitted) (string, error) {
	p.polls++
	if r.Provider == "" {
		return "", errors.New("missing task")
	}
	return "complete", nil
}
func TestRetainSubmittedCheckpointsBeforePolling(t *testing.T) {
	c, e, store, _ := newSourceEventHarness(t)
	now := time.Now().UTC()
	sent := 0
	p := &submittedProvider{retainTestProvider: &retainTestProvider{configured: true, consumer: "writer", write: func(event kbwire.DurableEvent, m kbwire.RetainMaterial) error {
		sent++
		if event.Position == 1 && m.Context != "Document: Project" || event.Position == 2 && m.Context != "Document" {
			t.Fatalf("unexpected context for visibility: %q", m.Context)
		}
		if m.SharedWithWorkers != (event.Position == 2) {
			t.Fatalf("wrong visibility for position %d", event.Position)
		}
		return &kbwire.RetainSubmitted{Operation: string(event.EventID), Provider: fmt.Sprint(sent), Shared: m.SharedWithWorkers}
	}}}
	c.BindExtensions(p)
	for i := range 2 {
		tags := kb.RememberTags
		if i == 1 {
			tags = []string{kb.RememberTag, kb.WorkerShareTag}
		}
		id := fmt.Sprintf("remember-test-%d", i)
		if _, err := e.PutUserDoc(kb.DocWrite{ID: kbwire.DocID(id), Title: "Project", Body: "Use metric units", Tags: tags}, now); err != nil {
			t.Fatal(err)
		}
		if err := e.PublishRemember(id); err != nil {
			t.Fatal(err)
		}
	}
	n, err := consumeRetainTest(t, c, e, store, p.consumer, now)
	if err != nil || n != 2 || sent != 2 || p.polls != 0 {
		t.Fatalf("delivered=%d submitted=%d polls=%d err=%v", n, sent, p.polls, err)
	}
	var q receiptQueue
	if _, err = store.Setting(t.Context(), receiptsKey(p.consumer), &q); err != nil || len(q) != 2 {
		t.Fatalf("queue=%v %v", q, err)
	}
	for _, s := range q {
		if s.Context == "" {
			t.Fatal("missing retry context")
		}
	}
	c.memoryReceiptsLane().run(t.Context(), e)
	q = nil
	if _, err = store.Setting(t.Context(), receiptsKey(p.consumer), &q); err != nil || len(q) != 0 || p.polls != 2 {
		t.Fatalf("remaining=%d polls=%d err=%v", len(q), p.polls, err)
	}
}

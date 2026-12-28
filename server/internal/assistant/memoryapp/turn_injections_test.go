package memoryapp

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/proto"
)

type fakeTurnMemoryStore struct {
	records     []proto.TurnMemoryRecord
	listCalls   int
	upsertCalls int
}

func (s *fakeTurnMemoryStore) UpsertTurnMemoryInjection(_ context.Context, rec proto.TurnMemoryRecord) error {
	s.upsertCalls++
	if rec.ClientMsgID != "" {
		for i := range s.records {
			if s.records[i].ConversationID == rec.ConversationID && s.records[i].ClientMsgID == rec.ClientMsgID {
				s.records[i] = rec
				return nil
			}
		}
	}
	s.records = append(s.records, rec)
	return nil
}

func (s *fakeTurnMemoryStore) ListTurnMemoryInjections(_ context.Context, conversationID string, _ int) ([]proto.TurnMemoryRecord, error) {
	s.listCalls++
	var out []proto.TurnMemoryRecord
	for _, r := range s.records {
		if r.ConversationID.String() == conversationID {
			out = append(out, r)
		}
	}
	return out, nil
}

func TestClassifyAndSanitizeTurnMemoryInjections(t *testing.T) {
	local, ok, _ := FromWire(wire.MemoryEntry{ID: "kb-1", Text: "Use pnpm for web builds", SourceRef: "chats/c1/summary.md", Layer: "fact", Status: "active"})
	if !ok {
		t.Fatal("FromWire local failed")
	}
	local = local.AtSource("archive", true, true)

	proj, ok, _ := FromWire(wire.MemoryEntry{ID: "pr-1", Text: "Deploy window is Tuesday 10:00", SourceRef: "projects/alpha/memory.jsonl", Layer: "fact", Status: "active"})
	if !ok {
		t.Fatal("FromWire project failed")
	}
	proj = proj.AtSource("archive", true, true).WithVerifiedWorkerShare()

	ext, ok, _ := FromWire(wire.MemoryEntry{ID: "hs-1", Text: "Prefers concise release notes machine_id=box-42 session_id=s-99", SourceRef: "projects/alpha/summary.md", Layer: "fact", Status: "active"})
	if !ok {
		t.Fatal("FromWire extension memory failed")
	}
	ext = ext.AtSource("hindsight-memory", true, true)

	secret, ok, _ := FromWire(wire.MemoryEntry{ID: "sec-1", Text: "Authorization: Bearer supersecretvalue123456", SourceRef: "chats/c1/summary.md", Layer: "fact", Status: "active"})
	if !ok {
		t.Fatal("FromWire secret failed")
	}
	secret = secret.AtSource("archive", true, true)

	section, sent, injected := MainFactsWithInjections([]Entry{local, proj, ext}, "en", memrecall.NewTurnDedup(), strings.ToLower)
	if section == "" || len(sent) != 3 {
		t.Fatalf("MainFactsWithInjections section=%q sent=%d", section, len(sent))
	}
	if len(injected) != 3 {
		t.Fatalf("got %d injected summaries, want 3: %+v", len(injected), injected)
	}
	if injected[0].Source != proto.MemoryInjectionSourceLocalKB || injected[0].Summary != "Use pnpm for web builds" {
		t.Fatalf("injected[0] = %+v", injected[0])
	}
	if injected[1].Source != proto.MemoryInjectionSourceProjectShared || injected[1].Summary != "Deploy window is Tuesday 10:00" {
		t.Fatalf("injected[1] = %+v", injected[1])
	}
	if injected[2].Source != proto.MemoryInjectionSourceExtension {
		t.Fatalf("injected[2].Source = %q, want extension", injected[2].Source)
	}
	if strings.Contains(injected[2].Summary, "machine_id") || strings.Contains(injected[2].Summary, "session_id") {
		t.Fatalf("internal IDs leaked into summary: %q", injected[2].Summary)
	}
	_, _, secretInjected := MainFactsWithInjections([]Entry{secret}, "en", memrecall.NewTurnDedup(), strings.ToLower)
	if len(secretInjected) != 0 {
		t.Fatalf("secret entry leaked into injected UI summaries: %+v", secretInjected)
	}
	if got := SanitizeTurnMemorySummary("prefix <persona-context>hidden</persona-context> visible " + strings.Repeat("字", 240)); strings.Contains(got, "hidden") || len([]rune(got)) > turnMemorySummaryMaxRunes {
		t.Fatalf("SanitizeTurnMemorySummary failed strip/clip: len=%d text=%q", len([]rune(got)), got)
	}
}

func TestClassifyInjectionSourceNeutralExtensionLabel(t *testing.T) {
	fromWire := func(source, ref string) Entry {
		e, ok, _ := FromWire(wire.MemoryEntry{ID: "mem-" + source, Text: "fact text", SourceRef: ref, Layer: "fact", Status: "active"})
		if !ok {
			t.Fatalf("FromWire %s failed", source)
		}
		return e.AtSource(source, true, true)
	}
	// Two independent memory plugins share the same neutral value.
	for _, source := range []string{"hindsight-memory", "enkeep-memory", "memos"} {
		if got := ClassifyInjectionSource(fromWire(source, "external:notes/1.md")); got != proto.MemoryInjectionSourceExtension {
			t.Fatalf("%s source = %q, want extension", source, got)
		}
	}
	for _, ref := range []string{"projects/alpha/memory.jsonl", "project/alpha/summary.md", "projects/alpha/chats/log.md", "shared:unverified"} {
		if got := ClassifyInjectionSource(fromWire("archive", ref)); got != proto.MemoryInjectionSourceLocalKB {
			t.Fatalf("unverified %q source = %q, want local_kb", ref, got)
		}
	}
	for _, source := range []string{"archive", "local", "kb", "local_kb", ""} {
		if got := ClassifyInjectionSource(fromWire(source, "chats/c1/summary.md")); got != proto.MemoryInjectionSourceLocalKB {
			t.Fatalf("local source %q = %q, want local_kb", source, got)
		}
	}
}

func TestOverlayTurnMemoryInjectionsToggleAndMatching(t *testing.T) {
	ctx := context.Background()
	st := &fakeTurnMemoryStore{}
	now := time.Now().UTC().Truncate(time.Second)

	mem1 := []proto.TurnMemoryInjection{{Summary: "Release checklist", Source: proto.MemoryInjectionSourceProjectShared}}
	// Records written before the neutral source label keep the old hindsight value.
	mem2 := []proto.TurnMemoryInjection{{Summary: "Prefers dark mode", Source: proto.MemoryInjectionSource("hindsight")}}

	RecordTurnMemoryInjection(ctx, st, "conv-root", "m1", "s1", "client-1", "check release status", mem1, nil)
	if err := st.UpsertTurnMemoryInjection(ctx, proto.TurnMemoryRecord{
		ConversationID: "conv-root",
		MachineID:      "m1",
		SessionID:      "s1",
		QueryHash:      TurnQueryHash("what theme do I use"),
		DeliveredAt:    now,
		Items:          mem2,
	}); err != nil {
		t.Fatal(err)
	}

	reqRaw := json.RawMessage(`{"session_id":"s1"}`)
	respRaw, _ := json.Marshal(map[string]any{
		"items": []proto.Item{
			{ID: "u1#0", Seq: 1, TS: now.Add(-5 * time.Minute), Role: "user", Kind: proto.KindText, ClientMsgID: "client-1", Text: "check release status"},
			{ID: "a1#0", Seq: 2, TS: now.Add(-5 * time.Minute), Role: "assistant", Kind: proto.KindText, Text: "Here is the checklist."},
			{ID: "u2#0", Seq: 3, TS: now.Add(5 * time.Second), Role: "user", Kind: proto.KindText, Text: "<persona-context>\nsnapshot\n</persona-context>\nwhat theme do I use"},
			{ID: "u3#0", Seq: 4, TS: now.Add(10 * time.Second), Role: "user", Kind: proto.KindText, Text: "automated", Injected: &proto.Injected{Kind: proto.InjectedFollowup}},
		},
	})

	// Disabled switch: zero DB reads and exact passthrough.
	disabledOut := OverlayTurnMemoryInjections(ctx, st, false, "conv-root", reqRaw, respRaw)
	if st.listCalls != 0 || string(disabledOut) != string(respRaw) {
		t.Fatalf("disabled overlay read DB (%d) or mutated payload", st.listCalls)
	}

	// Enabled switch: attaches exact client_msg_id match and fallback query-hash match, skips injected turns.
	enabledOut := OverlayTurnMemoryInjections(ctx, st, true, "conv-root", reqRaw, respRaw)
	var doc struct {
		Items []proto.Item `json:"items"`
	}
	if err := json.Unmarshal(enabledOut, &doc); err != nil {
		t.Fatal(err)
	}
	if len(doc.Items[0].MemoryInjections) != 1 || doc.Items[0].MemoryInjections[0] != mem1[0] {
		t.Fatalf("u1 memory_injections = %+v, want %+v", doc.Items[0].MemoryInjections, mem1)
	}
	if len(doc.Items[1].MemoryInjections) != 0 {
		t.Fatalf("assistant item unexpectedly annotated: %+v", doc.Items[1].MemoryInjections)
	}
	if len(doc.Items[2].MemoryInjections) != 1 || doc.Items[2].MemoryInjections[0] != mem2[0] {
		t.Fatalf("u2 fallback memory_injections = %+v, want %+v", doc.Items[2].MemoryInjections, mem2)
	}
	if len(doc.Items[3].MemoryInjections) != 0 {
		t.Fatalf("injected turn unexpectedly annotated: %+v", doc.Items[3].MemoryInjections)
	}
}

func TestTurnMemorySnapshotWireAndOwnership(t *testing.T) {
	const raw = `{"client_msg_id":"send-1","memory_injections":[{"summary":"Release checklist","source":"project_shared"}]}`
	var item proto.Item
	if err := json.Unmarshal([]byte(raw), &item); err != nil {
		t.Fatal(err)
	}
	retained := item.MemoryInjections.Clone()
	if len(retained) != 1 || item.ClientMsgID != "send-1" {
		t.Fatal("turn metadata was not decoded")
	}
	item.MemoryInjections[0].Summary = "changed"
	if retained[0].Summary != "Release checklist" {
		t.Fatal("retained snapshot aliases the answer")
	}
	data, err := json.Marshal(retained)
	if err != nil || string(data) != `[{"summary":"Release checklist","source":"project_shared"}]` {
		t.Fatalf("wire array changed: %s, %v", data, err)
	}
}

package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

type activeQueryTestStore struct {
	*recallTestStore
	mu         sync.Mutex
	deliveries []struct {
		extID   string
		entries []string
		row     proto.AssistantMemoryDelivery
	}
}

func (s *activeQueryTestStore) AppendAssistantEntry(_ context.Context, e proto.AssistantEntry) (proto.AssistantEntry, error) {
	return e, nil
}

func (s *activeQueryTestStore) ListAssistantEntries(context.Context, proto.AssistantEntriesParams, bool) (proto.AssistantEntriesResult, error) {
	return proto.AssistantEntriesResult{}, nil
}

func (s *activeQueryTestStore) AssistantEntry(context.Context, string) (proto.AssistantEntry, error) {
	return proto.AssistantEntry{}, nil
}

func (s *activeQueryTestStore) InsertAssistantMemoryDelivery(_ context.Context, extensionID string, entryIDs []string, row proto.AssistantMemoryDelivery) error {
	s.mu.Lock()
	s.deliveries = append(s.deliveries, struct {
		extID   string
		entries []string
		row     proto.AssistantMemoryDelivery
	}{extensionID, append([]string(nil), entryIDs...), row})
	s.mu.Unlock()
	return nil
}

func (s *activeQueryTestStore) ListAssistantMemoryDeliveries(context.Context, string, proto.AssistantMemoryDeliveriesParams) ([]proto.AssistantMemoryDelivery, error) {
	return nil, nil
}

func (s *activeQueryTestStore) DeleteAssistantMemoryDeliveriesBefore(context.Context, time.Time) error {
	return nil
}

func (s *activeQueryTestStore) deliveryRecords() []struct {
	extID   string
	entries []string
	row     proto.AssistantMemoryDelivery
} {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]struct {
		extID   string
		entries []string
		row     proto.AssistantMemoryDelivery
	}, len(s.deliveries))
	copy(out, s.deliveries)
	return out
}

func (s *activeQueryTestStore) resetDeliveries() {
	s.mu.Lock()
	s.deliveries = nil
	s.mu.Unlock()
}

type activeQueryTestExtensions struct {
	*recallTestExtensions
	extMu     sync.Mutex
	extID     string
	readCalls int
}

func (e *activeQueryTestExtensions) MemorySourceReads(ctx context.Context, b extmgr.MemoryReadBounds) []extmgr.MemorySourceRead {
	e.extMu.Lock()
	e.readCalls++
	e.extMu.Unlock()
	return e.recallTestExtensions.MemorySourceReads(ctx, b)
}

func (e *activeQueryTestExtensions) MemoryRecallWithProvider(ctx context.Context, provider string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, string, error) {
	res, err := e.recallTestExtensions.MemoryRecall(ctx, provider, p)
	if err != nil {
		return wire.MemoryRecallResult{}, "", err
	}
	return res, e.extID, nil
}

func (e *activeQueryTestExtensions) snapshotReadCalls() int {
	e.extMu.Lock()
	defer e.extMu.Unlock()
	return e.readCalls
}

func decodeDecisionsQueryResult(t *testing.T, res proto.ToolResult) (ids []string, omitted string) {
	t.Helper()
	if res.IsError || len(res.Content) == 0 {
		t.Fatalf("unexpected ToolResult: %+v", res)
	}
	var out struct {
		Memory []struct {
			ID   string `json:"id"`
			Text string `json:"text"`
		} `json:"memory"`
		MemoryOmitted string `json:"memory_omitted"`
	}
	if err := json.Unmarshal([]byte(res.Content[0].Text), &out); err != nil {
		t.Fatalf("unmarshal decisions_query output %q: %v", res.Content[0].Text, err)
	}
	for _, m := range out.Memory {
		ids = append(ids, strings.TrimPrefix(m.ID, "memory-extension:"))
	}
	return ids, out.MemoryOmitted
}

func TestDecisionsQueryActiveMemoryRecallEndToEnd(t *testing.T) {
	ctx := t.Context()
	mem := &platformtest.MemStore{}
	if err := mem.PutSetting(ctx, settings.ProfileKey, map[string]any{
		"main":                 "qa-main",
		"memory_applicability": true,
	}); err != nil {
		t.Fatal(err)
	}
	makeKindCfg := func(domain string, projects ...string) []byte {
		t.Helper()
		b, err := json.Marshal(assistantwire.TrackKindConfig{
			Schema:            assistantwire.TrackKindSchema,
			Template:          "space",
			Context:           "track",
			Domain:            domain,
			Projects:          projects,
			Assembly:          "track",
			Supervision:       "none",
			DefaultCategories: []string{},
			TagFocus:          []string{},
			Rhythms:           []assistantwire.TrackRhythm{},
			Attention:         assistantwire.TrackAttention{PushCap: assistantwire.LevelP0, DeepDefault: "quick", EnterMode: "none"},
			Usage:             []assistantwire.TrackUsageRule{},
			Channels:          []string{},
		})
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	st := &activeQueryTestStore{
		recallTestStore: &recallTestStore{
			MemStore: mem,
			kinds: []db.TrackKind{
				{Slug: "work-kind", Title: "Work", Config: makeKindCfg("work", "ops-core"), Revision: 1},
				{Slug: "life-kind", Title: "Life", Config: makeKindCfg("life"), Revision: 1},
				{Slug: "health-kind", Title: "Health", Config: makeKindCfg("health"), Revision: 1},
			},
			tracks: []db.Track{
				{Slug: "ops-space", Kind: "work-kind", Title: "Ops", Template: "space"},
				{Slug: "life", Kind: "life-kind", Title: "Life", Template: "space"},
				{Slug: "health", Kind: "health-kind", Title: "Health", Template: "space"},
			},
			spaces: map[string]string{
				"qa-work":   "ops-space",
				"qa-life":   "life",
				"qa-health": "health",
			},
		},
	}

	ext := &activeQueryTestExtensions{
		extID: "qa-memory-ext-id",
		recallTestExtensions: &recallTestExtensions{
			reads: []extmgr.MemorySourceRead{{
				Extension: "qa-memory-ext-id",
				Name:      "QA Memory Display Name",
				Pages: []wire.MemoryEntriesResult{{
					Tagged: true,
					Entries: []wire.MemoryEntry{
						{ID: "stand-1", Text: "qa: always verify rollback plan", Standing: true, Status: "active", Rank: 900},
						{ID: "legacy-only", Text: "qa: legacy channel fallback item", Status: "active", Rank: 800, Subjects: []string{"deploy"}},
					},
				}},
			}},
		},
	}

	svc := assistant.New(assistant.Options{
		ID:      "assistant",
		Hub:     &recallTestHub{},
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    func(string, ...any) {},
	})
	svc.SetExtensions(ext)

	callQuery := func(session, args string) ([]string, string) {
		t.Helper()
		res := svc.Tool(ctx, assistant.ToolCall{
			Name:      "decisions_query",
			Arguments: json.RawMessage(args),
			MachineID: "qa-machine",
			SessionID: session,
		})
		return decodeDecisionsQueryResult(t, res)
	}

	t.Run("kill switch defaults to PERSONA_MEMORY_RECALL and supports explicit override", func(t *testing.T) {
		ext.resetCalls()
		ext.mu.Lock()
		ext.handle = func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "sw-1", Text: "switch check item", Status: wire.MemoryRecallItemStatusActive},
				},
			}, nil
		}
		ext.mu.Unlock()

		// Both unset -> disabled (recall_unsupported), zero RPC, no fallback to legacy.
		t.Setenv(memrecall.EnvMemoryRecall, "")
		t.Setenv(memrecall.EnvMemoryActiveRecall, "")
		if ids, omitted := callQuery("qa-main", `{"query":"deploy"}`); len(ids) != 0 || omitted != memrecall.ActiveRecallOmittedUnsupported || len(ext.snapshotCalls()) != 0 {
			t.Fatalf("both unset = ids=%v omitted=%q calls=%d", ids, omitted, len(ext.snapshotCalls()))
		}

		// Master on + active explicit 0/false -> kill-switched immediately, zero RPC.
		t.Setenv(memrecall.EnvMemoryRecall, "1")
		for _, off := range []string{"0", "false"} {
			t.Setenv(memrecall.EnvMemoryActiveRecall, off)
			if ids, omitted := callQuery("qa-main", `{"query":"deploy"}`); len(ids) != 0 || omitted != memrecall.ActiveRecallOmittedUnsupported || len(ext.snapshotCalls()) != 0 {
				t.Fatalf("active=%q kill switch = ids=%v omitted=%q calls=%d", off, ids, omitted, len(ext.snapshotCalls()))
			}
		}

		// Master off + active explicit 1 -> enabled on cold cache without triggering memory.entries read;
		// JournalMemory must attribute the authenticated extension ID (never the display name).
		st.resetDeliveries()
		t.Setenv(memrecall.EnvMemoryRecall, "0")
		t.Setenv(memrecall.EnvMemoryActiveRecall, "1")
		ids, omitted := callQuery("qa-main", `{"query":"switch check"}`)
		if omitted != "" || !slices.Equal(ids, []string{"sw-1"}) {
			t.Fatalf("cold-cache explicit on = ids=%v omitted=%q", ids, omitted)
		}
		if gotReads := ext.snapshotReadCalls(); gotReads != 0 {
			t.Fatalf("cold-cache active recall unexpectedly triggered %d memory.entries reads", gotReads)
		}
		recs := st.deliveryRecords()
		if len(recs) != 1 || recs[0].extID != "qa-memory-ext-id" || !slices.Equal(recs[0].entries, []string{"sw-1"}) {
			t.Fatalf("cold-cache journal records = %+v, want extID=qa-memory-ext-id entries=[sw-1]", recs)
		}

		// Master on + active unset -> follows master on.
		t.Setenv(memrecall.EnvMemoryRecall, "1")
		t.Setenv(memrecall.EnvMemoryActiveRecall, "")
		ext.mu.Lock()
		ext.handle = func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "sw-2", Text: "follow master item", Status: wire.MemoryRecallItemStatusActive},
				},
			}, nil
		}
		ext.mu.Unlock()
		if ids, omitted := callQuery("qa-main", `{"query":"follow master"}`); omitted != "" || !slices.Equal(ids, []string{"sw-2"}) {
			t.Fatalf("follow master on = ids=%v omitted=%q", ids, omitted)
		}
	})

	// Enable active recall for the remaining behavioral subtests.
	t.Setenv(memrecall.EnvMemoryActiveRecall, "1")

	// Warm the memory extension batch cache via the legacy no-query path and verify
	// omitting query keeps the legacy batch behavior intact.
	if legacyIDs, legacyOmitted := callQuery("qa-main", `{"tag":"deploy"}`); legacyOmitted != "" || !slices.Contains(legacyIDs, "legacy-only") {
		t.Fatalf("legacy no-query warmup = ids=%v omitted=%q, want legacy-only", legacyIDs, legacyOmitted)
	}

	t.Run("work space enforces bound project isolation and isolates life and health", func(t *testing.T) {
		st.resetDeliveries()
		ext.resetCalls()
		ext.mu.Lock()
		ext.handle = func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "h-1", Text: "health secret", Domain: wire.MemoryBriefDomainHealth, Status: wire.MemoryRecallItemStatusActive},
					{ID: "h-sub", Text: "health track subject", Domain: wire.MemoryBriefDomainGeneral, Subjects: []string{"track:health"}, Status: wire.MemoryRecallItemStatusActive},
					{ID: "l-1", Text: "life note", Domain: wire.MemoryBriefDomainLife, Status: wire.MemoryRecallItemStatusActive},
					{ID: "p-orig", Text: "private origin note", Domain: wire.MemoryBriefDomainGeneral, OriginSpace: "private", Status: wire.MemoryRecallItemStatusActive},
					{ID: "w-1", Text: "ops rollout rule one", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive},
					{ID: "w-2", Text: "ops rollout rule two", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive},
					{ID: "w-3", Text: "ops rollout rule three", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive},
					{ID: "w-4", Text: "ops rollout rule four", Domain: wire.MemoryBriefDomainWork, Status: wire.MemoryRecallItemStatusActive},
				},
			}, nil
		}
		ext.mu.Unlock()

		// Out-of-scope explicit project in a project-bound named space must be blocked before RPC.
		crossIDs, crossOmitted := callQuery("qa-work", `{"query":"ops rollout","project":"payments"}`)
		if len(crossIDs) != 0 || crossOmitted != "" || len(ext.snapshotCalls()) != 0 {
			t.Fatalf("cross-project escape in bound space = ids=%v omitted=%q calls=%d", crossIDs, crossOmitted, len(ext.snapshotCalls()))
		}

		// In-scope project in bound space succeeds and journals authenticated extID.
		ids, omitted := callQuery("qa-work", `{"query":"ops rollout","project":"ops-core"}`)
		if omitted != "" {
			t.Fatalf("omitted = %q, want empty", omitted)
		}
		if !slices.Equal(ids, []string{"w-1", "w-2", "w-3"}) {
			t.Fatalf("work ids = %v, want [w-1 w-2 w-3]", ids)
		}
		calls := ext.snapshotCalls()
		if len(calls) != 1 {
			t.Fatalf("calls = %d, want 1", len(calls))
		}
		if calls[0].Trigger != wire.MemoryRecallTriggerTurnOpen || calls[0].MaxBytes != 1400 || calls[0].IsOwnerPrivateSpace {
			t.Fatalf("unexpected params: %+v", calls[0])
		}
		if !slices.Equal(calls[0].Projects, []string{"ops-core"}) {
			t.Fatalf("projects = %v, want [ops-core]", calls[0].Projects)
		}
		// Verify JournalMemory persisted the delivered IDs under authenticated extension ID (not display name).
		recs := st.deliveryRecords()
		if len(recs) != 1 || recs[0].extID != "qa-memory-ext-id" || !slices.Contains(recs[0].entries, "w-1") || !slices.Contains(recs[0].entries, "w-3") {
			t.Fatalf("journaled deliveries = %+v, want extID=qa-memory-ext-id with w-1..w-3", recs)
		}

		// Unspaced main session accepts explicit project and scopes recall to work.
		ext.resetCalls()
		mainProjIDs, mainProjOmitted := callQuery("qa-main", `{"query":"payments rollout","project":"payments"}`)
		if mainProjOmitted != "" || !slices.Equal(mainProjIDs, []string{"w-1", "w-2", "w-3"}) {
			t.Fatalf("main explicit project = ids=%v omitted=%q", mainProjIDs, mainProjOmitted)
		}
		if mainCalls := ext.snapshotCalls(); len(mainCalls) != 1 || !slices.Equal(mainCalls[0].Projects, []string{"payments"}) || mainCalls[0].IsOwnerPrivateSpace {
			t.Fatalf("main explicit project calls = %+v", mainCalls)
		}

		// Work space attempting domain=life widening returns empty without RPC.
		ext.resetCalls()
		widenIDs, widenOmitted := callQuery("qa-work", `{"query":"ops rollout","domain":"life"}`)
		if len(widenIDs) != 0 || widenOmitted != "" || len(ext.snapshotCalls()) != 0 {
			t.Fatalf("work+life widening = ids=%v omitted=%q calls=%d", widenIDs, widenOmitted, len(ext.snapshotCalls()))
		}
	})

	t.Run("private life space allows life and blocks health", func(t *testing.T) {
		ext.resetCalls()
		ext.mu.Lock()
		ext.handle = func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "h-life", Text: "blood test", OriginSpace: "health", Status: wire.MemoryRecallItemStatusActive},
					{ID: "life-ok", Text: "prefers quiet mornings", Domain: wire.MemoryBriefDomainLife, Status: wire.MemoryRecallItemStatusActive},
				},
			}, nil
		}
		ext.mu.Unlock()

		ids, omitted := callQuery("qa-life", `{"query":"morning routine"}`)
		if omitted != "" || !slices.Equal(ids, []string{"life-ok"}) {
			t.Fatalf("life ids=%v omitted=%q", ids, omitted)
		}
		if calls := ext.snapshotCalls(); len(calls) != 1 || !calls[0].IsOwnerPrivateSpace {
			t.Fatalf("life calls = %+v", calls)
		}
	})

	t.Run("private health space allows health and blocks life", func(t *testing.T) {
		ext.resetCalls()
		ext.mu.Lock()
		ext.handle = func(_ context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "life-blocked", Text: "travel preference", Domain: wire.MemoryBriefDomainLife, Status: wire.MemoryRecallItemStatusActive},
					{ID: "health-ok", Text: "sleep target 8 hours", Domain: wire.MemoryBriefDomainHealth, Status: wire.MemoryRecallItemStatusActive},
				},
			}, nil
		}
		ext.mu.Unlock()
		ids, omitted := callQuery("qa-health", `{"query":"sleep"}`)
		if omitted != "" || !slices.Equal(ids, []string{"health-ok"}) {
			t.Fatalf("health space = ids=%v omitted=%q", ids, omitted)
		}
		if calls := ext.snapshotCalls(); len(calls) != 1 || calls[0].CallerScene != wire.MemoryCallerSceneOwnerPrivateSpace || calls[0].Domain != wire.MemoryBriefDomainHealth || !calls[0].IsOwnerPrivateSpace {
			t.Fatalf("health calls = %+v", calls)
		}
	})

	t.Run("failure codes never fall back to legacy entries", func(t *testing.T) {
		cases := []struct {
			name string
			err  error
			want string
		}{
			{"undeclared", extmgr.ErrMemoryMethodUndeclared, memrecall.ActiveRecallOmittedUnsupported},
			{"timeout", context.DeadlineExceeded, memrecall.ActiveRecallOmittedTimeout},
			{"error", errors.New("rpc failure"), memrecall.ActiveRecallOmittedError},
		}
		for _, tc := range cases {
			ext.resetCalls()
			ext.mu.Lock()
			ext.handle = func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
				return wire.MemoryRecallResult{}, tc.err
			}
			ext.mu.Unlock()
			ids, omitted := callQuery("qa-main", `{"query":"deploy"}`)
			if len(ids) != 0 || omitted != tc.want {
				t.Fatalf("%s: ids=%v omitted=%q, want empty + %q", tc.name, ids, omitted, tc.want)
			}
		}
	})

	t.Run("bidirectional dedup between turn-open recall and decisions_query", func(t *testing.T) {
		t.Setenv(memrecall.EnvMemoryRecall, "1")
		ext.resetCalls()
		ext.mu.Lock()
		ext.handle = func(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			if strings.Contains(p.Query, "initial turn") {
				return wire.MemoryRecallResult{
					Items: []wire.MemoryRecallItem{
						{ID: "turn-1", Text: "qa: turn open memory item", Status: wire.MemoryRecallItemStatusActive},
					},
				}, nil
			}
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "stand-1", Text: "qa: always verify rollback plan", Status: wire.MemoryRecallItemStatusActive},
					{ID: "turn-1", Text: "qa: turn open memory item", Status: wire.MemoryRecallItemStatusActive},
					{ID: "active-fresh", Text: "qa: freshly recalled active rule", Status: wire.MemoryRecallItemStatusActive},
				},
			}, nil
		}
		ext.mu.Unlock()

		// Prime turn via Context() so standing + turn-open unified recall both land in the ledger.
		_ = svc.Context(ctx, assistant.ContextParams{
			MachineID: "qa-machine",
			SessionID: "qa-main",
			Query:     "initial turn deployment question",
		})

		ext.resetCalls()
		ids, omitted := callQuery("qa-main", `{"query":"rollback rule"}`)
		if omitted != "" || !slices.Equal(ids, []string{"active-fresh"}) {
			t.Fatalf("first active query ids=%v omitted=%q, want [active-fresh]", ids, omitted)
		}
		calls := ext.snapshotCalls()
		if len(calls) != 1 || !slices.Contains(calls[0].ExcludeIds, wire.MemoryRecallItemID("turn-1")) || !slices.Contains(calls[0].ExcludeIds, wire.MemoryRecallItemID("stand-1")) {
			t.Fatalf("active query ExcludeIds = %v, want turn-1 and stand-1", calls[0].ExcludeIds)
		}

		// Second active query in the same turn must exclude active-fresh too.
		ext.resetCalls()
		ids2, omitted2 := callQuery("qa-main", `{"query":"rollback rule again"}`)
		if omitted2 != "" || len(ids2) != 0 {
			t.Fatalf("second active query ids=%v omitted=%q, want empty", ids2, omitted2)
		}
		if calls2 := ext.snapshotCalls(); len(calls2) != 1 || !slices.Contains(calls2[0].ExcludeIds, wire.MemoryRecallItemID("active-fresh")) {
			t.Fatalf("second active query ExcludeIds = %v, want active-fresh", calls2[0].ExcludeIds)
		}
	})
}

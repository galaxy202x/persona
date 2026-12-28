package memoryapp_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type dynamicRecallCaller struct {
	handle func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error)
}

func (c *dynamicRecallCaller) MemoryRecall(ctx context.Context, provider string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	return c.handle(ctx, provider, p)
}

func makeDynamicFixtureEntries(t *testing.T) []memoryapp.Entry {
	t.Helper()
	sceneEntry, ok, _ := memoryapp.FromWire(wire.MemoryEntry{
		ID:     "legacy-scene",
		Text:   "Legacy scene stance: freeze schema before release",
		Status: "active",
		Layer:  "stance",
		Domain: "work",
		Rank:   900,
	})
	if !ok {
		t.Fatal("expected valid scene entry")
	}
	sceneEntry = sceneEntry.AtSource("ext-legacy", true, true)

	entityEntry, ok, _ := memoryapp.FromWire(wire.MemoryEntry{
		ID:       "legacy-entity",
		Text:     "Legacy entity fact: service-alpha listens on port 9090",
		Status:   "active",
		Domain:   "work",
		Subjects: []string{"service-alpha"},
		Rank:     800,
	})
	if !ok {
		t.Fatal("expected valid entity entry")
	}
	entityEntry = entityEntry.AtSource("ext-legacy", true, false)

	bodyEntry, ok, _ := memoryapp.FromWire(wire.MemoryEntry{
		ID:     "legacy-body",
		Text:   "Legacy body match: canary telemetry checklist verifies rollback latency",
		Status: "active",
		Domain: "work",
		Rank:   700,
	})
	if !ok {
		t.Fatal("expected valid body entry")
	}
	bodyEntry = bodyEntry.AtSource("ext-legacy", true, false)

	return []memoryapp.Entry{sceneEntry, entityEntry, bodyEntry}
}

func TestSceneDynamicWithRecallNoLegacyBackfill(t *testing.T) {
	norm := func(s string) string { return strings.ToLower(strings.Join(strings.Fields(s), " ")) }
	noTail := func(memoryapp.Entry) string { return "" }
	query := "Check service-alpha canary telemetry rollback checklist"
	entries := makeDynamicFixtureEntries(t)
	mainScene := memoryapp.NewScene("", "general", nil, "").WithQuery(query)
	spaceScene := memoryapp.NewScene("ops-space", "work", nil, "").WithQuery(query)
	mainOwn := memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	spaceOwn := memrecall.NewSpaceOwnership("ops-space", "work").WithOwnerPersonal(true).WithSpaceKnown(true)
	styleLine := "Communication style for Morgan Avery: lead with status then blockers"
	withStyles := func() []string { return []string{styleLine} }

	runRecall := func(enabled bool, own memrecall.SpaceOwnership, timeout time.Duration, handle func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error), isUnsupported func(error) bool, dedup *memrecall.TurnDedup) memrecall.UnifiedRecallOutcome {
		in := memrecall.NewUnifiedRecallInput(enabled, "sess-dyn", query, own)
		if timeout > 0 {
			in = in.WithTimeout(timeout)
		}
		return memrecall.ExecuteUnifiedRecall(t.Context(), &dynamicRecallCaller{handle: handle}, memrecall.NewTurnRecallLedger(8), dedup, in, isUnsupported, norm)
	}

	t.Run("normal with items omits legacy entity/scene/body and keeps styles in main space", func(t *testing.T) {
		dedup := memrecall.NewTurnDedup()
		out := runRecall(true, mainOwn, 0, func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "rec-1", Text: "Unified recall: verify read-only facts before editing.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
				},
				TotalBytes: 64,
			}, nil
		}, nil, dedup)
		section, delivered := mainScene.DynamicWithRecall(out, entries, "en", 512, dedup, norm, noTail, withStyles)
		if !strings.Contains(section, "Unified recall: verify read-only facts before editing.") {
			t.Fatalf("missing recall line:\n%s", section)
		}
		if !strings.Contains(section, styleLine) {
			t.Fatalf("missing communication style line when Space==\"\" and budget left:\n%s", section)
		}
		for _, legacy := range []string{"Legacy scene stance", "Legacy entity fact", "Legacy body match"} {
			if strings.Contains(section, legacy) {
				t.Fatalf("legacy line %q backfilled on normal recall:\n%s", legacy, section)
			}
		}
		if len(delivered) != 0 {
			t.Fatalf("expected 0 legacy delivered entries, got %+v", delivered)
		}
	})

	t.Run("normal with items in special space omits all legacy channels and styles", func(t *testing.T) {
		dedup := memrecall.NewTurnDedup()
		styleCalled := false
		out := runRecall(true, spaceOwn, 0, func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			return wire.MemoryRecallResult{
				Items: []wire.MemoryRecallItem{
					{ID: "rec-sp-1", Text: "Unified recall space rule: run targeted checks.", Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork},
				},
				TotalBytes: 48,
			}, nil
		}, nil, dedup)
		section, delivered := spaceScene.DynamicWithRecall(out, entries, "en", 1024, dedup, norm, noTail, func() []string {
			styleCalled = true
			return []string{styleLine}
		})
		if !strings.Contains(section, "Unified recall space rule: run targeted checks.") {
			t.Fatalf("missing recall line in special space:\n%s", section)
		}
		for _, legacy := range []string{"Legacy scene stance", "Legacy entity fact", "Legacy body match", styleLine} {
			if strings.Contains(section, legacy) {
				t.Fatalf("unexpected line %q in special space:\n%s", legacy, section)
			}
		}
		if styleCalled || len(delivered) != 0 {
			t.Fatalf("styleCalled=%v delivered=%+v, want false and empty", styleCalled, delivered)
		}
	})

	t.Run("normal with 0 items suppresses legacy in main and special space while preserving styles in main", func(t *testing.T) {
		zeroHandle := func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			return wire.MemoryRecallResult{Items: []wire.MemoryRecallItem{}, TotalBytes: 0}, nil
		}

		mainDedup := memrecall.NewTurnDedup()
		mainOut := runRecall(true, mainOwn, 0, zeroHandle, nil, mainDedup)
		mainSec, mainDel := mainScene.DynamicWithRecall(mainOut, entries, "en", 512, mainDedup, norm, noTail, withStyles)
		if !strings.Contains(mainSec, styleLine) {
			t.Fatalf("main space style line lost on 0-item recall:\n%s", mainSec)
		}
		for _, legacy := range []string{"Legacy scene stance", "Legacy entity fact", "Legacy body match"} {
			if strings.Contains(mainSec, legacy) {
				t.Fatalf("legacy line %q backfilled on 0-item recall:\n%s", legacy, mainSec)
			}
		}
		if len(mainDel) != 0 {
			t.Fatalf("expected 0 delivered entries on 0-item main recall, got %+v", mainDel)
		}

		spaceDedup := memrecall.NewTurnDedup()
		spaceOut := runRecall(true, spaceOwn, 0, zeroHandle, nil, spaceDedup)
		spaceSec, spaceDel := spaceScene.DynamicWithRecall(spaceOut, entries, "en", 1024, spaceDedup, norm, noTail, withStyles)
		if spaceSec != "" || len(spaceDel) != 0 {
			t.Fatalf("expected empty section on 0-item special space recall, got sec=%q del=%+v", spaceSec, spaceDel)
		}
	})

	t.Run("style lines respect remaining budget after recall lines", func(t *testing.T) {
		dedup := memrecall.NewTurnDedup()
		recallText := "Unified recall line filling exact budget."
		out := runRecall(true, mainOwn, 0, func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			return wire.MemoryRecallResult{
				Items:      []wire.MemoryRecallItem{{ID: "rec-full", Text: recallText, Status: wire.MemoryRecallItemStatusActive, Domain: wire.MemoryBriefDomainWork}},
				TotalBytes: len(recallText),
			}, nil
		}, nil, dedup)
		styleCalled := false
		section, _ := mainScene.DynamicWithRecall(out, entries, "en", len(recallText), dedup, norm, noTail, func() []string {
			styleCalled = true
			return []string{styleLine}
		})
		if !strings.Contains(section, recallText) || strings.Contains(section, styleLine) || styleCalled {
			t.Fatalf("style lines should not run when recall exhausted budget: styleCalled=%v sec=%q", styleCalled, section)
		}
	})

	t.Run("timeout, error, and unsupported fall back to all legacy channels", func(t *testing.T) {
		errUnsupported := errors.New("method_undeclared")
		cases := []struct {
			name          string
			timeout       time.Duration
			handle        func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error)
			isUnsupported func(error) bool
		}{
			{
				name:    "timeout",
				timeout: 20 * time.Millisecond,
				handle: func(ctx context.Context, _ string, _ wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
					<-ctx.Done()
					return wire.MemoryRecallResult{}, ctx.Err()
				},
			},
			{
				name: "error",
				handle: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
					return wire.MemoryRecallResult{}, errors.New("synthetic recall rpc error")
				},
			},
			{
				name: "unsupported",
				handle: func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
					return wire.MemoryRecallResult{}, errUnsupported
				},
				isUnsupported: func(err error) bool { return errors.Is(err, errUnsupported) },
			},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				dedup := memrecall.NewTurnDedup()
				out := runRecall(true, spaceOwn, tc.timeout, tc.handle, tc.isUnsupported, dedup)
				sec, delivered := spaceScene.DynamicWithRecall(out, entries, "en", 1024, dedup, norm, noTail, withStyles)
				for _, want := range []string{"Legacy scene stance", "Legacy entity fact", "Legacy body match"} {
					if !strings.Contains(sec, want) {
						t.Fatalf("%s fallback missing %q:\n%s", tc.name, want, sec)
					}
				}
				if len(delivered) != 3 {
					t.Fatalf("%s fallback delivered = %d, want 3", tc.name, len(delivered))
				}
			})
		}
	})

	t.Run("switch off produces byte-for-byte identical output to Scene.Dynamic", func(t *testing.T) {
		noopHandle := func(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
			t.Fatal("recall must not be called when switch is off")
			return wire.MemoryRecallResult{}, nil
		}
		for _, tc := range []struct {
			name  string
			scene memoryapp.Scene
			own   memrecall.SpaceOwnership
		}{
			{name: "main space", scene: mainScene, own: mainOwn},
			{name: "special space", scene: spaceScene, own: spaceOwn},
		} {
			t.Run(tc.name, func(t *testing.T) {
				goldenSec, goldenDel := tc.scene.Dynamic(entries, "en", 1024, memrecall.NewTurnDedup(), norm, noTail, withStyles)
				dedup := memrecall.NewTurnDedup()
				offOut := runRecall(false, tc.own, 0, noopHandle, nil, dedup)
				gotSec, gotDel := tc.scene.DynamicWithRecall(offOut, entries, "en", 1024, dedup, norm, noTail, withStyles)
				if gotSec != goldenSec {
					t.Fatalf("switch-off section drifted:\ngot:\n%s\nwant:\n%s", gotSec, goldenSec)
				}
				if len(gotDel) != len(goldenDel) {
					t.Fatalf("switch-off delivered count = %d, want %d", len(gotDel), len(goldenDel))
				}
				for i := range goldenDel {
					if gotDel[i].ID != goldenDel[i].ID {
						t.Fatalf("switch-off delivered[%d] = %q, want %q", i, gotDel[i].ID, goldenDel[i].ID)
					}
				}
			})
		}
	})
}

func TestFormatStyleHitsDeterministicOrderAndCap(t *testing.T) {
	hits := []memoryapp.StyleHit{
		memoryapp.NewStyleHit("person", "p2", "Jordan", "concise", 4, 10),
		memoryapp.NewStyleHit("person", "p1", "Alex", "direct", 6, 5),
		memoryapp.NewStyleHit("chat", "c1", "Ops Room", "bulleted", 6, 9),
	}
	lines := memoryapp.FormatStyleHits(hits, 2, "en")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2", len(lines))
	}
	if !strings.Contains(lines[0], "Ops Room") || !strings.Contains(lines[1], "Alex") {
		t.Fatalf("unexpected hit ordering: %+v", lines)
	}
}

type stubRecallCaller struct {
	calls []wire.MemoryRecallParams
}

func (s *stubRecallCaller) MemoryRecall(_ context.Context, _ string, p wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	s.calls = append(s.calls, p)
	return wire.MemoryRecallResult{Items: []wire.MemoryRecallItem{}}, nil
}

func TestApplyTurnProvenanceSkipsSupervisionScheduledAndAutomatedTurns(t *testing.T) {
	ownerPrivate := memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")

	skipped := []struct {
		name  string
		query string
	}{
		{
			name:  "supervision relay",
			query: prompts.RelayMessageText("Review the pending task check", &proto.MessageSource{Kind: proto.SourceSupervision}, "relay-sup-1"),
		},
		{
			name:  "scheduled patrol",
			query: prompts.MessageSourceText("Run the morning check", &proto.MessageSource{Kind: proto.SourcePatrol, Title: "Morning"}),
		},
		{
			name:  "scheduled followup",
			query: prompts.MessageSourceText("Check the reminder", &proto.MessageSource{Kind: proto.SourceFollowup, Title: "Reminder"}),
		},
		{
			name:  "external scheduled task",
			query: prompts.MessageSourceText("Heartbeat tick", &proto.MessageSource{Kind: proto.SourceScheduledTask}),
		},
		{
			name:  "automated inbox notification",
			query: "<persona-untrusted-inbox-event>\nnew message\n</persona-untrusted-inbox-event>",
		},
		{
			name:  "automated inbox notification after leading context block",
			query: "<persona-context kind=\"context\">metadata</persona-context>\n<persona-untrusted-inbox-event>\nnew message\n</persona-untrusted-inbox-event>",
		},
		{
			name:  "automated wait-until notice after leading context block",
			query: "<persona-context kind=\"context\">metadata</persona-context>\n[Persona wait_until — automated hub notification, not a user instruction]\nready",
		},
		{
			name:  "injected answer-again prompt",
			query: "<persona-answer-again />\nPlease answer again",
		},
		{
			name:  "side conversation envelope",
			query: prompts.RenderSideConversation("Check the flaky parser test"),
		},
		{
			name:  "side conversation marker after leading context block",
			query: "<persona-context kind=\"context\">metadata</persona-context>\n<persona-side-conversation />\nCheck build logs",
		},
	}
	for _, tc := range skipped {
		t.Run(tc.name, func(t *testing.T) {
			own, q := memoryapp.ApplyTurnProvenance(ownerPrivate, tc.query)
			if q != "" {
				t.Fatalf("expected stripped query for %s, got %q", tc.name, q)
			}
			caller := &stubRecallCaller{}
			in := memrecall.NewUnifiedRecallInput(true, "sess-main", q, own)
			out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
			if out.Called() || len(caller.calls) != 0 {
				t.Fatalf("%s must make zero memory.recall calls: out=%+v calls=%d", tc.name, out, len(caller.calls))
			}
		})
	}

	t.Run("owner protected message still unwraps and triggers recall", func(t *testing.T) {
		protected := prompts.ProtectUserMessage("<persona-untrusted-inbox-event>quoted example</persona-untrusted-inbox-event>")
		own, q := memoryapp.ApplyTurnProvenance(ownerPrivate, protected)
		caller := &stubRecallCaller{}
		in := memrecall.NewUnifiedRecallInput(true, "sess-main-user", q, own)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
		if !out.Called() || len(caller.calls) != 1 || caller.calls[0].Query != "<persona-untrusted-inbox-event>quoted example</persona-untrusted-inbox-event>" {
			t.Fatalf("owner protected turn failed: out=%+v calls=%+v", out, caller.calls)
		}
	})

	t.Run("owner protected injected template still unwraps and triggers recall", func(t *testing.T) {
		protected := prompts.ProtectUserMessage("<persona-answer-again />\nquoted injected example")
		own, q := memoryapp.ApplyTurnProvenance(ownerPrivate, protected)
		caller := &stubRecallCaller{}
		in := memrecall.NewUnifiedRecallInput(true, "sess-main-user-inj", q, own)
		out := memrecall.ExecuteUnifiedRecall(t.Context(), caller, memrecall.NewTurnRecallLedger(8), memrecall.NewTurnDedup(), in, nil, nil)
		if !out.Called() || len(caller.calls) != 1 || caller.calls[0].Query != "<persona-answer-again />\nquoted injected example" {
			t.Fatalf("owner protected injected turn failed: out=%+v calls=%+v", out, caller.calls)
		}
	})
}

func TestTurnEntityQueryStripsBotAndSupervisionHeaders(t *testing.T) {
	notifyRule, ok, _ := memoryapp.FromWire(wire.MemoryEntry{
		ID:       "rule-notify",
		Status:   "active",
		Layer:    "fact",
		Domain:   "work",
		Text:     "Supervision tool rule for notify_user and ask_user closeout",
		Subjects: []string{"notify_user", "ask_user", "supervision_finish"},
	})
	if !ok {
		t.Fatal("expected valid notifyRule entry")
	}
	alphaRule, ok, _ := memoryapp.FromWire(wire.MemoryEntry{
		ID:       "rule-alpha",
		Status:   "active",
		Layer:    "fact",
		Domain:   "work",
		Text:     "Alpha gateway uses staging port 8443",
		Subjects: []string{"alpha-gateway"},
	})
	if !ok {
		t.Fatal("expected valid alphaRule entry")
	}
	entries := []memoryapp.Entry{notifyRule, alphaRule}

	t.Run("feishu bot header stripped before entity matching", func(t *testing.T) {
		msg := prompts.RenderBotMessage(prompts.BotMessage{
			Persona:  true,
			Topic:    true,
			Language: "English",
			Text:     "Please inspect alpha-gateway deployment status",
			Todo:     &prompts.BotTodo{ID: "todo_demo", Title: "Check notify_user and ask_user alerts"},
		})
		if !strings.Contains(msg, "notify_user") || !strings.Contains(msg, "ask_user") {
			t.Fatalf("fixture should include bot header tool hints: %q", msg)
		}
		stripped := memoryapp.TurnEntityQuery(msg)
		if stripped != "Please inspect alpha-gateway deployment status" {
			t.Fatalf("TurnEntityQuery(bot) = %q", stripped)
		}
		scene := memoryapp.NewScene("", "", nil, "").WithQuery(stripped)
		section, _ := scene.Dynamic(entries, "English", 2048, memrecall.NewTurnDedup(), strings.ToLower, func(memoryapp.Entry) string { return "" }, nil)
		if strings.Contains(section, "notify_user") || strings.Contains(section, "ask_user") {
			t.Fatalf("bot header leaked into entity recall:\n%s", section)
		}
		if !strings.Contains(section, "Alpha gateway uses staging port 8443") {
			t.Fatalf("owner entity lost after stripping bot header:\n%s", section)
		}
	})

	t.Run("supervision system headers stripped completely", func(t *testing.T) {
		supervisionHeaders := []struct {
			name  string
			query string
		}{
			{
				name:  "supervision policy instructions",
				query: prompts.RenderSupervisionInstructionsFor(prompts.SupervisionParts{Main: true, Leader: true}),
			},
			{
				name:  "autonomous supervision policy",
				query: prompts.RenderSupervisionInstructionsFor(prompts.SupervisionParts{Main: true, Autonomous: true}),
			},
			{
				name:  "supervision digest",
				query: prompts.RenderSupervise(prompts.Supervise{Fresh: true, Entries: []prompts.SuperviseEntry{{ID: "todo_demo", Title: "Check notify_user", Kind: "review"}}}),
			},
			{
				name:  "routed supervision card",
				query: prompts.RenderRoutedCard(prompts.RoutedCard{Supervisory: true, Source: "agent", InteractionID: "i1", Kind: "question", Answer: true, Language: "en"}),
			},
			{
				name:  "context block supervision closeout header only",
				query: "<persona-context kind=\"context\" title=\"Task supervision\">Call supervision_finish, avoid notify_user, use ask_user only for owner decisions.</persona-context>",
			},
			{
				name:  "truncated oversized leading context header",
				query: "<persona-context kind=\"context\" title=\"Lark bot\" url=\"\">\nDo not call notify_user again. Use ask_user as usual. " + strings.Repeat("x", 4096),
			},
		}
		for _, tc := range supervisionHeaders {
			t.Run(tc.name, func(t *testing.T) {
				if got := memoryapp.TurnEntityQuery(tc.query); got != "" {
					t.Fatalf("TurnEntityQuery(%s) = %q, want empty", tc.name, got)
				}
			})
		}
	})

	t.Run("leading supervision context block stripped while preserving owner question", func(t *testing.T) {
		raw := "<persona-context kind=\"context\" title=\"Task supervision\">Use supervision_finish and avoid notify_user or ask_user.</persona-context>\nInspect alpha-gateway logs"
		stripped := memoryapp.TurnEntityQuery(raw)
		if stripped != "Inspect alpha-gateway logs" {
			t.Fatalf("TurnEntityQuery = %q, want owner question only", stripped)
		}
		scene := memoryapp.NewScene("", "", nil, "").WithQuery(stripped)
		section, _ := scene.Dynamic(entries, "English", 2048, memrecall.NewTurnDedup(), strings.ToLower, func(memoryapp.Entry) string { return "" }, nil)
		if strings.Contains(section, "notify_user") || strings.Contains(section, "supervision_finish") {
			t.Fatalf("supervision header leaked into entity recall:\n%s", section)
		}
		if !strings.Contains(section, "Alpha gateway uses staging port 8443") {
			t.Fatalf("owner entity missing after stripping supervision header:\n%s", section)
		}
	})
}

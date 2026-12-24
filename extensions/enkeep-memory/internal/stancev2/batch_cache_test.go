package stancev2

import (
	"context"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/model"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/stance"
)

func cacheV2Unit() Unit {
	return Unit{
		Source:          "S2",
		Ref:             "chats/cache-batch",
		Day:             "2026-12-24",
		UnitKind:        "dm",
		SpeakerStatus:   AuthVerifiedSelf,
		SpeakerVerified: true,
		OwnerLines:      []string{"Repeat the large stance-v2 prompt across multiple units."},
		Body:            "[OWNER] Owner: Repeat the large stance-v2 prompt across multiple units.",
	}
}

func TestExtractUnitCacheSystemDecision(t *testing.T) {
	ctx := context.Background()
	rt := stance.DefaultNoGPTRoute()
	u := cacheV2Unit()

	t.Run("legacy signature stays single-shot off", func(t *testing.T) {
		var requests []model.Request
		mdl := &fakeV2Model{onCall: func(r model.Request) { requests = append(requests, r) }}
		if _, err := ExtractUnit(ctx, mdl, rt, u); err != nil {
			t.Fatalf("ExtractUnit: %v", err)
		}
		if len(requests) != 1 || requests[0].CacheSystem {
			t.Fatalf("requests=%#v, want one request with CacheSystem=false", requests)
		}
	})

	t.Run("options batch multiplicity opts in", func(t *testing.T) {
		var requests []model.Request
		mdl := &fakeV2Model{onCall: func(r model.Request) { requests = append(requests, r) }}
		_, err := ExtractUnitWithOptions(ctx, mdl, rt, u, ExtractUnitOptions{Multiple: true})
		if err != nil {
			t.Fatalf("ExtractUnitWithOptions: %v", err)
		}
		if len(requests) != 1 || !requests[0].CacheSystem {
			t.Fatalf("requests=%#v, want one request with CacheSystem=true", requests)
		}
	})
}

func TestLinkEventCacheSystemStaysOffEvenWithMultiple(t *testing.T) {
	ev1 := StanceEvent{
		EventID:        "ev-cache-1",
		Seq:            1,
		Kind:           EventKindExtract,
		Day:            "2026-12-20",
		RecordedAt:     "2026-12-20T10:00:00Z",
		Source:         "S2",
		Ref:            "chats/cache-link",
		Domain:         DomainWork,
		Topic:          "cache prefix sizing",
		Projects:       []string{"proj-cache"},
		SpeechAct:      ActDecide,
		EpistemicAuth:  AuthVerifiedSelf,
		Commitment:     CommitHardDecision,
		ReactionQuote:  "Keep the static prefix large enough for cache reuse.",
		Proposition:    "The static prefix should be large enough for cache reuse.",
		LinkerRelation: RelNew,
	}
	posMap, _ := FoldEvents([]StanceEvent{ev1}, time.Time{})

	ev2 := ev1
	ev2.EventID = "ev-cache-2"
	ev2.Seq = 2
	ev2.RecordedAt = "2026-12-24T10:00:00Z"
	ev2.ReactionQuote = "Short linker prompts should not pay cache write premium."
	ev2.Proposition = "Short linker prompts should not pay the cache write premium."

	var requests []model.Request
	mdl := &fakeV2Model{
		linkReply: `{"relation":"new"}`,
		onCall:    func(r model.Request) { requests = append(requests, r) },
	}
	rt := stance.DefaultNoGPTRoute()

	if _, err := LinkEvent(context.Background(), mdl, rt, ev2, posMap); err != nil {
		t.Fatalf("LinkEvent single: %v", err)
	}
	if _, err := LinkEvent(context.Background(), mdl, rt, ev2, posMap, true); err != nil {
		t.Fatalf("LinkEvent multiple: %v", err)
	}
	if len(requests) != 2 {
		t.Fatalf("link requests = %d, want 2", len(requests))
	}
	for i, req := range requests {
		if req.Step != linkerModelStep || req.CacheSystem {
			t.Fatalf("link request %d = %#v, want CacheSystem=false", i, req)
		}
	}
}

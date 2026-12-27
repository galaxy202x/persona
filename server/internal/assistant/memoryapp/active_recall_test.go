package memoryapp

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestSceneActiveRecallProjectsIsolationAndCap(t *testing.T) {
	t.Run("named space bound to fixed projects rejects out-of-scope explicit project", func(t *testing.T) {
		sc := NewScene("ops-space", "work", []string{"ops-core", "infra"}, "track")
		if got, ok := sc.ActiveRecallProjects("", ""); !ok || !slices.Equal(got, []string{"ops-core", "infra"}) {
			t.Fatalf("unfiltered bound space = (%v, %v), want ([ops-core infra], true)", got, ok)
		}
		if got, ok := sc.ActiveRecallProjects("", "Infra"); !ok || !slices.Equal(got, []string{"infra"}) {
			t.Fatalf("in-scope narrow = (%v, %v), want ([infra], true)", got, ok)
		}
		if got, ok := sc.ActiveRecallProjects("", "payments"); ok || len(got) != 0 {
			t.Fatalf("out-of-scope project = (%v, %v), want (nil, false)", got, ok)
		}
		if got, ok := sc.ActiveRecallProjects("life", ""); ok || len(got) != 0 {
			t.Fatalf("widened domain = (%v, %v), want (nil, false)", got, ok)
		}
	})

	t.Run("named space without fixed projects allows explicit project and unknown domain fails closed", func(t *testing.T) {
		life := NewScene("life", "life", nil, "track")
		if got, ok := life.ActiveRecallProjects("", "home"); !ok || !slices.Equal(got, []string{"home"}) {
			t.Fatalf("unbound life space = (%v, %v), want ([home], true)", got, ok)
		}
		unknown := NewScene("mystery", "", nil, "track")
		if got, ok := unknown.ActiveRecallProjects("", ""); ok || len(got) != 0 {
			t.Fatalf("unknown-domain space = (%v, %v), want (nil, false)", got, ok)
		}
	})

	t.Run("unspaced session merges bound and explicit projects and caps at 16", func(t *testing.T) {
		unspaced := NewScene("", "", []string{"proj-a"}, "")
		if got, ok := unspaced.ActiveRecallProjects("", "proj-b"); !ok || !slices.Equal(got, []string{"proj-a", "proj-b"}) {
			t.Fatalf("unspaced merge = (%v, %v), want ([proj-a proj-b], true)", got, ok)
		}
		many := make([]string, 0, 20)
		for i := range 20 {
			many = append(many, fmt.Sprintf("p-%02d", i))
		}
		big := NewScene("", "", many, "")
		got, ok := big.ActiveRecallProjects("", "p-extra")
		if !ok || len(got) != memrecall.ActiveRecallProjectsMost {
			t.Fatalf("capped = (len=%d, %v), want 16", len(got), ok)
		}
	})
}

type fakeProviderRecallCaller struct {
	extID string
	items []wire.MemoryRecallItem
}

func (f *fakeProviderRecallCaller) MemoryRecall(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, error) {
	return wire.MemoryRecallResult{Items: f.items}, nil
}

func (f *fakeProviderRecallCaller) MemoryRecallWithProvider(context.Context, string, wire.MemoryRecallParams) (wire.MemoryRecallResult, string, error) {
	return wire.MemoryRecallResult{Items: f.items}, f.extID, nil
}

func TestRecallByQueryAttributesAuthenticatedExtensionID(t *testing.T) {
	caller := &fakeProviderRecallCaller{
		extID: "qa-ext-id",
		items: []wire.MemoryRecallItem{{ID: "k1", Text: "qa rule", Status: wire.MemoryRecallItemStatusActive}},
	}
	own := memrecall.NewSpaceOwnership("", "").WithOwnerPersonal(true).WithSpaceKnown(true).WithRole("main")
	q, _ := memrecall.ParseQuery("", "", false, false)
	q = q.WithQuery("rule")
	entries, omitted := RecallByQuery(t.Context(), true, caller, memrecall.NewTurnRecallLedger(8), NewScene("", "", nil, ""), "s1", "", q, own, nil, nil)
	if omitted != "" || len(entries) != 1 || entries[0].ID != ExtensionEntryIDPrefix+"k1" || entries[0].MemoryExtension != "qa-ext-id" {
		t.Fatalf("RecallByQuery = (%+v, %q)", entries, omitted)
	}
}

func TestEntrySessions(t *testing.T) {
	entries := []proto.AssistantEntry{
		{Source: proto.AssistantEntrySource{Session: ""}},
		{Source: proto.AssistantEntrySource{Session: "s1"}, Category: []string{"finance"}},
		{Source: proto.AssistantEntrySource{Session: "s2"}},
		{Source: proto.AssistantEntrySource{Session: "s1"}},
		{Source: proto.AssistantEntrySource{Session: "s2"}},
	}
	sessions, untagged := EntrySessions(entries)
	if !slices.Equal(sessions, []string{"s1", "s2"}) {
		t.Fatalf("sessions = %v, want [s1 s2]", sessions)
	}
	if !slices.Equal(untagged, []string{"s2", "s1"}) {
		t.Fatalf("untagged = %v, want [s2 s1]", untagged)
	}
}

func TestRenderInboxContext(t *testing.T) {
	if got := RenderInboxContext(nil, []string{"qa-mem"}); got != nil {
		t.Fatalf("empty entries rendered %+v", got)
	}
	got := RenderInboxContext([]proto.AssistantEntry{{Text: "line\none"}}, []string{"qa-mem", "qa-two"})
	if len(got) != 1 || got[0].Name != "qa-mem, qa-two" || got[0].Text != "- line one" {
		t.Fatalf("RenderInboxContext = %+v", got)
	}
}

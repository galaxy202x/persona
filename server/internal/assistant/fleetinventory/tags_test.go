package fleetinventory_test

import (
	"context"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestApplyPublishedAssistantTags(t *testing.T) {
	t.Run("non-empty tags always populate cloned slice", func(t *testing.T) {
		in := []string{"work"}
		row := proto.Session{Assistant: true}
		unknown := fleetinventory.ApplyPublishedAssistantTags(&row, in, true, false)
		if unknown {
			t.Fatal("tagged row should not mark unknown tags")
		}
		if row.Tags == nil || !slices.Equal(*row.Tags, []string{"work"}) {
			t.Fatalf("row.Tags = %#v, want [work]", row.Tags)
		}
		in[0] = "mutated"
		if (*row.Tags)[0] != "work" {
			t.Fatal("row.Tags aliased caller slice")
		}
	})

	t.Run("published empty tags when known emit explicit empty slice", func(t *testing.T) {
		row := proto.Session{Assistant: true}
		unknown := fleetinventory.ApplyPublishedAssistantTags(&row, nil, true, true)
		if unknown {
			t.Fatal("known empty tags should not mark unknown tags")
		}
		if row.Tags == nil || *row.Tags == nil || len(*row.Tags) != 0 {
			t.Fatalf("row.Tags = %#v, want non-nil pointer to empty slice", row.Tags)
		}
	})

	t.Run("published empty tags when unknown omit tags and flag recovery", func(t *testing.T) {
		row := proto.Session{Assistant: true}
		unknown := fleetinventory.ApplyPublishedAssistantTags(&row, nil, true, false)
		if !unknown {
			t.Fatal("unknown published tags should flag recovery")
		}
		if row.Tags != nil {
			t.Fatalf("row.Tags = %#v, want nil", row.Tags)
		}
	})

	t.Run("non-published empty tags stay nil without flagging recovery", func(t *testing.T) {
		row := proto.Session{Assistant: true}
		unknown := fleetinventory.ApplyPublishedAssistantTags(&row, nil, false, true)
		if unknown || row.Tags != nil {
			t.Fatalf("non-published read: unknown=%v tags=%#v", unknown, row.Tags)
		}
		unknown = fleetinventory.ApplyPublishedAssistantTags(&row, nil, false, false)
		if unknown || row.Tags != nil {
			t.Fatalf("non-published unknown read: unknown=%v tags=%#v", unknown, row.Tags)
		}
	})
}

func TestUnknownTagMachinesLifecycle(t *testing.T) {
	var u fleetinventory.UnknownTagMachines
	u.Mark("")
	u.Mark("mac-b")
	u.MarkAll([]string{"mac-a", "mac-b"})

	if got := u.Pending(false); got != nil {
		t.Fatalf("Pending(false) = %v, want nil", got)
	}
	if got := u.Pending(true); !slices.Equal(got, []string{"mac-a", "mac-b"}) {
		t.Fatalf("Pending(true) = %v, want [mac-a mac-b]", got)
	}

	// Pending is non-destructive until delivery clears each machine.
	u.Clear("mac-a")
	if got := u.Pending(true); !slices.Equal(got, []string{"mac-b"}) {
		t.Fatalf("Pending after Clear(mac-a) = %v, want [mac-b]", got)
	}
	u.Clear("mac-b")
	if got := u.Pending(true); got != nil {
		t.Fatalf("Pending after clearing all = %v, want nil", got)
	}
}

func TestSeedSessionViewsClearsStaleProvisionalTagsOnCompleteSeed(t *testing.T) {
	cached := map[string]assistantwire.SessionView{
		"s1": {MachineID: "mac", SessionID: "s1", Tags: []string{"old"}},
		"s2": {MachineID: "win", SessionID: "s2", Tags: []string{"keep"}},
	}
	views := map[string]*assistantwire.SessionView{
		"s2": {MachineID: "win", SessionID: "s2", Tags: []string{"keep"}},
	}

	// Partial seed preserves provisional tags on absent sessions.
	partialNext, partialChanged := fleetinventory.SeedSessionViews(views, cached, true)
	if !slices.Equal(partialNext["s1"].Tags, []string{"old"}) {
		t.Fatalf("partial seed dropped provisional tags: %+v", partialNext["s1"])
	}
	if len(partialChanged) != 0 {
		t.Fatalf("partial seed changed machines = %v, want empty", partialChanged)
	}

	// Complete seed clears stale provisional tags on absent sessions and reports their machine.
	completeNext, completeChanged := fleetinventory.SeedSessionViews(views, cached, false)
	if len(completeNext["s1"].Tags) != 0 {
		t.Fatalf("complete seed kept stale provisional tags: %+v", completeNext["s1"])
	}
	if !slices.Equal(completeChanged, []string{"mac"}) {
		t.Fatalf("complete seed changed machines = %v, want [mac]", completeChanged)
	}
}

func TestDeferredSeedTagRefreshContext(t *testing.T) {
	ctx := context.Background()
	if fleetinventory.SeedTagRefreshDeferred(ctx) {
		t.Fatal("background context should not defer seed tag refresh")
	}
	if !fleetinventory.SeedTagRefreshDeferred(fleetinventory.WithDeferredSeedTagRefresh(ctx)) {
		t.Fatal("marked context should defer seed tag refresh")
	}
}

func TestColdProfileDoesNotWaitForTaskLinks(t *testing.T) {
	ctx := t.Context()
	cold := func() bool { return false }
	owner := fleetinventory.ProfileSeedContext(ctx, true, "", "")
	if fleetinventory.SeedLinksNow(owner, cold) {
		t.Fatal("cold owner profile would wait for task links")
	}
	if !fleetinventory.SeedLinksNow(owner, func() bool { return true }) {
		t.Fatal("available links were skipped")
	}
	for name, other := range map[string]context.Context{
		"publisher": ctx,
		"readonly":  fleetinventory.ProfileSeedContext(ctx, false, "", ""),
		"extension": fleetinventory.ProfileSeedContext(ctx, true, "ext", ""),
		"space":     fleetinventory.ProfileSeedContext(ctx, true, "", "health"),
	} {
		if !fleetinventory.SeedLinksNow(other, cold) {
			t.Errorf("%s skipped required links", name)
		}
	}
}

package modelswitch_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestAgyManagedProfileConversationHelpers(t *testing.T) {
	const conv = "11111111-2222-4333-8444-555555555555"

	for _, id := range []string{"agy-" + conv, "agy2-" + conv, "agy-work-" + conv, "agywrap-" + conv, "agywrap_" + conv} {
		got, ok := modelswitch.AgySessionConversation(id)
		if !ok || got != conv {
			t.Fatalf("AgySessionConversation(%q) = %q, %v; want %q, true", id, got, ok, conv)
		}
		if res := modelswitch.AgyResumeConversation(id); res != conv {
			t.Fatalf("AgyResumeConversation(%q) = %q; want %q", id, res, conv)
		}
	}
	for _, bad := range []string{"", "agy-remote-" + conv, "antigravity-desktop-" + conv, "desktop-agy-" + conv, "desktop-agy_" + conv, "agy-not-a-uuid", "../agy-" + conv} {
		if got, ok := modelswitch.AgySessionConversation(bad); ok {
			t.Fatalf("AgySessionConversation(%q) unexpectedly accepted -> %q", bad, got)
		}
	}
	if got := modelswitch.AgyResumeConversation("desktop-agy-" + conv); got != "desktop-agy-"+conv {
		t.Fatalf("AgyResumeConversation(desktop) = %q, want unchanged", got)
	}

	isManaged := func(name string) bool { return name == "agy-work" || name == "agy2" }
	if got, ok := modelswitch.AgyManagedConversation("agy-"+conv, "", "", nil); !ok || got != conv {
		t.Fatalf("default agy id = %q, %v", got, ok)
	}
	if got, ok := modelswitch.AgyManagedConversation("agy-work-"+conv, "agy-work", "", nil); !ok || got != conv {
		t.Fatalf("owned managed agy id = %q, %v", got, ok)
	}
	if got, ok := modelswitch.AgyManagedConversation("agy2-"+conv, "", "", isManaged); !ok || got != conv {
		t.Fatalf("configured managed agy id = %q, %v", got, ok)
	}
	if got, ok := modelswitch.AgyManagedConversation("agy-work-"+conv, "", "agy-work", isManaged); !ok || got != conv {
		t.Fatalf("state-backed managed agy id = %q, %v", got, ok)
	}
	for _, rejected := range []string{"codex-" + conv, "claude-" + conv, "agy-remote-" + conv, "antigravity-desktop-" + conv, "desktop-agy-" + conv, "desktop-agy_" + conv} {
		if got, ok := modelswitch.AgyManagedConversation(rejected, "", "", isManaged); ok {
			t.Fatalf("AgyManagedConversation(%q) unexpectedly matched -> %q", rejected, got)
		}
	}
	if got, ok := modelswitch.AgyManagedConversation("desktop-agy-"+conv, "desktop-agy", "", nil); ok {
		t.Fatalf("AgyManagedConversation(desktop owner) unexpectedly matched -> %q", got)
	}
	if got, ok := modelswitch.AgyManagedConversation("desktop-agy-"+conv, "", "agy", isManaged); ok {
		t.Fatalf("AgyManagedConversation(desktop with agy stateLauncher) unexpectedly matched -> %q", got)
	}

	if got := modelswitch.AgyHandoffTranscriptSession("agy-work-"+conv, conv); got != "agy-work-"+conv {
		t.Fatalf("AgyHandoffTranscriptSession managed = %q, want %q", got, "agy-work-"+conv)
	}
	if got := modelswitch.AgyHandoffTranscriptSession("agy-w1-p1", conv); got != "agy-"+conv {
		t.Fatalf("AgyHandoffTranscriptSession pane = %q, want %q", got, "agy-"+conv)
	}
}

type agyParkedStubHost struct {
	modelswitch.PlanHost
	sessions map[string]modelswitch.SessionView
	roots    map[string]string
}

func (h agyParkedStubHost) Session(id string) (modelswitch.SessionView, bool) {
	v, ok := h.sessions[id]
	return v, ok
}
func (h agyParkedStubHost) AgyRootFor(conv string) string             { return h.roots[conv] }
func (h agyParkedStubHost) AgyPresence(dir, conv string) (bool, bool) { return dir == "", false }

func TestAgyParkedSupportsManagedProfileIDs(t *testing.T) {
	const conv = "11111111-2222-4333-8444-555555555555"
	workDir := t.TempDir()
	host := agyParkedStubHost{
		sessions: map[string]modelswitch.SessionView{
			"agy-work-" + conv: {Cwd: workDir},
			"agy2-" + conv:     {Cwd: workDir},
		},
		roots: map[string]string{conv: t.TempDir()},
	}
	for _, id := range []string{"agy-work-" + conv, "agy2-" + conv} {
		cwd, why := modelswitch.AgyParked(host, id, "")
		if why != "" || cwd != workDir {
			t.Fatalf("AgyParked(%q) = (%q, %q), want (%q, %q)", id, cwd, why, workDir, "")
		}
	}
	for _, rejected := range []string{"agy-remote-" + conv, "desktop-agy-" + conv} {
		if cwd, why := modelswitch.AgyParked(host, rejected, workDir); why == "" || cwd != "" {
			t.Fatalf("AgyParked(%q) = (%q, %q), want rejected", rejected, cwd, why)
		}
	}
}

func TestPickHandoffItemsWindowAndOrder(t *testing.T) {
	base := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)
	items := []proto.Item{
		{ID: "1", TS: base},
		{ID: "2", TS: base.Add(1 * time.Second)},
		{ID: "3"}, // inherits TS from item 4
		{ID: "4", TS: base.Add(3 * time.Second)},
		{ID: "5", TS: base.Add(5 * time.Second)},
	}
	got := modelswitch.PickHandoffItems(items, base.Add(1*time.Second), base.Add(4*time.Second), 10)
	if len(got) != 2 || got[0].ID != "3" || got[1].ID != "4" {
		t.Fatalf("PickHandoffItems = %+v, want IDs [3 4]", got)
	}
}

package kb

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestListAndPromptRespectArchiveFence(t *testing.T) {
	e := testEngine(t, nil)
	now := time.Now().UTC().Truncate(time.Second)

	if err := e.Store.PutChat(&Chat{
		ID:        "imessage:c1",
		Name:      "Fenced Chat",
		Kind:      "dm",
		Source:    "imessage",
		Connector: "imessage",
		LastAt:    now,
		OneLine:   "fenced chat summary",
		Tagging:   Tagging{Importance: "P1", Relevance: 5},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutChat(&Chat{
		ID:        "lark:c2",
		Name:      "Visible Chat",
		Kind:      "dm",
		Source:    "lark",
		Connector: "lark",
		LastAt:    now,
		OneLine:   "visible chat summary",
		Tagging:   Tagging{Importance: "P1", Relevance: 5},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&Person{
		ID:        "person-fenced",
		Name:      "Fenced Person",
		Source:    "imessage",
		Connector: "imessage",
		Chats:     []string{"imessage:c1"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutPerson(&Person{
		ID:        "person-visible",
		Name:      "Visible Person",
		Source:    "lark",
		Connector: "lark",
		Chats:     []string{"lark:c2"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&Project{
		Slug:    "proj-fenced",
		Name:    "Fenced Project",
		Status:  "active",
		Chats:   []string{"imessage:c1"},
		Updated: now,
		Tagging: Tagging{Importance: "P1", Relevance: 5},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&Project{
		Slug:    "proj-visible",
		Name:    "Visible Project",
		Status:  "active",
		Chats:   []string{"lark:c2"},
		Updated: now,
		Tagging: Tagging{Importance: "P1", Relevance: 5},
	}); err != nil {
		t.Fatal(err)
	}

	writeTopic := func(slug, name, chatID string) {
		t.Helper()
		e.Store.topicMu.Lock()
		err := e.Store.writeTopic(&Topic{Slug: slug, Name: name}, topicFile{
			Next: 2,
			Points: []TopicPoint{{
				ID:      "p1",
				Kind:    "fact",
				Text:    name + " point",
				Sources: []TopicSource{{Kind: KindChat, ID: chatID, Day: "2026-12-01"}},
			}},
		}, now)
		e.Store.topicMu.Unlock()
		if err != nil {
			t.Fatal(err)
		}
	}
	writeTopic("topic-fenced", "Fenced Topic", "imessage:c1")
	writeTopic("topic-visible", "Visible Topic", "lark:c2")

	var fence []ArchiveExclusion
	e.ArchiveFence = func() []ArchiveExclusion { return fence }

	idsOf := func(entries []Entry) []string {
		ids := make([]string, len(entries))
		for i, en := range entries {
			ids[i] = en.ID
		}
		slices.Sort(ids)
		return ids
	}

	// Warm caches while unfenced and verify both visible and fenced entries appear.
	if got := idsOf(e.List(KindProject, "")); !slices.Equal(got, []string{"proj-fenced", "proj-visible"}) {
		t.Fatalf("unfenced List(projects) = %v", got)
	}
	if got := idsOf(e.ListForTool(KindProject, "", false, nil, false)); !slices.Equal(got, []string{"proj-fenced", "proj-visible"}) {
		t.Fatalf("unfenced ListForTool(projects) = %v", got)
	}
	if got := idsOf(e.List(KindPerson, "")); !slices.Equal(got, []string{"person-fenced", "person-visible"}) {
		t.Fatalf("unfenced List(people) = %v", got)
	}
	if got := idsOf(e.List(KindTopic, "")); !slices.Equal(got, []string{"topic-fenced", "topic-visible"}) {
		t.Fatalf("unfenced List(topics) = %v", got)
	}
	warmPrompt := e.Prompt(5, 5)
	for _, want := range []string{"Fenced Project", "Visible Project", "Fenced Chat", "Visible Chat"} {
		if !strings.Contains(warmPrompt, want) {
			t.Fatalf("unfenced Prompt missing %q:\n%s", want, warmPrompt)
		}
	}

	// Activate archive fence for imessage: List, ListForTool, and Prompt must hide fenced entries immediately.
	fence = []ArchiveExclusion{ExcludeArchive("imessage", nil)}

	if got := idsOf(e.List(KindProject, "")); !slices.Equal(got, []string{"proj-visible"}) {
		t.Fatalf("fenced List(projects) = %v, want [proj-visible]", got)
	}
	if got := idsOf(e.ListForTool(KindProject, "", false, nil, false)); !slices.Equal(got, []string{"proj-visible"}) {
		t.Fatalf("fenced ListForTool(projects) = %v, want [proj-visible]", got)
	}
	if got := idsOf(e.List(KindPerson, "")); !slices.Equal(got, []string{"person-visible"}) {
		t.Fatalf("fenced List(people) = %v, want [person-visible]", got)
	}
	if got := idsOf(e.ListForTool(KindPerson, "", false, nil, false)); !slices.Equal(got, []string{"person-visible"}) {
		t.Fatalf("fenced ListForTool(people) = %v, want [person-visible]", got)
	}
	if got := idsOf(e.List(KindTopic, "")); !slices.Equal(got, []string{"topic-visible"}) {
		t.Fatalf("fenced List(topics) = %v, want [topic-visible]", got)
	}
	if got := idsOf(e.ListForTool(KindTopic, "", false, nil, false)); !slices.Equal(got, []string{"topic-visible"}) {
		t.Fatalf("fenced ListForTool(topics) = %v, want [topic-visible]", got)
	}

	fencedPrompt := e.Prompt(5, 5)
	for _, forbidden := range []string{"Fenced Project", "Fenced Chat"} {
		if strings.Contains(fencedPrompt, forbidden) {
			t.Fatalf("fenced Prompt leaked %q despite active ArchiveFence:\n%s", forbidden, fencedPrompt)
		}
	}
	for _, want := range []string{"Visible Project", "Visible Chat"} {
		if !strings.Contains(fencedPrompt, want) {
			t.Fatalf("fenced Prompt missing %q:\n%s", want, fencedPrompt)
		}
	}

	// Force a cold Prompt build while fenced, then clear the fence: the fenced build must not poison the cache.
	e.Store.invalidatePrompt()
	coldFencedPrompt := e.Prompt(5, 5)
	if strings.Contains(coldFencedPrompt, "Fenced Project") || strings.Contains(coldFencedPrompt, "Fenced Chat") {
		t.Fatalf("cold fenced Prompt leaked fenced entries:\n%s", coldFencedPrompt)
	}

	fence = nil
	restoredPrompt := e.Prompt(5, 5)
	for _, want := range []string{"Fenced Project", "Visible Project", "Fenced Chat", "Visible Chat"} {
		if !strings.Contains(restoredPrompt, want) {
			t.Fatalf("restored Prompt missing %q after fence cleared:\n%s", want, restoredPrompt)
		}
	}
	if got := idsOf(e.List(KindProject, "")); !slices.Equal(got, []string{"proj-fenced", "proj-visible"}) {
		t.Fatalf("restored List(projects) = %v", got)
	}
	if got := idsOf(e.List(KindPerson, "")); !slices.Equal(got, []string{"person-fenced", "person-visible"}) {
		t.Fatalf("restored List(people) = %v", got)
	}
	if got := idsOf(e.List(KindTopic, "")); !slices.Equal(got, []string{"topic-fenced", "topic-visible"}) {
		t.Fatalf("restored List(topics) = %v", got)
	}
}

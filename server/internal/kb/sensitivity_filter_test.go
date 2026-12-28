package kb

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/kbwire"
	"pgregory.net/rapid"
)

func TestFilterDetailScrubsTopicPointsOrganizingAndMergedInto(t *testing.T) {
	hiddenSet := map[string]bool{
		KindProject + "/proj-secret": true,
		KindChat + "/chat-secret":    true,
		KindTopic + "/topic-secret":  true,
	}
	hidden := func(kind, id string) bool { return hiddenSet[kind+"/"+id] }

	secretParent := "topic-secret"
	publicParent := "topic-public-parent"
	origPoints := []TopicPoint{
		{
			ID:   "p1",
			Kind: "fact",
			Text: "Mixed provenance point",
			Sources: []TopicSource{
				{Kind: KindProject, ID: "proj-secret", Day: "2026-12-19"},
				{Kind: KindChat, ID: "chat-secret", Day: "2026-12-19"},
				{Kind: KindProject, ID: "proj-public", Day: "2026-12-20"},
			},
		},
		{
			ID:   "p2",
			Kind: "decision",
			Text: "Secret-only provenance point",
			Sources: []TopicSource{
				{Kind: KindChat, ID: "chat-secret", Day: "2026-12-18"},
			},
		},
	}
	rawMeta, err := json.Marshal(map[string]any{
		"slug":        "topic-public",
		"merged_into": "topic-secret",
		"projects":    []string{"proj-public", "proj-secret"},
		"chats":       []string{"chat-public", "chat-secret"},
	})
	if err != nil {
		t.Fatal(err)
	}
	d := &Detail{
		Kind:   KindTopic,
		ID:     "topic-public",
		Meta:   rawMeta,
		Points: origPoints,
		Organizing: []kbwire.TopicBatch{
			{
				ID:    "b-visible",
				Why:   "group under visible parent",
				State: kbwire.TopicBatchPending,
				Edits: []kbwire.TopicBatchEdit{
					{Topic: "topic-public", TopicEdits: kbwire.TopicEdits{Parent: &publicParent}},
				},
			},
			{
				ID:    "b-hidden-parent",
				Why:   "move under topic-secret",
				State: kbwire.TopicBatchPending,
				Edits: []kbwire.TopicBatchEdit{
					{Topic: "topic-public", TopicEdits: kbwire.TopicEdits{Parent: &secretParent}},
				},
			},
			{
				ID:    "b-hidden-merge",
				Why:   "merge into topic-secret",
				State: kbwire.TopicBatchPending,
				Edits: []kbwire.TopicBatchEdit{
					{Topic: "topic-public", MergeInto: "topic-secret"},
				},
			},
			{
				ID:    "b-hidden-sibling",
				Why:   "co-reorganize with topic-secret",
				State: kbwire.TopicBatchPending,
				Edits: []kbwire.TopicBatchEdit{
					{Topic: "topic-public"},
					{Topic: "topic-secret"},
				},
			},
		},
	}

	FilterDetail(d, hidden)

	if len(d.Points) != 2 {
		t.Fatalf("FilterDetail Points len = %d, want 2", len(d.Points))
	}
	if len(d.Points[0].Sources) != 1 || d.Points[0].Sources[0].ID != "proj-public" {
		t.Fatalf("FilterDetail Points[0].Sources = %+v, want only proj-public", d.Points[0].Sources)
	}
	if len(d.Points[1].Sources) != 0 {
		t.Fatalf("FilterDetail Points[1].Sources = %+v, want empty", d.Points[1].Sources)
	}
	// Caller-owned backing slice must not be mutated.
	if len(origPoints[0].Sources) != 3 {
		t.Fatalf("FilterDetail mutated caller Points slice: %+v", origPoints[0].Sources)
	}
	if len(d.Organizing) != 1 || d.Organizing[0].ID != "b-visible" {
		t.Fatalf("FilterDetail Organizing = %+v, want only b-visible", d.Organizing)
	}
	metaStr := string(d.Meta)
	for _, secret := range []string{"topic-secret", "proj-secret", "chat-secret", "merged_into"} {
		if strings.Contains(metaStr, secret) {
			t.Fatalf("FilterDetail Topic Meta leaked %q: %s", secret, metaStr)
		}
	}
}

func TestFilterDetailScrubsPersonProfileSources(t *testing.T) {
	hiddenSet := map[string]bool{
		KindChat + "/chat-secret":     true,
		KindRecording + "/rec-secret": true,
		KindDoc + "/doc-secret":       true,
		KindProject + "/proj-secret":  true,
		KindEvent + "/ev-secret":      true,
		KindMeeting + "/meet-secret":  true,
	}
	hidden := func(kind, id string) bool { return hiddenSet[kind+"/"+id] }

	origProfiles := map[string]kbwire.ProfileRecord{
		"user": {
			Profile: PersonProfile{
				Facts: []ProfileItem{{
					Text: "Works on platform",
					Sources: []string{
						"chats/chat-secret/messages/2026-12-19.md",
						"recordings/rec-secret",
						"docs/doc-secret.json",
						"docs/doc-secret.md",
						"docs/doc-secret",
						"chats/chat-public/messages/2026-12-20.md",
						"user",
					},
				}},
				Views: []ProfileItem{{
					Text:    "Detail oriented",
					Sources: []string{"projects/proj-secret/summary.md", "https://example.com/public"},
				}},
				Inferences: []ProfileItem{{
					Text:    "Prefers written notes",
					Basis:   "Observed in recent exchanges",
					Sources: []string{"events/ev-secret.json", "meetings/meet-secret"},
				}},
				Commitments: []ProfileCommitment{{
					Text:    "Share roadmap",
					Owes:    "them",
					Sources: []string{"recordings/rec-secret/transcript.md", "recordings/rec-public"},
				}},
			},
		},
	}

	d := &Detail{
		Kind:     KindPerson,
		ID:       "person-public",
		Profiles: origProfiles,
	}
	FilterDetail(d, hidden)

	got := d.Profiles["user"].Profile
	wantFacts := []string{"chats/chat-public/messages/2026-12-20.md", "user"}
	if !slices.Equal(got.Facts[0].Sources, wantFacts) {
		t.Fatalf("Facts[0].Sources = %v, want %v", got.Facts[0].Sources, wantFacts)
	}
	wantViews := []string{"https://example.com/public"}
	if !slices.Equal(got.Views[0].Sources, wantViews) {
		t.Fatalf("Views[0].Sources = %v, want %v", got.Views[0].Sources, wantViews)
	}
	if len(got.Inferences[0].Sources) != 0 {
		t.Fatalf("Inferences[0].Sources = %v, want empty", got.Inferences[0].Sources)
	}
	wantCommitments := []string{"recordings/rec-public"}
	if !slices.Equal(got.Commitments[0].Sources, wantCommitments) {
		t.Fatalf("Commitments[0].Sources = %v, want %v", got.Commitments[0].Sources, wantCommitments)
	}
	if len(origProfiles["user"].Profile.Facts[0].Sources) != 7 {
		t.Fatalf("FilterDetail mutated caller Profiles slice: %v", origProfiles["user"].Profile.Facts[0].Sources)
	}
}

func TestFilterDetailAndEntriesScrubHiddenRecordingMeetings(t *testing.T) {
	hiddenSet := map[string]bool{
		KindEvent + "/ev-secret":     true,
		KindMeeting + "/meet-secret": true,
	}
	hidden := func(kind, id string) bool { return hiddenSet[kind+"/"+id] }

	t.Run("recording_detail_meta_and_links", func(t *testing.T) {
		rawMeta, err := json.Marshal(map[string]any{
			"id":    "rec-public",
			"items": []string{"events/ev-secret", "meetings/meet-secret", "docs/doc-public"},
			"meeting": map[string]any{
				"kind": KindEvent,
				"id":   "ev-secret",
				"name": "Private Medical Consult",
			},
			"imported_meeting": map[string]any{
				"kind": KindMeeting,
				"id":   "meet-secret",
				"name": "Confidential Therapy Session",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		d := &Detail{
			Kind: KindRecording,
			ID:   "rec-public",
			Meta: rawMeta,
			Links: []Entry{
				{
					Kind:       KindRecording,
					ID:         "rec-linked",
					MeetingID:  "meet-secret",
					MeetingRef: &kbwire.EntryRef{Kind: kbwire.EntryRefKindEvents, ID: "ev-secret", Name: "Private Medical Consult"},
				},
			},
			Removed: []Entry{
				{
					Kind:       KindRecording,
					ID:         "rec-removed",
					MeetingID:  "meet-secret",
					MeetingRef: &kbwire.EntryRef{Kind: kbwire.EntryRefKindMeetings, ID: "meet-secret", Name: "Confidential Therapy Session"},
				},
			},
		}
		FilterDetail(d, hidden)
		metaStr := string(d.Meta)
		for _, secret := range []string{"ev-secret", "meet-secret", "Private Medical Consult", "Confidential Therapy Session"} {
			if strings.Contains(metaStr, secret) {
				t.Fatalf("FilterDetail recording Meta leaked %q: %s", secret, metaStr)
			}
		}
		if !strings.Contains(metaStr, "docs/doc-public") {
			t.Fatalf("FilterDetail recording Meta dropped visible item: %s", metaStr)
		}
		if len(d.Links) != 1 || d.Links[0].MeetingID != "" || d.Links[0].MeetingRef != nil {
			t.Fatalf("FilterDetail Links leaked hidden meeting ref: %+v", d.Links)
		}
		if len(d.Removed) != 1 || d.Removed[0].MeetingID != "" || d.Removed[0].MeetingRef != nil {
			t.Fatalf("FilterDetail Removed leaked hidden meeting ref: %+v", d.Removed)
		}
	})

	t.Run("recording_detail_preserves_visible_meeting", func(t *testing.T) {
		rawMeta, err := json.Marshal(map[string]any{
			"id": "rec-public-2",
			"meeting": map[string]any{
				"kind": KindEvent,
				"id":   "ev-public",
				"name": "Weekly Architecture Sync",
			},
			"imported_meeting": map[string]any{
				"kind": KindMeeting,
				"id":   "meet-public",
				"name": "Weekly Architecture Sync",
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		d := &Detail{Kind: KindRecording, ID: "rec-public-2", Meta: rawMeta}
		FilterDetail(d, hidden)
		metaStr := string(d.Meta)
		for _, visible := range []string{"ev-public", "meet-public", "Weekly Architecture Sync"} {
			if !strings.Contains(metaStr, visible) {
				t.Fatalf("FilterDetail dropped visible %q: %s", visible, metaStr)
			}
		}
	})

	t.Run("entries_and_scrub_entry_evidence", func(t *testing.T) {
		entries := []Entry{
			{
				Kind:       KindRecording,
				ID:         "rec-with-hidden-refs",
				MeetingID:  "meet-secret",
				MeetingRef: &kbwire.EntryRef{Kind: kbwire.EntryRefKindEvents, ID: "ev-secret", Name: "Private Medical Consult"},
			},
			{
				Kind:       KindRecording,
				ID:         "rec-with-visible-refs",
				MeetingID:  "meet-public",
				MeetingRef: &kbwire.EntryRef{Kind: kbwire.EntryRefKindEvents, ID: "ev-public", Name: "Public Sync"},
			},
		}

		filtered := FilterEntries(entries, hidden)
		if len(filtered) != 2 {
			t.Fatalf("FilterEntries len = %d, want 2", len(filtered))
		}
		if filtered[0].MeetingID != "" || filtered[0].MeetingRef != nil {
			t.Fatalf("FilterEntries leaked hidden meeting ref: %+v", filtered[0])
		}
		if filtered[1].MeetingID != "meet-public" || filtered[1].MeetingRef == nil || filtered[1].MeetingRef.ID != "ev-public" {
			t.Fatalf("FilterEntries dropped visible meeting ref: %+v", filtered[1])
		}

		scrubbed := ScrubEntryEvidence(entries, hidden)
		if len(scrubbed) != 2 {
			t.Fatalf("ScrubEntryEvidence len = %d, want 2", len(scrubbed))
		}
		if scrubbed[0].MeetingID != "" || scrubbed[0].MeetingRef != nil {
			t.Fatalf("ScrubEntryEvidence leaked hidden meeting ref: %+v", scrubbed[0])
		}
		if scrubbed[1].MeetingID != "meet-public" || scrubbed[1].MeetingRef == nil || scrubbed[1].MeetingRef.ID != "ev-public" {
			t.Fatalf("ScrubEntryEvidence dropped visible meeting ref: %+v", scrubbed[1])
		}
		// Original entries slice must stay intact.
		if entries[0].MeetingID != "meet-secret" || entries[0].MeetingRef == nil {
			t.Fatalf("scrubbing mutated caller entries slice: %+v", entries[0])
		}
	})
}

func TestFilterDetailScrubsPersonSummaryProfileSourcesAndLinkedEntities(t *testing.T) {
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		t.Run("mixed_hidden_and_visible_"+string(lang), func(t *testing.T) {
			st, err := NewStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			e := &Engine{
				Store:         st,
				OwnerLanguage: func() i18n.Lang { return lang },
				Owner:         "Example Owner",
			}
			const pid = "person-public"
			if err := st.PutProject(&Project{Slug: "proj-public", Name: "Public Roadmap", Status: "active"}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutProject(&Project{Slug: "proj-secret", Name: "Confidential Acquisition", Status: "active"}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutChat(&Chat{ID: "chat-public", Name: "Engineering Sync", Kind: "group"}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutChat(&Chat{ID: "chat-secret-grp", Name: "Restricted Board", Kind: "group"}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutChat(&Chat{ID: "chat-secret-dm", Name: "Private Medical DM", Kind: "dm", OneLine: "Secret diagnosis headline"}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutSummary(KindChat, "chat-secret-dm", "# Private Medical DM\n\nSecret clinic note\n\n## Followup\nConfidential lab result\n"); err != nil {
				t.Fatal(err)
			}
			if err := st.PutPerson(&Person{
				ID:       pid,
				Name:     "Example Contact",
				Note:     "Public collaborator",
				Projects: []string{"proj-public", "proj-secret"},
				Chats:    []string{"chat-public", "chat-secret-grp", "chat-secret-dm"},
			}); err != nil {
				t.Fatal(err)
			}
			if _, err := e.Apply(KindPerson, pid, Update{
				Profile: &PersonProfile{
					Facts: []ProfileItem{{
						Text: "Leads reliability work",
						Sources: []string{
							"chats/chat-secret-dm/messages/2026-12-19.md",
							"chats/chat-public/messages/2026-12-20.md",
							"user",
						},
					}},
					Views: []ProfileItem{{
						Text:    "Clear communicator",
						Sources: []string{"projects/proj-secret/summary.md", "https://example.com/public"},
					}},
					Inferences: []ProfileItem{{
						Text:    "Prefers async updates",
						Basis:   "Observed over recent weeks",
						Sources: []string{"events/ev-secret.json", "meetings/meet-secret"},
					}},
					Commitments: []ProfileCommitment{{
						Text:    "Deliver design notes",
						Owes:    "them",
						Sources: []string{"recordings/rec-secret/transcript.md", "recordings/rec-public"},
					}},
				},
			}); err != nil {
				t.Fatal(err)
			}

			d, err := e.Get(KindPerson, pid, 0)
			if err != nil {
				t.Fatal(err)
			}
			hiddenSet := map[string]bool{
				KindProject + "/proj-secret":  true,
				KindChat + "/chat-secret-grp": true,
				KindChat + "/chat-secret-dm":  true,
				KindEvent + "/ev-secret":      true,
				KindMeeting + "/meet-secret":  true,
				KindRecording + "/rec-secret": true,
			}
			hidden := func(kind, id string) bool { return hiddenSet[kind+"/"+id] }

			FilterDetail(d, hidden)

			for _, leaked := range []string{
				"proj-secret",
				"Confidential Acquisition",
				"chat-secret-grp",
				"Restricted Board",
				"chat-secret-dm",
				"Private Medical DM",
				"Secret diagnosis headline",
				"Secret clinic note",
				"Confidential lab result",
				"ev-secret",
				"meet-secret",
				"rec-secret",
				"（出处：）", // i18n-ignore: summary.md citation marker
			} {
				if strings.Contains(d.Summary, leaked) {
					t.Fatalf("FilterDetail person Summary leaked %q:\n%s", leaked, d.Summary)
				}
			}
			for _, want := range []string{
				"Example Contact",
				"Public collaborator",
				"Leads reliability work",
				"chats/chat-public/messages/2026-12-20.md",
				"https://example.com/public",
				"Prefers async updates",
				"recordings/rec-public",
				"Public Roadmap",
				"projects/proj-public",
				"Engineering Sync",
				"chats/chat-public",
			} {
				if !strings.Contains(d.Summary, want) {
					t.Fatalf("FilterDetail person Summary dropped visible %q:\n%s", want, d.Summary)
				}
			}
			// Private profile markers must remain intact after scrubbing citations.
			if !PrivateProfileLine(d.Summary) {
				t.Fatalf("FilterDetail stripped private profile markers:\n%s", d.Summary)
			}
		})

		t.Run("all_linked_hidden_removes_empty_headings_"+string(lang), func(t *testing.T) {
			st, err := NewStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			e := &Engine{
				Store:         st,
				OwnerLanguage: func() i18n.Lang { return lang },
				Owner:         "Example Owner",
			}
			const pid = "person-only-hidden-links"
			if err := st.PutProject(&Project{Slug: "proj-secret", Name: "Hidden Project", Status: "active"}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutChat(&Chat{ID: "chat-secret", Name: "Hidden Chat", Kind: "group"}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutPerson(&Person{
				ID:       pid,
				Name:     "Example Contact",
				Note:     "Visible note",
				Projects: []string{"proj-secret"},
				Chats:    []string{"chat-secret"},
			}); err != nil {
				t.Fatal(err)
			}
			e.WritePersonSummary(pid)

			d, err := e.Get(KindPerson, pid, 0)
			if err != nil {
				t.Fatal(err)
			}
			FilterDetail(d, func(kind, id string) bool {
				return (kind == KindProject && id == "proj-secret") || (kind == KindChat && id == "chat-secret")
			})
			for _, unwanted := range []string{
				"proj-secret",
				"Hidden Project",
				"chat-secret",
				"Hidden Chat",
				i18n.T(lang, "hub-kb.person_projects"),
				i18n.T(lang, "hub-kb.person_chats"),
			} {
				if strings.Contains(d.Summary, unwanted) {
					t.Fatalf("FilterDetail kept %q in empty section:\n%s", unwanted, d.Summary)
				}
			}
			if !strings.Contains(d.Summary, "Visible note") {
				t.Fatalf("FilterDetail dropped visible note:\n%s", d.Summary)
			}
		})
	}

	t.Run("hidden_group_chat_preserves_visible_dm_summary", func(t *testing.T) {
		st, err := NewStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		e := &Engine{
			Store:         st,
			OwnerLanguage: func() i18n.Lang { return i18n.En },
			Owner:         "Example Owner",
		}
		const pid = "person-visible-dm"
		if err := st.PutChat(&Chat{ID: "grp-secret", Name: "Secret Group", Kind: "group"}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutChat(&Chat{ID: "dm-public", Name: "Visible DM", Kind: "dm", OneLine: "Public DM headline"}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSummary(KindChat, "dm-public", "# Visible DM\n\nVisible direct context\n"); err != nil {
			t.Fatal(err)
		}
		if err := st.PutPerson(&Person{
			ID:    pid,
			Name:  "Example Contact",
			Chats: []string{"grp-secret", "dm-public"},
		}); err != nil {
			t.Fatal(err)
		}
		e.WritePersonSummary(pid)

		d, err := e.Get(KindPerson, pid, 0)
		if err != nil {
			t.Fatal(err)
		}
		FilterDetail(d, func(kind, id string) bool { return kind == KindChat && id == "grp-secret" })
		if strings.Contains(d.Summary, "grp-secret") || strings.Contains(d.Summary, "Secret Group") {
			t.Fatalf("FilterDetail leaked hidden group chat:\n%s", d.Summary)
		}
		for _, want := range []string{"dm-public", "Public DM headline", "Visible direct context"} {
			if !strings.Contains(d.Summary, want) {
				t.Fatalf("FilterDetail dropped visible DM content %q:\n%s", want, d.Summary)
			}
		}
	})
}

func TestFilterDetailPersonSummarySensitivityRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		st, err := NewStore(t.TempDir())
		if err != nil {
			rt.Fatal(err)
		}
		lang := rapid.SampledFrom([]i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja}).Draw(rt, "lang")
		e := &Engine{
			Store:         st,
			OwnerLanguage: func() i18n.Lang { return lang },
			Owner:         "Owner",
		}
		hiddenSet := map[string]bool{}
		var hiddenNeedles []string
		var visibleProjectSlugs []string
		var visibleChatIDs []string
		var hiddenPrivateDM bool
		var visibleDMSummaries []string

		nProj := rapid.IntRange(0, 4).Draw(rt, "n_proj")
		var projSlugs []string
		for i := range nProj {
			slug := fmt.Sprintf("proj-%d-%s", i, rapid.StringMatching(`[a-z0-9]{4}`).Draw(rt, fmt.Sprintf("pslug_%d", i)))
			name := fmt.Sprintf("ProjName-%d-%s", i, rapid.StringMatching(`[a-z0-9]{4}`).Draw(rt, fmt.Sprintf("pname_%d", i)))
			if err := st.PutProject(&Project{Slug: slug, Name: name, Status: "active"}); err != nil {
				rt.Fatal(err)
			}
			projSlugs = append(projSlugs, slug)
			if rapid.Bool().Draw(rt, fmt.Sprintf("phide_%d", i)) {
				hiddenSet[KindProject+"/"+slug] = true
				hiddenNeedles = append(hiddenNeedles, slug, name)
			} else {
				visibleProjectSlugs = append(visibleProjectSlugs, slug)
			}
		}

		nChat := rapid.IntRange(0, 4).Draw(rt, "n_chat")
		var chatIDs []string
		for i := range nChat {
			cid := fmt.Sprintf("chat-%d-%s", i, rapid.StringMatching(`[a-z0-9]{4}`).Draw(rt, fmt.Sprintf("cid_%d", i)))
			cname := fmt.Sprintf("ChatName-%d-%s", i, rapid.StringMatching(`[a-z0-9]{4}`).Draw(rt, fmt.Sprintf("cname_%d", i)))
			ckind := rapid.SampledFrom([]string{"group", "dm", "mail"}).Draw(rt, fmt.Sprintf("ckind_%d", i))
			oneLine := fmt.Sprintf("OneLine-%d-%s", i, rapid.StringMatching(`[a-z0-9]{5}`).Draw(rt, fmt.Sprintf("col_%d", i)))
			if err := st.PutChat(&Chat{ID: cid, Name: cname, Kind: ckind, OneLine: oneLine}); err != nil {
				rt.Fatal(err)
			}
			dmBody := ""
			if ckind != "group" && rapid.Bool().Draw(rt, fmt.Sprintf("cdmsum_%d", i)) {
				dmBody = fmt.Sprintf("DMBody-%d-%s", i, rapid.StringMatching(`[a-z0-9]{6}`).Draw(rt, fmt.Sprintf("cdmbody_%d", i)))
				if err := st.PutSummary(KindChat, cid, "# "+cname+"\n\n"+dmBody+"\n"); err != nil {
					rt.Fatal(err)
				}
			}
			chatIDs = append(chatIDs, cid)
			if rapid.Bool().Draw(rt, fmt.Sprintf("chide_%d", i)) {
				hiddenSet[KindChat+"/"+cid] = true
				hiddenNeedles = append(hiddenNeedles, cid, cname)
				if ckind != "group" {
					hiddenPrivateDM = true
					hiddenNeedles = append(hiddenNeedles, oneLine)
					if dmBody != "" {
						hiddenNeedles = append(hiddenNeedles, dmBody)
					}
				}
			} else {
				visibleChatIDs = append(visibleChatIDs, cid)
				if dmBody != "" {
					visibleDMSummaries = append(visibleDMSummaries, dmBody)
				}
			}
		}

		var visibleProfileSources []string
		drawSources := func(tag string) []string {
			count := rapid.IntRange(1, 4).Draw(rt, tag+"_n")
			srcs := make([]string, 0, count)
			for i := range count {
				kind := rapid.SampledFrom([]string{KindChat, KindRecording, KindDoc, KindMeeting, KindEvent, KindProject, "literal"}).Draw(rt, fmt.Sprintf("%s_%d_k", tag, i))
				if kind == "literal" {
					s := "user"
					srcs = append(srcs, s)
					visibleProfileSources = append(visibleProfileSources, s)
					continue
				}
				id := fmt.Sprintf("src-%s-%d-%s", tag, i, rapid.StringMatching(`[a-z0-9]{4}`).Draw(rt, fmt.Sprintf("%s_%d_id", tag, i)))
				var ref string
				switch kind {
				case KindChat:
					ref = kind + "/" + id + "/messages/2026-12-20.md"
				case KindDoc:
					suffix := rapid.SampledFrom([]string{"", ".json", ".md"}).Draw(rt, fmt.Sprintf("%s_%d_dsuf", tag, i))
					ref = kind + "/" + id + suffix
				case KindMeeting, KindEvent:
					suffix := rapid.SampledFrom([]string{"", ".json"}).Draw(rt, fmt.Sprintf("%s_%d_msuf", tag, i))
					ref = kind + "/" + id + suffix
				default:
					ref = kind + "/" + id
				}
				srcs = append(srcs, ref)
				if rapid.Bool().Draw(rt, fmt.Sprintf("%s_%d_hide", tag, i)) {
					hiddenSet[kind+"/"+id] = true
					hiddenNeedles = append(hiddenNeedles, id)
				} else {
					visibleProfileSources = append(visibleProfileSources, ref)
				}
			}
			return srcs
		}

		profile := &PersonProfile{
			Facts:       []ProfileItem{{Text: "Fact item", Sources: drawSources("fact")}},
			Views:       []ProfileItem{{Text: "View item", Sources: drawSources("view")}},
			Inferences:  []ProfileItem{{Text: "Inference item", Basis: "Observed", Sources: drawSources("inf")}},
			Commitments: []ProfileCommitment{{Text: "Commitment item", Owes: "them", Sources: drawSources("com")}},
		}

		const pid = "person-rapid"
		if err := st.PutPerson(&Person{
			ID:       pid,
			Name:     "Rapid Person",
			Projects: projSlugs,
			Chats:    chatIDs,
		}); err != nil {
			rt.Fatal(err)
		}
		if _, err := e.Apply(KindPerson, pid, Update{Profile: profile}); err != nil {
			rt.Fatal(err)
		}

		d, err := e.Get(KindPerson, pid, 0)
		if err != nil {
			rt.Fatal(err)
		}
		hidden := func(kind, id string) bool { return hiddenSet[kind+"/"+id] }
		FilterDetail(d, hidden)

		metaStr := string(d.Meta)
		profBytes, _ := json.Marshal(d.Profiles)
		profStr := string(profBytes)
		for _, needle := range hiddenNeedles {
			if strings.Contains(d.Summary, needle) {
				rt.Fatalf("Summary leaked hidden %q:\n%s", needle, d.Summary)
			}
			if strings.Contains(metaStr, needle) {
				rt.Fatalf("Meta leaked hidden %q:\n%s", needle, metaStr)
			}
			if strings.Contains(profStr, needle) {
				rt.Fatalf("Profiles leaked hidden %q:\n%s", needle, profStr)
			}
		}
		if strings.Contains(d.Summary, "（出处：）") { // i18n-ignore: summary.md citation marker
			rt.Fatalf("Summary contains empty citation:\n%s", d.Summary)
		}
		for _, slug := range visibleProjectSlugs {
			if !strings.Contains(d.Summary, "projects/"+slug) {
				rt.Fatalf("Summary dropped visible project %q:\n%s", slug, d.Summary)
			}
		}
		for _, cid := range visibleChatIDs {
			if !strings.Contains(d.Summary, "chats/"+cid) {
				rt.Fatalf("Summary dropped visible chat %q:\n%s", cid, d.Summary)
			}
		}
		for _, src := range visibleProfileSources {
			if !strings.Contains(d.Summary, src) {
				rt.Fatalf("Summary dropped visible profile source %q:\n%s", src, d.Summary)
			}
		}
		if !hiddenPrivateDM {
			for _, body := range visibleDMSummaries {
				if !strings.Contains(d.Summary, body) {
					rt.Fatalf("Summary dropped visible DM body %q:\n%s", body, d.Summary)
				}
			}
		}

		// Idempotency invariant.
		summaryOnce := d.Summary
		metaOnce := string(d.Meta)
		FilterDetail(d, hidden)
		if d.Summary != summaryOnce || string(d.Meta) != metaOnce {
			rt.Fatalf("FilterDetail is not idempotent:\nonce=%q\ntwice=%q", summaryOnce, d.Summary)
		}
	})
}

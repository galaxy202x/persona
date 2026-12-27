package kbtools

import (
	"errors"
	"testing"
)

func TestKBGetRefReadsKBSearchPaths(t *testing.T) {
	for _, tc := range []struct {
		kind, id, path, section, day           string
		wantKind, wantID, wantSection, wantDay string
	}{
		{kind: "projects", id: "alpha", wantKind: "projects", wantID: "alpha"},
		{kind: "project", id: "alpha", wantKind: "projects", wantID: "alpha"},
		{id: "chats/c1/summary.md", wantKind: "chats", wantID: "c1", wantSection: "summary"},
		{id: "[original] chats/c1/summary.md", wantKind: "chats", wantID: "c1", wantSection: "summary"},
		{path: "people/p1", wantKind: "people", wantID: "p1"},
		{path: "/data/projects/alpha/meta.json", section: "log", wantKind: "projects", wantID: "alpha", wantSection: "log"},
		{kind: "chats", id: "chats/c1/notes.md", wantKind: "chats", wantID: "c1"},
		{kind: "moments", id: "m1", wantKind: "moments", wantID: "m1"}, // unknown kinds still reach the engine
		{id: "chats/c1/messages/2025-01-15.md", wantKind: "chats", wantID: "c1", wantSection: "messages", wantDay: "2025-01-15"},
		{id: "chats/c1/messages/2025-01-15.md:42", wantKind: "chats", wantID: "c1", wantSection: "messages", wantDay: "2025-01-15"},
		{id: "chats/c1/messages/2025-01-15.md:42-50", wantKind: "chats", wantID: "c1", wantSection: "messages", wantDay: "2025-01-15"},
		{id: "chats/c1/messages/2025-01-15.md#L42", wantKind: "chats", wantID: "c1", wantSection: "messages", wantDay: "2025-01-15"},
		{id: "chats/c1/messages/2025-01-15.md#L42-L50", wantKind: "chats", wantID: "c1", wantSection: "messages", wantDay: "2025-01-15"},
		{path: "[original] chats/c1/messages/2025-01-15.md:10", wantKind: "chats", wantID: "c1", wantSection: "messages", wantDay: "2025-01-15"},
		{path: "[original] chats/c1/messages/2025-01-15.md", wantKind: "chats", wantID: "c1", wantSection: "messages", wantDay: "2025-01-15"},
		{path: "/data/chats/c1/messages/2025-01-15.md", section: "all", wantKind: "chats", wantID: "c1", wantSection: "all", wantDay: "2025-01-15"},
		{id: "chat/c1/messages/2025-01-15.md", wantKind: "chats", wantID: "c1", wantSection: "messages", wantDay: "2025-01-15"},
		{id: "chats/c1/messages/2025-01-15.md", day: "2025-01-15", wantKind: "chats", wantID: "c1", wantSection: "messages", wantDay: "2025-01-15"},
		{id: "chats/c1/messages/2025-01-15.md", day: "2025-01-20", wantKind: "chats", wantID: "c1", wantSection: "messages", wantDay: "2025-01-20"},
		{id: "chats/c1/messages/2025-01-15.md", day: "not-a-day", wantKind: "chats", wantID: "c1", wantSection: "messages", wantDay: "not-a-day"},
		{id: "chats/c1/messages/not-a-day.md", wantKind: "chats", wantID: "c1"},
		{kind: "chats", id: "c1", day: " 2025-01-15 ", wantKind: "chats", wantID: "c1", wantDay: "2025-01-15"},
	} {
		kind, id, section, day, err := kbGetRef(tc.kind, tc.id, tc.path, tc.section, tc.day)
		if err != nil || kind != tc.wantKind || id != tc.wantID || section != tc.wantSection || day != tc.wantDay {
			t.Errorf("kbGetRef(%q, %q, %q, %q, %q) = %q, %q, %q, %q, %v; want %q, %q, %q, %q",
				tc.kind, tc.id, tc.path, tc.section, tc.day,
				kind, id, section, day, err,
				tc.wantKind, tc.wantID, tc.wantSection, tc.wantDay)
		}
	}
	if _, _, _, _, err := kbGetRef("", "alpha", "", "", ""); !errors.Is(err, errKBGetKind) {
		t.Fatalf("empty kind: %v", err)
	}
}

package orca

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// The chat whose folder a session's pages are read from, for any list, book and session:
//   - it is the session's: listed under one of its ids or, when none is, kept in the book under one;
//   - there is none only when no chat is the session's, and no chat that is was seen later;
//   - the same question gives the same chat.
func TestRapidChatOfIsTheSessionsOwn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "chats.json")
	id := rapid.SampledFrom([]string{"s1", "s2", "s3", "s4", ""})
	rapid.Check(t, func(t *rapid.T) {
		listed, entries, seen := map[string]string{}, []Entry{}, map[string]int64{}
		for n := range rapid.IntRange(0, 6).Draw(t, "chats") {
			chat := fmt.Sprintf("oc-%d", n)
			if rapid.Bool().Draw(t, "listed") {
				listed[chat] = id.Draw(t, "listed as")
			}
			if rapid.Bool().Draw(t, "in the book") {
				e := Entry{Orca: chat, Persona: rapid.SampledFrom([]string{"s1", "s2", "s3"}).Draw(t, "persona"), Provider: id.Draw(t, "provider"),
					Seen: int64(rapid.IntRange(0, 3).Draw(t, "seen"))}
				entries, seen[chat] = append(entries, e), e.Seen
			}
		}
		raw, err := json.Marshal(entries)
		if err == nil {
			err = os.WriteFile(path, raw, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
		ids := rapid.SliceOfN(id, 1, 2).Draw(t, "session")
		has := func(of string) bool { return of != "" && (of == ids[0] || of == ids[len(ids)-1]) }

		candidates := map[string]bool{}
		for chat, as := range listed {
			if has(as) {
				candidates[chat] = true
			}
		}
		if len(candidates) == 0 {
			for _, e := range entries {
				if has(e.Persona) || has(e.Provider) {
					candidates[e.Orca] = true
				}
			}
		}
		got := ChatOf(listed, path, ids...)
		if got == "" != (len(candidates) == 0) || got != "" && !candidates[got] {
			t.Fatalf("%v is chat %q, want one of %v", ids, got, candidates)
		}
		for chat := range candidates {
			if seen[chat] > seen[got] {
				t.Fatalf("%v is chat %q, but %q was seen later", ids, got, chat)
			}
		}
		for range 5 {
			if again := ChatOf(listed, path, ids...); again != got {
				t.Fatalf("%v is chat %q, then %q", ids, got, again)
			}
		}
	})
}

func TestRapidBookFlushThrottleAndBackwardClock(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		path := filepath.Join(t.TempDir(), "chats.json")
		b := OpenBook(path)
		cur := time.Unix(1_700_000_000, 0)
		var lastSaved time.Time
		expectedDisk := ""
		memTitle := ""
		dirty := false

		steps := rapid.IntRange(1, 6).Draw(rt, "steps")
		for i := range steps {
			if rapid.Bool().Draw(rt, "mutate") {
				memTitle = fmt.Sprintf("title-%d", i)
				b.Note(Entry{Orca: "oc-1", Agent: "claude", Title: memTitle}, cur)
				dirty = true
			}
			delta := time.Duration(rapid.IntRange(-20, 15).Draw(rt, "dt")) * time.Second
			cur = cur.Add(delta)
			force := rapid.Bool().Draw(rt, "force")
			b.Flush(cur, force)

			shouldFlush := dirty && (force || lastSaved.IsZero() || cur.Sub(lastSaved) < 0 || cur.Sub(lastSaved) >= 5*time.Second)
			if shouldFlush {
				lastSaved = cur
				expectedDisk = memTitle
				dirty = false
			}

			reloaded := OpenBook(path)
			e, ok := reloaded.Entry("oc-1")
			if expectedDisk == "" {
				if ok {
					rt.Fatalf("step %d: unexpected persisted entry %+v before flush", i, e)
				}
			} else if !ok || e.Title != expectedDisk {
				rt.Fatalf("step %d: disk entry = (%+v, %v), want title %q (force=%v delta=%v)", i, e, ok, expectedDisk, force, delta)
			}
		}
	})
}

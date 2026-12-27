package kbtools

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/meetingtools"
	"github.com/nwverse/persona/server/internal/kb"
)

func TestIndexedSearchSwitchesReaderWithoutRevealingHiddenCandidates(t *testing.T) {
	const args = `{"query":"waterwheel","kind":"docs"}`
	owner := context.Background()
	room := meetingtools.WithRoomScope(owner)
	group := WithScope(owner, NewScope([]string{"shared"}, nil, nil))
	run := func(t *testing.T, hidden string) []string {
		h := newHost(t)
		for _, id := range []string{"ordinary", "restricted"} {
			if id == "restricted" && hidden == "" {
				continue
			}
			title := "Archive"
			if id == "restricted" {
				title = hidden
			}
			if err := h.e.Store.PutItem(&kb.Item{Kind: kb.KindDoc, ID: id, Title: title, Content: "Example body", Sensitive: id == "restricted"}); err != nil {
				t.Fatal(err)
			}
			at := time.Now().Add(-time.Hour)
			if err := os.Chtimes(filepath.Join(h.e.Store.Dir, "docs", id+".json"), at, at); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := h.e.UpdateSearchIndex(owner); err != nil {
			t.Fatal(err)
		}
		var results []string
		for _, reader := range []struct {
			ctx     context.Context
			outward bool
		}{
			{owner, false}, {owner, true}, {room, false}, {group, false}, {owner, false}, {group, true},
		} {
			h.outward = reader.outward
			out := h.tool(t, reader.ctx, "kb_search", args)
			if reader.ctx == owner && !reader.outward {
				if strings.Contains(out, "restricted") != strings.Contains(hidden, "waterwheel") {
					t.Fatal(out)
				}
				continue
			}
			if strings.Contains(out, "restricted") || stopSearchHeader(t, out)["total_candidates"] != float64(0) {
				t.Fatal(out)
			}
			results = append(results, out)
		}
		return results
	}
	absent := run(t, "")
	for _, title := range []string{"waterwheel design", "unrelated design"} {
		for i, out := range run(t, title) {
			if out != absent[i] {
				t.Fatalf("reader %d distinguished a hidden document: %q vs %q", i, out, absent[i])
			}
		}
	}
}

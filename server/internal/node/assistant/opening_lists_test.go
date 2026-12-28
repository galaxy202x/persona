package assistant

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"pgregory.net/rapid"
)

// storeAsJSONB is a round trip through the hub's jsonb column, which keeps no key order.
func storeAsJSONB(t interface{ Fatalf(string, ...any) }, rec *record.OpeningRecord, drop ...string) *record.OpeningRecord {
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var fields map[string]any
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("decode: %v", err)
	}
	for _, key := range drop {
		delete(fields, key)
	}
	if raw, err = json.Marshal(fields); err != nil {
		t.Fatalf("encode: %v", err)
	}
	var out record.OpeningRecord
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}
	return &out
}

// TestOpeningListsRapidInvariants drives one conversation through catalog and skill changes, reconnects, restarts, writes
// of an older node and compactions. What it advertises stays the first bytes it advertised, until a compaction.
func TestOpeningListsRapidInvariants(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		// Keys out of alphabetical order: a list kept as an object would come back changed.
		catalog := func(version int) string { return fmt.Sprintf(`{"z":%d,"a":"<tool & 工具>"}`, version) }
		version := 1
		_, stored := record.CaptureOpening(false, record.NewOpeningInputs("fixed", "", "", "", ""))
		stored = stored.WithSkillList("skills 1")
		process := &ListedTools{}
		first, pinned := process.Offer("", nil, stored, false, catalog(version))
		if !pinned {
			t.Fatalf("a new conversation's first list is not kept")
		}
		stored = stored.WithToolList(process.List(""), "d1")
		skills, digest := stored.SkillList(), "d1"

		for range rapid.IntRange(1, 40).Draw(t, "steps") {
			switch rapid.SampledFrom([]string{"catalog", "reconnect", "restart", "older node", "compact", "send"}).Draw(t, "op") {
			case "catalog":
				version++
			case "reconnect":
				if stored.NeedsRefresh() && process.List("") == "" {
					continue // no process between a restart and the send that refreshes the record
				}
				if got, _ := process.Offer("", stored, nil, false, catalog(version)); got != first {
					t.Fatalf("reconnect advertises %q, want %q", got, first)
				}
			case "restart":
				stored, process = storeAsJSONB(t, stored), &ListedTools{}
				if stored.NeedsRefresh() {
					continue // the next send starts its process
				}
				if got, _ := process.Offer("", stored, nil, false, ""); got != first {
					t.Fatalf("restart knows %q, want %q", got, first)
				}
				if got, _ := process.Offer("", stored, nil, false, catalog(version)); got != first {
					t.Fatalf("restart advertises %q, want %q", got, first)
				}
			case "older node":
				stored = record.MergeOpening(stored, storeAsJSONB(t, stored, "tool_list", "tool_digest", "skill_list"))
			case "compact":
				stored = record.MarkOpeningCompacted(stored, false)
			case "send":
				_, next, _ := record.ResolveOpening(stored, false, record.NewOpeningInputs("fixed", "", "", "", ""))
				if next.Refreshes(stored) != stored.NeedsRefresh() {
					t.Fatalf("a send refreshes without a compaction, or not after one")
				}
				if next.Refreshes(stored) {
					next, process = next.WithSkillList(fmt.Sprintf("skills %d", version)), &ListedTools{}
					first, _ = process.Offer("", stored, next, false, catalog(version))
					if first != catalog(version) {
						t.Fatalf("after a compaction %q is advertised, want the current %q", first, catalog(version))
					}
					skills, digest = fmt.Sprintf("skills %d", version), fmt.Sprintf("d%d", version)
				}
				stored = record.PersistOpening(stored, next.WithToolList(process.List(""), fmt.Sprintf("d%d", version)), false)
			}
			// A process started after the catalog moved on has another digest than the list it advertises.
			if !stored.NeedsRefresh() && stored.ListDigest("launched later") != digest {
				t.Fatalf("the list stands for catalog %q, want %q", stored.ListDigest("launched later"), digest)
			}
			if stored.SkillList() != skills || !stored.NeedsRefresh() && stored.ToolList() != first {
				t.Fatalf("record holds %q and %q, want %q and %q", stored.ToolList(), stored.SkillList(), first, skills)
			}
		}
	})
}

func TestListsWithoutARecordFollowTheCatalog(t *testing.T) {
	var process ListedTools
	for _, offered := range []string{"one", "two"} {
		if list, pinned := process.Offer("", nil, nil, false, offered); list != offered || pinned {
			t.Fatalf("offered %q: %q, pinned %t", offered, list, pinned)
		}
	}
	_, rec := record.CaptureOpening(false, record.OpeningInputs{})
	if list, _ := process.Offer("", rec, nil, false, ""); list != "" {
		t.Fatalf("a record without a list answers %q", list)
	}
	if got := rec.WithToolList(process.List(""), "").ToolList(); got != "two" {
		t.Fatalf("recorded %q, want the list last advertised", got)
	}
	if list, pinned := process.Offer("", rec, rec, true, "before any message"); list != "before any message" || pinned {
		t.Fatalf("a list no model saw is kept: %q, %t", list, pinned)
	}
	if isolated := record.PersistOpening(rec, rec.WithToolList("owner's", ""), true); isolated != nil {
		t.Fatalf("a guest or visitor keeps a record: %+v", isolated)
	}
}

func TestRuntimeSkillListIsFrozenAndHidesTheSharedOnes(t *testing.T) {
	cwd := t.TempDir()
	root := filepath.Join(cwd, ".agents", "skills")
	write := func(name, header, body string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Join(root, name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, name, "SKILL.md"), []byte("---\n"+header+"\n---\n"+body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("alpha", "name: alpha\ndescription: First", "one")
	write("beta", "name: beta\ndescription: Second\nuser-invocable: false", "two")
	write("manual", "name: manual\ndescription: Typed by people only\ndisable-model-invocation: true", "three")
	write("broken", "name: [", "four")
	outside := t.TempDir()
	if err := os.WriteFile(filepath.Join(outside, "SKILL.md"), []byte("---\nname: outside\ndescription: Elsewhere\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	inside := filepath.Join(cwd, ".claude", "skills", "guide")
	if err := os.MkdirAll(inside, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(inside, "SKILL.md"), []byte("---\nname: guide\ndescription: Linked\n---\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"outside": outside, "guide": inside} {
		if err := os.Symlink(target, filepath.Join(root, name)); err != nil {
			t.Skipf("symlinks: %v", err)
		}
	}
	_, rec := record.CaptureOpening(false, record.NewOpeningInputs("fixed", "", "", "", ""))
	rec = WithRuntimeSkills(rec, cwd, t.Logf)
	first := rec.SkillList()
	for _, want := range []string{"- alpha (" + filepath.Join(root, "alpha", "SKILL.md") + "): First", "- beta (" + filepath.Join(root, "beta", "SKILL.md") + "): Second", "- guide (" + filepath.Join(root, "guide", "SKILL.md") + "): Linked"} {
		if !strings.Contains(first, want) {
			t.Fatalf("list lacks %q:\n%s", want, first)
		}
	}
	if strings.Contains(first, "manual") || strings.Contains(first, "outside") {
		t.Fatalf("a skill closed to models or outside the workspace is listed:\n%s", first)
	}

	write("alpha", "name: alpha\ndescription: Replaced", "new body")
	write("gamma", "name: gamma\ndescription: Added", "five")
	if err := os.RemoveAll(filepath.Join(root, "beta")); err != nil {
		t.Fatal(err)
	}
	if got := WithRuntimeSkills(storeAsJSONB(t, rec), cwd, t.Logf).SkillList(); got != first {
		t.Fatalf("the list changed under an open conversation:\n%s", got)
	}
	hidden := RuntimeOpening(true, rec, cwd).HideSkills
	for _, name := range []string{"alpha", "gamma", "manual"} {
		if !slices.Contains(hidden, filepath.Join(root, name)) {
			t.Fatalf("%s is not hidden: %v", name, hidden)
		}
	}
	_, plain := record.CaptureOpening(false, record.OpeningInputs{})
	if got := RuntimeOpening(true, plain, cwd); got == nil || got.HideSkills != nil {
		t.Fatalf("a record without a skill list hides skills: %+v", got)
	}
	if RuntimeOpening(true, nil, cwd) != nil || RuntimeOpening(false, rec, cwd) != nil {
		t.Fatal("a runtime is told of a record that is not there, or that it does not take")
	}
}

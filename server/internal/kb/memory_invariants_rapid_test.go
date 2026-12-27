package kb

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"pgregory.net/rapid"
)

func TestProjectMemoryCoreInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		st, err := NewStore(dir)
		if err != nil {
			rt.Fatal(err)
		}
		e := &Engine{Store: st}
		const slug = "proj-rapid"
		if err := st.PutProject(&Project{Slug: slug, Name: "Rapid Project", Status: "active"}); err != nil {
			rt.Fatal(err)
		}
		memPath := st.Path(KindProject, slug, "memory.jsonl")
		now := time.Date(2026, 12, 20, 10, 0, 0, 0, time.UTC)

		type recMeta struct {
			id           string
			kind         string
			hasInlineDec bool
		}
		var written []recMeta
		byID := map[string]recMeta{}
		superseded := map[string]bool{}
		tombstoned := map[string]bool{}
		tombstoneIDs := map[string]bool{}
		nextSeq := 1

		steps := rapid.IntRange(3, 10).Draw(rt, "steps")
		for step := 0; step < steps; step++ {
			op := rapid.SampledFrom([]string{"append", "duplicate", "retire", "corrupt_line", "readonly_check"}).Draw(rt, fmt.Sprintf("op_%d", step))
			switch op {
			case "append":
				kind := rapid.SampledFrom([]string{ProjectMemoryOutcome, ProjectMemoryDecision, ProjectMemoryPitfall, ""}).Draw(rt, fmt.Sprintf("kind_%d", step))
				id := fmt.Sprintf("rec-%d", nextSeq)
				nextSeq++
				rec := ProjectMemoryRecord{
					ID:         id,
					Type:       kind,
					RecordedAt: now.Add(time.Duration(step) * time.Second).Format(time.RFC3339Nano),
				}
				var hasInline bool
				switch kind {
				case "", ProjectMemoryOutcome:
					rec.Conclusion = fmt.Sprintf("outcome-%d", nextSeq)
					if rapid.Bool().Draw(rt, fmt.Sprintf("inline_dec_%d", step)) {
						rec.Decision = fmt.Sprintf("inline-choice-%d", nextSeq)
						hasInline = true
					}
				case ProjectMemoryDecision:
					rec.Question = fmt.Sprintf("q-%d", nextSeq)
					rec.Decision = fmt.Sprintf("choice-%d", nextSeq)
				case ProjectMemoryPitfall:
					rec.Conclusion = fmt.Sprintf("pitfall-%d", nextSeq)
				}
				if len(written) > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("supersede_%d", step)) {
					pick := written[rapid.IntRange(0, len(written)-1).Draw(rt, fmt.Sprintf("sup_idx_%d", step))]
					rec.SupersedesID = pick.id
					superseded[pick.id] = true
				}
				if err := e.AppendProjectMemory(slug, rec); err != nil {
					rt.Fatalf("AppendProjectMemory(%s): %v", id, err)
				}
				m := recMeta{id: id, kind: kind, hasInlineDec: hasInline}
				written = append(written, m)
				byID[id] = m

			case "duplicate":
				if len(written) == 0 {
					continue
				}
				pick := written[rapid.IntRange(0, len(written)-1).Draw(rt, fmt.Sprintf("dup_idx_%d", step))]
				before, _ := os.ReadFile(memPath)
				if err := e.AppendProjectMemory(slug, ProjectMemoryRecord{
					ID:         pick.id,
					Type:       pick.kind,
					Conclusion: "duplicate must be ignored",
				}); err != nil {
					rt.Fatalf("duplicate AppendProjectMemory(%s): %v", pick.id, err)
				}
				after, _ := os.ReadFile(memPath)
				if string(after) != string(before) {
					rt.Fatalf("duplicate append modified memory.jsonl for %s", pick.id)
				}

			case "retire":
				if len(written) == 0 {
					continue
				}
				pick := written[rapid.IntRange(0, len(written)-1).Draw(rt, fmt.Sprintf("ret_idx_%d", step))]
				targetID := pick.id
				if pick.hasInlineDec && rapid.Bool().Draw(rt, fmt.Sprintf("ret_legacy_%d", step)) {
					targetID = pick.id + legacyDecisionIDSuffix
				}
				before, _ := os.ReadFile(memPath)
				tomb, status, err := e.RetireProjectMemoryDetailed(slug, targetID, "rapid retire", ProjectMemoryOwner, now.Add(time.Duration(step)*time.Second))
				if err != nil {
					rt.Fatalf("RetireProjectMemoryDetailed(%s): %v", targetID, err)
				}
				after, _ := os.ReadFile(memPath)
				switch {
				case tombstoned[targetID]:
					if status != retireStatusAlready || string(after) != string(before) {
						rt.Fatalf("repeat retire %s: status=%q changed=%v", targetID, status, string(after) != string(before))
					}
				case superseded[targetID] || (strings.HasSuffix(targetID, legacyDecisionIDSuffix) && superseded[pick.id]):
					if status != retireStatusHidden || string(after) != string(before) {
						rt.Fatalf("hidden retire %s: status=%q changed=%v", targetID, status, string(after) != string(before))
					}
				default:
					if status != retireStatusCreated || tomb.ID == "" {
						rt.Fatalf("fresh retire %s: status=%q tomb=%+v", targetID, status, tomb)
					}
					tombstoned[targetID] = true
					superseded[targetID] = true
					tombstoneIDs[tomb.ID] = true
				}

			case "corrupt_line":
				garbage := rapid.SampledFrom([]string{
					"{}\n",
					`{"unknown":1}` + "\n",
					`{"id":` + "",
					"not-json-at-all",
				}).Draw(rt, fmt.Sprintf("garbage_%d", step))
				if err := os.MkdirAll(st.path(KindProject, slug), 0o700); err != nil {
					rt.Fatal(err)
				}
				f, err := os.OpenFile(memPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
				if err != nil {
					rt.Fatal(err)
				}
				_, werr := f.WriteString(garbage)
				cerr := f.Close()
				if werr != nil || cerr != nil {
					rt.Fatalf("inject corrupt line: %v %v", werr, cerr)
				}

			case "readonly_check":
				ro, err := OpenReadOnly(dir)
				if err != nil {
					rt.Fatalf("OpenReadOnly: %v", err)
				}
				roEng := &Engine{Store: ro}
				before, _ := os.ReadFile(memPath)
				if err := roEng.AppendProjectMemory(slug, ProjectMemoryRecord{ID: "ro-rec", Type: ProjectMemoryPitfall, Conclusion: "denied"}); !errors.Is(err, ErrReadOnly) {
					rt.Fatalf("read-only AppendProjectMemory = %v, want ErrReadOnly", err)
				}
				if _, _, err := roEng.RetireProjectMemoryDetailed(slug, "ro-rec", "", ProjectMemoryOwner, now); !errors.Is(err, ErrReadOnly) {
					rt.Fatalf("read-only RetireProjectMemoryDetailed = %v, want ErrReadOnly", err)
				}
				after, _ := os.ReadFile(memPath)
				if string(after) != string(before) {
					rt.Fatal("read-only operations modified memory.jsonl")
				}
			}

			// Invariant checks after every step.
			if e.ProjectMemoryHas(slug, "") {
				rt.Fatal("ProjectMemoryHas matched empty ID")
			}
			for _, rec := range e.ProjectMemory(slug, 64) {
				if rec.ID == "" {
					rt.Fatalf("ProjectMemory yielded empty-ID record: %+v", rec)
				}
			}
			eff := e.ProjectMemoryEffective(slug)
			for _, item := range eff {
				if item.ID == "" || superseded[item.ID] || tombstoneIDs[item.ID] {
					rt.Fatalf("ProjectMemoryEffective leaked invalid/superseded item: %+v", item)
				}
				if base, ok := strings.CutSuffix(item.ID, legacyDecisionIDSuffix); ok && superseded[base] {
					rt.Fatalf("ProjectMemoryEffective leaked legacy decision of superseded outcome: %+v", item)
				}
			}
			disp, ok := e.ProjectMemoryForDispatch(slug, 32, 32, 32)
			if len(written) == 0 && ok {
				rt.Fatalf("ProjectMemoryForDispatch returned ok=true with zero valid records: %+v", disp)
			}
			for _, r := range disp.Outcomes {
				if r.ID == "" || superseded[r.ID] {
					rt.Fatalf("dispatch leaked empty/superseded outcome: %+v", r)
				}
			}
			for _, r := range disp.Decisions {
				if r.ID == "" || superseded[r.ID] {
					rt.Fatalf("dispatch leaked empty/superseded decision: %+v", r)
				}
				if base, has := strings.CutSuffix(r.ID, legacyDecisionIDSuffix); has && superseded[base] {
					rt.Fatalf("dispatch leaked legacy decision of superseded outcome: %+v", r)
				}
			}
			for _, r := range disp.Pitfalls {
				if r.ID == "" || superseded[r.ID] {
					rt.Fatalf("dispatch leaked empty/superseded pitfall: %+v", r)
				}
			}
		}

		// Bounded concurrent read/write pass on the final state.
		var wg sync.WaitGroup
		wg.Add(2)
		go func() {
			defer wg.Done()
			for i := 0; i < 4; i++ {
				_ = e.AppendProjectMemory(slug, ProjectMemoryRecord{
					ID:         fmt.Sprintf("conc-%d", i),
					Type:       ProjectMemoryPitfall,
					Conclusion: "concurrent pitfall",
				})
			}
		}()
		go func() {
			defer wg.Done()
			for i := 0; i < 4; i++ {
				for _, r := range e.ProjectMemory(slug, 16) {
					if r.ID == "" {
						t.Errorf("concurrent ProjectMemory returned empty ID")
					}
				}
				_, _ = e.ProjectMemoryForDispatch(slug, 8, 8, 8)
			}
		}()
		wg.Wait()
	})
}

func TestAgentPlacementAndMergeTrashInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := t.TempDir()
		st, err := NewStore(dir)
		if err != nil {
			rt.Fatal(err)
		}
		e := &Engine{Store: st, Logf: func(string, ...any) {}}

		// Build a 2..5 node acyclic merge forest: node i (i > 0) may be live or merged into some j < i.
		n := rapid.IntRange(2, 5).Draw(rt, "projects")
		slugs := make([]string, n)
		mergedInto := make([]string, n)
		for i := 0; i < n; i++ {
			slugs[i] = fmt.Sprintf("p%d", i)
			p := &Project{Slug: slugs[i], Name: fmt.Sprintf("Project %d", i), Status: "active"}
			if i > 0 && rapid.Bool().Draw(rt, fmt.Sprintf("merged_%d", i)) {
				parentIdx := rapid.IntRange(0, i-1).Draw(rt, fmt.Sprintf("parent_%d", i))
				p.Status = "merged"
				p.MergedInto = slugs[parentIdx]
				mergedInto[i] = slugs[parentIdx]
			}
			if err := st.PutProject(p); err != nil {
				rt.Fatal(err)
			}
		}

		// Place an agent on node 0 (guaranteed live root) and verify slice isolation.
		placed, err := e.PlaceAgent("box", "sess", []string{slugs[0]})
		if err != nil || !slices.Equal(placed, []string{slugs[0]}) {
			rt.Fatalf("PlaceAgent(%s) = %v, %v", slugs[0], placed, err)
		}
		placed[0] = "tampered"
		gotPl, ok := e.AgentPlacement("box", "sess")
		if !ok || !slices.Equal(gotPl.Projects, []string{slugs[0]}) {
			rt.Fatalf("slice mutation leaked into cache: %+v", gotPl)
		}

		// Expected transitive closure of slugs[0].
		wantMerged := []string{}
		for i := 1; i < n; i++ {
			cur := slugs[i]
			for cur != "" && cur != slugs[0] {
				idx := -1
				for k, s := range slugs {
					if s == cur {
						idx = k
						break
					}
				}
				if idx < 0 {
					break
				}
				cur = mergedInto[idx]
			}
			if cur == slugs[0] {
				wantMerged = append(wantMerged, slugs[i])
			}
		}
		slices.Sort(wantMerged)

		// Read-only store must refuse delete and place with ErrReadOnly.
		ro, err := OpenReadOnly(dir)
		if err != nil {
			rt.Fatal(err)
		}
		roEng := &Engine{Store: ro, Logf: func(string, ...any) {}}
		if _, err := roEng.PlaceAgent("box", "sess", []string{slugs[0]}); !errors.Is(err, ErrReadOnly) {
			rt.Fatalf("read-only PlaceAgent = %v, want ErrReadOnly", err)
		}
		if _, err := roEng.DeleteProject(slugs[0], time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)); !errors.Is(err, ErrReadOnly) {
			rt.Fatalf("read-only DeleteProject = %v, want ErrReadOnly", err)
		}

		entry, err := e.DeleteProject(slugs[0], time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC))
		if err != nil {
			rt.Fatalf("DeleteProject(%s): %v", slugs[0], err)
		}
		gotMerged := slices.Clone(entry.Merged)
		slices.Sort(gotMerged)
		if !slices.Equal(gotMerged, wantMerged) {
			rt.Fatalf("DeleteProject merged = %v, want transitive closure %v", gotMerged, wantMerged)
		}

		// No surviving project may have a dangling MergedInto pointer to any deleted slug.
		deletedSet := map[string]bool{slugs[0]: true}
		for _, m := range wantMerged {
			deletedSet[m] = true
		}
		for _, rem := range st.Projects() {
			if deletedSet[rem.Slug] {
				rt.Fatalf("deleted project %q remained on disk", rem.Slug)
			}
			if deletedSet[rem.MergedInto] {
				rt.Fatalf("surviving project %q points to deleted target %q", rem.Slug, rem.MergedInto)
			}
		}
		if _, ok := e.AgentPlacement("box", "sess"); ok {
			rt.Fatal("placement for deleted root survived DeleteProject")
		}

		// RestoreProject must restore the full chain intact.
		if _, err := e.RestoreProject(entry.ID); err != nil {
			rt.Fatalf("RestoreProject(%s): %v", entry.ID, err)
		}
		for i, slug := range slugs {
			p, ok := st.Project(slug)
			if !ok {
				rt.Fatalf("project %q missing after restore", slug)
			}
			if p.MergedInto != mergedInto[i] {
				rt.Fatalf("project %q MergedInto=%q after restore, want %q", slug, p.MergedInto, mergedInto[i])
			}
		}
		if got := slugsOf(e.ProjectsForAgent("box", "sess", "")); !slices.Equal(got, []string{slugs[0]}) {
			rt.Fatalf("restored placement = %v, want [%s]", got, slugs[0])
		}
	})
}

func TestIndexEscapingAndDetailFilterInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		st, err := NewStore(t.TempDir())
		if err != nil {
			rt.Fatal(err)
		}
		mdNoise := rapid.StringMatching(`[a-zA-Z0-9 \[\]\(\)\\./:_-]{1,40}`).Draw(rt, "one_line")
		noteNoise := rapid.StringMatching(`[a-zA-Z0-9 \[\]\(\)\\./:_-]{1,40}`).Draw(rt, "topic_note")
		if err := st.PutProject(&Project{
			Slug:    "proj-x",
			Name:    "Proj X",
			Status:  "active",
			OneLine: mdNoise + " [ref](missing.md) " + mdNoise,
		}); err != nil {
			rt.Fatal(err)
		}
		if err := writeJSON(st.path(KindTopic, "topic-x", "meta.json"), &Topic{
			Slug:   "topic-x",
			Name:   "Topic X",
			Points: 1,
			Note:   noteNoise + " [bad](../escape.md) " + noteNoise,
		}); err != nil {
			rt.Fatal(err)
		}
		if _, err := st.WriteIndex(); err != nil {
			rt.Fatal(err)
		}
		dead, err := st.VerifyIndex()
		if err != nil {
			rt.Fatal(err)
		}
		if len(dead) != 0 {
			rt.Fatalf("VerifyIndex failed on generated INDEX.md: dead=%v oneLine=%q note=%q", dead, mdNoise, noteNoise)
		}

		// FilterDetail invariant: hidden IDs never survive in Links, Removed, Sources, or Meta.
		secretChat := "chat-sec-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "sec_chat")
		secretProj := "proj-sec-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "sec_proj")
		visibleChat := "chat-vis-" + rapid.StringMatching(`[a-z0-9]{4,8}`).Draw(rt, "vis_chat")
		hidden := func(kind, id string) bool {
			return (kind == KindChat && id == secretChat) || (kind == KindProject && id == secretProj)
		}
		rawMeta := fmt.Sprintf(
			`{"slug":"proj-x","chats":[%q,%q],"provenance":{"goal":{"by":"ext:a","evidence":[{"chat":%q,"day":"2026-12-20"},{"chat":%q,"day":"2026-12-20"}]}},"merge":{"chats":[%q,%q],"children":[{"slug":%q,"from":"proj-x","to":"proj-ok"}]}}`,
			visibleChat, secretChat, secretChat, visibleChat, visibleChat, secretChat, secretProj,
		)
		d := &Detail{
			Kind:  KindProject,
			ID:    "proj-x",
			Meta:  []byte(rawMeta),
			Links: []Entry{{Kind: KindChat, ID: secretChat}, {Kind: KindChat, ID: visibleChat}},
			Sources: []kbwire.ProjectSource{
				{ID: "s1", Refs: []string{KindChat + "/" + secretChat}},
				{ID: "s2", Refs: []string{KindChat + "/" + visibleChat}},
			},
		}
		FilterDetail(d, hidden)
		metaStr := string(d.Meta)
		if strings.Contains(metaStr, secretChat) || strings.Contains(metaStr, secretProj) {
			rt.Fatalf("FilterDetail leaked hidden entity in Meta: %s", metaStr)
		}
		if !strings.Contains(metaStr, visibleChat) {
			rt.Fatalf("FilterDetail dropped visible entity %q: %s", visibleChat, metaStr)
		}
		if len(d.Links) != 1 || d.Links[0].ID != visibleChat {
			rt.Fatalf("FilterDetail Links = %+v", d.Links)
		}
		if len(d.Sources) != 1 || d.Sources[0].ID != "s2" {
			rt.Fatalf("FilterDetail Sources = %+v", d.Sources)
		}
	})
}

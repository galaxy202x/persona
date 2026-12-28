package kb

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
	"pgregory.net/rapid"
)

func TestPutExtensionRecordingResolvesMergedProjectsToLiveTarget(t *testing.T) {
	e := goldenEngine(t, nil)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, goldenZone)

	for _, p := range []*Project{
		{Slug: "p0", Name: "P Zero", Status: "merged", MergedInto: "p1"},
		{Slug: "p1", Name: "P One", Status: "merged", MergedInto: "live"},
		{Slug: "live", Name: "Live Project", Status: "active"},
		{Slug: "cyc-a", Name: "Cycle A", Status: "merged", MergedInto: "cyc-b"},
		{Slug: "cyc-b", Name: "Cycle B", Status: "merged", MergedInto: "cyc-a"},
		{Slug: "dangling", Name: "Dangling", Status: "merged", MergedInto: "missing"},
	} {
		if err := e.Store.PutProject(p); err != nil {
			t.Fatal(err)
		}
	}

	id := "11111111-1111-4111-8111-111111111111"
	w := extMinutesWrite(id, now.Add(-time.Hour), "# Sync notes")
	w.Projects = []string{"p0", "live"}
	if _, err := e.PutExtensionRecording(w, "minutes-ext", now); err != nil {
		t.Fatalf("PutExtensionRecording(merged chain): %v", err)
	}

	r, ok := e.Store.Recording(id)
	if !ok {
		t.Fatal("recording not stored")
	}
	if !slices.Equal(r.Projects, []string{"live"}) {
		t.Fatalf("recording projects = %v, want [live]", r.Projects)
	}
	recRef := KindRecording + "/" + id
	if live, _ := e.Store.Project("live"); !slices.Contains(live.Items, recRef) {
		t.Fatalf("live project missing recording ref: %v", live.Items)
	}
	for _, dead := range []string{"p0", "p1"} {
		if p, _ := e.Store.Project(dead); len(p.Items) != 0 {
			t.Fatalf("merged project %q mutated with items %v", dead, p.Items)
		}
	}

	// Rewriting with the canonical live slug must be idempotent (unchanged).
	wLive := extMinutesWrite(id, now.Add(-time.Hour), "# Sync notes")
	wLive.Projects = []string{"live"}
	again, err := e.PutExtensionRecording(wLive, "minutes-ext", now.Add(time.Minute))
	if err != nil || !again.Unchanged {
		t.Fatalf("idempotent rewrite via live slug: res=%+v err=%v", again, err)
	}

	// Cyclic and dangling merged projects must fail with ErrBadRecording.
	for i, badSlug := range []string{"cyc-a", "dangling"} {
		badID := fmt.Sprintf("2222222%d-2222-4222-8222-222222222222", i)
		bw := extMinutesWrite(badID, now.Add(-time.Hour), "# Bad link")
		bw.Projects = []string{badSlug}
		if _, err := e.PutExtensionRecording(bw, "minutes-ext", now); !errors.Is(err, ErrBadRecording) {
			t.Fatalf("PutExtensionRecording(%q): err = %v, want ErrBadRecording", badSlug, err)
		}
		if _, exists := e.Store.Recording(badID); exists {
			t.Fatalf("refused write for %q left a recording on disk", badSlug)
		}
	}
}

func TestPutExtensionRecordingHonorsProjectSideItemExclusion(t *testing.T) {
	e := goldenEngine(t, nil)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, goldenZone)
	id := "33333333-3333-4333-8333-333333333333"
	recRef := KindRecording + "/" + id

	if err := e.Store.PutProject(&Project{
		Slug:   "proj-excluded",
		Name:   "Project Excluded",
		Status: "active",
		Tagging: Tagging{
			Excluded: map[string][]string{"items": {recRef}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&Project{
		Slug:   "rec-excluded",
		Name:   "Recording Excluded",
		Status: "active",
	}); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.PutProject(&Project{
		Slug:   "allowed",
		Name:   "Allowed",
		Status: "active",
	}); err != nil {
		t.Fatal(err)
	}

	// Seed the recording first and exclude rec-excluded on the recording side.
	seed := extMinutesWrite(id, now.Add(-2*time.Hour), "# Seed")
	if _, err := e.PutExtensionRecording(seed, "minutes-ext", now); err != nil {
		t.Fatal(err)
	}
	if err := e.Store.editTagging(KindRecording, id, func(tg *Tagging) bool {
		tg.Excluded = map[string][]string{"projects": {"rec-excluded"}}
		return true
	}); err != nil {
		t.Fatal(err)
	}

	upd := extMinutesWrite(id, now.Add(-2*time.Hour), "# Updated notes")
	upd.Projects = []string{"proj-excluded", "rec-excluded", "allowed"}
	if _, err := e.PutExtensionRecording(upd, "minutes-ext", now.Add(time.Minute)); err != nil {
		t.Fatalf("PutExtensionRecording: %v", err)
	}

	r, ok := e.Store.Recording(id)
	if !ok {
		t.Fatal("recording missing")
	}
	if !slices.Equal(r.Projects, []string{"allowed"}) {
		t.Fatalf("recording projects = %v, want [allowed]", r.Projects)
	}
	if p, _ := e.Store.Project("proj-excluded"); slices.Contains(p.Items, recRef) {
		t.Fatalf("project-side exclusion bypassed: proj-excluded.Items = %v", p.Items)
	}
	if p, _ := e.Store.Project("rec-excluded"); slices.Contains(p.Items, recRef) {
		t.Fatalf("recording-side exclusion bypassed: rec-excluded.Items = %v", p.Items)
	}
	if p, _ := e.Store.Project("allowed"); !slices.Contains(p.Items, recRef) {
		t.Fatalf("allowed project missing recording ref: %v", p.Items)
	}
}

func TestPutExtensionRecordingConcurrentProjectRemovalReturnsBadRecording(t *testing.T) {
	e := goldenEngine(t, nil)
	now := time.Date(2026, 12, 10, 12, 0, 0, 0, goldenZone)
	if err := e.Store.PutProject(&Project{Slug: "ephemeral", Name: "Ephemeral", Status: "active"}); err != nil {
		t.Fatal(err)
	}

	id := "44444444-4444-4444-8444-444444444444"
	w := extMinutesWrite(id, now.Add(-time.Hour), "# Concurrent removal")
	w.Projects = []string{"ephemeral"}

	// Hold recMu so PutExtensionRecording passes checkRecordingWrite and blocks before acquiring recMu.
	e.Store.recMu.Lock()
	done := make(chan error, 1)
	go func() {
		_, err := e.PutExtensionRecording(w, "minutes-ext", now)
		done <- err
	}()

	// Wait briefly for the goroutine to finish checkRecordingWrite and wait on recMu, then delete the project.
	time.Sleep(40 * time.Millisecond)
	if _, err := e.DeleteProject("ephemeral", now); err != nil {
		e.Store.recMu.Unlock()
		t.Fatal(err)
	}
	e.Store.recMu.Unlock()

	err := <-done
	if !errors.Is(err, ErrBadRecording) {
		t.Fatalf("PutExtensionRecording after concurrent project deletion: err = %v, want ErrBadRecording", err)
	}
	if _, ok := e.Store.Recording(id); ok {
		t.Fatal("refused write created a recording on disk")
	}
}

func TestPutExtensionRecordingProjectLinkInvariantRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		e := goldenEngine(t, nil)
		now := time.Date(2026, 12, 10, 12, 0, 0, 0, goldenZone)
		id := "55555555-5555-4555-8555-555555555556"
		recRef := KindRecording + "/" + id

		// Build a small graph of 3 live targets, 2 merged chains into them, and 1 dangling merged project.
		liveSlugs := []string{"live-0", "live-1", "live-2"}
		projExcluded := map[string]bool{}
		recExcluded := map[string]bool{}
		for _, slug := range liveSlugs {
			exProj := rapid.Bool().Draw(rt, "projExcl_"+slug)
			exRec := rapid.Bool().Draw(rt, "recExcl_"+slug)
			projExcluded[slug] = exProj
			recExcluded[slug] = exRec
			p := &Project{Slug: slug, Name: "Name " + slug, Status: "active"}
			if exProj {
				p.Excluded = map[string][]string{"items": {recRef}}
			}
			if err := e.Store.PutProject(p); err != nil {
				rt.Fatal(err)
			}
		}

		// Multi-hop merged projects pointing to random live targets.
		m0Target := rapid.SampledFrom(liveSlugs).Draw(rt, "m0Target")
		m1Target := rapid.SampledFrom(liveSlugs).Draw(rt, "m1Target")
		for _, p := range []*Project{
			{Slug: "hop-1", Name: "Hop One", Status: "merged", MergedInto: m0Target},
			{Slug: "hop-2", Name: "Hop Two", Status: "merged", MergedInto: "hop-1"},
			{Slug: "merged-direct", Name: "Merged Direct", Status: "merged", MergedInto: m1Target},
			{Slug: "dead-merge", Name: "Dead Merge", Status: "merged", MergedInto: "nonexistent"},
		} {
			if err := e.Store.PutProject(p); err != nil {
				rt.Fatal(err)
			}
		}

		// Seed recording with any recording-side exclusions.
		seed := extMinutesWrite(id, now.Add(-2*time.Hour), "# Initial")
		if _, err := e.PutExtensionRecording(seed, "minutes-ext", now); err != nil {
			rt.Fatal(err)
		}
		var recExclList []string
		for _, slug := range liveSlugs {
			if recExcluded[slug] {
				recExclList = append(recExclList, slug)
			}
		}
		if len(recExclList) > 0 {
			if err := e.Store.editTagging(KindRecording, id, func(tg *Tagging) bool {
				tg.Excluded = map[string][]string{"projects": recExclList}
				return true
			}); err != nil {
				rt.Fatal(err)
			}
		}

		pool := []string{"live-0", "live-1", "live-2", "hop-1", "hop-2", "merged-direct", "dead-merge"}
		reqProjects := rapid.SliceOfN(rapid.SampledFrom(pool), 1, 5).Draw(rt, "reqProjects")

		resolveMap := map[string]string{
			"live-0":        "live-0",
			"live-1":        "live-1",
			"live-2":        "live-2",
			"hop-1":         m0Target,
			"hop-2":         m0Target,
			"merged-direct": m1Target,
			"dead-merge":    "",
		}

		wantErr := false
		wantLinked := map[string]bool{}
		for _, ref := range reqProjects {
			target := resolveMap[ref]
			if target == "" {
				wantErr = true
				break
			}
			if !projExcluded[target] && !recExcluded[target] {
				wantLinked[target] = true
			}
		}

		upd := RecordingWrite{
			ID:        recordingwire.ID(id),
			Title:     "Rapid sync",
			StartedAt: now.Add(-2 * time.Hour),
			EndedAt:   now.Add(-time.Hour),
			Language:  "en",
			Projects:  reqProjects,
			Minutes:   &recordingwire.RecordingWriteMinutes{Markdown: "# Rapid updated"},
		}
		_, err := e.PutExtensionRecording(upd, "minutes-ext", now.Add(time.Minute))
		if wantErr {
			if !errors.Is(err, ErrBadRecording) {
				rt.Fatalf("reqProjects=%v: err=%v, want ErrBadRecording", reqProjects, err)
			}
			return
		}
		if err != nil {
			rt.Fatalf("reqProjects=%v: unexpected err=%v", reqProjects, err)
		}

		r, ok := e.Store.Recording(id)
		if !ok {
			rt.Fatal("recording missing after update")
		}
		var wantSlice []string
		for _, slug := range liveSlugs {
			if wantLinked[slug] {
				wantSlice = append(wantSlice, slug)
			}
		}
		gotSlice := slices.Clone(r.Projects)
		slices.Sort(gotSlice)
		if !slices.Equal(gotSlice, wantSlice) {
			rt.Fatalf("reqProjects=%v: r.Projects=%v, want %v", reqProjects, gotSlice, wantSlice)
		}
		for _, slug := range liveSlugs {
			p, _ := e.Store.Project(slug)
			has := slices.Contains(p.Items, recRef)
			if has != wantLinked[slug] {
				rt.Fatalf("live project %q has recording=%v, want %v (items=%v)", slug, has, wantLinked[slug], p.Items)
			}
		}
		for _, dead := range []string{"hop-1", "hop-2", "merged-direct", "dead-merge"} {
			p, _ := e.Store.Project(dead)
			if len(p.Items) != 0 {
				rt.Fatalf("merged project %q mutated with items=%v", dead, p.Items)
			}
		}
	})
}

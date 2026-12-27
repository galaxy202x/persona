package kb

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/kbwire"
	"pgregory.net/rapid"
)

func newProjectWithLogLayout(t *testing.T, slug string, shards map[string]string, active *string) *Engine {
	t.Helper()
	e := testEngine(t, nil)
	if err := e.Store.PutProject(&Project{
		Slug:    slug,
		Name:    "Project " + slug,
		Status:  "active",
		Created: projectEvidenceTime,
		Updated: projectEvidenceTime,
	}); err != nil {
		t.Fatal(err)
	}
	for name, content := range shards {
		if err := writeFile(e.Store.Path(KindProject, slug, "logs", name), []byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if active != nil {
		if err := writeFile(e.Store.Path(KindProject, slug, "log.md"), []byte(*active)); err != nil {
			t.Fatal(err)
		}
	}
	return e
}

func TestProjectLogSingleFileBaseline(t *testing.T) {
	active := "# Timeline · UTC\n\n- 2026-01-01 09:00 · lark · alpha one\n- 2026-01-02 10:00 · lark · alpha two\n"
	e := newProjectWithLogLayout(t, "single", nil, &active)

	want := []string{
		"- 2026-01-01 09:00 · lark · alpha one",
		"- 2026-01-02 10:00 · lark · alpha two",
	}
	if got := e.Store.Log("single", 10); !reflect.DeepEqual(got, want) {
		t.Fatalf("Log(10) = %q, want %q", got, want)
	}
	if got := e.Store.Log("single", 1); !reflect.DeepEqual(got, want[1:]) {
		t.Fatalf("Log(1) = %q, want %q", got, want[1:])
	}
	if got := e.Store.Log("single", 0); got == nil || len(got) != 0 {
		t.Fatalf("Log(0) = %#v, want non-nil empty slice", got)
	}
	p, ok := e.Store.Project("single")
	if !ok {
		t.Fatal("missing project")
	}
	tl := e.Store.projectTimeline(p, true)
	if !tl.ok || tl.count != 2 || !reflect.DeepEqual(tl.lines, want) || tl.end != int64(len(active)) {
		t.Fatalf("unexpected timeline: %+v", tl)
	}

	emptyEngine := newProjectWithLogLayout(t, "empty", nil, nil)
	if got := emptyEngine.Store.Log("empty", 10); got != nil {
		t.Fatalf("missing log returned %#v, want nil", got)
	}
	emptyProj, _ := emptyEngine.Store.Project("empty")
	emptyTL := emptyEngine.Store.projectTimeline(emptyProj, true)
	if !emptyTL.ok || emptyTL.count != 0 || emptyTL.end != 0 || len(emptyTL.lines) != 0 {
		t.Fatalf("unexpected empty timeline: %+v", emptyTL)
	}
}

func TestProjectLogArchiveShardsOrderAndCrossBoundaryTail(t *testing.T) {
	shard1 := "# Timeline · UTC\n\n- 2026-01-01 09:00 · lark · s1 line1\n- 2026-01-15 09:00 · lark · s1 line2\n"
	shard2 := "- 2026-02-01 09:00 · lark · s2 line1\n- 2026-02-15 09:00 · lark · s2 line2\n"
	active := "- 2026-03-01 09:00 · lark · active line1\n"

	sharded := newProjectWithLogLayout(t, "multi", map[string]string{
		"2026-02.md": shard2,
		"2026-01.md": shard1,
	}, &active)
	monolithicText := shard1 + shard2 + active
	monolithic := newProjectWithLogLayout(t, "multi", nil, &monolithicText)

	for _, n := range []int{-1, 0, 1, 2, 3, 4, 5, 10, math.MaxInt} {
		got := sharded.Store.Log("multi", n)
		want := monolithic.Store.Log("multi", n)
		if !reflect.DeepEqual(got, want) || (got == nil) != (want == nil) {
			t.Fatalf("Log(n=%d) = %#v, want %#v", n, got, want)
		}
	}

	pSharded, _ := sharded.Store.Project("multi")
	pMono, _ := monolithic.Store.Project("multi")
	gotTL := sharded.Store.projectTimeline(pSharded, true)
	wantTL := monolithic.Store.projectTimeline(pMono, true)
	if !gotTL.ok || gotTL.count != wantTL.count || !reflect.DeepEqual(gotTL.lines, wantTL.lines) {
		t.Fatalf("projectTimeline entries mismatch:\n got=%+v\nwant=%+v", gotTL, wantTL)
	}
	if gotTL.from != 0 || gotTL.end != int64(len(active)) || gotTL.hash != evidenceHash([]byte(active)) || gotTL.prefixHash != evidenceHash([]byte(active)) {
		t.Fatalf("projectTimeline offsets should stay anchored to active log.md: got=%+v", gotTL)
	}

	// Archive-only project without an active log.md file.
	archiveOnly := newProjectWithLogLayout(t, "archive-only", map[string]string{
		"2026-01.md": shard1,
		"2026-02.md": shard2,
	}, nil)
	wantArchive := []string{
		"- 2026-01-01 09:00 · lark · s1 line1",
		"- 2026-01-15 09:00 · lark · s1 line2",
		"- 2026-02-01 09:00 · lark · s2 line1",
		"- 2026-02-15 09:00 · lark · s2 line2",
	}
	if got := archiveOnly.Store.Log("archive-only", 10); !reflect.DeepEqual(got, wantArchive) {
		t.Fatalf("archive-only Log(10) = %q, want %q", got, wantArchive)
	}
	if got := archiveOnly.Store.Log("archive-only", 0); got == nil || len(got) != 0 {
		t.Fatalf("archive-only Log(0) = %#v, want non-nil empty slice", got)
	}
	pArchive, _ := archiveOnly.Store.Project("archive-only")
	archiveTL := archiveOnly.Store.projectTimeline(pArchive, true)
	if !archiveTL.ok || archiveTL.count != 4 || archiveTL.end != 0 || !reflect.DeepEqual(archiveTL.lines, wantArchive) {
		t.Fatalf("archive-only projectTimeline = %+v", archiveTL)
	}

	// Coverage cutoff in active log.md counts newly appended active lines accurately while shards remain present.
	active2 := "- 2026-03-02 09:00 · lark · active line2\n"
	if err := appendFile(sharded.Store.Path(KindProject, "multi", "log.md"), "", active2); err != nil {
		t.Fatal(err)
	}
	pSharded.FieldCoverage = map[string]projectFieldRecord{
		"summary": {
			Writer:       "persona",
			Source:       "kb.project",
			ValueHash:    evidenceHash([]byte("")),
			Cutoff:       &kbwire.ProjectCutoff{TimelineFrom: 0, TimelineThrough: int64(len(active))},
			TimelineHash: evidenceHash([]byte(active)),
		},
	}
	tlWithCutoff := sharded.Store.projectTimeline(pSharded, true)
	if !tlWithCutoff.ok || !tlWithCutoff.valid["summary"] || tlWithCutoff.newer["summary"] != 1 {
		t.Fatalf("cutoff on sharded project active tail: %+v", tlWithCutoff)
	}
}

func TestProjectLogArchiveShardsMultiChunkBoundary(t *testing.T) {
	// Exceed logChunk (64 KiB) across multiple shards and active tail so ReadAt crosses both chunk and shard boundaries.
	payload := strings.Repeat("segment-data-", 16)
	var b1, b2, b3 strings.Builder
	b1.WriteString("# Timeline · UTC\n\n")
	for i := range 350 {
		fmt.Fprintf(&b1, "- 2026-01-01 %02d:%02d · lark · s1-%04d %s\n", (i/60)%24, i%60, i, payload)
	}
	for i := range 350 {
		fmt.Fprintf(&b2, "- 2026-02-01 %02d:%02d · lark · s2-%04d %s\n", (i/60)%24, i%60, i, payload)
	}
	for i := range 15 {
		fmt.Fprintf(&b3, "- 2026-03-01 09:%02d · lark · active-%04d %s\n", i, i, payload)
	}
	s1, s2, act := b1.String(), b2.String(), b3.String()
	if len(s1) <= logChunk || len(s2) <= logChunk {
		t.Fatalf("expected shards larger than logChunk (%d): %d, %d", logChunk, len(s1), len(s2))
	}

	sharded := newProjectWithLogLayout(t, "large", map[string]string{
		"2026-01.md": s1,
		"2026-02.md": s2,
	}, &act)
	combined := s1 + s2 + act
	mono := newProjectWithLogLayout(t, "large", nil, &combined)

	for _, n := range []int{1, 15, 25, 40, 100, 715} {
		if got, want := sharded.Store.Log("large", n), mono.Store.Log("large", n); !reflect.DeepEqual(got, want) {
			t.Fatalf("large Log(n=%d) mismatch: len=%d vs %d", n, len(got), len(want))
		}
	}
	pSharded, _ := sharded.Store.Project("large")
	pMono, _ := mono.Store.Project("large")
	gotLargeTL := sharded.Store.projectTimeline(pSharded, true)
	wantLargeTL := mono.Store.projectTimeline(pMono, true)
	if !gotLargeTL.ok || gotLargeTL.count != wantLargeTL.count || !reflect.DeepEqual(gotLargeTL.lines, wantLargeTL.lines) {
		t.Fatalf("large projectTimeline entries mismatch:\n got=%+v\nwant=%+v", gotLargeTL, wantLargeTL)
	}
	if gotLargeTL.end != int64(len(act)) || gotLargeTL.prefixHash != evidenceHash([]byte(act)) {
		t.Fatalf("large projectTimeline offsets should stay anchored to active log.md: got=%+v", gotLargeTL)
	}
}

func TestProjectLogArchiveShardsEmptyAndMalformed(t *testing.T) {
	// Shard 1 omits its trailing newline; shard 2 is empty; shard 3 holds non-entry noise; active tail has valid entry.
	shard1 := "- 2026-01-01 09:00 · lark · no newline end"
	shard3 := "corrupt header\nnot a timeline line\n\x00\xff garbage\n"
	active := "- 2026-03-01 09:00 · lark · active entry\n"

	e := newProjectWithLogLayout(t, "edge", map[string]string{
		"2026-01.md": shard1,
		"2026-02.md": "",
		"2026-03.md": shard3,
	}, &active)
	// Add ignored files inside logs/: dotfile, non-markdown, and subdirectory.
	if err := writeFile(e.Store.Path(KindProject, "edge", "logs", ".hidden.md"), []byte("- 2026-01-02 09:00 · lark · hidden\n")); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(e.Store.Path(KindProject, "edge", "logs", "notes.txt"), []byte("- 2026-01-03 09:00 · lark · txt\n")); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(e.Store.Path(KindProject, "edge", "logs", "nested", "2026-00.md"), []byte("- 2026-01-04 09:00 · lark · nested\n")); err != nil {
		t.Fatal(err)
	}

	want := []string{
		"- 2026-01-01 09:00 · lark · no newline end",
		"- 2026-03-01 09:00 · lark · active entry",
	}
	if got := e.Store.Log("edge", 10); !reflect.DeepEqual(got, want) {
		t.Fatalf("Log(10) = %q, want %q", got, want)
	}
	p, _ := e.Store.Project("edge")
	tl := e.Store.projectTimeline(p, true)
	if !tl.ok || tl.count != 2 || !reflect.DeepEqual(tl.lines, want) {
		t.Fatalf("projectTimeline = %+v, want lines %q", tl, want)
	}
}

func TestProjectLogArchiveShardsRejectSymlinksAndTraversal(t *testing.T) {
	outsideDir := t.TempDir()
	secretPath := filepath.Join(outsideDir, "secret.md")
	const secretToken = "SECRET_SYMLINK_PAYLOAD_40041"
	if err := os.WriteFile(secretPath, []byte("- 2026-02-01 09:00 · lark · "+secretToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Case 1: symlinked shard file inside regular logs/ directory.
	shard1 := "- 2026-01-01 09:00 · lark · safe archive line\n"
	active := "- 2026-03-01 09:00 · lark · safe active line\n"
	e := newProjectWithLogLayout(t, "symfile", map[string]string{
		"2026-01.md": shard1,
	}, &active)
	if err := os.Symlink(secretPath, e.Store.Path(KindProject, "symfile", "logs", "2026-02.md")); err != nil {
		t.Fatal(err)
	}

	wantSafe := []string{
		"- 2026-01-01 09:00 · lark · safe archive line",
		"- 2026-03-01 09:00 · lark · safe active line",
	}
	if got := e.Store.Log("symfile", 10); !reflect.DeepEqual(got, wantSafe) {
		t.Fatalf("symlink shard leaked or broke Log: %q", got)
	}
	p, _ := e.Store.Project("symfile")
	tl := e.Store.projectTimeline(p, true)
	for _, line := range tl.lines {
		if strings.Contains(line, secretToken) {
			t.Fatalf("projectTimeline leaked symlink shard: %q", line)
		}
	}
	if !reflect.DeepEqual(tl.lines, wantSafe) {
		t.Fatalf("projectTimeline lines = %q, want %q", tl.lines, wantSafe)
	}
	if matches := e.Matches(KindProject, "symfile", secretToken, 10); len(matches) != 0 {
		t.Fatalf("Matches leaked symlink shard: %+v", matches)
	}
	if found := e.Find(secretToken, 10); len(found) != 0 {
		t.Fatalf("Find leaked symlink shard: %+v", found)
	}
	if hits := e.Search(secretToken, false, 10); len(hits) != 0 {
		t.Fatalf("Search leaked symlink shard: %+v", hits)
	}
	if report := e.SearchTieredText(secretToken, false, 10, nil); strings.Contains(report, secretToken) {
		t.Fatalf("SearchTieredText leaked symlink shard: %s", report)
	}

	// Case 2: symlinked logs/ directory pointing outside the store.
	eDir := newProjectWithLogLayout(t, "symdir", nil, &active)
	if err := os.Symlink(outsideDir, eDir.Store.Path(KindProject, "symdir", "logs")); err != nil {
		t.Fatal(err)
	}
	if got := eDir.Store.Log("symdir", 10); !reflect.DeepEqual(got, []string{"- 2026-03-01 09:00 · lark · safe active line"}) {
		t.Fatalf("symlinked logs dir leaked into Log: %q", got)
	}
	pDir, _ := eDir.Store.Project("symdir")
	tlDir := eDir.Store.projectTimeline(pDir, true)
	if tlDir.ok {
		t.Fatalf("expected fail-closed timeline on symlinked logs dir, got %+v", tlDir)
	}
	for _, line := range tlDir.lines {
		if strings.Contains(line, secretToken) {
			t.Fatalf("projectTimeline leaked symlinked logs dir: %q", line)
		}
	}
	if hits := eDir.Search(secretToken, false, 10); len(hits) != 0 {
		t.Fatalf("Search leaked symlinked logs dir: %+v", hits)
	}
	if report := eDir.SearchTieredText(secretToken, false, 10, nil); strings.Contains(report, secretToken) {
		t.Fatalf("SearchTieredText leaked symlinked logs dir: %s", report)
	}

	// Case 3: symlinked active log.md.
	eActive := newProjectWithLogLayout(t, "symactive", map[string]string{"2026-01.md": shard1}, nil)
	if err := os.Symlink(secretPath, eActive.Store.Path(KindProject, "symactive", "log.md")); err != nil {
		t.Fatal(err)
	}
	if got := eActive.Store.Log("symactive", 10); !reflect.DeepEqual(got, []string{"- 2026-01-01 09:00 · lark · safe archive line"}) {
		t.Fatalf("symlinked log.md leaked into Log: %q", got)
	}
	pActive, _ := eActive.Store.Project("symactive")
	if tlActive := eActive.Store.projectTimeline(pActive, true); tlActive.ok {
		t.Fatalf("expected fail-closed timeline on symlinked log.md, got %+v", tlActive)
	}

	// Case 4: path traversal names and slugs are rejected.
	for _, bad := range []string{"", ".", "..", "../escape.md", "sub/2026-01.md", "a..b.md", ".dot.md", ".md", "2026-01.txt"} {
		if validProjectLogShardName(bad) {
			t.Fatalf("validProjectLogShardName(%q) = true, want false", bad)
		}
	}
	if got := e.Store.Log("../symfile", 10); got != nil {
		t.Fatalf("traversal slug returned %q, want nil", got)
	}
}

func TestProjectLogArchiveShardsSearchAndIndex(t *testing.T) {
	const archiveNeedle = "QUARTZ_ARCHIVE_NEEDLE_40041"
	const activeNeedle = "BASALT_ACTIVE_NEEDLE_40041"
	shard1 := fmt.Sprintf("# Timeline · UTC\n\n- 2026-01-05 11:00 · lark · %s%s%s -->\n- 2026-01-06 11:00 · Moments · secret moment %s\n",
		archiveNeedle, replayLogMarker, opIDReceiptSum("op-1"), archiveNeedle)
	active := fmt.Sprintf("- 2026-03-05 11:00 · lark · %s\n", activeNeedle)
	e := newProjectWithLogLayout(t, "atlas", map[string]string{
		"2026-01.md": shard1,
	}, &active)

	// Entry listing picks up archive shard freshness and invalidates when a newer shard appears.
	rowBefore, detailBefore := projectViews(t, e, "atlas")
	if detailBefore.Freshness == nil || detailBefore.Freshness.TimelineEnd == 0 || len(detailBefore.Log) != 3 {
		t.Fatalf("initial detail did not span archive shard: %+v / %q", detailBefore.Freshness, detailBefore.Log)
	}
	if rowBefore.Freshness == nil || rowBefore.Freshness.TimelineEnd != detailBefore.Freshness.TimelineEnd {
		t.Fatalf("list freshness mismatch: %+v vs %+v", rowBefore.Freshness, detailBefore.Freshness)
	}

	// Matches finds archived shard line and strips replay marker.
	matches := e.Matches(KindProject, "atlas", archiveNeedle, 10)
	if len(matches) == 0 || matches[0].Path != "projects/atlas/logs/2026-01.md" {
		t.Fatalf("Matches(%q) = %+v, want hit in projects/atlas/logs/2026-01.md", archiveNeedle, matches)
	}
	if strings.Contains(matches[0].Line, replayLogMarker) {
		t.Fatalf("Matches kept replay marker: %q", matches[0].Line)
	}

	// Find discovers the project from the archive shard.
	found := e.Find(archiveNeedle, 10)
	if len(found) != 1 || found[0].Entry.ID != "atlas" || len(found[0].Hits) == 0 || found[0].Hits[0].Path != "projects/atlas/logs/2026-01.md" {
		t.Fatalf("Find(%q) = %+v", archiveNeedle, found)
	}

	// Search, SearchRanked, and SearchKindFiltered discover the archive shard.
	if hits := e.Search(archiveNeedle, false, 10); len(hits) == 0 || hits[0].Path != "projects/atlas/logs/2026-01.md" {
		t.Fatalf("Search(%q) = %+v", archiveNeedle, hits)
	}
	if hits := e.SearchRanked(archiveNeedle, false, 10); len(hits) == 0 || hits[0].Path != "projects/atlas/logs/2026-01.md" {
		t.Fatalf("SearchRanked(%q) = %+v", archiveNeedle, hits)
	}
	if hits := e.SearchKindFiltered(archiveNeedle, KindProject, false, 10, nil); len(hits) == 0 || hits[0].Path != "projects/atlas/logs/2026-01.md" {
		t.Fatalf("SearchKindFiltered(%q) = %+v", archiveNeedle, hits)
	}

	// Tiered search (and derived layer classification) works before and after building the disk search index.
	if report := e.SearchTieredText(archiveNeedle, false, 10, nil); !strings.Contains(report, "projects/atlas/logs/2026-01.md") || !strings.Contains(report, "[derived]") {
		t.Fatalf("SearchTieredText before index missing archive shard hit:\n%s", report)
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatalf("UpdateSearchIndex: %v", err)
	}
	if report := e.SearchTieredText(archiveNeedle, false, 10, nil); !strings.Contains(report, "projects/atlas/logs/2026-01.md") {
		t.Fatalf("SearchTieredText after index missing archive shard hit:\n%s", report)
	}
	if foundAfter := e.Find(archiveNeedle, 10); len(foundAfter) != 1 || foundAfter[0].Entry.ID != "atlas" {
		t.Fatalf("Find after index = %+v", foundAfter)
	}

	// Guest scope scrubbing strips sources and Moments lines from archive shards too.
	scrubbed := ScrubSearchText("projects/atlas/logs/2026-01.md", shard1, func(kind, id string) bool { return kind == KindProject && id == "atlas" })
	if strings.Contains(scrubbed, "lark") || strings.Contains(scrubbed, "Moments") || !strings.Contains(scrubbed, archiveNeedle) {
		t.Fatalf("ScrubSearchText did not scrub archive shard cleanly: %q", scrubbed)
	}
	detailCopy := *detailBefore
	ScrubDetailForScope(&detailCopy, func(kind, id string) bool { return kind == KindProject && id == "atlas" })
	if len(detailCopy.Log) != 2 || strings.Contains(strings.Join(detailCopy.Log, "\n"), "Moments") || !strings.Contains(detailCopy.Log[0], archiveNeedle) {
		t.Fatalf("ScrubDetailForScope log = %q", detailCopy.Log)
	}

	// Adding a second archive shard invalidates the project entry index cache.
	shard2 := "- 2026-02-05 11:00 · lark · MID_SHARD_ADDED_40041\n"
	if err := writeFile(e.Store.Path(KindProject, "atlas", "logs", "2026-02.md"), []byte(shard2)); err != nil {
		t.Fatal(err)
	}
	// Advance mtime on logs dir so entry index stamp detects the new shard immediately.
	future := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(e.Store.Path(KindProject, "atlas", "logs"), future, future)
	rowAfter, detailAfter := projectViews(t, e, "atlas")
	beforeCount := rowBefore.Freshness.Fields["summary"].UncoveredEvidenceCount
	afterCount := rowAfter.Freshness.Fields["summary"].UncoveredEvidenceCount
	if len(detailAfter.Log) != 4 || beforeCount == nil || afterCount == nil || *afterCount != *beforeCount+1 {
		t.Fatalf("project entry index did not refresh after adding shard: before=%+v after=%+v log=%q",
			rowBefore.Freshness, rowAfter.Freshness, detailAfter.Log)
	}
}

func TestProjectLogShardedMatchesSingleFileProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		lineCount := rapid.IntRange(0, 60).Draw(rt, "line_count")
		lines := make([]string, 0, lineCount)
		for i := range lineCount {
			kind := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("kind_%d", i))
			switch kind {
			case 0:
				lines = append(lines, "# Timeline · UTC\n")
			case 1:
				lines = append(lines, "\n")
			case 2:
				lines = append(lines, "  continuation detail\n")
			default:
				msg := rapid.StringMatching(`[a-zA-Z0-9 _-]{1,40}`).Draw(rt, fmt.Sprintf("msg_%d", i))
				lines = append(lines, fmt.Sprintf("- 2026-01-%02d %02d:%02d · lark · %s\n", (i%28)+1, i%24, i%60, msg))
			}
		}

		// Partition lines across 0..5 archive shards (allowing empty shards) plus optional active log.md.
		shardCount := rapid.IntRange(0, 5).Draw(rt, "shard_count")
		hasActive := rapid.Bool().Draw(rt, "has_active")
		buckets := shardCount
		if hasActive {
			buckets++
		}
		if buckets == 0 {
			hasActive = true
			buckets = 1
		}

		cuts := make([]int, buckets+1)
		cuts[0] = 0
		cuts[buckets] = len(lines)
		for i := 1; i < buckets; i++ {
			cuts[i] = rapid.IntRange(cuts[i-1], len(lines)).Draw(rt, fmt.Sprintf("cut_%d", i))
		}

		monoDir := t.TempDir()
		shardDir := t.TempDir()
		monoStore, err := NewStore(monoDir)
		if err != nil {
			rt.Fatal(err)
		}
		shardStore, err := NewStore(shardDir)
		if err != nil {
			rt.Fatal(err)
		}

		fullText := strings.Join(lines, "")
		if len(fullText) > 0 {
			if err := writeFile(monoStore.Path(KindProject, "p", "log.md"), []byte(fullText)); err != nil {
				rt.Fatal(err)
			}
		}
		for i := range shardCount {
			part := strings.Join(lines[cuts[i]:cuts[i+1]], "")
			name := fmt.Sprintf("%04d.md", i)
			if err := writeFile(shardStore.Path(KindProject, "p", "logs", name), []byte(part)); err != nil {
				rt.Fatal(err)
			}
		}
		if hasActive {
			tail := strings.Join(lines[cuts[shardCount]:cuts[shardCount+1]], "")
			if len(tail) > 0 || shardCount == 0 && len(fullText) == 0 {
				if err := writeFile(shardStore.Path(KindProject, "p", "log.md"), []byte(tail)); err != nil {
					rt.Fatal(err)
				}
			}
		}

		for _, n := range []int{-1, 0, 1, 2, 7, 40, lineCount, lineCount + 5, math.MaxInt} {
			got := shardStore.Log("p", n)
			want := monoStore.Log("p", n)
			if !reflect.DeepEqual(got, want) || (got == nil) != (want == nil) {
				rt.Fatalf("Log(n=%d) mismatch:\n got=%#v\nwant=%#v", n, got, want)
			}
		}

		pMono := &Project{Slug: "p"}
		pShard := &Project{Slug: "p"}
		gotTL := shardStore.projectTimeline(pShard, true)
		wantTL := monoStore.projectTimeline(pMono, true)
		if !gotTL.ok || gotTL.count != wantTL.count || !reflect.DeepEqual(gotTL.lines, wantTL.lines) {
			rt.Fatalf("projectTimeline entries mismatch:\n got=%+v\nwant=%+v", gotTL, wantTL)
		}

		// Verify active log.md offset/hash compatibility and cutoff tracking across appends.
		activeRaw, _ := os.ReadFile(shardStore.Path(KindProject, "p", "log.md"))
		if gotTL.end > int64(len(activeRaw)) || gotTL.from < 0 || gotTL.from > gotTL.end {
			rt.Fatalf("offsets out of active log.md bounds: from=%d end=%d activeLen=%d", gotTL.from, gotTL.end, len(activeRaw))
		}
		if gotTL.end > 0 && gotTL.prefixHash != evidenceHash(activeRaw[:gotTL.end]) {
			rt.Fatalf("prefixHash mismatch against active log.md: got=%s want=%s", gotTL.prefixHash, evidenceHash(activeRaw[:gotTL.end]))
		}
		if gotTL.end > 0 {
			coverage := projectFieldRecord{
				Writer:       "persona",
				Source:       "kb.project",
				Cutoff:       &kbwire.ProjectCutoff{TimelineFrom: gotTL.from, TimelineThrough: gotTL.end},
				TimelineHash: gotTL.hash,
			}
			if _, valid := coverage.timelineRangeIn(bytes.NewReader(activeRaw), int64(len(activeRaw))); !valid {
				rt.Fatalf("recorded cutoff not valid for legacy active log.md reader: %+v", coverage)
			}
			extra := rapid.IntRange(0, 4).Draw(rt, "extra_lines")
			var suffix strings.Builder
			for i := range extra {
				fmt.Fprintf(&suffix, "- 2026-06-01 12:%02d · lark · appended %d\n", i, i)
			}
			if extra > 0 {
				if err := appendFile(monoStore.Path(KindProject, "p", "log.md"), "", suffix.String()); err != nil {
					rt.Fatal(err)
				}
				if err := appendFile(shardStore.Path(KindProject, "p", "log.md"), "", suffix.String()); err != nil {
					rt.Fatal(err)
				}
			}
			pShardAfter := &Project{Slug: "p", FieldCoverage: map[string]projectFieldRecord{"summary": coverage}}
			gotAfter := shardStore.projectTimeline(pShardAfter, true)
			wantAfter := monoStore.projectTimeline(&Project{Slug: "p"}, true)
			if !gotAfter.ok || !reflect.DeepEqual(gotAfter.lines, wantAfter.lines) {
				rt.Fatalf("projectTimeline lines after append mismatch:\n got=%+v\nwant=%+v", gotAfter.lines, wantAfter.lines)
			}
			if !gotAfter.valid["summary"] || gotAfter.newer["summary"] != extra {
				rt.Fatalf("cutoff validation after append: valid=%v newer=%d want=%d", gotAfter.valid["summary"], gotAfter.newer["summary"], extra)
			}
		}
	})
}

func TestProjectLogMergeUnmergeProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		e := testEngine(t, nil)
		for _, slug := range []string{"keep", "drop"} {
			if err := e.Store.PutProject(&Project{
				Slug:    slug,
				Name:    "Project " + slug,
				Status:  "active",
				Created: projectEvidenceTime,
				Updated: projectEvidenceTime,
			}); err != nil {
				rt.Fatal(err)
			}
		}
		makeEntries := func(prefix string, count int) []string {
			out := make([]string, count)
			for i := range count {
				out[i] = fmt.Sprintf("- 2026-01-%02d %02d:%02d · lark · %s-%02d", (i%28)+1, i%24, i%60, prefix, i)
			}
			return out
		}
		writePartition := func(slug string, entries []string, shards int, hasActive bool) {
			if len(entries) == 0 {
				return
			}
			buckets := shards
			if hasActive {
				buckets++
			}
			if buckets == 0 {
				hasActive = true
				buckets = 1
			}
			cuts := make([]int, buckets+1)
			cuts[buckets] = len(entries)
			for i := 1; i < buckets; i++ {
				cuts[i] = rapid.IntRange(cuts[i-1], len(entries)).Draw(rt, fmt.Sprintf("%s_cut_%d", slug, i))
			}
			for i := range shards {
				part := entries[cuts[i]:cuts[i+1]]
				if len(part) == 0 {
					continue
				}
				body := strings.Join(part, "\n") + "\n"
				if err := writeFile(e.Store.Path(KindProject, slug, "logs", fmt.Sprintf("%02d.md", i)), []byte(body)); err != nil {
					rt.Fatal(err)
				}
			}
			if hasActive {
				tail := entries[cuts[shards]:cuts[shards+1]]
				if len(tail) > 0 {
					body := "# Timeline · UTC\n\n" + strings.Join(tail, "\n") + "\n"
					if err := writeFile(e.Store.Path(KindProject, slug, "log.md"), []byte(body)); err != nil {
						rt.Fatal(err)
					}
				}
			}
		}

		keepEntries := makeEntries("keep", rapid.IntRange(0, 8).Draw(rt, "keep_n"))
		dropEntries := makeEntries("drop", rapid.IntRange(0, 8).Draw(rt, "drop_n"))
		writePartition("keep", keepEntries, rapid.IntRange(0, 3).Draw(rt, "keep_shards"), rapid.Bool().Draw(rt, "keep_active"))
		writePartition("drop", dropEntries, rapid.IntRange(0, 3).Draw(rt, "drop_shards"), rapid.Bool().Draw(rt, "drop_active"))

		if err := e.MergeProjects("keep", "drop", "property"); err != nil {
			rt.Fatalf("MergeProjects: %v", err)
		}
		merged := e.Store.Log("keep", math.MaxInt)
		seen := map[string]int{}
		for _, l := range merged {
			seen[l]++
			if seen[l] > 1 {
				rt.Fatalf("duplicate line after merge: %q in %q", l, merged)
			}
		}
		for _, want := range slices.Concat(keepEntries, dropEntries) {
			if seen[want] != 1 {
				rt.Fatalf("merged log missing %q: %q", want, merged)
			}
		}

		if _, err := e.ApplyUser(KindProject, "drop", UserUpdate{Unmerge: true}); err != nil {
			rt.Fatalf("Unmerge: %v", err)
		}
		restoredKeep := e.Store.Log("keep", math.MaxInt)
		seenAfter := map[string]int{}
		for _, l := range restoredKeep {
			seenAfter[l]++
			if seenAfter[l] > 1 {
				rt.Fatalf("duplicate line after unmerge: %q in %q", l, restoredKeep)
			}
		}
		for _, want := range keepEntries {
			if seenAfter[want] != 1 {
				rt.Fatalf("restored keep missing %q: %q", want, restoredKeep)
			}
		}
		for _, gone := range dropEntries {
			if seenAfter[gone] != 0 {
				rt.Fatalf("restored keep retained drop line %q: %q", gone, restoredKeep)
			}
		}
	})
}

func TestProjectLogArchiveShardsAckAndLegacyReaderCompatibility(t *testing.T) {
	shard1 := "# Timeline · UTC\n\n- 2026-01-01 09:00 · lark · archive alpha\n"
	shard2 := "- 2026-02-01 09:00 · lark · archive beta\n"
	active := "# Timeline · UTC\n\n- 2026-03-01 09:00 · lark · active one\n"
	e := newProjectWithLogLayout(t, "ackshard", map[string]string{
		"2026-01.md": shard1,
		"2026-02.md": shard2,
	}, &active)
	if _, err := e.ApplyUser(KindProject, "ackshard", UserUpdate{Update: Update{Summary: "Locked summary"}}); err != nil {
		t.Fatal(err)
	}

	_, detail := projectViews(t, e, "ackshard")
	if detail.Freshness == nil {
		t.Fatal("expected freshness on sharded project")
	}
	if len(detail.Log) != 3 {
		t.Fatalf("detail.Log len = %d, want 3 (%q)", len(detail.Log), detail.Log)
	}
	wantEnd := int64(len(active))
	wantHash := evidenceHash([]byte(active))
	if detail.Freshness.TimelineEnd != wantEnd || detail.Freshness.TimelineHash != wantHash {
		t.Fatalf("freshness offsets = (%d, %s), want active log.md (%d, %s)",
			detail.Freshness.TimelineEnd, detail.Freshness.TimelineHash, wantEnd, wantHash)
	}

	through := detail.Freshness.TimelineEnd
	if _, err := e.ApplyUser(KindProject, "ackshard", UserUpdate{
		AckTimelineThrough: &through,
		AckTimelineHash:    detail.Freshness.TimelineHash,
	}); err != nil {
		t.Fatalf("ack on sharded project failed: %v", err)
	}

	// Verify persisted coverage validates against raw active log.md as an older reader would check.
	updated, ok := e.Store.Project("ackshard")
	if !ok {
		t.Fatal("missing project after ack")
	}
	rec := updated.FieldCoverage["summary"]
	if rec.Cutoff == nil || rec.Cutoff.TimelineThrough != wantEnd {
		t.Fatalf("persisted summary cutoff = %+v, want through=%d", rec.Cutoff, wantEnd)
	}
	activeBytes, err := os.ReadFile(e.Store.Path(KindProject, "ackshard", "log.md"))
	if err != nil {
		t.Fatal(err)
	}
	if _, valid := rec.timelineRangeIn(bytes.NewReader(activeBytes), int64(len(activeBytes))); !valid {
		t.Fatalf("persisted coverage not valid against active log.md for legacy reader: %+v", rec)
	}

	_, afterAck := projectViews(t, e, "ackshard")
	if afterAck.Freshness.Fields["summary"].NeedsReview {
		t.Fatalf("summary still needs review after ack: %+v", afterAck.Freshness.Fields["summary"])
	}

	// Append a new active entry and verify uncovered count and second ack.
	if err := e.Store.AppendLog("ackshard", time.Date(2026, 3, 2, 10, 0, 0, 0, time.UTC), "lark", "active two"); err != nil {
		t.Fatal(err)
	}
	_, afterAppend := projectViews(t, e, "ackshard")
	sumView := afterAppend.Freshness.Fields["summary"]
	if !sumView.NeedsReview || sumView.UncoveredEvidenceCount == nil || *sumView.UncoveredEvidenceCount != 1 {
		t.Fatalf("after append summary freshness = %+v, want uncovered=1", sumView)
	}
	nextThrough := afterAppend.Freshness.TimelineEnd
	if _, err := e.ApplyUser(KindProject, "ackshard", UserUpdate{
		AckTimelineThrough: &nextThrough,
		AckTimelineHash:    afterAppend.Freshness.TimelineHash,
	}); err != nil {
		t.Fatalf("second ack after append failed: %v", err)
	}
	_, finalDetail := projectViews(t, e, "ackshard")
	if finalDetail.Freshness.Fields["summary"].NeedsReview {
		t.Fatalf("summary still needs review after second ack: %+v", finalDetail.Freshness.Fields["summary"])
	}
}

func TestProjectLogArchiveShardsMergeAndUnmergeRoundTrip(t *testing.T) {
	e := testEngine(t, nil)
	for _, slug := range []string{"keep", "drop"} {
		if err := e.Store.PutProject(&Project{
			Slug:    slug,
			Name:    "Project " + slug,
			Status:  "active",
			Created: projectEvidenceTime,
			Updated: projectEvidenceTime,
		}); err != nil {
			t.Fatal(err)
		}
	}
	keepShard := "# Timeline · UTC\n\n- 2026-01-01 09:00 · lark · keep shard 1\n- 2026-01-10 09:00 · lark · keep shard 2\n"
	keepActive := "# Timeline · UTC\n\n- 2026-03-01 09:00 · lark · keep active 1\n"
	dropShard := "# Timeline · UTC\n\n- 2026-01-05 09:00 · lark · drop shard 1\n"
	dropActive := "# Timeline · UTC\n\n- 2026-02-01 09:00 · lark · drop active 1\n"
	for _, f := range []struct {
		path, body string
	}{
		{e.Store.Path(KindProject, "keep", "logs", "2026-01.md"), keepShard},
		{e.Store.Path(KindProject, "keep", "log.md"), keepActive},
		{e.Store.Path(KindProject, "drop", "logs", "2026-01.md"), dropShard},
		{e.Store.Path(KindProject, "drop", "log.md"), dropActive},
	} {
		if err := writeFile(f.path, []byte(f.body)); err != nil {
			t.Fatal(err)
		}
	}

	assertEntryCount := func(stage string, lines []string, entry string, want int) {
		t.Helper()
		got := 0
		for _, l := range lines {
			if l == entry {
				got++
			}
		}
		if got != want {
			t.Fatalf("%s: count(%q) = %d, want %d in %q", stage, entry, got, want, lines)
		}
	}

	keepLines := []string{
		"- 2026-01-01 09:00 · lark · keep shard 1",
		"- 2026-01-10 09:00 · lark · keep shard 2",
		"- 2026-03-01 09:00 · lark · keep active 1",
	}
	dropLines := []string{
		"- 2026-01-05 09:00 · lark · drop shard 1",
		"- 2026-02-01 09:00 · lark · drop active 1",
	}

	for round := 1; round <= 2; round++ {
		if err := e.MergeProjects("keep", "drop", fmt.Sprintf("round %d", round)); err != nil {
			t.Fatalf("round %d merge: %v", round, err)
		}
		merged := e.Store.Log("keep", math.MaxInt)
		for _, want := range slices.Concat(keepLines, dropLines) {
			assertEntryCount(fmt.Sprintf("round %d merged", round), merged, want, 1)
		}

		if _, err := e.ApplyUser(KindProject, "drop", UserUpdate{Unmerge: true}); err != nil {
			t.Fatalf("round %d unmerge: %v", round, err)
		}
		restoredKeep := e.Store.Log("keep", math.MaxInt)
		for _, want := range keepLines {
			assertEntryCount(fmt.Sprintf("round %d restored keep", round), restoredKeep, want, 1)
		}
		for _, gone := range dropLines {
			assertEntryCount(fmt.Sprintf("round %d restored keep", round), restoredKeep, gone, 0)
		}
		restoredDrop := e.Store.Log("drop", math.MaxInt)
		if !reflect.DeepEqual(restoredDrop, dropLines) {
			t.Fatalf("round %d restored drop = %q, want %q", round, restoredDrop, dropLines)
		}
	}
}

func TestProjectLogArchiveShardsTopicDistillProgress(t *testing.T) {
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	old := now.Add(-2 * time.Hour)

	// Case 1: Adding a shard to an already-distilled project makes it due and distills the shard.
	m1 := &topicModel{replies: []string{`{"points":[]}`}}
	e1 := testEngine(t, m1)
	e1.SetClock(func() time.Time { return now })
	if err := e1.Store.PutProject(&Project{Slug: "distill-add", Name: "Distill Add", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	active1 := "# Timeline · UTC\n\n- 2026-03-01 10:00 · lark · active baseline\n"
	activePath1 := e1.Store.Path(KindProject, "distill-add", "log.md")
	if err := writeFile(activePath1, []byte(active1)); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(activePath1, old, old)
	if n := e1.DistillTopics(context.Background(), 4); n != 1 {
		t.Fatalf("initial distill calls = %d, want 1", n)
	}
	if due := e1.dueForDistill(now); len(due) != 0 {
		t.Fatalf("due after initial distill = %+v, want empty", due)
	}
	shardAdded := "- 2026-01-10 10:00 · lark · NEW_ARCHIVE_SHARD_LINE\n"
	shardPath1 := e1.Store.Path(KindProject, "distill-add", "logs", "2026-01.md")
	if err := writeFile(shardPath1, []byte(shardAdded)); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(shardPath1, old, old)
	if due := e1.dueForDistill(now); len(due) != 1 || due[0].id != "distill-add" {
		t.Fatalf("due after adding shard = %+v, want distill-add", due)
	}
	if n := e1.DistillTopics(context.Background(), 4); n != 1 {
		t.Fatalf("distill calls after adding shard = %d, want 1", n)
	}
	if !strings.Contains(m1.asked[len(m1.asked)-1], "NEW_ARCHIVE_SHARD_LINE") {
		t.Fatalf("distill prompt missed added archive shard:\n%s", m1.asked[len(m1.asked)-1])
	}
	if due := e1.dueForDistill(now); len(due) != 0 {
		t.Fatalf("due after distilling added shard = %+v, want empty", due)
	}

	// Case 2: Archive-only project without active log.md is due and distills cleanly.
	m2 := &topicModel{replies: []string{`{"points":[]}`}}
	e2 := testEngine(t, m2)
	e2.SetClock(func() time.Time { return now })
	if err := e2.Store.PutProject(&Project{Slug: "archive-distill", Name: "Archive Only", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	shardPath2 := e2.Store.Path(KindProject, "archive-distill", "logs", "2026-01.md")
	if err := writeFile(shardPath2, []byte("- 2026-01-01 10:00 · lark · ARCHIVE_ONLY_LINE\n")); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(shardPath2, old, old)
	if due := e2.dueForDistill(now); len(due) != 1 || due[0].id != "archive-distill" {
		t.Fatalf("archive-only due = %+v, want archive-distill", due)
	}
	if n := e2.DistillTopics(context.Background(), 4); n != 1 || !strings.Contains(m2.asked[0], "ARCHIVE_ONLY_LINE") {
		t.Fatalf("archive-only distill calls=%d asked=%q", n, m2.asked)
	}
	if due := e2.dueForDistill(now); len(due) != 0 {
		t.Fatalf("archive-only due after distill = %+v, want empty", due)
	}

	// Case 3: Partial progress inside a shard does not stall after active writes.
	m3 := &topicModel{replies: []string{`{"points":[]}`}}
	e3 := testEngine(t, m3)
	e3.SetClock(func() time.Time { return now })
	if err := e3.Store.PutProject(&Project{Slug: "partial-shard", Name: "Partial Shard", Status: "active"}); err != nil {
		t.Fatal(err)
	}
	var sb strings.Builder
	for i := range 12 {
		fmt.Fprintf(&sb, "- 2026-01-%02d 10:00 · lark · SHARD_ITEM_%02d\n", i+1, i+1)
	}
	shardPath3 := e3.Store.Path(KindProject, "partial-shard", "logs", "2026-01.md")
	if err := writeFile(shardPath3, []byte(sb.String())); err != nil {
		t.Fatal(err)
	}
	activePath3 := e3.Store.Path(KindProject, "partial-shard", "log.md")
	if err := writeFile(activePath3, []byte("# Timeline · UTC\n\n- 2026-03-01 10:00 · lark · ACTIVE_ONE\n- 2026-03-02 10:00 · lark · ACTIVE_TWO\n")); err != nil {
		t.Fatal(err)
	}
	_ = os.Chtimes(shardPath3, old, old)
	_ = os.Chtimes(activePath3, old, old)
	// First distill with a capped stretch of 4 lines so progress stops mid-shard.
	if sent, err := e3.distill(context.Background(), distillSource{KindProject, "partial-shard", 50}, old, 4); err != nil || sent != 4 {
		t.Fatalf("partial distill sent=%d err=%v, want 4, nil", sent, err)
	}
	// Active log grows by one line while 8 shard lines remain undigested.
	if err := e3.Store.AppendLog("partial-shard", now, "lark", "ACTIVE_THREE"); err != nil {
		t.Fatal(err)
	}
	if due := e3.dueForDistill(now); len(due) != 1 || due[0].id != "partial-shard" {
		t.Fatalf("partial-shard stalled after active write: due=%+v", due)
	}
	if n := e3.DistillTopics(context.Background(), 4); n != 1 {
		t.Fatalf("second distill calls = %d, want 1", n)
	}
	if !strings.Contains(m3.asked[1], "SHARD_ITEM_05") || !strings.Contains(m3.asked[1], "ACTIVE_THREE") {
		t.Fatalf("second distill missed remaining shard or active lines:\n%s", m3.asked[1])
	}
}

func TestProjectLogArchiveShardsForgetSource(t *testing.T) {
	const secret = "FORGOTTEN_SHARD_SECRET_40041"
	const keepText = "RETAINED_SHARD_FACT_40041"
	m := &topicModel{replies: []string{`{"points":[]}`}}
	e := testEngine(t, m)
	st := e.Store
	now := time.Date(2026, 4, 1, 12, 0, 0, 0, time.UTC)
	e.SetClock(func() time.Time { return now })

	if err := st.PutChat(&Chat{ID: "lark-secret", Source: "lark", Connector: "lark", Kind: "group", Name: "Secret Group"}); err != nil {
		t.Fatal(err)
	}
	if err := st.PutProject(&Project{
		Slug:    "forget-sharded",
		Name:    "Forget Sharded",
		Status:  "active",
		Chats:   []string{"lark-secret"},
		Created: projectEvidenceTime,
		Updated: projectEvidenceTime,
	}); err != nil {
		t.Fatal(err)
	}
	shardOnlyForgotten := st.Path(KindProject, "forget-sharded", "logs", "2026-01.md")
	shardMixed := st.Path(KindProject, "forget-sharded", "logs", "2026-02.md")
	activePath := st.Path(KindProject, "forget-sharded", "log.md")
	if err := writeFile(shardOnlyForgotten, []byte("# Timeline · UTC\n\n- 2026-01-01 09:00 · Secret Group · "+secret+" one\n")); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(shardMixed, []byte("- 2026-02-01 09:00 · Secret Group · "+secret+" two\n- 2026-02-02 09:00 · Persona · "+keepText+" shard\n")); err != nil {
		t.Fatal(err)
	}
	if err := writeFile(activePath, []byte("# Timeline · UTC\n\n- 2026-03-01 09:00 · Secret Group · "+secret+" three\n- 2026-03-02 09:00 · Persona · "+keepText+" active\n")); err != nil {
		t.Fatal(err)
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatalf("UpdateSearchIndex before forget: %v", err)
	}
	if hits := e.Search(secret, false, 10); len(hits) == 0 {
		t.Fatal("expected secret hits before forget")
	}

	if _, err := e.ForgetSource("lark"); err != nil {
		t.Fatalf("ForgetSource: %v", err)
	}
	if _, err := os.Stat(shardOnlyForgotten); !os.IsNotExist(err) {
		t.Fatalf("emptied archive shard was not removed: err=%v", err)
	}
	wantRemaining := []string{
		"- 2026-02-02 09:00 · Persona · " + keepText + " shard",
		"- 2026-03-02 09:00 · Persona · " + keepText + " active",
	}
	if got := st.Log("forget-sharded", 10); !reflect.DeepEqual(got, wantRemaining) {
		t.Fatalf("Log after forget = %q, want %q", got, wantRemaining)
	}
	if matches := e.Matches(KindProject, "forget-sharded", secret, 10); len(matches) != 0 {
		t.Fatalf("Matches still found forgotten shard line: %+v", matches)
	}
	if found := e.Find(secret, 10); len(found) != 0 {
		t.Fatalf("Find still found forgotten shard line: %+v", found)
	}
	if hits := e.Search(secret, false, 10); len(hits) != 0 {
		t.Fatalf("Search still found forgotten shard line: %+v", hits)
	}
	if report := e.SearchTieredText(secret, false, 10, nil); strings.Contains(report, secret) {
		t.Fatalf("SearchTieredText still found forgotten shard line:\n%s", report)
	}
	if _, err := e.UpdateSearchIndex(context.Background()); err != nil {
		t.Fatalf("UpdateSearchIndex after forget: %v", err)
	}
	if report := e.SearchTieredText(secret, false, 10, nil); strings.Contains(report, secret) {
		t.Fatalf("indexed SearchTieredText still found forgotten shard line:\n%s", report)
	}

	// Re-distillation must only see retained lines and never reintroduce the forgotten secret.
	old := now.Add(-2 * time.Hour)
	_ = os.Chtimes(shardMixed, old, old)
	_ = os.Chtimes(activePath, old, old)
	if n := e.DistillTopics(context.Background(), 4); n != 1 {
		t.Fatalf("re-distill calls = %d, want 1", n)
	}
	if strings.Contains(m.asked[0], secret) || !strings.Contains(m.asked[0], keepText+" shard") || !strings.Contains(m.asked[0], keepText+" active") {
		t.Fatalf("re-distill prompt leaked secret or lost retained lines:\n%s", m.asked[0])
	}

	// Read-only archive shard containing forgotten lines must cause ForgetSource to return an error.
	eRO := testEngine(t, nil)
	if err := eRO.Store.PutChat(&Chat{ID: "lark-ro", Source: "lark", Connector: "lark", Kind: "group", Name: "RO Group"}); err != nil {
		t.Fatal(err)
	}
	if err := eRO.Store.PutProject(&Project{Slug: "ro-proj", Name: "RO Proj", Status: "active", Chats: []string{"lark-ro"}}); err != nil {
		t.Fatal(err)
	}
	roShard := eRO.Store.Path(KindProject, "ro-proj", "logs", "2026-01.md")
	if err := writeFile(roShard, []byte("- 2026-01-01 09:00 · RO Group · immutable secret\n")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roShard, 0o444); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roShard, 0o600) })
	if _, err := eRO.ForgetSource("lark"); err == nil {
		t.Fatal("ForgetSource succeeded despite read-only archive shard holding forgotten lines")
	}
}

func TestProjectLogSafeIDDoubleDotSlug(t *testing.T) {
	const slug = "team..archive"
	if SafeID(slug) != slug {
		t.Fatalf("SafeID(%q) = %q, expected unchanged", slug, SafeID(slug))
	}
	shard := "- 2026-01-01 09:00 · lark · double dot shard line\n"
	active := "# Timeline · UTC\n\n- 2026-02-01 09:00 · lark · double dot active line\n"
	e := newProjectWithLogLayout(t, slug, map[string]string{"2026-01.md": shard}, &active)

	want := []string{
		"- 2026-01-01 09:00 · lark · double dot shard line",
		"- 2026-02-01 09:00 · lark · double dot active line",
	}
	if got := e.Store.Log(slug, 10); !reflect.DeepEqual(got, want) {
		t.Fatalf("Log(%q) = %q, want %q", slug, got, want)
	}
	p, ok := e.Store.Project(slug)
	if !ok {
		t.Fatalf("Project(%q) not found", slug)
	}
	tl := e.Store.projectTimeline(p, true)
	if !tl.ok || tl.count != 2 || !reflect.DeepEqual(tl.lines, want) {
		t.Fatalf("projectTimeline(%q) = %+v, want lines %q", slug, tl, want)
	}
	if matches := e.Matches(KindProject, slug, "double dot shard", 10); len(matches) == 0 {
		t.Fatalf("Matches(%q) missed shard line", slug)
	}
	if found := e.Find("double dot shard", 10); len(found) != 1 || found[0].Entry.ID != slug {
		t.Fatalf("Find(%q) = %+v", slug, found)
	}
}

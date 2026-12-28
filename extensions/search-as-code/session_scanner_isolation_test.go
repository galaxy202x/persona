package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestLoadSessionsPathIsolationAndDirectoryRules(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "s1", "/work/p1", "hello world", "reply", t0)
	proj := filepath.Join(root, ".claude", "projects", "-work-p1")
	for _, noise := range []string{
		filepath.Join(proj, ".git", "g.jsonl"),
		filepath.Join(proj, "node_modules", "n.jsonl"),
		filepath.Join(proj, "subagents", "sub.jsonl"),
	} {
		if err := os.MkdirAll(filepath.Dir(noise), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(noise, []byte(`{"type":"user","sessionId":"noise","cwd":"/work/p1","message":{"role":"user","content":"noise"}}`+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// Non-JSONL, empty and directory entries are ignored.
	if err := os.WriteFile(filepath.Join(proj, "notes.txt"), []byte(`{"type":"user","message":{"role":"user","content":"x"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(proj, "empty.jsonl"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(proj, "folder.jsonl"), 0o755); err != nil {
		t.Fatal(err)
	}
	// The extension match is case-insensitive.
	if err := os.WriteFile(filepath.Join(proj, "UP.JSONL"), []byte(
		`{"type":"user","sessionId":"upper","cwd":"/work/p1","message":{"role":"user","content":"upper case extension"}}`+"\n",
	), 0o644); err != nil {
		t.Fatal(err)
	}

	// A symlinked directory inside a session dir is not followed.
	var linkedID string
	if runtime.GOOS != "windows" {
		outside := t.TempDir()
		writeSession(t, outside, "leak", "/work/outside", "outside secret", "reply", t0)
		if err := os.Symlink(filepath.Join(outside, ".claude", "projects", "-work-outside"), filepath.Join(root, ".claude", "projects", "linked")); err != nil {
			t.Fatal(err)
		}
		linkedID = "leak"
	}

	sessions, stats := loadSessions(&State{SessionDirs: []string{root}})
	var ids []string
	for _, s := range sessions {
		ids = append(ids, s.SessionID)
	}
	slices.Sort(ids)
	want := []string{"s1", "upper"}
	if !slices.Equal(ids, want) {
		t.Fatalf("loaded sessions = %v, want %v", ids, want)
	}
	if linkedID != "" && slices.Contains(ids, linkedID) {
		t.Fatal("a symlinked directory outside the session root was traversed")
	}
	if stats.TotalSessions != 2 || stats.Incomplete {
		t.Fatalf("stats = %+v", stats)
	}

	// A configured directory that is missing marks the scan incomplete.
	_, missingStats := loadSessions(&State{SessionDirs: []string{filepath.Join(t.TempDir(), "missing")}})
	if !missingStats.Incomplete || missingStats.TotalSessions != 0 {
		t.Fatalf("missing configured dir stats = %+v", missingStats)
	}
	// A missing default directory that was not configured is normal and not incomplete.
	oldDefault := defaultSessionDirs
	t.Cleanup(func() { defaultSessionDirs = oldDefault })
	defaultSessionDirs = func() []string { return []string{filepath.Join(t.TempDir(), "missing-default")} }
	_, defaultStats := loadSessions(&State{})
	if defaultStats.Incomplete {
		t.Fatalf("missing unconfigured default dir must not mark incomplete: %+v", defaultStats)
	}
}

func TestParseSessionMalformedRecordsAndLineNumbers(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, ".claude", "projects", "-work-app")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	lines := []string{
		"",
		"not json",
		"[1,2,3]",
		`{"type":"user","sessionId":"real-id","cwd":"/work/app","gitBranch":"main","timestamp":"2026-11-09T08:00:00Z","message":{"role":"user","content":"hello pkg/a/b.go"}}`,
		`{"type":"assistant","sessionId":"real-id","timestamp":"not-a-time","message":{"role":"assistant","model":"<synthetic>","content":[{"type":"text","text":"answer"}]}}`,
		`{"type":"unknown-role","content":"ignored"}`,
		`{"role":"tool","text":"ran go test","is_tool":true,"is_error":true,"tool_name":"Bash"}`,
		`{"type":"user","sessionId":"other-id","message":{"role":"user","content":[{"type":"tool_result","is_error":true,"content":"Error: exit status 1"}]}}`,
	}
	path := filepath.Join(dir, "sid-abc.jsonl")
	if err := os.WriteFile(path, []byte(strings.Join(lines, "\n")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	mod := t0.Add(-3 * time.Hour)
	rec := parseSessionFile(path, mod)
	if rec == nil {
		t.Fatal("parseSessionFile returned nil")
	}
	if rec.SessionID != "real-id" || rec.CWD != "/work/app" || rec.Branch != "main" || rec.Project != "app" {
		t.Fatalf("metadata: id=%q cwd=%q branch=%q project=%q", rec.SessionID, rec.CWD, rec.Branch, rec.Project)
	}
	if rec.Harness != "claude-code" || rec.Model != "claude-sonnet-5-5" {
		t.Fatalf("harness=%q model=%q", rec.Harness, rec.Model)
	}
	if rec.Title != "hello pkg/a/b.go" {
		t.Fatalf("title = %q", rec.Title)
	}
	if want := time.Date(2026, 11, 9, 8, 0, 0, 0, time.UTC); !rec.UpdatedAt.Equal(want) {
		t.Fatalf("updated at = %v, want %v", rec.UpdatedAt, want)
	}
	if rec.TurnCount != 2 || rec.ToolCalls != 2 || rec.ErrorCount != 2 {
		t.Fatalf("counts: turn=%d tool=%d err=%d", rec.TurnCount, rec.ToolCalls, rec.ErrorCount)
	}
	if !slices.Contains(rec.Files, "pkg/a/b.go") {
		t.Fatalf("files = %v", rec.Files)
	}
	var gotLines []int
	for _, tr := range rec.Turns {
		gotLines = append(gotLines, tr.Line)
	}
	if !slices.Equal(gotLines, []int{4, 5, 7, 8}) {
		t.Fatalf("turn line numbers = %v, want [4 5 7 8]", gotLines)
	}
	if rec.Turns[3].Role != "error" || !rec.Turns[3].IsError || rec.Turns[3].ErrorKind != "command_or_test_failure" {
		t.Fatalf("error tool_result turn = %+v", rec.Turns[3])
	}

	// A transcript with only malformed or unrecognized records yields no turns and is skipped by loadSessions.
	emptyDir := t.TempDir()
	emptyPath := filepath.Join(emptyDir, "only-noise.jsonl")
	if err := os.WriteFile(emptyPath, []byte("bad\n{\"foo\":\"bar\"}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	sessions, _ := loadSessions(&State{SessionDirs: []string{emptyDir}})
	if len(sessions) != 0 {
		t.Fatalf("noise-only transcript was loaded: %+v", sessions)
	}
	if rec := parseSessionFile(emptyPath, t0); rec == nil || len(rec.Turns) != 0 {
		t.Fatalf("noise-only parse = %+v", rec)
	}
}

func TestSessionTextCleaningPathAndProjectHelpers(t *testing.T) {
	if got := cleanRelPath(` "/a/b/c/d.go" `); got != "b/c/d.go" {
		t.Fatalf("cleanRelPath absolute = %q", got)
	}
	if got := cleanRelPath("https://example.com/a/b.go"); got != "" {
		t.Fatalf("cleanRelPath URL = %q", got)
	}
	if got := cleanRelPath("pkg/foo.go:"); got != "pkg/foo.go" {
		t.Fatalf("cleanRelPath trailing colon = %q", got)
	}
	if got := cleanRelPath("   "); got != "" {
		t.Fatalf("cleanRelPath blank = %q", got)
	}
	if got := cleanRelPath("/a/b"); got != "/a/b" {
		t.Fatalf("cleanRelPath short absolute = %q", got)
	}

	var many []string
	for i := 0; i < 10; i++ {
		many = append(many, "pkg/file"+string(rune('a'+i))+".go")
	}
	found := extractFilesFromText(strings.Join(many, "  ") + "  pkg/filea.go")
	if len(found) != 8 {
		t.Fatalf("extractFilesFromText cap = %d, want 8: %v", len(found), found)
	}
	if found[0] != "pkg/filea.go" {
		t.Fatalf("extractFilesFromText first = %q", found[0])
	}

	// XML noise is stripped and long text is clipped.
	if got := cleanTurnText("<system-reminder>secret</system-reminder>  hi  "); got != "hi" {
		t.Fatalf("cleanTurnText noise = %q", got)
	}
	longTurn := strings.Repeat("a", 2000)
	if got := cleanTurnText(longTurn); len([]rune(got)) != 800 {
		t.Fatalf("cleanTurnText clip runes = %d, want 800", len([]rune(got)))
	}
	shortTool := "  output  "
	if got := cleanToolText(shortTool); got != "output" {
		t.Fatalf("cleanToolText short = %q", got)
	}
	longTool := strings.Repeat("b", 1000)
	clippedTool := cleanToolText(longTool)
	if !strings.Contains(clippedTool, " … ") || len([]rune(clippedTool)) != 280+3+340 {
		t.Fatalf("cleanToolText clip len = %d", len([]rune(clippedTool)))
	}

	roles := map[string]string{
		"user": "user", "Human": "user", "prompt": "user",
		"assistant": "assistant", "agent": "assistant", "model": "assistant", "ai": "assistant",
		"tool": "tool", "tool_use": "tool", "tool_result": "tool", "function": "tool",
		"error": "error", "err": "error", "system": "", "": "",
	}
	for in, want := range roles {
		if got := normalizeRole(in); got != want {
			t.Fatalf("normalizeRole(%q) = %q, want %q", in, got, want)
		}
	}
	kinds := map[string]string{
		"panic: nil pointer": "panic", "request timed out": "timeout", "HTTP 429 quota": "quota_or_ratelimit",
		"permission denied": "auth_or_permission", "test failed": "command_or_test_failure",
		"something odd": "runtime_error",
	}
	for text, want := range kinds {
		if got := classifyErrorKind(text); got != want {
			t.Fatalf("classifyErrorKind(%q) = %q, want %q", text, got, want)
		}
	}
	if !isConversationalError("Error: boom", false) || isConversationalError("it failed once", false) ||
		!isErrorTurn("it failed once", false) || !isErrorTurn("anything", true) || !isConversationalError("anything", true) {
		t.Fatal("strict vs broad error detection mismatch")
	}

	projects := map[string]string{
		inferProject("/work/my-app/", "/x/a.jsonl"):                    "my-app",
		inferProject("", "/x/.claude/projects/-foo-bar-baz/sid.jsonl"): "bar-baz",
		inferProject("", "/x/.claude/projects/projects/sid.jsonl"):     "workspace",
		inferProject("", "/x/.claude/projects/plain/sid.jsonl"):        "plain",
	}
	for got, want := range projects {
		if got != want {
			t.Fatalf("inferProject = %q, want %q", got, want)
		}
	}
	if detectHarness("/home/u/.codex/sessions/a.jsonl") != "codex" ||
		detectHarness("/home/u/.claude/projects/a.jsonl") != "claude-code" ||
		detectHarness("/tmp/CODEX/a.jsonl") != "codex" || detectHarness("/tmp/other/a.jsonl") != "claude-code" {
		t.Fatal("detectHarness mismatch")
	}

	if got := firstLineTitle("### ** title\nsecond"); got != "title" {
		t.Fatalf("firstLineTitle = %q", got)
	}
	if got := firstLineTitle("   "); got != "   " {
		t.Fatalf("firstLineTitle blank = %q", got)
	}
	if got := clipRunes("中文测试", 2); got != "中…" {
		t.Fatalf("clipRunes CJK = %q", got)
	}
	if got := clipRunes("abc", 3); got != "abc" {
		t.Fatalf("clipRunes exact = %q", got)
	}
	if shortID("12345678") != "12345678" || shortID("123456789") != "12345678" {
		t.Fatal("shortID boundary mismatch")
	}
	turns := []SessionTurn{
		{Line: 1, Role: "user", Text: "  "},
		{Line: 2, Role: "assistant", Text: "answer first"},
	}
	if got := conversationTitle(turns, "abcdefghij"); got != "answer first" {
		t.Fatalf("conversationTitle = %q", got)
	}
	if got := conversationTitle(nil, "abcdefghij"); got != "会话 abcdefgh" {
		t.Fatalf("conversationTitle fallback = %q", got)
	}
}

func TestLoadSessionsConcurrentAndCancellation(t *testing.T) {
	root := t.TempDir()
	writeSession(t, root, "c1", "/work/c", "concurrent alpha", "reply one", t0)
	writeSession(t, root, "c2", "/work/c", "concurrent beta", "reply two", t0)
	st := &State{SessionDirs: []string{root}}

	const workers = 8
	start := make(chan struct{})
	ready := sync.WaitGroup{}
	ready.Add(workers)
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ready.Done()
			<-start
			sessions, stats := loadSessions(st)
			if len(sessions) != 2 || stats.TotalSessions != 2 {
				errs <- errCount(len(sessions), stats.TotalSessions)
				return
			}
			seen := map[string]bool{}
			for _, s := range sessions {
				seen[s.SessionID] = true
			}
			if !seen["c1"] || !seen["c2"] {
				errs <- errCount(len(seen), 2)
			}
		}()
	}
	ready.Wait()
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}

	// A context that is already canceled returns no sessions.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	sessions, stats := loadSessionsContext(ctx, st)
	if len(sessions) != 0 || stats.TotalSessions != 0 {
		t.Fatalf("canceled load returned sessions=%d total=%d", len(sessions), stats.TotalSessions)
	}

	// The parse hook blocks the scan deterministically; canceling the context releases it with no sessions.
	oldHook := sessionParseHook
	entered := make(chan struct{})
	var once sync.Once
	ctx2, cancel2 := context.WithCancel(context.Background())
	done := make(chan struct{})
	t.Cleanup(func() {
		cancel2()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
		}
		sessionParseHook = oldHook
	})
	sessionParseHook = func(ctx context.Context) error {
		once.Do(func() { close(entered) })
		<-ctx.Done()
		return ctx.Err()
	}
	var gotSessions int
	go func() {
		defer close(done)
		s, _ := loadSessionsContext(ctx2, st)
		gotSessions = len(s)
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("parse hook was never reached")
	}
	cancel2()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("loadSessionsContext did not stop after cancellation")
	}
	if gotSessions != 0 {
		t.Fatalf("hooked canceled load returned %d sessions", gotSessions)
	}
}

func errCount(a, b int) error { return fmt.Errorf("unexpected session counts: %d/%d", a, b) }

func TestScanRepoFilesPatternGlobAndBounds(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "pkg", "quota.go"), "package pkg\n// quota logic\nfunc quota() {}\n")
	writeFile(t, filepath.Join(root, "docs", "guide.md"), "unrelated line\nquota mentioned here\nanother quota line\n")
	writeFile(t, filepath.Join(root, ".hidden", "secret.go"), "quota\n")
	for _, d := range []string{"node_modules", "vendor", "dist", "bin"} {
		writeFile(t, filepath.Join(root, d, "x.go"), "quota\n")
	}
	writeFile(t, filepath.Join(root, "ignore.txt"), "quota\n")
	writeFile(t, filepath.Join(root, "empty.go"), "")
	writeFile(t, filepath.Join(root, "big.go"), strings.Repeat("quota\n", (maxRepoFileBytes/6)+2))

	hits, scanned := scanRepoFilesContext(context.Background(), []string{root}, "quota", "")
	if scanned != 2 || len(hits) != 2 {
		t.Fatalf("scan quota: scanned=%d hits=%d", scanned, len(hits))
	}
	byTitle := map[string]*SearchHit{}
	for _, h := range hits {
		byTitle[h.Title] = h
	}
	qh := byTitle["pkg/quota.go"]
	if qh == nil || qh.Score != 5.0 || len(qh.Snippets) != 3 || qh.Harness != "repo" || qh.Project != filepath.Base(root) {
		t.Fatalf("path-matched hit = %+v", qh)
	}
	gh := byTitle["docs/guide.md"]
	if gh == nil || gh.Score != 7.0 || len(gh.Snippets) != 2 {
		t.Fatalf("content-matched hit = %+v", gh)
	}

	// A glob narrows the files by base name or relative path.
	mdHits, mdScanned := scanRepoFilesContext(context.Background(), []string{root}, "quota", "*.md")
	if mdScanned != 1 || len(mdHits) != 1 || mdHits[0].Title != "docs/guide.md" {
		t.Fatalf("glob *.md: scanned=%d hits=%+v", mdScanned, mdHits)
	}
	pathHits, _ := scanRepoFilesContext(context.Background(), []string{root}, "quota", "docs")
	if len(pathHits) != 1 || pathHits[0].Title != "docs/guide.md" {
		t.Fatalf("glob docs: %+v", pathHits)
	}

	// An empty pattern lists every eligible file with its first lines and a base score of 1.
	allHits, allScanned := scanRepoFilesContext(context.Background(), []string{root}, "", "")
	if allScanned != 2 || len(allHits) != 2 {
		t.Fatalf("empty pattern: scanned=%d hits=%d", allScanned, len(allHits))
	}
	for _, h := range allHits {
		if h.Score != 1.0 || len(h.Snippets) == 0 || len(h.Snippets) > 3 {
			t.Fatalf("empty-pattern hit = %+v", h)
		}
	}

	// A multi-term pattern can match the relative path as a whole even when no single line has both terms.
	termHits, termScanned := scanRepoFilesContext(context.Background(), []string{root}, "pkg quota", "")
	if termScanned != 2 || len(termHits) != 1 || termHits[0].Title != "pkg/quota.go" || termHits[0].Score != 5.0 {
		t.Fatalf("multi-term path match: scanned=%d hits=%+v", termScanned, termHits)
	}

	// An invalid regular expression degrades to literal term matching without panicking.
	if badHits, badScanned := scanRepoFilesContext(context.Background(), []string{root}, "[", ""); badScanned != 2 || len(badHits) != 0 {
		t.Fatalf("invalid regex: scanned=%d hits=%+v", badScanned, badHits)
	}

	// No directories and a canceled context both return immediately.
	if hits, scanned := scanRepoFilesContext(context.Background(), nil, "quota", ""); hits != nil || scanned != 0 {
		t.Fatalf("no dirs = %v, %d", hits, scanned)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if hits, scanned := scanRepoFilesContext(ctx, []string{root}, "quota", ""); len(hits) != 0 || scanned != 0 {
		t.Fatalf("canceled scan = %v, %d", hits, scanned)
	}
}

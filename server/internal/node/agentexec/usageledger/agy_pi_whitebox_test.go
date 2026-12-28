package usageledger

// Pure white-box AGY and Pi/Omp rules tests sunk from
// internal/node/usage_agy_test.go and usage_pi_opencode_test.go (#41307, W13-2D).

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
	"github.com/nwverse/persona/server/internal/tokenuse/usageparse"
)

func ledgerAgyPlannerLine(idx int, status string, ts time.Time, model string, in, cacheRead, out int) string {
	return fmt.Sprintf(
		`{"step_index":%d,"source":"MODEL","type":"PLANNER_RESPONSE","status":%q,"created_at":%q,"model":%q,"input_tokens":%d,"cache_read_tokens":%d,"output_tokens":%d}`+"\n",
		idx, status, ts.UTC().Format(time.RFC3339), model, in, cacheRead, out,
	)
}

const ledgerAgyAgent = "agy"

func ledgerAgySource(session func(string) string) Source {
	return ledgerSource{
		agent:   ledgerAgyAgent,
		session: session,
		parser:  usageparse.NewAgyParser(),
	}
}

func ledgerPiReply(ts time.Time, id, model string, in, out, read int) string {
	return fmt.Sprintf(`{"type":"message","id":%q,"parentId":null,"timestamp":%q,"message":{"role":"assistant","model":%q,"provider":"p",`+
		`"content":[],"usage":{"input":%d,"output":%d,"cacheRead":%d,"cacheWrite":0,"totalTokens":%d}}}`+"\n",
		id, ts.Format("2006-01-02T15:04:05.000Z07:00"), model, in, out, read, in+out+read)
}

func ledgerStatPath(t *testing.T, path string, src Source) Path {
	t.Helper()
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return Path{Path: path, Stat: st, Source: src}
}

// Antigravity (agy) transcript metering in usageledger: input_tokens exclusive of cache_read_tokens,
// ignoring USER_INPUT/RUNNING/non-JSON lines, cross-file fork dedup, parallel same-second sessions,
// incremental append, truncation/rewind dedup, and firstTime("created_at").
func TestUsageMeterAgyAccountingAppendRewindAndForkDedup(t *testing.T) {
	bindLedgerHost(t)
	now := time.Now().UTC().Truncate(time.Minute).Add(20 * time.Second)
	dir := t.TempDir()

	write := func(name, body string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}

	step1 := ledgerAgyPlannerLine(1, "DONE", now, "gemini-4-neon-medium", 23514, 0, 795)
	step2 := ledgerAgyPlannerLine(7, "DONE", now.Add(5*time.Second), "gemini-4-neon-medium", 7736, 23515, 789)
	p1 := write("conv1.jsonl",
		`{"step_index":0,"type":"USER_INPUT","status":"DONE","created_at":"`+now.Format(time.RFC3339)+`","content":"hello"}`+"\n"+
			ledgerAgyPlannerLine(1, "RUNNING", now, "gemini-4-neon-medium", 100, 0, 10)+
			step1+
			"not-json\n"+
			step2)
	p2 := write("conv2.jsonl", ledgerAgyPlannerLine(1, "DONE", now, "gemini-4-neon-medium", 1000, 4000, 200))
	pFork := write("convFork.jsonl", step1+ledgerAgyPlannerLine(9, "DONE", now, "gemini-4-neon-medium", 500, 1500, 100))
	pParallel := write("convParallel.jsonl", ledgerAgyPlannerLine(1, "DONE", now, "gemini-4-neon-medium", 1234, 0, 56))

	src := ledgerAgySource(func(p string) string {
		return "agy-" + strings.TrimSuffix(filepath.Base(p), ".jsonl")
	})
	m := NewLiveMeter()
	sessions := map[string]bool{}
	m.LauncherOf = func(s string) string { sessions[s] = true; return "agy-launcher" }
	cutoff := now.Add(-time.Hour)
	for _, p := range []string{p1, p2, pFork, pParallel} {
		m.Scan(ledgerStatPath(t, p, src), cutoff)
	}
	for _, id := range []string{"agy-conv1", "agy-conv2", "agy-convFork", "agy-convParallel"} {
		if !sessions[id] {
			t.Errorf("launcherOf not asked for %s (asked %v)", id, sessions)
		}
	}

	minute := now.Unix() / 60 * 60
	b := m.Buckets[Key{Minute: minute, Model: "gemini-4-neon-medium", Launcher: "agy-launcher", Agent: ledgerAgyAgent, Dir: ""}]
	if b == nil {
		t.Fatalf("missing agy bucket; buckets=%+v", m.Buckets)
	}
	// Requests: conv1 (2) + conv2 (1) + convFork (1 new; step1 deduped) + convParallel (1) = 5.
	wantIn := int64(23514 + 7736 + 1000 + 500 + 1234)
	wantCacheRead := int64(0 + 23515 + 4000 + 1500 + 0)
	wantOut := int64(795 + 789 + 200 + 100 + 56)
	if b.Requests != 5 || b.Input != wantIn || b.CacheRead != wantCacheRead || b.Output != wantOut {
		t.Fatalf("bucket = %+v, want req=5 in=%d cache_read=%d out=%d", b, wantIn, wantCacheRead, wantOut)
	}

	// Incremental append: only the newly appended step is counted.
	step3 := ledgerAgyPlannerLine(12, "DONE", now.Add(10*time.Second), "gemini-4-neon-medium", 300, 900, 50)
	fh, err := os.OpenFile(p1, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fh.WriteString(step3); err != nil {
		fh.Close()
		t.Fatal(err)
	}
	fh.Close()
	m.Scan(ledgerStatPath(t, p1, src), cutoff)
	if b.Requests != 6 || b.Input != wantIn+300 || b.CacheRead != wantCacheRead+900 || b.Output != wantOut+50 {
		t.Fatalf("after append: bucket = %+v", b)
	}

	// Truncation/rewind: rewrite p1 shorter with step1 (already counted) + a new replacement step.
	stepRewound := ledgerAgyPlannerLine(7, "DONE", now.Add(15*time.Second), "gemini-4-neon-medium", 400, 2000, 70)
	if err := os.WriteFile(p1, []byte(step1+stepRewound), 0o600); err != nil {
		t.Fatal(err)
	}
	m.Scan(ledgerStatPath(t, p1, src), cutoff)
	// step1 must NOT be double-counted; stepRewound MUST be counted.
	if b.Requests != 7 || b.Input != wantIn+300+400 || b.CacheRead != wantCacheRead+900+2000 || b.Output != wantOut+50+70 {
		t.Fatalf("after rewind: bucket = %+v", b)
	}

	// firstTime recognizes agy's created_at field for large-file startOffset seeking.
	ts := firstTime([]byte(`{"step_index":1,"type":"PLANNER_RESPONSE","created_at":"2026-11-28T08:54:18Z","input_tokens":1}`))
	if !ts.Equal(time.Date(2026, 11, 28, 8, 54, 18, 0, time.UTC)) {
		t.Fatalf("firstTime(created_at) = %v", ts)
	}
}

// A newly created 0-byte transcript must not permanently latch an unresolved session or directory
// before its opening step is flushed (#39496).
func TestUsageMeterZeroByteInitialScanDefersAttribution(t *testing.T) {
	bindLedgerHost(t)
	now := time.Now().UTC().Truncate(time.Minute).Add(20 * time.Second)
	cutoff := now.Add(-time.Hour)
	subPath := filepath.Join(t.TempDir(), "sub.jsonl")
	if err := os.WriteFile(subPath, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	resolved := false
	src := ledgerAgySource(func(string) string {
		if resolved {
			return "agy-parent"
		}
		return "agy-unresolved"
	})
	m := NewLiveMeter()
	m.LauncherOf = func(session string) string {
		if session == "agy-parent" {
			return "custom-agy"
		}
		return ""
	}
	m.FileDir = func(f Path) string {
		if f.Source.Session(f.Path) == "agy-parent" {
			return "~/work/project-b"
		}
		return proto.UsageDirUnknown
	}

	// Tick 1: file exists with 0 bytes -> must not latch in m.Files.
	m.Scan(ledgerStatPath(t, subPath, src), cutoff)
	if _, latched := m.Files[subPath]; latched {
		t.Fatalf("0-byte transcript latched prematurely in m.Files")
	}

	// Tick 2: opening header + first PLANNER_RESPONSE land.
	resolved = true
	body := ledgerAgyPlannerLine(1, "DONE", now.Add(time.Second), "gemini-4-neon-high", 700, 1300, 70)
	if err := os.WriteFile(subPath, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	m.Scan(ledgerStatPath(t, subPath, src), cutoff)

	wantKey := Key{Minute: now.Unix() / 60 * 60, Model: "gemini-4-neon-high", Launcher: "custom-agy", Agent: ledgerAgyAgent, Dir: "~/work/project-b"}
	b := m.Buckets[wantKey]
	if b == nil || b.Requests != 1 || b.Input != 700 || b.CacheRead != 1300 || b.Output != 70 {
		t.Fatalf("bucket = %+v, want %+v with req=1 in=700 cr=1300 out=70; all=%+v", b, wantKey, m.Buckets)
	}
}

// Pi and Omp transcripts meter under their own agents and sessions, deduplicating fork copies by entry id and time.
func TestUsageMeterPiAndOmpWhitebox(t *testing.T) {
	bindLedgerHost(t)
	now := time.Now().UTC().Truncate(time.Minute).Add(30 * time.Second)
	dir := t.TempDir()
	write := func(name, body string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	p1 := write("2026-11-17T08-00-00-000Z_0f1e2d3c.jsonl",
		`{"type":"session","version":3,"id":"0f1e2d3c","timestamp":"2026-11-17T08:00:00.000Z","cwd":"/w"}`+"\n"+
			ledgerPiReply(now, "a1", "model-a", 3, 40, 500))
	p2 := write("2026-11-17T09-00-00-000Z_4b5a6978.jsonl",
		ledgerPiReply(now, "a1", "model-a", 3, 40, 500)+
			ledgerPiReply(now, "a2", "model-a", 1, 2, 0))
	p3 := write("2026-11-17T08-00-00-000Z_019a7c00-0000-7000-8000-000000000001.jsonl",
		ledgerPiReply(now, "b1", "model-b", 5, 6, 7))

	sessionFromName := func(p string) string {
		base := strings.TrimSuffix(filepath.Base(p), ".jsonl")
		if _, id, ok := strings.Cut(base, "_"); ok {
			return id
		}
		return base
	}
	piSrc := ledgerSource{agent: tokenuse.Pi, session: sessionFromName, parser: usageparse.PiParser(tokenuse.Pi)}
	ompSrc := ledgerSource{agent: tokenuse.Omp, session: sessionFromName, parser: usageparse.PiParser(tokenuse.Omp)}

	m := NewLiveMeter()
	sessions := map[string]bool{}
	m.LauncherOf = func(s string) string { sessions[s] = true; return "l" }
	cutoff := now.Add(-time.Hour)
	m.Scan(ledgerStatPath(t, p1, piSrc), cutoff)
	m.Scan(ledgerStatPath(t, p2, piSrc), cutoff)
	m.Scan(ledgerStatPath(t, p3, ompSrc), cutoff)

	minute := now.Unix() / 60 * 60
	if b := m.Buckets[Key{Minute: minute, Model: "model-a", Launcher: "l", Agent: tokenuse.Pi, Dir: ""}]; b == nil || b.Requests != 2 || b.Output != 42 || b.CacheRead != 500 {
		t.Fatalf("pi = %+v, want a1 once and a2", b)
	}
	if b := m.Buckets[Key{Minute: minute, Model: "model-b", Launcher: "l", Agent: tokenuse.Omp, Dir: ""}]; b == nil || b.Requests != 1 || b.Input != 5 {
		t.Fatalf("omp = %+v", b)
	}
	for _, s := range []string{"0f1e2d3c", "4b5a6978", "019a7c00-0000-7000-8000-000000000001"} {
		if !sessions[s] {
			t.Errorf("launcher not asked for session %s (asked %v)", s, sessions)
		}
	}
}

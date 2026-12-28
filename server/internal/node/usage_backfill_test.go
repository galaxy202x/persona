package node

import (
	"context"
	"encoding/json"
	"io"
	"log"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/node/usagezst"
	"github.com/nwverse/persona/server/internal/node/usagezst/zsttest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/tokenuse"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// Compressed .jsonl.zst rollouts must produce identical token counts, models, directories, head timestamps, and fork
// deduplication to uncompressed .jsonl rollouts across live metering and weekly backfill.
func TestUsageZstPlaintextEquivalence(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	now := time.Now().UTC().Truncate(time.Hour)
	day1, day2, recent := now.Add(-10*24*time.Hour), now.Add(-4*24*time.Hour), now.Add(-2*time.Hour)
	type snapshot struct {
		firstTimes     []time.Time
		backfill, live []proto.UsageBucket
	}
	run := func(compressed bool) snapshot {
		n, home := testNode(t)
		zsttest.WriteEquivalenceSet(t, home, day1, day2, recent, now, compressed)
		n.usageDirs.p.Store(usageledger.NewDirBook(home))
		lim := &usageledger.Limiter{Rate: 1 << 40, Start: time.Now()}
		since, before := now.Add(-20*24*time.Hour), now.Add(-26*time.Hour)
		files := n.backfillFiles(context.Background(), since, lim)
		var firsts []time.Time
		for _, f := range files {
			firsts = append(firsts, f.First)
		}
		slices.SortFunc(firsts, time.Time.Compare)
		var bf []proto.UsageBucket
		for start := usageledger.Start(files, nil, since); start.Before(before); {
			end := zsttest.MinTime(start.Add(usageledger.BackfillSlice), before)
			got, err := n.usageScanHorizon(context.Background(), files, nil, start, end, before, lim)
			if err != nil {
				t.Fatal(err)
			}
			bf = append(bf, got...)
			start = end
		}
		m := usageledger.NewLiveMeter()
		m.FileDir = n.usageFileDirs(false)
		cutoff := now.Add(-usageledger.Window)
		for _, f := range n.usageFiles(cutoff) {
			m.Scan(f, cutoff)
		}
		var live []proto.UsageBucket
		for _, b := range m.Buckets {
			live = append(live, b.UsageBucket)
		}
		zsttest.SortBuckets(live)
		return snapshot{firsts, bf, live}
	}
	plain, zst := run(false), run(true)
	if len(plain.backfill) == 0 || len(plain.live) == 0 {
		t.Fatalf("empty baseline: backfill=%d live=%d", len(plain.backfill), len(plain.live))
	}
	if !reflect.DeepEqual(plain, zst) {
		t.Fatalf("plain vs zst mismatch:\nplain=%+v\nzst  =%+v", plain, zst)
	}
	if got := (usagemeterlocal.Codex{}).Session("/tmp/rollout-custom.jsonl.zst"); got != "rollout-custom" {
		t.Fatalf("session fallback = %q, want rollout-custom", got)
	}
}

// Live meter handles .jsonl <-> .jsonl.zst compression transitions without doubling and skips unchanged .jsonl.zst.
func TestUsageZstLiveMeterCachingAndCompressionSwitch(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute).Add(10 * time.Second)
	cutoff := now.Add(-usageledger.Window)
	dir := t.TempDir()
	const id = "019b2000-0000-7000-8000-000000000001"
	plainPath := filepath.Join(dir, "rollout-2026-01-01T00-00-00-"+id+".jsonl")
	zstPath := plainPath + ".zst"

	zsttest.WriteRollout(t, plainPath, zsttest.SyntheticCodexRollout(id, "/work/app", now, "gpt-6-codex", 2, time.Second), false, time.Time{})
	var opens zsttest.OpenCounter
	orig := usageledger.Host.Open
	usageledger.Host.Open = opens.Wrap(orig)
	t.Cleanup(func() { usageledger.Host.Open = orig })

	m := usageledger.NewLiveMeter()
	key := usageledger.Key{Minute: now.Unix() / 60 * 60, Model: "gpt-6-codex", Launcher: "", Agent: tokenuse.Codex, Dir: ""}
	scanFile(t, m, plainPath, cutoff)
	if b := m.Buckets[key]; b == nil || b.Requests != 2 {
		t.Fatalf("after plain scan = %+v", b)
	}
	zsttest.WriteRollout(t, zstPath, zsttest.SyntheticCodexRollout(id, "/work/app", now, "gpt-6-codex", 3, time.Second), true, time.Time{})
	_ = os.Remove(plainPath)
	opens.Reset()
	scanFile(t, m, zstPath, cutoff)
	if opens.Count(zstPath) != 1 || m.Buckets[key].Requests != 3 {
		t.Fatalf("after .jsonl->.zst: opens=%d reqs=%d", opens.Count(zstPath), m.Buckets[key].Requests)
	}
	opens.Reset()
	for range 5 {
		scanFile(t, m, zstPath, cutoff)
	}
	if opens.Count(zstPath) != 0 {
		t.Fatalf("unchanged .zst reopened %d times, want 0", opens.Count(zstPath))
	}
	zsttest.WriteRollout(t, zstPath, zsttest.SyntheticCodexRollout(id, "/work/app", now, "gpt-6-codex", 4, time.Second), true, time.Time{})
	opens.Reset()
	scanFile(t, m, zstPath, cutoff)
	if opens.Count(zstPath) != 1 || m.Buckets[key].Requests != 4 {
		t.Fatalf("after updated .zst: opens=%d reqs=%d", opens.Count(zstPath), m.Buckets[key].Requests)
	}
	zsttest.WriteRollout(t, plainPath, zsttest.SyntheticCodexRollout(id, "/work/app", now, "gpt-6-codex", 5, time.Second), false, time.Time{})
	_ = os.Remove(zstPath)
	scanFile(t, m, plainPath, cutoff)
	if m.Buckets[key].Requests != 5 {
		t.Fatalf("after .zst->.jsonl: reqs=%d, want 5", m.Buckets[key].Requests)
	}
}

// Across weekly slices with usageDirs/headCwd active, each .jsonl.zst is streamed once and filtered-out agents are skipped.
func TestUsageBackfillZstSinglePassNoCrossWeekRedecoding(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	n, home := testNode(t)
	now := time.Now().UTC().Truncate(time.Hour)
	w1 := now.Add(-6 * usageledger.BackfillSlice)
	w2, w3, horizon := w1.Add(usageledger.BackfillSlice), w1.Add(2*usageledger.BackfillSlice), now.Add(-26*time.Hour)
	usageTempRootsAre(t)
	claudePath := filepath.Join(home, ".claude", "projects", "-work-app", "ignored.jsonl")
	zsttest.WriteRollout(t, claudePath, claudeReply(w1.Add(time.Hour), "c1", "claude-opus-5-5", 1, 0, 0, 1), false, time.Time{})
	singlePath, multiPath, forkPath := zsttest.WriteSinglePassSet(t, home, w1, w2, w3, now, usageledger.BackfillHead+4096)
	n.usageDirs.p.Store(usageledger.NewDirBook(home))

	var opens zsttest.OpenCounter
	orig := usageledger.Host.Open
	usageledger.Host.Open = opens.Wrap(orig)
	t.Cleanup(func() { usageledger.Host.Open = orig })

	lim := &usageledger.Limiter{Rate: 1 << 40, Start: time.Now()}
	ranges := map[string]usageledger.Range{tokenuse.Codex: {Since: w1.Unix(), Before: horizon.Unix()}}
	files := n.backfillFilesFor(context.Background(), w1.Add(-usageledger.BackfillSlice), lim, ranges)
	if opens.Count(claudePath) != 0 {
		t.Fatalf("filtered-out claude file opened %d times", opens.Count(claudePath))
	}
	opens.Reset()
	var totalReqs int
	var totalOut int64
	dirsSeen := map[string]int{}
	for start := w1; start.Before(horizon); {
		end := zsttest.MinTime(start.Add(usageledger.BackfillSlice), horizon)
		buckets, err := n.usageScanHorizon(context.Background(), files, nil, start, end, horizon, lim)
		if err != nil {
			t.Fatal(err)
		}
		for _, b := range buckets {
			totalReqs += b.Requests
			totalOut += b.Output
			dirsSeen[b.Dir] += b.Requests
		}
		start = end
	}
	if totalReqs != 6 || totalOut != 285 || dirsSeen["~/work-a"] != 2 || dirsSeen["~/work-b"] != 4 {
		t.Fatalf("totals=%d/%d dirs=%v", totalReqs, totalOut, dirsSeen)
	}
	if opens.Count(singlePath) != 1 || opens.Count(multiPath) != 2 || opens.Count(forkPath) != 1 {
		t.Fatalf("scan opens across 6 weeks (headCwd active): single=%d multi=%d fork=%d, want 1/2/1", opens.Count(singlePath), opens.Count(multiPath), opens.Count(forkPath))
	}
}

// backfillUsage advertises zst:true, survives corrupt streams, and aborts without sending done:true when a stream hits the cap.
func TestUsageZstWireBackfill(t *testing.T) {
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	oldDelay := usageledger.BackfillDelay
	usageledger.BackfillDelay = 0
	t.Cleanup(func() { usageledger.BackfillDelay = oldDelay })

	n, home := testNode(t)
	now := time.Now().UTC().Truncate(time.Hour)
	day := now.Add(-3 * 24 * time.Hour)
	since, before := day.Add(-time.Hour), now.Add(-26*time.Hour)
	archived := filepath.Join(home, ".codex", "archived_sessions")
	repoDir := usageMkdir(t, home, "repo")
	validPath := filepath.Join(archived, "rollout-2026-01-01T00-00-00-019b5000-0000-7000-8000-000000000001.jsonl.zst")
	corruptPath := filepath.Join(archived, "rollout-2026-01-01T00-00-00-019b5000-0000-7000-8000-000000000002.jsonl.zst")
	zsttest.WriteRollout(t, corruptPath, "not-valid-zstd", false, time.Time{})
	zsttest.WriteRollout(t, validPath, zsttest.SyntheticCodexRollout("019b5000-0000-7000-8000-000000000001", repoDir, day.Add(5*time.Minute), "gpt-6-codex", 2, time.Minute), true, time.Time{})

	runWire := func() (json.RawMessage, []json.RawMessage) {
		in, answers := io.Pipe()
		mgr := zsttest.NewBackfillWireManager(answers, since.Unix(), before.Unix())
		n.logger = log.New(io.Discard, "", 0)
		n.peer = rpc.New("backfill-zst-test", mgr)
		go func() { _ = n.peer.Serve(context.Background(), in) }()
		ready := make(chan struct{})
		close(ready)
		n.backfillUsage(context.Background(), ready)
		n.peer.Close(io.EOF)
		_ = answers.Close()
		return <-mgr.Statuses, mgr.DrainPuts()
	}

	stRaw, puts := runWire()
	zsttest.AssertZstPut(t, stRaw, puts, 2)

	// Decompression bomb hitting cap aborts backfillUsage WITHOUT sending done:true.
	t.Cleanup(usagezst.SetLimitsForTest(32<<10, 2, 0))
	bombPath := filepath.Join(archived, "rollout-2026-01-01T00-00-00-019b5000-0000-7000-8000-000000000003.jsonl.zst")
	zsttest.WriteRollout(t, bombPath, zsttest.BombRollout("019b5000-0000-7000-8000-000000000003", repoDir, day.Add(5*time.Minute), 256<<10), true, time.Time{})
	expireRollouts(filepath.Join(home, ".codex"), true)
	if _, bombPuts := runWire(); len(bombPuts) != 0 {
		t.Fatalf("capped bomb sent %d backfill puts (must abort without marking done): %s", len(bombPuts), bombPuts[0])
	}
}

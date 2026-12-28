package node

import (
	"context"
	"io"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/node/usagezst"
	"github.com/nwverse/persona/server/internal/proto"
)

// Backfill planning and scanning rules live in usageledger. The root keeps only
// the manager RPC orchestration and the *Node file discovery/scan wiring.

// backfillUsage asks the manager for history ranges and scans week by week.
func (n *Node) backfillUsage(ctx context.Context, stateLoaded <-chan struct{}) {
	select {
	case <-ctx.Done():
		return
	case <-stateLoaded:
	}
	select {
	case <-ctx.Done():
		return
	case <-time.After(usageledger.BackfillDelay):
	}
	if n.peer == nil {
		return
	}
	names := n.usageAgents()
	var st usageledger.Status
	cctx, cancel := context.WithTimeout(ctx, usageledger.BackfillCall)
	err := n.peer.Call(cctx, "usage.backfill.status", map[string]any{"agents": names, "zst": true}, &st)
	cancel()
	if err != nil {
		return
	}
	ranges, since, before, ok := usageledger.Plan(names, st)
	if !ok {
		return
	}
	started := time.Now()
	lim := &usageledger.Limiter{Rate: usageledger.BackfillRate, Start: started}
	files := n.backfillFilesFor(ctx, since, lim, ranges)
	queries := slices.DeleteFunc(n.usageQueries(), func(q usageledger.Query) bool { _, want := ranges[q.Agent()]; return !want })
	qenv := opencodeNodeEnv{n: n}
	var firsts []time.Time
	for _, q := range queries {
		firsts = append(firsts, q.First(ctx, qenv))
	}
	read, hours := 0, 0
	resolved := map[string]*proto.UsageDir{}
	for start := usageledger.Start(files, firsts, since); start.Before(before); {
		end := start.Add(usageledger.BackfillSlice)
		if end.After(before) {
			end = before
		}
		buckets, err := n.usageScanHorizon(ctx, files, queries, start, end, before, lim)
		if err != nil {
			if ctx.Err() == nil && n.logger != nil {
				n.logger.Printf("usage backfill: %v (%d hours stored)", err, hours)
			}
			return
		}
		buckets, agents := usageledger.Week(buckets, ranges, start, end)
		for _, req := range usageledger.Requests(buckets, end, end.Equal(before)) {
			req.Agents = agents
			req.Zst = true
			if dirs := usageledger.BackfillDirs(ctx, n.home, req.Buckets, resolved); len(dirs) > 0 {
				req.Dirs = dirs
			}
			var res struct {
				Stored int `json:"stored"`
			}
			cctx, cancel := context.WithTimeout(ctx, usageledger.BackfillCall)
			err := n.peer.Call(cctx, "usage.backfill", req, &res)
			cancel()
			if err != nil {
				n.logger.Printf("usage backfill: %v (%d hours stored)", err, hours)
				return
			}
			hours += res.Stored
		}
		read += len(buckets)
		start = end
	}
	n.logger.Printf("usage backfill: %d buckets read in %s, %d hours stored", read, time.Since(started).Round(time.Second), hours)
}

func (n *Node) backfillFiles(ctx context.Context, since time.Time, lim *usageledger.Limiter) []usageledger.BackfillFile {
	return n.backfillFilesFor(ctx, since, lim, nil)
}

func (n *Node) backfillFilesFor(ctx context.Context, since time.Time, lim *usageledger.Limiter, agents map[string]usageledger.Range) []usageledger.BackfillFile {
	paths := n.usageFiles(since)
	out := make([]usageledger.BackfillFile, 0, len(paths))
	buf := make([]byte, usageledger.BackfillHead)
	budget := usagezst.NewBackfillBudget(usagezst.DefaultCacheLimit())
	wrap := func(r io.Reader) io.Reader { return &usageledger.LimitedReader{Ctx: ctx, R: r, Lim: lim} }
	onPlain := func(nr int) {
		if lim != nil {
			_ = lim.Wait(ctx, nr)
		}
	}
	for _, p := range paths {
		if ctx.Err() != nil {
			break
		}
		if agents != nil {
			if _, ok := agents[p.Source.Agent()]; !ok {
				continue
			}
		}
		f := usageledger.BackfillFile{Path: p}
		if usagezst.IsZst(p.Path) {
			f.Zst = usagezst.NewBackfillState(budget)
		}
		f.First, f.Cwd = usagezst.ReadHead(ctx, p.Path, usageledger.Host.Open, buf, wrap, onPlain)
		out = append(out, f)
	}
	return out
}

func (n *Node) usageScanHorizon(ctx context.Context, files []usageledger.BackfillFile, queries []usageledger.Query, start, end, horizon time.Time, lim *usageledger.Limiter) ([]proto.UsageBucket, error) {
	m := usageledger.NewMeter()
	m.LauncherOf = func(session string) string {
		st, _ := n.state.get(session)
		return st.Launcher
	}
	if dirs := n.usageDirs.get(); dirs != nil {
		m.FileDir = n.usageFileDirs(dirs.Temps)
		m.RecordDir = func(q usageledger.Query, session string) string {
			return n.usageSessionDir(session, q.Dir(session), dirs.Temps)
		}
		m.CwdDir = func(bf *usageledger.BackfillFile) string {
			session := bf.Path.Source.Session(bf.Path.Path)
			return n.usageSessionDir(session, bf.Cwd, dirs.Temps)
		}
	}
	return usageledger.ScanHorizon(ctx, m, files, queries, opencodeNodeEnv{n: n}, start, end, horizon, lim)
}

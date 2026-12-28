package usageledger

import (
	"cmp"
	"context"
	"io"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/tokenuse"
)

// Backfill timing and sizing constants.
const (
	BackfillRate  = 4 << 20
	backfillRead  = 256 << 10
	backfillChunk = 2000
	BackfillCall  = 30 * time.Second
	BackfillSlice = 7 * 24 * time.Hour
	backfillPast  = 50
	backfillSmall = 256 << 10
	BackfillHead  = 64 << 10
	// backfillStep is the bucket step a historical scan aggregates to: one hour.
	backfillStep = int64(time.Hour / time.Second)
)

// BackfillDelay is overridable in tests.
var BackfillDelay = 3 * time.Minute

// Range is the manager's requested read window for one agent.
type rangeType struct {
	Done   bool  `json:"done"`
	Since  int64 `json:"since"`
	Before int64 `json:"before"`
}

// Status is the manager's usage.backfill.status answer.
type statusType struct {
	Range
	Agents map[string]Range `json:"agents"`
}

// Plan selects the agents and common window to read.
func Plan(agents []string, st Status) (ranges map[string]Range, since, before time.Time, ok bool) {
	ranges = map[string]Range{}
	for _, a := range agents {
		r := st.Range
		if st.Agents != nil {
			var answered bool
			if r, answered = st.Agents[a]; !answered {
				continue
			}
		}
		if r.Done || r.Since >= r.Before {
			continue
		}
		ranges[a] = r
		if s := time.Unix(r.Since, 0); since.IsZero() || s.Before(since) {
			since = s
		}
		if b := time.Unix(r.Before, 0); b.After(before) {
			before = b
		}
	}
	return ranges, since, before, len(ranges) > 0
}

// Week keeps the buckets inside the requested ranges and names the agents the
// week reads.
func Week(buckets []proto.UsageBucket, ranges map[string]Range, start, end time.Time) ([]proto.UsageBucket, []string) {
	var agents []string
	for a, r := range ranges {
		if r.Since < end.Unix() && r.Before > start.Unix() {
			agents = append(agents, a)
		}
	}
	slices.Sort(agents)
	keep := buckets[:0]
	for _, b := range buckets {
		if r, ok := ranges[b.Agent]; ok && b.Minute >= r.Since && b.Minute < r.Before {
			keep = append(keep, b)
		}
	}
	return keep, agents
}

// Request is one typed usage.backfill RPC payload.
type requestType struct {
	Buckets []proto.UsageBucket `json:"buckets"`
	Through int64               `json:"through"`
	Done    bool                `json:"done"`
	Agents  []string            `json:"agents,omitempty"`
	Dirs    []proto.UsageDir    `json:"dirs,omitempty"`
	Zst     bool                `json:"zst,omitempty"`
}

// Requests builds the week's chunked requests.
func Requests(buckets []proto.UsageBucket, end time.Time, done bool) []Request {
	chunks := Chunks(buckets, backfillChunk)
	out := make([]Request, len(chunks))
	for i, chunk := range chunks {
		last := i == len(chunks)-1
		through := end.Add(-time.Hour).Unix()
		if !last {
			through = chunk[len(chunk)-1].Minute
		}
		out[i] = Request{Buckets: chunk, Through: through, Done: done && last}
	}
	return out
}

// BackfillFile is a transcript the backfill reads with its head facts.
type backfillFile struct {
	Path
	First time.Time
	Cwd   string
	Zst   BackfillState
}

// Start computes where the weeks begin.
func Start(files []BackfillFile, firsts []time.Time, since time.Time) time.Time {
	var first time.Time
	for _, f := range files {
		if f.First.IsZero() {
			return since
		}
		if first.IsZero() || f.First.Before(first) {
			first = f.First
		}
	}
	for _, t := range firsts {
		if !t.IsZero() && (first.IsZero() || t.Before(first)) {
			first = t
		}
	}
	if first.IsZero() || !first.After(since) {
		return since
	}
	return first.Truncate(time.Hour)
}

// overlaps reports whether the file can hold lines from [start,end).
func (f BackfillFile) overlaps(start, end time.Time) bool {
	return f.Stat.ModTime().After(start) && (f.First.IsZero() || f.First.Before(end))
}

// Chunks splits buckets without separating one hour across requests.
func Chunks(buckets []proto.UsageBucket, size int) [][]proto.UsageBucket {
	if len(buckets) == 0 {
		return [][]proto.UsageBucket{nil}
	}
	var out [][]proto.UsageBucket
	start := 0
	for i := 1; i < len(buckets); i++ {
		if i-start >= size && buckets[i].Minute != buckets[i-1].Minute {
			out = append(out, buckets[start:i])
			start = i
		}
	}
	return append(out, buckets[start:])
}

// Limiter paces backfill reads.
type limiter struct {
	Rate  float64
	Start time.Time
	Read  int64
}

// Wait accounts for n bytes and waits until they fit the rate.
func (l *Limiter) Wait(ctx context.Context, n int) error {
	if ctx == nil {
		ctx = context.Background()
	}
	if l == nil || l.Rate <= 0 || math.IsNaN(l.Rate) || math.IsInf(l.Rate, 0) {
		return ctx.Err()
	}
	if n > 0 {
		l.Read += int64(n)
	}
	ahead := time.Duration(float64(l.Read)/l.Rate*float64(time.Second)) - time.Since(l.Start)
	if ahead <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(ahead)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// LimitedReader wraps a reader through a Limiter and caps each read.
type limitedReader struct {
	Ctx context.Context
	R   io.Reader
	Lim *Limiter
}

// Read implements io.Reader.
func (r *LimitedReader) Read(p []byte) (int, error) {
	if len(p) > backfillRead {
		p = p[:backfillRead]
	}
	if err := r.Ctx.Err(); err != nil {
		return 0, err
	}
	n, err := r.R.Read(p)
	if r.Lim != nil {
		if werr := r.Lim.Wait(r.Ctx, n); werr != nil && err == nil {
			err = werr
		}
	}
	return n, err
}

// scanSlice reads one plaintext file's slice and counts it.
func (m *Meter) scanSlice(ctx context.Context, f Path, start, end time.Time, lim *Limiter) (read int64, err error) {
	if Host.Zst.IsZst(f.Path) {
		return m.scanZstSlice(ctx, &BackfillFile{Path: f}, start, end, end, lim)
	}
	fh, err := openFile(f.Path)
	if err != nil {
		return 0, ctx.Err()
	}
	defer fh.Close()
	off, probed := startOffsetFrom(f.Path, f.Stat.Size(), start, backfillSmall)
	if lim != nil {
		if err := lim.Wait(ctx, int(probed)); err != nil {
			return 0, err
		}
	}
	uf := m.newAttributedFile(f, off)
	r := &LimitedReader{Ctx: ctx, R: io.NewSectionReader(fh, off, f.Stat.Size()-off), Lim: lim}
	past := 0
	read = off + eachLineAt(r, func(line []byte, _, _ int64) bool {
		if ts := firstTime(line); !ts.IsZero() {
			if ts.Before(end) {
				past = 0
			} else if past++; past >= backfillPast {
				return false
			}
		}
		if rec, ok := uf.Parser.Line(line); ok {
			m.Add(uf, rec, start)
		}
		return true
	})
	return read, ctx.Err()
}

func (m *Meter) newBackfillZstFile(bf *BackfillFile) *File {
	uf := m.newFile(bf.Path, 0)
	if m.LegacyCodex != "" && bf.Source.Agent() == tokenuse.Codex && Host.CodexSource != nil {
		uf.Session = Host.CodexSource(bf.Path.Path, m.LegacyCodex)
	}
	if m.FileDir == nil {
		return uf
	}
	if dir, ok := bf.Zst.CachedDir(); ok {
		uf.Dir = dir
		return uf
	}
	if bf.Cwd != "" && m.CwdDir != nil {
		if dir := m.CwdDir(bf); dir != "" {
			uf.Dir = dir
		}
	}
	if uf.Dir == "" {
		uf.Dir = m.FileDir(bf.Path)
	}
	bf.Zst.SetDir(uf.Dir)
	return uf
}

// scanZstSlice streams one compressed file's slice.
func (m *Meter) scanZstSlice(ctx context.Context, bf *BackfillFile, start, end, horizon time.Time, lim *Limiter) (int64, error) {
	var uf *File
	ensure := func() *File {
		if uf == nil {
			uf = m.newBackfillZstFile(bf)
		}
		return uf
	}
	return bf.Zst.ScanSlice(
		ctx, bf.Path.Path, bf.Stat.Size(), m.opener(),
		func(r io.Reader) io.Reader { return &LimitedReader{Ctx: ctx, R: r, Lim: lim} },
		func(r io.Reader, fn func([]byte) bool) int64 {
			return eachLineAt(r, func(line []byte, _, _ int64) bool { return fn(line) })
		},
		func(line []byte) (tokenuse.Record, bool) { return ensure().Parser.Line(line) },
		func(rec tokenuse.Record) { m.Add(ensure(), rec, start) },
		start, end, horizon, backfillPast,
	)
}

// sortBuckets orders buckets by minute/model/launcher.
func sortBuckets(out []proto.UsageBucket) {
	slices.SortFunc(out, func(a, b proto.UsageBucket) int {
		return cmp.Or(cmp.Compare(a.Minute, b.Minute), cmp.Compare(a.Model, b.Model), cmp.Compare(a.Launcher, b.Launcher))
	})
}

// ScanHorizon runs one meter over files and database queries for a window,
// returning sorted whole buckets. The meter is configured with the directory
// ports by the caller.
func ScanHorizon(
	ctx context.Context,
	m *Meter,
	files []BackfillFile,
	queries []Query,
	qenv QueryEnv,
	start, end, horizon time.Time,
	lim *Limiter,
) ([]proto.UsageBucket, error) {
	m.Step, m.Until, m.Seen = backfillStep, end, map[uint64]struct{}{}
	for i := range files {
		if !files[i].overlaps(start, end) {
			continue
		}
		var err error
		if Host.Zst.IsZst(files[i].Path.Path) {
			_, err = m.scanZstSlice(ctx, &files[i], start, end, horizon, lim)
		} else {
			_, err = m.scanSlice(ctx, files[i].Path, start, end, lim)
		}
		if err != nil {
			return nil, err
		}
	}
	for _, q := range queries {
		recs, err := q.Between(ctx, qenv, start, end)
		if err != nil {
			return nil, err
		}
		for _, r := range recs {
			m.Add(&File{Dir: m.DirOfRecord(q, r.Session)}, r, start)
		}
	}
	out := make([]proto.UsageBucket, 0, len(m.Buckets))
	for _, b := range m.Buckets {
		out = append(out, b.UsageBucket)
	}
	sortBuckets(out)
	return out, nil
}

// DirOfRecord names a database row session's start directory.
func (m *Meter) DirOfRecord(q Query, session string) string {
	if m.RecordDir == nil {
		return ""
	}
	return m.RecordDir(q, session)
}

// BackfillDirs resolves the distinct directories a request names, once per run.
func BackfillDirs(ctx context.Context, home string, buckets []proto.UsageBucket, resolved map[string]*proto.UsageDir) []proto.UsageDir {
	var out []proto.UsageDir
	seen := map[string]bool{}
	for _, b := range buckets {
		if b.Dir == "" || strings.HasPrefix(b.Dir, ":") || seen[b.Dir] {
			continue
		}
		seen[b.Dir] = true
		r, ok := resolved[b.Dir]
		if !ok {
			if got, found := resolveDir(ctx, home, b.Dir); found {
				r = &got
			}
			resolved[b.Dir] = r
		}
		if r != nil {
			out = append(out, *r)
		}
	}
	return out
}

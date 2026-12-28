package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/gob"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"time"
)

type traceSourceSpec struct {
	Runtime string
	Root    string
	Globs   []string
}

var defaultTraceSources = []traceSourceSpec{
	{
		Runtime: RuntimeCodex,
		Root:    ".codex",
		Globs:   []string{"sessions/*/*/*/*.jsonl", "archived_sessions/*.jsonl"},
	},
	{
		Runtime: RuntimeClaudeCode,
		Root:    ".claude",
		Globs:   []string{"projects/*/*.jsonl", "projects/*/*/subagents/*.jsonl"},
	},
	{
		Runtime: RuntimeAntigravity,
		Root:    ".gemini",
		Globs:   []string{"antigravity-cli/brain/*/.system_generated/logs/transcript.jsonl"},
	},
}

// DefaultParsers maps each supported runtime name to its incremental JSONL record parser.
func DefaultParsers() map[string]ParserFunc {
	return map[string]ParserFunc{
		RuntimeCodex:       ParseCodex,
		RuntimeClaudeCode:  ParseClaude,
		RuntimeAntigravity: ParseAntigravity,
	}
}

// Cursor tracks incremental read progress for one local trace file.
type Cursor struct {
	Inode       string
	Pos         int64
	Fingerprint string
	StateJSON   []byte
	SeenUnix    int64
	Bad         int64
}

// Fact stores one deduplicated step/turn telemetry observation on the local computer.
type Fact struct {
	Runtime  string
	Model    string
	Effort   string
	AtMs     int64
	Counters Counters
}

// NodeStore is the persisted local incremental index for one computer (pure-Go gob, zero CGO).
type NodeStore struct {
	Version int
	Cursors map[string]Cursor
	Facts   map[string]Fact
}

func newNodeStore() *NodeStore {
	return &NodeStore{
		Version: 1,
		Cursors: map[string]Cursor{},
		Facts:   map[string]Fact{},
	}
}

func loadNodeStore(path string) (*NodeStore, error) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			return newNodeStore(), nil
		}
		return nil, err
	}
	defer f.Close()
	var st NodeStore
	if err := gob.NewDecoder(f).Decode(&st); err != nil {
		// Corrupted local cache: start fresh rather than blocking future scans.
		return newNodeStore(), nil
	}
	if st.Cursors == nil {
		st.Cursors = map[string]Cursor{}
	}
	if st.Facts == nil {
		st.Facts = map[string]Fact{}
	}
	return &st, nil
}

func saveNodeStore(dir string, st *NodeStore) error {
	var buf bytes.Buffer
	if err := gob.NewEncoder(&buf).Encode(st); err != nil {
		return err
	}
	return writeAtomicFile(filepath.Join(dir, "state.gob"), buf.Bytes(), 0o600)
}

func writeAtomicFile(dest string, data []byte, mode os.FileMode) error {
	dir := filepath.Dir(dest)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".tmp-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if err := tmp.Chmod(mode); err != nil {
		_ = tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmpPath, dest); err != nil {
		return err
	}
	cleanup = false
	return nil
}

type discoveredFile struct {
	Mtime   int64
	Runtime string
	Path    string
}

// discoverSources finds trace files modified at or after sinceUnix without following any symlinks below each trace root.
func discoverSources(home string, sinceUnix int64) []discoveredFile {
	var out []discoveredFile
	for _, spec := range defaultTraceSources {
		rawBase := filepath.Join(home, spec.Root)
		base, err := filepath.EvalSymlinks(rawBase)
		if err != nil {
			continue
		}
		seen := map[string]bool{}
		for _, pattern := range spec.Globs {
			matches, err := filepath.Glob(filepath.Join(base, pattern))
			if err != nil {
				continue
			}
			for _, match := range matches {
				linfo, err := os.Lstat(match)
				if err != nil || !linfo.Mode().IsRegular() || linfo.ModTime().Unix() < sinceUnix {
					continue
				}
				resolved, err := filepath.EvalSymlinks(match)
				if err != nil || resolved != match {
					continue
				}
				id, ok := fileInodeKey(match, linfo)
				if !ok {
					continue
				}
				if seen[id] {
					continue
				}
				seen[id] = true
				out = append(out, discoveredFile{
					Mtime:   linfo.ModTime().Unix(),
					Runtime: spec.Runtime,
					Path:    match,
				})
			}
		}
	}
	// Scan newest files first so bounded budgets prioritize recent activity.
	sort.Slice(out, func(i, j int) bool {
		if out[i].Mtime != out[j].Mtime {
			return out[i].Mtime > out[j].Mtime
		}
		if out[i].Runtime != out[j].Runtime {
			return out[i].Runtime > out[j].Runtime
		}
		return out[i].Path > out[j].Path
	})
	return out
}

func fileFingerprint(f *os.File, pos int64) (string, error) {
	if pos <= 0 {
		sum := sha256.Sum256(nil)
		return hex.EncodeToString(sum[:]), nil
	}
	headLen := min(int64(256), pos)
	head := make([]byte, headLen)
	if _, err := f.ReadAt(head, 0); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	tailStart := max(pos-512, int64(0))
	tailLen := pos - tailStart
	tail := make([]byte, tailLen)
	if _, err := f.ReadAt(tail, tailStart); err != nil && !errors.Is(err, io.EOF) {
		return "", err
	}
	h := sha256.New()
	_, _ = h.Write(head)
	_, _ = h.Write(tail)
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ErrScanBusy is returned when another scan holds the exclusive state lock.
var ErrScanBusy = errors.New("a scan is already running")

// ScanSummary describes the result of one local incremental scan pass.
type ScanSummary struct {
	Snapshot Snapshot
	Files    int64
	Bytes    int64
	Groups   int
	Steps    int64
	Errors   int64
	Partial  bool
}

// RunLocalScan incrementally scans local trace files under home, persisting cursor and fact state
// in stateDir with flock protection, and returns the derived 30-day Snapshot.
func RunLocalScan(home, stateDir string, parsers map[string]ParserFunc, now time.Time, tzName string, budget int64) (*ScanSummary, error) {
	if budget <= 0 {
		budget = DefaultBudget
	}
	loc, resolvedZone := resolveLocationAt(tzName, now)
	nowLocal := now.In(loc)

	if err := ensureSafeStateDir(stateDir); err != nil {
		return nil, err
	}

	lockFile, err := acquireScanLock(stateDir)
	if err != nil {
		return nil, err
	}
	defer releaseScanLock(lockFile)

	st, err := loadNodeStore(filepath.Join(stateDir, "state.gob"))
	if err != nil {
		return nil, err
	}

	firstDay := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, -(RetentionDays - 1))
	endDay := time.Date(nowLocal.Year(), nowLocal.Month(), nowLocal.Day(), 0, 0, 0, 0, loc).AddDate(0, 0, 1)
	startMs := firstDay.UnixMilli()
	endMs := endDay.UnixMilli()
	startSec := firstDay.Unix()

	// Prune facts and cursors outside the 30-day window.
	for id, fact := range st.Facts {
		if fact.AtMs < startMs || fact.AtMs >= endMs {
			delete(st.Facts, id)
		}
	}
	for key, cur := range st.Cursors {
		if cur.SeenUnix < startSec {
			delete(st.Cursors, key)
		}
	}

	counts := make(map[string]int64, len(KnownRuntimes))
	for _, rt := range KnownRuntimes {
		counts[rt] = 0
	}

	files := discoverSources(home, startSec)
	var consumed int64
	var scanErrors int64
	more := false

	for _, df := range files {
		counts[df.Runtime]++
		if consumed >= budget {
			more = true
			continue
		}
		parser := parsers[df.Runtime]
		if parser == nil {
			continue
		}
		used, pending, err := scanOneFile(st, df.Path, df.Runtime, parser, startMs, endMs, min(int64(DefaultChunk), budget-consumed))
		if err != nil {
			scanErrors++
			continue
		}
		consumed += used
		more = more || pending
	}

	if err := saveNodeStore(stateDir, st); err != nil {
		return nil, err
	}

	var totalBad int64 = scanErrors
	for _, cur := range st.Cursors {
		totalBad += cur.Bad
	}

	snap := aggregateFacts(st.Facts, nowLocal, resolvedZone, counts, totalBad, more)
	var totalFiles, totalSteps int64
	for _, n := range counts {
		totalFiles += n
	}
	for _, r := range snap.Rows {
		totalSteps += r.Steps
	}
	return &ScanSummary{
		Snapshot: snap,
		Files:    totalFiles,
		Bytes:    consumed,
		Groups:   len(snap.Rows),
		Steps:    totalSteps,
		Errors:   totalBad,
		Partial:  snap.Partial,
	}, nil
}

func ensureSafeStateDir(dir string) error {
	if linfo, err := os.Lstat(dir); err == nil {
		if linfo.Mode()&os.ModeSymlink != 0 {
			return errors.New("unsafe state directory: symlink")
		}
		if !linfo.IsDir() {
			return errors.New("unsafe state directory: not a directory")
		}
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	linfo, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if linfo.Mode()&os.ModeSymlink != 0 {
		return errors.New("unsafe state directory: symlink")
	}
	if err := verifyStateDirOwner(linfo); err != nil {
		return err
	}
	return os.Chmod(dir, 0o700)
}

func scanOneFile(st *NodeStore, path, runtime string, parser ParserFunc, startMs, endMs, budget int64) (int64, bool, error) {
	key := UID(runtime, path)
	prevCur, hasPrev := st.Cursors[key]

	f, err := openRegularNoFollow(path)
	if err != nil {
		return 0, false, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return 0, false, err
	}
	if !info.Mode().IsRegular() {
		return 0, false, errors.New("not a regular file")
	}
	inode, ok := fileInodeKey(path, info)
	if !ok {
		return 0, false, errors.New("missing file stat")
	}
	size := info.Size()

	var pos int64
	var bad int64
	parserState := map[string]any{"file": key}

	if hasPrev && prevCur.Inode == inode && prevCur.Pos <= size {
		fp, fpErr := fileFingerprint(f, prevCur.Pos)
		if fpErr == nil && fp == prevCur.Fingerprint {
			pos = prevCur.Pos
			bad = prevCur.Bad
			if size == pos {
				return 0, false, nil
			}
			var decoded map[string]any
			if err := decodeJSONNumberMap(prevCur.StateJSON, &decoded); err == nil && decoded != nil {
				parserState = decoded
			}
		}
	}

	if _, err := f.Seek(pos, io.SeekStart); err != nil {
		return 0, false, err
	}

	// Stage facts per file so an IO failure never commits partial mutations.
	// Invalid emitted counters are counted as bad records rather than aborting the whole file.
	staged := map[string]Fact{}
	emit := func(eventKey string, atMs int64, model, effort string, c Counters) {
		if atMs < startMs || atMs >= endMs {
			return
		}
		if !c.Valid() {
			bad++
			return
		}
		factID := UID(runtime, eventKey)
		staged[factID] = Fact{
			Runtime:  runtime,
			Model:    SafeLabel(model, false),
			Effort:   SafeLabel(effort, true),
			AtMs:     atMs,
			Counters: c,
		}
	}

	initial := pos
	reader := bufio.NewReaderSize(f, 64*1024)

	for pos < size && pos-initial < budget {
		line, complete, tooLong, sawNL, readErr := readBoundedLine(reader, MaxLineBytes)
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return 0, false, readErr
		}
		if len(line) == 0 && !tooLong {
			break
		}
		if tooLong {
			// Discard the remainder of the oversized line only when its terminating newline
			// has not already been consumed by the final ReadSlice. Otherwise the next read
			// starts at the following record and must not be discarded.
			var discarded int64
			if !sawNL {
				d, foundNL, dErr := discardUntilNewline(reader)
				if dErr != nil && !errors.Is(dErr, io.EOF) {
					return 0, false, dErr
				}
				if !foundNL {
					break
				}
				discarded = d
			}
			bad++
			pos += int64(len(line)) + discarded
			continue
		}
		if !complete {
			// Producer is still appending this line; keep cursor before it.
			break
		}
		pos += int64(len(line))
		var obj map[string]any
		if err := decodeJSONNumberMap(line, &obj); err != nil {
			bad++
		} else if obj != nil {
			parser(obj, parserState, emit)
		}
	}

	afterInfo, err := f.Stat()
	if err != nil {
		return 0, false, err
	}
	if afterInfo.Size() < pos {
		return 0, false, errors.New("trace changed while reading")
	}

	fp, err := fileFingerprint(f, pos)
	if err != nil {
		return 0, false, err
	}
	stateJSON, err := json.Marshal(parserState)
	if err != nil {
		return 0, false, err
	}

	// Commit staged facts and updated cursor atomically in memory.
	for id, fact := range staged {
		st.Facts[id] = fact
	}
	st.Cursors[key] = Cursor{
		Inode:       inode,
		Pos:         pos,
		Fingerprint: fp,
		StateJSON:   stateJSON,
		SeenUnix:    info.ModTime().Unix(),
		Bad:         bad,
	}

	consumed := pos - initial
	pending := pos < size && consumed >= budget
	return consumed, pending, nil
}

// readBoundedLine reads one newline-terminated line up to limit bytes. When tooLong is true,
// sawNL reports whether the terminating '\n' was already consumed; callers must only drain the
// reader when sawNL is false, otherwise the next record would be discarded.
func readBoundedLine(r *bufio.Reader, limit int) (line []byte, complete bool, tooLong bool, sawNL bool, err error) {
	for {
		frag, readErr := r.ReadSlice('\n')
		if errors.Is(readErr, bufio.ErrBufferFull) {
			if len(line)+len(frag) > limit {
				line = append(line, frag...)
				return line, false, true, false, nil
			}
			line = append(line, frag...)
			continue
		}
		if len(frag) > 0 {
			if len(line)+len(frag) > limit {
				line = append(line, frag...)
				// The final fragment may already include the terminating newline.
				sawNL = bytes.HasSuffix(frag, []byte{'\n'})
				return line, false, true, sawNL, nil
			}
			line = append(line, frag...)
		}
		if readErr == nil {
			return line, true, false, true, nil
		}
		if errors.Is(readErr, io.EOF) {
			return line, len(line) > 0 && line[len(line)-1] == '\n', false,
				len(line) > 0 && line[len(line)-1] == '\n', io.EOF
		}
		return line, false, false, false, readErr
	}
}

func discardUntilNewline(r *bufio.Reader) (int64, bool, error) {
	var total int64
	for {
		frag, err := r.ReadSlice('\n')
		total += int64(len(frag))
		if err == nil {
			return total, true, nil
		}
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if errors.Is(err, io.EOF) {
			return total, false, io.EOF
		}
		return total, false, err
	}
}

func decodeJSONNumberMap(raw []byte, dst *map[string]any) error {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		*dst = nil
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(trimmed))
	dec.UseNumber()
	var val any
	if err := dec.Decode(&val); err != nil {
		return err
	}
	// Ensure no trailing garbage after the JSON value.
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return errors.New("trailing JSON data")
	}
	m, ok := val.(map[string]any)
	if !ok {
		*dst = nil
		return nil
	}
	*dst = m
	return nil
}

type aggKey struct {
	Date    string
	Runtime string
	Model   string
	Effort  string
}

func aggregateFacts(facts map[string]Fact, now time.Time, zone string, counts map[string]int64, bad int64, partial bool) Snapshot {
	loc := now.Location()
	grouped := map[aggKey]*Counters{}
	latest := map[string]int64{}

	for _, f := range facts {
		day := time.UnixMilli(f.AtMs).In(loc).Format("2006-01-02")
		k := aggKey{
			Date:    day,
			Runtime: f.Runtime,
			Model:   f.Model,
			Effort:  f.Effort,
		}
		acc := grouped[k]
		if acc == nil {
			acc = &Counters{}
			grouped[k] = acc
		}
		acc.Add(f.Counters)
		if f.AtMs > latest[f.Runtime] {
			latest[f.Runtime] = f.AtMs
		}
	}

	rows := make([]AggRow, 0, len(grouped))
	for k, c := range grouped {
		row := AggRow{
			Date:     k.Date,
			Runtime:  k.Runtime,
			Model:    k.Model,
			Effort:   k.Effort,
			Counters: *c,
		}
		applyClaudePlaceholderGuard(&row)
		rows = append(rows, row)
	}

	sortAggRows(rows)

	sources := make([]SourceInfo, 0, len(KnownRuntimes))
	for _, rt := range KnownRuntimes {
		info := SourceInfo{
			Runtime: rt,
			Files:   counts[rt],
		}
		if at := latest[rt]; at > 0 {
			info.LastAt = time.UnixMilli(at).In(loc).Format(time.RFC3339)
		}
		sources = append(sources, info)
	}

	out := Snapshot{
		Version:     1,
		GeneratedAt: now.Format(time.RFC3339),
		Today:       now.Format("2006-01-02"),
		Zone:        zone,
		Days:        RetentionDays,
		Partial:     partial,
		Errors:      bad,
		Sources:     sources,
		Rows:        make([]AggRow, 0, len(rows)),
	}

	size := 2048
	for _, row := range rows {
		b, err := json.Marshal(row)
		if err != nil {
			continue
		}
		size += len(b) + 1
		if size > MaxReplyBytes {
			out.Partial = true
			break
		}
		out.Rows = append(out.Rows, row)
	}
	return out
}

// applyClaudePlaceholderGuard suppresses placeholder-zero reasoning_n when compatible gateways
// emit zero thinking tokens alongside visible thinking blocks.
func applyClaudePlaceholderGuard(row *AggRow) {
	if row.Runtime == RuntimeClaudeCode && row.Visible > 0 && row.Active == 0 && row.ReasonN < row.VisibleN {
		row.ReasonN = 0
	}
}

func sortAggRows(rows []AggRow) {
	slices.SortFunc(rows, func(a, b AggRow) int {
		if a.Date != b.Date {
			if a.Date > b.Date {
				return -1
			}
			return 1
		}
		if a.Runtime != b.Runtime {
			if a.Runtime < b.Runtime {
				return -1
			}
			return 1
		}
		if a.Model != b.Model {
			if a.Model < b.Model {
				return -1
			}
			return 1
		}
		if a.Effort < b.Effort {
			return -1
		}
		if a.Effort > b.Effort {
			return 1
		}
		return 0
	})
}

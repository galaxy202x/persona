package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestCursorGlobalOverCapPreservesSessionsAndCaches(t *testing.T) {
	home := t.TempDir()
	globalPath := filepath.Join(cursorUserDir(home), "globalStorage", "state.vscdb")
	db := mkdb(t, globalPath, `CREATE TABLE cursorDiskKV (key TEXT UNIQUE ON CONFLICT REPLACE, value BLOB)`)
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	base := t0.UnixMilli()
	total := maxConnectorSessions + 3
	for i := range total {
		v := jsonOf(t, map[string]any{
			"composerId":    fmt.Sprintf("cap-%04d", i),
			"name":          fmt.Sprintf("chat %d", i),
			"lastUpdatedAt": base + int64(i)*1000,
			"conversation":  []map[string]any{{"type": 1, "text": fmt.Sprintf("prompt %d", i)}},
		})
		if _, err := tx.Exec(`INSERT INTO cursorDiskKV VALUES (?, ?)`, fmt.Sprintf("composerData:cap-%04d", i), []byte(v)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	db.Close()

	cacheKey := "cursor:" + globalPath
	t.Cleanup(func() {
		connCache.mu.Lock()
		delete(connCache.m, cacheKey)
		connCache.mu.Unlock()
	})

	recs, incomplete := cursorSessionsChecked(home)
	if len(recs) != maxConnectorSessions {
		t.Fatalf("cursorSessionsChecked over cap returned %d sessions, want %d", len(recs), maxConnectorSessions)
	}
	if !incomplete {
		t.Fatal("cursorSessionsChecked over cap must keep incomplete=true")
	}
	got := bySession(recs)
	if got[fmt.Sprintf("cap-%04d", total-1)] == nil {
		t.Fatal("newest composer missing from capped result")
	}
	if got["cap-0000"] != nil {
		t.Fatal("oldest composer beyond cap should be dropped")
	}

	// Second call must hit stampCache and still report incomplete=true with all capped sessions.
	connCache.mu.Lock()
	cached, ok := connCache.m[cacheKey]
	connCache.mu.Unlock()
	if !ok || !cached.incomplete || len(cached.recs) != maxConnectorSessions {
		t.Fatalf("stampCache did not cache capped cursor result: ok=%v incomplete=%v len=%d", ok, cached.incomplete, len(cached.recs))
	}
	recs2, incomplete2 := cursorSessionsChecked(home)
	if len(recs2) != maxConnectorSessions || !incomplete2 {
		t.Fatalf("second cursorSessionsChecked = (%d, %v), want (%d, true)", len(recs2), incomplete2, maxConnectorSessions)
	}

	// Verify stampCache distinguishes cached incomplete reads from uncached parse failures.
	sc := &stampCache{m: map[string]stampEntry{}}
	var parseCalls int
	r1, inc1 := sc.getChecked("k", "s1", 0, func() ([]*SessionRecord, bool, bool) {
		parseCalls++
		return nil, true, false
	})
	if len(r1) != 0 || !inc1 || parseCalls != 1 {
		t.Fatalf("failed parse = (%d, %v, calls=%d)", len(r1), inc1, parseCalls)
	}
	r2, inc2 := sc.getChecked("k", "s1", 0, func() ([]*SessionRecord, bool, bool) {
		parseCalls++
		return []*SessionRecord{{SessionID: "ok"}}, true, true
	})
	if len(r2) != 1 || !inc2 || parseCalls != 2 {
		t.Fatalf("recovery parse = (%d, %v, calls=%d)", len(r2), inc2, parseCalls)
	}
	r3, inc3 := sc.getChecked("k", "s1", 0, func() ([]*SessionRecord, bool, bool) {
		parseCalls++
		return nil, false, true
	})
	if len(r3) != 1 || !inc3 || parseCalls != 2 {
		t.Fatalf("cached incomplete hit = (%d, %v, calls=%d), want (1, true, 2)", len(r3), inc3, parseCalls)
	}
}

func TestParseCacheDoesNotPoisonTransientFailure(t *testing.T) {
	fe := fileEntry{path: filepath.Join(t.TempDir(), "transient.jsonl"), mod: t0, size: 128}
	t.Cleanup(func() {
		parseCache.Lock()
		delete(parseCache.m, fe.path)
		parseCache.Unlock()
	})

	var calls int
	rec1 := cachedParseWith(fe, func(string, time.Time) *SessionRecord {
		calls++
		return nil // simulate transient open/read error
	})
	if rec1 != nil || calls != 1 {
		t.Fatalf("first call = (%+v, calls=%d), want (nil, 1)", rec1, calls)
	}

	// File becomes readable with identical size and mtime: must retry and cache the valid record.
	rec2 := cachedParseWith(fe, func(string, time.Time) *SessionRecord {
		calls++
		return &SessionRecord{SessionID: "recovered", Turns: []SessionTurn{{Line: 1, Role: "user", Text: "hi"}}}
	})
	if rec2 == nil || rec2.SessionID != "recovered" || calls != 2 {
		t.Fatalf("recovery call = (%+v, calls=%d), want recovered on call 2", rec2, calls)
	}

	// Subsequent call hits the cache.
	rec3 := cachedParseWith(fe, func(string, time.Time) *SessionRecord {
		calls++
		return nil
	})
	if rec3 == nil || rec3.SessionID != "recovered" || calls != 2 {
		t.Fatalf("cached hit = (%+v, calls=%d), want recovered with calls=2", rec3, calls)
	}
}

func TestSessionScannerSkipsOverlongJSONLLineAndKeepsLineNumbers(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "overlong.jsonl")
	line1 := `{"type":"user","sessionId":"sess-overlong","cwd":"/work/app","timestamp":"2026-11-09T08:00:00Z","message":{"role":"user","content":"first question before giant blob"}}`
	line2 := `{"type":"user","sessionId":"sess-overlong","message":{"role":"user","content":[{"type":"tool_result","content":"` + strings.Repeat("x", maxSessionFileBytes+256) + `"}]}}`
	line3 := `{"type":"assistant","sessionId":"sess-overlong","timestamp":"2026-11-09T08:01:00Z","message":{"role":"assistant","content":"final answer after giant blob"}}`
	if err := os.WriteFile(path, []byte(line1+"\n"+line2+"\n"+line3+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	rec := parseSessionFile(path, t0)
	if rec == nil {
		t.Fatal("parseSessionFile dropped entire session due to one overlong line")
	}
	if len(rec.Turns) != 2 {
		t.Fatalf("turns = %d, want 2: %+v", len(rec.Turns), rec.Turns)
	}
	if rec.Turns[0].Line != 1 || !strings.Contains(rec.Turns[0].Text, "first question") {
		t.Fatalf("turn 0 = %+v", rec.Turns[0])
	}
	if rec.Turns[1].Line != 3 || !strings.Contains(rec.Turns[1].Text, "final answer") {
		t.Fatalf("turn 1 = %+v, want line 3 after skipped line 2", rec.Turns[1])
	}
}

func TestScanRepoFilesSkipsBrokenSymlinksAndUnreadableFiles(t *testing.T) {
	repoDir := t.TempDir()
	outsideDir := t.TempDir()
	outsideFile := filepath.Join(outsideDir, "outside.go")
	if err := os.WriteFile(outsideFile, []byte("package main\n// target_marker outside_secret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(outsideDir, "does-not-exist.go"), filepath.Join(repoDir, "a_broken.go")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outsideFile, filepath.Join(repoDir, "b_escape.go")); err != nil {
		t.Fatal(err)
	}
	unreadable := filepath.Join(repoDir, "c_unreadable.go")
	if err := os.WriteFile(unreadable, []byte("package main\n// target_marker\n"), 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(unreadable, 0o600) })

	target := filepath.Join(repoDir, "z_target.go")
	if err := os.WriteFile(target, []byte("package main\n// target_marker inside_repo\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	hits, scanned := scanRepoFilesContext(context.Background(), []string{repoDir}, "target_marker", "")
	if scanned == 0 {
		t.Fatal("scanRepoFilesContext aborted on broken symlink or unreadable file")
	}
	var titles []string
	for _, h := range hits {
		titles = append(titles, h.Title)
	}
	if !slices.Contains(titles, "z_target.go") {
		t.Fatalf("z_target.go missing from hits: %v", titles)
	}
	if slices.Contains(titles, "b_escape.go") {
		t.Fatalf("symlink outside repo must not be scanned: %v", titles)
	}
}

func TestPipelineRoundTripPreservesQuotedPhrasesEscapesAndPipeOperator(t *testing.T) {
	cases := []struct {
		name      string
		in        CompileInput
		wantQuery string
		wantMode  string
	}{
		{
			name:      "quoted phrase with negation",
			in:        CompileInput{Query: `"database timeout" -flaky`, Scope: "conversation"},
			wantQuery: `"database timeout" -flaky`,
		},
		{
			name:      "quoted key=value does not inject step args",
			in:        CompileInput{Query: `find "mode=lexical" in logs`, Scope: "conversation"},
			wantQuery: `find "mode=lexical" in logs`,
			wantMode:  "",
		},
		{
			name:      "pipe operator inside quoted query",
			in:        CompileInput{Code: `scan_sessions(query="a |> b", scope="conversation") |> limit(n=5)`},
			wantQuery: `a |> b`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			prog1, err := CompileProgram(tc.in)
			if err != nil {
				t.Fatalf("initial compile: %v", err)
			}
			prog2, err := CompileProgram(CompileInput{Code: prog1.CodeListing, Scope: prog1.Scope})
			if err != nil {
				t.Fatalf("round-trip compile of %q failed: %v", prog1.CodeListing, err)
			}
			if got := prog2.Steps[0].Args["query"]; got != tc.wantQuery {
				t.Fatalf("round-trip query = %q, want %q (listing: %s)", got, tc.wantQuery, prog1.CodeListing)
			}
			if got := prog2.Steps[0].Args["mode"]; got != tc.wantMode {
				t.Fatalf("round-trip mode = %q, want %q (listing: %s)", got, tc.wantMode, prog1.CodeListing)
			}
		})
	}

	// Raw hand-written regex with \d+ and its %q-formatted round-trip must both preserve \d+.
	reProg, err := CompileProgram(CompileInput{Code: `scan_sessions(query="err") |> match_regex(pattern="\d+")`})
	if err != nil {
		t.Fatalf("compile regex step: %v", err)
	}
	if got := reProg.Steps[1].Args["pattern"]; got != `\d+` {
		t.Fatalf("raw regex pattern = %q, want %q", got, `\d+`)
	}
	reProg2, err := CompileProgram(CompileInput{Code: reProg.CodeListing})
	if err != nil {
		t.Fatalf("round-trip regex compile: %v", err)
	}
	if got := reProg2.Steps[1].Args["pattern"]; got != `\d+` {
		t.Fatalf("round-trip regex pattern = %q, want %q", got, `\d+`)
	}

	// Malformed syntax must fail explicitly.
	for _, bad := range []string{
		`scan_sessions(query="unterminated)`,
		`scan_sessions(query="ok"trailing)`,
		`scan_sessions(query="ok", orphan)`,
	} {
		if _, err := CompileProgram(CompileInput{Code: bad}); err == nil {
			t.Fatalf("expected parse error for %q", bad)
		}
	}
}

type degenerateBandEmbedder struct{}

func (degenerateBandEmbedder) ID() string { return "degenerate-band" }
func (degenerateBandEmbedder) Embed(_ context.Context, texts []string) ([][]float32, error) {
	out := make([][]float32, len(texts))
	for i := range texts {
		out[i] = []float32{1, 0}
	}
	return out, nil
}
func (degenerateBandEmbedder) band() (float64, float64) { return 0.5, 0.5 }

func TestEmbedderAndVectorMathHardening(t *testing.T) {
	// 1. Subnormal float32 normalization must not overflow to +Inf / NaN.
	sub := []float32{0, 1e-44}
	normalize(sub)
	if !finiteVector(sub) || sub[0] != 0 || math.Abs(float64(sub[1])-1) > 1e-6 {
		t.Fatalf("subnormal normalize = %v, want [0 1]", sub)
	}

	// 2. Tiny and non-finite quantization must not emit NaN/Inf.
	qTiny, invTiny := quantize([]float32{0, 1e-40})
	if len(qTiny) != 2 || math.IsNaN(float64(invTiny)) || math.IsInf(float64(invTiny), 0) {
		t.Fatalf("quantize tiny = (%v, %v)", qTiny, invTiny)
	}
	qNaN, invNaN := quantize([]float32{float32(math.NaN()), 1})
	if invNaN != 0 || dotQ([]float32{1, 1}, qNaN, invNaN) != 0 {
		t.Fatalf("quantize NaN = (%v, %v)", qNaN, invNaN)
	}
	if d := dotQ([]float32{1, 1}, []int8{127, 127}, float32(math.Inf(1))); d != 0 {
		t.Fatalf("dotQ with +Inf inv = %v, want 0", d)
	}

	// 3. hintMap clamps NaN / Inf safely.
	hm := hintMap([]semHint{
		{SessionID: "nan", Sim: math.NaN()},
		{SessionID: "pos", Sim: math.Inf(1)},
		{SessionID: "neg", Sim: math.Inf(-1)},
	})
	if hm["nan"].Sim != 0 || hm["pos"].Sim != 1 || hm["neg"].Sim != 0 {
		t.Fatalf("hintMap non-finite clamping failed: %+v", hm)
	}

	// 4. Degenerate embedder band (hi <= lo) must not divide by zero.
	didx := openVectorIndex("", degenerateBandEmbedder{})
	if _, err := didx.refresh(context.Background(), []sessionSet{{Sessions: []*SessionRecord{convSession("s1", "hello", "world", t0)}}}); err != nil {
		t.Fatal(err)
	}
	dhints, _ := didx.search([]float32{1, 0}, vecFilter{}, func(string) string { return "" }, nil)
	if len(dhints) != 0 {
		t.Fatalf("degenerate band produced hints: %+v", dhints)
	}

	// 5. httpEmbedder rejects duplicate/invalid indices, empty/mismatched vectors, oversized bodies, and non-2xx.
	var mode atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch mode.Load().(string) {
		case "dup1":
			_, _ = w.Write([]byte(`{"data":[{"index":1,"embedding":[1,0]},{"index":1,"embedding":[0,1]}]}`))
		case "dup0":
			_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]},{"index":0,"embedding":[0,1]}]}`))
		case "oob":
			_, _ = w.Write([]byte(`{"data":[{"index":1,"embedding":[1,0]},{"index":99,"embedding":[0,1]}]}`))
		case "empty":
			_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[]}]}`))
		case "mismatch":
			_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[1,0]},{"index":1,"embedding":[1,0,0]}]}`))
		case "omitted":
			_, _ = w.Write([]byte(`{"data":[{"embedding":[1,0]},{"embedding":[0,1]}]}`))
		case "reordered":
			_, _ = w.Write([]byte(`{"data":[{"index":1,"embedding":[0,1]},{"index":0,"embedding":[1,0]}]}`))
		case "oversized":
			_, _ = w.Write([]byte(`{"data":[{"index":0,"embedding":[` + strings.Repeat("1,", 200) + `1]}]}`))
		case "status500":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(strings.Repeat("E", 4096)))
		}
	}))
	defer srv.Close()

	emb := &httpEmbedder{url: srv.URL, model: "m", client: srv.Client()}
	for _, tc := range []struct {
		mode  string
		texts []string
	}{
		{"dup1", []string{"a", "b"}},
		{"dup0", []string{"a", "b"}},
		{"oob", []string{"a", "b"}},
		{"empty", []string{"a"}},
		{"mismatch", []string{"a", "b"}},
	} {
		mode.Store(tc.mode)
		if vecs, err := emb.Embed(context.Background(), tc.texts); err == nil {
			t.Fatalf("mode %s succeeded unexpectedly: %+v", tc.mode, vecs)
		}
	}

	mode.Store("omitted")
	vecs, err := emb.Embed(context.Background(), []string{"a", "b"})
	if err != nil || len(vecs) != 2 || vecs[0][0] != 1 || vecs[1][1] != 1 {
		t.Fatalf("omitted index failed: %+v %v", vecs, err)
	}

	mode.Store("reordered")
	vecs, err = emb.Embed(context.Background(), []string{"a", "b"})
	if err != nil || len(vecs) != 2 || vecs[0][0] != 1 || vecs[1][1] != 1 {
		t.Fatalf("reordered index failed: %+v %v", vecs, err)
	}

	origMax := maxEmbedBody
	maxEmbedBody = 128
	t.Cleanup(func() { maxEmbedBody = origMax })
	mode.Store("oversized")
	if _, err := emb.Embed(context.Background(), []string{"a"}); err == nil || !strings.Contains(err.Error(), "too large") {
		t.Fatalf("oversized embed response err = %v, want too large", err)
	}

	mode.Store("status500")
	if _, err := emb.Embed(context.Background(), []string{"a"}); err == nil || !strings.Contains(err.Error(), "HTTP 500") {
		t.Fatalf("status500 err = %v, want HTTP 500", err)
	}
}

func TestFleetCacheAtomicWriteAndNilHardening(t *testing.T) {
	dir := t.TempDir()
	f := newFleet(nil, nil, dir, []string{"m-1"})

	// Concurrent writers and readers must never corrupt the cache or leak temp files.
	var wg sync.WaitGroup
	errs := make(chan error, 24)
	for g := range 12 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			c := &machineCache{
				MachineID: "m-1",
				Name:      "peer-a",
				SyncedAt:  t0,
				Sessions:  []*SessionRecord{convSession(fmt.Sprintf("s-%d", id), "hello", "world", t0)},
			}
			if err := f.saveCache(c); err != nil {
				errs <- err
			}
			_ = f.loadCache("m-1")
		}(g)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
	if loaded := f.loadCache("m-1"); loaded == nil || len(loaded.Sessions) != 1 {
		t.Fatalf("loaded cache after concurrent saves: %+v", loaded)
	}
	if tmps, _ := filepath.Glob(filepath.Join(dir, "machines", "*.tmp")); len(tmps) != 0 {
		t.Fatalf("leftover temp files: %v", tmps)
	}

	// Null elements in persisted machine cache, state JSON, gob vector file, and remote RPC hits must not panic.
	if err := os.WriteFile(f.cachePath("m-1"), []byte(`{"machine_id":"m-1","sessions":[null,{"session_id":"s-ok","turns":[{"line":1,"role":"user","text":"ok"}]}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if c := f.loadCache("m-1"); c == nil || len(c.Sessions) != 1 || c.Sessions[0].SessionID != "s-ok" {
		t.Fatalf("loadCache did not drop nil session: %+v", c)
	}

	tagHits([]*SearchHit{nil, {ID: "session:a", SourceKind: "session", SessionID: "a"}}, target{ID: "m-1", Name: "N1"}, false)
	merged := mergeParts(SearchProgram{}, []part{{
		t:   target{ID: "m-1", Name: "N1", Key: "n1"},
		run: MachineRun{ID: "m-1", Name: "N1", Key: "n1", Status: machineOnline},
		res: &ExecutionResult{Hits: []*SearchHit{nil, {ID: "m:m-1/session:a", SourceKind: "session", SessionID: "a"}}},
	}}, t0)
	if len(merged.Hits) != 1 || merged.Machines[0].Hits != 1 {
		t.Fatalf("mergeParts nil hit handling: hits=%d run=%+v", len(merged.Hits), merged.Machines[0])
	}

	stDir := t.TempDir()
	st := newStore(stDir)
	if err := os.WriteFile(st.path(), []byte(`{"recipes":[null],"last_run":{"hits":[null]}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := st.read(func(s *State) {
		if len(s.Recipes) != 0 || len(s.LastRun.Hits) != 0 {
			t.Fatalf("store.load kept nil elements: recipes=%v hits=%v", s.Recipes, s.LastRun.Hits)
		}
		_ = s.allRecipes()
	}); err != nil {
		t.Fatal(err)
	}

	vecDir := t.TempDir()
	e := hashEmbedder{dim: hashDim}
	vp := vectorPath(vecDir, e)
	if err := os.MkdirAll(filepath.Dir(vp), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(vp, []byte("truncated-gob-snapshot"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := openVectorIndex(vecDir, e).stats().Sessions; got != 0 {
		t.Fatalf("openVectorIndex on corrupt gob sessions = %d, want 0", got)
	}
}

type ctxAwareLister struct {
	calls    atomic.Int32
	machines []hubMachine
}

func (l *ctxAwareLister) Machines(ctx context.Context) ([]hubMachine, error) {
	l.calls.Add(1)
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return l.machines, nil
}

func TestFleetTargetsCanceledContextDoesNotPoisonTTL(t *testing.T) {
	lister := &ctxAwareLister{machines: []hubMachine{{ID: "m-1", Name: "peer-a", Online: true}}}
	f := newFleet(nil, lister, "", []string{"m-1"})
	f.now = func() time.Time { return t0 }

	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	t1 := f.targets(canceled)
	if len(t1) != 2 || t1[1].Online {
		t.Fatalf("canceled targets = %+v", t1)
	}

	// Next healthy caller within machinesTTL must still query the hub and see m-1 online.
	t2 := f.targets(context.Background())
	if len(t2) != 2 || !t2[1].Online || t2[1].Name != "peer-a" {
		t.Fatalf("canceled caller poisoned machinesTTL cache: %+v (calls=%d)", t2, lister.calls.Load())
	}
	if lister.calls.Load() < 2 {
		t.Fatalf("expected lister retry after canceled call, got %d call(s)", lister.calls.Load())
	}
}

func TestDeselectedMachineCannotCommitInFlightSearch(t *testing.T) {
	t.Run("via init reconfig", func(t *testing.T) {
		a, tf, h := newAPIApp(t)
		targetKey := tf.f.targets(context.Background())[1].Key
		old := beforeRecordRun
		defer func() { beforeRecordRun = old }()
		beforeRecordRun = func() {
			in := &ext.Init{}
			in.InitializeParams.Config = json.RawMessage(`{"machines":[]}`)
			if _, err := a.init(context.Background(), in, nil); err != nil {
				t.Errorf("re-init: %v", err)
			}
			t.Cleanup(func() {
				a.mu.Lock()
				if a.stop != nil {
					close(a.stop)
					a.stop = nil
				}
				a.mu.Unlock()
			})
		}
		code, _ := get(t, h, "GET", "/search/"+targetKey+"/all/conversation?q=quota")
		if code == http.StatusOK {
			t.Fatalf("in-flight search returned 200 after machine %s was deselected via init", tf.f.selected)
		}
		if err := a.db().read(func(st *State) {
			if st.LastRun != nil {
				t.Fatalf("deselected machine hits were committed to LastRun: %+v", st.LastRun.Machines)
			}
		}); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("via fleet setSelected in UI action", func(t *testing.T) {
		a, tf, _ := newAPIApp(t)
		targetKey := tf.f.targets(context.Background())[1].Key
		old := beforeRecordRun
		defer func() { beforeRecordRun = old }()
		beforeRecordRun = func() {
			tf.f.setSelected([]string{"m-3c4d"})
		}
		_, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
			State:  ext.EncodeState(page{}),
			Action: "search",
			Values: map[string]string{"q": "quota machine:" + targetKey},
		}})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("UI search err = %v, want context.Canceled after machine deselection", err)
		}
		if err := a.db().read(func(st *State) {
			if st.LastRun != nil {
				t.Fatalf("deselected machine hits committed by UI action: %+v", st.LastRun.Machines)
			}
		}); err != nil {
			t.Fatal(err)
		}
	})
}

func TestRestoreRefreshRunsOutsideStoreLockAndInvalidatesRenderCache(t *testing.T) {
	st, _, _ := seedColdFixtures(t)
	a := newApp(t.TempDir())
	a.now = func() time.Time { return t0 }
	if err := a.db().update(func(s *State, now time.Time) error {
		s.SessionDirs, s.RepoDirs, s.ColdTextDirs = st.SessionDirs, st.RepoDirs, st.ColdTextDirs
		prog, _ := CompileProgram(CompileInput{Query: "zephyrquill", Scope: "conversation"})
		s.recordRun(ExecuteProgram(s, prog, now), now)
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	// Populate implicit background render cache with a different query so we can verify invalidation.
	if _, err := renderSettled(t, a, context.Background(), page{Query: "other"}); err != nil {
		t.Fatal(err)
	}
	a.scanMu.Lock()
	if a.background == nil {
		a.scanMu.Unlock()
		t.Fatal("expected populated background cache")
	}
	a.scanMu.Unlock()

	fakeDisklessly(t, "ok")

	inRefresh, releaseRefresh := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseRefresh) }) }
	var hookCalls atomic.Int32
	oldHook := sessionParseHook
	sessionParseHook = func(ctx context.Context) error {
		if hookCalls.Add(1) == 1 {
			close(inRefresh)
			<-releaseRefresh
		}
		return nil
	}
	t.Cleanup(func() {
		release()
		a.restores.Wait()
		sessionParseHook = oldHook
	})

	if _, err := a.action(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
		State:  ext.EncodeState(page{Query: "zephyrquill"}),
		Action: "restore-session",
		Values: map[string]string{"entry": "entry-cold-01"},
	}}); err != nil {
		t.Fatal(err)
	}

	select {
	case <-inRefresh:
	case <-time.After(5 * time.Second):
		t.Fatal("post-restore refresh did not start")
	}

	// While post-restore ExecuteProgram is running, neither db.mu nor cross-process flock may be held.
	readDone := make(chan error, 1)
	go func() {
		readDone <- a.db().read(func(*State) {})
	}()
	select {
	case err := <-readDone:
		if err != nil {
			t.Fatalf("db.read failed while restore refresh running: %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("db.mu was held during post-restore ExecuteProgram")
	}

	lf, err := os.OpenFile(filepath.Join(a.db().dir, ".search_as_code.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer lf.Close()
	if err := syscall.Flock(int(lf.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatalf("cross-process store flock was held during post-restore ExecuteProgram: %v", err)
	}
	_ = syscall.Flock(int(lf.Fd()), syscall.LOCK_UN)

	// Background render cache must have been invalidated upon restore completion.
	a.scanMu.Lock()
	bg := a.background
	a.scanMu.Unlock()
	if bg != nil {
		t.Fatal("background render cache was not invalidated after successful restore")
	}

	release()
	a.restores.Wait()
}

func TestMCPServeCancelsInFlightRestoreOnContextCancel(t *testing.T) {
	st, _, _ := seedColdFixtures(t)
	dataDir := t.TempDir()
	s := newStore(dataDir)
	if err := s.update(func(cur *State, _ time.Time) error {
		cur.ColdTextDirs = st.ColdTextDirs
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	startedFile := filepath.Join(t.TempDir(), "started")
	bin := filepath.Join(t.TempDir(), "fake-slow-disklessly")
	script := fmt.Sprintf("#!/bin/sh\necho started > %q\nsleep 30\n", startedFile)
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("DISKLESSLY_BIN", bin)

	reqLine := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"sac_session_restore","arguments":{"entry_id":"entry-cold-01"}}}` + "\n"
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	var out bytes.Buffer
	done := make(chan error, 1)
	go func() {
		done <- (&mcpServer{store: s}).serve(ctx, strings.NewReader(reqLine), &out)
	}()

	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(startedFile); err == nil {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("slow disklessly subprocess did not start")
		}
		time.Sleep(10 * time.Millisecond)
	}

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("mcp serve err = %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("mcpServer.serve did not cancel in-flight sac_session_restore promptly on ctx cancel")
	}
}

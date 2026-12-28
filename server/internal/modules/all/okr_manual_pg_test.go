//go:build !persona_without_task_workspace && !persona_core_only

package all

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func TestMain(m *testing.M) {
	if len(os.Args) > 1 { // a manager in a test starts a built-in as personad does: this binary with its subcommand
		if run, ok := builtinext.LookupProgram(os.Args[1]); ok {
			if err := run(context.Background(), "test"); err != nil {
				panic(err)
			}
			return
		}
	}
	os.Exit(dbtest.Main(m))
}

var pgOkrTemplate = sync.OnceValues(func() (string, error) {
	ctx := context.Background()
	u, err := dbtest.Template(ctx, os.Getenv(dbtest.Env))
	if err != nil {
		return "", err
	}
	d, err := db.Open(ctx, u, db.ManagerSet)
	if err != nil {
		return "", err
	}
	d.Close()
	return db.DatabaseName(u), nil
})

func pgOkrDB(t *testing.T) *db.DB {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip("PERSONA_TEST_DATABASE_URL not set")
	}
	template, err := pgOkrTemplate()
	if err != nil {
		t.Fatal(err)
	}
	u, err := dbtest.Copy(t.Context(), base, template)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := dbtest.Return(dbtest.ForTest(context.Background(), t.Name()), base, u); err != nil {
			t.Logf("dbtest: database not reused: %v", err)
		}
	})
	d, err := db.Open(t.Context(), u, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Close)
	return d
}

// pgOkrSpaceRecords binds the kernel record engine to the task-workspace
// module space, exactly as the manager host does for a loaded module.
type pgOkrSpaceRecords struct {
	space   modapi.RecordSpace
	backend modapi.RecordBackend
}

func (r pgOkrSpaceRecords) Get(ctx context.Context, q modapi.RecordGetQuery) (modapi.RecordGetResult, error) {
	return r.backend.GetRecords(ctx, r.space, q)
}
func (r pgOkrSpaceRecords) Scan(ctx context.Context, q modapi.RecordScanQuery) (modapi.RecordScanResult, error) {
	return r.backend.ScanRecords(ctx, r.space, q)
}
func (r pgOkrSpaceRecords) Commit(ctx context.Context, b modapi.RecordCommitRequest) (modapi.RecordCommitResult, error) {
	return r.backend.CommitRecords(ctx, r.space, b)
}

type pgOkrConfig struct {
	modapi.WorkspaceConfigPort
	mu   sync.Mutex
	dirs []modapi.WorkspaceDirection
}

func (c *pgOkrConfig) CheckTarget(http.ResponseWriter, *http.Request) bool { return true }
func (c *pgOkrConfig) WriteError(w http.ResponseWriter, _ error) {
	http.Error(w, http.StatusText(http.StatusInternalServerError), http.StatusInternalServerError)
}
func (c *pgOkrConfig) Direction(_ context.Context, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	for _, d := range c.dirs {
		if d.ID == id {
			return d, nil
		}
	}
	return modapi.WorkspaceDirection{}, errors.New("direction not visible")
}
func (c *pgOkrConfig) Directions(context.Context) ([]modapi.WorkspaceDirection, error) {
	return c.dirs, nil
}

type pgOkrTodos struct {
	modapi.TodoPort
	config modapi.WorkspaceConfigPort
}

func (t *pgOkrTodos) WorkspaceConfig() modapi.WorkspaceConfigPort { return t.config }
func (t *pgOkrTodos) WorkspaceOrchestration() modapi.WorkspaceOrchestrationPort {
	return struct {
		modapi.WorkspaceOrchestrationPort
	}{}
}
func (t *pgOkrTodos) WorkspaceGovernance() modapi.WorkspaceGovernancePort {
	return struct{ modapi.WorkspaceGovernancePort }{}
}

type pgOkrPrompts struct{}

func (pgOkrPrompts) ToolPrompt(name string) (string, modapi.ToolSchema) {
	return name, modapi.ToolSchema(`{"type":"object"}`)
}
func (pgOkrPrompts) Translate(_, key string, _ map[string]any) string { return key }

type pgOkrRun struct {
	key, requestID, runID string
}

// pgOkrSchedules is a concurrency-safe owned-schedule double. It drives the
// real module consumer exactly as the core script slot does before the node
// RPC; the record engine under test is real Postgres.
type pgOkrSchedules struct {
	mu        sync.Mutex
	tasks     map[string]modapi.OwnedSchedule
	enabled   map[string]bool
	consumers map[string]modapi.ScheduleConsumer
	runs      []pgOkrRun

	inspectCalls int

	entered chan struct{}
	release chan struct{}
	payload json.RawMessage

	// armSignal is invoked by the first SetEnabled(true) from reconcile.
	armSignal func()
	// inspectHook lets the test wait for one background-job sweep without sleep.
	inspectHook func()
	trace       []string
}

func (p *pgOkrSchedules) soleKey() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	for key := range p.tasks {
		return key
	}
	return ""
}

func (p *pgOkrSchedules) note(format string, args ...any) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.trace = append(p.trace, fmt.Sprintf(format, args...))
}

func newPgOkrSchedules() *pgOkrSchedules {
	return &pgOkrSchedules{
		tasks:     map[string]modapi.OwnedSchedule{},
		enabled:   map[string]bool{},
		consumers: map[string]modapi.ScheduleConsumer{},
	}
}

const pgOkrSlot = "okr-collection"

func (p *pgOkrSchedules) RegisterSlot(slot string, consumer modapi.ScheduleConsumer) error {
	p.note("RegisterSlot %s", slot)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.consumers[slot] = consumer
	return nil
}

func (p *pgOkrSchedules) EnsureTask(_ context.Context, spec modapi.OwnedTaskSpec) (modapi.OwnedSchedule, error) {
	p.note("EnsureTask %s", spec.Key)
	p.mu.Lock()
	defer p.mu.Unlock()
	if cur, ok := p.tasks[spec.Key]; ok {
		return cur, nil
	}
	cur := modapi.OwnedSchedule{
		OwnerKey: spec.Key, TaskID: modapi.OwnedScheduleID("task-" + spec.Key),
		Generation: 1, Activation: 1, Approved: true,
	}
	p.tasks[spec.Key] = cur
	return cur, nil
}

func (p *pgOkrSchedules) Inspect(_ context.Context, key string) (modapi.OwnedSchedule, error) {
	p.note("Inspect %s", key)
	if p.inspectHook != nil {
		p.inspectHook()
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.inspectCalls++
	cur, ok := p.tasks[key]
	if !ok {
		return modapi.OwnedSchedule{}, modapi.ErrScheduleNotEligible
	}
	cur.Enabled = p.enabled[key]
	return cur, nil
}

func (p *pgOkrSchedules) SetEnabled(_ context.Context, key string, enabled bool) (modapi.OwnedSchedule, error) {
	p.note("SetEnabled %s=%v", key, enabled)
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, ok := p.tasks[key]
	if !ok {
		return modapi.OwnedSchedule{}, modapi.ErrScheduleNotEligible
	}
	p.enabled[key] = enabled
	cur.Enabled = enabled
	p.tasks[key] = cur
	if enabled && p.armSignal != nil {
		p.armSignal()
	}
	return cur, nil
}

func (p *pgOkrSchedules) Retire(_ context.Context, key string, taskID modapi.OwnedScheduleID) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, ok := p.tasks[key]
	if !ok || cur.TaskID != taskID {
		return modapi.ErrScheduleNotEligible
	}
	p.enabled[key] = false
	cur.Enabled = false
	p.tasks[key] = cur
	return nil
}

func (p *pgOkrSchedules) AuthorizeCollector(_ context.Context, key string, spec modapi.CollectorSpec) (modapi.OwnedSchedule, error) {
	p.note("Authorize %s", key)
	p.mu.Lock()
	defer p.mu.Unlock()
	cur, ok := p.tasks[key]
	if !ok {
		cur = modapi.OwnedSchedule{OwnerKey: key, TaskID: modapi.OwnedScheduleID("task-" + key), Generation: 1, Activation: 1, Approved: true}
	}
	cur.Collector = modapi.CollectorGrant{
		Approved: true, AllowManual: spec.AllowManual, Consumer: pgOkrSlot, Generation: cur.Generation,
		Manifest: spec.Manifest,
	}
	p.tasks[key] = cur
	return cur, nil
}

func (p *pgOkrSchedules) RunOwnedManual(ctx context.Context, key, requestID string) (modapi.OwnedManualRun, error) {
	p.mu.Lock()
	cur := p.tasks[key]
	consumer := p.consumers[pgOkrSlot]
	entered, release := p.entered, p.release
	payload := p.payload
	p.mu.Unlock()

	runID := "run_" + fmt.Sprintf("%016x", hashOkrRequest(key, requestID))
	occ := modapi.ScheduleOccurrence{
		OwnerKey: key, TaskID: cur.TaskID,
		RunID: modapi.ScheduleRunID(runID), RequestID: modapi.ManualRequestID(requestID),
	}
	if err := consumer.DispatchSchedule(ctx, occ); err != nil {
		return modapi.OwnedManualRun{RunID: occ.RunID}, err
	}
	p.mu.Lock()
	p.runs = append(p.runs, pgOkrRun{key: key, requestID: requestID, runID: runID})
	p.mu.Unlock()

	if entered != nil {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
			return modapi.OwnedManualRun{RunID: occ.RunID}, ctx.Err()
		}
	}
	if payload != nil {
		artifact, ok := consumer.(modapi.ScheduleArtifactConsumer)
		if !ok {
			return modapi.OwnedManualRun{RunID: occ.RunID}, modapi.ErrScheduleUnavailable
		}
		if err := artifact.DispatchArtifact(ctx, occ, payload); err != nil {
			return modapi.OwnedManualRun{RunID: occ.RunID}, err
		}
	}
	return modapi.OwnedManualRun{RunID: occ.RunID}, nil
}

func hashOkrRequest(key, requestID string) uint64 {
	// FNV is enough for a stable test run identity; the module derives its own.
	var h uint64 = 1469598103934665603
	for _, b := range []byte(key + "\x00" + requestID) {
		h ^= uint64(b)
		h *= 1099511628211
	}
	return h
}

// RunOwnedEvent is required by modapi.SchedulePort. Event-triggered OKR collection was removed; the module no
// longer registers an event consumer, so the test double rejects every event run.
func (p *pgOkrSchedules) RunOwnedEvent(context.Context, string, string, string, time.Time) (modapi.OwnedEventRun, error) {
	return modapi.OwnedEventRun{}, modapi.ErrScheduleNotEligible
}

type pgOkrHost struct {
	modapi.Host
	mux       *http.ServeMux
	records   modapi.RecordsPort
	schedules *pgOkrSchedules
	todos     modapi.TodoPort
	jobs      map[string]func(context.Context) error
}

func (h *pgOkrHost) AddHubRoute(pattern string, handler http.HandlerFunc) error {
	h.mux.HandleFunc(pattern, handler)
	return nil
}
func (h *pgOkrHost) AddBackgroundJob(name string, run func(context.Context) error) error {
	if h.jobs == nil {
		h.jobs = map[string]func(context.Context) error{}
	}
	h.jobs[name] = run
	return nil
}
func (h *pgOkrHost) AddMCPTool(modapi.MCPTool) error            { return nil }
func (h *pgOkrHost) AddSetting(modapi.Setting) error            { return nil }
func (h *pgOkrHost) Logf(string, ...any)                        {}
func (h *pgOkrHost) Prompts() modapi.PromptPort                 { return pgOkrPrompts{} }
func (h *pgOkrHost) OwnerUtterances() modapi.OwnerUtterancePort { return nil }
func (h *pgOkrHost) Tasks() modapi.TaskPort                     { return nil }
func (h *pgOkrHost) Todos() modapi.TodoPort                     { return h.todos }
func (h *pgOkrHost) Records() modapi.RecordsPort                { return h.records }
func (h *pgOkrHost) Schedules() modapi.SchedulePort             { return h.schedules }
func (h *pgOkrHost) Events() modapi.EventPort                   { return nil }

type pgOkrEnv struct {
	t         *testing.T
	server    *httptest.Server
	host      *pgOkrHost
	schedules *pgOkrSchedules
	direction string
	tenure    string
	key       string
	db        *db.DB
}

func newPgOkrEnv(t *testing.T, name string) *pgOkrEnv {
	t.Helper()
	database := pgOkrDB(t)

	direction := "pg-" + name
	tenure := "term"
	dirs := []modapi.WorkspaceDirection{{
		ID: modapi.WorkspaceDirectionID(direction), TenureID: modapi.WorkspaceTenureID(tenure),
	}}
	config := &pgOkrConfig{dirs: dirs}
	schedules := newPgOkrSchedules()
	backend := kernel.NewRecordBackend("pg-okr-test", func() platform.Store { return database })
	records := pgOkrSpaceRecords{
		space: modapi.RecordSpace{
			ModuleID:    "task-workspace",
			Collections: []string{"okr_state", "okr_observations", "okr_evidence", "okr_rollups"},
		},
		backend: backend,
	}
	host := &pgOkrHost{
		mux:       http.NewServeMux(),
		records:   records,
		schedules: schedules,
		todos:     &pgOkrTodos{config: config},
	}
	if err := (taskworkspace.Module{}).Register(host); err != nil {
		t.Fatalf("register module: %v", err)
	}

	env := &pgOkrEnv{
		t: t, server: httptest.NewServer(host.mux), host: host, schedules: schedules,
		direction: direction, tenure: tenure, key: "b/" + direction + "/" + tenure, db: database,
	}
	t.Cleanup(env.server.Close)
	return env
}

func (e *pgOkrEnv) url(path string) string {
	return e.server.URL + modapi.TaskWorkspacePath + "/okr/directions/" + e.direction + path
}

func (e *pgOkrEnv) raw(method, path string, body any) (int, map[string]any) {
	e.t.Helper()
	var reader *bytes.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			e.t.Fatal(err)
		}
		reader = bytes.NewReader(raw)
	} else {
		reader = bytes.NewReader(nil)
	}
	req, err := http.NewRequest(method, e.url(path), reader)
	if err != nil {
		e.t.Fatal(err)
	}
	req.Header.Set(assistantwire.RoleHeader, "full")
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		e.t.Fatalf("request %s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	var decoded map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&decoded)
	return resp.StatusCode, decoded
}

func (e *pgOkrEnv) setupCycleAndArm() {
	e.t.Helper()
	periodStart := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	periodEnd := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	// The cycle save runs the same reconcile sweep inline, so the arm signal
	// must be installed before the authoritative writes.
	armed := make(chan struct{})
	var armOnce sync.Once
	e.schedules.armSignal = func() { armOnce.Do(func() { close(armed) }) }

	status, _ := e.raw(http.MethodPut, "/controls", okrwire.ControlsPatch{
		DirectionID:          okrwire.DirectionID(e.direction),
		TenureID:             okrwire.TenureID(e.tenure),
		TargetAccepted:       okrBool(true),
		CollectionAuthorized: okrBool(true),
	})
	if status != http.StatusOK {
		e.t.Fatalf("controls status %d", status)
	}
	cycle := okrwire.CycleSaveRequest{
		DirectionID: okrwire.DirectionID(e.direction),
		TenureID:    okrwire.TenureID(e.tenure),
		Cycle: okrwire.Cycle{
			ID: okrwire.CycleID("cycle"), Title: "Wave", Objective: "x",
			Phase: okr.CyclePhaseTracking, Status: okrwire.CycleStatusActive,
			PeriodStart: periodStart,
			PeriodEnd:   periodEnd,
		},
		Metrics: []okrwire.MetricSpec{{
			ID: "latency", Title: "P95", Unit: "ms", Direction: okr.LowerIsBetter,
			Baseline: okrFloat(100), Target: okrFloat(80), DefinitionVersion: "v1",
		}},
		Series: []okrwire.MetricSeries{{
			ID: "primary", MetricID: "latency", EnvFingerprint: "linux-amd64", Role: okr.SeriesPrimary, ExpectedCadence: 24 * time.Hour,
		}},
		Measurement: &okrwire.MeasurementDefinition{
			Version:           "pg-v1",
			ExpectedCadence:   24 * time.Hour,
			DeclaredReadScope: []string{"testdata/sample.json"},
			Script: okrwire.MeasurementScript{
				Interpreter:    "/bin/sh",
				Source:         "#!/bin/sh\nprintf '{\"version\":1,\"payload\":{}}'\n",
				Directory:      "/",
				TimeoutSeconds: 60,
			},
			FactSpec: okrwire.FactSpec{
				Version:      "pg-v1",
				RowKey:       "item_id",
				PopulationID: "sample_items",
				Columns:      []okrwire.FactColumn{{ID: "item_id", Type: okrwire.FactColumnTypeID, Required: true}},
				Reductions:   []okrwire.MetricReduction{{ID: "latency", Op: okrwire.MetricReductionCount}},
			},
		},
	}
	if status, body := e.raw(http.MethodPost, "/cycles", cycle); status != http.StatusOK {
		e.t.Fatalf("cycle status %d body=%v", status, body)
	}
	select {
	case <-armed:
	case <-time.After(30 * time.Second):
		e.dumpTrace("cycle save did not arm the owned task")
	}

	// Exercise the registered background job once against real Postgres and
	// stop it deterministically after its first sweep (one Inspect).
	job, ok := e.host.jobs["okr-collection-reconcile"]
	if !ok {
		e.t.Fatal("reconcile job not registered")
	}
	swept := make(chan struct{})
	var sweepOnce sync.Once
	e.schedules.inspectHook = func() { sweepOnce.Do(func() { close(swept) }) }
	jobCtx, cancelJob := context.WithCancel(context.Background())
	jobDone := make(chan error, 1)
	go func() { jobDone <- job(jobCtx) }()
	select {
	case <-swept:
	case <-time.After(30 * time.Second):
		e.dumpTrace("background reconcile job did not complete a sweep")
	}
	cancelJob()
	select {
	case err := <-jobDone:
		if err != nil && !errors.Is(err, context.Canceled) {
			e.t.Fatalf("reconcile job error: %v", err)
		}
	case <-time.After(10 * time.Second):
		e.t.Fatal("reconcile job did not stop after cancel")
	}
	e.schedules.inspectHook = nil

	if status, body := e.raw(http.MethodPost, "/collection/authorize", nil); status != http.StatusOK {
		e.t.Fatalf("authorize status %d body=%v", status, body)
	}
	e.key = e.schedules.soleKey()
}

func (e *pgOkrEnv) dumpTrace(message string) {
	e.schedules.mu.Lock()
	trace := append([]string(nil), e.schedules.trace...)
	e.schedules.mu.Unlock()
	e.t.Fatalf("%s; trace=%v", message, trace)
}

func okrBool(v bool) *bool        { return &v }
func okrFloat(v float64) *float64 { return &v }

func (e *pgOkrEnv) benchmarkPayload() json.RawMessage {
	// Match the reviewed producer contract: direction, tenure, cycle and
	// artifact ids are supplied by the bound ticket, never by the script.
	payload := okrwire.ArtifactIngestRequest{
		SourceRef:  "artifact://benchmark/sample",
		Kind:       okrwire.ArtifactBenchmarkReport,
		MeasuredAt: time.Date(2026, 12, 22, 10, 0, 0, 0, time.UTC),
		Benchmark: &okrwire.BenchmarkReport{
			EnvFingerprint: "linux-amd64", SampleCount: 120,
			P95: map[okrwire.SeriesID]float64{"primary": 90},
		},
	}
	raw, err := json.Marshal(payload)
	if err != nil {
		e.t.Fatal(err)
	}
	return raw
}

func (e *pgOkrEnv) observationCount() int {
	e.t.Helper()
	page, err := e.host.records.Scan(context.Background(), modapi.RecordScanQuery{
		Collection: modapi.RecordCollection("okr_observations"),
		Order:      modapi.RecordScanSortDesc,
		Limit:      modapi.RecordScanLimit,
	})
	if err != nil {
		e.t.Fatalf("scan observations: %v", err)
	}
	return len(page.Records)
}

type pgBoardBinding struct {
	State           string    `json:"state"`
	ManualState     string    `json:"manual_state"`
	ManualRequestID string    `json:"manual_request_id"`
	LastMeasuredAt  time.Time `json:"last_measured_at"`
}

func (e *pgOkrEnv) boardBinding() pgBoardBinding {
	e.t.Helper()
	status, body := e.raw(http.MethodGet, "", nil)
	if status != http.StatusOK {
		e.t.Fatalf("board status %d body=%v", status, body)
	}
	var board struct {
		CollectionBinding *pgBoardBinding `json:"collection_binding"`
	}
	raw, _ := json.Marshal(body)
	if err := json.Unmarshal(raw, &board); err != nil {
		e.t.Fatal(err)
	}
	if board.CollectionBinding == nil {
		e.t.Fatal("board has no collection binding")
	}
	return *board.CollectionBinding
}

func (e *pgOkrEnv) runRequest(requestID string) (int, map[string]any) {
	return e.raw(http.MethodPost, "/collection/run", map[string]string{"request_id": requestID})
}

func (e *pgOkrEnv) coreRuns() int {
	e.schedules.mu.Lock()
	defer e.schedules.mu.Unlock()
	return len(e.schedules.runs)
}

func TestPostgresOkrManualCommitReplayAndBoard(t *testing.T) {
	env := newPgOkrEnv(t, "commit-replay")
	env.setupCycleAndArm()
	env.schedules.payload = env.benchmarkPayload()
	before := env.observationCount()

	status, body := env.runRequest("req-1")
	if status != http.StatusOK {
		t.Fatalf("run status %d body=%v", status, body)
	}
	if body["state"] != "committed" {
		t.Fatalf("state=%v body=%v", body["state"], body)
	}
	if measured, _ := body["last_measured_at"].(string); measured == "" {
		t.Fatalf("committed result missing measurement: %v", body)
	}
	if env.observationCount()-before != 1 {
		t.Fatalf("observations delta = %d", env.observationCount()-before)
	}
	if got := env.boardBinding(); got.ManualState != "committed" || got.ManualRequestID != "req-1" || got.LastMeasuredAt.IsZero() {
		t.Fatalf("board binding = %+v", got)
	}

	// Same id replay never reaches the core again.
	status, body = env.runRequest("req-1")
	if status != http.StatusOK || body["state"] != "committed" {
		t.Fatalf("replay status=%d body=%v", status, body)
	}
	if env.coreRuns() != 1 {
		t.Fatalf("core runs = %d, want 1", env.coreRuns())
	}
	if env.observationCount()-before != 1 {
		t.Fatalf("replay wrote observations: delta=%d", env.observationCount()-before)
	}
}

func TestPostgresOkrConcurrentSameRequestID(t *testing.T) {
	env := newPgOkrEnv(t, "same-id")
	env.setupCycleAndArm()
	env.schedules.payload = env.benchmarkPayload()
	before := env.observationCount()

	const n = 8
	start := make(chan struct{})
	var wg sync.WaitGroup
	statuses := make([]int, n)
	states := make([]string, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			<-start
			status, body := env.runRequest("shared-id")
			statuses[i] = status
			states[i], _ = body["state"].(string)
		}(i)
	}
	close(start)
	wg.Wait()

	for i, status := range statuses {
		if status != http.StatusOK {
			t.Fatalf("goroutine %d status %d", i, status)
		}
		if states[i] != "committed" && states[i] != "execution" && states[i] != "accepted" {
			t.Fatalf("goroutine %d state=%q", i, states[i])
		}
	}
	if env.coreRuns() != 1 {
		t.Fatalf("core runs = %d, want exactly 1", env.coreRuns())
	}
	if env.observationCount()-before != 1 {
		t.Fatalf("observations delta = %d, want 1", env.observationCount()-before)
	}
	got := env.boardBinding()
	if got.ManualState != "committed" || got.ManualRequestID != "shared-id" {
		t.Fatalf("board = %+v", got)
	}
}

func TestPostgresOkrConcurrentDifferentIDsCoalesce(t *testing.T) {
	env := newPgOkrEnv(t, "coalesce")
	env.setupCycleAndArm()
	env.schedules.payload = env.benchmarkPayload()
	before := env.observationCount()

	entered := make(chan struct{})
	release := make(chan struct{})
	env.schedules.entered = entered
	env.schedules.release = release

	done := make(chan struct{})
	var first map[string]any
	go func() {
		defer close(done)
		_, first = env.runRequest("click-a")
	}()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("first run never reached execution")
	}

	const n = 4
	var wg sync.WaitGroup
	joined := make([]map[string]any, n)
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			_, joined[i] = env.runRequest(fmt.Sprintf("click-%c", 'b'+i))
		}(i)
	}
	wg.Wait()
	for i, body := range joined {
		if body["state"] != "execution" || body["request_id"] != "click-a" {
			t.Fatalf("click %d coalesced wrong: %v", i, body)
		}
	}
	if env.coreRuns() != 1 {
		t.Fatalf("coalesced clicks started %d core runs", env.coreRuns())
	}

	close(release)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("first run did not finish")
	}
	if first["state"] != "committed" {
		t.Fatalf("first state=%v", first["state"])
	}
	if env.coreRuns() != 1 || env.observationCount()-before != 1 {
		t.Fatalf("runs=%d obsDelta=%d", env.coreRuns(), env.observationCount()-before)
	}
	if got := env.boardBinding(); got.ManualRequestID != "click-a" || got.ManualState != "committed" {
		t.Fatalf("board = %+v", got)
	}
}

func TestPostgresOkrRevocationDuringExecutionRejectsLateArtifact(t *testing.T) {
	env := newPgOkrEnv(t, "revoke")
	env.setupCycleAndArm()
	env.schedules.payload = env.benchmarkPayload()
	before := env.observationCount()

	entered := make(chan struct{})
	release := make(chan struct{})
	env.schedules.entered = entered
	env.schedules.release = release

	done := make(chan struct{})
	var first map[string]any
	var status int
	go func() {
		defer close(done)
		status, first = env.runRequest("revoke-1")
	}()
	select {
	case <-entered:
	case <-time.After(30 * time.Second):
		t.Fatal("run never reached execution")
	}

	if code, _ := env.raw(http.MethodPut, "/controls", okrwire.ControlsPatch{
		DirectionID:          okrwire.DirectionID(env.direction),
		TenureID:             okrwire.TenureID(env.tenure),
		CollectionAuthorized: okrBool(false),
	}); code != http.StatusOK {
		t.Fatalf("revoke controls status %d", code)
	}
	close(release)
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("held run did not finish")
	}
	if status != http.StatusOK || first["state"] != "failed" || first["reason"] != "not_eligible" {
		t.Fatalf("revoked run status=%d body=%v", status, first)
	}
	if env.observationCount()-before != 0 {
		t.Fatalf("revoked execution wrote observations: delta=%d", env.observationCount()-before)
	}

	// A new request after revocation is rejected before the executor.
	code, body := env.runRequest("after-revoke")
	if code != http.StatusForbidden {
		t.Fatalf("post-revocation run status=%d body=%v", code, body)
	}
	if env.coreRuns() != 1 {
		t.Fatalf("core runs = %d, want 1 (the revoked attempt)", env.coreRuns())
	}
}

func TestPostgresOkrNegativeAdmission(t *testing.T) {
	cases := []string{"collector_revoked", "manual_disabled", "schedule_unapproved", "schedule_disabled", "ended"}
	for _, change := range cases {
		t.Run(change, func(t *testing.T) {
			env := newPgOkrEnv(t, "negative-"+change)
			env.setupCycleAndArm()
			env.schedules.payload = env.benchmarkPayload()
			env.schedules.mu.Lock()
			key := env.key
			cur := env.schedules.tasks[key]
			switch change {
			case "collector_revoked":
				cur.Collector.Approved = false
				env.schedules.tasks[key] = cur
			case "manual_disabled":
				cur.Collector.AllowManual = false
				env.schedules.tasks[key] = cur
			case "schedule_unapproved":
				cur.Approved = false
				env.schedules.tasks[key] = cur
			case "schedule_disabled":
				env.schedules.enabled[key] = false
			case "ended":
				env.host.todos.(*pgOkrTodos).config.(*pgOkrConfig).dirs[0].EndedAt =
					time.Date(2026, 12, 25, 0, 0, 0, 0, time.UTC)
			}
			env.schedules.mu.Unlock()

			code, body := env.runRequest("neg-1")
			if code != http.StatusForbidden {
				t.Fatalf("change %q status=%d body=%v", change, code, body)
			}
			if env.coreRuns() != 0 {
				t.Fatalf("change %q reached executor: %d runs", change, env.coreRuns())
			}
		})
	}
}

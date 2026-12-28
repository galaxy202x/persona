package taskworkspace

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr"
	"github.com/nwverse/persona/server/internal/modules/task-workspace/okr/okrwire"
)

func okrBool(value bool) *bool { return &value }

func okrFloat(value float64) *float64 { return &value }

func okrCycleRequest(direction, tenure, id string, status okrwire.CycleStatus) okrwire.CycleSaveRequest {
	start := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	return okrwire.CycleSaveRequest{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
		Cycle: okrwire.Cycle{
			ID:          okrwire.CycleID(id),
			Title:       "Wave " + id,
			Objective:   "Reduce latency",
			Phase:       okr.CyclePhaseTracking,
			Status:      status,
			PeriodStart: start,
			PeriodEnd:   start.Add(7 * 24 * time.Hour),
		},
		Metrics: []okrwire.MetricSpec{{
			ID:                "latency",
			Title:             "P95 latency",
			Unit:              "ms",
			Direction:         okr.LowerIsBetter,
			Baseline:          okrFloat(100),
			Target:            okrFloat(80),
			DefinitionVersion: "v1",
		}},
		Series: []okrwire.MetricSeries{{
			ID:              "primary",
			MetricID:        "latency",
			EnvFingerprint:  "linux-amd64",
			Role:            okr.SeriesPrimary,
			ExpectedCadence: 24 * time.Hour,
		}},
	}
}

func okrAuthorize(t *testing.T, store *okrStore, direction, tenure string) {
	t.Helper()
	_, err := store.setControls(t.Context(), okrwire.ControlsPatch{
		DirectionID:          okrwire.DirectionID(direction),
		TenureID:             okrwire.TenureID(tenure),
		TargetAccepted:       okrBool(true),
		CollectionAuthorized: okrBool(true),
	})
	if err != nil {
		t.Fatalf("authorize %s/%s: %v", direction, tenure, err)
	}
}

func okrObservationRequest(direction, tenure, cycle, idem, commit string, order uint64, value float64) okrwire.ObservationWriteRequest {
	return okrwire.ObservationWriteRequest{
		DirectionID: okrwire.DirectionID(direction),
		TenureID:    okrwire.TenureID(tenure),
		CycleID:     okrwire.CycleID(cycle),
		Observation: okrwire.Observation{
			ID:             okrwire.ObservationID("obs-" + idem),
			SeriesID:       "primary",
			Value:          value,
			MeasuredAt:     time.Date(2026, 12, 21, 0, 0, int(order), 0, time.UTC),
			MainlineOrder:  &order,
			MainCommit:     commit,
			IdempotencyKey: idem,
			Quality:        okr.QualityVerified,
		},
	}
}

func TestOKRCycleOptimisticConcurrencyAndTenureIsolation(t *testing.T) {
	records := newMemoryRecords()
	store := newOKRStore(records)
	okrAuthorize(t, store, "dir-a", "tenure-1")
	okrAuthorize(t, store, "dir-a", "tenure-2")
	okrAuthorize(t, store, "dir-b", "tenure-1")

	first, err := store.saveCycle(t.Context(), okrCycleRequest("dir-a", "tenure-1", "cycle-a", okr.CycleStatusActive))
	if err != nil {
		t.Fatal(err)
	}
	if first.Revision != 1 || first.Cycle.Revision != 1 {
		t.Fatalf("first revision = %d/%d, want 1/1", first.Revision, first.Cycle.Revision)
	}
	if _, err := store.saveCycle(t.Context(), okrCycleRequest("dir-a", "tenure-1", "cycle-b", okr.CycleStatusActive)); !errors.Is(err, errOKRConflict) {
		t.Fatalf("second active cycle error = %v, want conflict", err)
	}

	stale := okrCycleRequest("dir-a", "tenure-1", "cycle-a", okr.CycleStatusActive)
	stale.ExpectedRevision = 1
	updated, err := store.saveCycle(t.Context(), stale)
	if err != nil {
		t.Fatalf("update at revision 1: %v", err)
	}
	if updated.Revision != 2 {
		t.Fatalf("updated revision = %d, want 2", updated.Revision)
	}
	if _, err := store.saveCycle(t.Context(), stale); !errors.Is(err, errOKRConflict) {
		t.Fatalf("stale update error = %v, want conflict", err)
	}

	for _, scope := range []struct{ direction, tenure, cycle string }{
		{"dir-a", "tenure-2", "cycle-b"},
		{"dir-b", "tenure-1", "cycle-a"},
	} {
		req := okrCycleRequest(scope.direction, scope.tenure, scope.cycle, okr.CycleStatusActive)
		if _, err := store.saveCycle(t.Context(), req); err != nil {
			t.Fatalf("isolated active cycle %s/%s: %v", scope.direction, scope.tenure, err)
		}
	}
	board, err := store.board(t.Context(), okrwire.DirectionQuery{DirectionID: "dir-a", TenureID: "tenure-1"})
	if err != nil || board.Cycle == nil || board.Cycle.Cycle.ID != "cycle-a" || board.Cycle.Revision != 2 {
		t.Fatalf("board = %+v, err = %v", board.Cycle, err)
	}
}

func TestOKRConcurrentActivationHasOneWinner(t *testing.T) {
	store := newOKRStore(newMemoryRecords())
	okrAuthorize(t, store, "dir", "tenure")
	start := make(chan struct{})
	var wg sync.WaitGroup
	results := make(chan error, 2)
	for _, id := range []string{"a", "b"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := store.saveCycle(t.Context(), okrCycleRequest("dir", "tenure", "cycle-"+id, okr.CycleStatusActive))
			results <- err
		}()
	}
	close(start)
	wg.Wait()
	close(results)
	successes, conflicts := 0, 0
	for err := range results {
		switch {
		case err == nil:
			successes++
		case errors.Is(err, errOKRConflict):
			conflicts++
		default:
			t.Fatalf("unexpected activation error: %v", err)
		}
	}
	if successes != 1 || conflicts != 1 {
		t.Fatalf("successes = %d, conflicts = %d, want 1/1", successes, conflicts)
	}
}

func TestOKRControlsAreIndependentAndScoped(t *testing.T) {
	store := newOKRStore(newMemoryRecords())
	ctx := t.Context()
	direction, tenure := "dir", "tenure"

	updated, err := store.setControls(ctx, okrwire.ControlsPatch{DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure), UIVisible: okrBool(true)})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.UIVisible || updated.TargetAccepted || updated.CollectionAuthorized || updated.AlertsSubscribed {
		t.Fatalf("ui update changed another control: %+v", updated.Controls)
	}
	updated, err = store.setControls(ctx, okrwire.ControlsPatch{DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure), TargetAccepted: okrBool(true)})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.UIVisible || !updated.TargetAccepted || updated.CollectionAuthorized || updated.AlertsSubscribed {
		t.Fatalf("target update changed another control: %+v", updated.Controls)
	}
	updated, err = store.setControls(ctx, okrwire.ControlsPatch{DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure), CollectionAuthorized: okrBool(true)})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.UIVisible || !updated.TargetAccepted || !updated.CollectionAuthorized || updated.AlertsSubscribed {
		t.Fatalf("collection update changed another control: %+v", updated.Controls)
	}
	updated, err = store.setControls(ctx, okrwire.ControlsPatch{DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure), AlertsSubscribed: okrBool(true)})
	if err != nil {
		t.Fatal(err)
	}
	if !updated.UIVisible || !updated.TargetAccepted || !updated.CollectionAuthorized || !updated.AlertsSubscribed {
		t.Fatalf("alert update changed another control: %+v", updated.Controls)
	}
	updated, err = store.setControls(ctx, okrwire.ControlsPatch{DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure), UIVisible: okrBool(false)})
	if err != nil {
		t.Fatal(err)
	}
	if updated.UIVisible || !updated.TargetAccepted || !updated.CollectionAuthorized || !updated.AlertsSubscribed {
		t.Fatalf("disabling ui changed another control: %+v", updated.Controls)
	}

	other, _, err := store.controls(ctx, direction, "other-tenure")
	if err != nil {
		t.Fatal(err)
	}
	if other.Controls != (okrwire.Controls{}) {
		t.Fatalf("other tenure inherited controls: %+v", other.Controls)
	}
	if _, err := store.setControls(ctx, okrwire.ControlsPatch{DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure), ExpectedRevision: 1, UIVisible: okrBool(true)}); !errors.Is(err, errOKRConflict) {
		t.Fatalf("stale controls revision error = %v, want conflict", err)
	}
	if _, err := store.setControls(ctx, okrwire.ControlsPatch{DirectionID: okrwire.DirectionID(direction), TenureID: okrwire.TenureID(tenure)}); !errors.Is(err, errOKRInvalid) {
		t.Fatalf("empty patch error = %v, want invalid", err)
	}
}

func TestOKRObservationIdempotencyAndServerAttribution(t *testing.T) {
	store := newOKRStore(newMemoryRecords())
	ctx := t.Context()
	okrAuthorize(t, store, "dir", "tenure")
	if _, err := store.saveCycle(ctx, okrCycleRequest("dir", "tenure", "cycle", okr.CycleStatusActive)); err != nil {
		t.Fatal(err)
	}

	first := okrObservationRequest("dir", "tenure", "cycle", "base", "head-10", 10, 100)
	if _, err := store.recordObservation(ctx, first); err != nil {
		t.Fatalf("baseline observation: %v", err)
	}
	second := okrObservationRequest("dir", "tenure", "cycle", "drop", "head-12", 12, 80)
	written, err := store.recordObservation(ctx, second)
	if err != nil {
		t.Fatalf("second observation: %v", err)
	}
	if written.NetChange == nil || *written.NetChange != -20 {
		t.Fatalf("server reconciliation = net %v, want -20", written.NetChange)
	}

	replayed, err := store.recordObservation(ctx, second)
	if err != nil {
		t.Fatalf("same payload replay: %v", err)
	}
	if !replayed.Replayed || replayed.ObservationID != written.ObservationID || replayed.NetChange == nil || *replayed.NetChange != *written.NetChange {
		t.Fatalf("replay = %+v, want original result marked replayed", replayed)
	}
	observations, err := store.loadObservations(ctx, "dir", "tenure", "cycle")
	if err != nil || len(observations) != 2 {
		t.Fatalf("observations after replay = %d, err %v; want 2", len(observations), err)
	}

	conflicting := second
	conflicting.Observation.Value = 81
	if _, err := store.recordObservation(ctx, conflicting); !errors.Is(err, errOKRConflict) {
		t.Fatalf("same key/different payload error = %v, want conflict", err)
	}

	history, err := store.history(ctx, "dir", "tenure", "cycle", "", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(history.Entries) != 1 || history.Entries[0].Delta != -20 {
		t.Fatalf("history entries = %+v, want the measured interval", history.Entries)
	}
}

func TestOKRPermissionsGateActivationAndCollection(t *testing.T) {
	store := newOKRStore(newMemoryRecords())
	ctx := t.Context()
	if _, err := store.saveCycle(ctx, okrCycleRequest("dir", "tenure", "cycle", okr.CycleStatusActive)); !errors.Is(err, errOKRForbidden) {
		t.Fatalf("active cycle without target acceptance = %v, want forbidden", err)
	}
	if _, err := store.saveCycle(ctx, okrCycleRequest("dir", "tenure", "cycle", okr.CycleStatusDraft)); err != nil {
		t.Fatalf("draft without target acceptance: %v", err)
	}
	observation := okrObservationRequest("dir", "tenure", "cycle", "k", "head", 1, 100)
	if _, err := store.recordObservation(ctx, observation); !errors.Is(err, errOKRForbidden) {
		t.Fatalf("observation without collection authorization = %v, want forbidden", err)
	}
}

func TestOKRRecordStorageUnavailable(t *testing.T) {
	store := newOKRStore(nil)
	ctx := t.Context()
	if _, err := store.board(ctx, okrwire.DirectionQuery{DirectionID: "dir"}); !errors.Is(err, errOKRUnavailable) {
		t.Fatalf("board error = %v, want unavailable", err)
	}
	if _, err := store.saveCycle(ctx, okrCycleRequest("dir", "tenure", "cycle", okr.CycleStatusDraft)); !errors.Is(err, errOKRUnavailable) {
		t.Fatalf("save error = %v, want unavailable", err)
	}
	if _, err := store.setControls(ctx, okrwire.ControlsPatch{DirectionID: "dir", UIVisible: okrBool(true)}); !errors.Is(err, errOKRUnavailable) {
		t.Fatalf("controls error = %v, want unavailable", err)
	}
}

func TestOKRHistoryPagination(t *testing.T) {
	store := newOKRStore(newMemoryRecords())
	ctx := t.Context()
	for i := 0; i < 3; i++ {
		req := okrCycleRequest("dir", "tenure", fmt.Sprintf("cycle-%d", i), okr.CycleStatusDraft)
		req.Cycle.PeriodStart = time.Date(2026, 12, 20+i, 0, 0, 0, 0, time.UTC)
		if _, err := store.saveCycle(ctx, req); err != nil {
			t.Fatalf("save cycle %d: %v", i, err)
		}
	}
	seen := []string{}
	cursor := ""
	pages := 0
	for {
		page, err := store.history(ctx, "dir", "tenure", "", "", cursor, 1)
		if err != nil {
			t.Fatal(err)
		}
		pages++
		for _, cycle := range page.Cycles {
			seen = append(seen, string(cycle.Cycle.ID))
		}
		if !page.HasMore {
			break
		}
		cursor = page.NextCursor
		if cursor == "" || pages > 5 {
			t.Fatalf("invalid pagination cursor %q / pages %d", cursor, pages)
		}
	}
	if len(seen) != 3 || !slices.Equal(seen, []string{"cycle-2", "cycle-1", "cycle-0"}) {
		t.Fatalf("history order = %v, want newest first", seen)
	}
}

type okrTargetConfig struct {
	modapi.WorkspaceConfigPort
	// authority overrides the default live-seat check so tests can script every rejection class.
	authority func(context.Context, modapi.ToolCall, modapi.WorkspaceDirectionID) (modapi.WorkspaceTenureID, error)
}

func (okrTargetConfig) CheckTarget(http.ResponseWriter, *http.Request) bool { return true }

func (okrTargetConfig) Direction(_ context.Context, id modapi.WorkspaceDirectionID) (modapi.WorkspaceDirection, error) {
	switch id {
	case "missing":
		return modapi.WorkspaceDirection{}, errors.New("not visible")
	case "ended":
		return modapi.WorkspaceDirection{ID: id, TenureID: "tenure-1", EndedAt: time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)}, nil
	default:
		// A conversation-backed direction: its lead session is the direction id itself.
		return modapi.WorkspaceDirection{ID: id, TenureID: "tenure-1"}, nil
	}
}

// AuthorizeDirectionLead mirrors the manager's live-seat predicate for the default test seat.
func (c okrTargetConfig) AuthorizeDirectionLead(ctx context.Context, call modapi.ToolCall, id modapi.WorkspaceDirectionID) (modapi.WorkspaceTenureID, error) {
	if c.authority != nil {
		return c.authority(ctx, call, id)
	}
	view, err := c.Direction(ctx, id)
	if err != nil {
		return "", err
	}
	if call.Session == "" || !view.EndedAt.IsZero() || view.TenureID == "" {
		return "", modapi.ErrWorkspaceLeadUnauthorized
	}
	session := view.SessionID
	if session == "" {
		session = modapi.WorkspaceSessionID(view.ID)
	}
	if call.Session != session {
		return "", modapi.ErrWorkspaceLeadUnauthorized
	}
	if view.MachineID != "" && (call.Machine == "" || call.Machine != view.MachineID) {
		return "", modapi.ErrWorkspaceLeadUnauthorized
	}
	return view.TenureID, nil
}

// okrConfirmGovernance is the owner-approval seam fake; it records the exact confirmed tool call.
type okrConfirmGovernance struct {
	modapi.WorkspaceGovernancePort
	mu    sync.Mutex
	calls []modapi.ToolCall
	tools []string
	deny  bool
}

func (g *okrConfirmGovernance) ConfirmWrite(_ context.Context, call modapi.ToolCall, tool string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.calls = append(g.calls, call)
	g.tools = append(g.tools, tool)
	if g.deny {
		return errors.New("owner did not confirm the write")
	}
	return nil
}

func (g *okrConfirmGovernance) confirmCalls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.calls)
}

func okrGovernance(h *customHost) *okrConfirmGovernance {
	todos, ok := h.todos.(*spyTodoPort)
	if !ok {
		return nil
	}
	g, _ := todos.governance.(*okrConfirmGovernance)
	return g
}

// okrLeadToolCall builds a valid native lead-seat call for the direction encoded in raw arguments,
// covering both the flat and nested cycle save shapes.
func okrLeadToolCall(raw []byte) modapi.ToolCall {
	var head struct {
		DirectionID string `json:"direction_id"`
		Cycle       *struct {
			DirectionID string `json:"direction_id"`
		} `json:"cycle"`
	}
	_ = json.Unmarshal(raw, &head)
	direction := head.DirectionID
	if direction == "" && head.Cycle != nil {
		direction = head.Cycle.DirectionID
	}
	return modapi.ToolCall{
		Machine: "hub-machine",
		Session: modapi.WorkspaceSessionID(direction),
		Args:    modapi.ToolArgs(raw),
	}
}

func newOKRAPIHost(t *testing.T, records modapi.RecordsPort) *customHost {
	t.Helper()
	h := &customHost{
		mux:     http.NewServeMux(),
		todos:   &spyTodoPort{config: okrTargetConfig{}, governance: &okrConfirmGovernance{}},
		records: records,
	}
	if err := (Module{}).Register(h); err != nil {
		t.Fatal(err)
	}
	return h
}

func okrHTTP(t *testing.T, h *customHost, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, bytes.NewBufferString(body))
	request.Header.Set("X-Persona-Role", "full")
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	h.mux.ServeHTTP(recorder, request)
	return recorder
}

func TestOKRHTTPAndMCPPaths(t *testing.T) {
	records := newMemoryRecords()
	h := newOKRAPIHost(t, records)
	ctx := t.Context()

	controlsBody := `{"tenure_id":"tenure-1","target_accepted":true,"collection_authorized":true}`
	response := okrHTTP(t, h, http.MethodPut, modapi.TaskWorkspacePath+"/okr/directions/dir-1/controls", controlsBody)
	if response.Code != http.StatusOK {
		t.Fatalf("controls = %d %s", response.Code, response.Body.String())
	}
	var controls okrwire.ControlsState
	if err := json.Unmarshal(response.Body.Bytes(), &controls); err != nil || !controls.TargetAccepted || !controls.CollectionAuthorized {
		t.Fatalf("controls body = %s, err %v", response.Body.String(), err)
	}

	cycle := okrCycleRequest("ignored", "tenure-1", "cycle-1", okr.CycleStatusActive)
	cycle.DirectionID = ""
	rawCycle, err := json.Marshal(map[string]any{
		"tenure_id": "tenure-1",
		"cycle":     cycle.Cycle,
		"metrics":   cycle.Metrics,
		"series":    cycle.Series,
	})
	if err != nil {
		t.Fatal(err)
	}
	response = okrHTTP(t, h, http.MethodPost, modapi.TaskWorkspacePath+"/okr/directions/dir-1/cycles", string(rawCycle))
	if response.Code != http.StatusOK {
		t.Fatalf("cycle save = %d %s", response.Code, response.Body.String())
	}

	observation := okrObservationRequest("", "tenure-1", "cycle-1", "http", "head", 1, 100)
	rawObservation, err := json.Marshal(map[string]any{
		"tenure_id":   "tenure-1",
		"cycle_id":    "cycle-1",
		"observation": observation.Observation,
	})
	if err != nil {
		t.Fatal(err)
	}
	response = okrHTTP(t, h, http.MethodPost, modapi.TaskWorkspacePath+"/okr/directions/dir-1/observations", string(rawObservation))
	if response.Code != http.StatusOK {
		t.Fatalf("observation = %d %s", response.Code, response.Body.String())
	}
	var written okrwire.ObservationWriteResult
	if err := json.Unmarshal(response.Body.Bytes(), &written); err != nil || written.ObservationID == "" {
		t.Fatalf("observation response = %s, err %v", response.Body.String(), err)
	}

	response = okrHTTP(t, h, http.MethodGet, modapi.TaskWorkspacePath+"/okr/directions/dir-1?tenure_id=tenure-1", "")
	if response.Code != http.StatusOK {
		t.Fatalf("board = %d %s", response.Code, response.Body.String())
	}
	var board okrwire.Board
	if err := json.Unmarshal(response.Body.Bytes(), &board); err != nil || board.Cycle == nil || board.Cycle.Cycle.ID != "cycle-1" {
		t.Fatalf("board response = %s, err %v", response.Body.String(), err)
	}

	response = okrHTTP(t, h, http.MethodGet, modapi.TaskWorkspacePath+"/okr/directions/dir-1/history?tenure_id=tenure-1&cycle_id=cycle-1", "")
	if response.Code != http.StatusOK {
		t.Fatalf("history = %d %s", response.Code, response.Body.String())
	}

	// Producer-supplied attribution fields are not part of the contract and strict decoding rejects them.
	smuggled := bytes.Replace(rawObservation, []byte(`"idempotency_key":"http"`), []byte(`"idempotency_key":"smuggled","verified_self":-20,"delta":-20`), 1)
	response = okrHTTP(t, h, http.MethodPost, modapi.TaskWorkspacePath+"/okr/directions/dir-1/observations", string(smuggled))
	if response.Code != http.StatusBadRequest {
		t.Fatalf("smuggled attribution = %d %s, want 400", response.Code, response.Body.String())
	}

	conflict := okrObservationRequest("", "tenure-1", "cycle-1", "http", "head", 1, 101)
	rawConflict, _ := json.Marshal(conflict)
	response = okrHTTP(t, h, http.MethodPost, modapi.TaskWorkspacePath+"/okr/directions/dir-1/observations", string(rawConflict))
	if response.Code != http.StatusConflict {
		t.Fatalf("idempotency conflict = %d %s, want 409", response.Code, response.Body.String())
	}

	stale := cycle
	stale.ExpectedRevision = 99
	rawStale, _ := json.Marshal(stale)
	response = okrHTTP(t, h, http.MethodPost, modapi.TaskWorkspacePath+"/okr/directions/dir-1/cycles", string(rawStale))
	if response.Code != http.StatusConflict {
		t.Fatalf("stale cycle = %d %s, want 409", response.Code, response.Body.String())
	}

	// The four leader tools share the same service and strict argument decoding.
	runTool := func(name string, args any) string {
		t.Helper()
		var tool *modapi.MCPTool
		for i := range h.tools {
			if h.tools[i].Name == name {
				tool = &h.tools[i]
				break
			}
		}
		if tool == nil {
			t.Fatalf("MCP tool %s is not registered", name)
		}
		raw, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		result, err := tool.Run(ctx, okrLeadToolCall(raw))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return result.Text
	}
	toolBoard := runTool("workspace_okr_get", okrwire.DirectionQuery{DirectionID: "dir-1", TenureID: "tenure-1"})
	if err := json.Unmarshal([]byte(toolBoard), &board); err != nil || board.Cycle == nil {
		t.Fatalf("workspace_okr_get = %s, err %v", toolBoard, err)
	}
	toolControls := runTool("workspace_okr_controls_set", okrwire.ControlsPatch{
		DirectionID: "dir-1", TenureID: "tenure-1", AlertsSubscribed: okrBool(true),
	})
	if err := json.Unmarshal([]byte(toolControls), &controls); err != nil || !controls.AlertsSubscribed {
		t.Fatalf("workspace_okr_controls_set = %s, err %v", toolControls, err)
	}

	cycle.ExpectedRevision = 1
	cycle.DirectionID = "dir-1"
	cycle.Cycle.Title = "Updated through MCP"
	runTool("workspace_okr_cycle_save", cycle)

	mcpObservation := okrObservationRequest("dir-1", "tenure-1", "cycle-1", "mcp", "head-2", 2, 90)
	runTool("workspace_okr_observation_record", mcpObservation)
	toolBoard = runTool("workspace_okr_get", okrwire.DirectionQuery{DirectionID: "dir-1", TenureID: "tenure-1"})
	if err := json.Unmarshal([]byte(toolBoard), &board); err != nil {
		t.Fatal(err)
	}
	if len(board.Metrics) != 1 || len(board.Metrics[0].Series) != 1 || board.Metrics[0].Series[0].Current == nil || *board.Metrics[0].Series[0].Current != 90 {
		t.Fatalf("MCP observation did not update board: %+v", board.Metrics)
	}
}

func TestOKRHTTPUnavailableWithoutRecordStore(t *testing.T) {
	h := newOKRAPIHost(t, nil)
	response := okrHTTP(t, h, http.MethodGet, modapi.TaskWorkspacePath+"/okr/directions/dir-1", "")
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("without records = %d %s, want 503", response.Code, response.Body.String())
	}
}

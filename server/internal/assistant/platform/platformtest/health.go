package platformtest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/proto"
)

// ClaimedHealthProvider is a deterministic healthhost.ProviderSource + ExtensionTools test double
// representing a verified, enabled, active claimed official Health extension installation.
type ClaimedHealthProvider struct {
	Status *healthhost.ProviderStatus
}

func (p ClaimedHealthProvider) ModuleProviderStatus(context.Context) (healthhost.ProviderStatus, error) {
	if p.Status != nil {
		return *p.Status, nil
	}
	return healthhost.ProviderStatus{
		Authority: healthhost.AuthorityClaimed,
		Epoch:     1,
		Matched:   true,
		Enabled:   true,
		Active:    true,
		Provider: &healthhost.Provider{
			Extension:              healthhost.ProviderID,
			StorageKey:             "test-health-storage",
			SpaceID:                "test-health-space",
			InstallationGeneration: 1,
		},
	}, nil
}

func (ClaimedHealthProvider) ConnectorTool(string) bool { return false }
func (ClaimedHealthProvider) AgentTools(context.Context, bool) ([]proto.Tool, []proto.Tool) {
	return nil, nil
}
func (ClaimedHealthProvider) CallTool(context.Context, string, string, string, json.RawMessage, bool) (proto.ToolResult, bool) {
	return proto.ToolResult{}, false
}
func (ClaimedHealthProvider) ToolAccess(string) (bool, bool) { return false, false }
func (ClaimedHealthProvider) AssistantSummary(context.Context, string, string) (string, bool) {
	return "", false
}
func (ClaimedHealthProvider) AssistantLark(context.Context) (proto.AssistantLark, error) {
	return proto.AssistantLark{}, nil
}
func (ClaimedHealthProvider) AnswerComputerElicit(context.Context, string, json.RawMessage) (map[string]any, error) {
	return nil, nil
}
func (ClaimedHealthProvider) RecordNodeSent(context.Context, string, json.RawMessage) (any, error) {
	return nil, nil
}
func (ClaimedHealthProvider) MailAttachment(context.Context, proto.MailAttachmentRequest) (proto.MailAttachment, error) {
	return proto.MailAttachment{}, nil
}

// ClaimedHealthCompatExt extends ClaimedHealthProvider with an in-memory healthhost.CompatTransport
// handling workout receipt deduplication, workout report lookup, and Tell Health receipt routing.
type ClaimedHealthCompatExt struct {
	ClaimedHealthProvider
	mu            sync.Mutex
	workouts      map[string]bool
	WorkoutReport func(id, lang string) (string, string, bool)
	TellMux       *http.ServeMux
}

func NewClaimedHealthCompatExt() *ClaimedHealthCompatExt {
	return &ClaimedHealthCompatExt{workouts: map[string]bool{}}
}

func (e *ClaimedHealthCompatExt) ServeInternalHTTP(w http.ResponseWriter, r *http.Request, _, path string, _ http.Header) error {
	switch {
	case r.Method == http.MethodGet && strings.HasPrefix(path, "/__health_compat/v1/assistant/health/workouts/"):
		id := strings.ToLower(strings.TrimPrefix(path, "/__health_compat/v1/assistant/health/workouts/"))
		e.mu.Lock()
		found := e.workouts[id]
		e.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if found {
			_, _ = w.Write([]byte(`{"found":true}`))
		} else {
			_, _ = w.Write([]byte(`{"found":false}`))
		}
		return nil
	case r.Method == http.MethodPost && path == "/__health_compat/v1/assistant/health/workouts":
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Report json.RawMessage `json:"report"`
		}
		var rep struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(raw, &req)
		_ = json.Unmarshal(req.Report, &rep)
		id := strings.ToLower(rep.ID)
		e.mu.Lock()
		dup := e.workouts[id]
		e.workouts[id] = true
		e.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if dup {
			_, _ = w.Write([]byte(`{"duplicate":true}`))
		} else {
			_, _ = w.Write([]byte(`{"duplicate":false}`))
		}
		return nil
	case r.Method == http.MethodPost && path == "/__health_compat/v1/workouts/report":
		raw, _ := io.ReadAll(r.Body)
		var req struct {
			WorkoutID string `json:"workout_id"`
			Locale    string `json:"locale"`
		}
		_ = json.Unmarshal(raw, &req)
		w.Header().Set("Content-Type", "application/json")
		if e.WorkoutReport != nil {
			if prompt, startDay, ok := e.WorkoutReport(req.WorkoutID, req.Locale); ok {
				_ = json.NewEncoder(w).Encode(map[string]any{"found": true, "prompt": prompt, "start_day": startDay})
				return nil
			}
		}
		_, _ = w.Write([]byte(`{"found":false}`))
		return nil
	case r.Method == http.MethodPost && path == "/__health_compat/v1/assistant/health/tell" && e.TellMux != nil:
		clone := r.Clone(r.Context())
		clone.URL.Path = "/api/v1/assistant/health/tell"
		e.TellMux.ServeHTTP(w, clone)
		return nil
	case r.Method == http.MethodPost && (path == "/__health_compat/v1/tools/intake" || path == "/__health_compat/v1/tools/strength"):
		var req struct {
			Action string `json:"action"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || strings.TrimSpace(req.Action) == "" {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"code":"invalid_params","error":"missing tool action"}`))
			return nil
		}
		fallthrough
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
		return nil
	}
}

// RoutesMux adapts an *http.ServeMux to platform.Routes for component route tests.
type RoutesMuxAdapter struct{ mux *http.ServeMux }

func RoutesMux(mux *http.ServeMux) RoutesMuxAdapter { return RoutesMuxAdapter{mux: mux} }

func (r RoutesMuxAdapter) Handle(pattern string, fn http.HandlerFunc) { r.mux.HandleFunc(pattern, fn) }

var _ healthhost.CompatTransport = (*ClaimedHealthCompatExt)(nil)

// HealthIntakeRows keeps intake entries in memory for test stores.
type HealthIntakeRows struct {
	intakeMu   sync.Mutex
	rows       map[string]db.HealthIntakeRow
	seq        int64
	FailWrites bool
}

func (m *HealthIntakeRows) HealthIntakeAdd(_ context.Context, v db.HealthIntakeRow) (db.HealthIntakeRow, bool, error) {
	m.intakeMu.Lock()
	defer m.intakeMu.Unlock()
	if m.FailWrites {
		return v, false, errors.New("synthetic storage failure")
	}
	if old, ok := m.rows[v.ID]; ok {
		return old, false, nil
	}
	if m.rows == nil {
		m.rows = map[string]db.HealthIntakeRow{}
	}
	m.seq++
	v.Seq, v.CreatedAt = m.seq, time.Now().UTC()
	m.rows[v.ID] = v
	return v, true, nil
}

func (m *HealthIntakeRows) HealthIntakeUndo(_ context.Context, id string) (*db.HealthIntakeRow, bool, error) {
	m.intakeMu.Lock()
	defer m.intakeMu.Unlock()
	if m.FailWrites {
		return nil, false, errors.New("synthetic storage failure")
	}
	v, ok := m.rows[id]
	if !ok {
		return nil, false, nil
	}
	changed := v.DeletedAt == nil
	if changed {
		m.seq++
		now := time.Now().UTC()
		v.DeletedAt, v.Seq = &now, m.seq
		m.rows[id] = v
	}
	return &v, changed, nil
}

func (m *HealthIntakeRows) HealthIntakeRange(_ context.Context, from, until time.Time) ([]db.HealthIntakeRow, error) {
	m.intakeMu.Lock()
	defer m.intakeMu.Unlock()
	if m.FailWrites {
		return nil, errors.New("synthetic storage failure")
	}
	out := []db.HealthIntakeRow{}
	for _, v := range m.rows {
		if v.DeletedAt == nil && !v.At.Before(from) && v.At.Before(until) {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b db.HealthIntakeRow) int { return b.At.Compare(a.At) })
	return out, nil
}

func (m *HealthIntakeRows) HealthIntakeChanges(_ context.Context, after int64, limit int) ([]db.HealthIntakeRow, error) {
	m.intakeMu.Lock()
	defer m.intakeMu.Unlock()
	if m.FailWrites {
		return nil, errors.New("synthetic storage failure")
	}
	out := []db.HealthIntakeRow{}
	for _, v := range m.rows {
		if v.Seq > after {
			out = append(out, v)
		}
	}
	slices.SortFunc(out, func(a, b db.HealthIntakeRow) int { return int(a.Seq - b.Seq) })
	return out[:min(limit, len(out))], nil
}

// HealthTellReceipts keeps background health messages and their delivery state in memory.
type HealthTellReceipts struct {
	Mu             sync.Mutex
	Rows           []db.HealthTell
	FailWrites     bool
	ResultFailures int
	FailTarget     bool
}

func (st *HealthTellReceipts) InsertHealthTell(_ context.Context, r db.HealthTell) (db.HealthTell, bool, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	if st.FailWrites {
		return r, false, errors.New("synthetic storage failure")
	}
	for _, old := range st.Rows {
		if old.ClientID == r.ClientID {
			return old, false, nil
		}
	}
	r.CreatedAt, r.UpdatedAt, r.Status, r.Source = time.Now(), time.Now(), assistantwire.HealthTellReceived, "shortcut"
	st.Rows = append(st.Rows, r)
	return r, true, nil
}

func (st *HealthTellReceipts) HealthTellsPending(_ context.Context, limit int) ([]db.HealthTell, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	var out []db.HealthTell
	for _, r := range st.Rows {
		if r.Status == assistantwire.HealthTellReceived {
			out = append(out, r)
		}
	}
	slices.SortFunc(out, func(a, b db.HealthTell) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out[:min(len(out), limit)], nil
}

func (st *HealthTellReceipts) ReserveHealthTellTarget(_ context.Context, id, machine, session string) (db.HealthTell, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	if st.FailTarget {
		return db.HealthTell{}, errors.New("synthetic target write failure")
	}
	for i := range st.Rows {
		r := &st.Rows[i]
		if r.ID == id {
			if r.MachineID == "" && r.SessionID == "" && r.NewSessionID == "" && r.Status == assistantwire.HealthTellReceived {
				r.MachineID, r.SessionID = machine, session
			}
			return *r, nil
		}
	}
	return db.HealthTell{}, errors.New("missing row")
}

func (st *HealthTellReceipts) ReserveHealthTellSession(_ context.Context, id, sid string) (string, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	for i := range st.Rows {
		r := &st.Rows[i]
		if r.ID == id {
			if r.NewSessionID == "" && r.Status == assistantwire.HealthTellReceived {
				r.NewSessionID = sid
				r.MachineID, r.SessionID, r.UpdatedAt = "", "", time.Now()
			}
			return r.NewSessionID, nil
		}
	}
	return "", errors.New("missing row")
}

func (st *HealthTellReceipts) SetHealthTellResult(_ context.Context, id, status, machine, session, errText string, tried bool) (bool, error) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	if st.ResultFailures > 0 {
		st.ResultFailures--
		return false, errors.New("synthetic result write failure")
	}
	for i := range st.Rows {
		r := &st.Rows[i]
		if r.ID == id && r.Status == assistantwire.HealthTellReceived {
			r.Status, r.Error, r.UpdatedAt = status, errText, time.Now()
			if tried {
				r.Attempts++
			}
			if status == assistantwire.HealthTellDelivered {
				r.Text = ""
				r.MachineID, r.SessionID = machine, session
			}
			return true, nil
		}
	}
	return false, nil
}

func (st *HealthTellReceipts) Row(t *testing.T, id string) db.HealthTell {
	t.Helper()
	st.Mu.Lock()
	defer st.Mu.Unlock()
	for _, r := range st.Rows {
		if r.ID == id {
			return r
		}
	}
	t.Fatalf("missing %s", id)
	return db.HealthTell{}
}

// SetUpdatedAt lets retry tests move a receipt's clock without waiting.
func (st *HealthTellReceipts) SetUpdatedAt(id string, at time.Time) {
	st.Mu.Lock()
	defer st.Mu.Unlock()
	for i := range st.Rows {
		if st.Rows[i].ID == id {
			st.Rows[i].UpdatedAt = at
			return
		}
	}
}

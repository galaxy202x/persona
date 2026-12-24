package updateprogram

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
)

// MaxDevelopmentBackupRetain bounds the snapshot count a Web UI choice may set.
const MaxDevelopmentBackupRetain = 50

// ErrNotRelease is the ordinary "no newer release" outcome: a check that reaches it still answers the current view.
var ErrNotRelease = i18n.Err("hub-selfupdate.err_not_release")

// RoutesDeps binds the update API to the hub's updater. The root assembles it per mount; state and locks stay in the
// updater, while this package owns the route patterns, request decoding, response envelopes and HTTP error mapping.
type RoutesDeps = routesDeps

type routesDeps struct {
	Load            func(context.Context) error
	View            func(*http.Request) StatusView
	CheckObjectKeys func([]byte) error
	Backups         func(context.Context) ([]update.DevelopmentVersion, error)
	BrowseBackup    func(context.Context, string, string, string, any) error
	BeginRestore    func(context.Context, string) error
	BeginTarget     func(context.Context, bool, string, string) error
	Cancel          func() error
	BroadcastStatus func()
	Admit           func()
	ReserveCheck    func(context.Context, CheckOptions) (*CheckJob, bool, error)
	FindCheck       func(string) *CheckJob
	ApplySettings   func(context.Context, SettingsBody) (int, error)
	History         func() []HistoryRecord
	LayerDetail     func(string) (assistantwire.UpdateLayer, bool)
}

// SettingsBody is PUT /api/v1/hub/update/settings's request. A nil pointer means the field was omitted.
type SettingsBody = settingsBody

type settingsBody struct {
	Source           *string `json:"source"`
	Auto             *bool   `json:"auto"`
	AutoNoticeSeen   *bool   `json:"auto_notice_seen"`
	AutoUpdateNodes  *bool   `json:"auto_update_nodes"`
	HideUpdateNotice *bool   `json:"hide_update_notice"`
	// Nil keeps the current interval; otherwise it must be within [MinCheckIntervalMinutes, MaxCheckIntervalMinutes].
	CheckIntervalMinutes *int `json:"check_interval_minutes,omitempty"`
	// Declarative snapshot settings only: a folder and a count, never a
	// command. An empty folder restores the recommended default.
	DevelopmentBackupDirectory *string `json:"development_backup_directory"`
	DevelopmentBackupRetain    *int    `json:"development_backup_retain"`
}

// TargetBody is POST /api/v1/hub/update's request.
type TargetBody = targetBody

type targetBody struct {
	Now                 bool   `json:"now"`
	Target              string `json:"target"`
	ConfirmClientCompat string `json:"confirm_client_compat"`
}

// CheckOptions are the selected parts of POST /api/v1/hub/update/check's query and body.
type CheckOptions = checkOptions

type checkOptions struct {
	Preview   bool
	FromHTTP  bool
	Async     bool
	AutoAfter bool
}

// CheckProgress is the in-flight check snapshot answered with 202 Accepted.
type CheckProgress = checkProgress

type checkProgress struct {
	ID      string `json:"check_id"`
	Stage   Stage  `json:"check_stage"`
	Version string `json:"candidate_version,omitempty"`
}

// CheckState is one locked read of a check job. View is the localized finished view, or nil when none was recorded.
type CheckState = checkState

type checkState struct {
	Progress CheckProgress
	Done     bool
	Err      error
	View     *StatusView
}

// CheckJob is the route-facing handle to one check run. NewCheckJob binds it to the updater's done channel, locked
// snapshot and background finish function.
type CheckJob struct {
	done   <-chan struct{}
	state  func(*http.Request) CheckState
	finish func(context.Context)
}

// NewCheckJob builds the HTTP handle for one check. finish is nil for a job looked up by id.
func NewCheckJob(done <-chan struct{}, state func(*http.Request) CheckState, finish func(context.Context)) *CheckJob {
	return &CheckJob{done: done, state: state, finish: finish}
}

func (j *CheckJob) wait(ctx context.Context) {
	select {
	case <-j.done:
	case <-ctx.Done():
	}
}

// RegisterRoutes mounts the API with these dependencies. The root and its tests hold a RoutesDeps value, so this
// method keeps their call sites free of a second package import; the route table itself is RegisterRoutes below.
func (deps routesDeps) RegisterRoutes(api *http.ServeMux) { RegisterRoutes(api, deps) }

// RegisterRoutes mounts the hub self-update API on the app API mux.
func RegisterRoutes(api *http.ServeMux, deps RoutesDeps) {
	api.HandleFunc("GET /api/v1/hub/update/backup-scope", func(w http.ResponseWriter, r *http.Request) {
		writeDevelopmentBackupTree(w, r, deps, "backup_scope", &BackupScope{})
	})
	api.HandleFunc("GET /api/v1/hub/update/backups", func(w http.ResponseWriter, r *http.Request) {
		if err := deps.Load(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		backups, err := deps.Backups(r.Context())
		if err != nil {
			apierr.Write(w, http.StatusConflict, err)
			return
		}
		apierr.WriteJSON(w, struct {
			Backups []update.DevelopmentVersion `json:"backups"`
		}{Backups: backups})
	})
	api.HandleFunc("GET /api/v1/hub/update/backups/{id}/entries", func(w http.ResponseWriter, r *http.Request) {
		writeDevelopmentBackupTree(w, r, deps, "backup_entries", &BackupEntries{})
	})
	api.HandleFunc("POST /api/v1/hub/update/backups/{id}/apply", func(w http.ResponseWriter, r *http.Request) {
		if err := deps.Load(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		if err := deps.BeginRestore(context.WithoutCancel(r.Context()), r.PathValue("id")); err != nil {
			writeUpdateConflict(w, r, deps, err)
			return
		}
		apierr.WriteJSON(w, deps.View(r))
	})
	api.HandleFunc("GET /api/v1/hub/update", func(w http.ResponseWriter, r *http.Request) {
		if err := deps.Load(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		deps.Admit()
		apierr.WriteJSON(w, deps.View(r))
	})
	api.HandleFunc("POST /api/v1/hub/update/cancel", func(w http.ResponseWriter, r *http.Request) {
		if err := deps.Cancel(); err != nil {
			apierr.Write(w, http.StatusConflict, err)
			return
		}
		deps.BroadcastStatus()
		apierr.WriteJSON(w, deps.View(r))
	})
	api.HandleFunc("POST /api/v1/hub/update/check", func(w http.ResponseWriter, r *http.Request) {
		if err := deps.Load(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		var body struct {
			Preview bool `json:"preview"`
		}
		if err := decodeJSONBody(w, r, &body, 4<<10); err != nil && !errors.Is(err, io.EOF) {
			writeBodyErr(w, err, err)
			return
		}
		background := r.URL.Query().Get("async") == "1"
		job, start, err := deps.ReserveCheck(r.Context(), CheckOptions{
			Preview: body.Preview, FromHTTP: true, Async: background, AutoAfter: !body.Preview,
		})
		if err != nil {
			writeCheckResult(w, r, deps, err, nil)
			return
		}
		if start {
			go job.finish(context.WithoutCancel(r.Context()))
		}
		if job == nil {
			writeCheckResult(w, r, deps, nil, nil)
			return
		}
		if background {
			writeAsyncCheck(w, r, deps, job, true)
			return
		}
		job.wait(r.Context())
		if r.Context().Err() == nil {
			writeAsyncCheck(w, r, deps, job, false)
		}
	})
	api.HandleFunc("GET /api/v1/hub/update/check/{id}", func(w http.ResponseWriter, r *http.Request) {
		job := deps.FindCheck(r.PathValue("id"))
		if job == nil {
			apierr.Write(w, http.StatusNotFound, i18n.Err("http-status.not_found"))
			return
		}
		writeAsyncCheck(w, r, deps, job, false)
	})
	api.HandleFunc("POST /api/v1/hub/update", func(w http.ResponseWriter, r *http.Request) {
		if err := deps.Load(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		var body TargetBody
		raw, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 4<<10))
		if err != nil || len(bytes.TrimSpace(raw)) > 0 && (deps.CheckObjectKeys(raw) != nil || json.Unmarshal(raw, &body) != nil) {
			writeBodyErr(w, err, i18n.Err("http-status.bad_request"))
			return
		}
		// The update outlives this request: it runs on the hub's own context.
		if err := deps.BeginTarget(context.WithoutCancel(r.Context()), body.Now, body.Target, body.ConfirmClientCompat); err != nil {
			writeUpdateConflict(w, r, deps, err)
			return
		}
		apierr.WriteJSON(w, deps.View(r))
	})
	api.HandleFunc("PUT /api/v1/hub/update/settings", func(w http.ResponseWriter, r *http.Request) {
		if err := deps.Load(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		var body SettingsBody
		if err := decodeJSONBody(w, r, &body, 4<<10); err != nil {
			writeBodyErr(w, err, err)
			return
		}
		if status, err := deps.ApplySettings(r.Context(), body); err != nil {
			apierr.Write(w, status, err)
			return
		}
		apierr.WriteJSON(w, deps.View(r))
	})
	api.HandleFunc("GET /api/v1/hub/update/history", func(w http.ResponseWriter, r *http.Request) {
		if err := deps.Load(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		out := deps.History()
		slices.Reverse(out)
		if out == nil {
			out = []HistoryRecord{}
		}
		apierr.WriteJSON(w, struct {
			History []HistoryRecord `json:"history"`
		}{History: out})
	})
	api.HandleFunc("GET /api/v1/hub/update/layers/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := deps.Load(r.Context()); err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		item, ok := deps.LayerDetail(r.PathValue("id"))
		if !ok {
			apierr.Write(w, http.StatusNotFound, i18n.Err("http-status.not_found"))
			return
		}
		apierr.WriteJSON(w, item)
	})
}

func writeDevelopmentBackupTree(w http.ResponseWriter, r *http.Request, deps RoutesDeps, operation string, out any) {
	if err := deps.Load(r.Context()); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
		return
	}
	query, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil || len(query["path"]) > 1 {
		apierr.Write(w, http.StatusBadRequest, i18n.Err("http-status.bad_request"))
		return
	}
	if err := deps.BrowseBackup(r.Context(), operation, query.Get("path"), r.PathValue("id"), out); err != nil {
		apierr.Write(w, http.StatusConflict, err)
		return
	}
	apierr.WriteJSON(w, out)
}

func writeUpdateConflict(w http.ResponseWriter, r *http.Request, deps RoutesDeps, err error) {
	if errors.Is(err, ErrUpgradeRecovery) || errors.Is(err, ErrUpgradePreflight) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusConflict)
		apierr.WriteJSON(w, deps.View(r))
		return
	}
	apierr.Write(w, http.StatusConflict, err)
}

func writeAsyncCheck(w http.ResponseWriter, r *http.Request, deps RoutesDeps, job *CheckJob, brief bool) {
	w.Header().Set("Cache-Control", "no-store")
	if brief && !WaitForReply(r.Context(), job.done) {
		return
	}
	state := job.state(r)
	if !state.Done {
		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusAccepted)
		apierr.WriteJSON(w, state.Progress)
		return
	}
	writeCheckResult(w, r, deps, state.Err, state.View)
}

func writeCheckResult(w http.ResponseWriter, r *http.Request, deps RoutesDeps, err error, view *StatusView) {
	if err != nil && !errors.Is(err, ErrNotRelease) {
		if errors.Is(err, ErrUpgradeRecovery) {
			if view == nil {
				writeUpdateConflict(w, r, deps, err)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusConflict)
			apierr.WriteJSON(w, view)
			return
		}
		apierr.Write(w, http.StatusBadGateway, err)
		return
	}
	if view == nil {
		current := deps.View(r)
		view = &current
	}
	apierr.WriteJSON(w, view)
}

func decodeJSONBody(w http.ResponseWriter, r *http.Request, v any, limit int64) error {
	return json.NewDecoder(http.MaxBytesReader(w, r.Body, limit)).Decode(v)
}

func writeBodyErr(w http.ResponseWriter, err, bad error) {
	var tooLarge *http.MaxBytesError
	if errors.As(err, &tooLarge) {
		apierr.WriteCode(w, http.StatusRequestEntityTooLarge, proto.CodeTooLarge,
			errors.New("request body is larger than "+strconv.FormatInt(tooLarge.Limit, 10)+" bytes"))
		return
	}
	apierr.Write(w, http.StatusBadRequest, bad)
}

package cindy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/agentjson"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestCindyResumePropagatesCreateError(t *testing.T) {
	enqueueCalled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions/create":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"db locked"}`))
		case "/api/input/enqueue":
			enqueueCalled = true
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
	b.http = srv.Client()

	params, _ := json.Marshal(map[string]any{
		"cwd":    "/repo",
		"resume": "sess-1",
		"prompt": "continue task",
	})
	if _, err := b.request(t.Context(), "session.start", params); err == nil {
		t.Fatal("expected error when /api/sessions/create fails on resume, got nil")
	}
	if enqueueCalled {
		t.Fatal("must not call /api/input/enqueue after /api/sessions/create fails")
	}
	b.mu.Lock()
	gotID := b.cindyOf["sess-1"]
	b.mu.Unlock()
	if gotID != "" {
		t.Fatalf("b.cindyOf[sess-1] = %q, want empty after failed create", gotID)
	}
}

func TestCindyResumePropagatesUpdateError(t *testing.T) {
	enqueueCalled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions/update":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"session gone"}`))
		case "/api/input/enqueue":
			enqueueCalled = true
			w.WriteHeader(http.StatusOK)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
	b.http = srv.Client()
	b.cindyOf["sess-1"] = "cindy-row-1"
	b.rowByID["cindy-row-1"] = cindyDBRow{ID: "cindy-row-1", WorkingDir: "/repo", Title: "Existing"}

	params, _ := json.Marshal(map[string]any{
		"cwd":    "/repo",
		"resume": "sess-1",
		"prompt": "continue task",
	})
	if _, err := b.request(t.Context(), "session.start", params); err == nil {
		t.Fatal("expected error when /api/sessions/update fails on resume, got nil")
	}
	if enqueueCalled {
		t.Fatal("must not call /api/input/enqueue after /api/sessions/update fails")
	}
}

func TestCindyResumePropagatesEnqueueError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions/update":
			_ = json.NewEncoder(w).Encode(cindyDBRow{ID: "cindy-row-1", WorkingDir: "/repo", Title: "Existing"})
		case "/api/input/enqueue":
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"queue unavailable"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
	b.http = srv.Client()
	b.cindyOf["sess-1"] = "cindy-row-1"
	b.rowByID["cindy-row-1"] = cindyDBRow{ID: "cindy-row-1", WorkingDir: "/repo", Title: "Existing"}

	params, _ := json.Marshal(map[string]any{
		"cwd":    "/repo",
		"resume": "sess-1",
		"prompt": "must not be silently dropped",
	})
	if _, err := b.request(t.Context(), "session.start", params); err == nil {
		t.Fatal("expected error when /api/input/enqueue fails on resume, got nil")
	}
}

func TestCindyResumeAdoptsCreatedSessionID(t *testing.T) {
	var enqueuedSessionID string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions/create":
			_ = json.NewEncoder(w).Encode(cindyDBRow{
				ID:         "cindy-assigned-42",
				WorkingDir: "/repo",
				Title:      "Resumed",
			})
		case "/api/input/enqueue":
			var body struct {
				SessionID string `json:"sessionId"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			enqueuedSessionID = body.SessionID
			_ = json.NewEncoder(w).Encode(map[string]any{"turnInProgress": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
	b.http = srv.Client()

	params, _ := json.Marshal(map[string]any{
		"cwd":    "/repo",
		"resume": "sdk-session-1",
		"prompt": "hello again",
	})
	if _, err := b.request(t.Context(), "session.start", params); err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if enqueuedSessionID != "cindy-assigned-42" {
		t.Fatalf("enqueued sessionId = %q, want cindy-assigned-42", enqueuedSessionID)
	}
	b.mu.Lock()
	gotID := b.cindyOf["sdk-session-1"]
	gotRow := b.rowByID["cindy-assigned-42"]
	b.mu.Unlock()
	if gotID != "cindy-assigned-42" {
		t.Fatalf("b.cindyOf[sdk-session-1] = %q, want cindy-assigned-42", gotID)
	}
	if gotRow.ID != "cindy-assigned-42" {
		t.Fatalf("b.rowByID[cindy-assigned-42].ID = %q, want cindy-assigned-42", gotRow.ID)
	}
}

func TestCindyResumePreservesAgentTranscriptStatusAndWorktree(t *testing.T) {
	t.Run("known codex worktree resume with prompt", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/sessions/update":
				// Simulate Cindy returning a minimal update ack; cached row fields remain.
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			case "/api/input/enqueue":
				_ = json.NewEncoder(w).Encode(map[string]any{"turnInProgress": true})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
		b.http = srv.Client()
		b.cindyOf["cindy-codex-1"] = "codex-1"
		b.rowByID["codex-1"] = cindyDBRow{
			ID:           "codex-1",
			Title:        "New Maker",
			WorkingDir:   "/repo",
			ProjectDir:   "/repo",
			WorktreePath: "/wt/feat",
			AgentKind:    "codex",
		}

		params, _ := json.Marshal(map[string]any{
			"cwd":                    "/wt/feat",
			"resume":                 "cindy-codex-1",
			"prompt":                 "keep going",
			"backend_workspace_root": true,
		})
		raw, err := b.request(t.Context(), "session.start", params)
		if err != nil {
			t.Fatalf("resume worktree codex session failed: %v", err)
		}
		sess := raw.(agentjson.Object)["session"].(agentjson.Object)
		if sess["agent"] != "codex" {
			t.Fatalf("agent = %v, want codex", sess["agent"])
		}
		if sess["cwd"] != "/wt/feat" {
			t.Fatalf("cwd = %v, want /wt/feat", sess["cwd"])
		}
		if sess["title"] != "feat" {
			t.Fatalf("title = %v, want feat", sess["title"])
		}
		if sess["status"] != proto.StatusWorking {
			t.Fatalf("status = %v, want %q", sess["status"], proto.StatusWorking)
		}
		if _, hasTranscript := sess["transcript"]; hasTranscript {
			t.Fatalf("non-claude resume must not set transcript, got %v", sess["transcript"])
		}
	})

	t.Run("unknown pi resume honors launcher and workspace_id", func(t *testing.T) {
		var gotCreate map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/sessions/create" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewDecoder(r.Body).Decode(&gotCreate)
			_ = json.NewEncoder(w).Encode(cindyDBRow{
				ID:         "pi-9",
				WorkingDir: "/ws/app",
				AgentKind:  "pi",
			})
		}))
		defer srv.Close()

		b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
		b.http = srv.Client()

		params, _ := json.Marshal(map[string]any{
			"workspace_id":           "/ws/app",
			"launcher":               "cindy-pi",
			"resume":                 "cindy-pi-9",
			"backend_workspace_root": true,
		})
		raw, err := b.request(t.Context(), "session.start", params)
		if err != nil {
			t.Fatalf("resume unknown pi session failed: %v", err)
		}
		if gotCreate["agentKind"] != "pi" {
			t.Fatalf("create agentKind = %v, want pi", gotCreate["agentKind"])
		}
		sess := raw.(agentjson.Object)["session"].(agentjson.Object)
		if sess["agent"] != "pi" {
			t.Fatalf("agent = %v, want pi", sess["agent"])
		}
		if sess["status"] != proto.StatusIdle {
			t.Fatalf("status = %v, want %q", sess["status"], proto.StatusIdle)
		}
		if _, hasTranscript := sess["transcript"]; hasTranscript {
			t.Fatalf("pi resume must not set transcript, got %v", sess["transcript"])
		}
	})

	t.Run("claude uuid resume with empty cwd and blank title avoids dot", func(t *testing.T) {
		const uuid = "11111111-2222-3333-4444-555555555555"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/api/sessions/create" {
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(cindyDBRow{ID: "c-1", Title: "   "})
		}))
		defer srv.Close()

		b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
		b.http = srv.Client()

		params, _ := json.Marshal(map[string]any{"resume": uuid})
		raw, err := b.request(t.Context(), "session.start", params)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		sess := raw.(agentjson.Object)["session"].(agentjson.Object)
		if sess["title"] != "Cindy" {
			t.Fatalf("title = %v, want Cindy", sess["title"])
		}
		if sess["agent"] != "claude" {
			t.Fatalf("agent = %v, want claude", sess["agent"])
		}
		if sess["transcript"] != uuid {
			t.Fatalf("transcript = %v, want %s", sess["transcript"], uuid)
		}
	})

	t.Run("claude resume prefers valid SDKSessionID and rejects mismatched backend root", func(t *testing.T) {
		const sdkUUID = "aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee"
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/sessions/update":
				_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
		b.http = srv.Client()
		b.cindyOf["cindy-s1"] = "s1"
		b.rowByID["s1"] = cindyDBRow{
			ID:           "s1",
			WorkingDir:   "/repo",
			WorktreePath: "/wt/other",
			SDKSessionID: sdkUUID,
			AgentKind:    "claude-code",
		}

		// Mismatched worktree fails backend_workspace_root.
		badParams, _ := json.Marshal(map[string]any{
			"cwd":                    "/repo",
			"resume":                 "cindy-s1",
			"backend_workspace_root": true,
		})
		if _, err := b.request(t.Context(), "session.start", badParams); err == nil {
			t.Fatal("expected backend_workspace_root error when worktreePath disagrees with cwd")
		}

		// Empty requested dir also fails backend_workspace_root.
		emptyDirParams, _ := json.Marshal(map[string]any{
			"resume":                 "cindy-s1",
			"backend_workspace_root": true,
		})
		if _, err := b.request(t.Context(), "session.start", emptyDirParams); err == nil {
			t.Fatal("expected backend_workspace_root error when neither cwd nor workspace_id is provided")
		}

		// Matching worktree succeeds and preserves SDKSessionID transcript.
		okParams, _ := json.Marshal(map[string]any{
			"cwd":                    "/wt/other",
			"resume":                 "cindy-s1",
			"backend_workspace_root": true,
		})
		raw, err := b.request(t.Context(), "session.start", okParams)
		if err != nil {
			t.Fatalf("matching worktree resume failed: %v", err)
		}
		sess := raw.(agentjson.Object)["session"].(agentjson.Object)
		if sess["transcript"] != sdkUUID {
			t.Fatalf("transcript = %v, want %s", sess["transcript"], sdkUUID)
		}
	})

	t.Run("fresh start rejects unusable session id before enqueueing prompt", func(t *testing.T) {
		for _, tc := range []struct {
			name string
			row  cindyDBRow
		}{
			{
				name: "invalid row id",
				row:  cindyDBRow{ID: "bad id", AgentKind: "codex"},
			},
			{
				name: "leading hyphen sdk session id",
				row:  cindyDBRow{ID: "ok-1", SDKSessionID: "-abcdef1", AgentKind: "claude-code"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				enqueueCalled := false
				srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					switch r.URL.Path {
					case "/api/sessions/create":
						_ = json.NewEncoder(w).Encode(tc.row)
					case "/api/input/enqueue":
						enqueueCalled = true
						_ = json.NewEncoder(w).Encode(map[string]any{"turnInProgress": true})
					default:
						http.NotFound(w, r)
					}
				}))
				defer srv.Close()

				b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
				b.http = srv.Client()

				params, _ := json.Marshal(map[string]any{
					"launcher": "cindy-claude",
					"prompt":   "hello",
				})
				if _, err := b.request(t.Context(), "session.start", params); err == nil {
					t.Fatalf("expected error for invalid created session id (%+v), got nil", tc.row)
				}
				if enqueueCalled {
					t.Fatalf("must not call /api/input/enqueue when created session id is invalid (%+v)", tc.row)
				}
			})
		}
	})

	t.Run("fresh start fills omitted dir and agent and skips placeholder title", func(t *testing.T) {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/sessions/create":
				_ = json.NewEncoder(w).Encode(cindyDBRow{ID: "ok-1", Title: "New Maker"})
			case "/api/input/enqueue":
				_ = json.NewEncoder(w).Encode(map[string]any{"turnInProgress": true})
			default:
				http.NotFound(w, r)
			}
		}))
		defer srv.Close()

		b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
		b.http = srv.Client()

		params, _ := json.Marshal(map[string]any{
			"launcher":     "cindy-codex",
			"workspace_id": "/ws/demo",
			"prompt":       "hello",
		})
		raw, err := b.request(t.Context(), "session.start", params)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		sess := raw.(agentjson.Object)["session"].(agentjson.Object)
		if sess["session_id"] != "cindy-ok-1" {
			t.Fatalf("session_id = %v, want cindy-ok-1", sess["session_id"])
		}
		if sess["title"] != "demo" {
			t.Fatalf("title = %v, want demo", sess["title"])
		}
		if sess["cwd"] != "/ws/demo" {
			t.Fatalf("cwd = %v, want /ws/demo", sess["cwd"])
		}
		if sess["agent"] != "codex" {
			t.Fatalf("agent = %v, want codex", sess["agent"])
		}
		if sess["status"] != proto.StatusWorking {
			t.Fatalf("status = %v, want %q", sess["status"], proto.StatusWorking)
		}
	})
}

func TestRapidCindyWorkspaceRootGate(t *testing.T) {
	var (
		mu       sync.Mutex
		nextRow  cindyDBRow
		enqueued atomic.Bool
	)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/sessions/create", "/api/sessions/update":
			mu.Lock()
			row := nextRow
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(row)
		case "/api/input/enqueue":
			enqueued.Store(true)
			_ = json.NewEncoder(w).Encode(map[string]any{"turnInProgress": true})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dirPool := rapid.SampledFrom([]string{
		"",
		"   ",
		"/repo",
		"/repo/",
		"/repo/./",
		"/repo/sub/..",
		"/wt/feat",
		"/wt/feat/",
		"/wt/other",
	})

	rapid.Check(t, func(rt *rapid.T) {
		cwd := dirPool.Draw(rt, "cwd")
		workspaceID := dirPool.Draw(rt, "workspaceID")
		worktree := dirPool.Draw(rt, "worktree")
		workingDir := dirPool.Draw(rt, "workingDir")
		projectDir := dirPool.Draw(rt, "projectDir")
		isResume := rapid.Bool().Draw(rt, "isResume")
		knownResume := isResume && rapid.Bool().Draw(rt, "knownResume")

		row := cindyDBRow{
			ID:           "s-rapid",
			WorktreePath: worktree,
			WorkingDir:   workingDir,
			ProjectDir:   projectDir,
			AgentKind:    "codex",
		}
		wantDir := strings.TrimSpace(cwd)
		if wantDir == "" {
			wantDir = strings.TrimSpace(workspaceID)
		}
		gotDir := strings.TrimSpace(worktree)
		if gotDir == "" {
			gotDir = strings.TrimSpace(workingDir)
		}
		wantAllow := wantDir != "" && gotDir != "" && filepath.Clean(gotDir) == filepath.Clean(wantDir)
		if got := cindyRootMatches(row, cwd, workspaceID); got != wantAllow {
			rt.Fatalf("cindyRootMatches(%+v, %q, %q) = %v, want %v", row, cwd, workspaceID, got, wantAllow)
		}

		mu.Lock()
		nextRow = row
		mu.Unlock()
		enqueued.Store(false)

		b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
		b.http = srv.Client()
		req := map[string]any{
			"cwd":                    cwd,
			"workspace_id":           workspaceID,
			"prompt":                 "do work",
			"backend_workspace_root": true,
		}
		if isResume {
			req["resume"] = "cindy-s-rapid"
			if knownResume {
				b.cindyOf["cindy-s-rapid"] = "s-rapid"
				b.rowByID["s-rapid"] = row
			}
		}
		params, _ := json.Marshal(req)
		_, err := b.request(t.Context(), "session.start", params)
		if wantAllow {
			if err != nil {
				rt.Fatalf("expected root gate to allow (isResume=%v known=%v cwd=%q ws=%q row=%+v), got err: %v",
					isResume, knownResume, cwd, workspaceID, row, err)
			}
			if !enqueued.Load() {
				rt.Fatalf("expected allowed start to enqueue prompt")
			}
		} else {
			if err == nil {
				rt.Fatalf("expected root gate to reject (isResume=%v known=%v cwd=%q ws=%q row=%+v)",
					isResume, knownResume, cwd, workspaceID, row)
			}
			if enqueued.Load() {
				rt.Fatalf("rejected workspace root MUST NOT enqueue prompt (isResume=%v cwd=%q ws=%q row=%+v)",
					isResume, cwd, workspaceID, row)
			}
		}
	})
}

func TestCindyFetchLaunchersDefaultModelSkipsLeadingEmptyID(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/providers" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"providers": []map[string]any{
				{
					"id":        "xd",
					"connected": true,
					"agents":    []string{"claude-code"},
					"models": map[string]any{
						"claude-code": []map[string]any{
							{"id": "", "name": "Blank"},
							{"id": "   ", "name": "Spaces"},
							{"id": "claude-sonnet-4-6", "name": "Sonnet 4.6"},
							{"id": "claude-opus-4-6", "name": "Opus 4.6"},
						},
					},
				},
			},
		})
	}))
	defer srv.Close()

	b := newCindyBridge(&cindyEndpoint{BaseURL: srv.URL, Token: "tok"}, nil, nil)
	b.http = srv.Client()

	launchers := b.fetchLaunchers(t.Context())
	if len(launchers) != 1 {
		t.Fatalf("len(launchers) = %d, want 1", len(launchers))
	}
	if launchers[0]["model"] != "Sonnet 4.6" {
		t.Fatalf("default launcher model = %v, want Sonnet 4.6", launchers[0]["model"])
	}
	models := launchers[0]["models"].([]agentjson.Object)
	if len(models) != 2 {
		t.Fatalf("len(models) = %d, want 2", len(models))
	}
	if models[0]["id"] != "claude-sonnet-4-6" || models[0]["default"] != true {
		t.Fatalf("models[0] = %+v, want claude-sonnet-4-6 default=true", models[0])
	}
	if models[1]["id"] != "claude-opus-4-6" || models[1]["default"] != false {
		t.Fatalf("models[1] = %+v, want claude-opus-4-6 default=false", models[1])
	}
}

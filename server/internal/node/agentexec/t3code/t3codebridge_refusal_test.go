package t3code

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/sessionexec"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func assertDeliveredNone(t *testing.T, err error, wantCode, wantSubstr string) {
	t.Helper()
	var re *rpc.Error
	if !errors.As(err, &re) {
		t.Fatalf("err = %T (%v), want *rpc.Error with code %q", err, err, wantCode)
	}
	if re.Code != wantCode {
		t.Fatalf("code = %q, want %q (err=%v)", re.Code, wantCode, re)
	}
	if got := sessionexec.DeliveredOf(re); got != sessionexec.DeliveredNone {
		t.Fatalf("delivered = %q, want %q (code=%q data=%s)", got, sessionexec.DeliveredNone, re.Code, string(re.Data))
	}
	if !sessionexec.ConfirmedNotDelivered(err) {
		t.Fatalf("ConfirmedNotDelivered(%v) = false, want true", err)
	}
	if wantSubstr != "" && !strings.Contains(re.Message, wantSubstr) {
		t.Fatalf("message = %q, want substring %q", re.Message, wantSubstr)
	}
}

func assertNotDeliveredNone(t *testing.T, err error) {
	t.Helper()
	if err == nil {
		t.Fatal("err = nil, want non-nil uncertain error")
	}
	if sessionexec.ConfirmedNotDelivered(err) {
		t.Fatalf("ConfirmedNotDelivered(%v) = true, want false for uncertain failure", err)
	}
	var re *rpc.Error
	if errors.As(err, &re) && sessionexec.DeliveredOf(re) == sessionexec.DeliveredNone {
		t.Fatalf("delivered = none on uncertain failure: %v (data=%s)", re, string(re.Data))
	}
}

// Every pre-dispatch refusal the T3 Code bridge returns before anything is sent to T3 Code must carry
// {"delivered":"none"} so task-workspace launch receipts and session delivery tracking know nothing ran (#42397).
func TestT3CodeRefusalsMarkDeliveredNone(t *testing.T) {
	ctx := context.Background()

	t.Run("outside projects on startThread and openWaiting", func(t *testing.T) {
		f := newFakeT3Code(t)
		useFakeT3Code(t, f)
		b := t3codeTestBridge(t, f)

		for _, prompt := range []string{"go", ""} {
			raw, _ := json.Marshal(map[string]any{"cwd": "/not/a/t3/project", "prompt": prompt})
			_, err := b.request(ctx, "session.start", raw)
			assertDeliveredNone(t, err, "unsupported", "不在 T3 Code 的项目里")
		}
	})

	t.Run("linked worktree unsupported on older server", func(t *testing.T) {
		mainRoot, wtRoot := initGitRepoWithWorktree(t)
		f := newFakeT3Code(t)
		f.noWorkspaceStrategy = true
		f.projects = []map[string]any{{"id": "proj-main", "title": "Main", "workspaceRoot": mainRoot}}
		useFakeT3Code(t, f)
		b := t3codeTestBridge(t, f)

		for _, prompt := range []string{"go", ""} {
			raw, _ := json.Marshal(map[string]any{"cwd": wtRoot, "prompt": prompt})
			_, err := b.request(ctx, "session.start", raw)
			assertDeliveredNone(t, err, "unsupported", "workspaceStrategy")
		}
	})

	t.Run("unknown resume thread", func(t *testing.T) {
		f := newFakeT3Code(t)
		useFakeT3Code(t, f)
		b := t3codeTestBridge(t, f)

		raw, _ := json.Marshal(map[string]any{"cwd": "/code/demo", "resume": "t3code-missing", "prompt": "hi"})
		_, err := b.request(ctx, "session.start", raw)
		assertDeliveredNone(t, err, "unsupported", "只能接着 T3 Code 里还在的线程")
	})

	t.Run("permission mode unknown or provider only broader", func(t *testing.T) {
		f := newFakeT3Code(t)
		useFakeT3Code(t, f)
		f.providers = t3codeFakeProviders()
		f.providers[0]["runtimeModes"] = []string{"full-access"}
		b := t3codeTestBridge(t, f)

		raw, _ := json.Marshal(map[string]any{"cwd": "/code/demo", "launcher": "claude", "permission_mode": "dontAsk", "prompt": "go"})
		_, err := b.request(ctx, "session.start", raw)
		assertDeliveredNone(t, err, "unsupported", "dontAsk")

		raw, _ = json.Marshal(map[string]any{"cwd": "/code/demo", "launcher": "codex", "permission_mode": proto.ModeDefault, "prompt": "go"})
		_, err = b.request(ctx, "session.start", raw)
		assertDeliveredNone(t, err, "unsupported", "full-access")
	})

	t.Run("launcher kind missing: no provider or provider lists no models", func(t *testing.T) {
		f := newFakeT3Code(t)
		useFakeT3Code(t, f)
		b := t3codeTestBridge(t, f)

		raw, _ := json.Marshal(map[string]any{"cwd": "/code/demo", "launcher": "agy", "prompt": "go"})
		_, err := b.request(ctx, "session.start", raw)
		assertDeliveredNone(t, err, proto.CodeLauncherKindMissing, "agy")

		f.mu.Lock()
		f.providers = t3codeFakeProviders()
		f.providers[0]["models"] = []map[string]any{}
		f.mu.Unlock()
		raw, _ = json.Marshal(map[string]any{"cwd": "/code/demo", "launcher": "codex", "prompt": "go"})
		_, err = b.request(ctx, "session.start", raw)
		assertDeliveredNone(t, err, proto.CodeLauncherKindMissing, "没有列出可用的模型")
	})

	t.Run("image input unsupported on session.start and session.send", func(t *testing.T) {
		b := newT3CodeBridge(nil, nil, t.Logf)
		heic := []map[string]any{{"mime": "image/heic", "data": base64.StdEncoding.EncodeToString([]byte("....ftypheic"))}}
		for _, method := range []string{"session.start", "session.send"} {
			raw, _ := json.Marshal(map[string]any{"session_id": "t3code-thr-1", "cwd": "/code/demo", "prompt": "see", "text": "see", "images": heic})
			_, err := b.request(ctx, method, raw)
			assertDeliveredNone(t, err, "image_input_unsupported", "PNG, JPEG, GIF and WebP")
		}
	})

	t.Run("session gone and unknown methods on request and waitingRequest", func(t *testing.T) {
		f := newFakeT3Code(t)
		useFakeT3Code(t, f)
		b := t3codeTestBridge(t, f)

		raw, _ := json.Marshal(map[string]any{"session_id": "t3code-gone", "text": "hi"})
		_, err := b.request(ctx, "session.send", raw)
		assertDeliveredNone(t, err, "session_gone", "已经不在 T3 Code 里了")

		b.mu.Lock()
		b.threadOf["t3code-thr-1"] = "thr-1"
		b.mu.Unlock()
		raw, _ = json.Marshal(map[string]any{"session_id": "t3code-thr-1"})
		_, err = b.request(ctx, "session.bogus", raw)
		assertDeliveredNone(t, err, "unsupported", "session.bogus")

		res, err := b.openWaiting(ctx, "/code/demo", t3codeAsked{})
		if err != nil {
			t.Fatalf("openWaiting: %v", err)
		}
		sid := res.(map[string]any)["session"].(map[string]any)["session_id"].(string)
		raw, _ = json.Marshal(map[string]any{"session_id": sid})
		_, err = b.request(ctx, "session.bogus", raw)
		assertDeliveredNone(t, err, "unsupported", "session.bogus")

		// Waiting session closed before firstMessage runs.
		_, err = b.firstMessage(ctx, "t3code-new-closed", "hi", nil, false)
		assertDeliveredNone(t, err, "session_gone", "已经不在 T3 Code 里了")
	})

	t.Run("interrupt, close and rename refused without full-access sign-in", func(t *testing.T) {
		f := newFakeT3Code(t)
		f.noPairing = true
		h := startBridgeHost(t, f, nil)
		waitFor(t, "T3 Code threads listed", func() bool { return h.sessions()["t3code-thr-1"].SessionID != "" })

		_, err := h.call(t, "session.interrupt", map[string]any{"session_id": "t3code-thr-1"})
		assertDeliveredNone(t, err, "unsupported", "停下它")

		_, err = h.call(t, "session.close", map[string]any{"session_id": "t3code-thr-1"})
		assertDeliveredNone(t, err, "unsupported", "归档它")

		_, err = h.call(t, "session.rename", map[string]any{"session_id": "t3code-thr-1", "title": "New Title"})
		assertDeliveredNone(t, err, "unsupported", "改名")
	})

	t.Run("launchInMode and launchPictures refused without full-access sign-in or on escalation denial", func(t *testing.T) {
		f := newFakeT3Code(t)
		f.noPairing = true
		useFakeT3Code(t, f)
		b := t3codeTestBridge(t, f)

		// launchInMode above approval-required (full-access sign-in fails before t3_thread_launch).
		raw, _ := json.Marshal(map[string]any{
			"cwd":             "/code/demo",
			"launcher":        "codex",
			"permission_mode": proto.ModeBypass,
			"prompt":          "go",
		})
		_, err := b.request(ctx, "session.start", raw)
		assertDeliveredNone(t, err, "unsupported", "无法为这次启动获取 T3 Code 的完整权限")

		// launchPictures (full-access sign-in fails before attachment upload or t3_thread_launch).
		png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nred"))
		raw, _ = json.Marshal(map[string]any{
			"cwd":      "/code/demo",
			"launcher": "codex",
			"prompt":   "look",
			"images":   []map[string]any{{"mime": "image/png", "data": png}},
		})
		_, err = b.request(ctx, "session.start", raw)
		assertDeliveredNone(t, err, "unsupported", "无法为这次启动获取 T3 Code 的完整权限")

		// sendPictures (full-access sign-in fails before t3_thread_send_attachments).
		b.mu.Lock()
		b.threadOf["t3code-thr-1"] = "thr-1"
		b.mu.Unlock()
		raw, _ = json.Marshal(map[string]any{
			"session_id": "t3code-thr-1",
			"text":       "look",
			"images":     []map[string]any{{"mime": "image/png", "data": png}},
		})
		_, err = b.request(ctx, "session.send", raw)
		assertDeliveredNone(t, err, "unsupported", "发送图片")

		// Escalation denial from t3_thread_launch on approval-required bridge session.
		interceptT3ThreadLaunch(t, f, func(w http.ResponseWriter, id json.RawMessage) {
			writeT3Failure(w, id, "runtime_mode_escalation_denied", "caller ceiling too low")
		})

		raw, _ = json.Marshal(map[string]any{
			"cwd":             "/code/demo",
			"launcher":        "claude",
			"permission_mode": proto.ModeDefault,
			"prompt":          "go",
		})
		_, err = b.request(ctx, "session.start", raw)
		assertDeliveredNone(t, err, "unsupported", "无法为这次启动获取 T3 Code 的完整权限")

		f.mu.Lock()
		defer f.mu.Unlock()
		if len(f.launches) != 0 || len(f.launched) != 0 || len(f.starts) != 0 || len(f.pictured) != 0 {
			t.Fatalf("unexpected dispatches on sign-in/escalation refusal: launches=%q launched=%q starts=%q pictured=%q",
				f.launches, f.launched, f.starts, f.pictured)
		}
	})

	t.Run("CLI launch refused when t3 binary is missing", func(t *testing.T) {
		f := newFakeT3Code(t)
		useFakeT3Code(t, f)
		origRun := Run
		Run = func(ctx context.Context, stdin string, args ...string) ([]byte, error) {
			if len(args) >= 2 && args[0] == "thread" && args[1] == "start" {
				return nil, errT3CodeNoCLI
			}
			return origRun(ctx, stdin, args...)
		}
		t.Cleanup(func() { Run = origRun })

		b := t3codeTestBridge(t, f)
		raw, _ := json.Marshal(map[string]any{"cwd": "/code/demo", "prompt": "go"})
		_, err := b.request(ctx, "session.start", raw)
		assertDeliveredNone(t, err, "unsupported", "找不到 t3 命令行")
	})

	t.Run("t3_thread_launch validation and capability refusals mark delivered none across launchInMode and launchPictures", func(t *testing.T) {
		png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nred"))
		paths := []struct {
			name   string
			params map[string]any
		}{
			{
				name: "launchInMode approval-required",
				params: map[string]any{
					"cwd":             "/code/demo",
					"launcher":        "claude",
					"permission_mode": proto.ModeDefault,
					"prompt":          "go",
				},
			},
			{
				name: "launchInMode full-access",
				params: map[string]any{
					"cwd":             "/code/demo",
					"launcher":        "codex",
					"permission_mode": proto.ModeBypass,
					"prompt":          "go",
				},
			},
			{
				name: "launchPictures",
				params: map[string]any{
					"cwd":      "/code/demo",
					"launcher": "codex",
					"prompt":   "look",
					"images":   []map[string]any{{"mime": "image/png", "data": png}},
				},
			},
		}

		refusals := []struct {
			name       string
			wantCode   string
			wantSubstr string
			respond    func(w http.ResponseWriter, id json.RawMessage)
		}{
			{
				name:       "structured invalid_request",
				wantCode:   "bad_request",
				wantSubstr: "Provider does not offer runtime mode full-access.",
				respond: func(w http.ResponseWriter, id json.RawMessage) {
					writeT3Failure(w, id, "invalid_request", "Provider does not offer runtime mode full-access.")
				},
			},
			{
				name:       "structured capability_denied",
				wantCode:   "unsupported",
				wantSubstr: "Caller cannot launch threads.",
				respond: func(w http.ResponseWriter, id json.RawMessage) {
					writeT3Failure(w, id, "capability_denied", "Caller cannot launch threads.")
				},
			},
			{
				name:       "structured model_unavailable",
				wantCode:   "bad_request",
				wantSubstr: "Model gpt-99 is not advertised by provider codex.",
				respond: func(w http.ResponseWriter, id json.RawMessage) {
					writeT3Failure(w, id, "model_unavailable", "Model gpt-99 is not advertised by provider codex.")
				},
			},
			{
				name:       "structured provider_unavailable",
				wantCode:   "bad_request",
				wantSubstr: "Provider codex is disabled.",
				respond: func(w http.ResponseWriter, id json.RawMessage) {
					writeT3Failure(w, id, "provider_unavailable", "Provider codex is disabled.")
				},
			},
			{
				name:       "JSON-RPC -32602 invalid params",
				wantCode:   "bad_request",
				wantSubstr: `Invalid params: unknown argument "workspaceStrategy"`,
				respond: func(w http.ResponseWriter, id json.RawMessage) {
					writeJSON(w, map[string]any{
						"jsonrpc": "2.0",
						"id":      id,
						"error":   map[string]any{"code": -32602, "message": `Invalid params: unknown argument "workspaceStrategy"`},
					})
				},
			},
			{
				name:       "JSON-RPC -32601 method not found",
				wantCode:   "unsupported",
				wantSubstr: "Method not found: t3_thread_launch",
				respond: func(w http.ResponseWriter, id json.RawMessage) {
					writeJSON(w, map[string]any{
						"jsonrpc": "2.0",
						"id":      id,
						"error":   map[string]any{"code": -32601, "message": "Method not found: t3_thread_launch"},
					})
				},
			},
		}

		for _, lp := range paths {
			for _, tc := range refusals {
				t.Run(lp.name+"/"+tc.name, func(t *testing.T) {
					f := newFakeT3Code(t)
					useFakeT3Code(t, f)
					b := t3codeTestBridge(t, f)

					interceptT3ThreadLaunch(t, f, tc.respond)

					raw, _ := json.Marshal(lp.params)
					_, err := b.request(ctx, "session.start", raw)
					assertDeliveredNone(t, err, tc.wantCode, tc.wantSubstr)

					f.mu.Lock()
					defer f.mu.Unlock()
					if len(f.launches) != 0 || len(f.launched) != 0 || len(f.starts) != 0 {
						t.Fatalf("unexpected launch recorded on refusal: launches=%q launched=%q starts=%q", f.launches, f.launched, f.starts)
					}
					if lp.name == "launchPictures" && len(f.discarded) != 1 {
						t.Fatalf("discarded pending uploads = %q, want 1", f.discarded)
					}
				})
			}
		}
	})
}

func interceptT3ThreadLaunch(t *testing.T, f *fakeT3Code, respond func(w http.ResponseWriter, id json.RawMessage)) {
	t.Helper()
	f.mu.Lock()
	orig := f.threadLaunchHandler
	f.threadLaunchHandler = func(w http.ResponseWriter, id json.RawMessage, _ map[string]any, _ bool) bool {
		respond(w, id)
		return true
	}
	f.mu.Unlock()
	t.Cleanup(func() {
		f.mu.Lock()
		f.threadLaunchHandler = orig
		f.mu.Unlock()
	})
}

// Failures after an outbound launch/send dispatch has already been attempted remain uncertain so callers
// never treat an unknown external side effect as confirmed non-delivery.
func TestT3CodeUncertainFailuresDoNotMarkDeliveredNone(t *testing.T) {
	ctx := context.Background()

	t.Run("CLI thread start error stays uncertain", func(t *testing.T) {
		f := newFakeT3Code(t)
		useFakeT3Code(t, f)
		origRun := Run
		Run = func(ctx context.Context, stdin string, args ...string) ([]byte, error) {
			if len(args) >= 2 && args[0] == "thread" && args[1] == "start" {
				return nil, errors.New("exit status 1: connection reset after dispatch")
			}
			return origRun(ctx, stdin, args...)
		}
		t.Cleanup(func() { Run = origRun })

		b := t3codeTestBridge(t, f)
		raw, _ := json.Marshal(map[string]any{"cwd": "/code/demo", "prompt": "go"})
		_, err := b.request(ctx, "session.start", raw)
		assertNotDeliveredNone(t, err)
	})

	t.Run("MCP t3_thread_launch uncertain failures stay without delivered none across launchInMode and launchPictures", func(t *testing.T) {
		png := base64.StdEncoding.EncodeToString([]byte("\x89PNG\r\n\x1a\nred"))
		paths := []struct {
			name   string
			params map[string]any
		}{
			{
				name: "launchInMode",
				params: map[string]any{
					"cwd":             "/code/demo",
					"launcher":        "claude",
					"permission_mode": proto.ModeDefault,
					"prompt":          "go",
				},
			},
			{
				name: "launchPictures",
				params: map[string]any{
					"cwd":      "/code/demo",
					"launcher": "codex",
					"prompt":   "look",
					"images":   []map[string]any{{"mime": "image/png", "data": png}},
				},
			},
		}

		uncertainCases := []struct {
			name    string
			respond func(w http.ResponseWriter, id json.RawMessage)
		}{
			{
				name: "orchestration_error",
				respond: func(w http.ResponseWriter, id json.RawMessage) {
					writeT3Failure(w, id, "orchestration_error", "durable projection timed out after create-thread")
				},
			},
			{
				name: "HTTP 500",
				respond: func(w http.ResponseWriter, _ json.RawMessage) {
					w.WriteHeader(http.StatusInternalServerError)
				},
			},
			{
				name: "network EOF disconnect",
				respond: func(w http.ResponseWriter, _ json.RawMessage) {
					if hj, ok := w.(http.Hijacker); ok {
						if conn, _, err := hj.Hijack(); err == nil {
							_ = conn.Close()
							return
						}
					}
					panic(http.ErrAbortHandler)
				},
			},
			{
				name: "unknown structured tool error",
				respond: func(w http.ResponseWriter, id json.RawMessage) {
					writeT3Failure(w, id, "some_future_error", "unexpected server state")
				},
			},
			{
				name: "uncoded plain-text tool error",
				respond: func(w http.ResponseWriter, id json.RawMessage) {
					writeT3Result(w, id, map[string]any{
						"isError": true,
						"content": []map[string]any{{"type": "text", "text": "unexpected failure without structured code"}},
					})
				},
			},
			{
				name: "JSON-RPC -32603 internal error",
				respond: func(w http.ResponseWriter, id json.RawMessage) {
					writeJSON(w, map[string]any{
						"jsonrpc": "2.0",
						"id":      id,
						"error":   map[string]any{"code": -32603, "message": "Internal error"},
					})
				},
			},
		}

		for _, lp := range paths {
			for _, tc := range uncertainCases {
				t.Run(lp.name+"/"+tc.name, func(t *testing.T) {
					f := newFakeT3Code(t)
					useFakeT3Code(t, f)
					b := t3codeTestBridge(t, f)

					interceptT3ThreadLaunch(t, f, tc.respond)

					raw, _ := json.Marshal(lp.params)
					_, err := b.request(ctx, "session.start", raw)
					assertNotDeliveredNone(t, err)
				})
			}
		}
	})

	t.Run("send_now_in_doubt keeps delivered unknown", func(t *testing.T) {
		err := t3codeSendNowInDoubt("queue state unknown")
		assertNotDeliveredNone(t, err)
		var re *rpc.Error
		if !errors.As(err, &re) || sessionexec.DeliveredOf(re) != sessionexec.DeliveredUnknown {
			t.Fatalf("t3codeSendNowInDoubt = %v, want delivered=%q", err, sessionexec.DeliveredUnknown)
		}
	})
}

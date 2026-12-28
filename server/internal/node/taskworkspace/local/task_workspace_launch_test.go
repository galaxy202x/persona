package local

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/proto"
	repository "github.com/nwverse/persona/server/internal/repositorywire"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/taskworkspace"
)

type launchRefusalHost struct {
	testHost
	startSession func(ctx context.Context, params json.RawMessage) (*proto.Session, any, error)
}

func (launchRefusalHost) DesktopLauncher(string) bool { return false }
func (launchRefusalHost) Sessions(context.Context) []proto.Session {
	return nil
}
func (launchRefusalHost) LaunchStopped(context.Context, string, string, bool, bool) bool {
	return false
}
func (launchRefusalHost) StartFailed(err error) bool {
	var re *rpc.Error
	if !errors.As(err, &re) || len(re.Data) == 0 {
		return false
	}
	var d struct {
		Delivered string `json:"delivered"`
		Pane      string `json:"pane"`
		KeptUntil string `json:"kept_until"`
	}
	if json.Unmarshal(re.Data, &d) != nil || d.Delivered != "none" {
		return false
	}
	return d.Pane == "" && d.KeptUntil == ""
}
func (h launchRefusalHost) StartSession(ctx context.Context, params json.RawMessage) (*proto.Session, any, error) {
	return h.startSession(ctx, params)
}

func deliveredNoneRefusal(code, message string) error {
	b, _ := json.Marshal(map[string]any{"delivered": "none"})
	return &rpc.Error{Code: code, Message: message, Data: b}
}

func prepareAcquiredLaunchWorkspace(t *testing.T, host launchRefusalHost) (*Service, taskworkspace.Request) {
	t.Helper()
	home := workspaceTemp(t)
	remote := workspaceRemote(t, "main")
	plan := workspacePlan(t, home, repository.LayoutContainer, remote)
	svc := New(&State{}, home, filepath.Join(home, ".persona"), nil, false, host)
	req := taskworkspace.Request{
		WorkspaceID:  "ws_t3_refusal",
		OperationID:  "op_t3_refusal",
		UseID:        "launch_t3_refusal",
		TaskDispatch: true,
		Plan:         plan,
	}
	raw, err := json.Marshal(req)
	if err != nil {
		t.Fatal(err)
	}
	res, err := svc.Execute(t.Context(), "prepare", raw, nil)
	if err != nil {
		t.Fatalf("prepare: %v", err)
	}
	rec := res.(taskworkspace.Record)
	if rec.State != "ready" || rec.Error != nil {
		t.Fatalf("prepare state=%q err=%v", rec.State, rec.Error)
	}
	res, err = svc.Execute(t.Context(), "acquire", raw, nil)
	if err != nil {
		t.Fatalf("acquire: %v", err)
	}
	rec = res.(taskworkspace.Record)
	if rec.Error != nil {
		t.Fatalf("acquire err=%v", rec.Error)
	}
	return svc, req
}

// A T3 Code pre-dispatch refusal carrying delivered:"none" must clear the Launch receipt written by
// BeforeDispatch, return the actionable rpc.Error directly instead of task_workspace_operation_unknown
// or generic engine_start_failed, and allow a subsequent retry or release without hitting worktree_in_use (#42397).
func TestTaskWorkspaceLaunchClearsReceiptAndPreservesRefusal(t *testing.T) {
	cases := []struct {
		name    string
		code    string
		message string
	}{
		{
			name:    "bad_request launch validation refusal",
			code:    "bad_request",
			message: "t3_thread_launch: Provider does not offer runtime mode full-access.",
		},
		{
			name:    "first message refused by Codex, and its session put away",
			code:    "codex_refused",
			message: "Codex did not take the first message: rejected. The unused session was put away; it is safe to start again.",
		},
		{
			name:    "unsupported project or mode refusal",
			code:    "unsupported",
			message: "unsupported: 这个文件夹不在 T3 Code 的项目里，先在 T3 Code 里把它加成项目",
		},
		{
			name:    "unsupported image input refusal",
			code:    "image_input_unsupported",
			message: "T3 Code takes PNG, JPEG, GIF and WebP pictures, not image/heic",
		},
		{
			name:    "missing launcher provider refusal",
			code:    proto.CodeLauncherKindMissing,
			message: "T3 Code 里没有能跑 agy 的可用 provider（没开、没装或没登录），这条消息没有发出。",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			const expectedID = "0e000000-0000-4000-8000-000000000101"
			const startedID = "t3code-thr-retry-ok"

			var svc *Service
			var req taskworkspace.Request
			attempts := 0
			h := launchRefusalHost{
				startSession: func(ctx context.Context, _ json.RawMessage) (*proto.Session, any, error) {
					attempts++
					b := LaunchFrom(ctx)
					if b == nil {
						t.Fatal("missing Launch in context")
					}
					if err := b.BeforeDispatch(expectedID); err != nil {
						return nil, nil, err
					}
					if attempts == 1 {
						return nil, nil, deliveredNoneRefusal(tc.code, tc.message)
					}
					s := &proto.Session{
						SessionID: startedID,
						Cwd:       req.Plan.RootPath,
						Status:    proto.StatusWorking,
					}
					return s, sessionReply{Session: s}, nil
				},
			}
			svc, req = prepareAcquiredLaunchWorkspace(t, h)
			rawReq, _ := json.Marshal(req)
			startParams, _ := json.Marshal(map[string]any{
				"cwd":        req.Plan.RootPath,
				"session_id": expectedID,
			})

			// 1. First attempt refuses before dispatch: error is preserved (not operation_unknown or engine_start_failed).
			out, err := svc.Execute(t.Context(), devicewire.MethodStartBackendSession, rawReq, startParams)
			var re *rpc.Error
			if !errors.As(err, &re) {
				t.Fatalf("first start: out=%#v err=%v, want preserved *rpc.Error", out, err)
			}
			if re.Code != tc.code || re.Message != tc.message {
				t.Fatalf("preserved refusal = (%q, %q), want (%q, %q)", re.Code, re.Message, tc.code, tc.message)
			}

			// 2. receipt.json Launch entry was cleared so the workspace is not permanently locked.
			inspectRes, err := svc.Execute(t.Context(), "inspect", rawReq, nil)
			if err != nil {
				t.Fatalf("inspect: %v", err)
			}
			if rec := inspectRes.(taskworkspace.Record); rec.Launch != nil {
				t.Fatalf("receipt kept Launch after delivered:none refusal: %+v", rec.Launch)
			}

			// 3. Releasing the failed launch use succeeds without worktree_in_use, and a fresh retry use can start.
			releaseRes, err := svc.Execute(t.Context(), "release", rawReq, nil)
			if err != nil {
				t.Fatalf("release: %v", err)
			}
			if rec := releaseRes.(taskworkspace.Record); rec.Error != nil {
				t.Fatalf("release after refusal blocked: %+v", rec.Error)
			}

			retryReq := req
			retryReq.UseID = "launch_t3_retry"
			rawRetry, _ := json.Marshal(retryReq)
			acqRes, err := svc.Execute(t.Context(), "acquire", rawRetry, nil)
			if err != nil {
				t.Fatalf("retry acquire: %v", err)
			}
			if rec := acqRes.(taskworkspace.Record); rec.Error != nil {
				t.Fatalf("retry acquire blocked: %+v", rec.Error)
			}

			out, err = svc.Execute(t.Context(), devicewire.MethodStartBackendSession, rawRetry, startParams)
			if err != nil {
				t.Fatalf("retry start failed: %v", err)
			}
			reply, ok := out.(sessionReply)
			if !ok || reply.Session == nil || reply.Session.SessionID != startedID {
				t.Fatalf("retry start reply = %#v, want session %q", out, startedID)
			}
		})
	}
}

// Verify fail-closed behavior for uncertain errors (no delivered:"none") and generic fallback for
// non-preserved delivered:"none" errors.
func TestTaskWorkspaceLaunchUncertainAndNonPreservedRefusals(t *testing.T) {
	t.Run("error without delivered:none stays fail-closed with operation_unknown and retains Launch", func(t *testing.T) {
		const expectedID = "0e000000-0000-4000-8000-000000000102"
		h := launchRefusalHost{
			startSession: func(ctx context.Context, _ json.RawMessage) (*proto.Session, any, error) {
				if err := LaunchFrom(ctx).BeforeDispatch(expectedID); err != nil {
					return nil, nil, err
				}
				return nil, nil, &rpc.Error{Code: "unsupported", Message: "missing delivered marker"}
			},
		}
		svc, req := prepareAcquiredLaunchWorkspace(t, h)
		rawReq, _ := json.Marshal(req)
		startParams, _ := json.Marshal(map[string]any{"cwd": req.Plan.RootPath, "session_id": expectedID})

		out, err := svc.Execute(t.Context(), devicewire.MethodStartBackendSession, rawReq, startParams)
		if err != nil {
			t.Fatalf("unexpected transport error: %v", err)
		}
		rec, ok := out.(taskworkspace.Record)
		if !ok || rec.Error == nil || rec.Error.Code != "operation_unknown" {
			t.Fatalf("out = %#v, want Record with operation_unknown", out)
		}
		if !strings.Contains(rec.Error.Reason, "missing delivered marker") {
			t.Fatalf("reason = %q, want cause preserved", rec.Error.Reason)
		}

		// Launch receipt remains recorded and blocks release with worktree_in_use until stopped.
		releaseRes, err := svc.Execute(t.Context(), "release", rawReq, nil)
		if err != nil {
			t.Fatalf("release: %v", err)
		}
		relRec := releaseRes.(taskworkspace.Record)
		if relRec.Error == nil || relRec.Error.Code != "worktree_in_use" {
			t.Fatalf("release after uncertain error = %+v, want worktree_in_use", relRec.Error)
		}
	})

	t.Run("non-preserved delivered:none refusal clears Launch and returns engine_start_failed", func(t *testing.T) {
		const expectedID = "0e000000-0000-4000-8000-000000000103"
		h := launchRefusalHost{
			startSession: func(ctx context.Context, _ json.RawMessage) (*proto.Session, any, error) {
				if err := LaunchFrom(ctx).BeforeDispatch(expectedID); err != nil {
					return nil, nil, err
				}
				return nil, nil, deliveredNoneRefusal("some_other_refusal", "internal refusal")
			},
		}
		svc, req := prepareAcquiredLaunchWorkspace(t, h)
		rawReq, _ := json.Marshal(req)
		startParams, _ := json.Marshal(map[string]any{"cwd": req.Plan.RootPath, "session_id": expectedID})

		out, err := svc.Execute(t.Context(), devicewire.MethodStartBackendSession, rawReq, startParams)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		rec, ok := out.(taskworkspace.Record)
		if !ok || rec.Error == nil || rec.Error.Code != "engine_start_failed" {
			t.Fatalf("out = %#v, want Record with engine_start_failed", out)
		}
		inspectRes, err := svc.Execute(t.Context(), "inspect", rawReq, nil)
		if err != nil {
			t.Fatalf("inspect: %v", err)
		}
		if inspectRes.(taskworkspace.Record).Launch != nil {
			t.Fatalf("receipt kept Launch after delivered:none refusal")
		}
	})
}

type listingHost struct {
	testHost
	row proto.Session
}

func (h listingHost) Sessions(context.Context) []proto.Session { return []proto.Session{h.row} }

func TestObservedForReadonlyStart(t *testing.T) {
	const root, id = "/src/app", "0e000000-0000-4000-8000-000000000101"
	for mode, answers := range map[string]bool{"": true, proto.ModeDefault: true, proto.ModePlan: true, "readonly": true, "read-only": true,
		proto.ModeBypass: false, "acceptEdits": false, "auto": false, "unheard of": false} {
		h := listingHost{row: proto.Session{SessionID: id, Cwd: root, Status: proto.StatusIdle, PermissionMode: mode}}
		e := &Executor{n: &Service{host: h}}
		e.journal.Plan.RootPath, e.journal.Launch = root, &taskworkspace.Launch{SessionID: id}
		if got := e.observedFor(t.Context(), true) != nil; got != answers {
			t.Errorf("mode %q answers a read-only start: %v, want %v", mode, got, answers)
		}
		if e.observedFor(t.Context(), false) == nil {
			t.Errorf("mode %q does not answer an ordinary start", mode)
		}
	}
}

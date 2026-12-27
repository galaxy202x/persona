//go:build !windows

package agytranscripttest_test

import (
	"context"
	"encoding/json"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestManagedAgyProfileEnrichmentSubagentStopAndCompactionRecovery(t *testing.T) {
	home := newAgyFixtureHome(t, ".gemini/antigravity-cli")
	dir := home.dir
	profileDir := filepath.Join(dir, "profiles", "work", ".gemini", "antigravity-cli")

	const (
		rtID     = "agy-work"
		conv     = "11111111-2222-4333-8444-555555555591"
		subConv  = "22222222-3333-4444-8555-666666666692"
		sid      = rtID + "-" + conv
		wrapRT   = "agy-wrap"
		wrapConv = "44444444-5555-4666-8777-888888888894"
		wrapSID  = "agywrap-" + wrapConv
		remConv  = "33333333-4444-4555-8666-777777777793"
		remSID   = "agy-remote-" + remConv
	)

	// Write transcript and background log ONLY under the managed profile data dir (not default agyDir).
	logsDir := filepath.Join(profileDir, "brain", conv, ".system_generated", "logs")
	tasksDir := filepath.Join(profileDir, "brain", conv, ".system_generated", "tasks")
	if err := os.MkdirAll(logsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tasksDir, 0o700); err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(tasksDir, "task-1.log")
	if err := os.WriteFile(logPath, []byte("watching\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Also write a matching transcript under default agyDir for the remote session to prove remote runtimes stay isolated.
	remLogsDir := filepath.Join(home.agyDir, "brain", remConv, ".system_generated", "logs")
	if err := os.MkdirAll(remLogsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	ts := func(sec int) string { return at.Add(time.Duration(sec) * time.Second).Format(time.RFC3339) }

	transcriptPath := filepath.Join(logsDir, "transcript.jsonl")
	initialLines := []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Check build"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"DONE","created_at":"` + ts(1) + `","tool_calls":[{"name":"run_command","args":{"CommandLine":"make watch","IsDaemon":true}},{"name":"invoke_subagent","args":{"Role":"Helper","TypeName":"self"}}]}`,
		`{"step_index":2,"type":"GENERIC","source":"MODEL","status":"RUNNING","created_at":"` + ts(2) + `","content":"Tool is running as a background task with task id: ` + conv + `/task-1\nTask logs are available at: file://` + logPath + `"}`,
		`{"step_index":3,"type":"GENERIC","source":"MODEL","status":"DONE","created_at":"` + ts(3) + `","content":"Subagent started with conversation_id: ` + subConv + `"}`,
		`{"step_index":4,"type":"PLANNER_RESPONSE","source":"MODEL","status":"RUNNING","created_at":"` + ts(4) + `","tool_calls":[{"name":"run_command","args":{"CommandLine":"go test ./..."}}]}`,
	}
	if err := os.WriteFile(transcriptPath, []byte(strings.Join(initialLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	wrapDir := filepath.Join(dir, "profiles", "wrap", ".gemini", "antigravity-cli")
	wrapLogsDir := filepath.Join(wrapDir, "brain", wrapConv, ".system_generated", "logs")
	if err := os.MkdirAll(wrapLogsDir, 0o700); err != nil {
		t.Fatal(err)
	}
	wrapTranscriptPath := filepath.Join(wrapLogsDir, "transcript.jsonl")
	wrapLines := []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Check wrap"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"RUNNING","created_at":"` + ts(1) + `","tool_calls":[{"name":"run_command","args":{"CommandLine":"go version"}}]}`,
	}
	if err := os.WriteFile(wrapTranscriptPath, []byte(strings.Join(wrapLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	remTranscriptPath := filepath.Join(remLogsDir, "transcript.jsonl")
	remLines := []string{
		`{"step_index":0,"type":"USER_INPUT","source":"USER_EXPLICIT","status":"DONE","created_at":"` + ts(0) + `","content":"Remote ping"}`,
		`{"step_index":1,"type":"PLANNER_RESPONSE","source":"MODEL","status":"RUNNING","created_at":"` + ts(1) + `","tool_calls":[{"name":"run_command","args":{"CommandLine":"remote check"}}]}`,
	}
	if err := os.WriteFile(remTranscriptPath, []byte(strings.Join(remLines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	var mu sync.Mutex
	recoveries := map[string]string{}

	cfg := node.LocalConfig{
		DataDir:     dir,
		AttachPath:  filepath.Join(dir, "attach.sock"),
		HookPath:    filepath.Join(dir, "node.sock"),
		RuntimePath: filepath.Join(dir, "runtime.sock"),
	}
	f := startNodeRPC(t, nodeRPCOptions{
		peerName:    "managed-profile-manager",
		callTimeout: 15 * time.Second,
		onRequest: func(_ context.Context, method string, _ json.RawMessage) (any, error) {
			if method == "state.load" {
				return map[string]any{
					"sessions": map[string]any{
						sid: map[string]any{
							"launcher": "agy-work",
							"cwd":      dir,
							"is_main":  true,
						},
						wrapSID: map[string]any{
							"launcher": "agy-wrap",
							"cwd":      dir,
							"is_main":  true,
						},
						remSID: map[string]any{
							"launcher":     "agy-remote",
							"cwd":          dir,
							"is_main":      true,
							"remote_agent": true,
						},
					},
				}, nil
			}
			return struct{}{}, nil
		},
		onEvent: func(method string, raw json.RawMessage) {
			if method != "state.put" {
				return
			}
			var p struct {
				SessionID string `json:"session_id"`
				State     struct {
					RecoveryPending string `json:"recovery_pending"`
				} `json:"state"`
			}
			if json.Unmarshal(raw, &p) == nil && p.State.RecoveryPending != "" {
				mu.Lock()
				recoveries[p.SessionID] = p.State.RecoveryPending
				mu.Unlock()
			}
		},
		serve: func(ctx context.Context, host *node.Node, device net.Conn) error {
			return node.ServeStandalone(ctx, host, cfg, device, device)
		},
	})

	dialFakeRuntime(t, cfg.RuntimePath, "managed-agy-work",
		map[string]any{
			"runtime":  rtID,
			"agent":    "agy",
			"data_dir": profileDir,
			"caps":     map[string]any{"send": true},
		},
		[]any{
			map[string]any{
				"session_id":         sid,
				"agent":              "agy",
				"source_instance_id": rtID,
				"cwd":                dir,
				"status":             "working",
				"acp_active":         false,
				"updated_at":         ts(4),
				"background": []map[string]any{
					{"id": conv + "/task-1", "kind": "shell", "command": "make watch"},
				},
			},
		},
		nil,
	)

	dialFakeRuntime(t, cfg.RuntimePath, "custom-prefix-agy-wrap",
		map[string]any{
			"runtime":  wrapRT,
			"agent":    "agy",
			"data_dir": wrapDir,
			"caps":     map[string]any{"send": true},
		},
		[]any{
			map[string]any{
				"session_id":         wrapSID,
				"agent":              "agy",
				"source_instance_id": wrapRT,
				"cwd":                dir,
				"status":             "working",
				"acp_active":         false,
				"updated_at":         ts(1),
			},
		},
		nil,
	)

	dialFakeRuntime(t, cfg.RuntimePath, "remote-agy",
		map[string]any{
			"runtime": "agy-remote",
			"agent":   "agy",
			"caps":    map[string]any{"send": true, "remote_agent": true},
		},
		[]any{
			map[string]any{
				"session_id":         remSID,
				"agent":              "agy",
				"source_instance_id": "agy-remote",
				"cwd":                dir,
				"status":             "working",
				"updated_at":         ts(1),
			},
		},
		nil,
	)

	listSessions := func() map[string]proto.Session {
		t.Helper()
		var out struct {
			Sessions []proto.Session `json:"sessions"`
		}
		if err := f.call("sessions.list", struct{}{}, &out); err != nil {
			t.Fatalf("sessions.list: %v", err)
		}
		byID := make(map[string]proto.Session, len(out.Sessions))
		for _, s := range out.Sessions {
			byID[s.SessionID] = s
		}
		return byID
	}

	// First list: establishes compaction baseline and enriches the managed profile session.
	rows := listSessions()
	managed, ok := rows[sid]
	if !ok {
		t.Fatalf("managed session %q missing from sessions.list", sid)
	}
	if managed.Activity == "" {
		t.Fatalf("managed profile session missing transcript-derived activity overlay: %+v", managed)
	}
	if len(managed.Background) != 1 || managed.Background[0].OutputFile != logPath {
		t.Fatalf("managed profile background log = %+v, want OutputFile %q", managed.Background, logPath)
	}
	if len(managed.Subagents) != 1 || managed.Subagents[0].Running {
		t.Fatalf("managed profile subagents = %+v, want 1 stopped (Running=false) subagent", managed.Subagents)
	}
	if wrap, ok := rows[wrapSID]; !ok || wrap.Activity == "" {
		t.Fatalf("custom-prefix profile session missing transcript-derived activity overlay: %+v", wrap)
	}
	if rem, ok := rows[remSID]; ok && rem.Activity != "" {
		t.Fatalf("remote agy session unexpectedly received local transcript activity: %+v", rem)
	}

	// Append a native CHECKPOINT step to all transcripts and trigger another sessions.list.
	checkpointLine := `{"step_index":5,"type":"CHECKPOINT","status":"DONE","created_at":"` + ts(10) + `"}` + "\n"
	if err := os.WriteFile(transcriptPath, []byte(strings.Join(initialLines, "\n")+"\n"+checkpointLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wrapTranscriptPath, []byte(strings.Join(wrapLines, "\n")+"\n"+checkpointLine), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(remTranscriptPath, []byte(strings.Join(remLines, "\n")+"\n"+checkpointLine), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = listSessions()

	pollUntil(t, 3*time.Second, "managed and custom-prefix profile compaction recovery persisted", func() bool {
		mu.Lock()
		defer mu.Unlock()
		return recoveries[sid] != "" && recoveries[wrapSID] != ""
	})
	mu.Lock()
	remRec := recoveries[remSID]
	mu.Unlock()
	if remRec != "" {
		t.Fatalf("remote agy session unexpectedly triggered local compaction recovery: %q", remRec)
	}
}

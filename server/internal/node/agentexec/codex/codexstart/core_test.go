package codexstart_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexstart"
)

func TestPlanArgsWireFields(t *testing.T) {
	ports := codexstart.NewPorts(
		func(string) int { return 0 },
		func(string) (string, bool) { return "", false },
	)
	argv := []string{"codex", "--model", "gpt-test", "--sandbox", "read-only", "-a", "untrusted"}
	plan := codexstart.PlanArgs(argv, "/work", codexstart.NewExecution("", "", ""), ports)
	if !plan.OK() {
		t.Fatal("plan should be ok")
	}
	fields := map[string]any{}
	for _, f := range plan.WireFields() {
		fields[f.Key()] = f.Value()
	}
	if fields["cwd"] != "/work" || fields["model"] != "gpt-test" {
		t.Fatalf("unexpected fields: %#v", fields)
	}
	if fields["sandbox"] != "read-only" || fields["approvalPolicy"] != "untrusted" {
		t.Fatalf("permission fields missing: %#v", fields)
	}
}

// Legacy hubs can send the UI placeholder before the node chooses the shared-daemon route.
func TestPlanArgsDefaultPlaceholder(t *testing.T) {
	ports := codexstart.NewPorts(func(string) int { return 0 }, func(string) (string, bool) { return "", false })
	for _, tc := range []struct {
		argv []string
		want string
	}{
		{[]string{"codex"}, ""},
		{[]string{"codex", "--model", "default"}, ""},
		{[]string{"codex", "--model=default"}, ""},
		{[]string{"codex", "-m", "default"}, ""},
		{[]string{"codex", "--model", "configured-model"}, "configured-model"},
	} {
		for _, model := range []string{"", "default"} {
			plan, got := codexstart.PlanArgs(codexstart.WithoutDefaultModel(tc.argv), "/workspace", codexstart.NewExecution(model, "high", ""), ports), ""
			for _, f := range plan.WireFields() {
				if f.Key() == "model" {
					got, _ = f.Value().(string)
				}
			}
			if !plan.OK() || got != tc.want {
				t.Fatalf("shared-daemon model: argv=%v model=%q fields=%v", tc.argv, model, plan.WireFields())
			}
		}
	}
}

func TestApprovalPolicyMatches(t *testing.T) {
	if !codexstart.ApprovalPolicyMatches(json.RawMessage(`"on-request"`), "on-request") {
		t.Fatal("compact equal policies should match")
	}
	if codexstart.ApprovalPolicyMatches(json.RawMessage(`"never"`), "on-request") {
		t.Fatal("different policies must not match")
	}
}

func TestParseReply(t *testing.T) {
	line := []byte(`{"id":7,"result":{"ok":true}}`)
	r, ok := codexstart.ParseReply(line, 7)
	if !ok || r.IsError() {
		t.Fatalf("expected success reply, ok=%v err=%v", ok, r.IsError())
	}
	var got struct {
		OK bool `json:"ok"`
	}
	if err := r.DecodeResult(&got); err != nil || !got.OK {
		t.Fatalf("decode result: %v %#v", err, got)
	}
	if _, ok := codexstart.ParseReply(line, 8); ok {
		t.Fatal("reply to another id must not match")
	}
	errLine := []byte(`{"id":9,"error":{"code":-32601,"message":"method not found"}}`)
	r, ok = codexstart.ParseReply(errLine, 9)
	if !ok || !r.IsError() || r.Code() != -32601 || !strings.Contains(r.Message(), "method") {
		t.Fatalf("expected error reply, ok=%v %+v", ok, r)
	}
}

func TestComposeSeedEnv(t *testing.T) {
	base := []string{"PATH=/usr/bin", "CODEX_HOME=/old", "KEEP=1"}
	extra := []string{"CODEX_HOME=/new", "FOO=bar"}
	env := codexstart.ComposeSeedEnv(base, extra, "/home/codex")
	joined := strings.Join(env, "\n")
	if strings.Contains(joined, "CODEX_HOME=/old") || strings.Contains(joined, "CODEX_HOME=/new") {
		t.Fatalf("old/extra CODEX_HOME must be cleared: %v", env)
	}
	if !contains(env, "CODEX_HOME=/home/codex") || !contains(env, "FOO=bar") || !contains(env, "KEEP=1") {
		t.Fatalf("missing expected entries: %v", env)
	}
}

func contains(env []string, want string) bool {
	for _, kv := range env {
		if kv == want {
			return true
		}
	}
	return false
}

func TestSlug(t *testing.T) {
	for title, want := range map[string]string{"Hello, World!": "hello-world", "   !!!   ": "chat", "Fix the CSV export!": "fix-the-csv-export",
		"修复 CSV 导出的编码": "csv", "整理周报": "chat", strings.Repeat("abcdefghij ", 6): "abcdefghij-abcdefghij-abcdefghij"} {
		if got := codexstart.Slug(title); got != want {
			t.Errorf("Slug(%q) = %q, want %q", title, got, want)
		}
	}
}

func TestOnRemoteRecognizesRemoteAndAuthTokenEnvFlags(t *testing.T) {
	for _, argv := range [][]string{
		{"codex", "--remote", "ws://example.invalid"},
		{"codex", "--remote=ws://example.invalid"},
		{"codex", "--remote-auth-token-env", "MY_TOKEN"},
		{"codex", "--remote-auth-token-env=MY_TOKEN"},
	} {
		if !codexstart.OnRemote(argv) {
			t.Errorf("OnRemote(%q) = false, want true", argv)
		}
	}
	for _, argv := range [][]string{
		{"codex", "-m", "example-model"},
		{"codex", "--", "--remote", "ws://example.invalid"},
		{"codex", "--", "--remote-auth-token-env=MY_TOKEN"},
	} {
		if codexstart.OnRemote(argv) {
			t.Errorf("OnRemote(%q) = true, want false", argv)
		}
	}
}

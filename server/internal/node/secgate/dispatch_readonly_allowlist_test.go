package secgate

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestMatchDispatchReadonlyPrefix(t *testing.T) {
	prefixes := [][]string{{"demo-cli", "catalog", "list"}, {"opsctl"}, {"demo-cli", "show", ".env"}, {"demo-cli", "dump", "--write"}}
	for _, tc := range []struct {
		line    string
		matched bool
		allowed bool
	}{
		{"demo-cli catalog list", true, true},
		{"demo-cli catalog list --filter=ready", true, true},
		{"opsctl", true, true},
		{"opsctl describe", true, true},
		{"demo-cli catalog", false, false},
		{"demo-cli catalogue list", false, false},
		{"demo-cli catalog list-all", false, false},
		{"Demo-cli catalog list", false, false},
		{"./demo-cli catalog list", false, false},
		{"demo-cli show .env", true, false},
		{"demo-cli dump --write", true, false},
	} {
		t.Run(tc.line, func(t *testing.T) {
			words := strings.Fields(tc.line)
			if matched, allowed := MatchDispatchReadonlyPrefix(prefixes, words[0], words[1:]); matched != tc.matched || allowed != tc.allowed {
				t.Errorf("matched=%v allowed=%v, want %v %v", matched, allowed, tc.matched, tc.allowed)
			}
		})
	}
	if matched, allowed := MatchDispatchReadonlyPrefix(nil, "demo-cli", []string{"catalog", "list"}); matched || allowed {
		t.Fatal("empty allowlist matched a command")
	}
}

func TestMatchDispatchReadonlyPrefixHardening(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cmd     string
		args    []string
		matched bool
		allowed bool
	}{
		{
			name:    "built-in yct-developer review allowed",
			cmd:     "yct-developer",
			args:    []string{"review", "--format", "json"},
			matched: true,
			allowed: true,
		},
		{
			name:    "absolute PATH binary basename normalized",
			cmd:     "/abs/path/to/yct-developer",
			args:    []string{"review", "--output", "json"},
			matched: true,
			allowed: true,
		},
		{
			name:    "relative path still rejected",
			cmd:     "./yct-developer",
			args:    []string{"review"},
			matched: false,
			allowed: false,
		},
		{
			name:    "dirty traversal absolute path rejected",
			cmd:     "/abs/path/../yct-developer",
			args:    []string{"review"},
			matched: false,
			allowed: false,
		},
		{
			name:    "yct-developer write flags blocked",
			cmd:     "/abs/path/to/yct-developer",
			args:    []string{"review", "--findings-out", "/tmp/findings.json"},
			matched: true,
			allowed: false,
		},
		{
			name:    "topology-out blocked",
			cmd:     "yct-developer",
			args:    []string{"review", "--topology-out=/tmp/topo.json"},
			matched: true,
			allowed: false,
		},
		{
			name:    "topology-review-out blocked",
			cmd:     "yct-developer",
			args:    []string{"review", "--topology-review-out", "out.md"},
			matched: true,
			allowed: false,
		},
		{
			name:    "pair-out blocked",
			cmd:     "yct-developer",
			args:    []string{"review", "--pair-out", "pair.json"},
			matched: true,
			allowed: false,
		},
		{
			name:    "report-out blocked",
			cmd:     "yct-developer",
			args:    []string{"review", "--report-out=rep.md"},
			matched: true,
			allowed: false,
		},
		{
			name:    "arbitrary --out-custom blocked",
			cmd:     "yct-developer",
			args:    []string{"review", "--out-custom=file"},
			matched: true,
			allowed: false,
		},
		{
			name:    "benign env prefix unwrapped for normalized abs binary",
			cmd:     "env",
			args:    []string{"LANG=C", "YCT_DEVELOPER_BIN=/abs/path/to/yct-developer", "/abs/path/to/yct-developer", "review"},
			matched: true,
			allowed: true,
		},
		{
			name:    "dangerous env LD_PRELOAD denied",
			cmd:     "env",
			args:    []string{"LD_PRELOAD=/tmp/hook.so", "yct-developer", "review"},
			matched: true,
			allowed: false,
		},
		{
			name:    "env flag -i denied",
			cmd:     "env",
			args:    []string{"-i", "yct-developer", "review"},
			matched: true,
			allowed: false,
		},
		{
			name:    "env protected path value denied",
			cmd:     "env",
			args:    []string{"CFG=.env", "yct-developer", "review"},
			matched: true,
			allowed: false,
		},
		{
			name:    "post with required flags allowed",
			cmd:     "post",
			args:    []string{"--skip-exec", "--no-state", "check"},
			matched: true,
			allowed: true,
		},
		{
			name:    "post missing --no-state denied",
			cmd:     "post",
			args:    []string{"--skip-exec", "check"},
			matched: true,
			allowed: false,
		},
		{
			name:    "post required flags after -- not counted",
			cmd:     "post",
			args:    []string{"--", "--skip-exec", "--no-state"},
			matched: true,
			allowed: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if matched, allowed := MatchDispatchReadonlyPrefix(nil, tc.cmd, tc.args); matched != tc.matched || allowed != tc.allowed {
				t.Errorf("MatchDispatchReadonlyPrefix(nil, %q, %v) = (%v, %v), want (%v, %v)", tc.cmd, tc.args, matched, allowed, tc.matched, tc.allowed)
			}
		})
	}
}

func TestEvaluateReadonlyBashDispatchAbsPathAndEnvUnwrap(t *testing.T) {
	cwd := t.TempDir()
	ext := func(cmd string, args []string, _ string) (bool, bool) {
		return MatchDispatchReadonlyPolicy(proto.CommandGatePolicy{}, cmd, args)
	}
	for _, tc := range []struct {
		command string
		allowed bool
	}{
		{"yct-developer review", true},
		{"/abs/path/to/yct-developer review --format=json", true},
		{"env LANG=C YCT_DEVELOPER_BIN=/abs/path/to/yct-developer /abs/path/to/yct-developer review", true},
		{"post --skip-exec --no-state", true},
		{"post --skip-exec", false},
		{"./yct-developer review", false},
		{"/abs/path/to/yct-developer review --findings-out /tmp/f.json", false},
		{"env LD_PRELOAD=/tmp/bad.so yct-developer review", false},
		{"/usr/bin/rm -rf /", false},
	} {
		t.Run(tc.command, func(t *testing.T) {
			raw, _ := json.Marshal(map[string]string{"command": tc.command})
			v := Evaluate("Bash", raw, cwd, ext)
			if v.Allowed != tc.allowed {
				t.Errorf("Evaluate(%q) allowed=%v (code=%s subject=%s), want %v", tc.command, v.Allowed, v.Code, v.Subject, tc.allowed)
			}
		})
	}
}

func TestMatchDispatchReadonlyPrefixChecksArguments(t *testing.T) {
	prefixes := [][]string{{"demo-cli", "list"}}
	for _, tc := range []struct {
		args    string
		allowed bool
	}{
		{"-o json", true}, {"-o yaml", true}, {"-o table", true}, {"-o wide", true}, {"-o text", true},
		{"--output json", true}, {"--output=yaml", true}, {"-o=table", true}, {"-owide", true}, {"-votext", true},
		{"--format json --filter=ready", true}, {"--config=config/public.json", true},
		{"-o", false}, {"-o result.json", false}, {"-o result", false}, {"-o./result", false},
		{"--output=results/out", false}, {"--output ./out", false}, {"--output=", false}, {"--output=jso", false},
		{"-i", false}, {"-i.bak", false}, {"-vi", false}, {"--in-place=false", false},
		{"--write", false}, {"--out=report", false}, {"--output-file out", false}, {"--output-f=out", false},
		{"--out-file=out", false}, {"--output-path out", false}, {"-Oout", false}, {"-vO out", false},
		{".ssh/config", false}, {"--file=.aws/credentials", false}, {".persona/data", false},
		{"--config=hub.json", false}, {".lark-cli/profile", false}, {"id_rsa", false}, {"id_ed25519", false},
		{"/proc/1/environ", false}, {"file:///proc/1/environ", false}, {"--file=%2Eenv", false}, {"--file=work/.ENV.local", false},
		{"file://localhost/proc/1/environ", false}, {"-f.ssh/keys", false}, {".envrc", false},
		{"--config=private/*.json", false},
	} {
		t.Run(tc.args, func(t *testing.T) {
			args := append([]string{"list"}, strings.Fields(tc.args)...)
			if matched, allowed := MatchDispatchReadonlyPrefix(prefixes, "demo-cli", args); !matched || allowed != tc.allowed {
				t.Errorf("matched=%v allowed=%v, want true %v", matched, allowed, tc.allowed)
			}
		})
	}
}

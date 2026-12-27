package herdr

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

type stubReadonlyCodexDeps struct {
	stubVisitorBuildDeps
	readonlyFlags func(Launch) string
}

func (d stubReadonlyCodexDeps) CodexLauncher(spec Launch, q func(string) string) string {
	prefix := ""
	if d.readonlyFlags != nil {
		prefix = d.readonlyFlags(spec)
	}
	return prefix + q(spec.Launcher)
}

func TestCodexBackfillModeAndAgentResumeReadonlyFlags(t *testing.T) {
	const sid = "50000000-0000-4000-8000-000000000001"

	if got := BackfillMode("codex", proto.ModePlan, false, false, true, nil); got != proto.ModePlan {
		t.Fatalf("BackfillMode(codex, plan) = %q, want %q", got, proto.ModePlan)
	}
	if got := BackfillMode("codex", proto.ModeBypass, false, false, true, nil); got != "" {
		t.Fatalf("BackfillMode(codex, bypass) = %q, want empty", got)
	}

	deps := stubReadonlyCodexDeps{
		readonlyFlags: func(spec Launch) string {
			if !spec.Visitor && (spec.Mode == proto.ModePlan || spec.DispatchReadonly) {
				return "--readonly-reports "
			}
			return ""
		},
	}

	for _, tc := range []struct {
		name     string
		spec     Launch
		wantFlag bool
	}{
		{"plan mode", Launch{Agent: "codex", Launcher: "codex", Mode: proto.ModePlan}, true},
		{"dispatch readonly", Launch{Agent: "codex", Launcher: "codex", DispatchReadonly: true}, true},
		{"visitor omitted", Launch{Agent: "codex", Launcher: "codex", Mode: proto.ModePlan, Visitor: true}, false},
		{"normal writable", Launch{Agent: "codex", Launcher: "codex"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argv, ok := AgentResumeArgv(deps, tc.spec, sid)
			if !ok || len(argv) != 2 {
				t.Fatalf("AgentResumeArgv = (%q, %v)", argv, ok)
			}
			hasFlag := strings.Contains(argv[1], "codex-start --herdr-resume --readonly-reports codex resume "+sid)
			if hasFlag != tc.wantFlag {
				t.Fatalf("argv = %q, has --readonly-reports = %v, want %v", argv[1], hasFlag, tc.wantFlag)
			}
		})
	}
}

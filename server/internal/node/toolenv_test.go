package node

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestWithStartToolEnvIsolation(t *testing.T) {
	ctx := withStartToolEnv(context.Background(), map[string]string{
		"YCT_DEVELOPER_BIN": "/opt/tools/v2/yct-developer",
		"EXTRA_OPT":         "fast",
	})
	envList := startShellEnvAt(ctx, "", t.TempDir())
	if !slices.Contains(envList, "YCT_DEVELOPER_BIN=/opt/tools/v2/yct-developer") {
		t.Fatalf("startShellEnvAt missing YCT_DEVELOPER_BIN: %v", envList)
	}
	if !slices.Contains(envList, "EXTRA_OPT=fast") {
		t.Fatalf("startShellEnvAt missing EXTRA_OPT: %v", envList)
	}

	posix := withToolEnvCommand("claude --session-id s1", startToolEnvFrom(ctx), shellQuote, "/bin/zsh")
	wantPOSIX := "export EXTRA_OPT=" + shellQuote("fast") + " YCT_DEVELOPER_BIN=" + shellQuote("/opt/tools/v2/yct-developer") + " && "
	if !strings.HasPrefix(posix, wantPOSIX) {
		t.Fatalf("unexpected POSIX tool_env command: %q (want prefix %q)", posix, wantPOSIX)
	}

	fish := withToolEnvCommand("claude --session-id s1", startToolEnvFrom(ctx), shellQuote, "/opt/homebrew/bin/fish")
	wantFish := "set -gx EXTRA_OPT " + shellQuote("fast") + "; set -gx YCT_DEVELOPER_BIN " + shellQuote("/opt/tools/v2/yct-developer") + "; "
	if !strings.HasPrefix(fish, wantFish) {
		t.Fatalf("unexpected fish tool_env command: %q (want prefix %q)", fish, wantFish)
	}
}

package node

import (
	"context"
	"maps"
	"path/filepath"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

type startToolEnvKey struct{}

// withStartToolEnv attaches sanitized per-task tool environment overrides to ctx for session start and pane launch.
func withStartToolEnv(ctx context.Context, env map[string]string) context.Context {
	if len(env) == 0 {
		return ctx
	}
	return context.WithValue(ctx, startToolEnvKey{}, maps.Clone(env))
}

func startToolEnvFrom(ctx context.Context) map[string]string {
	if ctx == nil {
		return nil
	}
	env, _ := ctx.Value(startToolEnvKey{}).(map[string]string)
	return env
}

// withToolEnvCommand exports sanitized per-task env overrides (e.g. YCT_DEVELOPER_BIN) onto cmd for POSIX, fish, or
// PowerShell panes without mutating global host configuration.
func withToolEnvCommand(cmd string, env map[string]string, q func(string) string, shells ...string) string {
	if len(env) == 0 {
		return cmd
	}
	keys := make([]string, 0, len(env))
	for k := range env {
		if proto.ValidToolEnvName(k) {
			keys = append(keys, k)
		}
	}
	if len(keys) == 0 {
		return cmd
	}
	sort.Strings(keys)
	if powerShellPane(shells...) {
		out := cmd
		for i := len(keys) - 1; i >= 0; i-- {
			k := keys[i]
			out = localEnvironment(k, env[k], out)
		}
		return out
	}
	if !takesAssign(shells...) {
		return cmd
	}
	fish := false
	for _, s := range shells {
		if strings.TrimPrefix(filepath.Base(s), "-") == "fish" {
			fish = true
			break
		}
	}
	var prefix strings.Builder
	if fish {
		for _, k := range keys {
			prefix.WriteString("set -gx ")
			prefix.WriteString(k)
			prefix.WriteByte(' ')
			prefix.WriteString(q(env[k]))
			prefix.WriteString("; ")
		}
		return prefix.String() + cmd
	}
	prefix.WriteString("export")
	for _, k := range keys {
		prefix.WriteByte(' ')
		prefix.WriteString(k)
		prefix.WriteByte('=')
		prefix.WriteString(q(env[k]))
	}
	prefix.WriteString(" && ")
	return prefix.String() + cmd
}

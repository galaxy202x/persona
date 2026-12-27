package tuisubmit

import "strings"

// EnvWithoutTMUX is env without the marks of a surrounding tmux.
func EnvWithoutTMUX(env []string) []string {
	out := env[:0:0]
	for _, kv := range env {
		if !strings.HasPrefix(kv, "TMUX=") && !strings.HasPrefix(kv, "TMUX_PANE=") {
			out = append(out, kv)
		}
	}
	return out
}

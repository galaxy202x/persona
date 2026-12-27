//go:build !windows && !darwin

package nodeupdate

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/osproc"
)

// processStart is pid's start time as ps reports it, to the second: the portable identity of a process instance.
func processStart(pid int) (string, error) {
	// HiShell ps lacks lstart. Use the same kernel start ticks as the watchdog.
	if osproc.IsHarmonyOS() {
		if start := osproc.Identify(pid).Start; start != "" {
			return start, nil
		}
		return "", fmt.Errorf("cannot read process start for pid %d", pid)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "ps", "-p", fmt.Sprint(pid), "-o", "lstart=")
	cmd.Env = append(os.Environ(), "LC_ALL=C", "TZ=UTC")
	out, err := cmd.Output()
	return strings.TrimSpace(string(out)), err
}

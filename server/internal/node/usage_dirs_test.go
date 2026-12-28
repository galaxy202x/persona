package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/proto"
)

// usageTempRootsAre makes roots (and their physical paths) the temporary folders while the test runs: t.TempDir is in
// the system's own, so a test of anything else says there are none.
func usageTempRootsAre(t *testing.T, roots ...string) {
	t.Helper()
	old := usageledger.TempRoots
	var all []string
	for _, r := range roots {
		all = append(all, r, realPath(r))
	}
	usageledger.TempRoots = func() []string { return all }
	t.Cleanup(func() { usageledger.TempRoots = old })
}

func usageMkdir(t *testing.T, parts ...string) string {
	t.Helper()
	p := filepath.Join(parts...)
	if err := os.MkdirAll(p, 0o755); err != nil {
		t.Fatal(err)
	}
	return p
}

// The meter asks the manager whether it keeps directories: one that does gets each bucket's start directory (where
// the transcript's head says the session started, never where a later line cd'd); an older one, buckets as before.
func TestUsageMeterAsksTheManager(t *testing.T) {
	for _, keeps := range []bool{true, false} {
		n, reports := usageStartupNodeDirs(t, keeps)
		cfg := os.Getenv("CLAUDE_CONFIG_DIR")
		project := filepath.Join(cfg, "projects", "fixture")
		n.home = filepath.Join(filepath.VolumeName(os.TempDir()), "/home/tester") // absolute (Windows: on a drive), outside the fixture's temporary folder; only the transcript is read
		start := filepath.Join(n.home, "code", "shop")
		now := time.Now().UTC()
		body := `{"type":"user","cwd":` + string(mustJSON(start)) + `,"timestamp":"` + now.Format(time.RFC3339Nano) + `","message":{"content":"hi"}}` + "\n" +
			`{"type":"user","cwd":"/tmp/elsewhere","timestamp":"` + now.Format(time.RFC3339Nano) + `"}` + "\n" +
			claudeReply(now, "r1", "fixture-model", 1, 0, 0, 2)
		if err := os.WriteFile(filepath.Join(project, "fixture-session.jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		ready := make(chan struct{})
		close(ready)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); n.meterUsage(ctx, ready) }()
		select {
		case p := <-reports:
			var report struct {
				Params struct {
					Buckets []proto.UsageBucket `json:"buckets"`
				} `json:"params"`
			}
			if err := json.Unmarshal(p, &report); err != nil || len(report.Params.Buckets) == 0 {
				t.Fatalf("report %s, %v", p, err)
			}
			for _, b := range report.Params.Buckets {
				if want := map[bool]string{true: "~/code/shop", false: ""}[keeps]; b.Dir != want {
					t.Errorf("keeps=%v: bucket %+v, want dir %q", keeps, b, want)
				}
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("keeps=%v: no report", keeps)
		}
		if keeps != (n.usageDirs.get() != nil) {
			t.Errorf("keeps=%v: resolver %v", keeps, n.usageDirs.get())
		}
		cancel()
		<-done
		if n.usageDirs.get() != nil {
			t.Error("the resolver outlived its connection")
		}
	}
}

// A manager that takes temporary folders (temp_dirs) gets a session that started in one by its path, which the node
// resolves in the background (TestResolveUsageDirTemp); an older one gets :temp, as before (#16827).
func TestUsageMeterTempDirs(t *testing.T) {
	for _, temps := range []bool{true, false} {
		n, reports := usageStartupNodeFeatures(t, true, temps)
		project := filepath.Join(os.Getenv("CLAUDE_CONFIG_DIR"), "projects", "fixture")
		n.home = "/home/tester"
		lane := filepath.Join(t.TempDir(), "app-lane-x") // in the system's temporary folder
		now := time.Now().UTC()
		body := `{"type":"user","cwd":` + string(mustJSON(lane)) + `,"timestamp":"` + now.Format(time.RFC3339Nano) + `","message":{"content":"hi"}}` + "\n" +
			claudeReply(now, "r1", "fixture-model", 1, 0, 0, 2)
		if err := os.WriteFile(filepath.Join(project, "fixture-session.jsonl"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		ready := make(chan struct{})
		close(ready)
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); n.meterUsage(ctx, ready) }()
		want := map[bool]string{true: filepath.Clean(lane), false: proto.UsageDirTemp}[temps]
		select {
		case p := <-reports:
			var report struct {
				Params struct {
					Buckets []proto.UsageBucket `json:"buckets"`
				} `json:"params"`
			}
			if err := json.Unmarshal(p, &report); err != nil || len(report.Params.Buckets) == 0 {
				t.Fatalf("report %s, %v", p, err)
			}
			for _, b := range report.Params.Buckets {
				if b.Dir != want {
					t.Errorf("temps=%v: bucket %+v, want dir %q", temps, b, want)
				}
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("temps=%v: no report", temps)
		}
		dirs := n.usageDirs.get()
		dirs.Mu.Lock()
		asked := dirs.Asked[want]
		dirs.Mu.Unlock()
		if dirs.Temps != temps || asked != temps { // a token is never resolved
			t.Errorf("temps=%v: resolver temps %v, asked to resolve %v", temps, dirs.Temps, asked)
		}
		cancel()
		<-done
	}
}

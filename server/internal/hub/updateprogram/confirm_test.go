package updateprogram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hubedge"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/updatelayers"
)

// confirmingHub is the Hub around a real coordinator that confirms an update.
type confirmingHub struct {
	Activity // only NodeConnection is asked while confirming
	Notifier
	nodes    map[string]NodeConnection
	settings map[string][]byte
	readErr  error
	config   HubConfig
	build    update.Build
	slot     *hubedge.Slot
	child    hubedge.ChildProbationTracker
	logs     []string
	u        coordinator
}

func newConfirmingHub(t *testing.T, build update.Build) *confirmingHub {
	t.Helper()
	root := t.TempDir()
	t.Setenv("PERSONA_HOME", root)
	t.Setenv("PERSONA_NODE_BINARIES", filepath.Join(root, "nodes"))
	h := &confirmingHub{nodes: map[string]NodeConnection{}, settings: map[string][]byte{}, build: build}
	h.config.Dir = root
	h.u.Connect(HubPorts{
		Activity: h, Notifier: h, Store: func() SettingsStore { return h }, Config: func() HubConfig { return h.config },
		Version: func() string { return h.build.Version }, Build: func() update.Build { return h.build },
		Logf: func(format string, args ...any) { h.logs = append(h.logs, fmt.Sprintf(format, args...)) },
		Lang: func() i18n.Lang { return i18n.En }, Slot: func() *hubedge.Slot { return h.slot },
		Source: func() Source { return Source{} }, SelfUpdates: func() bool { return true },
		Layers:      func() ([]updatelayers.ManagerInput, []updatelayers.NodeInput) { return nil, nil },
		ChildFailed: h.child.WakeIf,
		ChildStep: func(gen int64, deadline time.Time, dbOK bool) (bool, string) {
			return h.child.EvaluateConfirmStep(time.Now(), gen, deadline, dbOK, false, false)
		},
		Process:  func(time.Time) ProcessView { return ProcessView{} },
		NodesDue: func(bool) {},
	})
	h.u.Notify = func(string, string) {}
	h.u.SetConfirmed(false)
	return h
}

func (h *confirmingHub) Broadcast(StatusView) {}

func (h *confirmingHub) NodeConnection(id string) (NodeConnection, bool) {
	n, ok := h.nodes[id]
	return n, ok
}

func (h *confirmingHub) Setting(_ context.Context, key string, out any) (bool, error) {
	if h.readErr != nil || h.settings[key] == nil {
		return false, h.readErr
	}
	return true, json.Unmarshal(h.settings[key], out)
}

func (h *confirmingHub) PutSetting(_ context.Context, key string, v any) (err error) {
	h.settings[key], err = json.Marshal(v)
	return err
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestConfirmByConnectionKind(t *testing.T) {
	const deadline = 2 * time.Minute
	for _, tc := range []struct {
		name                                    string
		online                                  []string
		wait                                    time.Duration
		late, blocked                           []string
		development, databaseDown, childPending bool
	}{
		{name: "all back", online: []string{"desk", "link"}, wait: 0},
		{name: "removed", online: []string{"desk", "removed"}, wait: 0},
		{name: "late SSH peer", online: []string{"remote", "ssh"}, wait: deadline, late: []string{"remote"}},
		{name: "late peers in two groups", online: []string{"laptop", "remote", "link", "ssh"}, wait: deadline,
			late: []string{"laptop", "remote"}, development: true},
		{name: "none back", online: []string{"remote", "away"}, wait: deadline, blocked: []string{"remote", "away"}},
		{name: "only computer", online: []string{"away"}, wait: deadline, blocked: []string{"away"}},
		{name: "no Link peer from before the update", online: []string{"desk", "ssh", "remote", "laptop", "away"}, wait: deadline,
			blocked: []string{"laptop", "away"}, development: true},
		{name: "database unavailable", online: []string{"link", "away"}, wait: deadline, databaseDown: true},
		{name: "built-in manager unavailable", online: []string{"link", "away"}, wait: hubedge.DefaultChildHandoverConfirmWait, childPending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				build := update.Build{Number: 202612281200, Version: "new", Channel: update.Release}
				var candidate *update.DevelopmentCandidate
				if tc.development {
					build.Commit = strings.Repeat("a", 40)
					build.Version = fmt.Sprintf("web-dev-%s-%d", build.Commit[:12], build.Number)
					candidate = &update.DevelopmentCandidate{Commit: build.Commit}
				}
				h := newConfirmingHub(t, build)
				u := &h.u
				for _, n := range []NodeConnection{{"desk", "local", true}, {"ssh", "ssh", true}, {"remote", "ssh", false},
					{"link", "link", true}, {"laptop", "link", false}, {"away", "link", false}} {
					h.nodes[n.id] = n
				}
				if tc.databaseDown {
					h.readErr = errors.New("database down")
				}
				if tc.childPending {
					t.Setenv(assistantwire.EnvHotHandover, "on")
					t.Setenv(assistantwire.EnvManagerHandover, "7")
					h.slot, h.config.AssistantStartsBuiltin = &hubedge.Slot{}, true
				}
				target := filepath.Join(t.TempDir(), "personad")
				p := update.Pending{FromBuild: 1, FromVersion: "old", ToBuild: build.Number, ToVersion: build.Version, Target: target,
					Prev: target + ".prev", Started: time.Now(), Online: tc.online, InstallComplete: true, Development: candidate}
				must(t, os.WriteFile(target, []byte("new"), 0o700))
				must(t, os.WriteFile(p.Prev, []byte("old"), 0o700))
				must(t, update.Save(update.PendingPath(u.Dir), p))
				var execs []string
				u.Exec = func(path string) error { execs = append(execs, path); return nil }
				start := time.Now()
				u.Confirm(t.Context(), p)
				if elapsed := time.Since(start); elapsed != tc.wait {
					t.Fatalf("confirmation took %v, want %v", elapsed, tc.wait)
				}
				if update.HasPendingRecovery(u.Dir) || update.AdoptionUnresolved(u.Dir) {
					t.Fatal("confirmation left pending recovery work")
				}
				if len(tc.blocked) == 0 && !tc.databaseDown && !tc.childPending {
					s := u.Settings
					if !u.IsConfirmed() || len(execs) != 0 || len(s.History) != 1 || s.History[0].Result != "updated" ||
						s.History[0].Reason != "" || len(s.Bad) != 0 || len(s.DevelopmentBad) != 0 {
						t.Fatalf("expected a clean confirmation, got %+v, execs %v", s, execs)
					}
					if _, err := os.Stat(update.RolledBackPath(u.Dir)); !errors.Is(err, os.ErrNotExist) {
						t.Fatalf("unexpected rollback marker: %v", err)
					}
					named := func(line string) bool { return strings.HasSuffix(line, ": "+strings.Join(tc.late, ", ")) }
					if len(tc.late) > 0 && !slices.ContainsFunc(h.logs, named) {
						t.Fatalf("missing log of late computers %v: %q", tc.late, h.logs)
					}
					if tc.development {
						if offered, held := u.ConfirmedDevelopment(); offered == nil || held || offered.Commit != build.Commit {
							t.Fatal("late computers lost the confirmed development target")
						}
					}
					return
				}

				data, err := os.ReadFile(target)
				must(t, err)
				if u.IsConfirmed() || string(data) != "old" || !slices.Equal(execs, []string{target}) {
					t.Fatalf("expected rollback, got %q, execs %v", data, execs)
				}
				old := newConfirmingHub(t, update.Build{Number: 1, Version: "old", Channel: update.Release})
				old.u.Dir = u.Dir
				old.u.RecordRolledBack(t.Context())
				s := old.u.Settings
				if len(s.History) != 1 || s.History[0].Result != "rolled_back" || !slices.Contains(s.Bad, p.ToBuild) ||
					tc.development && !slices.Contains(s.DevelopmentBad, build.Commit) {
					t.Fatalf("restored build did not record the rollback: %+v", s)
				}
				want := updateText(i18n.En, "reason_machines_missing", i18n.Args{"machines": strings.Join(tc.blocked, updateText(i18n.En, "list_sep"))})
				switch {
				case tc.databaseDown:
					want = updateText(i18n.En, "reason_no_database")
				case tc.childPending:
					want = fmt.Sprintf("child manager handover generation 7 did not confirm within %s", hubedge.DefaultChildHandoverConfirmWait)
				}
				if reason := s.History[0].Reason; reason != want {
					t.Fatalf("rollback reason %q, want %q", reason, want)
				}
			})
		})
	}
}

// Watch and RestoreEdgeUpdate take the same claim before restoring any program. Neither can lose it to Confirm: nothing
// is recorded as updated and nobody is told, so the rollback the old version records stands alone.
func TestConfirmLeavesAClaimedUpdateToTheWatchdog(t *testing.T) {
	h := newConfirmingHub(t, update.Build{Number: 2, Version: "v2", Channel: update.Release})
	h.nodes["box"] = NewNodeConnection("box", "ssh", true)
	told := 0
	h.u.Notify = func(string, string) { told++ }
	h.u.EdgeConfirmed = func() { told++ }
	p := update.Pending{FromBuild: 1, ToBuild: 2, Online: []string{"box"}, Auto: true}
	marker := update.PendingPath(h.u.Dir)
	must(t, update.Save(marker, p))
	must(t, update.ClaimPending(marker))
	h.u.Confirm(t.Context(), p)
	if h.u.IsConfirmed() || len(h.u.Settings.History) != 0 || told != 0 || update.AdoptionUnresolved(h.u.Dir) {
		t.Fatalf("confirmed an update the watchdog is undoing: history %+v, told %d", h.u.Settings.History, told)
	}
}

func TestFinishConfirmationPrunesStaleDeployedCommits(t *testing.T) {
	oldSHA, curSHA := strings.Repeat("a", 40), strings.Repeat("b", 40)
	h := newConfirmingHub(t, update.Build{Commit: curSHA, Version: "v1.0.0-202612090400", Number: 202612090400})
	binDir := filepath.Join(h.config.Dir, "bin")
	must(t, os.MkdirAll(binDir, 0o700))
	write := func(path, commit, subject string) {
		t.Helper()
		must(t, os.WriteFile(path, []byte(update.DeployedCommitsHeader+"\n# repo: example/persona\n"+commit+" "+subject+"\n"), 0o600))
	}
	stale, match := filepath.Join(binDir, update.DeployedCommitsName), filepath.Join(h.config.Dir, update.DeployedCommitsName)
	write(stale, oldSHA, "fix: prior direct deploy (#10)")
	write(match, curSHA, "fix: current release (#11)")

	h.u.FinishConfirmation(t.Context(), update.Pending{FromVersion: "v1.0.0-202612090300", ToVersion: h.build.Version,
		ToBuild: h.build.Number, Started: time.Now().Add(-time.Second)})

	if _, err := os.Stat(stale); !os.IsNotExist(err) {
		t.Fatalf("expected stale deployed-commits.txt to be removed, err=%v", err)
	}
	if _, err := os.Stat(match); err != nil {
		t.Fatalf("expected matching deployed-commits.txt to remain, err=%v", err)
	}
}

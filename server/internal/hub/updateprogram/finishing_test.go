package updateprogram

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/update"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// TestFinishingUpdate tells a confirmed update that only needs finishing from every other adoption record, above all
// from a committed switch that still waits for its confirmation.
func TestFinishingUpdate(t *testing.T) {
	t.Parallel()
	plan := seedCutoverPlan(t)
	development := &update.DevelopmentCandidate{Commit: strings.Repeat("a", 40)}
	for _, tc := range []struct {
		name    string
		phase   string // "" is an update without a journal
		record  string // overrides the record's content
		attempt string // matching, other or "" (an ordinary update)
		dev     *update.DevelopmentCandidate
		partial bool // the confirmation did not claim it
		want    bool
		start   recoveryStep // of the build it installed
	}{
		{name: "ordinary, confirmed", want: true, start: stepContinue},
		{name: "ordinary, after an older controlled update", phase: "resolved_commit", want: true, start: stepContinue},
		{name: "ordinary, incomplete", partial: true, start: stepContinue},
		{name: "ordinary, another attempt is active", phase: "prepared", start: stepHold},
		{name: "committed, waits for confirmation", phase: "committed", attempt: "matching", start: stepConfirm},
		{name: "committed development build", phase: "committed", attempt: "matching", dev: development, start: stepConfirm},
		{name: "commit outcome unknown", phase: "commit_unknown", attempt: "matching", start: stepHold},
		{name: "controlled, confirmed", phase: "resolved_commit", attempt: "matching", want: true, start: stepContinue},
		{name: "controlled, another attempt was confirmed", phase: "resolved_commit", attempt: "other", start: stepHold},
		{name: "development, confirmed", dev: development, want: true, start: stepContinue},
		{name: "development, still installing", dev: development, partial: true, start: stepRecoverInstall},
		{name: "unreadable", record: "{", start: stepContinue},
		{name: "empty", record: "{}", start: stepContinue},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := filepath.Join(t.TempDir(), "home")
			dir := filepath.Join(root, "update")
			scene := recoveryScene{phase: "absent", record: "missing", binding: "ordinary", adoption: "none"}
			if tc.phase != "" {
				scene.phase, scene.cutover = tc.phase, true
			}
			writeScene(t, root, plan, scene)
			status, err := InstallState(dir).Inspect()
			if err != nil {
				t.Fatal(err)
			}
			p := update.Pending{FromBuild: 1, ToBuild: 2, Started: time.Unix(1, 0), Development: tc.dev, RecoveryReady: true, InstallComplete: !tc.partial}
			switch tc.attempt {
			case "matching":
				p.ControlledAttempt = readAttempt(t, root)
			case "other":
				p.ControlledAttempt = otherAttempt
			}
			raw, _ := json.Marshal(p)
			if tc.record != "" {
				raw = []byte(tc.record)
			}
			path := update.DevelopmentAdoptionPath(dir)
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(path, raw, 0o600); err != nil {
				t.Fatal(err)
			}
			if got, ok := FinishingUpdate(dir, status); ok != tc.want || ok && got.ToBuild != 2 {
				t.Fatalf("finishing = %t (%+v), want %t", ok, got, tc.want)
			}
			f, _ := readRecoveryFacts(dir, status)
			f.event, f.build = hubStarted, 2
			if got := decideRecovery(f).step; got != tc.start {
				t.Fatalf("start %q, want %q", got.name, tc.start.name)
			}
			// Whatever the record says, it owns its files: a direct switch waits and its downloads stay.
			if UnfinishedInstall(dir) == "" {
				t.Fatal("a direct switch was admitted over the record")
			}
			staged := StagedDir(dir, 2)
			if err := os.MkdirAll(staged, 0o700); err != nil {
				t.Fatal(err)
			}
			PruneDownloads(dir, 0, func(path string) { RemoveDownloads(path, t.Logf) }, t.Logf)
			if _, err := os.Stat(staged); err != nil {
				t.Fatalf("downloads of an unfinished update were removed: %v", err)
			}
		})
	}
}

func readAttempt(t *testing.T, root string) string {
	t.Helper()
	var doc struct {
		AttemptID string `json:"attempt_id"`
	}
	raw, err := os.ReadFile(filepath.Join(root, "controlled-upgrade", "attempt.json"))
	if err == nil {
		err = json.Unmarshal(raw, &doc)
	}
	if _, parseErr := installupgrade.ParseAttemptID(doc.AttemptID); err != nil || parseErr != nil {
		t.Fatal(err, parseErr)
	}
	return doc.AttemptID
}

func TestHistoryKeepsOneEntryPerInstallation(t *testing.T) {
	t.Parallel()
	started := time.Unix(100, 5).UTC()
	first := HistoryRecord{ToVersion: "v2", ToBuild: 2, Started: started, Ended: started.Add(time.Minute),
		Result: "updated", Source: "release", Reason: "packages failed"}
	var s Settings
	s.Record(first, "")
	s.Record(HistoryRecord{ToBuild: 3, Result: "held"}, "")
	again := first
	again.Reason, again.Ended = "", started.Add(time.Hour)
	s.Record(again, "proof")
	if len(s.History) != 2 || s.History[0].Reason != "" || !s.History[0].Ended.Equal(first.Ended) || s.EdgeRefreshProof != "proof" {
		t.Fatalf("the finished retry did not replace its own entry: %+v", s)
	}
	later := again
	later.Started = started.Add(24 * time.Hour) // the same build installed again after going back by hand
	s.Record(later, "")
	failed := first
	failed.Result = "failed"
	s.Record(failed, "")
	s.Record(failed, "")
	if len(s.History) != 5 {
		t.Fatalf("separate installations or results were merged: %+v", s.History)
	}
}

const finishingNode = "persona-node-linux-amd64"

var finishingPackages = map[string]string{finishingNode: "node v2", "persona-manager-linux-amd64": "manager v2"}

// finishingHub is what a Finisher sees of a hub that runs build 2 of an ordinary update from build 1. Packages are
// published by the real code, and the settings are in a file, so another process reads what this one saved.
type finishingHub struct {
	t        *testing.T
	root     string
	p        update.Pending
	finisher Finisher
	settings Settings
	loaded   bool
	unread   int   // how many reads of the settings still fail
	saveErr  error // the history cannot be saved
	nodesOff bool
	active   bool
	runs     int
	status   string
	cut      func(string) // between durable writes
}

func newFinishingHub(t *testing.T, root string) *finishingHub {
	dir := filepath.Join(root, "update")
	return &finishingHub{t: t, root: root, cut: func(string) {},
		p: update.Pending{FromVersion: "v1", FromBuild: 1, ToVersion: "v2", ToBuild: 2, Target: filepath.Join(root, "personad"),
			Started: time.Unix(1700000000, 123456789).UTC(), Nodes: filepath.Join(StagedDir(dir, 2), "nodes"),
			RecoveryReady: true, InstallComplete: true}}
}

func (h *finishingHub) dir() string   { return filepath.Join(h.root, "update") }
func (h *finishingHub) nodes() string { return filepath.Join(h.root, "nodes") }

func (h *finishingHub) load(context.Context) error {
	if h.loaded {
		return nil
	}
	if h.unread > 0 {
		h.unread--
		return errors.New("database is starting")
	}
	_, err := update.Load(filepath.Join(h.root, "settings.json"), &h.settings)
	h.loaded = err == nil
	return err
}

func (h *finishingHub) resume() string {
	return h.finisher.Resume(h.t.Context(), FinishDeps{Dir: h.dir(), Build: 2, Logf: h.t.Logf, Load: h.load,
		Text:          func(name string) string { return name },
		Active:        func() bool { return h.active },
		EdgeConfirmed: func() { h.runs++ },
		Publish: func(ctx context.Context, p update.Pending) error {
			enabled := func() bool { return h.load(ctx) == nil && !h.nodesOff } // as the Hub answers for unread settings
			return PublishConfirmedNodes(p, h.nodes(), "v2", update.Build{Version: "v2", Number: 2, Commit: "c"}, enabled, h.t.Logf)
		},
		Record: func(ctx context.Context, r HistoryRecord) error {
			h.cut("packages published")
			if err := errors.Join(h.load(ctx), h.saveErr); err != nil {
				return err
			}
			h.settings.Record(r, "")
			if err := update.Save(filepath.Join(h.root, "settings.json"), h.settings); err != nil {
				return err
			}
			h.cut("history saved")
			return nil
		},
		Status: func(why string) { h.status = why },
		Done: func(_ context.Context, p update.Pending, why string, packagesErr error) {
			h.cut("record cleared")
			h.status = why
			if packagesErr == nil {
				RemoveDownloads(StagedDir(h.dir(), p.ToBuild), h.t.Logf)
				h.cut("downloads removed")
			}
		}})
}

// claim stages the packages and moves the completed marker into the adoption journal.
func (h *finishingHub) claim() {
	h.t.Helper()
	if err := os.MkdirAll(h.p.Nodes, 0o700); err != nil {
		h.t.Fatal(err)
	}
	for name, body := range finishingPackages {
		if err := os.WriteFile(filepath.Join(h.p.Nodes, name), []byte(body), 0o700); err != nil {
			h.t.Fatal(err)
		}
	}
	if err := update.Save(update.PendingPath(h.dir()), h.p); err != nil {
		h.t.Fatal(err)
	}
	h.cut("before claim")
	if err := update.ClaimConfirmation(h.dir()); err != nil {
		h.t.Fatal(err)
	}
	h.cut("claimed")
}

func (h *finishingHub) history() []HistoryRecord {
	h.t.Helper()
	var s Settings
	if _, err := update.Load(filepath.Join(h.root, "settings.json"), &s); err != nil {
		h.t.Fatal(err)
	}
	return s.History
}

func (h *finishingHub) requireFinished() {
	h.t.Helper()
	if update.AdoptionUnresolved(h.dir()) || update.HasPendingRecovery(h.dir()) {
		h.t.Fatal("a finished update kept its record")
	}
	if _, err := os.Stat(StagedDir(h.dir(), 2)); !os.IsNotExist(err) {
		h.t.Fatalf("a finished update kept its downloads: %v", err)
	}
	for name, body := range finishingPackages {
		if got, err := os.ReadFile(filepath.Join(h.nodes(), name)); err != nil || string(got) != body {
			h.t.Fatalf("published %s: %q, %v", name, got, err)
		}
	}
	history := h.history()
	if len(history) != 1 || history[0].Result != "updated" || history[0].Reason != "" || !history[0].Started.Equal(h.p.Started) {
		h.t.Fatalf("want one successful history entry: %+v", history)
	}
}

// Adjacent steps share a cut: after claiming is before publication, after publication is before history, and so on.
func TestFinishingSurvivesAKill(t *testing.T) {
	if args := flag.Args(); len(args) == 3 && args[0] == "interrupt" {
		h := newFinishingHub(t, args[1])
		h.cut = func(point string) {
			if point == args[2] {
				os.Exit(23)
			}
		}
		h.claim()
		h.resume()
		t.Fatal("the process outlived its cut")
	}
	for _, tc := range []struct {
		point                                string
		pending, receipt, published, cleaned bool
		history                              int
	}{
		{point: "before claim", pending: true},
		{point: "claimed", receipt: true},
		{point: "packages published", receipt: true, published: true},
		{point: "history saved", receipt: true, published: true, history: 1},
		{point: "record cleared", published: true, history: 1},
		{point: "downloads removed", published: true, history: 1, cleaned: true},
	} {
		t.Run(tc.point, func(t *testing.T) {
			root := t.TempDir()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestFinishingSurvivesAKill$", "--", "interrupt", root, tc.point)
			if out, err := command.CombinedOutput(); err == nil || command.ProcessState == nil || command.ProcessState.ExitCode() != 23 {
				t.Fatalf("crash fixture: %v %s", err, out)
			}
			h := newFinishingHub(t, root)
			if update.HasPendingRecovery(h.dir()) != tc.pending || update.AdoptionUnresolved(h.dir()) != tc.receipt {
				t.Fatal("the crash left the wrong record")
			}
			if _, err := os.Stat(filepath.Join(h.p.Nodes, finishingNode)); !tc.cleaned && err != nil || tc.cleaned && !os.IsNotExist(err) {
				t.Fatalf("staged package at interruption: %v", err)
			}
			node := filepath.Join(h.nodes(), finishingNode)
			before, err := os.Stat(node)
			if tc.published && err != nil || !tc.published && !os.IsNotExist(err) {
				t.Fatalf("published package at interruption: %v", err)
			}
			if history := h.history(); len(history) != tc.history {
				t.Fatalf("history at interruption: %+v", history)
			}
			var published map[string]string
			if tc.published {
				published = readTree(t, h.nodes())
			}
			confirm, err := NewBoot(BootOptions{Dir: h.dir(), Build: 2}).Recover()
			if err != nil || confirm != tc.pending {
				t.Fatalf("confirm on restart = %t, %v, want %t", confirm, err, tc.pending)
			}
			var keep int64
			if confirm {
				keep = h.p.ToBuild
			}
			PruneDownloads(h.dir(), keep, func(path string) { RemoveDownloads(path, t.Logf) }, t.Logf)
			if confirm {
				if err := update.ClaimConfirmation(h.dir()); err != nil {
					t.Fatal(err)
				}
			}
			if why := h.resume(); why != "" {
				t.Fatal(why)
			}
			h.requireFinished()
			if tc.published {
				after, err := os.Stat(node)
				if err != nil || !os.SameFile(before, after) || !maps.Equal(published, readTree(t, h.nodes())) {
					t.Fatal("recovery replaced the node or changed the published packages")
				}
			}
		})
	}
}

func TestFinishingTwiceChangesNothing(t *testing.T) {
	t.Parallel()
	h := newFinishingHub(t, t.TempDir())
	if err := os.MkdirAll(h.nodes(), 0o700); err != nil {
		t.Fatal(err)
	}
	// A build of the previous version without a version file goes aside once.
	if err := os.WriteFile(filepath.Join(h.nodes(), "personad-linux-arm64"), []byte("old node"), 0o700); err != nil {
		t.Fatal(err)
	}
	var first map[string]string
	for range 3 {
		h.claim()
		if why := h.resume(); why != "" {
			t.Fatal(why)
		}
		h.requireFinished()
		files := readTree(t, h.nodes())
		if first == nil {
			first = files
		} else if !maps.Equal(first, files) {
			t.Fatalf("finishing again changed the packages:\n%v\n%v", first, files)
		}
	}
}

func TestFinishingFailureKeepsTheRecordUntilItSucceeds(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		fail, repair func(h *finishingHub) error
		tries        int
	}{
		"packages": {func(h *finishingHub) error { return os.WriteFile(h.nodes(), nil, 0o600) },
			func(h *finishingHub) error { return os.Remove(h.nodes()) }, 3},
		"history": {func(h *finishingHub) error { h.saveErr = errors.New("database is down"); return nil },
			func(h *finishingHub) error { h.saveErr = nil; return nil }, 3},
		// The database comes back right after "are packages wanted" was answered with no: the history can be saved,
		// but the packages were never published.
		"settings unread once": {func(h *finishingHub) error { h.unread = 1; return nil },
			func(*finishingHub) error { return nil }, 1},
		"record": {func(h *finishingHub) error {
			return os.Chmod(filepath.Dir(update.DevelopmentAdoptionPath(h.dir())), 0o500)
		},
			func(h *finishingHub) error {
				return os.Chmod(filepath.Dir(update.DevelopmentAdoptionPath(h.dir())), 0o700)
			}, 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if name == "record" && os.Geteuid() == 0 {
				t.Skip("root removes files from a read-only directory")
			}
			h := newFinishingHub(t, t.TempDir())
			h.claim()
			if err := tc.fail(h); err != nil {
				t.Fatal(err)
			}
			for range tc.tries {
				why := h.resume()
				if want := map[bool]string{true: "err_computer_packages", false: "err_finishing"}[name == "packages"]; why != want || h.status != want {
					t.Fatalf("told the owner %q (status %q), want %q", why, h.status, want)
				}
				if _, err := os.Stat(filepath.Join(h.p.Nodes, finishingNode)); err != nil || !update.AdoptionUnresolved(h.dir()) {
					t.Fatalf("a failure dropped the record or its downloads: %v", err)
				}
				if len(h.history()) > 1 {
					t.Fatalf("each try added to the history: %+v", h.history())
				}
			}
			if err := tc.repair(h); err != nil {
				t.Fatal(err)
			}
			if why := h.resume(); why != "" || h.status != "" {
				t.Fatalf("still not finished: %q", why)
			}
			h.requireFinished()
		})
	}
}

// TestFinishingWithoutNodeUpdatesReleasesTheHub is the way out when a release's packages can never be published.
func TestFinishingWithoutNodeUpdatesReleasesTheHub(t *testing.T) {
	t.Parallel()
	h := newFinishingHub(t, t.TempDir())
	h.claim()
	if err := os.WriteFile(h.nodes(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if h.resume() == "" {
		t.Fatal("failed packages were not reported")
	}
	h.nodesOff = true
	if why := h.resume(); why != "" || UnfinishedInstall(h.dir()) != "" || len(h.history()) != 1 || h.history()[0].Reason != "" {
		t.Fatalf("the update still blocks later ones: %q %+v", why, h.history())
	}
}

func TestFinishingRunsInOnePlaceAtATime(t *testing.T) {
	t.Parallel()
	h := newFinishingHub(t, t.TempDir())
	h.claim()
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	h.cut = func(point string) {
		if point == "packages published" && h.runs == 1 {
			close(entered)
			<-release
		}
	}
	go func() { defer close(done); h.resume() }()
	select {
	case <-entered:
	case <-done:
		t.Fatal("the update was not finished at all")
	}
	h.resume()
	if runs := h.runs; runs != 1 || !update.AdoptionUnresolved(h.dir()) {
		t.Fatalf("a second caller finished the update as well: %d", runs)
	}
	close(release)
	<-done
	h.resume() // the record is read again: nothing is left
	if h.runs != 1 {
		t.Fatalf("finishing ran %d times", h.runs)
	}
	h.requireFinished()
}

func TestFinishingLeavesOtherRecordsAlone(t *testing.T) {
	t.Parallel()
	for _, record := range []string{"another build", "waits for confirmation", "an update is under way"} {
		t.Run(record, func(t *testing.T) {
			t.Parallel()
			h := newFinishingHub(t, t.TempDir())
			switch record {
			case "another build":
				h.p.ToBuild = 3
				h.claim()
			case "an update is under way":
				h.active = true
				h.claim()
			default:
				root, dir, store, p, id := seedControlledFixture(t, 2, false)
				p.InstallComplete = true
				if err := errors.Join(store.MarkMayCommit(id), store.RecordCommitted(id), update.Save(update.PendingPath(dir), p),
					update.ClaimConfirmation(dir)); err != nil {
					t.Fatal(err)
				}
				h.root = root
			}
			if why := h.resume(); why != "" || h.runs != 0 || !update.AdoptionUnresolved(h.dir()) || len(h.history()) != 0 {
				t.Fatalf("finished an update that is not this build's to finish: %q %d %+v", why, h.runs, h.history())
			}
		})
	}
}

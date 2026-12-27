package updateprogram

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/update"
	"github.com/nwverse/persona/server/internal/update/updatetest"
)

const (
	stagedCommit = "b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2b2"
	otherPlat    = "plan9-arm"
)

// staging is one Prepare: a release of build 2 in the form its source has it, and what Prepare did with it.
type staging struct {
	releases *updatetest.Releases
	release  *update.Published
	made     string // where the development helper leaves the files
	deps     PrepareDeps
	log      []string // what the status shows and the helper runs, in order
}

func (s *staging) prepare(auto bool) (Selection, Artifacts, error) {
	selected := NewSelection(s.release)
	a, err := Prepare(context.Background(), selected, PolicyFor(selected), auto, s.deps)
	return selected, a, err
}

// newStaging makes a release from source "stable", "beta", "development" or "saved", whose programs answer as version
// answers (its own version, but in tests of a wrong program).
func newStaging(t *testing.T, source, answers string) *staging {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the programs are shell scripts")
	}
	s := &staging{releases: updatetest.NewReleases(t)}
	m := update.Manifest{Version: map[string]string{"stable": "2.0.0", "beta": "2.0.0-beta.1", "development": "web-dev-2", "saved": "web-dev-old"}[source],
		Build: 2, Commit: stagedCommit, Protocol: proto.Protocol}
	if answers == "" {
		answers = m.Version
	}
	dir, own := t.TempDir(), runtime.GOOS+"-"+runtime.GOARCH
	s.deps.Dir = filepath.Join(dir, "update")
	s.made = filepath.Join(s.deps.Dir, "development", "build-fixture", "artifacts")
	program := fmt.Sprintf("#!/bin/sh\necho %s\necho 'channel release, build 2'\n", m.Version)
	files := map[string][]byte{}
	for name, body := range map[string]string{"personad-" + own: program, "personad-" + otherPlat: "for another computer",
		"persona-hub-" + own: strings.Replace(program, m.Version, answers, 1)} {
		files[name+".gz"] = packed(t, []byte(body))
		check(t, errors.Join(os.MkdirAll(s.made, 0o700), os.WriteFile(filepath.Join(s.made, name+".gz"), files[name+".gz"], 0o600)))
	}
	built, err := update.BuildManifest(s.made, m)
	check(t, err)
	built.HubPreflight = json.RawMessage(`{"format":1}`) // what a build of this version declares
	check(t, update.Save(filepath.Join(s.made, "manifest.json"), built))
	built.HubPreflight = nil

	s.release = &update.Published{Manifest: built}
	url := s.releases.GitHub()
	switch source {
	case "stable", "beta":
		s.releases.Publish("v"+m.Version, files, true)
		check(t, os.RemoveAll(s.deps.Dir))
		if source == "beta" {
			url = "https://github.com" + strings.TrimSuffix(updatetest.TagPath("v"+m.Version, ""), "/")
		}
	default:
		s.release = &update.Published{Manifest: &m, Development: &update.DevelopmentCandidate{Branch: "main", Commit: m.Commit}}
		if source == "saved" {
			s.release.Development.BackupID = "snapshot-1"
		}
	}
	client := s.releases.Client()
	fromDisk := http.NewFileTransport(http.Dir("/"))
	client.Transport = bySchemeTransport{"file": fromDisk, "http": client.Transport, "https": client.Transport}
	say := func(what string) { s.log = append(s.log, what) }
	target := func() (string, error) { return filepath.Join(dir, "personad"), nil }
	s.deps.ConfigDir, s.deps.Client, s.deps.Logf, s.deps.Target, s.deps.Self = dir, client, t.Logf, target, target
	s.deps.Unreplaced = func(*update.Published) error { return nil }
	s.deps.InstallSource = func(*update.Manifest) (Source, error) {
		if source == "development" || source == "saved" {
			t.Error("asked for the published source of files made here")
		}
		return Source{URL: url}, nil
	}
	s.deps.SourceMoved = func(_ Source, now *update.Published) { say("moved to " + now.Manifest.Version) }
	s.deps.UpdatesNodes = func() bool { return false }
	s.deps.Downloading = say
	s.deps.CheckBackup = func(context.Context) error { say("check backup"); return nil }
	s.deps.StartPhase = func(p update.DevelopmentProgress, _ string) { say(p.Phase + " " + p.Step) }
	s.deps.RunHelper = func(_ context.Context, operation string, input map[string]any, result any) error {
		say(fmt.Sprint(operation, " for ", input["platforms"], " managers ", input["manager_platforms"]))
		if input["release_url"] != url || input["runtime"] != dir || input["candidate"] == nil || input["version"] != m.Version || input["build"] != m.Build {
			t.Errorf("helper input %v", input)
		}
		reply, err := json.Marshal(map[string]any{"artifacts": s.made, "ancestors": []string{stagedCommit}, "backup_policy_version": 9})
		return errors.Join(err, json.Unmarshal(reply, result))
	}
	s.deps.Platforms = func(all bool) []string { return []string{fmt.Sprintf("computers(all=%t)", all)} }
	s.deps.ManagerPlatforms = func(context.Context) ([]string, error) { return []string{"manager"}, nil }
	s.deps.ReleaseURL = func() string { return url }
	s.deps.Hold = func(*update.Manifest) string { return "" }
	return s
}

type bySchemeTransport map[string]http.RoundTripper

func (b bySchemeTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	return b[r.URL.Scheme].RoundTrip(r)
}

func packed(t *testing.T, body []byte) []byte {
	t.Helper()
	var out bytes.Buffer
	w := gzip.NewWriter(&out)
	_, err := w.Write(body)
	check(t, errors.Join(err, w.Close()))
	return out.Bytes()
}

func check(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

// Every source ends in the same files at the same places, fetched in the same order. Only where they come from, and
// whether the computers' packages come along unasked, differs.
func TestPrepareStagesEverySourceTheSameWay(t *testing.T) {
	own := runtime.GOOS + "-" + runtime.GOARCH
	packages := []string{"personad-" + otherPlat, "personad-" + own}
	slices.Sort(packages)
	for _, tc := range []struct {
		source       string
		updatesNodes bool
		first        []string // before the first download
		packages     bool
	}{
		{source: "stable"},
		{source: "stable", updatesNodes: true, packages: true},
		{source: "beta"},
		{source: "beta", updatesNodes: true, packages: true},
		{source: "development", packages: true, first: []string{"check backup", "building fetch", "build for [computers(all=true)] managers [manager]"}},
		{source: "saved", packages: true, first: []string{"check backup", "applying_backup verify_snapshot", "prepare_backup for [" + own + "] managers <nil>"}},
		{source: "saved", updatesNodes: true, packages: true,
			first: []string{"check backup", "applying_backup verify_snapshot", "prepare_backup for [computers(all=false)] managers <nil>"}},
	} {
		t.Run(fmt.Sprintf("%s, updates computers %t", tc.source, tc.updatesNodes), func(t *testing.T) {
			s := newStaging(t, tc.source, "")
			s.deps.UpdatesNodes = func() bool { return tc.updatesNodes }
			selected, a, err := s.prepare(true)
			check(t, err)
			want := append(slices.Clone(tc.first), "hub", "persona-hub")
			if tc.packages {
				want = append(want, packages...)
			}
			if !slices.Equal(s.log, want) {
				t.Errorf("did   %q\nwant  %q", s.log, want)
			}
			staged := filepath.Join(s.deps.Dir, "2")
			hub, programs, nodes, preflight := a.Files()
			wantNodes := ""
			if tc.packages {
				wantNodes = filepath.Join(staged, "nodes")
				for _, name := range packages {
					if _, err := os.Stat(filepath.Join(nodes, name)); err != nil {
						t.Error(err)
					}
				}
			}
			if hub != filepath.Join(staged, "personad-"+own) || preflight != hub || nodes != wantNodes ||
				len(programs) != 1 || programs["persona-hub"] != filepath.Join(staged, "programs", "persona-hub-"+own) {
				t.Errorf("staged %q, %v, %q, preflight %q", hub, programs, nodes, preflight)
			}
			for _, path := range s.releases.Asked() {
				if !strings.HasPrefix(path, updatetest.TagPath("v"+selected.Release().Manifest.Version, "")) {
					t.Errorf("fetched %s, not from the release's own tag", path)
				}
			}
			if tc.first == nil {
				return
			}
			if got, want := selected.Release().Source, "file://"+filepath.Join(staged, "packages"); got != want {
				t.Errorf("source %q, want %q", got, want)
			}
			if _, err := os.Stat(filepath.Dir(s.made)); !os.IsNotExist(err) {
				t.Errorf("the build stayed after its files were staged: %v", err)
			}
			if got := selected.Release().Development.BackupPolicyVersion; (got == 9) != (tc.source == "saved") {
				t.Errorf("backup policy version %d", got)
			}
		})
	}
}

// Files that were made before (an update that waited for the user) are not made again.
func TestPrepareUsesFilesAlreadyMade(t *testing.T) {
	s := newStaging(t, "development", "")
	first, _, err := s.prepare(false)
	check(t, err)
	s.release, s.log = first.Release(), nil
	_, _, err = s.prepare(false)
	check(t, err)
	if s.log[0] != "check backup" || s.log[1] != "hub" {
		t.Errorf("did %q", s.log)
	}
}

func TestPrepareChecksWithTheProgramTheHubRunsAs(t *testing.T) {
	for _, declared := range []bool{false, true} {
		s := newStaging(t, "stable", "")
		s.deps.Self = func() (string, error) { return "/opt/bin/persona-hub", nil }
		if declared {
			s.release.Manifest.HubPreflight = json.RawMessage(`{"format":1}`)
		}
		_, a, err := s.prepare(false)
		check(t, err)
		hub, programs, _, preflight := a.Files()
		if want := map[bool]string{false: hub, true: programs["persona-hub"]}[declared]; preflight != want {
			t.Errorf("declared %t: preflight program %q, want %q", declared, preflight, want)
		}
	}
}

func TestPrepareRefuses(t *testing.T) {
	boom := errors.New("fixture refusal")
	for _, tc := range []struct {
		name, source, answers string
		auto                  bool
		edit                  func(*staging)
		want                  error
		log                   []string
	}{
		{name: "no build for this computer", source: "stable", edit: func(s *staging) { s.release.Manifest.Files = nil },
			want: i18n.Err("hub-selfupdate.err_no_binary", i18n.Args{"platform": runtime.GOOS + "/" + runtime.GOARCH})},
		{name: "a service keeps its old program", source: "stable", edit: func(s *staging) { s.deps.Unreplaced = func(*update.Published) error { return boom } }, want: boom},
		{name: "unfinished recovery", source: "development", edit: func(s *staging) {
			_ = update.Save(update.DevelopmentAdoptionPath(s.deps.Dir), update.Pending{})
		}, want: i18n.Err("hub-selfupdate.err_development_recovery")},
		{name: "backup not possible", source: "development", edit: func(s *staging) { s.deps.CheckBackup = func(context.Context) error { return boom } }, want: boom},
		{name: "held back when automatic", source: "development", auto: true, edit: func(s *staging) { s.deps.Hold = func(*update.Manifest) string { return boom.Error() } }, want: boom,
			log: []string{"check backup", "building fetch", "build for [computers(all=true)] managers [manager]"}},
		{name: "build does not match its files", source: "development", edit: func(s *staging) { _ = os.Remove(filepath.Join(s.made, "manifest.json")) }, want: DevelopmentPhaseError("build", "manifest"),
			log: []string{"check backup", "building fetch", "build for [computers(all=true)] managers [manager]"}},
		{name: "another version's program", source: "stable", answers: "1.0.0", want: errors.New("persona-hub: "), log: []string{"hub", "persona-hub"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newStaging(t, tc.source, tc.answers)
			if tc.edit != nil {
				tc.edit(s)
			}
			selected, a, err := s.prepare(tc.auto)
			if err == nil || !strings.HasPrefix(i18n.Localize(err, i18n.En), i18n.Localize(tc.want, i18n.En)) {
				t.Errorf("error %v, want %v", err, tc.want)
			}
			if !slices.Equal(s.log, tc.log) {
				t.Errorf("did %q, want %q", s.log, tc.log)
			}
			if hub, programs, nodes, preflight := a.Files(); hub+nodes+preflight != "" || programs != nil {
				t.Error("a refused release has files to install")
			}
			// The caller removes a finished build by the address it is left.
			if built := len(tc.log) == 3; built != (selected.Release().Source == "file://"+s.made) {
				t.Errorf("built %t, source %q", built, selected.Release().Source)
			}
		})
	}
}

// The source published another release after the check: that one is offered, and nothing of it is installed.
func TestPrepareOffersTheReleaseTheSourceMovedTo(t *testing.T) {
	s, next := newStaging(t, "stable", ""), newStaging(t, "stable", "")
	next.release.Manifest.Version, next.release.Manifest.Build = "3.0.0", 3
	feed, err := json.Marshal(next.release.Manifest)
	check(t, err)
	own := "personad-" + runtime.GOOS + "-" + runtime.GOARCH + ".gz"
	s.releases.Publish("v3.0.0", map[string][]byte{update.FeedName(update.ThisEdition): feed, own: []byte("other bytes")}, true)
	s.deps.InstallSource = func(*update.Manifest) (Source, error) { return Source{URL: s.releases.DL()}, nil }
	_, _, err = s.prepare(false)
	want := i18n.Err("hub-selfupdate.err_release_moved", i18n.Args{"version": "2.0.0", "newer": "3.0.0"})
	if err == nil || i18n.Localize(err, i18n.En) != i18n.Localize(want, i18n.En) {
		t.Errorf("error %v, want %v", err, want)
	}
	if !slices.Equal(s.log, []string{"hub", "moved to 3.0.0"}) {
		t.Errorf("did %q", s.log)
	}
}

// Prepare checks the program like the hub's own release: a saved version of the hub's edition passes.
func TestDevelopmentBuildManifestKeepsEditionAndLocalNames(t *testing.T) {
	for _, edition := range []nodeproto.Edition{nodeproto.EditionFull, nodeproto.EditionCore} {
		t.Run(string(edition), func(t *testing.T) {
			s := newStaging(t, "saved", "")
			m := s.release.Manifest
			m.Edition = edition.Marker()
			source := fmt.Sprintf("package main\n\nimport \"fmt\"\n\nfunc main() { fmt.Print(%q) }\n", fmt.Sprintf("%s\nchannel release, build %d", m.Version, m.Build))
			program := updatetest.ProgramSource
			if edition == nodeproto.EditionCore {
				program = updatetest.CoreProgramSource
			}
			binary, err := os.ReadFile(program(t, nodeproto.ProgramPersonad, "", "", source))
			check(t, err)
			plat := runtime.GOOS + "-" + runtime.GOARCH
			check(t, errors.Join(os.RemoveAll(s.made), os.MkdirAll(s.made, 0o700),
				os.WriteFile(filepath.Join(s.made, "personad-"+plat+".gz"), packed(t, binary), 0o600)))
			selected, _, err := s.prepare(false)
			if err != nil {
				t.Fatalf("the hub's own %s development build: %v", edition, err)
			}
			staged := selected.Release().Manifest
			if file := staged.Files[plat]; staged.Edition != edition.Marker() || file.Served != "" {
				t.Fatalf("local manifest edition %q, served %q", staged.Edition, file.Served)
			}
		})
	}
}

func TestSelectionIsAPrivateCopy(t *testing.T) {
	offered := &update.Published{Manifest: &update.Manifest{Version: "a"}, Development: &update.DevelopmentCandidate{Commit: "a"}}
	selected := NewSelection(offered)
	offered.Manifest.Version, offered.Development.Commit, offered.Source = "b", "b", "b"
	if r := selected.Release(); r.Manifest.Version != "a" || r.Development.Commit != "a" || r.Source != "" {
		t.Errorf("a change to the offer reached the selection: %+v", r)
	}
	selected.Release().Manifest.Version = "c"
	if offered.Manifest.Version != "b" {
		t.Error("a change to the selection reached the offer")
	}
}

func TestRemoveDevelopmentBuildTrailingSlashAndNil(t *testing.T) {
	dir := t.TempDir()
	buildRoot := filepath.Join(dir, "development", "build-42")
	artifacts := filepath.Join(buildRoot, "artifacts")
	if err := os.MkdirAll(artifacts, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(artifacts, "manifest.json"), []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Nil Published must be a safe no-op.
	RemoveDevelopmentBuild(dir, nil)

	// Trailing slash in file:// Source must still resolve the build root and clean it up.
	RemoveDevelopmentBuild(dir, &update.Published{Source: fileURL(artifacts) + "/"})
	if _, err := os.Stat(buildRoot); !os.IsNotExist(err) {
		t.Fatalf("development build directory survived trailing-slash Source cleanup: %v", err)
	}
}

func TestKeepPackagesTrailingSlashAlreadyStaged(t *testing.T) {
	dir := t.TempDir()
	staged := filepath.Join(dir, "2")
	packages := filepath.Join(staged, "packages")
	if err := os.MkdirAll(packages, 0o700); err != nil {
		t.Fatal(err)
	}
	rel := &update.Published{
		Manifest: &update.Manifest{Version: "web-dev-2", Build: 2},
		Source:   fileURL(packages) + "/",
	}
	a := &Artifacts{selection: NewSelection(rel)}
	if err := a.keepPackages(dir, staged); err != nil {
		t.Fatalf("keepPackages with trailing-slash already-staged source: %v", err)
	}
	if _, err := os.Stat(filepath.Join(packages, "manifest.json")); err != nil {
		t.Fatalf("manifest.json missing after keepPackages: %v", err)
	}
	if want := fileURL(filepath.Clean(packages)); a.selection.Release().Source != want {
		t.Fatalf("normalized Source = %q, want %q", a.selection.Release().Source, want)
	}
}

func TestSyncRetainedDirSkipsWindows(t *testing.T) {
	called := 0
	boom := errors.New("Access is denied.")
	if err := syncRetainedDirForOS("windows", `C:\persona\bin\nodes`, func(string) error {
		called++
		return boom
	}); err != nil {
		t.Fatalf("windows dir sync returned error: %v", err)
	}
	if called != 0 {
		t.Fatalf("windows dir sync invoked syncFn %d times, want 0", called)
	}
	if err := syncRetainedDirForOS("linux", "/var/lib/persona/nodes", func(string) error {
		called++
		return boom
	}); !errors.Is(err, boom) || called != 1 {
		t.Fatalf("linux dir sync = (%v, called=%d), want (%v, 1)", err, called, boom)
	}
}

func TestFileURLCrossPlatformAndRejectsMalformed(t *testing.T) {
	winPath := `C:\Users\dev\update\development\build-1\artifacts`
	winURL := fileURLForOS("windows", winPath)
	if winURL != "file:///C:/Users/dev/update/development/build-1/artifacts" {
		t.Fatalf("fileURLForOS(windows) = %q", winURL)
	}
	if got, ok := fileURLPathForOS("windows", winURL+"/"); !ok || got != winPath {
		t.Fatalf("fileURLPathForOS(windows, trailing slash) = (%q, %v), want (%q, true)", got, ok, winPath)
	}
	if got, ok := fileURLPathForOS("windows", "file:///C:/"); !ok || got != `C:\` {
		t.Fatalf("fileURLPathForOS(windows root) = (%q, %v), want (C:\\, true)", got, ok)
	}

	specialWin := `D:\My #1 Dir\build 100%\artifacts`
	specialWinURL := fileURLForOS("windows", specialWin)
	if got, ok := fileURLPathForOS("windows", specialWinURL); !ok || got != specialWin {
		t.Fatalf("special Windows round-trip: url=%q -> (%q, %v), want %q", specialWinURL, got, ok, specialWin)
	}

	for _, bad := range []string{
		"",
		"https://example.com/a",
		"file://remotehost/share/artifacts",
		"file://user@localhost/tmp/a",
		"file:C:%5Ca%5Cb",
		"file:///tmp/a?q=1",
		"file:///tmp/a#frag",
		"file://relative/path",
	} {
		for _, goos := range []string{"linux", "windows"} {
			if got, ok := fileURLPathForOS(goos, bad); ok {
				t.Fatalf("fileURLPathForOS(%s, %q) = (%q, true), want false", goos, bad, got)
			}
		}
	}
	if got, ok := fileURLPathForOS("windows", "file:///unix/only"); ok {
		t.Fatalf("fileURLPathForOS(windows, non-drive) = (%q, true), want false", got)
	}
}

func TestFileURLRoundTripRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		goos := rapid.SampledFrom([]string{"linux", "darwin", "windows"}).Draw(rt, "goos")
		nSegs := rapid.IntRange(1, 5).Draw(rt, "nSegs")
		segGen := rapid.StringMatching(`[A-Za-z0-9 _#%+-]{1,12}`)
		segs := make([]string, 0, nSegs)
		for range nSegs {
			s := segGen.Draw(rt, "seg")
			if s == "." || s == ".." {
				s = "dir"
			}
			segs = append(segs, s)
		}
		var rawPath, wantPath string
		if goos == "windows" {
			drive := rapid.SampledFrom([]string{"C:", "D:", "z:"}).Draw(rt, "drive")
			wantPath = drive + `\` + strings.Join(segs, `\`)
			rawPath = wantPath
			if rapid.Bool().Draw(rt, "trailingSep") {
				rawPath += `\`
			}
		} else {
			wantPath = "/" + strings.Join(segs, "/")
			rawPath = wantPath
			if rapid.Bool().Draw(rt, "trailingSep") {
				rawPath += "/"
			}
		}
		encoded := fileURLForOS(goos, rawPath)
		parsed, err := url.Parse(encoded)
		if err != nil || parsed.Scheme != "file" || parsed.Host != "" || parsed.Opaque != "" {
			rt.Fatalf("invalid file URL for (%s, %q): %q (err=%v, opaque=%q)", goos, rawPath, encoded, err, parsed.Opaque)
		}
		decoded, ok := fileURLPathForOS(goos, encoded)
		if !ok || decoded != wantPath {
			rt.Fatalf("round-trip (%s, %q) via %q = (%q, %v), want (%q, true)", goos, rawPath, encoded, decoded, ok, wantPath)
		}
	})
}

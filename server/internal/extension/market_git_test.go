package extension

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func TestParseGitMarket(t *testing.T) {
	for in, want := range map[string]string{
		"git:git@git.example.com:team/plugins.git":          "git:git@git.example.com:team/plugins.git",
		"git@git.example.com:team/plugins.git":              "git:git@git.example.com:team/plugins.git",
		"git:ssh://git@git.example.com/team/plugins.git#v2": "git:ssh://git@git.example.com/team/plugins.git#v2",
		"git:https://git.example.com/team/plugins.git":      "git:https://git.example.com/team/plugins.git",
	} {
		s, err := ParseMarket(in)
		if err != nil || s.Kind != "git" || s.String() != want {
			t.Errorf("%q: %+v %v", in, s, err)
		}
	}
	for _, in := range []string{"git:/srv/plugins.git", "git:file:///srv/plugins.git", "git:ext::sh -c x", "git:git@git.example.com:team/plugins.git#--upload-pack=x",
		"git:http://git.example.com/p.git", "git:-oProxyCommand=x", "git:-o@git.example.com:x", "git:git@-host:x"} {
		if _, err := ParseMarket(in); err == nil {
			t.Errorf("%q: parsed", in)
		}
	}
}

func run(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v %s", args, err, out)
	}
}

// A git market: cloned once, fetched again on the next read, its packages read from the clone (never through a
// path or a link out of it, never .git), checked against the index's sha256.
func TestGitMarket(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	work, bare := t.TempDir(), filepath.Join(t.TempDir(), "plugins.git")
	run(t, work, "init", "-q", "-b", "main")
	pkg := []byte("a package")
	sum := sha256.Sum256(pkg)
	write := func(version string) {
		var m map[string]any
		_ = json.Unmarshal([]byte(exampleManifest), &m)
		m["version"] = version
		ix, _ := json.Marshal(map[string]any{"market_version": 1, "name": "Team plugins", "plugins": []any{
			map[string]any{"manifest": m, "packages": []any{map[string]any{"url": "packages/notes.tar.gz", "sha256": hex.EncodeToString(sum[:])}}}}})
		_ = os.MkdirAll(filepath.Join(work, "packages"), 0o755)
		_ = os.WriteFile(filepath.Join(work, "packages", "notes.tar.gz"), pkg, 0o644)
		_ = os.WriteFile(filepath.Join(work, IndexFile), ix, 0o644)
		_ = os.Symlink("/etc/hosts", filepath.Join(work, "packages", "out"))
		run(t, work, "add", "-A")
		run(t, work, "commit", "-q", "-m", version)
	}
	write("1.0.0")
	run(t, t.TempDir(), "clone", "-q", "--bare", work, bare)
	m := &Market{Spec: MarketSpec{Kind: "git", URL: bare}, Dir: t.TempDir(), allowLocal: true}
	ix, _, err := m.Fetch(context.Background())
	if err != nil || ix.Name != "Team plugins" || ix.Extensions[0].Parsed.Version != "1.0.0" {
		t.Fatalf("%+v %v", ix, err)
	}
	if f, err := m.FetchSigned(context.Background()); err != nil || len(f.Raw) == 0 {
		t.Fatalf("no signature in the repository: %+v %v", f, err)
	}
	write("1.1.0")
	_ = os.WriteFile(filepath.Join(work, IndexFile+".sig"), []byte(`{"alg": "ed25519"}`), 0o644)
	run(t, work, "add", "-A")
	run(t, work, "commit", "-q", "-m", "signed")
	run(t, work, "push", "-q", bare, "main")
	if ix, _, err = m.Fetch(context.Background()); err != nil || ix.Extensions[0].Parsed.Version != "1.1.0" {
		t.Fatalf("fetched again: %+v %v", ix, err)
	}
	if f, err := m.FetchSigned(context.Background()); err != nil || len(f.Raw) == 0 {
		t.Fatalf("legacy detached signature must not affect the catalog: %+v %v", f, err)
	}
	if _, _, err := m.Download(context.Background(), ix.Extensions[0].PackageFor("linux-amd64"), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../plugins.git/HEAD", ".git/config", "packages/out", "/etc/hosts"} {
		var b strings.Builder
		if err := m.gitFile(bad, &b, 1<<20); err == nil {
			t.Errorf("%s: read", bad)
		}
	}
	if (&Market{Spec: MarketSpec{Kind: "git", URL: bare}, Dir: t.TempDir(), Token: "x", allowLocal: true}).fetchErr() == nil {
		t.Fatal("a git market takes no token")
	}
	// A repository update that removes the canonical index must not use another
	// JSON file or the previously fetched index as an automatic fallback.
	const alternate = "alternate-index.json"
	if err := os.Rename(filepath.Join(work, IndexFile), filepath.Join(work, alternate)); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(work, IndexFile+".sig")); err != nil {
		t.Fatal(err)
	}
	run(t, work, "add", "--", IndexFile, IndexFile+".sig", alternate)
	run(t, work, "commit", "-q", "-m", "alternate index fixture")
	run(t, work, "push", "-q", bare, "main")
	if _, _, err := m.Fetch(context.Background()); err == nil {
		t.Fatal("a repository without the canonical index was accepted")
	}
	m.RemoveCheckout()
	if _, err := os.Stat(m.checkout()); err == nil {
		t.Fatal("the clone stays")
	}
}

// A hub without git (the Docker image installs none) says so when it reads a git market, on the first clone and on
// the fetch of a clone it already has, instead of an empty "git clone: " / "git fetch: ".
func TestGitMarketWithoutGit(t *testing.T) {
	t.Setenv("PATH", t.TempDir())
	for _, cloned := range []bool{false, true} {
		m := &Market{Spec: MarketSpec{Kind: "git", URL: "https://example.com/plugins.git"}, Dir: t.TempDir()}
		if cloned {
			if err := os.MkdirAll(filepath.Join(m.checkout(), ".git"), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := m.fetchErr(); err == nil || !strings.Contains(err.Error(), "没有 git") {
			t.Fatalf("cloned=%v: err = %v, want it to say the machine has no git", cloned, err)
		}
	}
}

func (m *Market) fetchErr() error { _, _, err := m.Fetch(context.Background()); return err }

// TestGitMarketConcurrentFetchAndDownload mirrors the production marketplace path where
// concurrent icon downloads (distinct packages), previews, and catalog refreshes each
// build a *Market pointing at the same git checkout directory.
func TestGitMarketConcurrentFetchAndDownload(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("no git")
	}
	work, bare := t.TempDir(), filepath.Join(t.TempDir(), "plugins.git")
	run(t, work, "init", "-q", "-b", "main")

	const pkgCount = 4
	payloads := make([][]byte, pkgCount)
	pkgs := make([]*MarketPackage, pkgCount)
	writeRepo := func(version string) {
		entries := make([]any, 0, pkgCount)
		for i := range pkgCount {
			payload := fmt.Appendf(nil, "package-%d-version-%s", i, version)
			sum := sha256.Sum256(payload)
			rel := fmt.Sprintf("packages/ext-%d.tar.gz", i)
			payloads[i] = payload
			pkgs[i] = &MarketPackage{URL: rel, SHA256: hex.EncodeToString(sum[:])}
			var manifest map[string]any
			_ = json.Unmarshal([]byte(exampleManifest), &manifest)
			manifest["id"] = fmt.Sprintf("notes-%d", i)
			manifest["version"] = version
			entries = append(entries, map[string]any{
				"manifest": manifest,
				"packages": []any{map[string]any{"url": rel, "sha256": pkgs[i].SHA256}},
			})
			_ = os.MkdirAll(filepath.Join(work, "packages"), 0o755)
			if err := os.WriteFile(filepath.Join(work, rel), payload, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		ix, _ := json.Marshal(map[string]any{"market_version": 1, "name": "Team plugins", "plugins": entries})
		if err := os.WriteFile(filepath.Join(work, IndexFile), ix, 0o644); err != nil {
			t.Fatal(err)
		}
		run(t, work, "add", "-A")
		run(t, work, "commit", "-q", "-m", version)
	}
	writeRepo("1.0.0")
	run(t, t.TempDir(), "clone", "-q", "--bare", work, bare)

	newMarket := func(dir string) *Market {
		return &Market{Spec: MarketSpec{Kind: "git", URL: bare}, Dir: dir, allowLocal: true}
	}

	runConcurrent := func(t *testing.T, dir, wantVersion string) {
		t.Helper()
		const fetchers = 4
		total := fetchers + pkgCount
		start := make(chan struct{})
		errs := make(chan error, total)
		var wg sync.WaitGroup
		for i := range fetchers {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				ix, _, err := newMarket(dir).Fetch(context.Background())
				if err != nil {
					errs <- fmt.Errorf("fetch %d: %w", idx, err)
					return
				}
				if len(ix.Extensions) != pkgCount || ix.Extensions[0].Parsed.Version != wantVersion {
					errs <- fmt.Errorf("fetch %d: unexpected catalog (%d entries)", idx, len(ix.Extensions))
				}
			}(i)
		}
		for i := range pkgCount {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				file, _, err := newMarket(dir).Download(context.Background(), pkgs[idx], t.TempDir())
				if err != nil {
					errs <- fmt.Errorf("download %d: %w", idx, err)
					return
				}
				got, err := os.ReadFile(file)
				if err != nil {
					errs <- fmt.Errorf("read downloaded %d: %w", idx, err)
					return
				}
				if !bytes.Equal(got, payloads[idx]) {
					errs <- fmt.Errorf("download %d: payload mismatch", idx)
				}
			}(i)
		}
		close(start)
		wg.Wait()
		close(errs)
		for err := range errs {
			t.Error(err)
		}
	}

	t.Run("cold_clone", func(t *testing.T) {
		runConcurrent(t, t.TempDir(), "1.0.0")
	})

	t.Run("warm_fetch_and_download", func(t *testing.T) {
		dir := t.TempDir()
		if _, _, err := newMarket(dir).Fetch(context.Background()); err != nil {
			t.Fatalf("seed clone: %v", err)
		}
		writeRepo("1.1.0")
		run(t, work, "push", "-q", bare, "main")
		runConcurrent(t, dir, "1.1.0")
	})
}

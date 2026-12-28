package main

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

// A dot segment anywhere refuses the address: a browser would resolve it to another page than its text says.
func TestAddressWithADotSegmentIsRefused(t *testing.T) {
	a, _ := giteaAt(t, "https://git.example.test", testToken, nil)
	const app = "https://git.example.test/team/app"
	repository := map[string]any{"instance_url": "https://git.example.test", "path": "team/app", "canonical_url": app}
	for _, url := range []string{
		app + "/issues/3/../../pulls/7",
		app + "/issues/3/%2e%2e/%2E%2E/pulls/7",
		app + "/issues/3/.%2e/4",
		app + "/issues/3/.",
		app + "/issues/3/%2e",
		app + "/issues/3/..%2F4",
	} {
		if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": url}); code != "refused" {
			t.Errorf("parse %s: %+v %q", url, got, code)
		}
		if got, code := repo[wire.RepoLinkResult](t, a, "link", map[string]any{"url": url, "repo": repository}); code != "refused" {
			t.Errorf("link %s: %+v %q", url, got, code)
		}
	}
	// Dots inside a name are part of the name.
	if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": app + "/src/branch/main/..a/.github/b..c"}); code != "" || got.Path != "team/app" {
		t.Errorf("a file with dots in its name: %+v %q", got, code)
	}
}

// The .git suffix is taken off in any case, as Persona's own rules do (repositorywire).
func TestCloneSuffixInAnyCase(t *testing.T) {
	a, _ := giteaAt(t, "https://git.example.test/code", testToken, nil)
	for _, suffix := range []string{"", ".git", ".GIT", ".Git"} {
		for _, url := range []string{"https://git.example.test/code/team/app" + suffix, "git@git.example.test:team/app" + suffix,
			"ssh://git@git.example.test:2222/team/app" + suffix} {
			got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": url})
			if code != "" || got.Path != "code/team/app" || got.CanonicalURL != "https://git.example.test/code/team/app" || got.DisplayName != "app" {
				t.Errorf("%s: %+v %q", url, got, code)
			}
		}
	}
	for _, url := range []string{"https://git.example.test/code/team/app.git.GIT", "https://git.example.test/code/team/.GIT"} {
		if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": url}); code != "refused" {
			t.Errorf("%s: %+v %q", url, got, code)
		}
	}
}

// An address is read exactly when it has no dot segment, and the case of its .git suffix never changes the repository.
func TestAddressProperties(t *testing.T) {
	a, _ := giteaAt(t, "https://git.example.test", testToken, nil)
	name := rapid.StringMatching(`[a-zA-Z0-9_][a-zA-Z0-9_-]{0,8}`)
	rapid.Check(t, func(t *rapid.T) {
		path := []string{"o" + name.Draw(t, "owner"), name.Draw(t, "name")} // no owner is named like one of Gitea's own pages
		if path[0] = strings.ToLower(path[0]); path[0] == "org" {
			path[0] = "owner"
		}
		ssh := rapid.Bool().Draw(t, "ssh")
		origin, page := "https://git.example.test/", ""
		if ssh {
			origin = rapid.SampledFrom([]string{"git@git.example.test:", "ssh://git@git.example.test/"}).Draw(t, "origin")
		} else {
			page = rapid.SampledFrom([]string{"", "/issues/3", "/pulls/7/files", "/src/branch/main/a%20b"}).Draw(t, "page")
		}
		suffix := rapid.SampledFrom([]string{".git", ".GIT", ".Git", ".gIt", ".giT"}).Draw(t, "suffix")
		at := func(suffix string) string { return origin + strings.Join(path, "/") + suffix + page }

		want, _, _, err := a.repositoryAt(at(""))
		if err != nil || want.path() != strings.ToLower(strings.Join(path, "/")) {
			t.Fatalf("%s: %+v %v", at(""), want, err)
		}
		for _, s := range []string{".git", suffix} {
			if got, _, _, err := a.repositoryAt(at(s)); err != nil || got != want {
				t.Fatalf("%s: %+v %v, want %+v", at(s), got, err, want)
			}
		}

		dot := rapid.SampledFrom([]string{".", "..", "%2e", "%2E%2e", ".%2E", "%2e."}).Draw(t, "dot")
		whole := strings.TrimPrefix(at(suffix), origin)
		parts := strings.Split(whole, "/")
		i := rapid.IntRange(0, len(parts)).Draw(t, "at")
		url := origin + strings.Join(append(append(append([]string{}, parts[:i]...), dot), parts[i:]...), "/")
		if got, page, _, err := a.repositoryAt(url); err == nil {
			t.Fatalf("%s is read as %+v %v", url, got, page)
		}
	})
}

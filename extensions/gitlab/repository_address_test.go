package main

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
	"pgregory.net/rapid"
)

// A dot segment anywhere refuses the address: a browser would resolve it to another page than its text says.
func TestAddressWithADotSegmentIsRefused(t *testing.T) {
	a, _ := gitlabAt(t, "https://gitlab.com", testToken, nil)
	const app = "https://gitlab.com/group/app"
	project := map[string]any{"instance_url": "https://gitlab.com", "path": "group/app", "canonical_url": app}
	for _, url := range []string{
		app + "/-/issues/3/../../merge_requests/7",
		app + "/-/issues/3/%2e%2e/%2E%2E/merge_requests/7",
		app + "/-/issues/3/.%2e/4",
		app + "/-/issues/3/.",
		app + "/-/issues/3/%2e",
		app + "/-/issues/3/..%2F4",
		app + "/-/../../other/-/issues/3",
	} {
		if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": url}); code != "refused" {
			t.Errorf("parse %s: %+v %q", url, got, code)
		}
		if got, code := repo[wire.RepoLinkResult](t, a, "link", map[string]any{"url": url, "repo": project}); code != "refused" {
			t.Errorf("link %s: %+v %q", url, got, code)
		}
	}
	// Dots inside a name are part of the name.
	if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": app + "/-/blob/main/..a/.github/b..c"}); code != "" || got.Path != "group/app" {
		t.Errorf("a file with dots in its name: %+v %q", got, code)
	}
}

// The .git suffix is taken off in any case, as Persona's own rules do (repositorywire).
func TestCloneSuffixInAnyCase(t *testing.T) {
	a, _ := gitlabAt(t, "https://gitlab.example.com/code", testToken, nil)
	for _, suffix := range []string{"", ".git", ".GIT", ".Git"} {
		for _, url := range []string{"https://gitlab.example.com/code/group/sub/app" + suffix, "git@gitlab.example.com:group/sub/app" + suffix,
			"ssh://git@gitlab.example.com:2222/group/sub/app" + suffix} {
			got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": url})
			if code != "" || got.Path != "code/group/sub/app" || got.CanonicalURL != "https://gitlab.example.com/code/group/sub/app" || got.DisplayName != "app" {
				t.Errorf("%s: %+v %q", url, got, code)
			}
		}
	}
	for _, url := range []string{"https://gitlab.example.com/code/group/app.git.GIT", "https://gitlab.example.com/code/group/.GIT", "git@gitlab.example.com:group.GIT/app"} {
		if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": url}); code != "refused" {
			t.Errorf("%s: %+v %q", url, got, code)
		}
	}
}

// An address is read exactly when it has no dot segment, and the case of its .git suffix never changes the project.
func TestAddressProperties(t *testing.T) {
	a, _ := gitlabAt(t, "https://gitlab.com", testToken, nil)
	name := rapid.StringMatching(`[a-zA-Z0-9_][a-zA-Z0-9_-]{0,8}`)
	rapid.Check(t, func(t *rapid.T) {
		path := rapid.SliceOfN(name, 2, 5).Draw(t, "path")
		ssh := rapid.Bool().Draw(t, "ssh")
		origin, page := "https://gitlab.com/", ""
		if ssh {
			origin = rapid.SampledFrom([]string{"git@gitlab.com:", "ssh://git@gitlab.com/"}).Draw(t, "origin")
		} else {
			page = rapid.SampledFrom([]string{"", "/-/issues/3", "/-/merge_requests/7/diffs", "/merge_requests/7", "/-/tree/main/a%20b"}).Draw(t, "page")
		}
		suffix := rapid.SampledFrom([]string{".git", ".GIT", ".Git", ".gIt", ".giT"}).Draw(t, "suffix")
		at := func(suffix string) string { return origin + strings.Join(path, "/") + suffix + page }

		want, _, _, err := a.projectAt(at(""))
		if err != nil || want.path != strings.ToLower(strings.Join(path, "/")) {
			t.Fatalf("%s: %+v %v", at(""), want, err)
		}
		for _, s := range []string{".git", suffix} {
			if got, _, _, err := a.projectAt(at(s)); err != nil || got != want {
				t.Fatalf("%s: %+v %v, want %+v", at(s), got, err, want)
			}
		}

		dot := rapid.SampledFrom([]string{".", "..", "%2e", "%2E%2e", ".%2E", "%2e."}).Draw(t, "dot")
		whole := strings.TrimPrefix(at(suffix), origin)
		parts := strings.Split(whole, "/")
		i := rapid.IntRange(0, len(parts)).Draw(t, "at")
		url := origin + strings.Join(append(append(append([]string{}, parts[:i]...), dot), parts[i:]...), "/")
		if got, page, _, err := a.projectAt(url); err == nil {
			t.Fatalf("%s is read as %+v %v", url, got, page)
		}
	})
}

package main

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type roundTrip func(*http.Request) *http.Response

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

// giteaAt is the extension set to the Gitea at base, which answers these API paths without a network; asked are the
// URLs it was sent.
func giteaAt(t *testing.T, base, token string, answers map[string]string) (a *app, asked *[]string) {
	t.Helper()
	base, err := instanceURL(base)
	if err != nil {
		t.Fatal(err)
	}
	asked = &[]string{}
	c := newClient(base, token)
	c.http.Transport = roundTrip(func(r *http.Request) *http.Response {
		url := r.URL.Scheme + "://" + r.URL.Host + r.URL.EscapedPath()
		*asked = append(*asked, url)
		w := httptest.NewRecorder()
		body, ok := answers[strings.TrimPrefix(url, base+"/api/v1/repos/")]
		switch {
		case r.Method != http.MethodGet:
			w.WriteHeader(http.StatusMethodNotAllowed)
		case r.Header.Get("Authorization") != "token "+testToken:
			w.WriteHeader(http.StatusUnauthorized)
		case !ok:
			w.WriteHeader(http.StatusNotFound)
		default:
			_, _ = w.WriteString(body)
		}
		return w.Result()
	})
	return &app{client: c, receipts: newWriteStore("")}, asked
}

// repo calls repo.<method> as Persona does, through the program's namespaces.
func repo[R any](t *testing.T, a *app, method string, params map[string]any) (out R, code string) {
	t.Helper()
	params["contribution"] = repositoryID
	raw, _ := json.Marshal(params)
	got, err := program(a).Namespaces[ext.RepositoryNamespace](t.Context(), method, raw)
	if err != nil {
		var e *ext.Error
		if !errors.As(err, &e) {
			t.Fatalf("repo.%s: an error without a code: %v", method, err)
		}
		return out, e.Code
	}
	return got.(R), ""
}

func TestRepositoryAddresses(t *testing.T) {
	for base, c := range map[string]struct {
		path    string
		good    []string
		refused []string
	}{
		"https://git.example.test": {"team/app",
			[]string{"https://git.example.test/Team/App", "http://git.example.test/team/app.git", "https://git.example.test/team/app/src/branch/main/a%20b",
				"https://git.example.test/team/app/pulls/7", "git@git.example.test:team/app.git", "ssh://git@git.example.test:2222/team/app.git"},
			[]string{"https://git.example.test", "https://git.example.test/team", "https://git.example.test/explore/repos", "https://git.example.test/user/settings",
				"https://git.example.test:3000/team/app", "https://other.example.test/team/app", "https://u:p@git.example.test/team/app",
				"https://git.example.test/team/..", "https://git.example.test/team/app/../other", "ftp://git.example.test/team/app"}},
		"https://git.example.test:3000/code/": {"code/team/app",
			[]string{"https://git.example.test:3000/code/team/app", "https://git.example.test:3000/Code/team/app/issues/3", "git@git.example.test:team/app.git"},
			[]string{"https://git.example.test:3000/team/app", "https://git.example.test/code/team/app"}},
	} {
		a, asked := giteaAt(t, base, "", nil) // an address is read before there is a token
		origin := strings.TrimSuffix(strings.TrimSuffix(base, "/"), "/code")
		for _, url := range c.good {
			got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": url})
			if code != "" || got.InstanceURL != origin || got.Path != c.path || got.CanonicalURL != origin+"/"+c.path || got.DisplayName != "app" ||
				strings.Contains(url, "git@") != (got.CloneURL == url) {
				t.Errorf("%s: %+v %q", url, got, code)
			}
		}
		for _, url := range c.refused {
			if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": url}); code != "refused" {
				t.Errorf("%s: %+v %q", url, got, code)
			}
		}
		if len(*asked) != 0 {
			t.Errorf("reading an address asked Gitea: %v", *asked)
		}
	}
	for _, a := range []*app{newApp(), newFakeGitea(t).app()} { // not set up, and on this machine
		if _, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": "https://git.example.test/team/app"}); code != "refused" {
			t.Errorf("no source: %q", code)
		}
	}
}

func TestRepositoryCheckAndLinks(t *testing.T) {
	const canonical = "https://git.example.test/team/app"
	answers := map[string]string{
		"team/app":           `{"id": 5, "full_name": "Team/App", "private": true}`,
		"team/moved":         `{"id": 6, "full_name": "other/app"}`,
		"team/app/pulls/7":   `{"number": 7, "title": "Fix the build", "state": "closed", "merged": true}`,
		"team/app/issues/3":  `{"number": 3, "title": "It breaks", "state": "open"}`,
		"team/app/issues/4":  `{"number": 5, "title": "Another", "state": "open"}`,
		"team/app/pulls/404": `{"number": 1}`,
	}
	a, asked := giteaAt(t, "https://git.example.test", testToken, answers)
	project := map[string]any{"instance_url": "https://git.example.test", "path": "team/app", "canonical_url": canonical}
	for _, c := range []struct {
		in   map[string]any
		want string // "" when refused
	}{
		{map[string]any{"url": canonical + "/pulls/7/files"}, canonical + "/pulls/7"},
		{map[string]any{"url": canonical + "/issues/3"}, canonical + "/issues/3"},
		{map[string]any{"kind": "pull_request", "number": "7"}, canonical + "/pulls/7"},
		{map[string]any{"kind": "issue", "number": "3"}, canonical + "/issues/3"},
		{map[string]any{"url": canonical}, ""},
		{map[string]any{"url": canonical + "/pulls"}, ""},
		{map[string]any{"url": canonical + "/commits/7"}, ""},
		{map[string]any{"url": "https://git.example.test/team/other/pulls/7"}, ""},
		{map[string]any{"kind": "issue", "number": "0"}, ""},
	} {
		c.in["repo"] = project
		if got, code := repo[wire.RepoLinkResult](t, a, "link", c.in); got.CanonicalURL != c.want || (code == "refused") != (c.want == "") {
			t.Errorf("%v: %+v %q", c.in, got, code)
		}
	}
	if len(*asked) != 0 {
		t.Errorf("reading a link asked Gitea: %v", *asked)
	}
	for url, want := range map[string]string{canonical: "", "https://git.example.test/team/hidden": "not_found", "https://git.example.test/team/moved": "not_found"} {
		if _, code := repo[wire.Empty](t, a, "check", map[string]any{"canonical_url": url}); code != want {
			t.Errorf("check %s: %q, want %q", url, code, want)
		}
	}
	for url, want := range map[string]wire.RepoDescribeResult{canonical + "/pulls/7": {Title: "Fix the build", State: "merged"},
		canonical + "/issues/3": {Title: "It breaks", State: "open"}} {
		if got, code := repo[wire.RepoDescribeResult](t, a, "describe", map[string]any{"canonical_url": url}); code != "" || got != want {
			t.Errorf("%s: %+v %q", url, got, code)
		}
	}
	for url, want := range map[string]string{canonical + "/issues/4": "failed", canonical + "/pulls/404": "failed", canonical + "/pulls/9": "not_found"} {
		if _, code := repo[wire.RepoDescribeResult](t, a, "describe", map[string]any{"canonical_url": url}); code != want {
			t.Errorf("%s: %q, want %q", url, code, want)
		}
	}
	for _, token := range []string{"", "revoked"} {
		a, _ := giteaAt(t, "https://git.example.test", token, answers)
		if _, code := repo[wire.Empty](t, a, "check", map[string]any{"canonical_url": canonical}); code != "not_signed_in" {
			t.Errorf("token %q: %q", token, code)
		}
	}
}

func TestPullRequestStatus(t *testing.T) {
	const sha, merge = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"
	const rest = `, "head": {"ref": "fix/build", "sha": "` + sha + `"}, "base": {"ref": "main"}, "user": {"login": "author"}`
	const same = `"head_sha":"` + sha + `","head_ref":"fix/build","base_ref":"main","author":"author"`
	for _, c := range []struct{ name, answer, want, code string }{
		{"a draft", `"state": "open", "draft": true, "merged_at": null, "merge_commit_sha": null`, `{"state":"open",` + same + `,"readiness":"draft"}`, ""},
		{"ready", `"state": "open", "draft": false`, `{"state":"open",` + same + `,"readiness":"ready"}`, ""},
		{"a Gitea that does not say", `"state": "open"`, `{"state":"open",` + same + `}`, ""},
		{"closed", `"state": "closed", "draft": true, "merged": false`, `{"state":"closed",` + same + `}`, ""},
		{"merged", `"state": "closed", "merged": true, "merge_commit_sha": "` + merge + `", "merged_at": "2026-12-01T16:00:00+08:00"`,
			`{"state":"merged","merge_commit":"` + merge + `",` + same + `,"merged_at":"2026-12-01T16:00:00+08:00"}`, ""},
		{"a state of its own", `"state": "paused"`, "", "failed"},
	} {
		a, _ := giteaAt(t, "https://git.example.test", testToken, map[string]string{"team/app/pulls/7": `{"number": 7, ` + c.answer + rest + `}`})
		got, code := repo[wire.RepoPRStatusResult](t, a, "pr_status", map[string]any{"canonical_url": "https://git.example.test/team/app/pulls/7"})
		raw, _ := json.Marshal(got)
		if code != c.code || code == "" && (string(raw) != c.want || wire.ValidateJSON("RepoPRStatusResult", raw) != nil) {
			t.Errorf("%s: %s %q, want %s", c.name, raw, code, c.want)
		}
	}
	a, _ := giteaAt(t, "https://git.example.test", testToken, nil)
	if _, code := repo[wire.RepoPRStatusResult](t, a, "pr_status", map[string]any{"canonical_url": "https://git.example.test/team/app/issues/7"}); code != "refused" {
		t.Errorf("an issue: %q", code)
	}
}

func TestRepositoryDeclaration(t *testing.T) {
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	items := m.Contributes.RepositoryProviders
	if len(items) != 1 || items[0].ID != repositoryID || !slices.Equal(items[0].Hosts, []string{"config:instance_url"}) ||
		!slices.Equal(items[0].Capabilities, []string{"pr_status"}) {
		t.Fatalf("%+v", items)
	}
}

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

// roundTrip answers the client's requests without a network: the instance keeps its real https address, so that what
// is asked, and with which token, is what GitLab would get.
type roundTrip func(*http.Request) *http.Response

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

// gitlabAt is the extension set to the GitLab at base, which answers these API paths; asked are the URLs it was sent.
func gitlabAt(t *testing.T, base, token string, answers map[string]string) (a *app, asked *[]string) {
	t.Helper()
	api, err := instanceURL(base)
	if err != nil {
		t.Fatal(err)
	}
	asked = &[]string{}
	c := newClient(api, token)
	c.http.Transport = roundTrip(func(r *http.Request) *http.Response {
		*asked = append(*asked, r.URL.Scheme+"://"+r.URL.Host+r.URL.EscapedPath())
		w := httptest.NewRecorder()
		body, ok := answers[strings.TrimPrefix(r.URL.EscapedPath(), strings.TrimPrefix(api, "https://"+r.URL.Host))]
		switch {
		case r.Method != http.MethodGet:
			w.WriteHeader(http.StatusMethodNotAllowed)
		case r.Header.Get("PRIVATE-TOKEN") != testToken:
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
	a, asked := gitlabAt(t, "https://gitlab.com", testToken, nil)
	for url, want := range map[string]string{
		"https://gitlab.com/group/app":                                "group/app",
		"https://gitlab.com/Group/Sub/Team/App.git":                   "group/sub/team/app",
		"http://gitlab.com/group/app/":                                "group/app",
		"https://gitlab.com:443/group/app":                            "group/app",
		"https://gitlab.com/group/sub/app/-/merge_requests/7":         "group/sub/app",
		"https://gitlab.com/group/sub/app/-/tree/main/docs%20and?x=1": "group/sub/app",
		"https://gitlab.com/group/app/merge_requests/7":               "group/app",
		"git@gitlab.com:group/sub/app.git":                            "group/sub/app",
		"ssh://git@altssh.gitlab.com:443/group/app.git":               "group/app",
	} {
		got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": url})
		if code != "" || got.Path != want || got.InstanceURL != "https://gitlab.com" || got.CanonicalURL != "https://gitlab.com/"+want {
			t.Errorf("%s: %+v %s", url, got, code)
		}
		if ssh := strings.Contains(url, "git@"); ssh != (got.CloneURL == url) || !ssh && got.CloneURL != "" {
			t.Errorf("%s: clone from %q", url, got.CloneURL)
		}
	}
	if got, _ := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": "https://gitlab.com/group/app"}); got.DisplayName != "app" {
		t.Errorf("name %q", got.DisplayName)
	}
	for _, url := range []string{"https://gitlab.com", "https://gitlab.com/group", "https://gitlab.com/-/profile", "https://gitlab.com/group/../app",
		"https://gitlab.com/group/%2e%2e/app", "https://gitlab.com/group/a%2Fb", "https://gitlab.com/group/~app", "https://altssh.gitlab.com/group/app",
		"https://user:pw@gitlab.com/group/app", "https://gitlab.com:8443/group/app", "https://gitlab.example.com/group/app", "ftp://gitlab.com/group/app", "git@gitlab.com"} {
		if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": url}); code != "refused" {
			t.Errorf("%s: %+v %q", url, got, code)
		}
	}
	if len(*asked) != 0 {
		t.Errorf("reading an address asked GitLab: %v", *asked)
	}
}

// A private project in a subgroup is found with the token, under its full path; without access it is not_found, and
// without a working token not_signed_in.
func TestRepositoryCheckPrivateProjects(t *testing.T) {
	answers := map[string]string{
		"/projects/group%2Fsub%2Fapp": `{"id": 17, "path_with_namespace": "Group/Sub/App", "visibility": "private"}`,
		"/projects/group%2Fmoved":     `{"id": 18, "path_with_namespace": "group/elsewhere"}`,
	}
	a, asked := gitlabAt(t, "https://gitlab.com", testToken, answers)
	for path, want := range map[string]string{"group/sub/app": "", "group/hidden": "not_found", "group/moved": "not_found"} {
		if _, code := repo[wire.Empty](t, a, "check", map[string]any{"canonical_url": "https://gitlab.com/" + path}); code != want {
			t.Errorf("%s: %q, want %q", path, code, want)
		}
	}
	if !slices.Contains(*asked, "https://gitlab.com/api/v4/projects/group%2Fsub%2Fapp") {
		t.Errorf("asked %v", *asked)
	}
	for _, token := range []string{"", "revoked"} {
		a, _ := gitlabAt(t, "https://gitlab.com", token, answers)
		if _, code := repo[wire.Empty](t, a, "check", map[string]any{"canonical_url": "https://gitlab.com/group/sub/app"}); code != "not_signed_in" {
			t.Errorf("token %q: %q", token, code)
		}
		if token != "" && a.status()["state"] != "not_signed_in" {
			t.Errorf("the connector does not say so: %v", a.status())
		}
	}
}

func TestRepositoryLinks(t *testing.T) {
	a, asked := gitlabAt(t, "https://gitlab.com", testToken, map[string]string{
		"/projects/group%2Fsub%2Fapp/merge_requests/7": `{"iid": 7, "title": "Fix the build", "state": "opened"}`,
		"/projects/group%2Fsub%2Fapp/merge_requests/8": `{"iid": 9, "title": "Another", "state": "opened"}`,
		"/projects/group%2Fsub%2Fapp/issues/3":         `{"iid": 3, "title": "It breaks", "state": "closed"}`,
	})
	const canonical = "https://gitlab.com/group/sub/app"
	project := map[string]any{"instance_url": "https://gitlab.com", "path": "group/sub/app", "canonical_url": canonical}
	for _, c := range []struct {
		in         map[string]any
		kind, want string
	}{
		{map[string]any{"url": "https://gitlab.com/Group/sub/app/-/merge_requests/7"}, "pull_request", canonical + "/-/merge_requests/7"},
		{map[string]any{"url": canonical + "/-/merge_requests/7/diffs"}, "pull_request", canonical + "/-/merge_requests/7"},
		{map[string]any{"url": canonical + "/merge_requests/7"}, "pull_request", canonical + "/-/merge_requests/7"},
		{map[string]any{"url": canonical + "/-/issues/3"}, "issue", canonical + "/-/issues/3"},
		{map[string]any{"kind": "pull_request", "number": "7"}, "pull_request", canonical + "/-/merge_requests/7"},
		{map[string]any{"kind": "issue", "number": "3"}, "issue", canonical + "/-/issues/3"},
	} {
		c.in["repo"] = project
		got, code := repo[wire.RepoLinkResult](t, a, "link", c.in)
		if code != "" || got.Kind != c.kind || got.CanonicalURL != c.want {
			t.Errorf("%v: %+v %q", c.in, got, code)
		}
	}
	for _, in := range []map[string]any{{"url": canonical}, {"url": canonical + "/-/pipelines/7"}, {"url": canonical + "/-/issues/0"},
		{"url": "https://gitlab.com/group/other/-/issues/3"}, {"kind": "commit", "number": "3"}, {"kind": "issue", "number": "x"}} {
		in["repo"] = project
		if got, code := repo[wire.RepoLinkResult](t, a, "link", in); code != "refused" {
			t.Errorf("%v: %+v %q", in, got, code)
		}
	}
	if len(*asked) != 0 {
		t.Errorf("reading a link asked GitLab: %v", *asked)
	}
	for url, want := range map[string]wire.RepoDescribeResult{
		canonical + "/-/merge_requests/7": {Title: "Fix the build", State: "open"},
		canonical + "/-/issues/3":         {Title: "It breaks", State: "closed"},
	} {
		if got, code := repo[wire.RepoDescribeResult](t, a, "describe", map[string]any{"canonical_url": url}); code != "" || got != want {
			t.Errorf("%s: %+v %q", url, got, code)
		}
	}
	for url, want := range map[string]string{canonical + "/-/merge_requests/8": "failed", canonical + "/-/issues/99": "not_found", canonical: "refused"} {
		if _, code := repo[wire.RepoDescribeResult](t, a, "describe", map[string]any{"canonical_url": url}); code != want {
			t.Errorf("%s: %q, want %q", url, code, want)
		}
	}
}

func TestMergeRequestStatus(t *testing.T) {
	const sha, merge = "0123456789abcdef0123456789abcdef01234567", "89abcdef0123456789abcdef0123456789abcdef"
	rest := `, "sha": "` + sha + `", "source_branch": "fix/build", "target_branch": "main", "author": {"username": "author"}`
	base := wire.RepoPRStatusResult{HeadSha: sha, HeadRef: "fix/build", BaseRef: "main", Author: "author"}
	with := func(change func(*wire.RepoPRStatusResult)) wire.RepoPRStatusResult {
		out := base
		change(&out)
		return out
	}
	for _, c := range []struct {
		name, answer string
		want         wire.RepoPRStatusResult
		code         string
	}{
		{"a draft", `"state": "opened", "draft": true, "merged_at": null, "merge_commit_sha": null`,
			with(func(r *wire.RepoPRStatusResult) { r.State, r.Readiness = "open", "draft" }), ""},
		{"ready", `"state": "opened", "draft": false`, with(func(r *wire.RepoPRStatusResult) { r.State, r.Readiness = "open", "ready" }), ""},
		{"an older GitLab's draft", `"state": "opened", "work_in_progress": true`,
			with(func(r *wire.RepoPRStatusResult) { r.State, r.Readiness = "open", "draft" }), ""},
		{"no word about a draft", `"state": "opened"`, with(func(r *wire.RepoPRStatusResult) { r.State = "open" }), ""},
		{"being merged", `"state": "locked", "draft": false`, with(func(r *wire.RepoPRStatusResult) { r.State = "open" }), ""},
		{"closed", `"state": "closed", "draft": true`, with(func(r *wire.RepoPRStatusResult) { r.State = "closed" }), ""},
		{"merged", `"state": "merged", "merge_commit_sha": "` + merge + `", "squash_commit_sha": "` + sha + `", "merged_at": "2026-12-01T08:00:00.500Z"`,
			with(func(r *wire.RepoPRStatusResult) {
				r.State, r.MergeCommit, r.MergedAt = "merged", merge, "2026-12-01T08:00:00.5Z"
			}), ""},
		{"squashed without a merge commit", `"state": "merged", "merge_commit_sha": null, "squash_commit_sha": "` + merge + `", "merged_at": null`,
			with(func(r *wire.RepoPRStatusResult) { r.State, r.MergeCommit = "merged", merge }), ""},
		{"a state of its own", `"state": "paused"`, wire.RepoPRStatusResult{}, "failed"},
	} {
		a, _ := gitlabAt(t, "https://gitlab.com", testToken, map[string]string{"/projects/group%2Fsub%2Fapp/merge_requests/7": `{"iid": 7, ` + c.answer + rest + `}`})
		got, code := repo[wire.RepoPRStatusResult](t, a, "pr_status", map[string]any{"canonical_url": "https://gitlab.com/group/sub/app/-/merge_requests/7"})
		gotJSON, _ := json.Marshal(got)
		wantJSON, _ := json.Marshal(c.want)
		if code != c.code || string(gotJSON) != string(wantJSON) {
			t.Errorf("%s: %s %q, want %s %q", c.name, gotJSON, code, wantJSON, c.code)
		}
		if code == "" {
			if err := wire.ValidateJSON("RepoPRStatusResult", gotJSON); err != nil {
				t.Errorf("%s: %v", c.name, err)
			}
		}
	}
	a, asked := gitlabAt(t, "https://gitlab.com", testToken, nil)
	if _, code := repo[wire.RepoPRStatusResult](t, a, "pr_status", map[string]any{"canonical_url": "https://gitlab.com/group/app/-/issues/7"}); code != "refused" || len(*asked) != 0 {
		t.Errorf("an issue: %q %v", code, *asked)
	}
}

// The instance in the settings, on its own port and under a path. Its token goes there and nowhere else, and an address
// is read before there is a token.
func TestSelfManagedInstance(t *testing.T) {
	const base = "https://git.example.test:8443/code"
	a, asked := gitlabAt(t, base, testToken, map[string]string{
		"/projects/group%2Fsub%2Fapp":                  `{"id": 17, "path_with_namespace": "group/sub/app"}`,
		"/projects/group%2Fsub%2Fapp/merge_requests/7": `{"iid": 7, "title": "Fix the build", "state": "opened", "draft": true}`,
	})
	const canonical = base + "/group/sub/app"
	for url, clone := range map[string]string{canonical: "", "https://GIT.example.test:8443/Code/group/sub/app/-/merge_requests/7": "",
		"ssh://git@git.example.test:2222/group/sub/app.git": "ssh://git@git.example.test:2222/group/sub/app.git",
		"git@git.example.test:group/sub/app.git":            "git@git.example.test:group/sub/app.git"} {
		got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": url})
		if code != "" || got.InstanceURL != "https://git.example.test:8443" || got.Path != "code/group/sub/app" || got.CanonicalURL != canonical || got.CloneURL != clone {
			t.Errorf("%s: %+v %q", url, got, code)
		}
	}
	for _, url := range []string{"https://git.example.test/code/group/app", "https://git.example.test:9443/code/group/app", "https://git.example.test:8443/group/app",
		"https://git.example.test:8443/code/group", "https://other.example.test:8443/code/group/app"} {
		if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": url}); code != "refused" {
			t.Errorf("%s: %+v %q", url, got, code)
		}
	}
	if _, code := repo[wire.Empty](t, a, "check", map[string]any{"canonical_url": canonical}); code != "" {
		t.Errorf("check: %q", code)
	}
	if got, code := repo[wire.RepoPRStatusResult](t, a, "pr_status", map[string]any{"canonical_url": canonical + "/-/merge_requests/7"}); code != "" ||
		got.State != "open" || got.Readiness != "draft" {
		t.Errorf("status: %+v %q", got, code)
	}
	sent := len(*asked)
	for method, url := range map[string]string{"check": "https://gitlab.com/group/app", "describe": "https://gitlab.com/group/app/-/issues/3",
		"pr_status": "https://gitlab.com/group/app/-/merge_requests/7"} {
		if _, err := program(a).Namespaces[ext.RepositoryNamespace](t.Context(), method,
			json.RawMessage(`{"contribution": "gitlab", "canonical_url": "`+url+`"}`)); err == nil || err.(*ext.Error).Code != "refused" {
			t.Errorf("%s on gitlab.com with this instance's token: %v", method, err)
		}
	}
	if len(*asked) != sent {
		t.Errorf("the token went elsewhere: %v", (*asked)[sent:])
	}
	for _, url := range *asked {
		if !strings.HasPrefix(url, base+"/api/v4/") {
			t.Errorf("asked %s", url)
		}
	}
	unsigned, _ := gitlabAt(t, base, "", nil)
	if got, code := repo[wire.RepoParseResult](t, unsigned, "parse", map[string]any{"url": canonical}); code != "" || got.CanonicalURL != canonical {
		t.Errorf("without a token: %+v %q", got, code)
	}
	local, _ := gitlabAt(t, "http://127.0.0.1:8080", testToken, nil)
	if _, code := repo[wire.RepoParseResult](t, local, "parse", map[string]any{"url": "https://127.0.0.1:8080/group/app"}); code != "refused" {
		t.Errorf("an instance on this machine is no source: %q", code)
	}
}

func TestRepositoryDeclaration(t *testing.T) {
	var m wire.Manifest
	if err := json.Unmarshal(manifest, &m); err != nil {
		t.Fatal(err)
	}
	items := m.Contributes.RepositoryProviders
	if len(items) != 1 || items[0].ID != repositoryID || !slices.Equal(items[0].Hosts, []string{"gitlab.com", "altssh.gitlab.com", "config:instance_url"}) ||
		!slices.Equal(items[0].Capabilities, []string{"pr_status"}) {
		t.Fatalf("%+v", items)
	}
}

// Started without a token, the extension still reads addresses on the instance in its settings.
func TestInstanceIsKnownBeforeTheToken(t *testing.T) {
	a := newApp()
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config: json.RawMessage(`{"instance_url": "https://git.example.test"}`)}}, nil); err != nil {
		t.Fatal(err)
	}
	const canonical = "https://git.example.test/group/app"
	if got, code := repo[wire.RepoParseResult](t, a, "parse", map[string]any{"url": canonical}); code != "" || got.CanonicalURL != canonical {
		t.Errorf("%+v %q", got, code)
	}
	if _, code := repo[wire.Empty](t, a, "check", map[string]any{"canonical_url": canonical}); code != "not_signed_in" || a.status()["state"] != "not_configured" {
		t.Errorf("%q %v", code, a.status())
	}
}

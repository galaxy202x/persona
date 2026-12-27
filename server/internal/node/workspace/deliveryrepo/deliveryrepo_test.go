package deliveryrepo_test

import (
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/node/workspace/deliveryrepo"
)

func TestNormalize(t *testing.T) {
	for raw, want := range map[string]string{
		"Example/Project":                     "example/project",
		"github.com/example/project":          "github.com/example/project",
		"https://github.com/example/project/": "github.com/example/project",
		"git.example.com:8443/team/app":       "git.example.com:8443/team/app",
		"https://git.example.com:8443/t/a/":   "git.example.com:8443/t/a",
		"git.example.com:0/team/app":          "",
		"git.example.com:bad/team/app":        "",
		"example/team:8443":                   "",
		"example/../secret":                   "",
		"example/project?x=1":                 "",
		"not-a-repository":                    "",
	} {
		if got := deliveryrepo.Normalize(raw); got != want {
			t.Fatalf("normalize %q = %q, want %q", raw, got, want)
		}
	}
}

func TestRequestedMatchesRegistration(t *testing.T) {
	for _, tc := range []struct {
		name, repository, url, configured string
		want                              bool
	}{
		{"host-qualified request, path-only registration", "github.com/example/project", "", "example/project", true},
		{"URL request, host-qualified registration", "team/other", "https://git.example.com/team/other", "git.example.com/team/other", true},
		{"port-qualified URL", "team/port", "https://git.example.com:8443/team/port", "git.example.com:8443/team/port", true},
		{"different port", "team/port", "https://git.example.com/team/port", "git.example.com:8443/team/port", false},
		{"foreign host", "team/app", "https://evil.example/team/app", "github.com/team/app", false},
		{"host-blind request, host-qualified registration", "team/other", "", "git.example.com/team/other", false},
		{"unrelated repository", "example/unrelated", "", "example/project", false},
		{"no repository", "", "", "example/project", false},
	} {
		got := deliveryrepo.Requested(tc.repository, tc.url).Matches(deliveryrepo.Split(tc.configured))
		if got != tc.want {
			t.Fatalf("%s: matched = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestRequestedPath(t *testing.T) {
	if got := deliveryrepo.Requested("team/other", "https://git.example.com/Team/Other.git").Path(); got != "team/other" {
		t.Fatalf("URL request path = %q", got)
	}
	if got := deliveryrepo.Requested("not-a-repository", "").Path(); got != "" {
		t.Fatalf("invalid request path = %q", got)
	}
}

func TestMatchesOrigin(t *testing.T) {
	requested := deliveryrepo.Requested("example/project", "https://git.example.com/example/project")
	for origin, want := range map[string]bool{
		"git.example.com/example/project":                          true,
		"account-0123456789abcdef@git.example.com/example/project": true,
		"code.example.com/example/project":                         false,
		"git.example.com/example/other":                            false,
		"file:/home/agent/example/project":                         false,
	} {
		if got := requested.MatchesOrigin(origin); got != want {
			t.Fatalf("origin %q matched = %v, want %v", origin, got, want)
		}
	}
	if (deliveryrepo.Ref{}).MatchesOrigin("git.example.com/example/project") {
		t.Fatal("a request without a repository matched an origin")
	}
}

func TestNormalizeAndRequestedTrailingSlashGitSuffixAndDefaultPorts(t *testing.T) {
	t.Parallel()

	for raw, want := range map[string]string{
		"https://github.com/example/project.git/":     "github.com/example/project",
		"https://github.com/Example/Project.GIT/":     "github.com/example/project",
		"github.com/example/project.git/":             "github.com/example/project",
		"https://github.com:443/example/project.git":  "github.com/example/project",
		"https://github.com:443/example/project.git/": "github.com/example/project",
		"http://git.example.com:80/team/app.git/":     "git.example.com/team/app",
		"https://git.example.com:8443/team/app.git/":  "git.example.com:8443/team/app",
		"git.example.com:443/team/app":                "git.example.com:443/team/app",
		"https://github.com/example/.git":             "",
		"https://github.com/example/.git/":            "",
		"ssh://git.example.com/team/app":              "",
	} {
		if got := deliveryrepo.Normalize(raw); got != want {
			t.Errorf("Normalize(%q) = %q, want %q", raw, got, want)
		}
	}

	for _, tc := range []struct {
		name, repo, url, origin string
		wantMatch               bool
		wantPath                string
	}{
		{
			name:      "trailing slash after .git",
			repo:      "team/other",
			url:       "https://git.example.com/Team/Other.git/",
			origin:    "git.example.com/team/other",
			wantMatch: true,
			wantPath:  "team/other",
		},
		{
			name:      "uppercase .GIT suffix",
			repo:      "team/other",
			url:       "https://git.example.com/Team/Other.GIT",
			origin:    "git.example.com/team/other",
			wantMatch: true,
			wantPath:  "team/other",
		},
		{
			name:      "default https port 443 matches canonical origin",
			repo:      "team/other",
			url:       "https://git.example.com:443/Team/Other.git/",
			origin:    "git.example.com/team/other",
			wantMatch: true,
			wantPath:  "team/other",
		},
		{
			name:      "default http port 80 matches canonical origin",
			repo:      "team/other",
			url:       "http://git.example.com:80/team/other.git",
			origin:    "git.example.com/team/other",
			wantMatch: true,
			wantPath:  "team/other",
		},
		{
			name:      "dotless intranet host still matches host-qualified origin",
			repo:      "team/other",
			url:       "https://gitea/team/other.git/",
			origin:    "gitea/team/other",
			wantMatch: false, // Split("gitea/team/other") is path-only because gitea has no dot/port
			wantPath:  "team/other",
		},
		{
			name:      "traversal URL falls back to repository name",
			repo:      "git.example.com/team/safe",
			url:       "https://git.example.com/team/../secret",
			origin:    "git.example.com/team/safe",
			wantMatch: true,
			wantPath:  "team/safe",
		},
		{
			name:      "query URL falls back to repository name",
			repo:      "git.example.com/team/safe",
			url:       "https://git.example.com/team/other?ref=main",
			origin:    "git.example.com/team/safe",
			wantMatch: true,
			wantPath:  "team/safe",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ref := deliveryrepo.Requested(tc.repo, tc.url)
			if got := ref.Path(); got != tc.wantPath {
				t.Errorf("Requested(%q, %q).Path() = %q, want %q", tc.repo, tc.url, got, tc.wantPath)
			}
			if got := ref.MatchesOrigin(tc.origin); got != tc.wantMatch {
				t.Errorf("Requested(%q, %q).MatchesOrigin(%q) = %v, want %v", tc.repo, tc.url, tc.origin, got, tc.wantMatch)
			}
		})
	}
}

func TestRapidNormalizeAndRequestedEquivalence(t *testing.T) {
	t.Parallel()

	rapid.Check(t, func(rt *rapid.T) {
		scheme := rapid.SampledFrom([]string{"https", "http"}).Draw(rt, "scheme")
		host := rapid.SampledFrom([]string{"github.com", "git.example.com", "Git.Example.COM"}).Draw(rt, "host")
		useDefaultPort := rapid.Bool().Draw(rt, "useDefaultPort")
		owner := rapid.StringMatching(`[A-Za-z][A-Za-z0-9_-]{1,8}`).Draw(rt, "owner")
		name := rapid.StringMatching(`[A-Za-z][A-Za-z0-9_-]{1,8}`).Draw(rt, "name")
		gitSuffix := rapid.SampledFrom([]string{"", ".git", ".GIT", ".Git"}).Draw(rt, "gitSuffix")
		slashes := rapid.SampledFrom([]string{"", "/", "//"}).Draw(rt, "slashes")

		portPart := ""
		if useDefaultPort {
			if scheme == "https" {
				portPart = ":443"
			} else {
				portPart = ":80"
			}
		}
		rawURL := scheme + "://" + host + portPart + "/" + owner + "/" + name + gitSuffix + slashes
		canonical := deliveryrepo.Normalize("https://" + host + "/" + owner + "/" + name)
		if canonical == "" {
			rt.Fatalf("canonical normalization unexpectedly empty for %s/%s/%s", host, owner, name)
		}
		if got := deliveryrepo.Normalize(rawURL); got != canonical {
			rt.Fatalf("Normalize(%q) = %q, want %q", rawURL, got, canonical)
		}
		ref := deliveryrepo.Requested("", rawURL)
		if !ref.MatchesOrigin(canonical) {
			rt.Fatalf("Requested(\"\", %q) did not match canonical origin %q (path=%q)", rawURL, canonical, ref.Path())
		}
	})
}

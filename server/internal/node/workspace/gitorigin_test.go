package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestGitIdentityCanonicalOrigin(t *testing.T) {
	for _, remote := range []string{"git@example.com:team/app.git", "ssh://git@example.com/team/app.git", "https://example.com/team/app.git", "https://credential:password@example.com/team/app.git", "ssh://git@example.com:22/team/app.git", "https://example.com:443/team/app"} {
		if got := CanonicalGitOrigin(remote, t.TempDir()); got != "example.com/team/app" || strings.Contains(got, "credential") || strings.Contains(got, "password") {
			t.Errorf("canonical origin did not remove transport credentials: %q", got)
		}
	}
	for _, remote := range []string{"https://example.com/team/other.git", "git@example.net:team/app.git", "ssh://git@example.com:2222/team/app.git"} {
		if got := CanonicalGitOrigin(remote, t.TempDir()); got == "example.com/team/app" || got == "" {
			t.Errorf("distinct origin collapsed: %q", got)
		}
	}
	if a, b := CanonicalGitOrigin("alice@example.com:app.git", "/tmp"), CanonicalGitOrigin("bob@example.com:app.git", "/tmp"); a == b || strings.Contains(a, "alice") {
		t.Fatal("custom SSH home identities collapsed or exposed the account")
	}
	for _, remote := range []string{"https://example.com/team/app?token=secret", "https://example.com/team/app#secret", "https://example.com/team/../app", "ext::command"} {
		if got := CanonicalGitOrigin(remote, t.TempDir()); got != "" {
			t.Errorf("unsupported origin accepted: %q", got)
		}
	}
	root := t.TempDir()
	remote := filepath.Join(root, "origin.git")
	if err := os.MkdirAll(remote, 0o700); err != nil {
		t.Fatal(err)
	}
	if a, b := CanonicalGitOrigin("origin.git", root), CanonicalGitOrigin("file://"+remote, root); a != b {
		t.Fatalf("local origins differ: %q %q", a, b)
	}
}

func TestCanonicalGitOriginIPv6FileAndDotGit(t *testing.T) {
	root := t.TempDir()

	for _, remote := range []string{
		"https://[2001:db8::1]/team/app.git",
		"https://[2001:db8::1]:443/team/app.GIT",
		"ssh://git@[2001:db8::1]:22/team/app.Git/",
		"http://[2001:db8::1]:80/team/app",
		"git://[2001:db8::1]:9418/team/app.git",
	} {
		if got := CanonicalGitOrigin(remote, root); got != "[2001:db8::1]/team/app" {
			t.Errorf("CanonicalGitOrigin(%q) = %q, want %q", remote, got, "[2001:db8::1]/team/app")
		}
	}
	if got := CanonicalGitOrigin("https://[2001:db8::1]:8443/team/app.GIT", root); got != "[2001:db8::1]:8443/team/app" {
		t.Errorf("CanonicalGitOrigin(IPv6 custom port) = %q, want %q", got, "[2001:db8::1]:8443/team/app")
	}

	for _, remote := range []string{
		"https://example.com/team/app.GIT",
		"https://example.com/team/app.Git/",
		"git@example.com:team/app.GIT",
	} {
		if got := CanonicalGitOrigin(remote, root); got != "example.com/team/app" {
			t.Errorf("CanonicalGitOrigin(%q) = %q, want %q", remote, got, "example.com/team/app")
		}
	}

	localRepo := filepath.Join(root, "origin.git")
	if err := os.MkdirAll(localRepo, 0o700); err != nil {
		t.Fatal(err)
	}
	wantLocal := CanonicalGitOrigin("file://"+localRepo, root)
	for _, remote := range []string{
		"file://localhost" + localRepo,
		"file://LOCALHOST" + localRepo,
		"file://LocalHost" + localRepo,
	} {
		if got := CanonicalGitOrigin(remote, root); got != wantLocal {
			t.Errorf("CanonicalGitOrigin(%q) = %q, want %q", remote, got, wantLocal)
		}
	}

	for _, bad := range []string{
		"file://localhost",
		"file://LOCALHOST",
		"file://",
		"https://example.com/..",
		"https://example.com/.",
		"https://example.com/../repo.git",
		"https://example.com/team/app/.git",
		"git@example.com:../repo.git",
		"git@example.com:..",
		"git@example.com:.",
	} {
		if got := CanonicalGitOrigin(bad, root); got != "" {
			t.Errorf("CanonicalGitOrigin(%q) = %q, want empty", bad, got)
		}
	}
}

func TestCanonicalGitOriginProperty(t *testing.T) {
	root := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		org := rapid.StringMatching(`[a-z][a-z0-9-]{0,8}`).Draw(rt, "org")
		repo := rapid.StringMatching(`[a-z][a-z0-9-]{0,8}`).Draw(rt, "repo")
		ext := rapid.SampledFrom([]string{"", ".git", ".GIT", ".Git", ".gIt"}).Draw(rt, "ext")
		trail := rapid.SampledFrom([]string{"", "/", "//"}).Draw(rt, "trail")
		ipv6 := rapid.Bool().Draw(rt, "ipv6")
		customPort := rapid.Bool().Draw(rt, "customPort")

		hostRaw := "Example.COM"
		wantHost := "example.com"
		if ipv6 {
			hostRaw = "[2001:DB8::1]"
			wantHost = "[2001:db8::1]"
		}
		scheme := rapid.SampledFrom([]string{"https", "http", "ssh", "git"}).Draw(rt, "scheme")
		defaultPort := map[string]string{"https": "443", "http": "80", "ssh": "22", "git": "9418"}[scheme]
		portSpec := ""
		if customPort {
			portSpec = ":8443"
			wantHost += ":8443"
		} else if rapid.Bool().Draw(rt, "includeDefaultPort") {
			portSpec = ":" + defaultPort
		}

		remote := fmt.Sprintf("%s://%s%s/%s/%s%s%s", scheme, hostRaw, portSpec, org, repo, ext, trail)
		got := CanonicalGitOrigin(remote, root)
		want := fmt.Sprintf("%s/%s/%s", wantHost, org, repo)
		if got != want {
			rt.Fatalf("CanonicalGitOrigin(%q) = %q, want %q", remote, got, want)
		}

		// Leading dot-segment traversal must always be rejected.
		bad := fmt.Sprintf("%s://%s/../%s/%s%s", scheme, hostRaw, org, repo, ext)
		if badGot := CanonicalGitOrigin(bad, root); badGot != "" {
			rt.Fatalf("CanonicalGitOrigin(%q) = %q, want empty", bad, badGot)
		}
	})
}

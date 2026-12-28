package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestNormalizeEnvBoundaries(t *testing.T) {
	maxEnv := strings.Repeat("a", maxEnvLen)
	for _, tc := range []struct {
		name string
		raw  string
		want string
		ok   bool
	}{
		{"simple", "prod", "prod", true},
		{"trim and lower", " Prod ", "prod", true},
		{"upper", "PROD", "prod", true},
		{"single letter", "a", "a", true},
		{"allowed punctuation", "a0_-", "a0_-", true},
		{"max length", maxEnv, maxEnv, true},
		{"over max length", strings.Repeat("a", maxEnvLen+1), "", false},
		{"leading digit", "1prod", "", false},
		{"leading hyphen", "-prod", "", false},
		{"leading underscore", "_prod", "", false},
		{"dot rejected", "prod.1", "", false},
		{"space inside", "prod 1", "", false},
		{"newline control", "prod\n", "", false},
		{"nul control", "prod\x00", "", false},
		{"del control", "prod\x7f", "", false},
		{"reserved local hub", "local_hub", "", false},
		{"reserved padded", " Local_Hub ", "", false},
		{"empty", "", "", false},
		{"spaces only", "   ", "", false},
		{"non-ascii", "prod" + string([]byte{0xc3, 0xa9}), "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := normalizeEnv(tc.raw)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("normalizeEnv(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestNormalizeRepoBoundaries(t *testing.T) {
	label63 := strings.Repeat("a", 63)
	host253 := label63 + "." + label63 + "." + label63 + "." + strings.Repeat("a", 61)
	host254 := label63 + "." + label63 + "." + label63 + "." + strings.Repeat("a", 62)
	repo512 := "gitlab.com/" + strings.Repeat("a", 512-len("gitlab.com/"))
	repo513 := "gitlab.com/" + strings.Repeat("a", 513-len("gitlab.com/"))
	for _, tc := range []struct {
		name string
		raw  string
		want string
		ok   bool
	}{
		{"canonical", "gitlab.com/acme/svc", "gitlab.com/acme/svc", true},
		{"host lowercased", "GitLab.com/acme/svc", "gitlab.com/acme/svc", true},
		{"trimmed", " gitlab.com/acme/svc ", "gitlab.com/acme/svc", true},
		{"path case preserved", "gitlab.com/Acme/Svc", "gitlab.com/Acme/Svc", true},
		{"nested path", "gitlab.com/a/b/c", "gitlab.com/a/b/c", true},
		{"single label host", "localhost/a/b", "localhost/a/b", true},
		{"hyphenated host", "my-host.example.com/a/b", "my-host.example.com/a/b", true},
		{"label 63", label63 + ".com/a/b", label63 + ".com/a/b", true},
		{"label 64", strings.Repeat("a", 64) + ".com/a/b", "", false},
		{"host length 253", host253 + "/a/b", host253 + "/a/b", true},
		{"host length 254", host254 + "/a/b", "", false},
		{"repo length 512", repo512, repo512, true},
		{"repo length 513", repo513, "", false},
		{"missing slash", "gitlab.com", "", false},
		{"empty host", "/acme/svc", "", false},
		{"empty path", "gitlab.com/", "", false},
		{"empty segment", "gitlab.com/a//b", "", false},
		{"dot segment", "gitlab.com/a/./b", "", false},
		{"dotdot segment", "gitlab.com/a/../b", "", false},
		{"backslash segment", "gitlab.com/a\\b", "", false},
		{"space in path", "gitlab.com/a b", "", false},
		{"newline control", "gitlab.com/a\nb", "", false},
		{"non-ascii path", "gitlab.com/a" + string([]byte{0xc3, 0xa9}), "", false},
		{"ipv4 host", "127.0.0.1/a/b", "", false},
		{"short ipv4 host", "127.1/a/b", "", false},
		{"hex host", "0x7f/a/b", "", false},
		{"hex last label", "example.0x1f/a/b", "", false},
		{"numeric last label", "example.123/a/b", "", false},
		{"trailing dot host", "gitlab.com./a/b", "", false},
		{"wildcard host", "*.gitlab.com/a/b", "", false},
		{"scheme", "https://gitlab.com/a/b", "", false},
		{"port", "gitlab.com:443/a/b", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := normalizeRepo(tc.raw)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("normalizeRepo(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestSanitizeAndURLBoundaries(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	t.Run("full commit sha", func(t *testing.T) {
		for _, tc := range []struct {
			raw  string
			want bool
		}{
			{shaA, true},
			{strings.ToUpper(shaA), false},
			{shaA[:39], false},
			{shaA + "0", false},
			{"g" + shaA[1:], false},
			{"", false},
			{shaA + "\n", false},
		} {
			if got := isFullCommitSHA(tc.raw); got != tc.want {
				t.Fatalf("isFullCommitSHA(%q) = %v, want %v", tc.raw, got, tc.want)
			}
		}
	})

	t.Run("running version", func(t *testing.T) {
		accented := string([]byte{0xc3, 0xa9})
		for _, tc := range []struct {
			raw  string
			want string
		}{
			{"1.2.3", "1.2.3"},
			{" 1.2.3 ", "1.2.3"},
			{"", ""},
			{"   ", ""},
			{strings.Repeat("v", maxRunningVersion), strings.Repeat("v", maxRunningVersion)},
			{strings.Repeat("v", maxRunningVersion+1), ""},
			{strings.Repeat(accented, maxRunningVersion), strings.Repeat(accented, maxRunningVersion)},
			{strings.Repeat(accented, maxRunningVersion+1), ""},
			{"1.0\nbad", ""},
			{"1.0\tbad", ""},
			{"1.0\x00", ""},
			{"1.0\x1b[31m", ""},
		} {
			if got := sanitizeRunningVersion(tc.raw); got != tc.want {
				t.Fatalf("sanitizeRunningVersion(%q) = %q, want %q", tc.raw, got, tc.want)
			}
		}
	})

	t.Run("target url", func(t *testing.T) {
		prefix := "https://example.com/"
		maxURL := prefix + strings.Repeat("a", maxTargetURLLen-len(prefix))
		for _, tc := range []struct {
			name string
			raw  string
			want string
		}{
			{"https", "https://example.com/path", "https://example.com/path"},
			{"trimmed", " https://example.com/path ", "https://example.com/path"},
			{"query and fragment", "https://example.com/a?b=1#c", "https://example.com/a?b=1#c"},
			{"http rejected", "http://example.com", ""},
			{"credentials rejected", "https://user:pass@example.com", ""},
			{"userinfo rejected", "https://user@example.com", ""},
			{"empty host", "https://", ""},
			{"path only", "https:///path", ""},
			{"javascript rejected", "javascript:alert(1)", ""},
			{"space inside", "https://example.com/a b", ""},
			{"newline control", "https://example.com/a\nb", ""},
			{"max length", maxURL, maxURL},
			{"over max length", maxURL + "a", ""},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := sanitizeTargetURL(tc.raw); got != tc.want {
					t.Fatalf("sanitizeTargetURL(%q) = %q, want %q", tc.raw, got, tc.want)
				}
			})
		}
	})

	t.Run("pr url", func(t *testing.T) {
		prefix := "https://gitlab.com/mr/"
		maxURL := prefix + strings.Repeat("a", maxTargetURLLen-len(prefix))
		for _, tc := range []struct {
			name string
			raw  string
			want bool
		}{
			{"valid", "https://gitlab.com/acme/svc/-/merge_requests/1", true},
			{"trimmed", " https://gitlab.com/mr/1 ", true},
			{"host only", "https://gitlab.com", true},
			{"http rejected", "http://gitlab.com/mr/1", false},
			{"credentials rejected", "https://user:pass@gitlab.com/mr/1", false},
			{"query rejected", "https://gitlab.com/mr/1?x=1", false},
			{"empty query rejected", "https://gitlab.com/mr/1?", false},
			{"fragment rejected", "https://gitlab.com/mr/1#frag", false},
			{"trailing hash rejected", "https://gitlab.com/mr/1#", false},
			{"space inside", "https://gitlab.com/a b", false},
			{"newline control", "https://gitlab.com/a\nb", false},
			{"empty host", "https://", false},
			{"javascript rejected", "javascript:alert(1)", false},
			{"max length", maxURL, true},
			{"over max length", maxURL + "a", false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				if got := validPRURL(tc.raw); got != tc.want {
					t.Fatalf("validPRURL(%q) = %v, want %v", tc.raw, got, tc.want)
				}
			})
		}
	})
}

func TestValidateLedgerPathBoundaries(t *testing.T) {
	base := t.TempDir()
	sep := string(filepath.Separator)
	absPath := filepath.Join(base, "releases.json")
	remaining := maxLedgerPathBytes - len(base) - 1
	if remaining < 1 {
		t.Fatal("temp dir too long for path boundary test")
	}
	maxPath := base + sep + strings.Repeat("a", remaining)
	if len(maxPath) != maxLedgerPathBytes {
		t.Fatalf("max path length = %d, want %d", len(maxPath), maxLedgerPathBytes)
	}

	for _, tc := range []struct {
		name    string
		raw     string
		want    string
		wantErr bool
	}{
		{"absolute", absPath, absPath, false},
		{"trimmed", " " + absPath + " ", absPath, false},
		{"dot cleaned", base + sep + "." + sep + "releases.json", absPath, false},
		{"double separator cleaned", base + sep + sep + "releases.json", absPath, false},
		{"triple dot component", base + sep + "..." + sep + "releases.json", base + sep + "..." + sep + "releases.json", false},
		{"max length", maxPath, maxPath, false},
		{"over max length", maxPath + "a", "", true},
		{"empty", "", "", false},
		{"spaces only", "   ", "", false},
		{"relative", "relative/releases.json", "", true},
		{"parent relative", "../releases.json", "", true},
		{"embedded traversal", base + sep + ".." + sep + "releases.json", "", true},
		{"nested traversal", base + sep + "sub" + sep + ".." + sep + "releases.json", "", true},
		{"backslash traversal", base + `\..\releases.json`, "", true},
		{"trailing separator", base + sep, "", true},
		{"trailing backslash", absPath + `\`, "", true},
		{"root", sep, "", true},
		{"nul control", absPath + "\x00", "", true},
		{"newline control", absPath + "\n", "", true},
		{"tab control", absPath + "\t", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := validateLedgerPath(tc.raw)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("validateLedgerPath(%q) = (%q, nil), want error", tc.raw, got)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("validateLedgerPath(%q) = (%q, %v), want (%q, nil)", tc.raw, got, err, tc.want)
			}
		})
	}
}

func TestVerifierCheckBoundaryMatrix(t *testing.T) {
	const (
		shaA = "0123456789abcdef0123456789abcdef01234567"
		shaB = "fedcba9876543210fedcba9876543210fedcba98"
		shaC = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	)
	entries := []map[string]any{
		{"environment": "prod", "repository": "gitlab.com/acme/head-match", "running_commit": " " + strings.ToUpper(shaA) + " ", "running_version": " 1.0.0 "},
		{"environment": "prod", "repository": "gitlab.com/acme/included-upper", "running_version": "2.0.0", "included_commits": []string{" " + strings.ToUpper(shaB) + " "}},
		{"environment": "prod", "repository": "gitlab.com/acme/included-with-invalid", "running_commit": shaA, "running_version": "3.0.0", "included_commits": []string{shaB, "bad"}},
		{"environment": "prod", "repository": "gitlab.com/acme/head-with-invalid-included", "running_commit": shaA, "included_commits": []string{"bad"}},
		{"environment": "prod", "repository": "gitlab.com/acme/empty-included", "running_commit": shaA, "running_version": "4.0.0", "included_commits": []string{}},
		{"environment": "prod", "repository": "gitlab.com/acme/too-long-version-only", "running_version": strings.Repeat("v", maxRunningVersion+1), "included_commits": []string{shaA}},
		{"environment": "prod", "repository": "gitlab.com/acme/invalid-version-with-head", "running_commit": shaA, "running_version": "bad\nver", "target_url": "http://insecure.test/x"},
		{"environment": "prod", "repository": "gitlab.com/acme/valid-version-target", "running_version": strings.Repeat("e", maxRunningVersion), "target_url": "https://releases.acme.test/x?y=1", "included_commits": []string{shaB}},
		{"environment": "prod", "repository": "gitlab.com/acme/target-commit-control", "running_commit": shaA, "included_commits": []string{shaB}},
		{"environment": "prod\n", "repository": "gitlab.com/acme/bad-env-entry", "running_commit": shaA},
		{"environment": "prod", "repository": "gitlab.com/acme/out-normal", "running_commit": shaA, "included_commits": []string{shaA}},
		{"environment": "prod", "repository": "gitlab.com/acme/missing-version", "running_commit": "0123456", "included_commits": []string{shaA}},
		{"environment": "prod", "repository": "gitlab.com/acme/dup-repo", "running_commit": shaA},
		{"environment": " Prod ", "repository": "GitLab.com/acme/dup-repo", "running_commit": shaB},
	}
	raw, err := json.Marshal(map[string]any{"releases": entries})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "releases.json")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	v := NewVerifier(path)

	check := func(t *testing.T, repo, commit string) wire.DeployCheckResult {
		t.Helper()
		res, err := v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: contributionID,
			Environment:  "prod",
			Repository:   repo,
			Commit:       commit,
		})
		if err != nil {
			t.Fatalf("Check(%s, %s) err=%v", repo, commit, err)
		}
		assertValidWireResult(t, res)
		return res
	}

	cases := []struct {
		name        string
		repo        string
		commit      string
		wantState   wire.DeployState
		wantCommit  string
		wantVersion string
		wantURL     string
		wantDetail  string
	}{
		{"head match normalized", "gitlab.com/acme/head-match", shaA, wire.DeployStateIn, shaA, "1.0.0", "", ""},
		{"head match uppercase target normalized", "gitlab.com/acme/head-match", " " + strings.ToUpper(shaA) + " ", wire.DeployStateIn, shaA, "1.0.0", "", ""},
		{"included match normalized", "gitlab.com/acme/included-upper", shaB, wire.DeployStateIn, "", "2.0.0", "", ""},
		{"included match despite invalid sibling", "gitlab.com/acme/included-with-invalid", shaB, wire.DeployStateIn, shaA, "3.0.0", "", ""},
		{"invalid included blocks out", "gitlab.com/acme/included-with-invalid", shaC, wire.DeployStateUnknown, shaA, "3.0.0", "", "invalid commit in included_commits"},
		{"head match despite invalid included", "gitlab.com/acme/head-with-invalid-included", shaA, wire.DeployStateIn, shaA, "", "", ""},
		{"invalid included with head mismatch fails closed", "gitlab.com/acme/head-with-invalid-included", shaB, wire.DeployStateUnknown, shaA, "", "", "invalid commit in included_commits"},
		{"empty included list lacks exclusion evidence", "gitlab.com/acme/empty-included", shaB, wire.DeployStateUnknown, shaA, "4.0.0", "", "omits included_commits"},
		{"overlong version only has no valid meta", "gitlab.com/acme/too-long-version-only", shaA, wire.DeployStateUnknown, "", "", "", "missing valid running commit and version"},
		{"invalid version and target url stripped", "gitlab.com/acme/invalid-version-with-head", shaA, wire.DeployStateIn, shaA, "", "", ""},
		{"valid version and target url kept on out", "gitlab.com/acme/valid-version-target", shaC, wire.DeployStateOut, "", strings.Repeat("e", maxRunningVersion), "https://releases.acme.test/x?y=1", ""},
		{"valid version and target url kept on in", "gitlab.com/acme/valid-version-target", shaB, wire.DeployStateIn, "", strings.Repeat("e", maxRunningVersion), "https://releases.acme.test/x?y=1", ""},
		{"target commit with control char fails closed", "gitlab.com/acme/target-commit-control", shaA + "\n", wire.DeployStateUnknown, shaA, "", "", "target commit is not a full 40-character sha"},
		{"invalid entry environment ignored", "gitlab.com/acme/bad-env-entry", shaA, wire.DeployStateUnverified, "", "", "", "repository not tracked"},
		{"normal out", "gitlab.com/acme/out-normal", shaB, wire.DeployStateOut, shaA, "", "", ""},
		{"short running commit with no version fails closed", "gitlab.com/acme/missing-version", shaA, wire.DeployStateUnknown, "", "", "", "missing valid running commit and version"},
		{"duplicate matching entries fail closed", "gitlab.com/acme/dup-repo", shaA, wire.DeployStateUnknown, "", "", "", "multiple release entries"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			res := check(t, tc.repo, tc.commit)
			if res.State != tc.wantState || res.RunningCommit != tc.wantCommit || res.RunningVersion != tc.wantVersion || res.TargetURL != tc.wantURL {
				t.Fatalf("Check(%s, %q) = %+v, want state=%s commit=%q version=%q url=%q", tc.repo, tc.commit, res, tc.wantState, tc.wantCommit, tc.wantVersion, tc.wantURL)
			}
			if tc.wantDetail != "" && !strings.Contains(res.Detail, tc.wantDetail) {
				t.Fatalf("Check(%s, %q) detail = %q, want substring %q", tc.repo, tc.commit, res.Detail, tc.wantDetail)
			}
		})
	}

	t.Run("invalid request parameters fail closed to unknown", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			params wire.DeployCheckParams
			detail string
		}{
			{"empty env", wire.DeployCheckParams{Contribution: contributionID, Environment: "", Repository: "gitlab.com/acme/head-match", Commit: shaA}, "invalid deployment environment"},
			{"reserved env", wire.DeployCheckParams{Contribution: contributionID, Environment: "local_hub", Repository: "gitlab.com/acme/head-match", Commit: shaA}, "invalid deployment environment"},
			{"control env", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod\n", Repository: "gitlab.com/acme/head-match", Commit: shaA}, "invalid deployment environment"},
			{"invalid repo", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com/acme/../head-match", Commit: shaA}, "invalid repository"},
			{"ip repo", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "127.0.0.1/acme/head-match", Commit: shaA}, "invalid repository"},
			{"invalid pr url", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com/acme/head-match", Commit: shaA, PrURL: "http://gitlab.com/mr/1"}, "invalid pr_url"},
			{"pr url credentials", wire.DeployCheckParams{Contribution: contributionID, Environment: "prod", Repository: "gitlab.com/acme/head-match", Commit: shaA, PrURL: "https://u:p@gitlab.com/mr/1"}, "invalid pr_url"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				res, err := v.Check(context.Background(), tc.params)
				if err != nil {
					t.Fatalf("Check(%s) err=%v", tc.name, err)
				}
				assertValidWireResult(t, res)
				if res.State != wire.DeployStateUnknown || !strings.Contains(res.Detail, tc.detail) {
					t.Fatalf("Check(%s) = %+v, want unknown with detail %q", tc.name, res, tc.detail)
				}
			})
		}
	})

	t.Run("wrong contribution returns no_contribution error", func(t *testing.T) {
		_, err := v.Check(context.Background(), wire.DeployCheckParams{
			Contribution: "other",
			Environment:  "prod",
			Repository:   "gitlab.com/acme/head-match",
			Commit:       shaA,
		})
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.ErrorCodeNoContribution {
			t.Fatalf("wrong contribution got err=%v, want no_contribution", err)
		}
	})

	t.Run("empty contribution accepted by direct Check", func(t *testing.T) {
		res, err := v.Check(context.Background(), wire.DeployCheckParams{
			Environment: "prod",
			Repository:  "gitlab.com/acme/head-match",
			Commit:      shaA,
		})
		if err != nil || res.State != wire.DeployStateIn {
			t.Fatalf("empty contribution direct Check = (%+v, %v), want in", res, err)
		}
		assertValidWireResult(t, res)
	})
}

func TestVerifierPathAndFileStateErrors(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	params := wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/svc",
		Commit:       shaA,
	}
	dir := t.TempDir()

	t.Run("unconfigured path returns unknown", func(t *testing.T) {
		res, err := NewVerifier("").Check(context.Background(), params)
		if err != nil || res.State != wire.DeployStateUnknown || res.Detail != "release ledger path is not configured" {
			t.Fatalf("unconfigured path = (%+v, %v)", res, err)
		}
		assertValidWireResult(t, res)
	})

	t.Run("invalid configured path fails closed", func(t *testing.T) {
		_, err := NewVerifier("relative/secret.json").Check(context.Background(), params)
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeFailed || extErr.Message != "invalid release ledger path" {
			t.Fatalf("invalid configured path got err=%v", err)
		}
	})

	t.Run("missing file returns not_found", func(t *testing.T) {
		_, err := NewVerifier(filepath.Join(dir, "missing.json")).Check(context.Background(), params)
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeNotFound || extErr.Message != "release ledger not found" {
			t.Fatalf("missing file got err=%v", err)
		}
	})

	t.Run("zero byte file is invalid json", func(t *testing.T) {
		path := filepath.Join(dir, "empty.json")
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := NewVerifier(path).Check(context.Background(), params)
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeFailed || extErr.Message != "invalid release ledger json" {
			t.Fatalf("zero byte file got err=%v", err)
		}
	})

	t.Run("directory is not a regular file", func(t *testing.T) {
		_, err := NewVerifier(dir).Check(context.Background(), params)
		var extErr *ext.Error
		if !errors.As(err, &extErr) || extErr.Code != wire.DeployErrorCodeFailed || extErr.Message != "release ledger must be a regular file" {
			t.Fatalf("directory got err=%v", err)
		}
	})
}

func TestVerifierErrorsDoNotLeakHostPathsOrContent(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	const secret = "SECRET_HOST_PATH_9f3a"
	const secretBody = "SECRET_LEDGER_BODY_9f3a"
	params := wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/svc",
		Commit:       shaA,
	}
	secretDir := filepath.Join(t.TempDir(), secret)
	if err := os.MkdirAll(secretDir, 0o700); err != nil {
		t.Fatal(err)
	}
	assertRedacted := func(t *testing.T, where string, text string) {
		t.Helper()
		if strings.Contains(text, secret) || strings.Contains(text, secretDir) || strings.Contains(text, secretBody) {
			t.Fatalf("%s leaked sensitive host data: %q", where, text)
		}
	}

	t.Run("missing ledger path error", func(t *testing.T) {
		path := filepath.Join(secretDir, "missing.json")
		_, err := NewVerifier(path).Check(context.Background(), params)
		if err == nil {
			t.Fatal("expected error")
		}
		assertRedacted(t, "missing ledger error", err.Error())
	})

	t.Run("malformed ledger content error", func(t *testing.T) {
		path := filepath.Join(secretDir, "malformed.json")
		if err := os.WriteFile(path, []byte(`{"secret":"`+secretBody+`",}`), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := NewVerifier(path).Check(context.Background(), params)
		if err == nil {
			t.Fatal("expected error")
		}
		assertRedacted(t, "malformed ledger error", err.Error())
	})

	t.Run("oversized ledger error", func(t *testing.T) {
		path := filepath.Join(secretDir, "oversized.json")
		payload := []byte(`{"secret":"` + secretBody + `","pad":"` + strings.Repeat("x", maxLedgerBytes) + `"}`)
		if err := os.WriteFile(path, payload, 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := NewVerifier(path).Check(context.Background(), params)
		if err == nil {
			t.Fatal("expected error")
		}
		assertRedacted(t, "oversized ledger error", err.Error())
	})

	t.Run("directory error", func(t *testing.T) {
		_, err := NewVerifier(secretDir).Check(context.Background(), params)
		if err == nil {
			t.Fatal("expected error")
		}
		assertRedacted(t, "directory error", err.Error())
	})

	t.Run("invalid configured path error", func(t *testing.T) {
		path := filepath.Join("relative", secret, "releases.json")
		_, err := NewVerifier(path).Check(context.Background(), params)
		if err == nil {
			t.Fatal("expected error")
		}
		assertRedacted(t, "invalid path error", err.Error())
	})

	t.Run("init config errors", func(t *testing.T) {
		v := NewVerifier("")
		prog := Program(v)
		relPath := filepath.Join("relative", secret, "releases.json")
		traversalPath := secretDir + string(filepath.Separator) + ".." + string(filepath.Separator) + "releases.json"
		relCfg, err := json.Marshal(map[string]string{"ledger_path": relPath})
		if err != nil {
			t.Fatal(err)
		}
		traversalCfg, err := json.Marshal(map[string]string{"ledger_path": traversalPath})
		if err != nil {
			t.Fatal(err)
		}
		for _, raw := range []json.RawMessage{
			json.RawMessage(`{"ledger_path":"` + secret + `",`),
			relCfg,
			traversalCfg,
		} {
			if _, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: raw}}, nil); err == nil {
				t.Fatalf("Init(%s) expected error", raw)
			} else {
				assertRedacted(t, "Init error", err.Error())
			}
		}
	})

	t.Run("successful result excludes path and metadata", func(t *testing.T) {
		path := filepath.Join(secretDir, "valid.json")
		body := `{"secret":"` + secretBody + `","releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","running_version":"1.0.0","included_commits":["` + shaA + `"]}]}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		res, err := NewVerifier(path).Check(context.Background(), params)
		if err != nil || res.State != wire.DeployStateIn {
			t.Fatalf("valid ledger Check = (%+v, %v), want in", res, err)
		}
		raw, err := json.Marshal(res)
		if err != nil {
			t.Fatal(err)
		}
		assertRedacted(t, "successful result", string(raw))
	})

	t.Run("rpc errors are redacted", func(t *testing.T) {
		path := filepath.Join(secretDir, "rpc.json")
		body := `{"secret":"` + secretBody + `","releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `"}]}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		h := startRPCHarness(t, NewVerifier(path))
		cfgJSON, err := json.Marshal(config{LedgerPath: path})
		if err != nil {
			t.Fatal(err)
		}
		initParams, err := json.Marshal(wire.InitializeParams{Protocol: ext.Protocol, Config: cfgJSON})
		if err != nil {
			t.Fatal(err)
		}
		if f := h.callRaw("initialize", initParams); f.Error != nil {
			t.Fatalf("initialize: %+v", f.Error)
		}
		badParams := json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `","extra":"` + secretBody + `"}`)
		f := h.callRaw("deploy.check", badParams)
		if f.Error == nil {
			t.Fatal("bad deploy.check params must return an error")
		}
		assertRedacted(t, "rpc error", f.Error.Message)
		if strings.Contains(f.Error.Message, "extra") {
			t.Fatalf("rpc error echoed request content: %q", f.Error.Message)
		}

		missingParams := json.RawMessage(`{"contribution":"release-file","environment":"prod","repository":"gitlab.com/acme/svc","commit":"` + shaA + `"}`)
		if f := h.callRaw("deploy.check", missingParams); f.Error != nil {
			t.Fatalf("valid deploy.check on valid ledger failed: %+v", f.Error)
		}
	})
}

func TestConcurrentInitAndChecks(t *testing.T) {
	const shaA = "0123456789abcdef0123456789abcdef01234567"
	dir := t.TempDir()
	writeLedger := func(name, version string) string {
		path := filepath.Join(dir, name)
		body := `{"releases":[{"environment":"prod","repository":"gitlab.com/acme/svc","running_commit":"` + shaA + `","running_version":"` + version + `","included_commits":["` + shaA + `"]}]}`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	pathA := writeLedger("a.json", "1.0.0")
	pathB := writeLedger("b.json", "2.0.0")
	v := NewVerifier(pathA)
	prog := Program(v)
	params := wire.DeployCheckParams{
		Contribution: contributionID,
		Environment:  "prod",
		Repository:   "gitlab.com/acme/svc",
		Commit:       shaA,
	}

	var wg sync.WaitGroup
	errCh := make(chan error, 16)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 60 {
				res, err := v.Check(context.Background(), params)
				if err != nil {
					errCh <- err
					return
				}
				if res.State != wire.DeployStateIn || res.RunningCommit != shaA || (res.RunningVersion != "1.0.0" && res.RunningVersion != "2.0.0") {
					errCh <- fmt.Errorf("unexpected check result: %+v", res)
					return
				}
				raw, err := json.Marshal(res)
				if err != nil {
					errCh <- err
					return
				}
				if err := wire.ValidateJSON("DeployCheckResult", raw); err != nil {
					errCh <- fmt.Errorf("invalid result json: %w", err)
					return
				}
			}
		}()
	}
	for worker := range 2 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 60 {
				target := pathA
				if (id+i)%2 == 1 {
					target = pathB
				}
				cfg, err := json.Marshal(config{LedgerPath: target})
				if err != nil {
					errCh <- err
					return
				}
				if _, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: cfg}}, nil); err != nil {
					errCh <- err
					return
				}
				badCfg := json.RawMessage(`{"ledger_path":"relative/secret.json"}`)
				if _, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: badCfg}}, nil); err == nil {
					errCh <- errors.New("invalid config accepted during concurrent init")
					return
				}
			}
		}(worker)
	}
	wg.Wait()
	close(errCh)
	for err := range errCh {
		t.Fatal(err)
	}
	res, err := v.Check(context.Background(), params)
	if err != nil || res.State != wire.DeployStateIn {
		t.Fatalf("final Check = (%+v, %v), want in", res, err)
	}
	for _, tc := range []struct {
		path    string
		version string
	}{
		{pathA, "1.0.0"},
		{pathB, "2.0.0"},
	} {
		cfg, err := json.Marshal(config{LedgerPath: tc.path})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: cfg}}, nil); err != nil {
			t.Fatalf("sequential Init(%s): %v", tc.path, err)
		}
		res, err := v.Check(context.Background(), params)
		if err != nil || res.State != wire.DeployStateIn || res.RunningVersion != tc.version {
			t.Fatalf("Check after Init(%s) = (%+v, %v), want version %s", tc.path, res, err, tc.version)
		}
	}
}

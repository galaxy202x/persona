package autonomy

import (
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestClassifyParkWatchCatNormalizedSensitivePaths(t *testing.T) {
	highCases := []string{
		"cat //proc/self/status",
		"cat /./proc/self/cmdline",
		"cat /tmp/../proc/1/cmdline",
		"cat ../proc/self/status",
		"cat proc/self/status",
		"cat //dev/stdin",
		"cat /dev/./stdin",
		"cat /tmp/../dev/stdin",
		"cat ../../dev/stdin",
		"cat //dev/fd/0",
		"cat /./dev/fd/3",
		"cat /tmp/../dev/fd/0",
		"cat ../dev/fd/0",
	}
	for _, cmd := range highCases {
		got, reason := ClassifyParkWatchCommand(cmd)
		if got != "high" {
			t.Errorf("ClassifyParkWatchCommand(%q) = (%q, %q), want \"high\"", cmd, got, reason)
		}
	}
	// Normal non-sensitive files remain low risk.
	for _, cmd := range []string{"cat /tmp/watch-target.txt", "cat ./status.txt", "cat /var/log/app.log"} {
		got, reason := ClassifyParkWatchCommand(cmd)
		if got != "low" {
			t.Errorf("ClassifyParkWatchCommand(%q) = (%q, %q), want \"low\"", cmd, got, reason)
		}
	}
}

func TestParkWatchReviewableBlocksBypasses(t *testing.T) {
	refused := []string{
		// -w is --web on every gh subcommand except gh run list.
		"gh pr view 42 -w",
		"gh pr checks 42 -w",
		"gh pr list -w",
		"gh issue view 1 -w",
		"gh issue list -w",
		"gh repo view -w",
		"gh release view v1 -w",
		"gh release list -w",
		"gh run view 7 -w",
		// git ls-remote non-HTTPS transports (including ext:: RCE, ssh, file, userinfo).
		"git ls-remote ext::/tmp/evil",
		"git ls-remote --heads ext::/tmp/evil",
		"git ls-remote ssh://attacker.example/repo.git",
		"git ls-remote file:///etc/repo",
		"git ls-remote http://attacker.example/repo.git",
		"git ls-remote https://user:pass@example.com/repo.git",
		"git ls-remote git@github.com:org/repo.git",
		// kubectl secret shortname and file-reading output templates.
		"kubectl get sec",
		"kubectl get sec -n kube-system",
		"kubectl get pods,sec -n app",
		"kubectl get pods -o=go-template-file=/etc/passwd",
		"kubectl get pods -o go-template-file=/etc/passwd",
		"kubectl get pods --output=custom-columns-file=/etc/passwd",
		"kubectl get pods -o=jsonpath-file=/etc/passwd",
		// Quoted program or arguments must not be treated as a plain query.
		"'git' status",
		"git 'status'",
		`kubectl get "pods"`,
	}
	for _, cmd := range refused {
		if ParkWatchReviewable(cmd) {
			t.Errorf("ParkWatchReviewable(%q) = true, want false", cmd)
		}
	}

	// Legitimate plain queries stay reviewable.
	allowed := []string{
		"gh run list -w ci.yml --limit 5",
		"gh pr checks 42 --repo example/project",
		"git ls-remote origin main",
		"kubectl get pods -n app -o=json",
		"kubectl logs deploy/app --tail 50",
	}
	for _, cmd := range allowed {
		if !ParkWatchReviewable(cmd) {
			t.Errorf("ParkWatchReviewable(%q) = false, want true", cmd)
		}
	}
}

func TestParkWatchCatAndReviewableSafetyProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		// 1. Any cat path whose cleaned form enters /proc, /dev/fd, or /dev/stdin must never be "low".
		prefix := rapid.SampledFrom([]string{"/", "//", "/./", "/tmp/../", "/a/b/../../", "../", "../../"}).Draw(rt, "prefix")
		target := rapid.SampledFrom([]string{"proc/self/status", "proc/1/cmdline", "proc/self/maps", "dev/stdin", "dev/./stdin", "dev/fd/0", "dev/fd/3"}).Draw(rt, "target")
		catCmd := "cat " + prefix + target
		if risk, _ := ClassifyParkWatchCommand(catCmd); risk == "low" {
			rt.Fatalf("ClassifyParkWatchCommand(%q) returned low risk", catCmd)
		}

		// 2. Non-run-list gh subcommands with -w must never be reviewable.
		ghSub := rapid.SampledFrom([]string{"pr view 1", "pr checks 1", "pr list", "pr status", "run view 1", "issue view 1", "issue list", "release view v1", "release list", "repo view"}).Draw(rt, "ghSub")
		ghCmd := "gh " + ghSub + " -w"
		if ParkWatchReviewable(ghCmd) {
			rt.Fatalf("ParkWatchReviewable(%q) = true, want false", ghCmd)
		}

		// 3. git ls-remote with non-https remote scheme must never be reviewable.
		scheme := rapid.SampledFrom([]string{"ext::", "ssh://", "file://", "http://", "git://"}).Draw(rt, "scheme")
		rest := rapid.StringMatching(`[a-zA-Z0-9._/-]{1,16}`).Draw(rt, "remoteRest")
		if !strings.HasPrefix(rest, "-") {
			gitCmd := "git ls-remote " + scheme + rest
			if ParkWatchReviewable(gitCmd) {
				rt.Fatalf("ParkWatchReviewable(%q) = true, want false", gitCmd)
			}
		}

		// 4. kubectl output formats referencing template or file must never be reviewable.
		fmtKind := rapid.SampledFrom([]string{"go-template-file", "custom-columns-file", "jsonpath-file", "go-template"}).Draw(rt, "fmtKind")
		sep := rapid.SampledFrom([]string{"=", " "}).Draw(rt, "sep")
		kubeCmd := "kubectl get pods -o" + sep + fmtKind + "=/tmp/x"
		if ParkWatchReviewable(kubeCmd) {
			rt.Fatalf("ParkWatchReviewable(%q) = true, want false", kubeCmd)
		}
	})
}

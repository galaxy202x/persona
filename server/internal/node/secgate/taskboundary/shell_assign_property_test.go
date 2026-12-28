package taskboundary_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate/taskboundary"
	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

// TestWritableRootsAssignmentSubstitutionProperty proves that a command
// substitution hidden in a prefix assignment can never be accepted by the
// writable-roots shell proof. Every round samples a substitution-bearing shape,
// so the coverage assertion cannot be satisfied by an empty generator.
func TestWritableRootsAssignmentSubstitutionProperty(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	outside := filepath.Join(home, "outside")
	for _, dir := range []string{allowed, outside} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	bc := &proto.BoundaryConstraints{WritableRoots: []string{allowed}}

	rapid.Check(t, func(t *rapid.T) {
		name := rapid.StringMatching(`[a-z][a-z0-9_-]{0,10}\.txt`).Draw(t, "outside_name")
		target := filepath.Join(outside, name)

		subst := rapid.OneOf(
			rapid.SampledFrom([]string{`$(touch ` + target + `) echo ok`}),
			rapid.SampledFrom([]string{`X="$(touch ` + target + `)" echo ok`}),
			rapid.SampledFrom([]string{`X=$(touch ` + target + `)`}),
			rapid.SampledFrom([]string{`X=$(touch ` + target + `) Y=literal echo ok`}),
			rapid.SampledFrom([]string{`X=$(touch ` + target + `) > /dev/null`}),
		).Draw(t, "assignment_substitution")

		// Stateless coverage guard: the sampled command must carry the exact
		// construct the property is about, on every round.
		if !strings.Contains(subst, "$(") {
			t.Fatalf("generator did not sample an assignment substitution: %q", subst)
		}

		raw, _ := json.Marshal(map[string]any{"command": subst})
		dec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", raw, nil, nil)
		if !dec.Denied() || dec.Code() != "writable_roots" {
			t.Fatalf("assignment substitution %q must be denied/writable_roots, got denied=%v code=%q", subst, dec.Denied(), dec.Code())
		}

		// A literal prefix assignment executes nothing and keeps passing.
		literal := "X=" + rapid.StringMatching(`[a-z0-9_]{1,8}`).Draw(t, "literal") + " echo ok"
		literalRaw, _ := json.Marshal(map[string]any{"command": literal})
		if dec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", literalRaw, nil, nil); dec.Denied() {
			t.Fatalf("literal assignment %q unexpectedly denied: %s", literal, dec.Reason())
		}
	})
}

// TestGitConfigEnvOptionProperty proves the two-value --config-env option does
// not swallow the real git subcommand in either the push/merge or outward-send
// detector. The option form is sampled on every round.
func TestGitConfigEnvOptionProperty(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}

	rapid.Check(t, func(t *rapid.T) {
		sub := rapid.SampledFrom([]string{"push", "merge", "send-pack", "send-email"}).Draw(t, "git_sub")
		branch := rapid.StringMatching(`[a-z][a-z0-9_-]{1,10}`).Draw(t, "branch")

		cmd := rapid.OneOf(
			rapid.SampledFrom([]string{"git --config-env advice.foo=FOO " + sub + " origin " + branch}),
			rapid.SampledFrom([]string{"FOO=bar git --config-env advice.foo=FOO " + sub + " origin " + branch}),
			rapid.SampledFrom([]string{"git -C " + repo + " --config-env advice.foo=FOO " + sub + " " + branch}),
			rapid.SampledFrom([]string{"git --config-env=advice.foo=FOO " + sub + " origin " + branch}),
		).Draw(t, "git_config_env")

		if !strings.Contains(cmd, "--config-env") {
			t.Fatalf("generator did not sample a config-env option: %q", cmd)
		}

		raw, _ := json.Marshal(map[string]any{"command": cmd})
		dec := taskboundary.Evaluate(&proto.BoundaryConstraints{NoGitPushMerge: true}, home, repo, repo, "Bash", "", raw, nil, nil)
		if !dec.Denied() || dec.Code() != "no_git_push_merge" {
			t.Fatalf("config-env git %s command %q must be denied/no_git_push_merge, got denied=%v code=%q", sub, cmd, dec.Denied(), dec.Code())
		}

		// Merge is local, so only the outward-capable git subcommands must trip NoOutwardSend.
		if sub != "merge" {
			outward := taskboundary.Evaluate(&proto.BoundaryConstraints{NoOutwardSend: true}, home, repo, repo, "Bash", "", raw, nil, nil)
			if !outward.Denied() || outward.Code() != "no_outward_send" {
				t.Fatalf("config-env git %s command %q must be denied/no_outward_send, got denied=%v code=%q", sub, cmd, outward.Denied(), outward.Code())
			}
		}

		// The same subcommand words inside a commit message stay allowed.
		safe := "git commit -m \"document " + sub + " " + branch + "\""
		safeRaw, _ := json.Marshal(map[string]any{"command": safe})
		if dec := taskboundary.Evaluate(&proto.BoundaryConstraints{NoGitPushMerge: true}, home, repo, repo, "Bash", "", safeRaw, nil, nil); dec.Denied() {
			t.Fatalf("commit message %q unexpectedly denied: %s", safe, dec.Reason())
		}
	})
}

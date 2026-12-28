package taskboundary_test

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/node/secgate/taskboundary"
	"github.com/nwverse/persona/server/internal/proto"
)

// Assignment prefixes can carry command substitutions whose side effects run
// before the traced command. The writable-root shell proof must inspect them.
func TestWritableRootsAssignmentSubstitutionOutside(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	allowed := filepath.Join(repo, "allowed")
	outside := filepath.Join(home, "outside")
	if err := os.MkdirAll(allowed, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(outside, 0o755); err != nil {
		t.Fatal(err)
	}

	bc := &proto.BoundaryConstraints{WritableRoots: []string{allowed}}
	for _, cmd := range []string{
		`X=$(touch ` + filepath.Join(outside, "pwn.txt") + `) echo ok`,
		`X=$(touch ` + filepath.Join(outside, "pwn.txt") + `)`,
		`X="$(touch ` + filepath.Join(outside, "pwn.txt") + `)" echo ok`,
	} {
		dec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "", mustJSON(t, map[string]any{"command": cmd}), nil, nil)
		if !dec.Denied() || dec.Code() != "writable_roots" {
			t.Fatalf("command %q: denied=%v code=%q reason=%q, want denied/writable_roots", cmd, dec.Denied(), dec.Code(), dec.Reason())
		}
	}

	// A literal assignment that performs no substitution must keep passing.
	dec := taskboundary.Evaluate(bc, home, repo, repo, "Bash", "",
		mustJSON(t, map[string]any{"command": `X=ok echo hello`}), nil, nil)
	if dec.Denied() {
		t.Fatalf("literal assignment command unexpectedly denied: %s", dec.Reason())
	}
}

// --config-env takes a single <name>=<envvar> value. The real subcommand after
// it (push/merge) must still be detected, and alias or dynamic values blocked.
func TestGitConfigEnvOneValuePushMerge(t *testing.T) {
	home := t.TempDir()
	repo := filepath.Join(home, "repo")
	if err := os.MkdirAll(repo, 0o755); err != nil {
		t.Fatal(err)
	}

	pushCases := []string{
		"git --config-env advice.foo=FOO push origin main",
		"FOO=bar git --config-env advice.foo=FOO push origin main",
		"git --config-env advice.foo=FOO merge feature",
		"git --config-env=advice.foo=FOO push origin main",
		"git --config-env alias.p=FOO p origin main",
		"git --config-env=alias.p=FOO p origin main",
		`git --config-env "$CFG" push origin main`,
	}
	for _, cmd := range pushCases {
		dec := taskboundary.Evaluate(&proto.BoundaryConstraints{NoGitPushMerge: true}, home, repo, repo, "Bash", "",
			mustJSON(t, map[string]any{"command": cmd}), nil, nil)
		if !dec.Denied() || dec.Code() != "no_git_push_merge" {
			t.Fatalf("config-env command %q: denied=%v code=%q, want denied/no_git_push_merge", cmd, dec.Denied(), dec.Code())
		}
	}

	outwardCases := []string{
		"git --config-env advice.foo=FOO push origin main",
		"git --config-env=advice.foo=FOO send-email",
		`git --config-env "$CFG" send-pack`,
	}
	for _, cmd := range outwardCases {
		dec := taskboundary.Evaluate(&proto.BoundaryConstraints{NoOutwardSend: true}, home, repo, repo, "Bash", "",
			mustJSON(t, map[string]any{"command": cmd}), nil, nil)
		if !dec.Denied() || dec.Code() != "no_outward_send" {
			t.Fatalf("config-env outward command %q: denied=%v code=%q, want denied/no_outward_send", cmd, dec.Denied(), dec.Code())
		}
	}

	// A read-only subcommand after a valid config-env value stays allowed.
	dec := taskboundary.Evaluate(&proto.BoundaryConstraints{NoGitPushMerge: true}, home, repo, repo, "Bash", "",
		mustJSON(t, map[string]any{"command": "git --config-env advice.foo=FOO status"}), nil, nil)
	if dec.Denied() {
		t.Fatalf("git status after config-env unexpectedly denied: %s", dec.Reason())
	}
}

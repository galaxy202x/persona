package secgate

import (
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestMatchDispatchReadonlyRulesRejectsRequiredFlagOverrides(t *testing.T) {
	rules := DefaultDispatchReadOnlyRules()

	denied := []struct {
		name string
		args []string
	}{
		{"override_skip_exec_false", []string{"--skip-exec", "--no-state", "--skip-exec=false"}},
		{"override_skip_exec_zero", []string{"--skip-exec=true", "--no-state=1", "--skip-exec=0"}},
		{"override_skip_exec_upper_false", []string{"--skip-exec", "--no-state", "--skip-exec=FALSE"}},
		{"override_skip_exec_empty", []string{"--skip-exec", "--no-state", "--skip-exec="}},
		{"override_no_state_false", []string{"--skip-exec", "--no-state", "--no-state=false"}},
		{"negate_skip_exec_after", []string{"--skip-exec", "--no-state", "--no-skip-exec"}},
		{"negate_skip_exec_before", []string{"--no-skip-exec", "--skip-exec", "--no-state"}},
		{"negate_no_state_after", []string{"--skip-exec", "--no-state", "--state"}},
		{"negate_no_state_inline", []string{"--skip-exec", "--no-state", "--state=true"}},
		{"negate_no_state_before", []string{"--state", "--skip-exec", "--no-state"}},
	}
	for _, tc := range denied {
		t.Run("deny_"+tc.name, func(t *testing.T) {
			matched, allowed := MatchDispatchReadonlyRules(rules, "post", tc.args)
			if !matched || allowed {
				t.Errorf("MatchDispatchReadonlyRules(post %v) = (matched=%v, allowed=%v), want (true, false)", tc.args, matched, allowed)
			}
		})
	}

	allowed := [][]string{
		{"--skip-exec", "--no-state", "check"},
		{"--skip-exec=true", "--no-state=1", "check"},
		{"--skip-exec", "--no-state", "--", "--skip-exec=false", "--state"},
		{"--no-state", "--format=json", "--skip-exec"},
	}
	for _, args := range allowed {
		matched, ok := MatchDispatchReadonlyRules(rules, "post", args)
		if !matched || !ok {
			t.Errorf("MatchDispatchReadonlyRules(post %v) = (matched=%v, allowed=%v), want (true, true)", args, matched, ok)
		}
	}
}

func TestRapidRequiredReadonlyFlagsCannotBeDisabledOrNegated(t *testing.T) {
	rule := proto.ReadOnlyCLIRule{
		Prefix:        []string{"demo-cli", "run"},
		RequiredFlags: []string{"--dry-run", "--no-mutate"},
	}
	rules := []proto.ReadOnlyCLIRule{rule}

	validDry := rapid.SampledFrom([]string{"--dry-run", "--dry-run=true", "--dry-run=1"})
	validNoMut := rapid.SampledFrom([]string{"--no-mutate", "--no-mutate=true", "--no-mutate=1"})
	badOverride := rapid.SampledFrom([]string{
		"--dry-run=false", "--dry-run=0", "--dry-run=no", "--dry-run=", "--no-dry-run", "--no-dry-run=true",
		"--no-mutate=false", "--no-mutate=0", "--no-mutate=off", "--mutate", "--mutate=true", "--mutate=1",
	})
	benign := rapid.SampledFrom([]string{"--verbose", "--format=json", "target"})

	rapid.Check(t, func(t *rapid.T) {
		tokens := []string{
			validDry.Draw(t, "dry"),
			validNoMut.Draw(t, "nomut"),
		}
		if rapid.Bool().Draw(t, "addBenign") {
			tokens = append(tokens, benign.Draw(t, "benign"))
		}
		hasConflict := rapid.Bool().Draw(t, "hasConflict")
		if hasConflict {
			tokens = append(tokens, badOverride.Draw(t, "override"))
		}
		// Shuffle deterministically by drawing an insertion permutation.
		for i := len(tokens) - 1; i > 0; i-- {
			j := rapid.IntRange(0, i).Draw(t, "swap")
			tokens[i], tokens[j] = tokens[j], tokens[i]
		}
		args := append([]string{"run"}, tokens...)
		matched, allowed := MatchDispatchReadonlyRules(rules, "demo-cli", args)
		if !matched {
			t.Fatalf("rule did not match args=%q", strings.Join(args, " "))
		}
		if hasConflict && allowed {
			t.Fatalf("conflicting/negating flag allowed: args=%q", strings.Join(args, " "))
		}
		if !hasConflict && !allowed {
			t.Fatalf("valid required flags rejected: args=%q", strings.Join(args, " "))
		}
	})
}

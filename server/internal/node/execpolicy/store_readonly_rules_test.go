package execpolicy

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"pgregory.net/rapid"
)

func TestPublishDropsUnverifiedReadOnlyCLIRules(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()

	t.Run("invalid readonly_cli_rules alone are dropped", func(t *testing.T) {
		var store PolicyStore
		cfg := proto.AssistantLark{
			Policy: proto.CommandGatePolicy{
				ReadOnlyCLIRules: []proto.ReadOnlyCLIRule{
					{Prefix: []string{"bash"}, RequiredFlags: []string{"--dry-run"}},
				},
			},
		}
		if cfg.Policy.Validate() == nil {
			t.Fatal("expected test fixture policy to fail validation")
		}
		snap, _, committed := store.Publish(store.Snapshot(), cfg, now)
		if !committed {
			t.Fatal("Publish did not commit")
		}
		if got := snap.Config().Policy.ReadOnlyCLIRules; len(got) != 0 {
			t.Fatalf("Publish retained unverified ReadOnlyCLIRules: %+v", got)
		}
	})

	t.Run("invalid readonly_cli_rules dropped even alongside prefixes", func(t *testing.T) {
		var store PolicyStore
		cfg := proto.AssistantLark{
			Policy: proto.CommandGatePolicy{
				ReadOnlyCLIPrefixes: [][]string{{"demo-cli", "list"}},
				ReadOnlyCLIRules: []proto.ReadOnlyCLIRule{
					{Prefix: []string{"demo-cli", "show"}, RequiredFlags: []string{"not-a-flag"}},
				},
			},
		}
		if cfg.Policy.Validate() == nil {
			t.Fatal("expected test fixture policy to fail validation")
		}
		snap, _, committed := store.Publish(store.Snapshot(), cfg, now)
		if !committed {
			t.Fatal("Publish did not commit")
		}
		got := snap.Config().Policy
		if len(got.ReadOnlyCLIPrefixes) != 0 || len(got.ReadOnlyCLIRules) != 0 {
			t.Fatalf("Publish retained unverified allowlist: prefixes=%+v rules=%+v", got.ReadOnlyCLIPrefixes, got.ReadOnlyCLIRules)
		}
	})

	t.Run("valid readonly_cli_rules are preserved", func(t *testing.T) {
		var store PolicyStore
		cfg := proto.AssistantLark{
			Policy: proto.CommandGatePolicy{
				ReadOnlyCLIRules: []proto.ReadOnlyCLIRule{
					{Prefix: []string{"demo-cli", "status"}, RequiredFlags: []string{"--dry-run"}},
				},
			},
		}
		if err := cfg.Policy.Validate(); err != nil {
			t.Fatalf("expected valid policy, got %v", err)
		}
		snap, _, committed := store.Publish(store.Snapshot(), cfg, now)
		if !committed {
			t.Fatal("Publish did not commit")
		}
		got := snap.Config().Policy.ReadOnlyCLIRules
		if len(got) != 1 || len(got[0].Prefix) != 2 || got[0].Prefix[0] != "demo-cli" || len(got[0].RequiredFlags) != 1 || got[0].RequiredFlags[0] != "--dry-run" {
			t.Fatalf("Publish altered valid ReadOnlyCLIRules: %+v", got)
		}
	})
}

func TestRapidPublishNeverRetainsUnverifiedReadOnlyAllowlist(t *testing.T) {
	now := time.Unix(1700000000, 0).UTC()
	cmds := rapid.SampledFrom([]string{"demo-cli", "opsctl", "bash", "sh", "rm", "curl", "python3", "", "../bad"})
	subwords := rapid.SampledFrom([]string{"list", "status", "a;b", "$(id)", ""})
	flags := rapid.SampledFrom([]string{"--dry-run", "--no-state", "badflag", "--flag=bad;sh", "-x", ""})

	rapid.Check(t, func(t *rapid.T) {
		nPrefixes := rapid.IntRange(0, 2).Draw(t, "nPrefixes")
		var prefixes [][]string
		for i := 0; i < nPrefixes; i++ {
			p := []string{cmds.Draw(t, "prefixCmd")}
			if rapid.Bool().Draw(t, "prefixSub") {
				p = append(p, subwords.Draw(t, "prefixWord"))
			}
			prefixes = append(prefixes, p)
		}
		nRules := rapid.IntRange(0, 2).Draw(t, "nRules")
		var rules []proto.ReadOnlyCLIRule
		for i := 0; i < nRules; i++ {
			r := proto.ReadOnlyCLIRule{
				Prefix: []string{cmds.Draw(t, "ruleCmd")},
			}
			if rapid.Bool().Draw(t, "ruleSub") {
				r.Prefix = append(r.Prefix, subwords.Draw(t, "ruleWord"))
			}
			if rapid.Bool().Draw(t, "ruleFlag") {
				r.RequiredFlags = []string{flags.Draw(t, "reqFlag")}
			}
			rules = append(rules, r)
		}

		cfg := proto.AssistantLark{
			Policy: proto.CommandGatePolicy{
				ReadOnlyCLIPrefixes: prefixes,
				ReadOnlyCLIRules:    rules,
			},
		}
		valid := cfg.Policy.Validate() == nil

		var store PolicyStore
		snap, _, committed := store.Publish(store.Snapshot(), cfg, now)
		if !committed {
			t.Fatal("Publish did not commit")
		}
		got := snap.Config().Policy
		if !valid {
			if len(got.ReadOnlyCLIPrefixes) != 0 || len(got.ReadOnlyCLIRules) != 0 {
				t.Fatalf("invalid policy retained allowlist: prefixes=%+v rules=%+v", got.ReadOnlyCLIPrefixes, got.ReadOnlyCLIRules)
			}
		} else {
			if len(got.ReadOnlyCLIPrefixes) != len(prefixes) || len(got.ReadOnlyCLIRules) != len(rules) {
				t.Fatalf("valid policy lost allowlist entries: got (%d, %d), want (%d, %d)",
					len(got.ReadOnlyCLIPrefixes), len(got.ReadOnlyCLIRules), len(prefixes), len(rules))
			}
		}
	})
}

package assistantwire

import (
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestDeriveManagerFeaturesDependencies(t *testing.T) {
	decls := []ManagerFeatureDecl{
		{Feature: "attendance", Capabilities: []string{"meeting_attendance"}, ManagerOnly: true},
		{Feature: "conversation", Capabilities: []string{"meeting_conversation"}, RequiresFeatures: []string{"attendance"}, ManagerOnly: true},
		{Feature: "photos", Capabilities: []string{"meeting_photos", "meeting_conversation"}, RequiresFeatures: []string{"conversation"}},
	}
	for _, tc := range []struct {
		name      string
		connected bool
		caps      []string
		want      []string
	}{
		{"offline", false, []string{"meeting_attendance", "meeting_conversation", "meeting_photos"}, nil},
		{"nothing", true, nil, nil},
		{"attendance only", true, []string{"meeting_attendance"}, []string{"attendance"}},
		{"conversation needs attendance feature", true, []string{"meeting_attendance", "meeting_conversation"}, []string{"attendance", "conversation"}},
		{"photos need the conversation feature", true, []string{"meeting_attendance", "meeting_conversation", "meeting_photos"}, []string{"attendance", "conversation", "photos"}},
		{"missing one required capability", true, []string{"meeting_attendance", "meeting_photos"}, []string{"attendance"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := deriveManagerFeatures(tc.connected, tc.caps, decls)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("features = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestManagerOnlyFeatureComesFromDecls(t *testing.T) {
	for _, decl := range managerFeatureDecls {
		if decl.ManagerOnly != ManagerOnlyFeature(decl.Feature) {
			t.Fatalf("%s: table and lookup disagree", decl.Feature)
		}
	}
	if ManagerOnlyFeature("meeting_attendance") {
		t.Fatal("a feature without a ManagerOnly row must not be reserved by this table")
	}
}

// TestDeriveManagerFeaturesRapid compares the ordered single-pass derivation with an independent recursive
// oracle over random capability sets and a dependency chain (Refs #38391).
func TestDeriveManagerFeaturesRapid(t *testing.T) {
	decls := []ManagerFeatureDecl{
		{Feature: "attendance", Capabilities: []string{"cap_a"}},
		{Feature: "conversation", Capabilities: []string{"cap_b"}, RequiresFeatures: []string{"attendance"}},
		{Feature: "photos", Capabilities: []string{"cap_c", "cap_d"}, RequiresFeatures: []string{"conversation"}},
	}
	rapid.Check(t, func(rt *rapid.T) {
		present := map[string]bool{}
		for _, cap := range []string{"cap_a", "cap_b", "cap_c", "cap_d", "cap_x"} {
			if rapid.Bool().Draw(rt, "present_"+cap) {
				present[cap] = true
			}
		}
		caps := make([]string, 0, len(present))
		for cap := range present {
			caps = append(caps, cap)
		}
		got := deriveManagerFeatures(true, caps, decls)

		var oracle func(string) bool
		memo := map[string]bool{}
		oracle = func(feature string) bool {
			if ok, seen := memo[feature]; seen {
				return ok
			}
			decl := slices.IndexFunc(decls, func(d ManagerFeatureDecl) bool { return d.Feature == feature })
			if decl < 0 {
				memo[feature] = false
				return false
			}
			for _, cap := range decls[decl].Capabilities {
				if !present[cap] {
					memo[feature] = false
					return false
				}
			}
			for _, required := range decls[decl].RequiresFeatures {
				if !oracle(required) {
					memo[feature] = false
					return false
				}
			}
			memo[feature] = true
			return true
		}
		want := make([]string, 0, len(decls))
		for _, decl := range decls {
			if oracle(decl.Feature) {
				want = append(want, decl.Feature)
			}
		}
		if !slices.Equal(got, want) {
			rt.Fatalf("derived %v, oracle %v, caps %v", got, want, caps)
		}
	})
}

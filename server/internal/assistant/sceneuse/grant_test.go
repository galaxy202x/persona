package sceneuse

import "testing"

// Extensions (scene 6): an owner's grant reads everything, not-known information included; a third party's reads
// sensitive information only when its categories are all known and each was granted; the zero Grant reads none of it.
// General information needs no grant.
func TestExtensionReadsByItsGrant(t *testing.T) {
	both := InfoUse{Categories: []string{"finance", "health"}, Known: true, SourceTrack: "qa"}
	unknownFinance := InfoUse{Categories: []string{"finance"}, SourceTrack: "qa"}
	every := CategoryGrant([]string{"health", "finance", "relationships", "emotion", "legal_id"})
	for _, c := range []struct {
		name  string
		info  InfoUse
		grant Grant
		want  UsageRule
	}{
		{"general, the zero grant", general, Grant{}, UsageAllow},
		{"general, a grant of no category", general, CategoryGrant(nil), UsageAllow},
		{"general, an owner's", general, OwnerGrant(), UsageAllow},
		{"a grant of no category", both, CategoryGrant(nil), UsageDeny},
		{"both granted", both, CategoryGrant([]string{"health", "finance"}), UsageAllow},
		{"one of two granted", both, CategoryGrant([]string{"finance"}), UsageDeny},
		{"another category granted", both, CategoryGrant([]string{"legal_id"}), UsageDeny},
		{"untagged, every category granted", InfoUse{SourceTrack: "qa"}, every, UsageDeny},
		{"not known, the category told so far granted", unknownFinance, CategoryGrant([]string{"finance"}), UsageDeny},
	} {
		if got := wire.Usage(c.info, SceneExtension, c.grant); got != c.want {
			t.Errorf("%s = %s, want %s", c.name, RuleName(got), RuleName(c.want))
		}
	}
	for _, k := range sensitiveKinds {
		if got := BaseUsage(k.info, SceneExtension, Grant{}); got != UsageDeny {
			t.Errorf("%s with the zero grant = %s, want deny", k.name, RuleName(got))
		}
		if got := BaseUsage(k.info, SceneExtension, OwnerGrant()); got != UsageAllow {
			t.Errorf("%s with an owner's grant = %s, want allow", k.name, RuleName(got))
		}
	}
}

// A grant decides the extension scene only: no other scene is looser for an owner's extension.
func TestGrantChangesNoOtherScene(t *testing.T) {
	for _, k := range sensitiveKinds {
		for _, sc := range Scenes() {
			if zero, owner := BaseUsage(k.info, sc, Grant{}), BaseUsage(k.info, sc, OwnerGrant()); sc != SceneExtension && zero != owner {
				t.Errorf("%s in %s: %s without a grant, %s with an owner's", k.name, SceneName(sc), RuleName(zero), RuleName(owner))
			}
		}
	}
}

func TestOnlyAnOwnersGrantCoversEverything(t *testing.T) {
	if !OwnerGrant().CoversEverything() || (Grant{}).CoversEverything() || CategoryGrant([]string{"health", "finance"}).CoversEverything() {
		t.Error("only an owner's grant covers everything")
	}
}

// Changing the caller's list after the grant was made changes nothing it covers.
func TestCategoryGrantCopiesItsCategories(t *testing.T) {
	cats := []string{"finance"}
	g := CategoryGrant(cats)
	cats[0] = "health"
	if got := BaseUsage(InfoUse{Categories: []string{"health"}, Known: true}, SceneExtension, g); got != UsageDeny {
		t.Errorf("a category written into the caller's list later = %s, want deny", RuleName(got))
	}
}

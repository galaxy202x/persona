package sceneuse

import (
	"slices"
	"testing"

	sdkwire "github.com/nwverse/persona/sdk/go/wire"
)

func TestNormalizeCallerSceneAndAuthorizedTiers(t *testing.T) {
	allScenes := []sdkwire.MemoryCallerScene{
		sdkwire.MemoryCallerSceneOwnerMain,
		sdkwire.MemoryCallerSceneOwnerLeader,
		sdkwire.MemoryCallerSceneOwnerPrivateSpace,
		sdkwire.MemoryCallerSceneWorkSpace,
		sdkwire.MemoryCallerSceneDevAgentHandoff,
		sdkwire.MemoryCallerSceneOutward,
		sdkwire.MemoryCallerSceneLockscreenPush,
		sdkwire.MemoryCallerSceneThirdPartyExt,
	}
	for _, sc := range allScenes {
		if got := NormalizeCallerScene(sc); got != sc {
			t.Fatalf("NormalizeCallerScene(%q) = %q, want %q", sc, got, sc)
		}
		if got := NormalizeCallerScene(sdkwire.MemoryCallerScene("  " + string(sc) + "  ")); got != sc {
			t.Fatalf("NormalizeCallerScene padded %q = %q, want %q", sc, got, sc)
		}
	}
	for _, unknown := range []sdkwire.MemoryCallerScene{"", "   ", "unknown_scene", "owner_admin"} {
		if got := NormalizeCallerScene(unknown); got != sdkwire.MemoryCallerSceneWorkSpace {
			t.Fatalf("NormalizeCallerScene(%q) = %q, want fail-closed work_space", unknown, got)
		}
	}

	gotTiers := NormalizeAuthorizedTiers(sdkwire.MemoryCallerSceneThirdPartyExt, []string{" LIFE ", "health", "life", "invalid", "HEALTH"})
	if !slices.Equal(gotTiers, []string{"life", "health"}) {
		t.Fatalf("NormalizeAuthorizedTiers(third_party_ext) = %v, want [life health]", gotTiers)
	}
	for _, sc := range allScenes {
		if sc == sdkwire.MemoryCallerSceneThirdPartyExt {
			continue
		}
		if got := NormalizeAuthorizedTiers(sc, []string{"life", "health"}); got != nil {
			t.Fatalf("NormalizeAuthorizedTiers(%q) = %v, want nil", sc, got)
		}
	}
}

func TestClassifyMemoryPrivacyAndInfoUseSensitiveDomain(t *testing.T) {
	cases := []struct {
		name        string
		domain      string
		categories  []string
		originSpace string
		subjects    []string
		wantLife    bool
		wantHealth  bool
	}{
		{name: "work general entry", domain: "work", originSpace: "team-ops"},
		{name: "empty public entry", domain: "", originSpace: "team-ops"},
		{name: "general entry", domain: "general"},
		{name: "domain life only", domain: "life", wantLife: true},
		{name: "domain personal only", domain: "personal", wantLife: true},
		{name: "domain health only", domain: "health", wantHealth: true},
		{name: "unknown non-public domain fails closed to life", domain: "custom_private", wantLife: true},
		{name: "health category overrides life domain", domain: "life", categories: []string{"health"}, wantHealth: true},
		{name: "health origin space", originSpace: "health", wantHealth: true},
		{name: "health legacy subject", subjects: []string{"track:health"}, wantHealth: true},
		{name: "life origin space", originSpace: "private", wantLife: true},
		{name: "life legacy subject", subjects: []string{"track:life"}, wantLife: true},
		{name: "finance category", categories: []string{"finance"}, wantLife: true},
		{name: "relationships category exact match", categories: []string{" Relationships "}, wantLife: true},
		{name: "work categories with sensitive substrings are not misclassified", domain: "work", categories: []string{"healthcheck", "personal access token"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyMemoryPrivacy(tc.domain, tc.categories, tc.originSpace, tc.subjects)
			if got.IsLife() != tc.wantLife || got.IsHealth() != tc.wantHealth {
				t.Fatalf("ClassifyMemoryPrivacy = (life=%v, health=%v), want (life=%v, health=%v)",
					got.IsLife(), got.IsHealth(), tc.wantLife, tc.wantHealth)
			}
			wantSensitive := tc.wantLife || tc.wantHealth
			if got.IsSensitive() != wantSensitive {
				t.Fatalf("IsSensitive() = %v, want %v", got.IsSensitive(), wantSensitive)
			}
		})
	}

	// Leak 1 regression: InfoUse.Sensitive must check Domain even when Categories is nil and SourceTrack is empty.
	for _, dom := range []string{"life", "health", "personal", "LIFE", "Health"} {
		info := InfoUse{Known: true, Domain: dom}
		if !info.Sensitive() {
			t.Fatalf("InfoUse{Known: true, Domain: %q}.Sensitive() = false, want true", dom)
		}
	}
	for _, dom := range []string{"", "work", "general"} {
		info := InfoUse{Known: true, Domain: dom, SourceTrack: "team-ops"}
		if info.Sensitive() {
			t.Fatalf("InfoUse{Known: true, Domain: %q}.Sensitive() = true, want false", dom)
		}
	}
}

func TestAllowMemoryInSceneMatrix(t *testing.T) {
	allScenes := []sdkwire.MemoryCallerScene{
		sdkwire.MemoryCallerSceneOwnerMain,
		sdkwire.MemoryCallerSceneOwnerLeader,
		sdkwire.MemoryCallerSceneOwnerPrivateSpace,
		sdkwire.MemoryCallerSceneWorkSpace,
		sdkwire.MemoryCallerSceneDevAgentHandoff,
		sdkwire.MemoryCallerSceneOutward,
		sdkwire.MemoryCallerSceneLockscreenPush,
		sdkwire.MemoryCallerSceneThirdPartyExt,
		"",
		"unrecognized_scene",
	}
	// Standing injection never admits life or health in any scene.
	for _, sc := range allScenes {
		if !AllowMemoryInScene(MemoryPrivacyWorkOrGeneral(), sc, "", nil, true) {
			t.Fatalf("standing must allow work/general for scene %q", sc)
		}
		if AllowMemoryInScene(MemoryPrivacyOwnerLife(), sc, "", []string{"life", "health"}, true) {
			t.Fatalf("standing leaked life for scene %q", sc)
		}
		if AllowMemoryInScene(MemoryPrivacyOwnerHealth(), sc, "", []string{"life", "health"}, true) {
			t.Fatalf("standing leaked health for scene %q", sc)
		}
	}

	// Owner scenes allow life and health on demand when requestedDomain does not conflict.
	for _, sc := range []sdkwire.MemoryCallerScene{
		sdkwire.MemoryCallerSceneOwnerMain,
		sdkwire.MemoryCallerSceneOwnerLeader,
		sdkwire.MemoryCallerSceneOwnerPrivateSpace,
	} {
		if !AllowMemoryInScene(MemoryPrivacyOwnerLife(), sc, "", nil, false) {
			t.Fatalf("%q must allow life with empty domain", sc)
		}
		if !AllowMemoryInScene(MemoryPrivacyOwnerHealth(), sc, "", nil, false) {
			t.Fatalf("%q must allow health with empty domain", sc)
		}
		if AllowMemoryInScene(MemoryPrivacyOwnerHealth(), sc, "life", nil, false) {
			t.Fatalf("%q with domain=life must block health", sc)
		}
		if AllowMemoryInScene(MemoryPrivacyOwnerLife(), sc, "health", nil, false) {
			t.Fatalf("%q with domain=health must block life", sc)
		}
		if AllowMemoryInScene(MemoryPrivacyOwnerLife(), sc, "work", nil, false) || AllowMemoryInScene(MemoryPrivacyOwnerHealth(), sc, "work", nil, false) {
			t.Fatalf("%q with domain=work must block life and health", sc)
		}
	}

	// Non-owner and unknown scenes strictly block both life and health.
	for _, sc := range []sdkwire.MemoryCallerScene{
		sdkwire.MemoryCallerSceneWorkSpace,
		sdkwire.MemoryCallerSceneDevAgentHandoff,
		sdkwire.MemoryCallerSceneOutward,
		sdkwire.MemoryCallerSceneLockscreenPush,
		"",
		"future_scene",
	} {
		if AllowMemoryInScene(MemoryPrivacyOwnerLife(), sc, "", []string{"life"}, false) {
			t.Fatalf("non-owner scene %q leaked life", sc)
		}
		if AllowMemoryInScene(MemoryPrivacyOwnerHealth(), sc, "", []string{"health"}, false) {
			t.Fatalf("non-owner scene %q leaked health", sc)
		}
		if !AllowMemoryInScene(MemoryPrivacyWorkOrGeneral(), sc, "", nil, false) {
			t.Fatalf("scene %q unexpectedly blocked work/general", sc)
		}
	}

	// Third-party extension requires explicit authorized_tiers match.
	if AllowMemoryInScene(MemoryPrivacyOwnerLife(), sdkwire.MemoryCallerSceneThirdPartyExt, "", nil, false) ||
		AllowMemoryInScene(MemoryPrivacyOwnerHealth(), sdkwire.MemoryCallerSceneThirdPartyExt, "", nil, false) {
		t.Fatal("third_party_ext without grants leaked sensitive entry")
	}
	if !AllowMemoryInScene(MemoryPrivacyOwnerLife(), sdkwire.MemoryCallerSceneThirdPartyExt, "", []string{"life"}, false) {
		t.Fatal("third_party_ext with life grant must allow life")
	}
	if AllowMemoryInScene(MemoryPrivacyOwnerHealth(), sdkwire.MemoryCallerSceneThirdPartyExt, "", []string{"life"}, false) {
		t.Fatal("third_party_ext with only life grant leaked health")
	}
	if !AllowMemoryInScene(MemoryPrivacyOwnerHealth(), sdkwire.MemoryCallerSceneThirdPartyExt, "", []string{"health"}, false) {
		t.Fatal("third_party_ext with health grant must allow health")
	}
	if AllowMemoryInScene(MemoryPrivacyOwnerLife(), sdkwire.MemoryCallerSceneThirdPartyExt, "", []string{"health"}, false) {
		t.Fatal("third_party_ext with only health grant leaked life")
	}
	// Work categories whose substrings resemble sensitive tokens must never be blocked in work_space.
	workSubstr := ClassifyMemoryPrivacy("work", []string{"healthcheck", "personal access token"}, "team-ops", nil)
	if workSubstr.IsSensitive() || !AllowMemoryInScene(workSubstr, sdkwire.MemoryCallerSceneWorkSpace, "work", nil, false) {
		t.Fatalf("work categories [healthcheck, personal access token] misclassified or blocked in work_space: privacy=%+v", workSubstr)
	}

	// Reserved health/personal origin space segments override an erroneous "work" domain (fail-closed).
	if p := ClassifyMemoryPrivacy("work", nil, "apple-health", nil); !p.IsHealth() {
		t.Fatalf("apple-health with domain=work classified as %+v, want OwnerHealth", p)
	}
	if p := ClassifyMemoryPrivacy("work", nil, "family-travel", nil); !p.IsLife() {
		t.Fatalf("family-travel with domain=work classified as %+v, want OwnerLife", p)
	}
}

func TestGrantCoversDomainAndOriginSpaceSensitivity(t *testing.T) {
	tables := NewTables(nil, nil, "*")
	lifeDomain := InfoUse{Known: true, Domain: "life"}
	healthDomain := InfoUse{Known: true, Domain: "health"}
	lifeSpace := InfoUse{Known: true, SourceTrack: "life"}
	healthWithFinance := InfoUse{Known: true, Domain: "health", Categories: []string{"finance"}}

	// Zero Grant (third-party extension with no grants) must deny and hide all domain/space-sensitive entries.
	for _, tc := range []struct {
		name string
		info InfoUse
	}{
		{"life domain without categories", lifeDomain},
		{"health domain without categories", healthDomain},
		{"life origin space without categories", lifeSpace},
		{"health domain with finance category", healthWithFinance},
	} {
		if got := BaseUsage(tc.info, SceneExtension, Grant{}); got != UsageDeny {
			t.Fatalf("%s: BaseUsage(SceneExtension, Grant{}) = %v, want UsageDeny", tc.name, got)
		}
		if pol := tables.PolicyOf(tc.info); !pol.HidesFromExtensions() {
			t.Fatalf("%s: PolicyOf().HidesFromExtensions() = false, want true", tc.name)
		}
	}

	// Explicit matching tier grants allow only their granted tier; cross-tier stays denied.
	lifeGrant := CategoryGrant([]string{"life"})
	if BaseUsage(lifeDomain, SceneExtension, lifeGrant) != UsageAllow {
		t.Fatal("life grant must allow domain=life")
	}
	if BaseUsage(lifeSpace, SceneExtension, lifeGrant) != UsageAllow {
		t.Fatal("life grant must allow SourceTrack=life")
	}
	if BaseUsage(healthDomain, SceneExtension, lifeGrant) != UsageDeny {
		t.Fatal("life grant must deny domain=health")
	}

	healthGrant := CategoryGrant([]string{"health"})
	if BaseUsage(healthDomain, SceneExtension, healthGrant) != UsageAllow {
		t.Fatal("health grant must allow domain=health")
	}
	if BaseUsage(lifeDomain, SceneExtension, healthGrant) != UsageDeny {
		t.Fatal("health grant must deny domain=life")
	}
	if BaseUsage(lifeSpace, SceneExtension, healthGrant) != UsageDeny {
		t.Fatal("health grant must deny SourceTrack=life")
	}

	// Finance-only grant must not bypass health domain sensitivity.
	if BaseUsage(healthWithFinance, SceneExtension, CategoryGrant([]string{"finance"})) != UsageDeny {
		t.Fatal("finance-only grant must deny health domain entry")
	}
	if BaseUsage(healthWithFinance, SceneExtension, CategoryGrant([]string{"finance", "health"})) != UsageAllow {
		t.Fatal("finance+health grant must allow health+finance entry")
	}

	// OwnerGrant still covers everything.
	if BaseUsage(lifeDomain, SceneExtension, OwnerGrant()) != UsageAllow ||
		BaseUsage(healthDomain, SceneExtension, OwnerGrant()) != UsageAllow {
		t.Fatal("OwnerGrant must allow all tiers")
	}
}

package upgrade

import (
	"context"
	"encoding/json"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func requireUpgradeWitnessCoverage(t *testing.T, name string, counts map[string]int) {
	t.Helper()
	for branch, count := range counts {
		if count == 0 {
			t.Fatalf("%s: witness branch %q was never exercised", name, branch)
		}
	}
}

func oracleBuildFloor(minApp int, floors map[string]int64, platform, channel string) int64 {
	np := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(platform)), "-app")
	nc := strings.ToLower(strings.TrimSpace(channel))
	if nc == "stable" || nc == "release" {
		nc = ""
	}
	if np != "" || nc != "" {
		key := np
		if nc != "" {
			key = np + "/" + nc
		}
		if floor, ok := floors[key]; ok {
			return floor
		}
		if nc != "" {
			if floor, ok := floors[np]; ok {
				return floor
			}
		}
	}
	return int64(minApp)
}

func oracleClientVerdict(minApp, minProto int, floors map[string]int64, hubProtocol int, platform, channel string, build int64, clientProtocol, minHubProtocol int) ClientCompatibility {
	np := strings.TrimSuffix(strings.ToLower(strings.TrimSpace(platform)), "-app")
	nc := strings.ToLower(strings.TrimSpace(channel))
	if nc == "stable" || nc == "release" {
		nc = ""
	}
	floor := oracleBuildFloor(minApp, floors, platform, channel)
	hasFloor := minApp > 0
	for _, f := range floors {
		if f > 0 {
			hasFloor = true
		}
	}
	native := np != "web" && np != "cli"
	needsDecl := minProto > 0 || hasFloor
	switch {
	case needsDecl && (clientProtocol <= 0 || minHubProtocol <= 0),
		minProto > 0 && clientProtocol < minProto,
		native && floor > 0 && build < floor:
		return ClientTooOld()
	case hubProtocol < minHubProtocol:
		return HubTooOld()
	default:
		return ClientCompatible()
	}
}

func TestRapidBuildFloorAndClientIdentityAgreement(t *testing.T) {
	counts := map[string]int{}
	mark := func(branch string) { counts[branch]++ }

	for _, tc := range []struct {
		platform, channel, want string
	}{
		{"IOS-APP", " Stable ", "ios"},
		{" macos-app ", "RELEASE", "macos"},
		{"web", "Beta", "web/beta"},
		{"", "beta", "/beta"},
	} {
		if got := BuildUnitKey(tc.platform, tc.channel); got != tc.want {
			t.Fatalf("BuildUnitKey(%q,%q) = %q, want %q", tc.platform, tc.channel, got, tc.want)
		}
	}
	mark("build_unit_key")

	if IsNativeBuildPlatform("web") || IsNativeBuildPlatform(" cli ") || IsNativeBuildPlatform("CLI") {
		t.Fatal("web/cli must be exempt from native build comparison")
	}
	mark("platform_exempt")
	for _, p := range []string{"ios", "ios-app", "android", "unknown", ""} {
		if !IsNativeBuildPlatform(p) {
			t.Fatalf("IsNativeBuildPlatform(%q) = false, want true", p)
		}
	}
	mark("platform_native")

	rule := clientRule{
		MinAppBuild: 5,
		BuildFloors: map[string]int64{"ios": 10, "ios/beta": 20, "zero": 0},
	}
	for _, tc := range []struct {
		platform, channel string
		want              int64
	}{
		{"ios", "beta", 20},
		{"IOS-APP", "Beta", 20},
		{"ios", "", 10},
		{"ios", "stable", 10},
		{"android", "", 5},
		{"zero", "", 0},
	} {
		if got := rule.BuildFloor(tc.platform, tc.channel); got != tc.want {
			t.Fatalf("BuildFloor(%q,%q) = %d, want %d", tc.platform, tc.channel, got, tc.want)
		}
	}
	mark("floor_lookup")
	if !rule.HasBuildFloor() {
		t.Fatal("HasBuildFloor false with positive floors")
	}
	mark("has_floor_true")
	if (clientRule{MinAppBuild: 0, BuildFloors: map[string]int64{"ios": 0}}).HasBuildFloor() {
		t.Fatal("HasBuildFloor true with zero floors")
	}
	mark("has_floor_false")
	if (clientRule{MinAppBuild: 7}).BuildFloor("ios", "") != 7 {
		t.Fatal("global MinAppBuild fallback broken")
	}
	mark("floor_global_fallback")

	for _, tc := range []struct {
		key  string
		want bool
	}{
		{"ios", true}, {"android/beta", true}, {"a-b_c/0", true},
		{"", false}, {strings.Repeat("a", 65), false}, {"IOS", false},
		{"a/b/c", false}, {"a/", false}, {"/b", false}, {"a b", false},
	} {
		if got := validBuildFloorKey(tc.key); got != tc.want {
			t.Fatalf("validBuildFloorKey(%q) = %v, want %v", tc.key, got, tc.want)
		}
	}
	mark("floor_key_validation")

	// Deterministic verdict witnesses cover every CheckClientIdentity branch.
	floors := map[string]int64{"ios": 100, "ios/beta": 200}
	policy := HubPolicy{}.WithClientFloors(50, 2).WithBuildFloors(floors)
	for _, tc := range []struct {
		hubProtocol                 int
		platform, channel           string
		build                       int64
		clientProtocol, minHubProto int
		want                        ClientCompatibility
	}{
		{2, "ios", "", 100, 2, 2, ClientCompatible()},
		{2, "ios", "", 99, 2, 2, ClientTooOld()},
		{2, "ios", "beta", 199, 2, 2, ClientTooOld()},
		{2, "ios", "beta", 200, 2, 2, ClientCompatible()},
		{2, "web", "", 0, 2, 2, ClientCompatible()},
		{2, "cli", "", 0, 2, 2, ClientCompatible()},
		{2, "ios", "", 100, 0, 2, ClientTooOld()},
		{2, "ios", "", 100, 2, 0, ClientTooOld()},
		{2, "web", "", 0, 0, 2, ClientTooOld()},
		{2, "android", "", 50, 2, 2, ClientCompatible()},
		{1, "android", "", 50, 2, 2, HubTooOld()},
	} {
		id := NewClientIdentity(tc.platform, tc.channel, tc.build, tc.clientProtocol, tc.minHubProto)
		got := policy.CheckClientIdentity(tc.hubProtocol, id)
		want := oracleClientVerdict(50, 2, map[string]int64{"ios": 100, "ios/beta": 200}, tc.hubProtocol, tc.platform, tc.channel, tc.build, tc.clientProtocol, tc.minHubProto)
		if got != tc.want || got != want {
			t.Fatalf("CheckClientIdentity(%+v) = %v, want %v (oracle %v)", tc, got, tc.want, want)
		}
		switch got {
		case ClientCompatible():
			mark("verdict_compatible")
		case ClientTooOld():
			mark("verdict_old")
		case HubTooOld():
			mark("verdict_hub_old")
		}
	}
	requireUpgradeWitnessCoverage(t, "build floor", counts)

	rapid.Check(t, func(rt *rapid.T) {
		platform := rapid.SampledFrom([]string{"ios", "ios-app", "IOS-APP", "android", "web", "cli", "unknown", ""}).Draw(rt, "platform")
		channel := rapid.SampledFrom([]string{"", "stable", "release", "beta", "BETA"}).Draw(rt, "channel")
		if got := NormalizeBuildPlatform(platform); got != NormalizeBuildPlatform(got) {
			rt.Fatalf("NormalizeBuildPlatform not idempotent for %q: %q", platform, got)
		}
		if got := NormalizeBuildChannel(channel); got != NormalizeBuildChannel(got) {
			rt.Fatalf("NormalizeBuildChannel not idempotent for %q: %q", channel, got)
		}
		np := NormalizeBuildPlatform(platform)
		nc := NormalizeBuildChannel(channel)
		wantKey := np
		if nc != "" {
			wantKey = np + "/" + nc
		}
		if got := BuildUnitKey(platform, channel); got != wantKey {
			rt.Fatalf("BuildUnitKey(%q,%q) = %q, want %q", platform, channel, got, wantKey)
		}

		minApp := rapid.SampledFrom([]int{0, 50, 100, 202612241200}).Draw(rt, "minApp")
		minProto := rapid.SampledFrom([]int{0, 1, 2}).Draw(rt, "minProto")
		genFloors := map[string]int64{}
		if rapid.Bool().Draw(rt, "hasIOS") {
			genFloors["ios"] = rapid.SampledFrom([]int64{0, 100, 202612241200}).Draw(rt, "iosFloor")
		}
		if rapid.Bool().Draw(rt, "hasAndroidBeta") {
			genFloors["android/beta"] = rapid.SampledFrom([]int64{0, 50, 100}).Draw(rt, "androidBetaFloor")
		}
		policy := HubPolicy{}.WithClientFloors(minApp, minProto).WithBuildFloors(genFloors)

		build := rapid.SampledFrom([]int64{0, 49, 50, 99, 100, 199, 200, 202612241199, 202612241200}).Draw(rt, "build")
		clientProtocol := rapid.IntRange(0, 3).Draw(rt, "clientProtocol")
		minHubProtocol := rapid.IntRange(0, 3).Draw(rt, "minHubProtocol")
		hubProtocol := rapid.IntRange(0, 3).Draw(rt, "hubProtocol")

		got := policy.CheckClientIdentity(hubProtocol, NewClientIdentity(platform, channel, build, clientProtocol, minHubProtocol))
		want := oracleClientVerdict(minApp, minProto, genFloors, hubProtocol, platform, channel, build, clientProtocol, minHubProtocol)
		if got != want {
			rt.Fatalf("CheckClientIdentity(%q,%q,build=%d,cp=%d,mh=%d,hub=%d) = %v, want %v (policy minApp=%d minProto=%d floors=%v)",
				platform, channel, build, clientProtocol, minHubProtocol, hubProtocol, got, want, minApp, minProto, genFloors)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		minAppA := rapid.SampledFrom([]int{0, 50, 100}).Draw(rt, "minAppA")
		minProtoA := rapid.SampledFrom([]int{0, 1, 2}).Draw(rt, "minProtoA")
		floorsA := map[string]int64{}
		if rapid.Bool().Draw(rt, "aHasIOS") {
			floorsA["ios"] = rapid.SampledFrom([]int64{0, 100, 200}).Draw(rt, "iosA")
		}
		minAppB := minAppA + rapid.SampledFrom([]int{0, 10, 50}).Draw(rt, "minAppDelta")
		minProtoB := minProtoA + rapid.SampledFrom([]int{0, 1}).Draw(rt, "minProtoDelta")
		floorsB := map[string]int64{}
		for key, value := range floorsA {
			floorsB[key] = value + rapid.SampledFrom([]int64{0, 1, 25}).Draw(rt, "floorDelta")
		}
		policyA := HubPolicy{}.WithClientFloors(minAppA, minProtoA).WithBuildFloors(floorsA)
		policyB := HubPolicy{}.WithClientFloors(minAppB, minProtoB).WithBuildFloors(floorsB)

		platform := rapid.SampledFrom([]string{"ios", "android", "ios-app", "web", "cli"}).Draw(rt, "platform")
		channel := rapid.SampledFrom([]string{"", "beta"}).Draw(rt, "channel")
		build := rapid.SampledFrom([]int64{0, 50, 99, 100, 200, 201}).Draw(rt, "build")
		clientProtocol := rapid.IntRange(0, 3).Draw(rt, "clientProtocol")
		minHubProtocol := rapid.IntRange(0, 3).Draw(rt, "minHubProtocol")
		hubProtocol := rapid.IntRange(0, 3).Draw(rt, "hubProtocol")
		a := policyA.CheckClientIdentity(hubProtocol, NewClientIdentity(platform, channel, build, clientProtocol, minHubProtocol))
		wantA := oracleClientVerdict(minAppA, minProtoA, floorsA, hubProtocol, platform, channel, build, clientProtocol, minHubProtocol)
		if a != wantA {
			rt.Fatalf("policy A verdict = %v, oracle %v", a, wantA)
		}
		b := policyB.CheckClientIdentity(hubProtocol, NewClientIdentity(platform, channel, build, clientProtocol, minHubProtocol))
		wantB := oracleClientVerdict(minAppB, minProtoB, floorsB, hubProtocol, platform, channel, build, clientProtocol, minHubProtocol)
		if b != wantB {
			rt.Fatalf("policy B verdict = %v, oracle %v", b, wantB)
		}
		if a == ClientTooOld() && b != ClientTooOld() {
			rt.Fatalf("raising floors revived old client: A=%v B=%v platform=%q channel=%q build=%d cp=%d mh=%d hub=%d floorsA=%v floorsB=%v",
				a, b, platform, channel, build, clientProtocol, minHubProtocol, hubProtocol, floorsA, floorsB)
		}
	})
}

type rapidPreflightStore struct {
	settings map[string]any
	tokens   []db.DeviceToken
}

func (s *rapidPreflightStore) Setting(_ context.Context, key string, out any) (bool, error) {
	v, ok := s.settings[key]
	if !ok {
		return false, nil
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return false, err
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return true, err
	}
	return true, nil
}

func (s *rapidPreflightStore) DeviceTokens(context.Context) ([]db.DeviceToken, error) {
	return s.tokens, nil
}

type rapidPreflightExpectation struct {
	findings   []ClientVerdict
	observed   int
	rejected   int
	unobserved int
	lockout    bool
	known      int
	recover    int
	mismatch   int
}

func oraclePreflight(
	now time.Time,
	tokens []db.DeviceToken,
	apps map[string]assistantwire.ClientApp,
	minApp, minProto int,
	floors map[string]int64,
	hubProtocol int,
) rapidPreflightExpectation {
	names := map[string]string{}
	for _, token := range tokens {
		if token.RevokedAt != nil {
			continue
		}
		if token.ExpiresAt != nil && !token.ExpiresAt.After(now) {
			continue
		}
		names[token.ID] = token.Name
	}
	var exp rapidPreflightExpectation
	if len(apps) == 0 {
		exp.unobserved = len(names)
		return exp
	}
	observed := map[string]struct{}{}
	rejected := map[string]struct{}{}
	for id, app := range apps {
		if now.Sub(app.SeenAt) > ClientAppsMaxAge {
			continue
		}
		name, registered := names[id]
		if !registered && id != "" && !strings.HasPrefix(id, "pair_") {
			continue
		}
		if registered {
			observed[id] = struct{}{}
		}
		build, _ := strconv.Atoi(app.Build)
		reason := oracleClientVerdict(minApp, minProto, floors, hubProtocol, app.Platform, app.Channel, int64(build), app.ClientProtocol, app.MinHubProtocol)
		if reason == ClientCompatible() {
			continue
		}
		if registered {
			rejected[id] = struct{}{}
		}
		exp.findings = append(exp.findings, ClientVerdict{id: id, name: name, app: app, reason: reason})
	}
	sort.SliceStable(exp.findings, func(i, j int) bool {
		if !exp.findings[i].app.SeenAt.Equal(exp.findings[j].app.SeenAt) {
			return exp.findings[i].app.SeenAt.After(exp.findings[j].app.SeenAt)
		}
		return exp.findings[i].name < exp.findings[j].name
	})
	exp.observed = len(observed)
	exp.rejected = len(rejected)
	exp.unobserved = len(names) - exp.observed
	if exp.unobserved < 0 {
		exp.unobserved = 0
	}
	exp.lockout = exp.observed > 0 && exp.rejected == exp.observed
	exp.known = len(exp.findings)
	for _, f := range exp.findings {
		if f.reason == ClientTooOld() {
			exp.recover++
		}
		if f.reason == HubTooOld() {
			exp.mismatch++
		}
	}
	return exp
}

type preflightFailure interface {
	Fatalf(format string, args ...any)
}

func checkPreflightAgainstOracle(t preflightFailure, label string, now time.Time, tokens []db.DeviceToken, apps map[string]assistantwire.ClientApp, hasSetting bool, minApp, minProto int, floors map[string]int64, hubProtocol int) *ClientPreflight {
	store := &rapidPreflightStore{tokens: tokens}
	if hasSetting {
		store.settings = map[string]any{ClientAppsSetting: apps}
	}
	policy := HubPolicy{}.WithClientFloors(minApp, minProto).WithBuildFloors(floors)
	got, err := CollectClientPreflight(context.Background(), store, policy, hubProtocol, now)
	if err != nil {
		t.Fatalf("%s: CollectClientPreflight error: %v", label, err)
	}
	want := oraclePreflight(now, tokens, apps, minApp, minProto, floors, hubProtocol)
	if got.Blocking() != (len(got.findings) > 0) {
		t.Fatalf("%s: Blocking=%v with %d findings", label, got.Blocking(), len(got.findings))
	}
	if !reflect.DeepEqual(got.findings, want.findings) {
		t.Fatalf("%s: findings = %+v, want %+v", label, got.findings, want.findings)
	}
	cov := got.Coverage()
	if cov.KnownAffected() != want.known || cov.Recoverable() != want.recover ||
		cov.ServerMismatch() != want.mismatch || cov.ManageableObserved() != want.observed ||
		cov.ManageableRejected() != want.rejected || cov.UnobservedManageable() != want.unobserved ||
		cov.LastEntryLockout() != want.lockout || got.LastEntryLockout() != want.lockout {
		t.Fatalf("%s: coverage = known=%d recoverable=%d mismatch=%d observed=%d rejected=%d unobserved=%d lockout=%v (LastEntry=%v), want %+v",
			label, cov.KnownAffected(), cov.Recoverable(), cov.ServerMismatch(), cov.ManageableObserved(),
			cov.ManageableRejected(), cov.UnobservedManageable(), cov.LastEntryLockout(), got.LastEntryLockout(), want)
	}
	return got
}

func TestRapidClientPreflightCoverageAccounting(t *testing.T) {
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	revoked := now.Add(-time.Hour)
	expired := now.Add(-time.Minute)
	fresh := now.Add(-time.Hour)
	stale := now.Add(-ClientAppsMaxAge - time.Hour)
	noFloors := map[string]int64{}

	counts := map[string]int{}
	mark := func(branch string) { counts[branch]++ }

	// 1. Missing inventory with no tokens.
	checkPreflightAgainstOracle(t, "empty", now, nil, nil, false, 0, 0, noFloors, 1)
	mark("missing_setting_empty")
	// 2. Missing setting with active and inactive tokens.
	tokens := []db.DeviceToken{
		{ID: "d0", Name: "Phone A"},
		{ID: "d1", Name: "Phone B", RevokedAt: &revoked},
		{ID: "d2", Name: "Phone C", ExpiresAt: &expired},
	}
	checkPreflightAgainstOracle(t, "missing_setting_tokens", now, tokens, nil, false, 0, 0, noFloors, 1)
	mark("missing_setting_tokens")
	// 3. Empty stored inventory behaves the same as missing.
	checkPreflightAgainstOracle(t, "empty_inventory", now, tokens, map[string]assistantwire.ClientApp{}, true, 0, 0, noFloors, 1)
	mark("empty_inventory")
	// 4. Mixed inventory: compatible, app_too_old, hub_too_old, pair, ghost, stale, revoked/expired token.
	tokens = []db.DeviceToken{
		{ID: "d0", Name: "Phone A"},
		{ID: "d1", Name: "Phone B"},
		{ID: "d2", Name: "Phone C"},
		{ID: "d3", Name: "Revoked", RevokedAt: &revoked},
		{ID: "d4", Name: "Expired", ExpiresAt: &expired},
		{ID: "d5", Name: "Stale"},
	}
	apps := map[string]assistantwire.ClientApp{
		"d0":     {Platform: "ios", Version: "2.0", Build: "200", ClientProtocol: 2, MinHubProtocol: 1, SeenAt: now.Add(-time.Hour)},
		"d1":     {Platform: "ios", Version: "0.5", Build: "bad", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now.Add(-2 * time.Hour)},
		"d2":     {Platform: "android", Version: "2.0", Build: "200", ClientProtocol: 2, MinHubProtocol: 2, SeenAt: fresh},
		"pair_1": {Platform: "ios", Version: "0.5", Build: "1", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now.Add(-30 * time.Minute)},
		"ghost":  {Platform: "ios", Version: "0.5", Build: "1", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now},
		"d3":     {Platform: "ios", Version: "0.5", Build: "1", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now},
		"d4":     {Platform: "ios", Version: "0.5", Build: "1", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now},
		"d5":     {Platform: "ios", Version: "0.5", Build: "1", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: stale},
	}
	got := checkPreflightAgainstOracle(t, "mixed", now, tokens, apps, true, 50, 2, map[string]int64{"ios": 100}, 1)
	if !got.Blocking() || got.Coverage().KnownAffected() != 3 || got.Coverage().Recoverable() != 2 ||
		got.Coverage().ServerMismatch() != 1 || got.Coverage().ManageableObserved() != 3 ||
		got.Coverage().ManageableRejected() != 2 || got.Coverage().UnobservedManageable() != 1 ||
		got.Coverage().LastEntryLockout() {
		t.Fatalf("mixed coverage unexpected: %+v", got.Coverage())
	}
	mark("mixed_inventory")
	mark("recoverable_finding")
	mark("server_mismatch_finding")
	mark("pair_finding")
	mark("stale_report_skipped")
	mark("revoked_expired_token_skipped")
	// 5. Last-entry lockout: the only observed manageable device is rejected.
	lockTokens := []db.DeviceToken{{ID: "d0", Name: "Only Phone"}}
	lockApps := map[string]assistantwire.ClientApp{
		"d0": {Platform: "ios", Version: "0.5", Build: "10", ClientProtocol: 1, MinHubProtocol: 1, SeenAt: now},
	}
	got = checkPreflightAgainstOracle(t, "lockout", now, lockTokens, lockApps, true, 0, 2, noFloors, 1)
	if !got.LastEntryLockout() || got.Coverage().ManageableObserved() != 1 || got.Coverage().ManageableRejected() != 1 {
		t.Fatalf("lockout not reported: %+v", got.Coverage())
	}
	mark("lockout_true")
	// 6. Compatible pair plus unobserved registered token: no findings and no lockout.
	tokens = []db.DeviceToken{{ID: "d0", Name: "Idle Phone"}}
	apps = map[string]assistantwire.ClientApp{
		"pair_1": {Platform: "web", Version: "2.0", Build: "0", ClientProtocol: 2, MinHubProtocol: 1, SeenAt: now},
	}
	got = checkPreflightAgainstOracle(t, "pair_compatible", now, tokens, apps, true, 0, 2, noFloors, 1)
	if got.Blocking() || got.LastEntryLockout() || got.Coverage().UnobservedManageable() != 1 {
		t.Fatalf("pair compatible coverage unexpected: %+v", got.Coverage())
	}
	mark("lockout_false")
	mark("pair_compatible")
	requireUpgradeWitnessCoverage(t, "client preflight", counts)

	poolTokens := []string{"d0", "d1", "d2", "pair_1"}
	poolApps := []string{"d0", "d1", "d2", "pair_1", "ghost", ""}
	platforms := []string{"ios", "ios-app", "android", "web", "cli", "unknown"}
	builds := []string{"0", "50", "99", "100", "200", "202612241200", "bad"}

	rapid.Check(t, func(rt *rapid.T) {
		var tokens []db.DeviceToken
		for i, id := range poolTokens {
			if !rapid.Bool().Draw(rt, "present_"+id) {
				continue
			}
			token := db.DeviceToken{ID: id, Name: rapid.StringMatching(`[A-Za-z ]{0,8}`).Draw(rt, "name_"+id)}
			switch rapid.IntRange(0, 2).Draw(rt, "tokenState_"+id) {
			case 1:
				at := now.Add(-time.Duration(i+1) * time.Hour)
				token.RevokedAt = &at
			case 2:
				at := now.Add(-time.Duration(i+1) * time.Hour)
				token.ExpiresAt = &at
			}
			tokens = append(tokens, token)
		}
		hasSetting := rapid.Bool().Draw(rt, "hasSetting")
		apps := map[string]assistantwire.ClientApp{}
		if hasSetting {
			for i, id := range poolApps {
				if !rapid.Bool().Draw(rt, "appPresent_"+id) {
					continue
				}
				seen := now.Add(-time.Duration(i+1) * time.Hour)
				if rapid.Bool().Draw(rt, "appStale_"+id) {
					seen = now.Add(-ClientAppsMaxAge - time.Duration(i+1)*time.Hour)
				}
				apps[id] = assistantwire.ClientApp{
					Platform:       rapid.SampledFrom(platforms).Draw(rt, "appPlatform_"+id),
					Channel:        rapid.SampledFrom([]string{"", "stable", "beta"}).Draw(rt, "appChannel_"+id),
					Version:        rapid.SampledFrom([]string{"0.5", "2.0"}).Draw(rt, "appVersion_"+id),
					Build:          rapid.SampledFrom(builds).Draw(rt, "appBuild_"+id),
					ClientProtocol: rapid.IntRange(0, 3).Draw(rt, "appCP_"+id),
					MinHubProtocol: rapid.IntRange(0, 3).Draw(rt, "appMH_"+id),
					SeenAt:         seen,
				}
			}
		}
		minApp := rapid.SampledFrom([]int{0, 50, 100, 202612241200}).Draw(rt, "minApp")
		minProto := rapid.SampledFrom([]int{0, 2}).Draw(rt, "minProto")
		floors := map[string]int64{}
		if rapid.Bool().Draw(rt, "hasIOSFloor") {
			floors["ios"] = rapid.SampledFrom([]int64{0, 100, 202612241200}).Draw(rt, "iosFloor")
		}
		if rapid.Bool().Draw(rt, "hasAndroidBetaFloor") {
			floors["android/beta"] = rapid.SampledFrom([]int64{0, 50, 100}).Draw(rt, "androidBetaFloor")
		}
		hubProtocol := rapid.SampledFrom([]int{1, 2}).Draw(rt, "hubProtocol")
		checkPreflightAgainstOracle(rt, "rapid", now, tokens, apps, hasSetting, minApp, minProto, floors, hubProtocol)
	})
}

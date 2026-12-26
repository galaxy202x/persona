package main

import (
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/overview"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/portrait"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

// Each read setting has a single-field change from Defaults. This also guards
// against a missing assignment being masked by another setting in the update.
func TestUpdateConfigFields(t *testing.T) {
	t.Setenv(curate.StandingAutoPromoteEnv, "")
	t.Setenv(curate.ClaimsReadEnv, "")
	t.Setenv(curate.ApplicabilityMergeEnv, "")
	t.Cleanup(func() { overview.SetExitApplicabilityMerge("") })

	const (
		memory       = iota // includes person exports, standing traces and the page pool
		refresh             // also reset overview and portrait refresh deduplication
		dropPortrait        // also discard the saved portrait projection
	)
	reads := map[string]struct {
		raw    string
		effect int
	}{
		"Language":                      {`{"language":"en"}`, dropPortrait},
		"Timezone":                      {`{"timezone":"UTC"}`, dropPortrait},
		"StandingAutoPromote":           {`{"standing_auto_promote":"active"}`, dropPortrait},
		"AllowS6CorroboratedFourFacets": {`{"allow_s6_corroborated_four_facets":false}`, dropPortrait},
		"ApplicabilityMerge":            {`{"applicability_merge":"shadow"}`, dropPortrait},
		"ClaimsRead":                    {`{"claims_read":"on"}`, dropPortrait},
		"OverviewStanding":              {`{"overview_standing":"single"}`, refresh},
		"OverviewPrincipleV2":           {`{"overview_principle_v2":"shadow"}`, refresh},
		"OverviewPrincipleV2Error":      {`{"overview_principle_v2":"invalid"}`, refresh},
		"FocusPeopleLimit":              {`{"focus_people_limit":10}`, memory},
		"PeoplePortraitDualChannel":     {`{"people_portrait_dual_channel":false}`, memory},
		"AutoApplyKinds":                {`{"auto_apply_kinds":[]}`, memory},         // overview writeback status
		"PrivateKeywords":               {`{"privacy_keywords":["sample"]}`, memory}, // online tension brief
		"StandingProfile":               {`{"standing_profile":"core15"}`, memory},
		"ResidentBytes":                 {`{"resident_bytes":4096}`, memory},
		"SelfcardAtlas":                 {`{"selfcard_atlas":true}`, memory},
		"WireApplicability":             {`{"wire_applicability":true}`, memory},
		"StanceLayer":                   {`{"stance_layer":"on"}`, memory},
	}

	// These settings affect work scheduling, future writes, diagnostics,
	// isolated stance/history pipelines or model calls, not cached projections.
	hot := `DailyAt WeeklyAt PauseBackground SettleV2 ApplicabilityMergeCoercedFromConfig
		StanceV2Mode StanceV2 HistoryLane ModelRoute ModelPrimary ModelLong ModelShort
		ModelFallback ModelLongAbove ModelTimeout ModelEffort
		Sources FastIncludeAgents IncludeMachines ExcludeMachines`
	// Keep the existing startup-only contract for proposal policy, extraction
	// and triage, graph schema, replay planning, weekly aging and fast cadence.
	restart := `Mode ShadowDays AutoApplyMinPrecision ProposalExpiryDays
		DailyTier WeeklyTier ActivityDays Tiers EngagedDays NoiseMembers MentionWindow
		AdmitAllBelowTokens AIMinRelevance PinChats BlockChats BlockSenders BulkDomains
		OwnerAliases Graph CustomTypes CustomPredicates BackfillDays RerunRange StaleDays FastMinutes`

	check := func(typ reflect.Type, names []string) {
		t.Helper()
		seen := make(map[string]bool)
		for _, name := range names {
			if _, ok := typ.FieldByName(name); !ok || seen[name] {
				t.Errorf("%s.%s: unknown or duplicate classification", typ, name)
			}
			seen[name] = true
		}
		for i := 0; i < typ.NumField(); i++ {
			if name := typ.Field(i).Name; !seen[name] {
				t.Errorf("%s.%s: classify the read dependencies and reload behavior", typ, name)
			}
		}
	}
	names := strings.Fields(hot + " " + restart)
	for name := range reads {
		names = append(names, name)
	}
	check(reflect.TypeOf(curate.Config{}), names)
	// All fields in these blocks are hot, outside the memory.entries path.
	check(reflect.TypeOf(curate.StanceV2Config{}), []string{"Mode"})
	check(reflect.TypeOf(curate.SourcesConfig{}), []string{"Agents"})
	check(reflect.TypeOf(curate.HistoryLaneConfig{}), strings.Fields(`Enabled Mode Shadow
		Sources HistoryHorizon Windows Model Effort MaxTokens MaxConcurrency MaxRPM MemoryYieldMiB
		MaxCallsPerNight MaxBytesPerNight MaxDaysPerNight PilotMonths PilotChats`))

	for name, tc := range reads {
		t.Run(name, func(t *testing.T) {
			raw := []byte(tc.raw)
			want, err := parseAppConfig(raw)
			if err != nil {
				t.Fatal(err)
			}
			before := curate.Defaults()
			if reflect.DeepEqual(reflect.ValueOf(before).FieldByName(name).Interface(), reflect.ValueOf(want).FieldByName(name).Interface()) {
				t.Fatal("fixture did not change the classified field")
			}
			a := &app{c: &curate.Curator{Cfg: before}}
			m := &a.memCache
			m.memValid, m.ppValid, m.traceExtrasValid, m.exitValid, m.aliasValid = true, true, true, true, true
			a.ovRefreshValid, a.portraitRefOK, a.portraitHasFP = true, true, true
			a.portraitSnap = portrait.New("zh-Hans")
			if err := a.UpdateConfig(raw); err != nil {
				t.Fatal(err)
			}
			if got := a.cfg(); !reflect.DeepEqual(got, want) || got.LedgerPolicy() != want.LedgerPolicy() {
				t.Fatalf("wrong curator config after applying %s", tc.raw)
			}
			if m.gen != 1 || m.memValid || m.ppValid || m.traceExtrasValid || m.exitValid || m.aliasValid {
				t.Fatalf("read caches not invalidated exactly once (gen=%d)", m.gen)
			}
			if a.ovRefreshValid != (tc.effect < refresh) || a.portraitRefOK != (tc.effect < refresh) {
				t.Fatal("incorrect refresh deduplication state")
			}
			drop := tc.effect == dropPortrait
			if (a.portraitSnap == nil) != drop || a.portraitHasFP == drop || (a.portraitSeq == 1) != drop {
				t.Fatal("incorrect portrait snapshot, fingerprint or sequence")
			}
			if err := a.UpdateConfig(raw); err != nil {
				t.Fatal(err)
			}
			if m.gen != 1 {
				t.Fatal("identical update invalidated caches")
			}
		})
	}
}

func TestUpdateConfigLedgerDefaultsAndSnapshots(t *testing.T) {
	a := &app{c: &curate.Curator{Cfg: curate.Defaults()}}
	apply := func(raw string) curate.Config {
		t.Helper()
		if err := a.UpdateConfig([]byte(raw)); err != nil {
			t.Fatal(err)
		}
		return a.cfg()
	}
	on := apply(`{"allow_s6_corroborated_four_facets":true}`)
	if on.AllowS6CorroboratedFourFacets == nil || a.memCacheGeneration() != 0 {
		t.Fatal("explicit default should be stored without invalidation")
	}
	const raw = `{"allow_s6_corroborated_four_facets":false,"privacy_keywords":["first"],"resident_bytes":4096}`
	off := apply(raw)
	again := apply(raw)
	if off.AllowS6CorroboratedFourFacets == again.AllowS6CorroboratedFourFacets || &off.PrivateKeywords[0] == &again.PrivateKeywords[0] {
		t.Fatal("snapshots share mutable fields")
	}
	reset := apply(`{"privacy_keywords":["second"]}`)
	if !on.LedgerPolicy().AllowS6CorroboratedFourFacets || off.LedgerPolicy().AllowS6CorroboratedFourFacets ||
		off.PrivateKeywords[0] != "first" || reset.AllowS6CorroboratedFourFacets != nil ||
		!reset.LedgerPolicy().AllowS6CorroboratedFourFacets || reset.ResidentBytes != 4096 || a.memCacheGeneration() != 2 {
		t.Fatal("incorrect snapshot, default restoration or combined invalidation")
	}
}

// The agent session settings apply to the next pass; leaving them out again restores the defaults.
func TestUpdateConfigAgentSources(t *testing.T) {
	a := &app{c: &curate.Curator{Cfg: curate.Defaults()}}
	if err := a.UpdateConfig([]byte(`{"sources":{"agents":false},"fast_include_agents":false,"include_machines":["m1"],"exclude_machines":["m2"]}`)); err != nil {
		t.Fatal(err)
	}
	f := a.cfg().AgentFilter()
	if !f.Off || !reflect.DeepEqual(f.Include, []string{"m1"}) || !reflect.DeepEqual(f.Exclude, []string{"m2"}) || a.cfg().FastAgentsOn() {
		t.Fatalf("not applied: %+v, fast %t", f, a.cfg().FastAgentsOn())
	}
	if err := a.UpdateConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if !a.cfg().AgentFilter().Allows("m2") || !a.cfg().FastAgentsOn() {
		t.Fatalf("defaults not restored: %+v", a.cfg().AgentFilter())
	}
}

func TestUpdateConfigReadLanguageAndCutoff(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a := &app{hubLoc: time.UTC, c: &curate.Curator{
		St: st, Live: &curate.Live{}, Cfg: curate.Defaults(), Loc: time.UTC, Lang: "zh-Hans",
		Now: func() time.Time { return time.Date(2026, 1, 2, 1, 0, 0, 0, time.UTC) },
	}}
	a.c.Publish()
	old := a.c.Live.Snapshot()
	if err := a.UpdateConfig([]byte(`{"language":"en","timezone":"America/New_York","focus_people_limit":10,"people_portrait_dual_channel":false}`)); err != nil {
		t.Fatal(err)
	}
	key := a.personPortraitsKey(old.State, a.memCacheGeneration(), "", sharedClaimsInput{})
	if key.lang != "en" || key.focusLimit != 10 || key.dualChannel || a.serviceAsOfDay() != "2025-12-31" {
		t.Fatal("person exports or ledger cutoff still use startup settings")
	}
	if a.profileSnapshot(old.State).Lang != "en" || a.c.Live.Snapshot().Profile.Lang != "en" || old.Profile.Lang != "zh-Hans" {
		t.Fatal("profile was stale or the previous snapshot was mutated")
	}
	if err := a.UpdateConfig([]byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if a.serviceAsOfDay() != "2026-01-01" || a.profileSnapshot(old.State).Lang != "zh-Hans" {
		t.Fatal("clearing overrides did not restore hub defaults")
	}
}

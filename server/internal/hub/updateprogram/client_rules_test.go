package updateprogram

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	installupgrade "github.com/nwverse/persona/server/internal/upgrade"
)

// inventoryStore is the persisted side of the same installation: what the direct deployment check reads.
type inventoryStore struct {
	apps   map[string]assistantwire.ClientApp
	tokens []db.DeviceToken
}

func (s inventoryStore) Setting(_ context.Context, _ string, out any) (bool, error) {
	raw, err := json.Marshal(s.apps)
	if err != nil {
		return false, err
	}
	return true, json.Unmarshal(raw, out)
}

func (s inventoryStore) DeviceTokens(context.Context) ([]db.DeviceToken, error) { return s.tokens, nil }

func betaFloor(build int64) installupgrade.HubPolicy {
	return installupgrade.HubPolicy{}.WithClientFloors(0, proto.MinClientProtocol).WithBuildFloors(map[string]int64{"android/beta": build})
}

func collect(t interface{ Fatal(...any) }, policy, running installupgrade.HubPolicy, protocol int, s inventoryStore, now time.Time) (installupgrade.ImpactCoverage, ImpactSet, []proto.HubUpgradeClient) {
	apps := map[string]assistantwire.ClientApp{}
	for id, app := range s.apps {
		apps[id] = app
	}
	snapshot, impact := policy.NewSnapshot(1, protocol), ImpactSet{}
	rows, coverage, err := CollectUpgradeClients(context.Background(), &snapshot, policy, protocol, impact, PreflightDeps{
		Now: func() time.Time { return now }, Running: running,
		Inventory: coverageInventory{apps: apps, names: installupgrade.RegisteredDevices(s.tokens, now)},
	})
	if err != nil {
		t.Fatal(err)
	}
	return coverage, impact, rows
}

// The same inventory under the same rules gives the same impact online and in the direct deployment check.
func TestImpactReportsAgree(t *testing.T) {
	now := time.Date(2026, 12, 26, 12, 0, 0, 0, time.UTC)
	revoked := now.Add(-time.Hour)
	rapid.Check(t, func(rt *rapid.T) {
		s := inventoryStore{apps: map[string]assistantwire.ClientApp{}}
		for i, id := range []string{"a", "b", "c", "pair_1", "removed"} {
			if id != "removed" && id != "pair_1" {
				token := db.DeviceToken{ID: id, Name: "Device " + id}
				if rapid.Bool().Draw(rt, "revoked "+id) {
					token.RevokedAt = &revoked
				}
				s.tokens = append(s.tokens, token)
			}
			if rapid.Bool().Draw(rt, "reported "+id) {
				s.apps[id] = assistantwire.ClientApp{
					Platform: rapid.SampledFrom([]string{"ios", "android"}).Draw(rt, "platform "+id),
					Channel:  rapid.SampledFrom([]string{"", "beta"}).Draw(rt, "channel "+id),
					Build:    rapid.SampledFrom([]string{"", "9", "10", "20"}).Draw(rt, "build "+id),
					Version:  "1.0", SeenAt: now.Add(-time.Duration(i) * time.Hour),
					ClientProtocol: rapid.IntRange(0, 3).Draw(rt, "protocol "+id), MinHubProtocol: rapid.IntRange(0, 2).Draw(rt, "min hub "+id),
				}
			}
		}
		policy := installupgrade.HubPolicy{}.
			WithClientFloors(rapid.SampledFrom([]int{0, 10}).Draw(rt, "min build"), rapid.IntRange(0, 3).Draw(rt, "min protocol")).
			WithBuildFloors(map[string]int64{"android/beta": rapid.SampledFrom([]int64{0, 10, 20}).Draw(rt, "beta floor")})
		direct, err := installupgrade.CollectClientPreflight(context.Background(), s, policy, 1, now)
		if err != nil {
			rt.Fatal(err)
		}
		online, impact, rows := collect(rt, policy, installupgrade.HubPolicy{}, 1, s, now)
		summary := func(c installupgrade.ImpactCoverage) string {
			return fmt.Sprint(c.KnownAffected(), c.Recoverable(), c.ServerMismatch(), c.ManageableObserved(), c.ManageableRejected(),
				c.UnobservedManageable(), c.LastEntryLockout())
		}
		if got, want := summary(online), summary(direct.Coverage()); got != want {
			rt.Fatalf("online impact %s, direct %s", got, want)
		}
		if len(rows) != online.KnownAffected() || direct.Blocking() != (len(rows) > 0) {
			rt.Fatalf("%d rows for %d affected clients, direct blocking=%v", len(rows), online.KnownAffected(), direct.Blocking())
		}
		if online.NewlyAffected() != len(impact) || online.NewlyAffected()+online.AlreadyIncompatible() != online.KnownAffected() {
			rt.Fatalf("impact set of %d does not match %+v", len(impact), online)
		}
	})
}

// What a refusal means still differs: a client the running Hub already refuses needs no online confirmation, while a
// direct deployment is refused for it.
func TestImpactReportsKeepTheirBlockingRules(t *testing.T) {
	now := time.Now().UTC()
	s := inventoryStore{tokens: []db.DeviceToken{{ID: "phone", Name: "Phone"}}, apps: map[string]assistantwire.ClientApp{
		"phone": {Platform: "android", Channel: "beta", Version: "1.0", Build: "50", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: 1, SeenAt: now},
	}}
	policy := betaFloor(100)
	coverage, impact, rows := collect(t, policy, policy, proto.Protocol, s, now)
	if len(impact) != 0 || coverage.NewlyAffected() != 0 || coverage.AlreadyIncompatible() != 1 || len(rows) != 1 || !rows[0].PreviouslyIncompatible {
		t.Fatalf("online: impact=%v coverage=%+v rows=%+v", impact, coverage, rows)
	}
	direct, err := installupgrade.CollectClientPreflight(t.Context(), s, policy, proto.Protocol, now)
	if err != nil || !direct.Blocking() {
		t.Fatalf("direct check allowed a refused client: %v", err)
	}
}

// One client, three programs: admission follows the running Hub's rules, the online preflight the candidate's and the
// direct deployment check those of the program it runs from. Raising any one of them moves only its own verdict.
func TestEachEntryPointUsesItsOwnRules(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	url, drop, err := dbtest.Own(t.Context(), base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	store, err := db.Open(t.Context(), url, db.HubSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	now := time.Now().UTC()
	if err := store.CreateDeviceToken(t.Context(), db.DeviceToken{ID: "phone", Name: "Phone", Kind: "phone", Role: "full"}, "fixture"); err != nil {
		t.Fatal(err)
	}
	app := assistantwire.ClientApp{Platform: "android", Channel: "beta", Version: "1.0", Build: "50", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: 1, SeenAt: now}
	inventory := inventoryStore{apps: map[string]assistantwire.ClientApp{"phone": app}, tokens: []db.DeviceToken{{ID: "phone", Name: "Phone"}}}
	if err := store.PutSetting(t.Context(), installupgrade.ClientAppsSetting, inventory.apps); err != nil {
		t.Fatal(err)
	}
	home := t.TempDir()
	t.Setenv("PERSONA_DATABASE_URL", "")
	config, err := json.Marshal(map[string]string{"token": "fixture", "database_url": url})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "hub.json"), config, 0o600); err != nil {
		t.Fatal(err)
	}
	const accepts, refuses = 10, 100
	for _, test := range []struct {
		name                       string
		running, candidate, target int64
	}{
		{"none", accepts, accepts, accepts},
		{"running Hub", refuses, accepts, accepts},
		{"candidate", accepts, refuses, accepts},
		{"deployed program", accepts, accepts, refuses},
	} {
		t.Run(test.name, func(t *testing.T) {
			code, _ := ClientIncompatibility(betaFloor(test.running), BuildInfo{Platform: "android", Channel: "beta", Build: 50,
				ClientProtocol: app.ClientProtocol, MinHubProtocol: app.MinHubProtocol})
			if (code != "") != (test.running == refuses) {
				t.Errorf("admission = %q", code)
			}
			_, impact, _ := collect(t, betaFloor(test.candidate), betaFloor(test.running), proto.Protocol, inventory, now)
			if (len(impact) != 0) != (test.candidate == refuses) {
				t.Errorf("online impact = %v", impact)
			}
			declaration := func() (json.RawMessage, error) {
				return json.RawMessage(fmt.Sprintf(`{"format":1,"client":{"build_floors":{"android/beta":%d}}}`, test.target)), nil
			}
			inspection := inspectUpgradeDetail(t.Context(), home, declaration, db.CurrentCompatibility, nil)
			if inspection.Verdict != DirectStart || inspection.Clients.Blocking() != (test.target == refuses) {
				t.Errorf("direct check = %v, %v, blocking=%v", inspection.Verdict, inspection.Reason, inspection.Clients.Blocking())
			}
		})
	}
}

type liveInventory struct {
	visitStubInventory
	live []LiveClient
}

func (l liveInventory) LiveClients() []LiveClient { return l.live }

// The request names the channel of the app that sent it. An app that names none keeps what its connection said.
func TestVisitUpgradeClientsKeepsTheChannel(t *testing.T) {
	app := func(channel string) assistantwire.ClientApp {
		return assistantwire.ClientApp{Platform: "android", Channel: channel, Version: "1", Build: "7"}
	}
	for _, test := range []struct{ request, known, want string }{
		{"beta", "", "beta"}, {"", "beta", "beta"}, {"beta", "beta", "beta"}, {"", "", ""},
	} {
		for _, live := range []bool{true, false} {
			deps, apps := visitDeps(NewRequester("phone", app(test.request))), map[string]assistantwire.ClientApp{}
			if live {
				deps.Inventory = liveInventory{live: []LiveClient{{ID: "phone", Role: RoleFull, App: app(test.known)}}}
			} else {
				apps["phone"] = app(test.known)
			}
			visits := 0
			VisitUpgradeClients(t.Context(), deps, apps, func(_ string, got assistantwire.ClientApp, _, requesting bool) {
				visits++
				if got.Channel != test.want || !requesting {
					t.Errorf("%+v live=%v: channel %q requesting=%v", test, live, got.Channel, requesting)
				}
			})
			if visits != 1 {
				t.Errorf("%+v live=%v: visited %d times", test, live, visits)
			}
		}
	}
}

// The confirmation covers exact identities: an app that moved to another channel is a new impact to confirm.
func TestImpactIdentityIncludesTheChannel(t *testing.T) {
	now := time.Now().UTC()
	impact := func(channel string) ImpactSet {
		s := inventoryStore{tokens: []db.DeviceToken{{ID: "phone"}}, apps: map[string]assistantwire.ClientApp{
			"phone": {Platform: "ios", Channel: channel, Version: "1.0", Build: "10", ClientProtocol: proto.MinClientProtocol, MinHubProtocol: 1, SeenAt: now},
		}}
		_, set, _ := collect(t, installupgrade.HubPolicy{}.WithClientFloors(20, 0), installupgrade.RunningHubPolicy(), proto.Protocol, s, now)
		return set
	}
	stable, beta := impact(""), impact("beta")
	if len(stable) != 1 || len(beta) != 1 || maps.Equal(stable, beta) || !maps.Equal(stable, impact("")) {
		t.Fatalf("stable = %v, beta = %v", stable, beta)
	}
}

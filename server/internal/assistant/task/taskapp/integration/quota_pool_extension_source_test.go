package integration_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/usagesource"
)

const extensionPoolSource = "extension:example-usage/team_pool"

// extensionPoolAccount is one account of an extension's usage answer: its 5-hour and weekly use, when each resets
// and how long ago it was sampled.
func extensionPoolAccount(id string, now time.Time, shortUsed float64, shortReset time.Duration, weekUsed float64, weekReset, age time.Duration) usagesource.ExtensionAccount {
	at := func(d time.Duration) *time.Time { t := now.Add(d); return &t }
	return usagesource.ExtensionAccount{ID: id, Provider: "claude", Name: id, SampledAt: at(-age), Windows: []usagesource.ExtensionWindow{
		{Label: "5h", UsedPercent: &shortUsed, ResetsAt: at(shortReset)},
		{Label: "7d", UsedPercent: &weekUsed, ResetsAt: at(weekReset)},
	}}
}

// extensionPoolDevices are the real devices polling one direct usage contribution that answers with accounts.
func extensionPoolDevices(t *testing.T, h *autoRetryHub, accounts []usagesource.ExtensionAccount) *autoRetryDevices {
	t.Helper()
	answer, err := json.Marshal(usagesource.ExtensionAnswer{Accounts: accounts})
	if err != nil {
		t.Fatal(err)
	}
	source := devices.NewDirectUsageSource("example-usage", "team_pool", "Team pool", time.Now())
	read := make(chan struct{}, 1)
	polled := devices.New(devices.Options{
		Hub:                noopDevicesHost{},
		DirectUsageSources: func() []devices.DirectUsageSource { return []devices.DirectUsageSource{source} },
		DirectUsageQuery: func(context.Context, devices.DirectUsageSource) (json.RawMessage, error) {
			select {
			case read <- struct{}{}:
			default:
			}
			return answer, nil
		},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); _ = polled.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	<-read
	waitWorkspaceCond(t, "the extension's accounts reach dispatch", func() bool {
		for _, a := range polled.UsageAccounts(ctx) {
			if strings.HasPrefix(a.Origin, extensionPoolSource+":account:") {
				return true
			}
		}
		return false
	})
	return &autoRetryDevices{Devices: polled, hub: h}
}

// An extension's usage answer decides whether a plan task on a launcher bound to it starts: only fresh, used-up
// readings of every account hold it, until the first account recovers.
func TestPlanTaskFollowsBoundExtensionQuotaPool(t *testing.T) {
	const h, day = time.Hour, 24 * time.Hour
	now := time.Now().UTC().Truncate(time.Second)
	// The first account's week outlasts its 5-hour window, so the second account is the first to recover.
	weekSpent := extensionPoolAccount("a", now, 100, h, 100, 2*day, time.Minute)
	shortSpent := extensionPoolAccount("b", now, 100, 3*h, 40, 4*day, time.Minute)
	otherProvider := extensionPoolAccount("c", now, 100, 3*h, 40, 4*day, 4*day)
	otherProvider.Provider = "codex"
	for _, tc := range []struct {
		name, launcher string
		accounts       []usagesource.ExtensionAccount
		wait           time.Duration // 0: the task starts
	}{
		{"every account used up", "first", []usagesource.ExtensionAccount{weekSpent, shortSpent}, 3 * h},
		{"one account has room", "first", []usagesource.ExtensionAccount{weekSpent, extensionPoolAccount("b", now, 20, 3*h, 40, 4*day, time.Minute)}, 0},
		{"one account is out of date", "first", []usagesource.ExtensionAccount{weekSpent, extensionPoolAccount("b", now, 100, 3*h, 40, 4*day, 7*h)}, 0},
		{"one account is long out of date", "first", []usagesource.ExtensionAccount{weekSpent, extensionPoolAccount("b", now, 100, 3*h, 40, 4*day, 4*day)}, 0},
		{"one account has no reading", "first", []usagesource.ExtensionAccount{weekSpent, {ID: "b", Provider: "claude", Notice: "Not read yet"}}, 0},
		{"another provider's old account", "first", []usagesource.ExtensionAccount{weekSpent, shortSpent, otherProvider}, 3 * h},
		{"launcher outside the group", "second", []usagesource.ExtensionAccount{weekSpent, shortSpent}, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, hub := newAutoRetryStore(), newAutoRetryHub()
			if err := st.PutSetting(t.Context(), "assistant.admission", w.AdmissionSettings{LauncherGroups: []w.LauncherGroup{{
				Name: "team", Launchers: []string{"first"}, Cap: 4,
				QuotaPool: &w.GatewayQuotaPool{Source: extensionPoolSource, Provider: "claude"},
			}}}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutSetting(t.Context(), models.ModelRecordKey("agent.new"), models.ModelRecord{
				Binding: w.ModelBinding{Provider: "launcher." + tc.launcher, Model: "model-one"},
			}); err != nil {
				t.Fatal(err)
			}
			if err := st.PutSetting(t.Context(), "assistant", map[string]any{"machine_id": "server", "main": "conv1", "collaboration_roles": false}); err != nil {
				t.Fatal(err)
			}
			s := newService(assistant.Options{Hub: hub, Devices: extensionPoolDevices(t, hub, tc.accounts),
				Store: func() assistant.Store { return st }, Logf: t.Logf, StartAutoRetry: []time.Duration{}})
			t.Cleanup(s.Close)

			planID, todo := createAndWaitAutoRetryPlan(t, s, st, tc.name)
			starts := hub.startCalls()
			if tc.wait > 0 {
				if reset := now.Add(tc.wait).Format(time.RFC3339); len(starts) != 0 || !strings.Contains(todo.StartError, reset) {
					t.Fatalf("want the task held until %s, got %d starts, error %q", reset, len(starts), todo.StartError)
				}
				if q := planTaskSnapshot(t, st, planID).Queue; q != nil {
					t.Fatalf("the relay-only bounded wait took the task: %+v", q)
				}
				return
			}
			if len(starts) != 1 || starts[0]["launcher"] != tc.launcher || todo.StartError != "" {
				t.Fatalf("want one start on %s, got %v, error %q", tc.launcher, starts, todo.StartError)
			}
		})
	}
}

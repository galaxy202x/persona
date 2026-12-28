package devices

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Feed the ordinary wire response of one hub to another. No hub-private
// account key, source reference or collector details cross the link.
func TestUsageForwardedSubscription(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	local := proto.UsageAccount{
		Provider: "codex", Name: "Codex Pro", Plan: "pro", SampledAt: now.Add(-time.Minute),
		Windows: []proto.UsageWindow{uw("5h", 300, 10, now.Add(time.Hour)), uw("7d", 10080, 20, now.Add(24*time.Hour))},
	}
	const key = "example-account-key"
	upstream := local
	upstream.Local, upstream.CodexAccountKey = true, key
	upstream.Name, upstream.AccountLabel, upstream.SampledAt = "Team seat", "Writing", now
	upstream.Windows = slices.Clone(local.Windows)
	upstream.Windows[0].UsedPercent = 45
	upstream.Details = &proto.UsageAccountDetails{Email: "hidden@example.com"}
	feed := usageWindowsAnswer(mergeUsageAccounts([]proto.UsageAccount{upstream}, now), nil, now)
	body, err := json.Marshal(feed)
	if err != nil || strings.Contains(string(body), key) || strings.Contains(string(body), "hidden@example.com") {
		t.Fatalf("invalid public feed: %s, %v", body, err)
	}
	gate := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Write(body)
	}))
	defer gate.Close()
	var gateway usageGateways
	gateway.init(UsageConfig{Sources: []UsageSourceConfig{{ID: "pool", Name: "Pool", Type: "generic", URL: gate.URL, Key: "k"}}}, func() {}, t.Logf)
	gateway.pollDue(t.Context(), now)
	details := &proto.UsageAccountDetails{Email: "local@example.com", Plan: "pro"}
	manager := usageWindowsHub{gateways: gateway.accounts, byMachine: map[string]usageAnswer{
		"node": {at: now, accounts: []proto.UsageNodeAccount{{UsageAccount: local, AccountKey: key, Details: details, Launchers: []string{"codex"}}}},
	}}
	raw := manager.mergeLocked([]usageSource{{id: "node", name: "Desktop"}}, now)
	if len(raw) != 2 {
		t.Fatalf("scheduler must see both sources: %+v", raw)
	}
	wantID := usageAccountID(upstream)
	for n, input := range [][]proto.UsageAccount{raw, usageAccountDetails(raw)} {
		wantLabel := []string{"Writing", details.Email}[n]
		shown := usageWindowsAnswer(input, nil, now)["accounts"].([]proto.UsageAccount)
		if len(shown) != 1 {
			t.Fatalf("wanted one displayed subscription, got %+v", shown)
		}
		got := shown[0]
		if got.ID != wantID || got.Name != "Team seat" || got.AccountLabel != wantLabel ||
			got.Windows[0].UsedPercent != 45 || !got.SampledAt.Equal(now) || !got.Local ||
			!slices.Equal(got.Sources, []string{"Pool"}) || !slices.Equal(got.Machines, []string{"Desktop"}) ||
			!slices.Equal(got.MachineLaunchers["node"], []string{"codex"}) {
			t.Fatalf("lost identity, label, latest reading or provenance: %+v", got)
		}
		wire, err := json.Marshal(shown)
		if err != nil || strings.Contains(string(wire), key) || strings.Contains(string(wire), "hidden@example.com") ||
			strings.Contains(string(wire), "pool:") || strings.Contains(string(wire), details.Email) != (n == 1) {
			t.Fatalf("internal field in public response: %s, %v", wire, err)
		}
	}
	again := manager.mergeLocked([]usageSource{{id: "node", name: "Desktop"}}, now)
	if !reflect.DeepEqual(raw, again) || local.Windows[0].UsedPercent != 10 {
		t.Fatal("display changed the source readings")
	}
}

func TestUsageForwardedCompatibility(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	later, past := now.Add(time.Hour), now.Add(-time.Minute)
	makePair := func() (proto.UsageAccount, proto.UsageAccount) {
		local := proto.UsageAccount{Provider: "codex", Plan: "pro", Name: "Codex Pro", AccountLabel: "Local seat", Local: true,
			CodexAccountKey: "example-key", SampledAt: past, Windows: []proto.UsageWindow{uw("7d", 10080, 15, later)}}
		local.ID = usageAccountID(local)
		remote := proto.UsageAccount{Provider: local.Provider, Name: "Team seat", Sources: []string{"Pool"}, ID: "remote",
			Forwarded: &proto.ForwardedUsage{ID: proto.UsageRowID(local.ID)}, SampledAt: now, Windows: []proto.UsageWindow{uw("7d", 10080, 40, later)}}
		return local, remote
	}
	for _, tc := range []struct {
		name   string
		change func(a, b *proto.UsageAccount)
	}{
		{"old gateway without forwarded identity", func(a, b *proto.UsageAccount) { b.Forwarded = nil }},
		{"ordinary source ID and matching label", func(a, b *proto.UsageAccount) { b.Forwarded.ID = "seat"; b.Forwarded.AccountLabel = a.AccountLabel }},
		{"unkeyed older node", func(a, b *proto.UsageAccount) { a.CodexAccountKey = "" }},
		{"different provider", func(a, b *proto.UsageAccount) { b.Provider = "claude" }},
		{"different plan", func(a, b *proto.UsageAccount) { b.Plan = "team" }},
		{"different reset", func(a, b *proto.UsageAccount) { b.Windows[0].ResetsAt = &now }},
		{"unknown reset", func(a, b *proto.UsageAccount) { b.Windows[0].ResetsAt = nil }},
		{"expired", func(a, b *proto.UsageAccount) { a.Windows[0].ResetsAt = &now; b.Windows[0].ResetsAt = &now }},
		{"partial feed", func(a, b *proto.UsageAccount) { a.Windows = append(a.Windows, uw("5h", 300, 25, later)) }},
		{"protected window", func(a, b *proto.UsageAccount) { a.Windows[0].ProtectPercent = new(float64) }},
		{"model only", func(a, b *proto.UsageAccount) { a.Windows[0].Model = "small"; b.Windows[0].Model = "small" }},
		{"failed poll", func(a, b *proto.UsageAccount) { b.Problem = "unreachable" }},
		{"both stale", func(a, b *proto.UsageAccount) { a.Stale = true; b.Forwarded.StaleAt = &past }},
		{"rollout", func(a, b *proto.UsageAccount) { a.ReadingSource = proto.UsageReadingRollout }},
		{"registered file", func(a, b *proto.UsageAccount) { a.ReadingSource = proto.UsageReadingLocalFile }},
		{"balance", func(a, b *proto.UsageAccount) { a.Balance = &proto.UsageBalance{Amount: "1"} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a, b := makePair()
			tc.change(&a, &b)
			if got := DisplayUsageAccounts([]proto.UsageAccount{b, a}, now); len(got) != 2 {
				t.Fatalf("unsafe display match: %+v", got)
			}
		})
	}
	a, b := makePair()
	for _, extra := range []proto.UsageAccount{a, b} {
		extra.ID += "-2"
		if got := DisplayUsageAccounts([]proto.UsageAccount{a, b, extra}, now); len(got) != 3 {
			t.Fatalf("ambiguous display match: %+v", got)
		}
	}
	b.Forwarded.StaleAt = &past
	for _, rows := range [][]proto.UsageAccount{{a, b}, {b, a}} {
		got := DisplayUsageAccounts(rows, now)
		if len(got) != 1 || got[0].Windows[0].UsedPercent != 15 || got[0].AccountLabel != "Local seat" || got[0].Name != "Team seat" {
			t.Fatalf("stale feed replaced a fresh reading or lost the label: %+v", got)
		}
	}
}

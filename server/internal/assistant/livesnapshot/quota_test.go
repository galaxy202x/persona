package livesnapshot

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/livesnapshot/snapshottest"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

func quotaTime(t time.Time) *time.Time { return &t }

// The model allowance line (#34143): each account's windows with used percent, reset time in the user's zone and the
// time left, coarse enough that the node re-sends the section only when something meaningful changed.
func TestQuotaLine(t *testing.T) {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 17, 4, 50, 0, 0, time.UTC) // 12:50 in Shanghai
	staleAt := now.Add(-time.Hour)
	accounts := []proto.UsageAccount{
		{ID: "claude-1", Provider: "claude", Name: "Claude", SampledAt: now.Add(-5 * time.Minute), Local: true, Machines: []string{"MacBook"},
			Windows: []proto.UsageWindow{
				{Label: "5h", WindowMinutes: 300, UsedPercent: 23.4, ResetsAt: quotaTime(now.Add(110 * time.Minute))},
				{Label: "7d", WindowMinutes: 10080, UsedPercent: 7, ResetsAt: quotaTime(now.Add(158 * time.Hour))},
			}},
		{ID: "claude-1", Provider: "claude", Name: "Claude duplicate"}, // a repeated row id is listed once
		{ID: "agy-1", Provider: "antigravity", Name: "Gemini", SampledAt: now.Add(-3 * time.Hour), StaleAt: &staleAt,
			Machines: []string{"MacBook", "devbox", "third"},
			Windows: []proto.UsageWindow{
				{WindowMinutes: 10080, Model: "Gemini Models", UsedPercent: 100, ResetsAt: quotaTime(now.Add(144 * time.Hour))},
				{Label: "5h", UsedPercent: 40, ResetsAt: quotaTime(now.Add(-time.Minute))}, // already started over
			}},
		{ID: "codex-1", Provider: "codex", Name: "Codex Pro", SampledAt: now, Problem: "error", Sources: []string{"Relay"},
			Windows: []proto.UsageWindow{{Label: "5h", UsedPercent: 93.7, ResetsAt: quotaTime(now.Add(30 * time.Minute))}, {Label: "7d", UsedPercent: 55}}},
		{ID: "deepseek-1", Provider: "deepseek", Name: "DeepSeek", SampledAt: now, Balance: &proto.UsageBalance{Amount: "1.00", Currency: "CNY"}},
	}
	q := Quota(accounts, true, now, loc)
	if q == nil || len(q.Accounts) != 3 || q.More != 0 {
		t.Fatalf("accounts = %+v", q)
	}
	got := prompts.RenderSnapshot(prompts.Snapshot{Now: now.In(loc), Zone: loc.String(), Quota: q})
	line := ""
	for l := range strings.SplitSeq(got, "\n") {
		if strings.HasPrefix(l, "- Model allowances (") {
			line = l
		}
	}
	for _, want := range []string{
		"): Codex Pro[Relay] (last read failed: earlier numbers) 5h 93%, resets 12-17 13:20 (<1h left); 7d 50%",
		" | Claude[MacBook] 5h 20%, resets 12-17 14:40 (1h left); 7d 0%, resets 12-24 02:50 (7d left)",
		" | Gemini[MacBook, devbox] (stale: read 12-17 09:50) Gemini Models 7d used up, resets 12-23 12:50 (6d left)",
	} {
		if !strings.Contains(line, want) {
			t.Errorf("missing %q in\n%s", want, line)
		}
	}
	for _, unwanted := range []string{"duplicate", "DeepSeek", "third", " 40%"} {
		if strings.Contains(line, unwanted) {
			t.Errorf("%q should be left out:\n%s", unwanted, line)
		}
	}
}

// No fleet leaves the line out; a fleet with nothing reported says so instead of reading as plenty left.
func TestQuotaNoData(t *testing.T) {
	now := time.Date(2026, 12, 17, 4, 50, 0, 0, time.UTC)
	if q := Quota(nil, false, now, time.UTC); q != nil {
		t.Fatalf("no fleet: %+v", q)
	}
	without := prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC"})
	if strings.Contains(without, "Model allowances") {
		t.Fatalf("line without a fleet:\n%s", without)
	}
	got := prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC", Quota: Quota(nil, true, now, time.UTC)})
	if !strings.Contains(got, "- Model allowances (") || !strings.Contains(got, "no computer or gateway reported any") {
		t.Fatalf("no data line:\n%s", got)
	}
}

// Only a handful of accounts are named; the rest are counted.
func TestQuotaLimit(t *testing.T) {
	now := time.Date(2026, 12, 17, 4, 50, 0, 0, time.UTC)
	var accounts []proto.UsageAccount
	for i := range quotaLimit + 2 {
		accounts = append(accounts, proto.UsageAccount{ID: string(rune('a' + i)), Name: "Codex", SampledAt: now,
			Windows: []proto.UsageWindow{{Label: "5h", UsedPercent: 10}}})
	}
	q := Quota(accounts, true, now, time.UTC)
	if len(q.Accounts) != quotaLimit || q.More != 2 {
		t.Fatalf("accounts %d more %d", len(q.Accounts), q.More)
	}
	if got := prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC", Quota: q}); !strings.Contains(got, " | 2 more accounts") {
		t.Fatalf("no count of the rest:\n%s", got)
	}
}

// The coarse numbers: the line's text stays the same while use moves within a step and the reset is hours away.
func TestQuotaIsCoarse(t *testing.T) {
	for _, c := range []struct {
		in   float64
		want int
	}{{-1, 0}, {0, 0}, {9.9, 0}, {23.4, 20}, {89.9, 80}, {90, 90}, {97.6, 97}, {100, 100}, {130, 100}} {
		if got := quotaUsed(c.in); got != c.want {
			t.Errorf("quotaUsed(%v) = %d, want %d", c.in, got, c.want)
		}
	}
	now := time.Date(2026, 12, 17, 4, 50, 0, 0, time.UTC)
	render := func(used float64, at time.Time) string {
		a := []proto.UsageAccount{{ID: "x", Name: "Claude", SampledAt: at, Windows: []proto.UsageWindow{
			{Label: "7d", UsedPercent: used, ResetsAt: quotaTime(now.Add(100 * time.Hour))}}}}
		return prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC", Quota: Quota(a, true, at, time.UTC)})
	}
	if a, b := render(31, now), render(38, now.Add(10*time.Minute)); a != b {
		t.Fatalf("line changed within a step:\n%s\n%s", a, b)
	}
	if a, b := render(31, now), render(41, now); a == b {
		t.Fatal("line did not change across a step")
	}
}

// One Antigravity allowance read on a computer and by an external source is one row, as in the usage panel (#44062):
// the row it no longer takes names another account, and the accounts passed in, which scheduling reads too, stay as
// they were.
func TestQuotaFoldsAntigravityReadings(t *testing.T) {
	now := time.Date(2026, 12, 17, 4, 50, 0, 0, time.UTC)
	build := func() []proto.UsageAccount {
		accounts := snapshottest.AntigravityUsage(now, now.Add(100*time.Hour))
		for i := range quotaLimit - 1 {
			accounts = append(accounts, proto.UsageAccount{ID: string(rune('a' + i)), Provider: "codex", Name: "Codex " + string(rune('A'+i)),
				SampledAt: now, Windows: []proto.UsageWindow{{Label: "5h", WindowMinutes: 300, UsedPercent: 10}}})
		}
		return accounts
	}
	accounts := build()
	q := Quota(accounts, true, now, time.UTC)
	if len(q.Accounts) != quotaLimit || q.More != 0 {
		t.Fatalf("%d accounts and %d more, want all %d accounts named: %+v", len(q.Accounts), q.More, quotaLimit, q.Accounts)
	}
	var folded []prompts.SnapshotQuotaAccount
	for _, a := range q.Accounts {
		if strings.HasPrefix(a.Name, "Antigravity") {
			folded = append(folded, a)
		}
	}
	if len(folded) != 1 || !slices.Equal(folded[0].Where, []string{"devbox", "External"}) ||
		len(folded[0].Windows) != 1 || folded[0].Windows[0].Used != 40 {
		t.Fatalf("want one Antigravity row with both places and the newer reading: %+v", folded)
	}
	if !reflect.DeepEqual(accounts, build()) {
		t.Fatalf("the accounts passed in were changed: %+v", accounts)
	}
}

// A window only one of the sources reports keeps its place when the shared one is folded.
func TestQuotaKeepsWindowsOfOneSource(t *testing.T) {
	now := time.Date(2026, 12, 17, 4, 50, 0, 0, time.UTC)
	accounts := snapshottest.AntigravityUsage(now, now.Add(100*time.Hour))
	accounts[0].Windows = append(accounts[0].Windows, proto.UsageWindow{Label: "7d", WindowMinutes: 10080,
		Model: "Claude and GPT models", UsedPercent: 70, ResetsAt: quotaTime(now.Add(50 * time.Hour))})
	got := map[string][]int{}
	for _, a := range Quota(accounts, true, now, time.UTC).Accounts {
		for _, w := range a.Windows {
			got[a.Name+"|"+w.Model] = append(got[a.Name+"|"+w.Model], w.Used)
		}
	}
	if want := map[string][]int{"Antigravity · Gemini|": {40}, "Antigravity|Claude and GPT models": {70}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("windows = %v, want %v", got, want)
	}
}

// quotaOrder is the accounts' names in the order the line has them, "+n" standing for the rest it only counts.
func quotaOrder(accounts []proto.UsageAccount, now time.Time) []string {
	q := Quota(accounts, true, now, time.UTC)
	var names []string
	for _, a := range q.Accounts {
		names = append(names, a.Name)
	}
	if q.More > 0 {
		names = append(names, "+"+strconv.Itoa(q.More))
	}
	return names
}

// The six places go to the fullest accounts with current numbers, whoever reports them. The panel lists an extension's
// rows, and so a folded Antigravity row, after all others: here they take the place their use gives them.
func TestQuotaNamesTheFullestFirst(t *testing.T) {
	now := time.Date(2026, 12, 17, 4, 50, 0, 0, time.UTC)
	later, over := now.Add(100*time.Hour), now.Add(-time.Minute)
	account := func(name string, used float64) proto.UsageAccount {
		return proto.UsageAccount{ID: name, Provider: "codex", Name: name, SampledAt: now,
			Windows: []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: used, ResetsAt: &later}}}
	}
	extension := account("Extension", 95)
	extension.Pass = true
	stale := account("Stale", 100)
	stale.Stale = true
	expired := account("Expired", 99)
	expired.StaleAt = &over
	restarted := account("Restarted", 5)
	restarted.Windows = append(restarted.Windows, proto.UsageWindow{Label: "5h", WindowMinutes: 300, UsedPercent: 100, ResetsAt: &over})
	seats := []proto.UsageAccount{account("A", 80), account("B", 70), account("C", 60), account("D", 50), account("E", 20), account("F", 10)}
	agy := snapshottest.AntigravityUsage(now, later) // one row at 40% once folded

	for _, c := range []struct {
		name     string
		accounts []proto.UsageAccount
		want     []string
	}{
		{"extension row", slices.Concat(seats, []proto.UsageAccount{extension}), []string{"Extension", "A", "B", "C", "D", "E", "+1"}},
		{"folded row", slices.Concat(seats, agy), []string{"A", "B", "C", "D", "Antigravity · Gemini", "E", "+1"}},
		{"stale rows", slices.Concat([]proto.UsageAccount{stale, expired}, seats), []string{"A", "B", "C", "D", "E", "F", "+2"}},
		{"stale rows with room", slices.Concat([]proto.UsageAccount{stale, expired}, seats[:2]), []string{"A", "B", "Stale", "Expired"}},
		{"window started over", slices.Concat([]proto.UsageAccount{restarted}, seats), []string{"A", "B", "C", "D", "E", "F", "+1"}},
	} {
		if got := quotaOrder(c.accounts, now); !slices.Equal(got, c.want) {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// Use moving within a step leaves the line as it was, order included, although the accounts then arrive in another
// order: they come sorted by exact use, and folding sorts them again.
func TestQuotaOrderIsCoarse(t *testing.T) {
	now := time.Date(2026, 12, 17, 4, 50, 0, 0, time.UTC)
	later := now.Add(100 * time.Hour)
	render := func(a, b float64) string {
		accounts := snapshottest.AntigravityUsage(now, later)
		for i, used := range []float64{a, b, 80, 70, 60, 50} {
			name := string(rune('A' + i))
			accounts = append(accounts, proto.UsageAccount{ID: name, Provider: "codex", Name: "Codex " + name, SampledAt: now,
				Windows: []proto.UsageWindow{{Label: "7d", WindowMinutes: 10080, UsedPercent: used, ResetsAt: &later}}})
		}
		return prompts.RenderSnapshot(prompts.Snapshot{Now: now, Zone: "UTC", Quota: Quota(accounts, true, now, time.UTC)})
	}
	if before, after := render(38, 31), render(31, 38); before != after {
		t.Fatalf("the line changed within a step:\n%s\n%s", before, after)
	}
	if before, after := render(38, 31), render(38, 41); before == after {
		t.Fatal("the line did not change across a step")
	}
}

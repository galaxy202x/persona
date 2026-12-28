package subscriptions_test

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/subscriptions"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func thousandths(t *testing.T, s string) int64 {
	t.Helper()
	neg := strings.HasPrefix(s, "-")
	s = strings.TrimPrefix(s, "-")
	whole, frac, _ := strings.Cut(s, ".")
	if whole == "" {
		t.Fatalf("bad amount %q", s)
	}
	for _, r := range whole + frac {
		if r < '0' || r > '9' {
			t.Fatalf("bad amount %q", s)
		}
	}
	if len(frac) > 3 {
		t.Fatalf("amount %q has more than three decimals", s)
	}
	digits := whole + frac + strings.Repeat("0", 3-len(frac))
	n, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		t.Fatalf("amount %q: %v", s, err)
	}
	if neg {
		n = -n
	}
	return n
}

func sumField(t *testing.T, months []subscriptions.Projection, total subscriptions.Projection) {
	t.Helper()
	fields := []struct {
		name string
		got  func(subscriptions.Projection) string
	}{
		{"active", func(p subscriptions.Projection) string { return p.Active }},
		{"trial", func(p subscriptions.Projection) string { return p.Trial }},
		{"pending", func(p subscriptions.Projection) string { return p.Pending }},
		{"all", func(p subscriptions.Projection) string { return p.All }},
		{"avoided_active", func(p subscriptions.Projection) string { return p.AvoidedActive }},
		{"avoided_conditional", func(p subscriptions.Projection) string { return p.AvoidedConditional }},
		{"remaining", func(p subscriptions.Projection) string { return p.Remaining }},
	}
	for _, f := range fields {
		var sum int64
		for _, m := range months {
			sum += thousandths(t, f.got(m))
		}
		if want := thousandths(t, f.got(total)); sum != want {
			t.Fatalf("%s: months sum %d != total %d", f.name, sum, want)
		}
	}
	var renewals int
	for _, m := range months {
		renewals += m.Renewals
	}
	if renewals != total.Renewals {
		t.Fatalf("renewals: months %d != total %d", renewals, total.Renewals)
	}
}

func TestSubscriptionPlanModel(t *testing.T) {
	coverage := map[string]int{}
	states := []string{"使用中", "试用", "待取消", "已取消"}
	cycles := []string{"月付", "年付"}
	day := func(offset int) string { return today.AddDate(0, 0, offset).Format(time.DateOnly) }
	firstMonth := time.Date(today.Year(), today.Month(), 1, 0, 0, 0, 0, time.UTC)
	for seed := uint64(0); seed < 12; seed++ {
		rng := rand.New(rand.NewPCG(8081, seed+1))
		for iter := 0; iter < 8; iter++ {
			b := newBills(t, false)
			// Allow an unsupported billing cycle to reach the planner.
			for _, typ := range b.space.Types {
				if typ.Key != "sub" {
					continue
				}
				nt := *typ
				nt.Props = slices.Clone(typ.Props)
				for i := range nt.Props {
					if nt.Props[i].Key == "cycle" && !slices.Contains(nt.Props[i].Options, "周付") {
						nt.Props[i].Options = append(slices.Clone(nt.Props[i].Options), "周付")
					}
				}
				if err := b.space.PutType(nt, today); err != nil {
					t.Fatal(err)
				}
			}
			n := 4 + rng.IntN(5)
			var subIDs []string
			var renewDates []string
			var omittedIDs []string
			for i := 0; i < n; i++ {
				status := states[rng.IntN(len(states))]
				if i < 4 {
					status = states[(i+int(seed))%4]
				}
				values := map[string]any{}
				switch rng.IntN(7) {
				case 0:
					// Missing renewal date.
				case 1:
					values["renew"] = day(-1 - rng.IntN(30))
				default:
					values["renew"] = day(rng.IntN(200))
				}
				switch rng.IntN(8) {
				case 0:
					values["cycle"] = "周付"
				default:
					values["cycle"] = cycles[rng.IntN(len(cycles))]
				}
				switch rng.IntN(8) {
				case 0:
					// Missing price.
				case 1:
					values["price"] = -1
				case 2:
					values["price"] = 1.0001
				case 3:
					values["price"] = 0
				case 4:
					values["price"] = 999999999.999
				default:
					values["price"] = float64(rng.IntN(50000)) / 100
				}
				id := b.add(t, "sub", fmt.Sprintf("Sub %d", i), status, values)
				subIDs = append(subIDs, id)
				renew, _ := values["renew"].(string)
				renewDates = append(renewDates, renew)
				if values["renew"] == nil || (values["cycle"] != "月付" && values["cycle"] != "年付") ||
					values["price"] == nil || status == "已取消" {
					omittedIDs = append(omittedIDs, id)
				}
			}
			// Payments covering every review branch.
			paymentCount := rng.IntN(8)
			for i := 0; i < paymentCount; i++ {
				values := map[string]any{}
				subIndex := rng.IntN(len(subIDs))
				sub := subIDs[subIndex]
				switch rng.IntN(6) {
				case 0:
					// Missing subscription link.
				case 1:
					values["sub"] = sub
				default:
					values["sub"] = sub
				}
				switch rng.IntN(8) {
				case 0:
					// Missing date.
				case 1:
					values["date"] = day(1 + rng.IntN(30))
				default:
					values["date"] = day(-rng.IntN(180))
				}
				if rng.IntN(4) == 0 && renewDates[subIndex] != "" {
					values["date"] = renewDates[subIndex]
				}
				switch rng.IntN(7) {
				case 0:
					// Missing amount.
				case 1:
					values["amount"] = 1.0001
				case 2:
					values["amount"] = -float64(1+rng.IntN(50)) / 10
				case 3:
					values["amount"] = 0
				default:
					values["amount"] = float64(rng.IntN(10000)) / 100
				}
				title := fmt.Sprintf("Pay %d", i)
				b.add(t, "payment", title, "", values)
				// Occasionally create an exact duplicate payment row.
				if rng.IntN(5) == 0 {
					b.add(t, "payment", title+" copy", "", values)
				}
			}
			months := 1 + rng.IntN(12)
			historyMonths := 1 + rng.IntN(6)
			opts := subscriptions.Options{Months: months, HistoryMonths: historyMonths}
			report := b.plan(t, opts)
			if report.From != day(0) || report.Through != firstMonth.AddDate(0, months, -1).Format(time.DateOnly) {
				t.Fatalf("seed %d iter %d window %s..%s", seed, iter, report.From, report.Through)
			}
			if report.Complete != (report.Omitted == 0) || report.History.Complete != (report.History.Omitted == 0) ||
				len(report.Review) != report.Omitted+report.History.Omitted {
				t.Fatalf("seed %d iter %d completeness %+v history %+v review %d", seed, iter, report, report.History, len(report.Review))
			}
			if report.History.From != firstMonth.AddDate(0, 1-historyMonths, 0).Format(time.DateOnly) ||
				report.History.Through != report.From || len(report.History.Months) != historyMonths {
				t.Fatalf("seed %d iter %d history window %+v", seed, iter, report.History)
			}
			for _, issue := range report.Review {
				coverage["reason_"+issue.Reason]++
			}
			// Independently project each subscription's renewal dates and buckets.
			monthly := make([]map[string]int64, months)
			for i := range monthly {
				monthly[i] = map[string]int64{}
			}
			totalBucket := map[string]int64{}
			totalRenewals := 0
			for _, sub := range report.Subscriptions {
				anchor, err := time.Parse(time.DateOnly, sub.Next)
				if err != nil || sub.Interval != 1 && sub.Interval != 12 {
					t.Fatalf("seed %d iter %d sub %+v", seed, iter, sub)
				}
				price := thousandths(t, sub.Price)
				start := 12*(anchor.Year()-firstMonth.Year()) + int(anchor.Month()-firstMonth.Month())
				var expected []string
				for i := start; i < months; i += sub.Interval {
					first := firstMonth.AddDate(0, i, 0)
					lastDay := first.AddDate(0, 1, -1).Day()
					d := first.AddDate(0, 0, min(anchor.Day(), lastDay)-1)
					expected = append(expected, d.Format(time.DateOnly))
				}
				if !slices.Equal(sub.Dates, expected) {
					t.Fatalf("seed %d iter %d dates %v want %v", seed, iter, sub.Dates, expected)
				}
				if want := sub.Price; thousandths(t, sub.Cost) != price*int64(len(sub.Dates)) {
					t.Fatalf("seed %d iter %d cost %s price %s dates %d", seed, iter, sub.Cost, want, len(sub.Dates))
				}
				if sub.Excluded {
					t.Fatalf("seed %d iter %d excluded without request", seed, iter)
				}
				stateKey := map[subscriptions.State]string{
					subscriptions.Active: "active", subscriptions.Trial: "trial", subscriptions.Pending: "pending",
				}[sub.State]
				for _, date := range sub.Dates {
					dt, _ := time.Parse(time.DateOnly, date)
					index := 12*(dt.Year()-firstMonth.Year()) + int(dt.Month()-firstMonth.Month())
					if index < 0 || index >= months {
						t.Fatalf("seed %d iter %d date out of window %s", seed, iter, date)
					}
					monthly[index][stateKey] += price
					monthly[index]["all"] += price
					monthly[index]["remaining"] += price
					totalBucket[stateKey] += price
					totalBucket["all"] += price
					totalBucket["remaining"] += price
					totalRenewals++
				}
				switch sub.State {
				case subscriptions.Active:
					coverage["active"]++
				case subscriptions.Trial:
					coverage["trial"]++
				case subscriptions.Pending:
					coverage["pending"]++
				}
				if sub.Interval == 1 {
					coverage["monthly"]++
				} else {
					coverage["yearly"]++
				}
			}
			for i, m := range report.Months {
				for _, key := range []string{"active", "trial", "pending", "all", "remaining"} {
					var got string
					switch key {
					case "active":
						got = m.Active
					case "trial":
						got = m.Trial
					case "pending":
						got = m.Pending
					case "all":
						got = m.All
					case "remaining":
						got = m.Remaining
					}
					if thousandths(t, got) != monthly[i][key] {
						t.Fatalf("seed %d iter %d month %d %s: got %s want %d", seed, iter, i, key, got, monthly[i][key])
					}
				}
				if m.AvoidedActive != "0" || m.AvoidedConditional != "0" {
					t.Fatalf("seed %d iter %d avoided without exclusions %+v", seed, iter, m)
				}
			}
			if report.Total.Renewals != totalRenewals {
				t.Fatalf("seed %d iter %d renewals %d want %d", seed, iter, report.Total.Renewals, totalRenewals)
			}
			for _, key := range []string{"active", "trial", "pending", "all", "remaining"} {
				var got string
				switch key {
				case "active":
					got = report.Total.Active
				case "trial":
					got = report.Total.Trial
				case "pending":
					got = report.Total.Pending
				case "all":
					got = report.Total.All
				case "remaining":
					got = report.Total.Remaining
				}
				if thousandths(t, got) != totalBucket[key] {
					t.Fatalf("seed %d iter %d total %s: got %s want %d", seed, iter, key, got, totalBucket[key])
				}
			}
			sumField(t, report.Months, report.Total)
			// History monthly sums equal its total, and duplicate flags match grouping.
			var histRecords int
			var charged, refunded, net int64
			for _, m := range report.History.Months {
				histRecords += m.Records
				charged += thousandths(t, m.Charged)
				refunded += thousandths(t, m.Refunded)
				net += thousandths(t, m.Net)
			}
			if histRecords != report.History.Total.Records || charged != thousandths(t, report.History.Total.Charged) ||
				refunded != thousandths(t, report.History.Total.Refunded) || net != thousandths(t, report.History.Total.Net) ||
				histRecords != len(report.Payments) {
				t.Fatalf("seed %d iter %d history totals %+v payments %d", seed, iter, report.History, len(report.Payments))
			}
			type key struct{ sub, date, amount string }
			groups := map[key][]int{}
			for i, p := range report.Payments {
				groups[key{p.SubscriptionID, p.Date, p.Amount}] = append(groups[key{p.SubscriptionID, p.Date, p.Amount}], i)
				if thousandths(t, p.Amount) < 0 {
					coverage["refund"]++
				}
			}
			suspectGroups, suspectRecords := 0, 0
			for _, idxs := range groups {
				if len(idxs) > 1 {
					suspectGroups++
					suspectRecords += len(idxs)
					coverage["duplicate_groups"]++
				}
				for _, i := range idxs {
					if report.Payments[i].PossibleDuplicate != (len(idxs) > 1) {
						t.Fatalf("seed %d iter %d duplicate flag %+v group %d", seed, iter, report.Payments[i], len(idxs))
					}
				}
			}
			if suspectGroups != report.History.SuspectGroups || suspectRecords != report.History.SuspectRecords {
				t.Fatalf("seed %d iter %d duplicates got %d/%d want %d/%d", seed, iter,
					report.History.SuspectGroups, report.History.SuspectRecords, suspectGroups, suspectRecords)
			}
			// Excluding a subset of valid subscriptions only moves amounts into avoided fields.
			var valid []string
			for _, sub := range report.Subscriptions {
				valid = append(valid, sub.ID)
			}
			if len(valid) > 0 {
				exclude := []string{valid[rng.IntN(len(valid))]}
				if len(valid) > 2 && rng.IntN(2) == 0 {
					exclude = append(exclude, valid[rng.IntN(len(valid))])
					if exclude[0] == exclude[1] {
						exclude = exclude[:1]
					}
				}
				exOpts := subscriptions.Options{Months: months, HistoryMonths: historyMonths, Exclude: exclude}
				excluded := b.plan(t, exOpts)
				excludedSet := map[string]bool{}
				for _, id := range exclude {
					excludedSet[id] = true
				}
				var expectedAvoided int64
				for _, sub := range excluded.Subscriptions {
					if sub.Excluded != excludedSet[sub.ID] {
						t.Fatalf("seed %d iter %d excluded flag %+v", seed, iter, sub)
					}
					if sub.Excluded {
						expectedAvoided += thousandths(t, sub.Cost)
					}
				}
				avoided := thousandths(t, excluded.Total.AvoidedActive) + thousandths(t, excluded.Total.AvoidedConditional)
				if avoided != expectedAvoided {
					t.Fatalf("seed %d iter %d avoided %d want %d", seed, iter, avoided, expectedAvoided)
				}
				all := thousandths(t, excluded.Total.All)
				remaining := thousandths(t, excluded.Total.Remaining)
				avoidedActive := thousandths(t, excluded.Total.AvoidedActive)
				avoidedCond := thousandths(t, excluded.Total.AvoidedConditional)
				if remaining != all-avoidedActive-avoidedCond {
					t.Fatalf("seed %d iter %d remaining %d != all %d - avoided %d/%d", seed, iter, remaining, all, avoidedActive, avoidedCond)
				}
				coverage["excluded_runs"]++
			}
			// Excluding an omitted or canceled subscription is refused.
			if len(omittedIDs) > 0 {
				bad := subscriptions.Options{Months: months, HistoryMonths: historyMonths, Exclude: []string{omittedIDs[0]}}
				if _, err := subscriptions.Plan(b.space, today, bad); !errors.Is(err, subscriptions.ErrExclusions) {
					t.Fatalf("seed %d iter %d accepted omitted exclusion: %v", seed, iter, err)
				}
				coverage["exclusion_refused"]++
			}
			// Calendar rows agree with the subscriptions' own dates for a month in the window.
			calOpts := subscriptions.Options{Months: months, HistoryMonths: historyMonths}
			calReport := b.plan(t, calOpts)
			monthIndex := rng.IntN(months)
			month := firstMonth.AddDate(0, monthIndex, 0).Format("2006-01")
			rows, err := calReport.Calendar(month)
			if err != nil {
				t.Fatal(seed, iter, err)
			}
			var expectedRows []subscriptions.Renewal
			for _, sub := range calReport.Subscriptions {
				for _, d := range sub.Dates {
					if strings.HasPrefix(d, month) {
						expectedRows = append(expectedRows, subscriptions.Renewal{ID: sub.ID, Title: sub.Title, State: sub.State, Date: d, Price: sub.Price, Excluded: sub.Excluded})
						break
					}
				}
			}
			slices.SortFunc(expectedRows, func(a, b subscriptions.Renewal) int {
				if a.Date != b.Date {
					return strings.Compare(a.Date, b.Date)
				}
				return strings.Compare(a.ID, b.ID)
			})
			if !slices.Equal(rows, expectedRows) {
				t.Fatalf("seed %d iter %d calendar %s: got %+v want %+v", seed, iter, month, rows, expectedRows)
			}
			coverage["calendar_rows"] += len(rows)
			if _, err := calReport.Calendar(firstMonth.AddDate(0, -1, 0).Format("2006-01")); !errors.Is(err, subscriptions.ErrOptions) {
				t.Fatalf("seed %d iter %d accepted month before window", seed, iter)
			}
			coverage["boards"]++
		}
		coverage["seeds"]++
	}
	// unknown_status: a custom stage name is allowed by the schema check and reported.
	b := newBills(t, false)
	var subType kernel.Type
	for _, typ := range b.space.Types {
		if typ.Key == "sub" {
			subType = *typ
		}
	}
	subType.Flow = append([]kernel.Stage{{Name: "暂停", Phase: kernel.Todo}}, subType.Flow...)
	if err := b.space.PutType(subType, today); err != nil {
		t.Fatal(err)
	}
	b.add(t, "sub", "Paused", "暂停", map[string]any{"price": 5, "cycle": "月付", "renew": day(10)})
	paused, err := subscriptions.Plan(b.space, today, subscriptions.Options{Months: 2})
	if err != nil || len(paused.Review) != 1 || paused.Review[0].Reason != "unknown_status" {
		t.Fatalf("unknown status: %+v %v", paused, err)
	}
	coverage["reason_unknown_status"]++
	required := []string{
		"active", "trial", "pending", "monthly", "yearly", "excluded_runs", "exclusion_refused",
		"duplicate_groups", "refund", "calendar_rows", "reason_unknown_status",
		"reason_charge_on_renewal_date", "reason_missing_payment_date", "reason_future_payment",
		"reason_missing_subscription", "reason_invalid_amount", "reason_missing_renewal",
		"reason_past_renewal", "reason_unsupported_cycle", "reason_invalid_price",
	}
	for _, key := range required {
		if coverage[key] == 0 {
			t.Fatalf("vacuous coverage %q: %v", key, coverage)
		}
	}
	if coverage["seeds"] != 12 {
		t.Fatalf("seeds: %v", coverage)
	}
	t.Logf("coverage %v", coverage)
}

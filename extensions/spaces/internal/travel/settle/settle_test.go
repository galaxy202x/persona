package settle

import (
	"errors"
	"fmt"
	"math/rand/v2"
	"reflect"
	"slices"
	"strings"
	"testing"
)

func party() Group { return Group{Names: []string{"A", "B", "C"}, Places: 2} }

func TestDecimalLimitsAndRosterNames(t *testing.T) {
	for _, tc := range []struct {
		s         string
		places    int
		amount    int64
		canonical string
	}{
		{"0010.5", 2, 1050, "10.50"}, {"0", 3, 0, "0.000"}, {"-0.01", 2, -1, "-0.01"},
		{"-1", 0, -1, "-1"}, {"333.00", 0, 333, "333"}, {"9999999999.99", 2, maxCharge, "9999999999.99"},
	} {
		g := party()
		g.Places = tc.places
		got, err := g.Price(tc.s)
		if err != nil || got != tc.amount || g.Format(got) != tc.canonical {
			t.Fatal(tc, got, err)
		}
	}
	for _, s := range []string{"-", ".50", "0.001", "+5", "5.", "-1.00.0", "NaN", "1,000", "2e4", " 1", "10000000000.00", strings.Repeat("9", 42)} {
		if _, err := party().Price(s); !errors.Is(err, ErrPrice) {
			t.Fatal("accepted", s)
		}
	}
	for _, names := range [][]string{nil, {"x"}, {"x", "X"}, {"x", " x"}, {"ok", "a\u202eb"}, {"x", "x\n."}, {"a", ""}, {strings.Repeat("x", 25), "b"}} {
		if (Group{Names: names}).Valid() {
			t.Fatal(names)
		}
	}
}

func TestAllocationAndRefundExamples(t *testing.T) {
	g := party()
	for _, tc := range []struct {
		rule  Rule
		parts []int64
	}{
		{Rule{Method: Equal, Payer: 1}, []int64{334, 333, 333}},
		{Rule{Method: Equal, Payer: 1, Shares: []Share{{Member: 3}, {Member: 2}}}, []int64{0, 500, 500}},
		{Rule{Method: Weighted, Payer: 2, Shares: []Share{{Member: 3, Weight: 3}, {Member: 2, Weight: 1}}}, []int64{0, 250, 750}},
		{Rule{Method: Fixed, Payer: 3, Shares: []Share{{Member: 1, Amount: "8.05"}, {Member: 2, Amount: "1.95"}}}, []int64{805, 195, 0}},
	} {
		expense, err := g.Split("10", tc.rule)
		if err != nil || !slices.Equal(expense.Parts, tc.parts) {
			t.Fatal(tc, expense, err)
		}
		refund, err := g.Split("-10", tc.rule)
		if err != nil {
			t.Fatal(err)
		}
		for i, n := range tc.parts {
			if refund.Parts[i] != -n {
				t.Fatal(refund)
			}
		}
		cleared, err := g.Balances([]Charge{expense, refund}, nil)
		if err != nil || cleared.Outstanding != "0.00" || len(cleared.Suggestions) != 0 {
			t.Fatal(cleared, err)
		}
	}
}

func TestInvalidShareCombinationsFailClosed(t *testing.T) {
	invalid := []Rule{
		{}, {Method: Equal, Payer: 4}, {Method: Method("other"), Payer: 1},
		{Method: Weighted, Payer: 1}, {Method: Fixed, Payer: 1},
		{Method: Equal, Payer: 1, Shares: []Share{{Member: 2}, {Member: 2}}},
		{Method: Equal, Payer: 1, Shares: []Share{{Member: 1, Weight: 1}}},
		{Method: Weighted, Payer: 1, Shares: []Share{{Member: 1, Weight: -1}}},
		{Method: Weighted, Payer: 1, Shares: []Share{{Member: 1, Weight: MaxWeight + 1}}},
		{Method: Weighted, Payer: 1, Shares: []Share{{Member: 2, Weight: 1, Amount: "1"}}},
		{Method: Fixed, Payer: 1, Shares: []Share{{Member: 0, Amount: "10"}}},
		{Method: Fixed, Payer: 1, Shares: []Share{{Member: 2, Amount: "-10"}}},
		{Method: Fixed, Payer: 1, Shares: []Share{{Member: 2, Amount: "9.99"}}},
	}
	for _, r := range invalid {
		if _, err := party().Split("10", r); !errors.Is(err, ErrSplit) {
			t.Fatal(r, err)
		}
	}
	for _, c := range []Charge{{Price: 2, Payer: 1, Parts: []int64{1, 0, 0}}, {Price: 1, Payer: 2, Parts: []int64{-1, 1, 1}}, {Price: 2, Payer: 1, Parts: []int64{2}}} {
		if _, err := party().Balances([]Charge{c}, nil); !errors.Is(err, ErrSplit) {
			t.Fatal(c, err)
		}
	}
}

func TestPaymentLimitsPartialAndVoidHistory(t *testing.T) {
	g := party()
	charge, _ := g.Split("30", Rule{Method: Equal, Payer: 1})
	expenses := []Charge{charge}
	for _, p := range []Payment{
		{From: 1, To: 2, Amount: "1"}, {From: 2, To: 3, Amount: "1"}, {From: 2, To: 2, Amount: "1"},
		{From: 0, To: 1, Amount: "1"}, {From: 2, To: 1, Amount: "10.01"}, {From: 2, To: 1, Amount: "-1"},
		{From: 2, To: 1, Amount: "0"}, {From: 2, To: 1, Amount: "1", Voided: true},
	} {
		if _, err := g.Record(expenses, nil, p); !errors.Is(err, ErrPayment) {
			t.Fatal(p, err)
		}
	}
	history, err := g.Record(expenses, nil, Payment{From: 2, To: 1, Amount: "4.2"})
	if err != nil || history[0].Amount != "4.20" {
		t.Fatal(history, err)
	}
	a, err := g.Balances(expenses, history)
	if err != nil || a.Outstanding != "15.80" || a.Balances[0].Net != "15.80" || a.Balances[1].Net != "-5.80" {
		t.Fatal(a, err)
	}
	corrected, err := Void(history, 1)
	if err != nil || history[0].Voided || !corrected[0].Voided {
		t.Fatal(history, corrected, err)
	}
	if _, err := Void(corrected, 1); !errors.Is(err, ErrPayment) {
		t.Fatal(err)
	}
	if _, err := Void(corrected, 0); !errors.Is(err, ErrPayment) {
		t.Fatal(err)
	}
	full := slices.Repeat(corrected, MaxPayments)
	if _, err := g.Record(expenses, full, history[0]); !errors.Is(err, ErrLimit) {
		t.Fatal(err)
	}
	canceled, err := g.Balances(nil, history)
	if err != nil || len(canceled.Suggestions) != 1 || canceled.Suggestions[0] != (Payment{From: 1, To: 2, Amount: "4.20"}) {
		t.Fatal(canceled, err)
	}
}

// Compare shares to their exact rational quotas without using the
// allocation algorithm. Independently apply every suggested transfer to
// signed positions, then verify that the ledger has actually settled.
func TestSplitAndSettlementProperties(t *testing.T) {
	coverage := map[string]int{}
	for seed := uint64(0); seed < 12; seed++ {
		random := rand.New(rand.NewPCG(42547, 2026+seed))
		for trial := range 40 {
			g := Group{Places: trial % 4}
			for i := range 2 + random.IntN(MaxMembers-1) {
				g.Names = append(g.Names, fmt.Sprintf("Traveler %d", i+1))
			}
			balances := make([]int64, len(g.Names))
			var charges []Charge
			for step := range 1 + random.IntN(24) {
				price := random.Int64N(maxCharge + 1)
				if step == 0 {
					price = int64(trial % 11)
				}
				if random.IntN(2) == 0 {
					price = -price
				}
				if price < 0 {
					coverage["refund"]++
				}
				if price == 0 {
					coverage["free"]++
				}
				rule := Rule{Payer: 1 + random.IntN(len(g.Names)), Method: Weighted}
				var weight int64
				for i := range g.Names {
					n := 1 + random.IntN(MaxWeight)
					if step == 0 {
						n = 1
						coverage["tie"]++
					}
					weight += int64(n)
					rule.Shares = append(rule.Shares, Share{Member: i + 1, Weight: n})
				}
				c, err := g.Split(g.Format(price), rule)
				if err != nil || c.Price != price {
					t.Fatal(trial, c, err)
				}
				var sum int64
				balances[rule.Payer-1] += price
				for i, part := range c.Parts {
					sum += part
					errorUnits := part*weight - price*int64(rule.Shares[i].Weight)
					if errorUnits <= -weight || errorUnits >= weight || part < min(0, price) || part > max(0, price) {
						t.Fatal(trial, price, c, rule)
					}
					balances[i] -= part
				}
				if sum != price {
					t.Fatal(trial, price, sum)
				}
				random.Shuffle(len(rule.Shares), func(i, j int) { rule.Shares[i], rule.Shares[j] = rule.Shares[j], rule.Shares[i] })
				other, err := g.Split(g.Format(price), rule)
				if err != nil || !reflect.DeepEqual(other, c) {
					t.Fatal("permutation changed rounding", trial, err)
				}
				charges = append(charges, c)
			}
			result, err := g.Balances(charges, nil)
			if err != nil || len(result.Suggestions) >= len(balances) {
				t.Fatal(trial, result, err)
			}
			if len(result.Suggestions) >= 6 {
				coverage["many"]++
			}
			for i, n := range balances {
				if result.Balances[i].Net != g.Format(n) {
					t.Fatal(trial, n, result.Balances[i])
				}
			}
			var history []Payment
			for _, p := range result.Suggestions {
				n, err := minor(p.Amount, g.Places, maxTransfer)
				if err != nil || n <= 0 || balances[p.From-1] > -n || balances[p.To-1] < n {
					t.Fatal(trial, p, err)
				}
				balances[p.From-1] += n
				balances[p.To-1] -= n
				history, err = g.Record(charges, history, p)
				if err != nil {
					t.Fatal(trial, err)
				}
			}
			for _, n := range balances {
				if n != 0 {
					t.Fatal(trial, n)
				}
			}
			settled, err := g.Balances(charges, history)
			if err != nil || settled.Outstanding != g.Format(0) || len(settled.Suggestions) != 0 {
				t.Fatal(trial, settled, err)
			}
			coverage["trial"]++
		}
	}
	for _, key := range []string{"trial", "refund", "free", "tie", "many"} {
		if coverage[key] == 0 {
			t.Fatalf("missing generated case %q: %v", key, coverage)
		}
	}
	if coverage["trial"] != 480 {
		t.Fatalf("trials: %v", coverage)
	}
	t.Logf("coverage %v", coverage)
}

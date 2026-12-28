package pluginkit

import (
	"math/rand"
	"reflect"
	"testing"
)

const quotaPropertySeeds = 16

// TestDedupeWindowsSeededProperties compares Dedupe against an independent
// reference implementation over seeded window lists and asserts the visible
// invariants plus coverage of every score/duplicate branch (anti-vacuity).
func TestDedupeWindowsSeededProperties(t *testing.T) {
	labels := []string{"daily", "weekly", "monthly", "team", "", "a", "b"}

	var cases, duplicateGroups, replacements, exhaustedOnly, dropped int

	for seed := 0; seed < quotaPropertySeeds; seed++ {
		rng := rand.New(rand.NewSource(int64(seed + 3)))
		n := 1 + rng.Intn(14)
		ws := make([]Window, n)
		for i := range ws {
			w := Window{Label: labels[rng.Intn(len(labels))]}
			switch rng.Intn(4) {
			case 0:
				// score 0, no markers
			case 1:
				w.Exhausted = true // score 0 but kept
			case 2:
				w.Limit = f64ptr(rng.Float64() * 100) // score 1
			default:
				w.UsedRatio = f64ptr(rng.Float64()) // score 2
				if rng.Intn(2) == 0 {
					w.Limit = f64ptr(rng.Float64() * 100) // score 3
				}
			}
			ws[i] = w
		}

		got := Dedupe(ws)
		want := quotaDedupeReference(ws)

		cases++
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("seed=%d Dedupe mismatch:\ngot  %+v\nwant %+v", seed, got, want)
		}

		// Independent invariants on the returned slice.
		seen := map[string]bool{}
		for _, w := range got {
			if seen[w.Label] {
				t.Fatalf("seed=%d duplicate output label %q", seed, w.Label)
			}
			seen[w.Label] = true
			if quotaScore(w) == 0 && !w.Exhausted {
				t.Fatalf("seed=%d output window %+v carries no information", seed, w)
			}
		}

		// Coverage counters over the input/reference behavior.
		labelCount := map[string]int{}
		for _, w := range ws {
			labelCount[w.Label]++
		}
		for _, c := range labelCount {
			if c > 1 {
				duplicateGroups++
			}
		}
		for i := 1; i < len(ws); i++ {
			prev := -1
			for j := 0; j < i; j++ {
				if ws[j].Label == ws[i].Label {
					prev = j
					break
				}
			}
			if prev >= 0 && quotaScore(ws[i]) > quotaScore(ws[prev]) && quotaScore(ws[i]) > 0 {
				replacements++
			}
			if quotaScore(ws[i]) == 0 && ws[i].Exhausted {
				exhaustedOnly++
			}
			if quotaScore(ws[i]) == 0 && !ws[i].Exhausted {
				dropped++
			}
		}
	}

	if cases == 0 {
		t.Fatal("anti-vacuity: no dedupe cases ran")
	}
	for name, n := range map[string]int{
		"duplicate groups":          duplicateGroups,
		"higher-score replacements": replacements,
		"exhausted-only windows":    exhaustedOnly,
		"dropped empty windows":     dropped,
	} {
		if n == 0 {
			t.Fatalf("anti-vacuity: %s branch was never exercised", name)
		}
	}
}

func quotaScore(w Window) int {
	n := 0
	if w.UsedRatio != nil {
		n += 2
	}
	if w.Limit != nil {
		n++
	}
	return n
}

// quotaDedupeReference is an independent, order-preserving model of Dedupe.
func quotaDedupeReference(ws []Window) []Window {
	var out []Window
	at := map[string]int{}
	for _, w := range ws {
		if quotaScore(w) == 0 && !w.Exhausted {
			continue
		}
		if i, ok := at[w.Label]; ok {
			if quotaScore(w) > quotaScore(out[i]) {
				out[i] = w
			}
			continue
		}
		at[w.Label] = len(out)
		out = append(out, w)
	}
	return out
}

// quotaRank is the test's own copy of windowOrder's rank table.
var quotaRank = map[string]int{
	"1 小时": 0,
	"5 小时": 1, "5 小时额度": 1,
	"每天": 2,
	"每周": 3, "每周额度": 3,
	"每月": 4, "每月额度": 4,
}

func quotaRankOf(label string) int {
	if r, ok := quotaRank[label]; ok {
		return r
	}
	return 9
}

// TestSortWindowsSeededStability verifies non-decreasing ranks and stable
// original order inside every equal-rank group, over seeded lists. The
// Chinese labels are the exact window labels the product orders.
func TestSortWindowsSeededStability(t *testing.T) {
	known := []string{
		"1 小时",
		"5 小时", "5 小时额度",
		"每天",
		"每周", "每周额度",
		"每月", "每月额度",
	}
	unknown := []string{"custom", "other", "", "metrics"}
	pool := append(append([]string{}, known...), unknown...)

	var cases, equalRankPairs int
	rankSeen := map[int]bool{}

	for seed := 0; seed < quotaPropertySeeds; seed++ {
		rng := rand.New(rand.NewSource(int64(seed + 200)))
		n := 1 + rng.Intn(30)
		ws := make([]Window, n)
		orig := map[string]int{}
		for i := range ws {
			label := pool[rng.Intn(len(pool))]
			token := "u" + string(rune('a'+i%26)) + quotaToken(i)
			ws[i] = Window{Label: label, Unit: token}
			orig[token] = i
		}

		SortWindows(ws)
		cases++

		// The token multiset must be preserved (a permutation, no loss).
		seenToken := map[string]bool{}
		prevRank := -1
		lastIndex := map[int]int{}
		for _, w := range ws {
			token := w.Unit
			if seenToken[token] {
				t.Fatalf("seed=%d duplicate token %q after sort", seed, token)
			}
			seenToken[token] = true
			r := quotaRankOf(w.Label)
			rankSeen[r] = true
			if r < prevRank {
				t.Fatalf("seed=%d rank decreased: %q (%d) after %d", seed, w.Label, r, prevRank)
			}
			if last, ok := lastIndex[r]; ok && orig[token] <= last {
				t.Fatalf("seed=%d rank %d order not stable for token %q (orig %d after %d)",
					seed, r, token, orig[token], last)
			}
			lastIndex[r] = orig[token]
			prevRank = r
		}
		if len(seenToken) != n {
			t.Fatalf("seed=%d lost elements: %d tokens, want %d", seed, len(seenToken), n)
		}

		// Count equal-rank collisions in the input to prove stability matters.
		counts := map[int]int{}
		for _, w := range ws {
			counts[quotaRankOf(w.Label)]++
		}
		for _, c := range counts {
			if c > 1 {
				equalRankPairs += c - 1
			}
		}
	}

	if cases == 0 {
		t.Fatal("anti-vacuity: no sort cases ran")
	}
	for rank := 0; rank <= 4; rank++ {
		if !rankSeen[rank] {
			t.Fatalf("anti-vacuity: known rank %d was never generated", rank)
		}
	}
	if !rankSeen[9] {
		t.Fatal("anti-vacuity: unknown-label rank 9 was never generated")
	}
	if equalRankPairs == 0 {
		t.Fatal("anti-vacuity: no equal-rank groups were generated to test stability")
	}
}

// quotaToken renders an index as a fixed-width suffix so tokens stay unique
// even for the largest list.
func quotaToken(i int) string {
	if i < 10 {
		return "00" + string(rune('0'+i))
	}
	if i < 100 {
		return "0" + string(rune('0'+i/10)) + string(rune('0'+i%10))
	}
	return string(rune('0'+(i/100)%10)) + string(rune('0'+(i/10)%10)) + string(rune('0'+i%10))
}

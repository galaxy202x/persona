package recordingspeakers_test

import (
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/nwverse/persona/server/internal/domainkit/domaintest"
	"github.com/nwverse/persona/server/internal/recordingspeakers"
	"pgregory.net/rapid"
)

type turnsCollector struct {
	turns []recordingspeakers.Turn
}

func (c *turnsCollector) VisitTurn(t recordingspeakers.Turn) {
	c.turns = append(c.turns, t)
}

type singleTurnSpy struct {
	speaker recordingspeakers.SpeakerID
}

func (s *singleTurnSpy) VisitTurn(_ recordingspeakers.Span, speaker recordingspeakers.SpeakerID) {
	s.speaker = speaker
}

func pairedSpeakerForSingleTurn(t testing.TB, res recordingspeakers.Numbered) recordingspeakers.SpeakerID {
	t.Helper()
	var spy numberedSpy
	res.Accept(&spy)
	var tc turnsCollector
	spy.turns.Accept(&tc)
	if len(tc.turns) == 0 {
		t.Fatalf("expected at least one output turn, got 0")
	}
	var ts singleTurnSpy
	tc.turns[0].Accept(&ts)
	return ts.speaker
}

func TestPairPrefersStrictlyLargerOverlapAcrossEpsilonChain(t *testing.T) {
	t.Run("chain_of_10_sub_epsilon_steps", func(t *testing.T) {
		// Adjacent overlaps differ by <= 0.8e-9 (< floatEps = 1e-9), so a non-transitive
		// |a-b| > floatEps comparator sees 0 adjacent inversions in insertion sort and leaves s1
		// ahead of s10 despite s10 having +5.6*floatEps more overlap.
		const n = 10
		prevTurns := make([]recordingspeakers.Turn, 0, n)
		for i := range n - 1 {
			end := 10.0 + float64(i)*0.6e-9
			prevTurns = append(prevTurns, domaintest.Ok(t, recordingspeakers.NewTurn(
				mustSpan(t, 0, end),
				mustSpeakerID(t, fmt.Sprintf("s%d", i+1)),
			)))
		}
		maxEnd := 10.0 + 5.6e-9 // 0.8e-9 above s9 (4.8e-9), quantized tick +6
		prevTurns = append(prevTurns, domaintest.Ok(t, recordingspeakers.NewTurn(
			mustSpan(t, 0, maxEnd),
			mustSpeakerID(t, "s10"),
		)))
		nextRaw := recordingspeakers.NewRawTurns([]recordingspeakers.RawTurn{
			domaintest.Ok(t, recordingspeakers.NewRawTurn(mustSpan(t, 0, maxEnd), mustClusterID(t, "c1"))),
		})
		var emptyRoster recordingspeakers.Roster
		got := pairedSpeakerForSingleTurn(t, recordingspeakers.Pair(recordingspeakers.NewTurns(prevTurns), emptyRoster, nextRaw))
		if want := mustSpeakerID(t, "s10"); got != want {
			t.Fatalf("Pair picked %v, want %v (overlap %.12fs, +5.6e-9s over s1)", got, want, maxEnd)
		}
	})

	t.Run("minimal_3_speaker_cycle", func(t *testing.T) {
		// s1: 10.0, s2: 10.0 + 0.6e-9, s3: 10.0 + 1.2e-9 forms the strict cycle s1 < s2 < s3 < s1
		// under |a-b| > floatEps, causing insertion sort to leave s1 first despite s3 exceeding s1 by 1.2*floatEps.
		prev := recordingspeakers.NewTurns([]recordingspeakers.Turn{
			domaintest.Ok(t, recordingspeakers.NewTurn(mustSpan(t, 0, 10.0), mustSpeakerID(t, "s1"))),
			domaintest.Ok(t, recordingspeakers.NewTurn(mustSpan(t, 0, 10.0+0.6e-9), mustSpeakerID(t, "s2"))),
			domaintest.Ok(t, recordingspeakers.NewTurn(mustSpan(t, 0, 10.0+1.2e-9), mustSpeakerID(t, "s3"))),
		})
		nextRaw := recordingspeakers.NewRawTurns([]recordingspeakers.RawTurn{
			domaintest.Ok(t, recordingspeakers.NewRawTurn(mustSpan(t, 0, 10.0+1.2e-9), mustClusterID(t, "c1"))),
		})
		var emptyRoster recordingspeakers.Roster
		got := pairedSpeakerForSingleTurn(t, recordingspeakers.Pair(prev, emptyRoster, nextRaw))
		if got == mustSpeakerID(t, "s1") {
			t.Fatalf("Pair picked s1 (10.0s) despite s3 having +1.2*floatEps larger overlap")
		}
	})

	t.Run("ieee754_decimal_tie_still_prefers_lower_speaker_id", func(t *testing.T) {
		// 0.3 - 0.1 = 0.19999999999999998 vs 1.2 - 1.0 = 0.2 (difference ~1.67e-17 << floatEps).
		prev := recordingspeakers.NewTurns([]recordingspeakers.Turn{
			domaintest.Ok(t, recordingspeakers.NewTurn(mustSpan(t, 0.1, 0.3), mustSpeakerID(t, "s1"))),
			domaintest.Ok(t, recordingspeakers.NewTurn(mustSpan(t, 1.0, 1.2), mustSpeakerID(t, "s2"))),
		})
		nextRaw := recordingspeakers.NewRawTurns([]recordingspeakers.RawTurn{
			domaintest.Ok(t, recordingspeakers.NewRawTurn(mustSpan(t, 0.1, 0.3), mustClusterID(t, "c1"))),
			domaintest.Ok(t, recordingspeakers.NewRawTurn(mustSpan(t, 1.0, 1.2), mustClusterID(t, "c1"))),
		})
		var emptyRoster recordingspeakers.Roster
		got := pairedSpeakerForSingleTurn(t, recordingspeakers.Pair(prev, emptyRoster, nextRaw))
		if want := mustSpeakerID(t, "s1"); got != want {
			t.Fatalf("Pair decimal tie picked %v, want %v", got, want)
		}
	})

	t.Run("large_seconds_beyond_quantize_threshold", func(t *testing.T) {
		const baseSec = 1e7 // > 1<<22
		prev := recordingspeakers.NewTurns([]recordingspeakers.Turn{
			domaintest.Ok(t, recordingspeakers.NewTurn(mustSpan(t, baseSec, baseSec+10.0), mustSpeakerID(t, "s1"))),
			domaintest.Ok(t, recordingspeakers.NewTurn(mustSpan(t, baseSec, baseSec+10.5), mustSpeakerID(t, "s2"))),
		})
		nextRaw := recordingspeakers.NewRawTurns([]recordingspeakers.RawTurn{
			domaintest.Ok(t, recordingspeakers.NewRawTurn(mustSpan(t, baseSec, baseSec+10.5), mustClusterID(t, "c1"))),
		})
		var emptyRoster recordingspeakers.Roster
		got := pairedSpeakerForSingleTurn(t, recordingspeakers.Pair(prev, emptyRoster, nextRaw))
		if want := mustSpeakerID(t, "s2"); got != want {
			t.Fatalf("Pair large-seconds picked %v, want %v", got, want)
		}
	})
}

func TestRapidPairStrictWeakOrderAndLargestOverlap(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(3, 18).Draw(rt, "n")
		baseDur := float64(rapid.IntRange(1, 30).Draw(rt, "baseDur"))
		durs := make([]float64, n)
		idToIdx := make(map[recordingspeakers.SpeakerID]int, n)
		prevTurns := make([]recordingspeakers.Turn, n)
		maxDur := 0.0
		for i := range n {
			// Perturb around baseDur in 0.2e-9 steps (sub-floatEps up to 6*floatEps).
			deltaTicks := rapid.IntRange(0, 30).Draw(rt, fmt.Sprintf("delta_%d", i))
			d := baseDur + float64(deltaTicks)*0.2e-9
			durs[i] = d
			if d > maxDur {
				maxDur = d
			}
			sp := domaintest.Ok(t, recordingspeakers.NewSpan(
				domaintest.Ok(t, recordingspeakers.ParseSeconds(0)),
				domaintest.Ok(t, recordingspeakers.ParseSeconds(d)),
			))
			sid := domaintest.Ok(t, recordingspeakers.ParseSpeakerID(fmt.Sprintf("s%d", i+1)))
			idToIdx[sid] = i
			prevTurns[i] = domaintest.Ok(t, recordingspeakers.NewTurn(sp, sid))
		}

		cSpan := domaintest.Ok(t, recordingspeakers.NewSpan(
			domaintest.Ok(t, recordingspeakers.ParseSeconds(0)),
			domaintest.Ok(t, recordingspeakers.ParseSeconds(maxDur)),
		))
		nextRaw := recordingspeakers.NewRawTurns([]recordingspeakers.RawTurn{
			domaintest.Ok(t, recordingspeakers.NewRawTurn(cSpan, domaintest.Ok(t, recordingspeakers.ParseClusterID("c1")))),
		})

		var emptyRoster recordingspeakers.Roster
		got := pairedSpeakerForSingleTurn(t, recordingspeakers.Pair(recordingspeakers.NewTurns(prevTurns), emptyRoster, nextRaw))

		// Chosen speaker must never trail the maximum overlap by more than floatEps.
		chosenIdx, ok := idToIdx[got]
		if !ok {
			rt.Fatalf("unexpected speaker id %v", got)
		}
		if maxDur-durs[chosenIdx] > 1.0001e-9 {
			rt.Fatalf("Pair chose %v (overlap=%.12f) while max overlap=%.12f (gap=%.2fe-9)",
				got, durs[chosenIdx], maxDur, (maxDur-durs[chosenIdx])*1e9)
		}

		// Verify input turn-order permutation invariance.
		seed := rapid.Uint64().Draw(rt, "shuffleSeed")
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		shuffled := append([]recordingspeakers.Turn(nil), prevTurns...)
		rng.Shuffle(len(shuffled), func(i, j int) { shuffled[i], shuffled[j] = shuffled[j], shuffled[i] })
		gotShuffled := pairedSpeakerForSingleTurn(t, recordingspeakers.Pair(recordingspeakers.NewTurns(shuffled), emptyRoster, nextRaw))
		if gotShuffled != got {
			rt.Fatalf("Pair not permutation-invariant: original=%v shuffled=%v", got, gotShuffled)
		}
	})
}

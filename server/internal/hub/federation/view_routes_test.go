package federation

import (
	"math"
	"math/rand/v2"
	"strconv"
	"testing"
)

func BenchmarkMeshViewRoutes(b *testing.B) {
	for _, size := range []int{8, 128, 512} {
		b.Run(strconv.Itoa(size), func(b *testing.B) {
			records := make(map[string]*Record, size)
			for i := range size {
				id := strconv.Itoa(i)
				record := &Record{HubID: id}
				for _, offset := range []int{-3, -1, 1, 3} {
					record.Neighbors = append(record.Neighbors, Neighbor{HubID: strconv.Itoa((i + offset + size) % size), RTTMS: 2})
				}
				records[id] = record
			}
			for b.Loop() {
				if !ComputeView(records["0"], records).Reachable("4") {
					b.Fatal("lost a reachable hub")
				}
			}
		})
	}
}

// Exhaust every simple path on small graphs. A cheap partially measured prefix
// can win after an unknown tail even when it lost to a fully measured prefix (M09).
func TestMeshRoutesAgainstSimplePaths(t *testing.T) {
	rng := rand.New(rand.NewPCG(9, 2026))
	for trial := range 96 {
		const size = 5
		records := map[string]*Record{}
		for i := range size {
			id := strconv.Itoa(i)
			records[id] = &Record{HubID: id}
		}
		for i := range size {
			for j := range size {
				if i == j || rng.IntN(4) == 0 {
					continue
				}
				records[strconv.Itoa(i)].Neighbors = append(records[strconv.Itoa(i)].Neighbors, Neighbor{HubID: strconv.Itoa(j), RTTMS: rng.IntN(4)})
			}
		}
		type path struct {
			hops, sum int
			missing   bool
			next      string
		}
		less := func(a, b path) bool {
			if a.hops != b.hops {
				return a.hops < b.hops
			}
			if a.missing != b.missing {
				return !a.missing
			}
			if a.sum != b.sum {
				return a.sum < b.sum
			}
			return a.next < b.next
		}
		want := make(map[string]path)
		visited := make(map[string]bool)
		var walk func(string, path)
		walk = func(id string, p path) {
			if old, ok := want[id]; !ok || less(p, old) {
				want[id] = p
			}
			visited[id] = true
			defer delete(visited, id)
			for _, n := range records[id].Neighbors {
				if visited[n.HubID] {
					continue
				}
				back, ok := RecordLists(records[n.HubID], id)
				if !ok {
					continue
				}
				weight := n.RTTMS + back.RTTMS
				if n.RTTMS > 0 && back.RTTMS > 0 {
					weight /= 2
				}
				step := path{p.hops + 1, p.sum + weight, p.missing || weight == 0, p.next}
				if p.hops == 0 {
					step.next = n.HubID
				}
				walk(n.HubID, step)
			}
		}
		walk("0", path{})
		view := ComputeView(records["0"], records)
		for id, got := range view.AllHubs {
			w, ok := want[id]
			rtt := w.sum
			if w.missing {
				rtt = -1
			}
			if got.Reachable != ok || ok && (got.Hops != w.hops || got.Next != w.next || got.RTT != rtt) {
				t.Fatalf("trial %d hub %s: %+v, want %+v reachable %v", trial, id, got, w, ok)
			}
		}
	}
	records := map[string]*Record{"a": {HubID: "a", Neighbors: []Neighbor{{HubID: "b", RTTMS: math.MaxInt}}}, "b": {HubID: "b", Neighbors: []Neighbor{{HubID: "a", RTTMS: math.MaxInt}, {HubID: "c", RTTMS: math.MaxInt}}}, "c": {HubID: "c", Neighbors: []Neighbor{{HubID: "b", RTTMS: math.MaxInt}}}}
	v := ComputeView(records["a"], records)
	if v.RTTTo("b") != math.MaxInt || v.RTTTo("c") != math.MaxInt {
		t.Fatal("overflowed a measured RTT")
	}
}

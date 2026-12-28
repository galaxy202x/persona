package main

import (
	"context"
	"errors"
	"reflect"
	"testing"
)

type referenceAgenda struct {
	total, last int
}

// Enumerate every chronological assignment on a tiny synthetic grid.
// This reference computes compatibility from absolute ends and never
// uses the production successor table, score comparator or bit iteration.
func enumerateAgendas(g agendaGrid, gap int) map[int]referenceAgenda {
	result := map[int]referenceAgenda{}
	var visit func(index, mask, score, finish int)
	visit = func(index, mask, score, finish int) {
		if index == len(g.slots) {
			prev, ok := result[mask]
			if !ok || score > prev.total || score == prev.total && finish < prev.last {
				result[mask] = referenceAgenda{score, finish}
			}
			return
		}
		visit(index+1, mask, score, finish)
		row := g.slots[index]
		if mask != 0 && row.minute < finish+gap {
			return
		}
		for guest, minutes := range g.minutes {
			pair := row.pairs[guest]
			if !pair.fits || mask&(1<<guest) != 0 {
				continue
			}
			visit(index+1, mask|(1<<guest), score+pair.margin, row.minute+minutes)
		}
	}
	visit(0, 0, 0, 0)
	return result
}

func TestIndividualAssignmentsMatchSmallExhaustiveAgendas(t *testing.T) {
	for sample := 0; sample < 32; sample++ {
		grid := agendaGrid{minutes: []int{15, 20 + sample%21, 30}, starts: make([]int, 3)}
		for row, minute := range []int{60, 75, 90, 120, 150} {
			slot := agendaSlot{minute: minute}
			for guest := range grid.minutes {
				if (sample+row*7+guest*11)%5 < 2 {
					continue
				}
				slot.pairs[guest] = pairOpening{fits: true, margin: (row*7 + guest*3 + sample*13) % 19}
				grid.starts[guest]++
			}
			grid.slots = append(grid.slots, slot)
		}
		gap := sample % 4 * 5
		want := enumerateAgendas(grid, gap)
		table, err := solveAgenda(t.Context(), grid, gap)
		if err != nil {
			t.Fatal(err)
		}
		for mask := 0; mask < 8; mask++ {
			ref, found := want[mask]
			got := table.at(0, mask)
			if found != got.ok || int(got.margin) != ref.total || int(got.finish) != ref.last {
				t.Fatal(sample, mask, got, ref)
			}
			if !found {
				continue
			}
			seen, score, end := 0, 0, 0
			for _, chosen := range table.assignments(mask) {
				row := grid.slots[chosen.slot]
				pair := row.pairs[chosen.guest]
				if !pair.fits || seen&(1<<chosen.guest) != 0 || seen != 0 && row.minute < end+gap {
					t.Fatal("invalid reconstructed meeting", sample, mask, chosen)
				}
				end = row.minute + grid.minutes[chosen.guest]
				seen |= 1 << chosen.guest
				score += pair.margin
			}
			if seen != mask || score != ref.total || end != ref.last {
				t.Fatal("failed to reconstruct score", sample, mask)
			}
		}
	}
}

func TestAgendaTieOrderIsStableAndMarginWinsOverFirstStart(t *testing.T) {
	grid := agendaGrid{minutes: []int{30, 30}, starts: []int{3, 3}}
	for i, value := range []int{0, 15, 15} {
		slot := agendaSlot{minute: (i + 1) * 30}
		for guest := range grid.minutes {
			slot.pairs[guest] = pairOpening{fits: true, margin: value}
		}
		grid.slots = append(grid.slots, slot)
	}
	table, err := solveAgenda(t.Context(), grid, 0)
	if err != nil {
		t.Fatal(err)
	}
	if chosen := table.assignments(3); !reflect.DeepEqual(chosen, []scheduledPair{{0, 1}, {1, 2}}) {
		t.Fatal(chosen)
	}
	// One minute of buffer makes adjacent rows incompatible.
	next, err := solveAgenda(t.Context(), grid, 1)
	if err != nil {
		t.Fatal(err)
	}
	if chosen := next.assignments(3); !reflect.DeepEqual(chosen, []scheduledPair{{0, 0}, {1, 2}}) {
		t.Fatal(chosen)
	}
	if chosen := table.assignments(3); !reflect.DeepEqual(chosen, []scheduledPair{{0, 1}, {1, 2}}) {
		t.Fatal("second plan modified the first", chosen)
	}
	if winner, _ := next.best(1); winner.count != 2 || winner.margin != 15 {
		t.Fatal(winner)
	}
}

func TestAgendaSearchBoundAndCancellation(t *testing.T) {
	grid := agendaGrid{minutes: []int{30}, starts: []int{0}, slots: make([]agendaSlot, maxIndividualSlots+1)}
	if _, err := solveAgenda(t.Context(), grid, 0); !errors.Is(err, errScope) {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := solveAgenda(ctx, agendaGrid{}, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

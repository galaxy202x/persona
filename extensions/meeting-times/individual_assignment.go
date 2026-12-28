package main

import (
	"cmp"
	"context"
	"math/bits"
	"slices"
)

// At most 14 dates on a 15-minute grid plus both time zone margins.
// Limit the number of rows independently before allocating the table.
const maxIndividualSlots = 1600

type pairOpening struct {
	fits   bool
	margin int
}

type agendaSlot struct {
	minute int
	pairs  [maxPeople - 1]pairOpening
}

type agendaGrid struct {
	slots    []agendaSlot
	minutes  []int
	starts   []int
	priority int
	required int
}

func (g *agendaGrid) nextRow(slot, guest, gap int) int {
	release := g.slots[slot].minute + g.minutes[guest] + gap
	next, _ := slices.BinarySearchFunc(g.slots, release, func(s agendaSlot, key int) int { return cmp.Compare(s.minute, key) })
	return next
}

// The first start and next guest suffice to reconstruct a whole plan.
// Minute indices are within the schedule index's 25,000 minute bound.
// With seven guests total margin is at most 840 minutes.
type agendaChoice struct {
	first, finish, margin uint16
	guest                 uint8
	ok                    bool
}

func betterAgenda(a, b agendaChoice) bool {
	if !b.ok {
		return a.ok
	}
	return a.ok && cmp.Or(
		cmp.Compare(b.margin, a.margin),
		cmp.Compare(a.finish, b.finish),
		cmp.Compare(a.first, b.first),
		cmp.Compare(a.guest, b.guest),
	) < 0
}

type agendaTable struct {
	grid        agendaGrid
	stride, gap int
	cells       []agendaChoice
}

func (t *agendaTable) at(slot, mask int) agendaChoice {
	return t.cells[slot*t.stride+mask]
}

// A cell describes the best plan for exactly the given subset using
// starts at this row or later. A row can be skipped, or one guest can
// take it and leave the remaining subset to a compatible later row.
// All trade-offs share this one table. The cap is 1,601 x 128 cells.
func solveAgenda(ctx context.Context, grid agendaGrid, gap int) (agendaTable, error) {
	if err := ctx.Err(); err != nil {
		return agendaTable{}, err
	}
	if len(grid.slots) > maxIndividualSlots || len(grid.minutes) < 1 || len(grid.minutes) >= maxPeople {
		return agendaTable{}, errScope
	}
	stride := 1 << len(grid.minutes)
	table := agendaTable{grid: grid, gap: gap, stride: stride, cells: make([]agendaChoice, (len(grid.slots)+1)*stride)}
	table.cells[len(grid.slots)*stride].ok = true
	for i := len(grid.slots) - 1; i >= 0; i-- {
		if i%16 == 0 {
			if err := ctx.Err(); err != nil {
				return agendaTable{}, err
			}
		}
		slot := grid.slots[i]
		row := table.cells[i*stride : (i+1)*stride]
		copy(row, table.cells[(i+1)*stride:(i+2)*stride])
		for person, duration := range grid.minutes {
			pair := slot.pairs[person]
			if !pair.fits {
				continue
			}
			next := grid.nextRow(i, person, gap)
			bit := 1 << person
			for mask := bit; mask < stride; mask++ {
				if mask&bit == 0 {
					continue
				}
				suffix := table.at(next, mask^bit)
				if !suffix.ok {
					continue
				}
				choice := agendaChoice{
					first: uint16(i), guest: uint8(person), ok: true,
					finish: suffix.finish, margin: suffix.margin + uint16(pair.margin),
				}
				if mask == bit {
					choice.finish = uint16(slot.minute + duration)
				}
				if betterAgenda(choice, row[mask]) {
					row[mask] = choice
				}
			}
		}
	}
	return table, nil
}

type agendaRank struct {
	mask, priority, count, options, margin, finish int
}

func (r agendaRank) better(other agendaRank) bool {
	return cmp.Or(
		cmp.Compare(other.priority, r.priority),
		cmp.Compare(other.count, r.count),
		cmp.Compare(r.options, other.options),
		cmp.Compare(other.margin, r.margin),
		cmp.Compare(r.finish, other.finish),
		cmp.Compare(r.mask, other.mask),
	) < 0
}

// Compare complete assignments. Only apply the scarcity preference
// after maximizing priority attendance and the number of guests.
func (t *agendaTable) best(include int) (agendaRank, bool) {
	// Every competing alternative must also retain the agreed sessions.
	include |= t.grid.required
	var best agendaRank
	found := false
	for mask := 0; mask < t.stride; mask++ {
		choice := t.at(0, mask)
		if !choice.ok || mask&include != include {
			continue
		}
		rank := agendaRank{
			mask: mask, priority: bits.OnesCount(uint(mask & t.grid.priority)),
			count: bits.OnesCount(uint(mask)), margin: int(choice.margin), finish: int(choice.finish),
		}
		for guest, options := range t.grid.starts {
			if mask&(1<<guest) != 0 {
				rank.options += options
			}
		}
		if !found || rank.better(best) {
			best = rank
			found = true
		}
	}
	return best, found
}

type scheduledPair struct {
	guest, slot int
}

func (t *agendaTable) assignments(mask int) []scheduledPair {
	var result []scheduledPair
	row := 0
	for mask != 0 {
		choice := t.at(row, mask)
		if !choice.ok {
			return nil
		}
		i, guest := int(choice.first), int(choice.guest)
		result = append(result, scheduledPair{guest, i})
		mask ^= 1 << guest
		row = t.grid.nextRow(i, guest, t.gap)
	}
	return result
}

package main

import (
	"cmp"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

type window struct {
	id   string
	size time.Duration
}

var windows = [...]window{{"1h", time.Hour}, {"24h", 24 * time.Hour}, {"7d", 7 * 24 * time.Hour}}

const coldInput = 50_000

var gapLimitsMs = [...]int64{
	time.Minute.Milliseconds(),
	(5 * time.Minute).Milliseconds(),
	(10 * time.Minute).Milliseconds(),
	time.Hour.Milliseconds(),
}

type metrics struct {
	steps, input, write, read, cold, coldInput int64
}

func addCount(a, b int64) int64 {
	if a < 0 {
		a = 0
	}
	if b <= 0 {
		return a
	}
	if b > math.MaxInt64-a {
		return math.MaxInt64
	}
	return a + b
}

func (m *metrics) add(entry wire.MachineUsageEntry, cold bool) {
	m.steps = addCount(m.steps, 1)
	m.input = addCount(m.input, entry.Input)
	m.write = addCount(m.write, entry.CacheWrite)
	m.read = addCount(m.read, entry.CacheRead)
	if cold {
		m.cold = addCount(m.cold, 1)
		m.coldInput = addCount(m.coldInput, entry.Input)
	}
}

func (m metrics) hit() (float64, bool) {
	if m.input < 0 || m.write < 0 || m.read < 0 {
		return 0, false
	}
	total := float64(m.input) + float64(m.write) + float64(m.read)
	if total <= 0 {
		return 0, false
	}
	return float64(m.read) / total, true
}

type group struct{ engine, model string }

type sample struct {
	total   metrics
	groups  map[group]metrics
	gaps    [6]metrics
	engines map[string]*engineMetrics
}

type engineMetrics struct {
	total metrics
	gaps  [6]metrics
}

func gapBucketMs(gapMs int64) int {
	for i, limit := range gapLimitsMs {
		if gapMs <= limit {
			return i + 1
		}
	}
	return 5
}

func validEntry(entry wire.MachineUsageEntry, windowMs int64) bool {
	if entry.AgeMs < 0 || entry.AgeMs > windowMs {
		return false
	}
	if entry.Input < 0 || entry.Output < 0 || entry.CacheWrite < 0 || entry.CacheRead < 0 {
		return false
	}
	if entry.GapMs != nil && *entry.GapMs < 0 {
		return false
	}
	return true
}

func normalizeModel(model wire.MachineUsageModel) string {
	trimmed := strings.TrimSpace(string(model))
	if trimmed == "" {
		return string(wire.MachineUsageModelOther)
	}
	return trimmed
}

func aggregate(entries []wire.MachineUsageEntry, window time.Duration) sample {
	result := sample{groups: make(map[group]metrics), engines: make(map[string]*engineMetrics)}
	windowMs := window.Milliseconds()
	if windowMs < 0 {
		return result
	}
	for _, entry := range entries {
		if !validEntry(entry, windowMs) {
			continue
		}
		bucket := 0
		if entry.GapMs != nil {
			bucket = gapBucketMs(*entry.GapMs)
		}
		cold := entry.GapMs != nil && entry.CacheRead == 0 && entry.Input >= coldInput
		result.total.add(entry, cold)
		result.gaps[bucket].add(entry, cold)
		engine := strings.TrimSpace(string(entry.Engine))
		if result.engines[engine] == nil {
			result.engines[engine] = &engineMetrics{}
		}
		result.engines[engine].total.add(entry, cold)
		result.engines[engine].gaps[bucket].add(entry, cold)
		key := group{engine, normalizeModel(entry.Model)}
		values := result.groups[key]
		values.add(entry, cold)
		result.groups[key] = values
	}
	return result
}

func sortedGroups(s sample) []group {
	groups := make([]group, 0, len(s.groups))
	for g := range s.groups {
		groups = append(groups, g)
	}
	slices.SortFunc(groups, func(a, b group) int {
		if byEngine := cmp.Compare(a.engine, b.engine); byEngine != 0 {
			return byEngine
		}
		if bySteps := cmp.Compare(s.groups[b].steps, s.groups[a].steps); bySteps != 0 {
			return bySteps
		}
		return cmp.Compare(a.model, b.model)
	})
	return groups
}

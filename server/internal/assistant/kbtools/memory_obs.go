package kbtools

import (
	"os"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistant/memrecall"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/telemetry"
)

var knownScenes = map[string]bool{
	"owner_main": true, "owner_leader": true, "owner_private_space": true, "work_space": true,
	"dev_agent_handoff": true, "outward": true, "lockscreen_push": true, "third_party_ext": true,
}

// SceneLabel maps an empty or future caller scene to a bounded label.
func SceneLabel(scene string) string {
	scene = strings.TrimSpace(scene)
	if scene == "" {
		return "unknown"
	}
	if knownScenes[scene] {
		return scene
	}
	return "other"
}

// ReasonLabel maps the cache's internal trigger reason to its closed metric set.
func ReasonLabel(reason string) string {
	switch reason {
	case memrecall.CacheRefreshCold, memrecall.CacheRefreshEvent, memrecall.CacheRefreshGenerationChanged,
		memrecall.CacheRefreshFallbackTTL, memrecall.CacheRefreshDayRollover, memrecall.CacheRefreshRetry:
		return reason
	case "":
		return "unknown"
	default:
		return "other"
	}
}

// Standing reports the real rendered section bytes and logs only when the role-based warning line is crossed. The
// caller has already sent every entry, so an over-limit event never changes delivery.
func ObserveStanding(logf func(string, ...any), role, scene string, entries []proto.AssistantEntry, section string) {
	receiver := memoryapp.StandingReceiver(role)
	scene = SceneLabel(scene)
	textBytes := memoryapp.StandingTextBytes(entries)
	sectionBytes := len(section)
	warnBytes := memoryapp.StandingWarnBytes(role, os.Getenv)
	telemetry.MemoryStanding(receiver, scene, sectionBytes, warnBytes)
	if sectionBytes <= warnBytes {
		return
	}
	if logf != nil {
		logf("memory: [standing] over threshold role=%s scene=%s entries=%d text_bytes=%d section_bytes=%d warn_bytes=%d sent=all",
			receiver, scene, len(entries), textBytes, sectionBytes, warnBytes)
	}
}

// Refresh reports one merged source read and its cache-refresh outcome. sources and failed count provider
// contributions; discarded means the generation changed while reading and the result was not committed.
func ObserveRefresh(logf func(string, ...any), reason string, sourceGeneration uint64, entries, sources, failed int, discarded bool) {
	reason = ReasonLabel(reason)
	outcome := "ok"
	switch {
	case discarded:
		outcome = "discarded"
	case failed > 0 && failed < sources:
		outcome = "partial"
	case failed > 0:
		outcome = "failed"
	}
	if logf != nil {
		logf("memory: extension refresh reason=%s source_generation=%d entries=%d failed=%d outcome=%s",
			reason, sourceGeneration, entries, failed, outcome)
	}
	telemetry.MemoryEntriesPull(reason, outcome)
	telemetry.MemoryCacheRefresh(reason, outcome)
}

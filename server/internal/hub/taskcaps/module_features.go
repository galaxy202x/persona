package taskcaps

import (
	"maps"
	"slices"
	"strings"
	"time"
)

// modulesMarker is the wire feature flag announcing that module.<id> flags are published.
const modulesMarker = "modules"

// DefaultModuleHoldWindow bounds how long the Hub keeps a disconnected manager's
// last confirmed module feature flags in hello.features during a brief restart or
// reconnect, matching the hub's transient bus-loss grace window.
const DefaultModuleHoldWindow = 2 * time.Minute

// ModulesMarker is the exported form of modulesMarker.
const ModulesMarker = modulesMarker

// IsModuleFeature reports whether flag is the modules marker or a module.<id> flag.
func IsModuleFeature(flag string) bool {
	return flag == ModulesMarker || strings.HasPrefix(flag, "module.")
}

// ModuleFeatures returns the modules marker and module.<id> flags from features, or nil
// when features does not announce the modules marker.
func ModuleFeatures(features []string) []string {
	if !slices.Contains(features, ModulesMarker) {
		return nil
	}
	var out []string
	for _, flag := range features {
		if IsModuleFeature(flag) && !slices.Contains(out, flag) {
			out = append(out, flag)
		}
	}
	return out
}

// ReplaceModuleFeatures keeps non-module flags in current and appends valid module flags from modules.
func ReplaceModuleFeatures(current, modules []string) []string {
	out := slices.DeleteFunc(slices.Clone(current), IsModuleFeature)
	for _, flag := range modules {
		if IsModuleFeature(flag) && !slices.Contains(out, flag) {
			out = append(out, flag)
		}
	}
	return out
}

// AppendIfMissing appends flag to dst if it is not already present.
func AppendIfMissing(dst []string, flag string) []string {
	if slices.Contains(dst, flag) {
		return dst
	}
	return append(dst, flag)
}

// AppendUnique appends each element of src not already present in dst.
func AppendUnique(dst, src []string) []string {
	for _, flag := range src {
		dst = AppendIfMissing(dst, flag)
	}
	return dst
}

// ApplyModuleProviders applies approved extension overrides on top of a manager's
// module flags. Providers whose id is not allowed are ignored; an on provider adds
// module.<id>, and an off provider removes it.
func ApplyModuleProviders(out []string, count int, at func(int) (string, bool), allowed func(string) bool) []string {
	for i := range count {
		id, on := at(i)
		if !allowed(id) {
			continue
		}
		flag := "module." + id
		switch {
		case on && !slices.Contains(out, flag):
			out = append(out, flag)
		case !on:
			out = slices.DeleteFunc(out, func(g string) bool { return g == flag })
		}
	}
	return out
}

type heldModuleFeatures struct {
	features []string
	endedAt  time.Time
}

// ModuleHold retains each manager's last confirmed module flags across a bounded
// transient bus disconnect so clients reconnecting during a brief manager restart
// do not interpret the missing marker as an explicit server-side module disablement.
// Callers synchronize access under the bus state lock.
type ModuleHold struct {
	window time.Duration
	clock  func() time.Time
	byID   map[string]heldModuleFeatures
}

// Hold records the module flags confirmed by manager id before its bus connection
// ended using the hold's clock, and says how long they stay: 0 when there are none.
func (h *ModuleHold) Hold(id string, features []string) time.Duration {
	h.HoldAt(id, features, h.now())
	if len(h.byID[id].features) == 0 {
		return 0
	}
	return h.graceWindow()
}

// HoldAt records the module flags confirmed by manager id at now. If features did
// not carry the modules marker, any previous hold for id is cleared so a legacy or
// non-publishing manager never leaves stale module flags behind.
func (h *ModuleHold) HoldAt(id string, features []string, now time.Time) {
	if id == "" {
		return
	}
	mods := ModuleFeatures(features)
	if len(mods) == 0 {
		delete(h.byID, id)
		return
	}
	w := h.graceWindow()
	maps.DeleteFunc(h.byID, func(_ string, e heldModuleFeatures) bool {
		return !withinHoldWindow(now, e.endedAt, w)
	})
	if h.byID == nil {
		h.byID = map[string]heldModuleFeatures{}
	}
	h.byID[id] = heldModuleFeatures{features: mods, endedAt: now}
}

// Clear drops any retained module flags for manager id.
func (h *ModuleHold) Clear(id string) {
	delete(h.byID, id)
}

// Active returns a copy of manager id's retained module flags if its disconnect is
// still within the transient grace window, or nil otherwise.
func (h *ModuleHold) Active(id string) []string {
	return h.ActiveAt(id, h.now())
}

// ActiveAt returns a copy of manager id's retained module flags if its disconnect is
// still within the transient grace window at now, or nil if never held, cleared, or expired.
func (h *ModuleHold) ActiveAt(id string, now time.Time) []string {
	e, ok := h.byID[id]
	if !ok || !withinHoldWindow(now, e.endedAt, h.graceWindow()) {
		return nil
	}
	return slices.Clone(e.features)
}

// SetWindow overrides the grace window; non-positive restores DefaultModuleHoldWindow.
func (h *ModuleHold) SetWindow(d time.Duration) { h.window = d }

// SetClock overrides the clock used by Hold and Active; nil restores time.Now.
func (h *ModuleHold) SetClock(fn func() time.Time) { h.clock = fn }

func (h *ModuleHold) graceWindow() time.Duration {
	if h.window > 0 {
		return h.window
	}
	return DefaultModuleHoldWindow
}

func (h *ModuleHold) now() time.Time {
	if h.clock != nil {
		return h.clock()
	}
	return time.Now()
}

func withinHoldWindow(now, endedAt time.Time, window time.Duration) bool {
	elapsed := now.Sub(endedAt)
	return elapsed >= 0 && elapsed < window
}

package uiplacementscatalog

import (
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// ReleasedSource satisfies uiplacementsadapt.ReleasedSource for server-resolved effective layouts (Track K)
// and server diff plans (Track P).
type ReleasedSource struct{}

// DefaultReleasedSource returns the production ReleasedSource backed by PublicCatalog().
func DefaultReleasedSource() ReleasedSource { return ReleasedSource{} }

// ReleasedForHost returns the frozen released buckets for every form factor of host.
func (ReleasedSource) ReleasedForHost(host assistantwire.UIPlacementHost) []assistantwire.UIPlacementResolvedBucket {
	return ReleasedForHost(host)
}

// OrderGroups returns the declared disjoint co-orderable entry groups per region (shared by server-resolved
// reads and diff planning).
func (ReleasedSource) OrderGroups() map[assistantwire.UIPlacementRegionID][][]assistantwire.UIPlacementID {
	return OrderGroups()
}

// PresetGlobalEntries returns the entry IDs that remain global when applying presetID.
func (ReleasedSource) PresetGlobalEntries(presetID assistantwire.UIPlacementPresetID) []assistantwire.UIPlacementID {
	return PresetGlobalEntries(presetID)
}

// PresetGlobalTargets returns the targets that remain global when applying presetID.
func (ReleasedSource) PresetGlobalTargets(presetID assistantwire.UIPlacementPresetID) []assistantwire.UIPlacementTarget {
	return PresetGlobalTargets(presetID)
}

// ProtectedEntries returns every catalog entry marked host-protected (never changed or moved by a plan).
func (ReleasedSource) ProtectedEntries() []assistantwire.UIPlacementTarget {
	return ProtectedEntries()
}

// VisibilityLockedEntries returns every catalog entry whose visibility cannot be changed (though it may still be reordered).
func (ReleasedSource) VisibilityLockedEntries() []assistantwire.UIPlacementTarget {
	return VisibilityLockedEntries()
}

// LegacyFoldTarget returns the placement target bridged to the legacy background-activity fold boolean.
func (ReleasedSource) LegacyFoldTarget() *assistantwire.UIPlacementTarget {
	return LegacyFoldTarget()
}

func hostScopes(host assistantwire.UIPlacementHost) []assistantwire.UIPlacementScope {
	switch host {
	case assistantwire.UIPlacementHostWeb:
		return []assistantwire.UIPlacementScope{"web:compact", "web:regular"}
	case assistantwire.UIPlacementHostIos:
		return []assistantwire.UIPlacementScope{"ios:compact", "ios:regular"}
	case assistantwire.UIPlacementHostMacos:
		return []assistantwire.UIPlacementScope{"macos:regular"}
	case assistantwire.UIPlacementHostAndroid:
		return []assistantwire.UIPlacementScope{"android:compact", "android:regular"}
	case assistantwire.UIPlacementHostHarmony:
		return []assistantwire.UIPlacementScope{"harmony:compact", "harmony:regular"}
	default:
		return nil
	}
}

func releasedIndent(regionID assistantwire.UIPlacementRegionID, scope assistantwire.UIPlacementScope) *assistantwire.UIPlacementIndent {
	if regionID == "core/navigation.sidebar-conversations" && (scope == "web:compact" || scope == "web:regular") {
		h, r := 0, 0
		return &assistantwire.UIPlacementIndent{
			HeadingUnits: &h,
			RowUnits:     &r,
			Anchor:       assistantwire.UIPlacementIndentAnchorDisclosure,
		}
	}
	return nil
}

// ReleasedForHost returns the frozen released buckets (including per-mount variants, count rules, limits,
// variants, indents, and ordered entries) for every form factor of host. Each (scope, region_id, mount)
// tuple is unique and every entry carries an editable visibility suitable for uiplacementsadapt decoding.
func ReleasedForHost(host assistantwire.UIPlacementHost) []assistantwire.UIPlacementResolvedBucket {
	scopes := hostScopes(host)
	if len(scopes) == 0 {
		return nil
	}
	cat := PublicCatalog()
	var buckets []assistantwire.UIPlacementResolvedBucket
	for _, scope := range scopes {
		for _, region := range cat.regions {
			sr, ok := region.scopes[scope]
			if !ok || sr.released == nil || len(sr.released.order) == 0 {
				continue
			}
			entryByID := make(map[assistantwire.UIPlacementID]EntryDef, len(region.entries))
			for _, e := range region.entries {
				entryByID[e.id] = e
			}
			baseEntries := make([]assistantwire.UIPlacementResolvedEntry, 0, len(sr.released.order))
			mountSet := map[string]bool{}
			for _, id := range sr.released.order {
				ed, exists := entryByID[id]
				if !exists {
					continue
				}
				se, ok := ed.scopes[scope]
				if !ok {
					continue
				}
				vis, slot, variant, realMounts := se.released.EffectiveReleased()
				baseEntries = append(baseEntries, assistantwire.UIPlacementResolvedEntry{
					ID:         id,
					Visibility: vis,
					Slot:       slot,
					Variant:    variant,
					Source:     assistantwire.UIPlacementResolvedSourceReleased,
				})
				for m := range realMounts {
					mountSet[m] = true
				}
			}
			if len(baseEntries) == 0 {
				continue
			}
			// Genuine multi-mount regions (such as core/message.more with desktop/context/side) emit only
			// their explicit mount buckets, never an unmounted bucket.
			if len(mountSet) == 0 {
				var limitCopy *int
				if sr.released.limit != nil {
					v := *sr.released.limit
					limitCopy = &v
				}
				buckets = append(buckets, assistantwire.UIPlacementResolvedBucket{
					Scope:     scope,
					RegionID:  region.regionID,
					CountRule: assistantwire.UIPlacementCountRule(sr.released.countRule.String()),
					Limit:     limitCopy,
					Variant:   sr.released.variant,
					Indent:    releasedIndent(region.regionID, scope),
					Entries:   baseEntries,
				})
				continue
			}
			mountNames := slices.Collect(maps.Keys(mountSet))
			slices.Sort(mountNames)
			for _, mountName := range mountNames {
				mountEntries := make([]assistantwire.UIPlacementResolvedEntry, 0, len(sr.released.order))
				for _, id := range sr.released.order {
					ed, exists := entryByID[id]
					if !exists {
						continue
					}
					se, ok := ed.scopes[scope]
					if !ok {
						continue
					}
					vis, slot, variant, realMounts := se.released.EffectiveReleased()
					if override, hasMount := realMounts[mountName]; hasMount {
						vis = override.visibility
						if override.slot != "" {
							slot = override.slot
						}
						if override.variant != "" {
							variant = override.variant
						}
					}
					mountEntries = append(mountEntries, assistantwire.UIPlacementResolvedEntry{
						ID:         id,
						Visibility: vis,
						Slot:       slot,
						Variant:    variant,
						Source:     assistantwire.UIPlacementResolvedSourceReleased,
					})
				}
				var mLimit *int
				if sr.released.limit != nil {
					v := *sr.released.limit
					mLimit = &v
				}
				buckets = append(buckets, assistantwire.UIPlacementResolvedBucket{
					Scope:     scope,
					RegionID:  region.regionID,
					Mount:     assistantwire.UIPlacementMountID(mountName),
					CountRule: assistantwire.UIPlacementCountRule(sr.released.countRule.String()),
					Limit:     mLimit,
					Variant:   sr.released.variant,
					Indent:    releasedIndent(region.regionID, scope),
					Entries:   mountEntries,
				})
			}
		}
	}
	return buckets
}

// OrderGroups returns the declared disjoint co-orderable entry groups for every region that defines explicit
// order groups. Regions absent from the returned map permute as a single region-wide group. Within a region
// present in the map, each listed group permutes only within its own slots while entries absent from all
// listed groups stay fixed in their released slots.
func OrderGroups() map[assistantwire.UIPlacementRegionID][][]assistantwire.UIPlacementID {
	cat := PublicCatalog()
	var out map[assistantwire.UIPlacementRegionID][][]assistantwire.UIPlacementID
	for _, region := range cat.regions {
		groups := region.OrderGroups()
		if len(groups) == 0 {
			continue
		}
		if out == nil {
			out = make(map[assistantwire.UIPlacementRegionID][][]assistantwire.UIPlacementID)
		}
		out[region.regionID] = groups
	}
	return out
}

// PresetGlobalEntries returns the entry IDs that remain global when applying presetID (for example,
// core/message.background-activity in compact_focus).
func PresetGlobalEntries(presetID assistantwire.UIPlacementPresetID) []assistantwire.UIPlacementID {
	if presetID == CompactFocusPresetID {
		return []assistantwire.UIPlacementID{MessageBackgroundActivity}
	}
	return nil
}

// PresetGlobalTargets returns the preset targets that remain global when applying presetID (for example,
// core/message.background-activity in compact_focus).
func PresetGlobalTargets(presetID assistantwire.UIPlacementPresetID) []assistantwire.UIPlacementTarget {
	if presetID == CompactFocusPresetID {
		return []assistantwire.UIPlacementTarget{*LegacyFoldTarget()}
	}
	return nil
}

// ProtectedEntries returns every catalog entry marked host-protected (never changed or moved by a plan).
func ProtectedEntries() []assistantwire.UIPlacementTarget {
	cat := PublicCatalog()
	var out []assistantwire.UIPlacementTarget
	for _, region := range cat.regions {
		for _, entry := range region.entries {
			if entry.protected {
				out = append(out, assistantwire.UIPlacementTarget{
					Scope:    "global",
					RegionID: region.regionID,
					ID:       entry.id,
				})
			}
		}
	}
	return out
}

// VisibilityLockedEntries returns every catalog entry whose visibility cannot be changed by user or plan writes
// (currently core/message.answer-body; reordering remains allowed).
func VisibilityLockedEntries() []assistantwire.UIPlacementTarget {
	cat := PublicCatalog()
	var out []assistantwire.UIPlacementTarget
	for _, region := range cat.regions {
		for _, entry := range region.entries {
			if entry.visibilityLocked {
				out = append(out, assistantwire.UIPlacementTarget{
					Scope:    "global",
					RegionID: region.regionID,
					ID:       entry.id,
				})
			}
		}
	}
	return out
}

// LegacyFoldTarget returns the placement target bridged to the legacy background-activity fold boolean.
func LegacyFoldTarget() *assistantwire.UIPlacementTarget {
	return &assistantwire.UIPlacementTarget{
		Scope:    "global",
		RegionID: MessageProcessBlocks,
		ID:       MessageBackgroundActivity,
	}
}

package mcp

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

const packingPageSize = 8

func packingIDs(desc string, max int) map[string]any {
	return map[string]any{"type": "array", "minItems": 1, "maxItems": max, "uniqueItems": true, "items": str(desc)}
}

func packingInput(write bool) map[string]any {
	changes := object(map[string]any{
		"copy_ids":   packingIDs("One exact copy_id per missing name. New destination rows start unpacked.", travel.MaxPackingSelection),
		"pack_ids":   packingIDs("Destination item_id to mark packed.", travel.MaxPackingSelection),
		"unpack_ids": packingIDs("Destination item_id to mark unpacked.", travel.MaxPackingSelection),
	})
	changes["description"] = "One to twelve total changes. For a preview, include the comparison revision and omit section and offset."
	fields := map[string]any{
		"trip_id":     str("Destination trip ID from query in a travel space."),
		"source_ids":  packingIDs("One other trip ID in the destination's space. Omit to review the destination only.", travel.MaxPackingSources),
		"packed_only": map[string]any{"type": "boolean", "description": "Use only checked reference items. Default false. Destination items are never filtered."},
		"min_trips": map[string]any{"type": "integer", "minimum": 1, "maximum": travel.MaxPackingSources,
			"description": "Minimum distinct reference trips containing the exact name and category. Default one when using references."},
		"revision": str("Copy from trip_packing for the same trips and filters."),
		"changes":  changes,
	}
	if write {
		fields["preview"] = str("Preview of this exact ordered selection from trip_packing.")
		return object(fields, "trip_id", "changes", "revision", "preview")
	}
	fields["section"] = map[string]any{"type": "string", "enum": []string{"summary", "current", "unpacked", "duplicates", "missing", "present", "variants", "all"},
		"description": "Counts by default. Inspect current destination items, unchecked items, duplicate destination names or source suggestions."}
	fields["offset"] = offset()
	return object(fields, "trip_id")
}

type packingArgs struct {
	tripPage
	travel.PackingQuery
	Section string                 `json:"section"`
	Changes *travel.PackingChanges `json:"changes"`
	Preview string                 `json:"preview"`
}

type packingPage struct {
	travel.PackingReview
	Section string `json:"section"`
	Matches int    `json:"matches"`
	Next    int    `json:"next_offset,omitempty"`
}

func packingResponse(out any) (any, error) {
	data, err := json.Marshal(out)
	if err != nil || len(data) > 48<<10 {
		return nil, travel.ErrPackingLimit
	}
	return out, nil
}

func currentPackingSection(section string, item travel.PackingItem) bool {
	return section == "current" || section == "duplicates" && item.SameName > 1 || section == "unpacked" && !item.Checked
}

func referencePackingSection(section string, suggestion travel.PackingCandidate) bool {
	return section == "all" || section == "missing" && suggestion.CanCopy || section == "present" && !suggestion.CanCopy ||
		section == "variants" && suggestion.Variants > 1
}

func packingDetails(input packingArgs, report travel.PackingReview) (any, error) {
	if input.Section == "" {
		input.Section = "summary"
	}
	page := packingPage{PackingReview: report, Section: input.Section}
	page.Items, page.Candidates = nil, nil
	if input.Revision != "" && input.Revision != report.Revision {
		return nil, travel.ErrStale
	}
	if input.Offset%packingPageSize != 0 || input.Offset > 0 && input.Revision == "" {
		return nil, travel.ErrPage
	}
	switch input.Section {
	case "summary":
	case "current", "duplicates", "unpacked":
		for _, item := range report.Items {
			if !currentPackingSection(input.Section, item) {
				continue
			}
			if page.Matches >= input.Offset && len(page.Items) < packingPageSize {
				page.Items = append(page.Items, item)
			}
			page.Matches++
		}
	case "missing", "present", "variants", "all":
		for _, option := range report.Candidates {
			if !referencePackingSection(input.Section, option) {
				continue
			}
			if page.Matches >= input.Offset && len(page.Candidates) < packingPageSize {
				page.Candidates = append(page.Candidates, option)
			}
			page.Matches++
		}
	default:
		return nil, travel.ErrPage
	}
	if input.Offset > 0 && input.Offset >= page.Matches {
		return nil, travel.ErrPage
	}
	if end := input.Offset + packingPageSize; end < page.Matches {
		page.Next = end
	}
	return packingResponse(page)
}

func runPacking(b *kernel.Base, _ time.Time, raw json.RawMessage) (any, error) {
	var input packingArgs
	if !readToolArgs(raw, packingInput(false), &input) {
		return nil, travel.ErrPackingScope
	}
	t, err := tripFor(b, input.ID)
	if err != nil {
		return nil, err
	}
	if input.Changes != nil {
		var values map[string]json.RawMessage
		if json.Unmarshal(raw, &values) != nil || values["offset"] != nil || values["section"] != nil || input.Revision == "" {
			return nil, travel.ErrPackingChoice
		}
		proposal, err := t.PreviewPacking(input.PackingQuery, input.Revision, *input.Changes)
		if err != nil {
			return nil, err
		}
		return packingResponse(proposal)
	}
	report, err := t.Packing(input.PackingQuery)
	if err != nil {
		return nil, err
	}
	return packingDetails(input, report)
}

func runPackingApply(b *kernel.Base, now time.Time, raw json.RawMessage) (any, error) {
	var input packingArgs
	if !readToolArgs(raw, packingInput(true), &input) || input.Changes == nil {
		return nil, travel.ErrPackingChoice
	}
	t, err := tripFor(b, input.ID)
	if err != nil {
		return nil, err
	}
	return t.ApplyPacking(b, now, input.PackingQuery, input.Revision, *input.Changes, input.Preview)
}

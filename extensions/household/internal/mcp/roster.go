package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/household/internal/model"
	"github.com/nwverse/persona-extensions/extensions/household/internal/ops"
	"github.com/nwverse/persona-extensions/extensions/household/internal/rules"
)

func hasRoster(raw json.RawMessage) bool    { return hasSaveMode(raw, "roster") }
func hasStocktake(raw json.RawMessage) bool { return hasSaveMode(raw, "stocktake") }

func hasSaveMode(raw json.RawMessage, mode string) bool {
	if len(raw) > maxArgsBytes {
		return false
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for k := range fields {
		if strings.EqualFold(k, mode) {
			return true
		}
	}
	return false
}

type rosterInput struct {
	rules.RosterRequest
	Revision    string           `json:"revision"`
	Assignments []ops.Assignment `json:"assignments"`
}

func rosterPersonInput() map[string]any {
	return object(map[string]any{
		"name":          map[string]any{"type": "string", "minLength": 1, "maxLength": rules.MaxPersonName, "description": "Distinct short name as it should appear in Household."},
		"daily_minutes": map[string]any{"type": "integer", "minimum": 1, "maximum": rules.MaxDailyMinutes, "description": "Minutes this person can give to chores on a normal day."},
		"days_off":      map[string]any{"type": "array", "items": str("One local date as YYYY-MM-DD within the plan."), "maxItems": rules.MaxRosterDays, "uniqueItems": true, "description": "Optional dates with no available time."},
	}, "name", "daily_minutes")
}

func rosterChoiceInput() map[string]any {
	return object(map[string]any{
		"chore_id": str("Exact unassigned chore ID from the preview."),
		"person":   str("Matching suggested_owner from that preview."),
	}, "chore_id", "person")
}

func rosterSchema(write bool) map[string]any {
	fields := map[string]any{
		"days":   map[string]any{"type": "integer", "minimum": 1, "maximum": rules.MaxRosterDays, "description": "Plan from today through this many calendar days, inclusive."},
		"people": map[string]any{"type": "array", "items": rosterPersonInput(), "minItems": 1, "maxItems": rules.MaxPeople, "description": "People and availability supplied for this estimate. Use the same order when saving."},
	}
	if !write {
		schema := object(fields, "days", "people")
		schema["description"] = "Optional chore preview. Supply alone with a period and available people."
		return schema
	}
	fields["revision"] = str("Exact revision returned by the household_status roster preview.")
	fields["assignments"] = map[string]any{"type": "array", "items": rosterChoiceInput(), "minItems": 1, "maxItems": rules.MaxAssignments,
		"description": "Only the suggested chore and person pairs selected by the owner. Assignments persist until changed."}
	schema := object(fields, "days", "people", "revision", "assignments")
	schema["description"] = "Approved owner assignments only. Do not combine with individual record fields."
	return schema
}

// Validate every nested object before decoding and before looking up an
// idempotent write. Duplicate keys must never change an approved pairing.
func rosterField(key string, raw json.RawMessage) bool {
	if key == "days_off" {
		var days []json.RawMessage
		if json.Unmarshal(raw, &days) != nil || len(days) > rules.MaxRosterDays {
			return false
		}
		for _, item := range days {
			if bytes.Equal(item, []byte("null")) {
				return false
			}
			var date string
			if json.Unmarshal(item, &date) != nil {
				return false
			}
			if _, ok := model.ParseDay(date); !ok {
				return false
			}
		}
		return true
	}
	if key == "daily_minutes" {
		var minutes int
		return json.Unmarshal(raw, &minutes) == nil && minutes >= 1 && minutes <= rules.MaxDailyMinutes
	}
	var entries []json.RawMessage
	maxCount, schema := rules.MaxPeople, rosterPersonInput()
	if key == "assignments" {
		maxCount, schema = rules.MaxAssignments, rosterChoiceInput()
	}
	if json.Unmarshal(raw, &entries) != nil || len(entries) < 1 || len(entries) > maxCount {
		return false
	}
	for _, item := range entries {
		if !mealFields(item, schema) {
			return false
		}
	}
	return true
}

func parseRoster(raw json.RawMessage, write bool) (rosterInput, error) {
	var in rosterInput
	var envelope struct{ Roster json.RawMessage }
	if len(raw) > 24<<10 || !utf8.Valid(raw) || !mealFields(raw, object(map[string]any{"roster": rosterSchema(write)}, "roster")) || json.Unmarshal(raw, &envelope) != nil {
		return rosterInput{}, model.InvalidParams(model.MealProblem("invalid_roster"))
	}
	raw = envelope.Roster
	if len(raw) > 24<<10 || !utf8.Valid(raw) || !mealFields(raw, rosterSchema(write)) || json.Unmarshal(raw, &in) != nil {
		return rosterInput{}, model.InvalidParams(model.MealProblem("invalid_roster"))
	}
	return in, nil
}

func runRoster(e env, raw json.RawMessage) (any, error) {
	in, err := parseRoster(raw, false)
	if err != nil {
		return nil, err
	}
	return rules.PlanRoster(model.Load(space(e.b), e.loc), e.today(), in.RosterRequest)
}

func runAssign(e env, raw json.RawMessage) (any, error) {
	in, err := parseRoster(raw, true)
	if err != nil {
		return nil, err
	}
	return ops.AssignChores(e.b, in.RosterRequest, in.Revision, in.Assignments, e.now, e.loc)
}

func rosterSummary(locale string, result ops.AssignedRoster) (string, error) {
	lines := []string{model.MealText(locale, "roster_assign", "{count}", strconv.Itoa(len(result.Updated)), "{from}", string(result.From), "{through}", string(result.Through))}
	for _, row := range result.Updated {
		load := model.MealText(locale, "roster_load", "{times}", strconv.Itoa(row.Occurrences), "{minutes}", strconv.Itoa(row.Minutes))
		lines = append(lines, fmt.Sprintf("• %q → %q · %s", row.Chore, row.Person, load))
	}
	lines = append(lines, model.MealText(locale, "roster_persists"))
	return visibleApproval(strings.Join(lines, "\n"), "roster_long")
}

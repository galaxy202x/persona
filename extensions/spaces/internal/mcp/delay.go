package mcp

import (
	"encoding/json"
	"time"

	"github.com/nwverse/persona-extensions/extensions/spaces/internal/travel"
	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

type delayArgs struct {
	travel.DelayRequest
	TripID   string `json:"trip_id"`
	Revision string `json:"revision"`
	Preview  string `json:"preview"`
}

func delayInput(write bool) map[string]any {
	limit := object(map[string]any{
		"plan_id": str("Exact ID of a later timed activity the traveler permits moving."),
		"max_delay_minutes": map[string]any{"type": "integer", "minimum": 1, "maximum": travel.MaxDelayMinutes,
			"description": "Maximum elapsed minutes to move this activity later without changing its duration."},
	}, "plan_id", "max_delay_minutes")
	fields := map[string]any{
		"trip_id": tripID(),
		"plan_id": str("Exact timed plan whose end is delayed."),
		"delay_minutes": map[string]any{"type": "integer", "minimum": 1, "maximum": travel.MaxDelayMinutes,
			"description": "Delay in elapsed minutes."},
		"mode": map[string]any{"type": "string", "enum": []string{"arrival", "whole"},
			"description": "Arrival moves the end only and is the default. Whole moves both endpoints by the same amount."},
		"flexible": map[string]any{"type": "array", "minItems": 1, "maxItems": travel.MaxDelayStops, "items": limit,
			"description": "Only explicitly flexible later stops. Omit to hold every following plan fixed."},
	}
	if !write {
		return object(fields, "trip_id", "plan_id", "delay_minutes")
	}
	fields["revision"] = str("The exact trip revision from trip_delay.")
	fields["preview"] = str("The matching proposal from a complete, conflict-free trip_delay result.")
	return object(fields, "trip_id", "plan_id", "delay_minutes", "revision", "preview")
}

func runDelay(b *kernel.Base, _ time.Time, raw json.RawMessage) (any, error) {
	var args delayArgs
	if !readBoundedArgs(raw, delayInput(false), &args, 16<<10) {
		return nil, travel.ErrDelay
	}
	trip, err := tripFor(b, args.TripID)
	if err != nil {
		return nil, err
	}
	return trip.Delay(args.DelayRequest)
}

func runApplyDelay(b *kernel.Base, now time.Time, raw json.RawMessage) (any, error) {
	var args delayArgs
	if !readBoundedArgs(raw, delayInput(true), &args, 16<<10) {
		return nil, travel.ErrDelay
	}
	trip, err := tripFor(b, args.TripID)
	if err != nil {
		return nil, err
	}
	return trip.ApplyDelay(b, now, args.DelayRequest, args.Revision, args.Preview)
}

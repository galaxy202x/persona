package main

func forecastDefinition() tool {
	integer := func(low, high int, desc string) map[string]any {
		return map[string]any{"type": "integer", "minimum": low, "maximum": high, "description": desc}
	}
	return tool{
		Name:        forecastTool,
		Description: "Estimate upcoming flashcard workload and compare daily new-card caps over the same saved schedule. No cards, ratings, settings or reminders change. Distinguish the current queue from estimates. Explain the assumed session, time per answer and rating in the user's language. Each scenario reports totals. Only the selected cap includes daily detail. The best tested cap maximizes new starts among tested scenarios clearing each attended session. Later arrivals and days off can still leave work before midnight. Never promise actual recall or an optimal cap.",
		InputSchema: obj(nil, map[string]any{
			"days":               integer(1, forecastDays, "Calendar days from today in the hub's time zone. Default 7."),
			"minutes":            integer(1, 120, "Minutes available in each session. Today's budget is additional. Default 20."),
			"seconds_per_answer": integer(5, 180, "Assumed seconds for each attempt, including repeats. Default 30."),
			"session_time":       map[string]any{"type": "string", "pattern": "^([01][0-9]|2[0-3]):[0-5][0-9]$", "description": "Local HH:MM. Defaults to Study's reminder time. Today's session starts now if this time passed."},
			"days_off":           map[string]any{"type": "array", "items": map[string]any{"type": "string", "format": "date"}, "maxItems": forecastDays, "uniqueItems": true, "description": "Local YYYY-MM-DD dates within the forecast with no reviews."},
			"rating":             map[string]any{"type": "string", "enum": []string{"again", "hard", "good", "easy"}, "description": "Use this same hypothetical rating for every projected answer. Default good."},
			"new_per_day":        integer(0, 200, "Cap to show in daily detail. Defaults to the saved cap. Zero pauses new cards in this estimate."),
			"compare_limits":     map[string]any{"type": "array", "maxItems": maxComparisons, "items": integer(0, 200, "Alternative daily cap."), "uniqueItems": true, "description": "Up to three additional daily new-card caps. Zero and the saved cap are always compared."},
		}),
	}
}

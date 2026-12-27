package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"time"
)

const maxPrepareBodyBytes = 4096

var errInvalidSnapshot = errors.New("invalid briefing snapshot")

type snapshot struct {
	At                                                                  time.Time
	Report, Truncated, WaitingUnknown, Incomplete                       bool
	Waiting, Failed, Done, Accept, Later, Topics, Progress              int
	Decisions, Followups, Changes, Captures, Suggestions, Contributions int
	Day, Activity, Confirmations, LeaderUpdate, DirectionUpdate         bool
	DisabledAt                                                          *time.Time
	UndatedDisable                                                      bool
}

type plan struct {
	Summary                         []string
	Quiet, Checkpoint, FallbackOnly bool
	WaitingRows, AcceptRows         int
}

func prepare(facts snapshot) plan {
	const modelRows = 30
	waiting := max(facts.Waiting, 0)
	accept := max(facts.Accept, 0)
	result := plan{
		FallbackOnly: facts.Report,
		Checkpoint:   !facts.Report && !facts.Truncated,
		WaitingRows:  min(waiting, modelRows),
		AcceptRows:   min(accept, modelRows),
	}
	add := func(section string, total int) {
		if total > 0 {
			result.Summary = append(result.Summary, section)
		}
	}
	if !facts.WaitingUnknown {
		add("waiting", waiting)
	}
	add("failed", facts.Failed)
	add("done", facts.Done)
	add("accept", accept)
	add("later", facts.Later)
	add("topics", facts.Topics)
	if facts.Incomplete || facts.Truncated {
		result.Summary = append(result.Summary, "incomplete")
	}
	recentDisable := facts.UndatedDisable || (facts.DisabledAt != nil && !facts.DisabledAt.IsZero() && !facts.DisabledAt.Before(facts.At.Add(-12*time.Hour)))
	result.Quiet = !facts.Report && !facts.WaitingUnknown && len(result.Summary) == 0 &&
		facts.Progress <= 0 && facts.Decisions <= 0 && facts.Followups <= 0 && facts.Changes <= 0 &&
		facts.Captures <= 0 && facts.Suggestions <= 0 && facts.Contributions <= 0 && !facts.Day &&
		!facts.Activity && !facts.Confirmations && !facts.LeaderUpdate && !facts.DirectionUpdate && !recentDisable
	if len(result.Summary) == 0 {
		if facts.WaitingUnknown {
			result.Summary = []string{"waiting_unknown"}
		} else {
			result.Summary = []string{"none"}
		}
	}
	return result
}

// decodeSnapshot parses one strict JSON snapshot object from r with no trailing
// tokens, duplicate keys, case-folded keys, unknown fields, explicit null on
// non-nullable fields, negative counts, or zero timestamps.
func decodeSnapshot(r io.Reader) (snapshot, error) {
	var facts snapshot
	if r == nil {
		return facts, errInvalidSnapshot
	}
	decoder := json.NewDecoder(r)
	token, err := decoder.Token()
	if err != nil || token != json.Delim('{') {
		return facts, errInvalidSnapshot
	}
	seen := make(map[string]struct{}, 25)
	for decoder.More() {
		keyToken, err := decoder.Token()
		if err != nil {
			return facts, errInvalidSnapshot
		}
		key, ok := keyToken.(string)
		if !ok {
			return facts, errInvalidSnapshot
		}
		if _, dup := seen[key]; dup {
			return facts, errInvalidSnapshot
		}
		seen[key] = struct{}{}

		var raw json.RawMessage
		if err := decoder.Decode(&raw); err != nil {
			return facts, errInvalidSnapshot
		}
		trimmed := bytes.TrimSpace(raw)
		if key == "DisabledAt" {
			if bytes.Equal(trimmed, []byte("null")) {
				facts.DisabledAt = nil
				continue
			}
			var ts time.Time
			if err := json.Unmarshal(trimmed, &ts); err != nil || ts.IsZero() {
				return facts, errInvalidSnapshot
			}
			facts.DisabledAt = &ts
			continue
		}
		if bytes.Equal(trimmed, []byte("null")) {
			return facts, errInvalidSnapshot
		}
		if err := decodeSnapshotField(&facts, key, trimmed); err != nil {
			return facts, err
		}
	}
	endToken, err := decoder.Token()
	if err != nil || endToken != json.Delim('}') {
		return facts, errInvalidSnapshot
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return facts, errInvalidSnapshot
	}
	if facts.At.IsZero() {
		return facts, errInvalidSnapshot
	}
	return facts, nil
}

func decodeSnapshotField(facts *snapshot, key string, raw []byte) error {
	switch key {
	case "At":
		var ts time.Time
		if err := json.Unmarshal(raw, &ts); err != nil || ts.IsZero() {
			return errInvalidSnapshot
		}
		facts.At = ts
	case "Report":
		return decodeStrictBool(raw, &facts.Report)
	case "Truncated":
		return decodeStrictBool(raw, &facts.Truncated)
	case "WaitingUnknown":
		return decodeStrictBool(raw, &facts.WaitingUnknown)
	case "Incomplete":
		return decodeStrictBool(raw, &facts.Incomplete)
	case "Day":
		return decodeStrictBool(raw, &facts.Day)
	case "Activity":
		return decodeStrictBool(raw, &facts.Activity)
	case "Confirmations":
		return decodeStrictBool(raw, &facts.Confirmations)
	case "LeaderUpdate":
		return decodeStrictBool(raw, &facts.LeaderUpdate)
	case "DirectionUpdate":
		return decodeStrictBool(raw, &facts.DirectionUpdate)
	case "UndatedDisable":
		return decodeStrictBool(raw, &facts.UndatedDisable)
	case "Waiting":
		return decodeNonNegativeInt(raw, &facts.Waiting)
	case "Failed":
		return decodeNonNegativeInt(raw, &facts.Failed)
	case "Done":
		return decodeNonNegativeInt(raw, &facts.Done)
	case "Accept":
		return decodeNonNegativeInt(raw, &facts.Accept)
	case "Later":
		return decodeNonNegativeInt(raw, &facts.Later)
	case "Topics":
		return decodeNonNegativeInt(raw, &facts.Topics)
	case "Progress":
		return decodeNonNegativeInt(raw, &facts.Progress)
	case "Decisions":
		return decodeNonNegativeInt(raw, &facts.Decisions)
	case "Followups":
		return decodeNonNegativeInt(raw, &facts.Followups)
	case "Changes":
		return decodeNonNegativeInt(raw, &facts.Changes)
	case "Captures":
		return decodeNonNegativeInt(raw, &facts.Captures)
	case "Suggestions":
		return decodeNonNegativeInt(raw, &facts.Suggestions)
	case "Contributions":
		return decodeNonNegativeInt(raw, &facts.Contributions)
	default:
		return errInvalidSnapshot
	}
	return nil
}

func decodeStrictBool(raw []byte, dst *bool) error {
	var v bool
	if err := json.Unmarshal(raw, &v); err != nil {
		return errInvalidSnapshot
	}
	*dst = v
	return nil
}

func decodeNonNegativeInt(raw []byte, dst *int) error {
	var v int
	if err := json.Unmarshal(raw, &v); err != nil || v < 0 {
		return errInvalidSnapshot
	}
	*dst = v
	return nil
}

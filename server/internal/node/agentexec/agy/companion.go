package agy

import (
	"encoding/json"
	"errors"
	"fmt"
)

const companionSchema = "persona.agy-companion/v1"

// companionState is the Antigravity companion's adapter state: the instance it registers with on runtime.sock
// (runtime.hello's instance, which marks it the node's own companion) and what it was started with. The companion
// reconnects with that same instance once the next node listens; the next node expects it under that name.
type CompanionState = companionState

type companionState struct {
	Schema      string `json:"schema"`
	Instance    string `json:"instance"`
	Socket      string `json:"socket"`
	AgyBin      string `json:"agy_bin"`
	PackageHash string `json:"package_hash,omitempty"`
}

func (s companionState) Encode() ([]byte, error) {
	s.Schema = companionSchema
	return json.Marshal(s)
}

func DecodeCompanionState(blob []byte) (companionState, error) {
	var s companionState
	if err := json.Unmarshal(blob, &s); err != nil {
		return s, fmt.Errorf("companion state: %w", err)
	}
	if s.Schema != companionSchema {
		return s, fmt.Errorf("companion state schema %q", s.Schema)
	}
	if s.Instance == "" {
		return s, errors.New("companion state names no instance")
	}
	return s, nil
}

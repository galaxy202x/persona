package workspace

import "encoding/json"

// ContainsComposerFields checks a legacy creation request for fields reserved for composer mode.
func ContainsComposerFields(raw json.RawMessage) (bool, error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return false, err
	}
	_, found := HasComposerLegacyField(fields)
	return found, nil
}

// ComposerLegacyFields are the request fields the v2 worktree composer must
// reject: legacy branch/path creation is available only to old clients and
// terminal hosts, never through the composer contract.
var ComposerLegacyFields = []string{
	"name", "branch_override", "base_ref", "no_parent", "note",
	"sparse_preset_id", "source_id", "source_url",
}

// HasComposerLegacyField reports whether raw JSON object keys contain one of
// the legacy composer fields. The caller decodes the object first so duplicate
// or non-object payloads are handled by the request decoder.
func HasComposerLegacyField[T any](keys map[string]T) (string, bool) {
	for _, key := range ComposerLegacyFields {
		if _, present := keys[key]; present {
			return key, true
		}
	}
	return "", false
}

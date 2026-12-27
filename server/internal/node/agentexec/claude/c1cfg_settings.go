package claude

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
)

var utf8BOM = []byte{0xEF, 0xBB, 0xBF}

// decodeSettingsRaw parses settings.json bytes into a raw-message map, stripping an
// optional leading UTF-8 BOM and treating blank documents as an empty non-nil map.
// A JSON null document still decodes to a nil map so ReadSettingsRaw preserves its
// missing-vs-null distinction.
func decodeSettingsRaw(b []byte) (map[string]json.RawMessage, error) {
	raw := map[string]json.RawMessage{}
	trimmed := bytes.TrimSpace(bytes.TrimPrefix(b, utf8BOM))
	if len(trimmed) == 0 {
		return raw, nil
	}
	if err := json.Unmarshal(trimmed, &raw); err != nil {
		return nil, err
	}
	return raw, nil
}

// ReadSettingsRaw reads a Claude settings JSON object as typed raw JSON values.
// A missing or whitespace-only file yields an empty (non-nil) map so callers can
// distinguish "no file" from a file holding JSON null (which decodes to a nil map).
// A present but invalid document is returned as an error tagged with its path. The
// execution-domain payload ratchet keeps this package free of map[string]any,
// so values stay json.RawMessage; callers that need decoded values use
// RawSettingValue, and the node root adapts the map for its generic helpers.
func ReadSettingsRaw(path string) (map[string]json.RawMessage, error) {
	b, err := os.ReadFile(path)
	if err != nil && !os.IsNotExist(err) {
		return nil, err
	}
	raw, err := decodeSettingsRaw(b)
	if err != nil {
		return nil, fmt.Errorf("%s is not valid JSON: %w", path, err)
	}
	return raw, nil
}

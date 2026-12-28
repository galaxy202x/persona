package voice

import (
	"encoding/json"
	"net/http"
)

// ListRequest matches the extension/plugin discovery list requests the standby member can answer from
// its local running voice extensions.
func ListRequest(r *http.Request) (key string, ok bool) {
	if r == nil || r.Method != http.MethodGet {
		return "", false
	}
	switch r.URL.Path {
	case "/api/v1/extensions":
		return "extensions", true
	case "/api/v1/plugins":
		return "plugins", true
	default:
		return "", false
	}
}

// RunningItems filters an extension list document down to running kind=="voice" entries, returning the
// raw items and their ids. This is the single rule deciding what this member can serve locally; when voice
// is switched off or uninstalled the real manager list simply has no running voice entry.
func RunningItems(rawItems []json.RawMessage) (items []json.RawMessage, ids []string) {
	for _, raw := range rawItems {
		var meta struct {
			ID     string `json:"id"`
			Kind   string `json:"kind"`
			Status string `json:"status"`
		}
		if json.Unmarshal(raw, &meta) == nil &&
			meta.Kind == Kind && meta.Status == "running" && meta.ID != "" {
			items = append(items, raw)
			ids = append(ids, meta.ID)
		}
	}
	return items, ids
}

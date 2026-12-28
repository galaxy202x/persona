package record

import "strings"

// SpecificGuestKind returns the first trimmed non-empty guest kind that is not the generic "revoked" fallback.
func SpecificGuestKind(kinds ...string) string {
	for _, k := range kinds {
		k = strings.TrimSpace(k)
		if k != "" && k != "revoked" {
			return k
		}
	}
	return ""
}

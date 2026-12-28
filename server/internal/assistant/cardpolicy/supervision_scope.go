package cardpolicy

import "slices"

// The scopes of the setting for whose Agents' cards go to a supervisor first.
const (
	SupervisionOff        = "off"
	SupervisionMainOnly   = "main_only"
	SupervisionSupervised = "supervised"
	SupervisionAll        = "all"
)

// SupervisionScopes lists them in picker order.
func SupervisionScopes() []string {
	return []string{SupervisionOff, SupervisionMainOnly, SupervisionSupervised, SupervisionAll}
}

// SupervisionScope is the scope in force: an explicit valid one wins; otherwise the older switch "Agents' cards to me",
// when on, means "off", and an untouched profile has "main_only".
func SupervisionScope(scope string, toOwner *bool) string {
	switch {
	case slices.Contains(SupervisionScopes(), scope):
		return scope
	case toOwner != nil && *toOwner:
		return SupervisionOff
	}
	return SupervisionMainOnly
}

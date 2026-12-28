package agentexec

import "strings"

// LookupEvidence is the deterministic local evidence the unique family
// selector consumes before the cached probe runs. Every field is already
// verified by the node's own discovery; the selector itself never executes a
// launcher or trusts a display name beyond the closed family rules.
type LookupEvidence struct {
	// Name is the launcher row's name.
	Name string
	// Profile reports an Antigravity profile row (agyProfilePrefix).
	Profile bool
	// ManagedAgent is the managed row's declared agent (its type defaults to
	// claude when the declaration is empty).
	ManagedAgent string
	// RemoteAgent reports the built-in or advertised remote-agent row.
	RemoteAgent bool
	// RuntimeAgent is the family a connected runtime advertised for the name.
	RuntimeAgent string
}

// LookupFamily applies the fixed precedence of the local selection point:
// an agy profile, a managed row's type, the built-in remote-agent row, the
// plain claude name, then a runtime advertisement. It returns found=false when
// no local evidence names a family, leaving the cached probe to decide.
func LookupFamily(e LookupEvidence) (Family, bool) {
	var family string
	switch {
	case e.Profile:
		family = string(FamilyAgy)
	case e.ManagedAgent != "":
		family = e.ManagedAgent
	case e.RemoteAgent:
		// The built-in agy-remote-cli is no command a probe could find; it
		// must reach RunAgyModel's pane-only refusal rather than be run as Claude.
		family = string(FamilyAgy)
	case e.Name == string(FamilyClaude):
		family = string(FamilyClaude)
	case e.RuntimeAgent != "":
		family = e.RuntimeAgent
	}
	if strings.TrimSpace(family) == "" {
		return "", false
	}
	return Family(family), true
}

// ProbeFamily is the discovery half of the selector: the cached probe's agent,
// then the name rule's Cursor special case, then the Claude-compatible
// default for a shell name the probe could not classify.
func ProbeFamily(probeAgent, name string) Family {
	if probeAgent != "" {
		return Family(probeAgent)
	}
	if FamilyForName(name) == FamilyCursor {
		return FamilyCursor
	}
	return FamilyClaude
}

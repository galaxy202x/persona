package projection

// ProgressFromSession reports whether progress tagged with (pMachine, pSession) was reported by (machine, session).
func ProgressFromSession(pMachine, pSession, machine, session string) bool {
	return pMachine != "" && pSession != "" && pMachine == machine && pSession == session
}

// ProgressActiveForAgents reports whether progress tagged with (pMachine, pSession) belongs to an active
// (non-released, non-dismissed, non-failed-start) agent. Untagged progress and progress on a to-do with no
// active agents stay visible so system notices and post-completion summaries remain intact.
func ProgressActiveForAgents[T any](pMachine, pSession string, agents []T, active func(T) (machine, session string, ok bool)) bool {
	if pMachine == "" || pSession == "" {
		return true
	}
	hasActive := false
	for _, a := range agents {
		mid, sid, ok := active(a)
		if !ok {
			continue
		}
		hasActive = true
		if mid == pMachine && sid == pSession {
			return true
		}
	}
	return !hasActive
}

// ShouldClearProgressOnLink reports whether linking (linkedMachine, linkedSession) onto a to-do should clear
// existing in-memory progress tagged with (pMachine, pSession, pKind).
func ShouldClearProgressOnLink[T any](pMachine, pSession, pKind, doneKind, linkedMachine, linkedSession string, isSpawned bool, agents []T, active func(T) (machine, session string, ok bool)) bool {
	if pMachine == linkedMachine && pSession == linkedSession {
		return false
	}
	return !isSpawned || pKind == doneKind || !ProgressActiveForAgents(pMachine, pSession, agents, active)
}

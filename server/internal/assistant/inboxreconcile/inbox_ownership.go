package inboxreconcile

import "github.com/nwverse/persona/server/internal/assistantwire"

// ItemSessionOwnership classifies how one Inbox item relates to session sid on its machine.
func ItemSessionOwnership(
	id string, open bool,
	hasAgent bool, agentSession, agentMachine, agentState string, agentWake, agentLost bool,
	hasHandling bool, handlingSession, handlingMachine, handlingState string,
	handoffs []assistantwire.InboxHandoff,
	sid, ref string, sameMachine func(string) bool,
) (hasOpen, openLooking, openFailed, hasPendingHandoff, hasDetachedOrOld bool) {
	agentAttached := hasAgent && agentSession == sid && sameMachine(agentMachine)
	handlingAttached := (!hasAgent || (agentSession == "" && !agentLost)) && hasHandling && handlingSession == sid && sameMachine(handlingMachine)
	if open && (agentAttached || handlingAttached) {
		hasOpen = true
		if (hasHandling && handlingState == "looking") || (!hasHandling && hasAgent && agentState == "running") || (hasAgent && agentWake) {
			openLooking = true
		}
		if (hasHandling && handlingState == "failed") || (!hasHandling && hasAgent && agentState == "failed") {
			openFailed = true
		}
		return hasOpen, openLooking, openFailed, false, false
	}
	anyHandoff := false
	for _, ho := range handoffs {
		if ho.SessionID == sid && sameMachine(ho.MachineID) {
			anyHandoff = true
			if open && ho.PendingSuggestion {
				return false, false, false, true, false
			}
		}
	}
	if id == ref || anyHandoff || agentAttached || agentLost || (hasHandling && handlingSession == sid && sameMachine(handlingMachine)) {
		hasDetachedOrOld = true
	}
	return false, false, false, false, hasDetachedOrOld
}

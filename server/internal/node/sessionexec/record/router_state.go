package record

// PreserveRouterState latches any non-empty session profile (including unknown future profiles),
// custom prompt, preassigned session correlation, and start_op_id across state writes and merges
// so subsequent updates never clear isolation metadata.
func PreserveRouterState(profile, systemPrompt, preassigned, startOpID *string, oldProfile, oldPrompt, oldPreassigned, oldStartOpID string) {
	if oldProfile != "" {
		*profile = oldProfile
	}
	if *systemPrompt == "" && oldPrompt != "" {
		*systemPrompt = oldPrompt
	}
	if *preassigned == "" && oldPreassigned != "" {
		*preassigned = oldPreassigned
	}
	if *startOpID == "" && oldStartOpID != "" {
		*startOpID = oldStartOpID
	}
}

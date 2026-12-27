package supervisionpolicy

// OwnsTask says whether a to-do is conversation self's to answer for, by who created it or follows it up. Once a
// supervisor is assigned, only that supervisor owns it.
func OwnsTask(self, origin, supervisor, directionID, conversationID string, governsSpace bool) bool {
	if self == "" {
		return false
	}
	if supervisor != "" {
		return supervisor == self
	}
	return origin == self ||
		origin == "" && directionID == self ||
		origin == "" && directionID == "" && conversationID == self ||
		governsSpace
}

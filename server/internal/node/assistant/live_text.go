package assistant

// LiveTextOutdated reports whether text, which the process sender wants shown as its conversation's live text (""
// clears it), is no longer sender's to show: holder is the process the conversation runs now, and it is another one. The
// zero P is no holder, so the last process of a conversation always clears what it showed. While holder has shown
// nothing of its own yet, what is shown is still an earlier process's, and the clear of one goes out: nothing else
// would take a half-finished answer down before holder's first word.
func LiveTextOutdated[P comparable](holder, sender P, text string, hasShown func(P) bool) bool {
	var none P
	return holder != none && holder != sender && (text != "" || hasShown(holder))
}

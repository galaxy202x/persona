package prompts

// RelayResumed tells a conversation that was told that its messages wait at another (RelayRefused.Held) that they go in.
type RelayResumed struct{ ID, Title string }

func RenderRelayResumed(d RelayResumed) string { return render("assistant/relay_resumed", d) }

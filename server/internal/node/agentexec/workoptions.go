package agentexec

// WorkStartPolicy is the launcher-derived first-message and attachment policy
// for session.start.work. It describes what the selected family's own start
// path accepts; the node still gathers this launch's runtime, managed and
// probe facts and decides whether the launcher is callable.
type WorkStartPolicy struct {
	// PromptRequired means a non-empty first message is required to start.
	PromptRequired bool
	// InlinePrompt means the first message is passed inline (not via the
	// terminal's first-prompt channel).
	InlinePrompt bool
	// Attachments means this family accepts attachments on the first message.
	Attachments bool
}

// WorkStartPolicyFor returns the terminal/work policy for the selected family.
// promptOptional is the launcher row's own fact (a connected Codex runtime
// that can start with no first message); own marks a launcher the runtime
// itself owns. The terminal Codex path waits for its first message in its own
// box, so it never requires an inline prompt here.
func WorkStartPolicyFor(family Family, promptOptional, own bool, runtime bool) WorkStartPolicy {
	switch family {
	case FamilyCodex:
		if runtime {
			return WorkStartPolicy{
				PromptRequired: !own || !promptOptional,
				InlinePrompt:   true,
			}
		}
		return WorkStartPolicy{InlinePrompt: true}
	case FamilyClaude:
		if runtime {
			// A runtime-owned Claude launcher is driven over its connection,
			// never as a typed first prompt; the runtime path reports inline.
			return WorkStartPolicy{InlinePrompt: true}
		}
		return WorkStartPolicy{InlinePrompt: false, Attachments: true}
	default:
		// traex, omp and the other compatible terminal families keep the
		// inline-prompt restriction; the callability gate decides the rest.
		return WorkStartPolicy{InlinePrompt: true}
	}
}

// WorkStartSupported reports whether the selected family can start a work
// session through the terminal/host path. Codex needs a resolved Codex CLI;
// omp is accepted only on its exact launcher name. The closed set mirrors the
// families with a work-start implementation today.
func WorkStartSupported(family Family, name string, codexResolved bool) bool {
	switch family {
	case FamilyClaude, FamilyTraex:
		return true
	case FamilyCodex:
		return codexResolved
	case FamilyOmp:
		return name == string(FamilyOmp)
	default:
		return false
	}
}

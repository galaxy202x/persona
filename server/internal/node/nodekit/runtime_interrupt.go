package nodekit

import "strings"

func sanitizeCancelToken(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	var b strings.Builder
	b.Grow(min(len(s), 64))
	for i := 0; i < len(s) && b.Len() < 64; i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == ':' || c == '/' {
			b.WriteByte(c)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// ResolveCancelMeta returns sanitized cancel initiator source and reason strings, falling back to defaults.
func ResolveCancelMeta(defaultSource, defaultReason, source, reason string) (string, string) {
	s := sanitizeCancelToken(source)
	if s == "" {
		s = sanitizeCancelToken(defaultSource)
	}
	r := sanitizeCancelToken(reason)
	if r == "" {
		r = sanitizeCancelToken(defaultReason)
	}
	return s, r
}

// ApplyCancelMeta attaches non-empty sanitized cancel initiator source/reason metadata to a runtime RPC payload.
func ApplyCancelMeta(params map[string]any, source, reason string) {
	if s := sanitizeCancelToken(source); s != "" {
		params["source"] = s
	}
	if r := sanitizeCancelToken(reason); r != "" {
		params["reason"] = r
	}
}

// DefaultSourceReason returns sourceReason when non-empty, else {defaultSource, defaultReason}.
func DefaultSourceReason(sourceReason []string, defaultSource, defaultReason string) []string {
	if len(sourceReason) == 0 {
		return []string{defaultSource, defaultReason}
	}
	return sourceReason
}

// ResolveInterruptMeta returns sanitized source and reason strings for a runtime session.interrupt RPC.
func ResolveInterruptMeta(interactive bool, sourceReason ...string) (string, string) {
	defaultSource, defaultReason := "rpc_interrupt", "interrupt"
	if interactive {
		defaultSource, defaultReason = "user_interrupt", "interactive_stop"
	}
	var source, reason string
	if len(sourceReason) > 0 {
		source = sourceReason[0]
	}
	if len(sourceReason) > 1 {
		reason = sourceReason[1]
	}
	return ResolveCancelMeta(defaultSource, defaultReason, source, reason)
}

// InterruptParams are the parameters the node sends a runtime for session.interrupt. A person's Stop
// (interactive) may be acknowledged before the turn ends; programmatic callers omit the field and keep
// the runtime's full settle wait, as older runtimes read the field's absence. Optional source and reason
// strings identify the cancellation initiator for structured diagnostics without breaking older peers.
func InterruptParams(sessionID string, interactive bool, sourceReason ...string) map[string]any {
	params := map[string]any{"session_id": sessionID}
	if interactive {
		params["interactive"] = true
	}
	var source, reason string
	if len(sourceReason) > 0 {
		source = sourceReason[0]
	}
	if len(sourceReason) > 1 {
		reason = sourceReason[1]
	}
	ApplyCancelMeta(params, source, reason)
	return params
}

// InterruptAnswer is the node's answer to a runtime's session.interrupt: the runtime's error, a settled
// turn, or an acknowledged cancel that is still unwinding.
func InterruptAnswer(err error, settled bool) any {
	if err != nil {
		return nil
	}
	if settled {
		return map[string]any{"ok": true, "settled": true}
	}
	return map[string]any{"ok": true, "state": "cancelling"}
}

// CancelledTurnEnds reports whether a companion status ends a turn whose cancel was acknowledged.
// A working status still belongs to the unwinding turn; any other status says the turn is gone.
func CancelledTurnEnds(cancelled, workingOrBlocked bool) bool {
	return cancelled && !workingOrBlocked
}

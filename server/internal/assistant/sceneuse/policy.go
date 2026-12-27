package sceneuse

import "slices"

// TrackPolicy is how a track's information may be used, one switch a use: Usage's rules for the scenes the call sites
// ask about, summed up. Only this package makes one (Tables.PolicyOf, StrictPolicy); the zero TrackPolicy has every
// switch off, general information's. It is comparable. The switches are temporary: they give the call sites one place
// to read until each asks Usage for its own scene.
type TrackPolicy struct {
	redact             bool
	hideFromExtensions bool
	noKBWrite          bool
	confirmOutbound    bool
	denyMainRead       bool
}

// PolicyOf sums up Usage for information info as the switches the call sites read, each the rule of one scene: the
// lock screen redacts, a third-party extension without grants is denied, the knowledge base is denied, a hand-off is
// confirmed, and outside its track it is used only when on topic (which keeps the main chat's file tools out of its
// track's directory). A switch is on for its rule or any stricter one, so a track rule that tightens a scene past it
// (deny on the lock screen, say) never turns it off.
func (t Tables) PolicyOf(info InfoUse) TrackPolicy {
	return TrackPolicy{
		redact:             t.Usage(info, SceneLockScreen, Grant{}) >= UsageRedact,
		hideFromExtensions: t.Usage(info, SceneExtension, Grant{}) == UsageDeny,
		noKBWrite:          t.Usage(info, SceneKBWrite, Grant{}) == UsageDeny,
		confirmOutbound:    t.Usage(info, SceneHandOff, Grant{}) >= UsageConfirm,
		denyMainRead:       t.Usage(info, SceneElsewhere, Grant{}) >= UsageMinimal,
	}
}

// StrictPolicy turns every switch on: sensitive information's outside its track, the health space's.
func StrictPolicy() TrackPolicy {
	return TrackPolicy{redact: true, hideFromExtensions: true, noKBWrite: true, confirmOutbound: true, denyMainRead: true}
}

// Redacts: pushes, the lock screen, Lark and the plugin channels say only that there is news.
func (p TrackPolicy) Redacts() bool { return p.redact }

// HidesFromExtensions: an extension does not see the track's conversations, transcripts, cards, to-dos, feed or memory.
func (p TrackPolicy) HidesFromExtensions() bool { return p.hideFromExtensions }

// DeniesKBWrite: the track's conversations do not write the shared knowledge base.
func (p TrackPolicy) DeniesKBWrite() bool { return p.noKBWrite }

// ConfirmsOutbound: what the track hands outside it is confirmed on the phone each time, and a task plan it makes does
// not start on its own.
func (p TrackPolicy) ConfirmsOutbound() bool { return p.confirmOutbound }

// DeniesMainRead: the assistant's other conversations' Read and Edit are denied the track's directory.
func (p TrackPolicy) DeniesMainRead() bool { return p.denyMainRead }

// Strictness orders policies: the more switches on, the stricter.
func (p TrackPolicy) Strictness() int {
	n := 0
	for _, on := range []bool{p.redact, p.hideFromExtensions, p.noKBWrite, p.confirmOutbound, p.denyMainRead} {
		if on {
			n++
		}
	}
	return n
}

// BlocksTaskTransfer: a task of the track is not handed on. A relay to main must also respect tracks that forbid
// reading from main.
func (p TrackPolicy) BlocksTaskTransfer(toMain ...bool) bool {
	return p.confirmOutbound || p.redact || p.denyMainRead && slices.Contains(toMain, true)
}

// BlocksThread: nothing of the track is posted to a task's thread.
func (p TrackPolicy) BlocksThread() bool { return p.redact || p.confirmOutbound }

package meetingsession

import (
	"strings"

	"github.com/nwverse/persona/server/internal/domainkit/fail"
	"github.com/nwverse/persona/server/internal/domainkit/outcome"
)

// MeetingMachineID is a machine id as meetingsession knows it. The zero MeetingMachineID is no machine id; ParseMachineID never makes
// one.
type MeetingMachineID struct{ meetingMachineID string }

// ParseMachineID is the machine id raw names; empty text is invalid.
func ParseMachineID(raw string) (out outcome.Of[MeetingMachineID, Fail]) {
	if parts := machineIDRule(nil, raw); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(MeetingMachineID{meetingMachineID: raw})
}

// machineIDRule adds what is wrong with raw as a machine id to parts.
func machineIDRule(parts []fail.Invalid, raw string) []fail.Invalid {
	return wrong(parts, strings.TrimSpace(raw) != "", "meetingsession.machine.empty", "machine")
}

// Wire is the machine id as the wire carries it. Adapters only.
func (m MeetingMachineID) Wire() string { return m.meetingMachineID }

// MeetingSessionID is a session id as meetingsession knows it. The zero MeetingSessionID is no session id; ParseSessionID never makes
// one.
type MeetingSessionID struct{ meetingSessionID string }

// ParseSessionID is the session id raw names; empty text is invalid.
func ParseSessionID(raw string) (out outcome.Of[MeetingSessionID, Fail]) {
	if parts := sessionIDRule(nil, raw); len(parts) > 0 {
		return out.Err(invalidParts(parts))
	}
	return out.Ok(MeetingSessionID{meetingSessionID: raw})
}

// sessionIDRule adds what is wrong with raw as a session id to parts.
func sessionIDRule(parts []fail.Invalid, raw string) []fail.Invalid {
	return wrong(parts, strings.TrimSpace(raw) != "", "meetingsession.session.empty", "session")
}

// Wire is the session id as the wire carries it. Adapters only.
func (x MeetingSessionID) Wire() string { return x.meetingSessionID }

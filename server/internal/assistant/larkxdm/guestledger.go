// The larkx private-DM visitor's guest-ledger registration and lookup, sunk from the assistant root so the root
// package does not grow larkx-specific state. The root wires the one meeting-session ledger behind GuestLedger.
//
//persona:layer application
package larkxdm

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/meetingsessionwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// Channel is this visitor component's own channel contribution id. The manager
// root selects policies by the call's contribution and never reads this value.
const Channel = "larkx"

// GuestLedger is the narrow guest-record surface the DM component needs; the assistant root adapts its
// meetingsession service to it.
type GuestLedger interface {
	PutGuest(ctx context.Context, session string, rec meetingsessionwire.GuestRecord) error
	GuestTargetOf(ctx context.Context, machine, session string, kind meetingsessionwire.GuestKind) (string, bool, error)
	GuestRecord(ctx context.Context, session string) (meetingsessionwire.GuestRecord, bool, error)
}

// RegisterGuest records an isolated private-DM visitor before the node discovers its tools. An empty tool list gets
// the single reply tool.
func RegisterGuest(ctx context.Context, ledger GuestLedger, machine, id, key string, tools []string) error {
	if len(tools) == 0 {
		tools = []string{ReplyTool}
	}
	// A ledger failure says whose session could not be recorded and must reach the visitor as
	// ownership_unavailable rather than a generic start failure.
	return RecordsUnavailable(ledger.PutGuest(ctx, id, meetingsessionwire.GuestRecord{
		MachineID: wireids.MachineID(machine),
		Tools:     slices.Clone(tools),
		Kind:      meetingsessionwire.GuestKindLarkXDM,
		LarkxDM:   key,
	}))
}

// GuestKey returns the visitor sender/chat key for a session recorded as a larkx DM guest.
func GuestKey(ctx context.Context, ledger GuestLedger, machine, session string) (string, bool, error) {
	return ledger.GuestTargetOf(ctx, machine, session, meetingsessionwire.GuestKindLarkXDM)
}

// GuestEntryFromLedger projects one meeting-session guest record into the component's narrow entry. A missing or
// unreadable record yields ok=false, so callers fail closed.
func GuestEntryFromLedger(ctx context.Context, ledger GuestLedger, id string) (GuestSessionEntry, bool) {
	rec, ok, err := ledger.GuestRecord(ctx, id)
	if err != nil || !ok {
		return GuestSessionEntry{}, false
	}
	return NewGuestSessionEntry(string(rec.MachineID), string(rec.Kind), rec.LarkxDM,
		rec.RuntimeSession, rec.Tools), true
}

// GuestLookup adapts one ledger to the component's GuestSessionLookup; the root keeps no larkx-specific projection.
func GuestLookup(ctx context.Context, ledger GuestLedger) GuestSessionLookup {
	return func(id string) (GuestSessionEntry, bool) { return GuestEntryFromLedger(ctx, ledger, id) }
}

// KeyFor is the Service-bound lookup root call sites reach through s.guests.dm without a new import.
func (s *Service) KeyFor(ctx context.Context, ledger GuestLedger, machine, session string) (string, bool, error) {
	return GuestKey(ctx, ledger, machine, session)
}

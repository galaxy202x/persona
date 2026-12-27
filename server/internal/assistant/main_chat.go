package assistant

import (
	"context"
	"maps"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	"github.com/nwverse/persona/server/internal/assistant/conversation/mainchat"
	"github.com/nwverse/persona/server/internal/assistant/maincompact"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

// mainConversation is the owner of the main conversation (conversation/mainchat). The root gives it its providers.
func (s *Service) mainConversation() *mainchat.Chat {
	if c := s.main.Load(); c != nil {
		return c
	}
	h := mainChatHost{s}
	s.main.CompareAndSwap(nil, mainchat.New(s, h, h, h, h, h, h, s.models()))
	return s.main.Load()
}

// The settings store the selection and mainchat decides it. setMain and mainSelection are the only conversion, and setMain
// is the only writer of its fields (archguard's TestMainSelectionHasOneWriter).
func (v *Settings) setMain(to mainchat.Selection) {
	v.Main, v.MainMachineID, v.MainSelection, v.MainRotatedFrom = to.Main(), to.Machine(), to.Revision(), to.RotatedFrom()
	v.Former = nil
	for _, f := range to.Former() {
		v.Former = append(v.Former, FormerMain{MachineID: f.Machine(), SessionID: f.Session(), Until: f.Until()})
	}
}

func (v Settings) mainSelection() mainchat.Selection {
	former := make([]mainchat.Former, 0, len(v.Former))
	for _, f := range v.Former {
		former = append(former, mainchat.NewFormer(f.MachineID, f.SessionID, f.Until))
	}
	return mainchat.RestoreSelection(v.Main, v.MainMachineID, v.MainSelection, v.MainRotatedFrom, former)
}

func (v Settings) mainProfile() mainchat.Profile {
	idle := idleAutoRotateOf(v)
	return mainchat.NewProfile(v.mainSelection(), v.MachineID, v.Launcher,
		mainchat.NewRotationPolicy(idle.enabled, idle.minutes, idle.turns, idle.days), v.MainHandoffSkipsBackground)
}

// changeMain applies change to v; an error discards the whole edit.
func (v *Settings) changeMain(change mainchat.Change) error {
	to, err := change(v.mainProfile())
	v.setMain(to)
	return err
}

// mainChatHost is mainchat's settings, sessions, starter, activity, archive and work, each method one provider's.
type mainChatHost struct{ s *Service }

func (h mainChatHost) Profile(ctx context.Context) mainchat.Profile {
	return h.s.settings(ctx).mainProfile()
}

func (h mainChatHost) Saved(ctx context.Context) (mainchat.Profile, bool) {
	v, ok := h.s.savedSettings(ctx)
	return h.s.effective(ctx, v).mainProfile(), ok
}

func (h mainChatHost) Unread() error { return errAssistantSettingsUnread }

func (h mainChatHost) withDefaults(ctx context.Context, change mainchat.Change) func(*Settings) error {
	return func(v *Settings) error {
		*v = h.s.profileDefaults(ctx, *v)
		return v.changeMain(change)
	}
}

func (h mainChatHost) Commit(ctx context.Context, change mainchat.Change) error {
	_, err := h.s.updateSettings(ctx, h.withDefaults(ctx, change))
	return err
}

func (h mainChatHost) Amend(ctx context.Context, change mainchat.Change) error {
	_, err := h.s.updateSettings(ctx, func(v *Settings) error { return v.changeMain(change) })
	return err
}

// CommitArchived writes the profile, the archive and the rows beside in one transaction.
func (h mainChatHost) CommitArchived(ctx context.Context, change mainchat.Change, away mainchat.Former, beside map[string]any) error {
	_, err := h.s.updateSettingsSave(ctx, h.withDefaults(ctx, change), func(ctx context.Context, w settings.ProfileEdit, profile storedSettings) error {
		rows := maps.Clone(beside)
		rows[settingsKey] = profile
		return h.s.archive().SaveBeside(ctx, archive.NewEntry(away.Machine(), away.Session(), away.Until(), titleByUser), rows,
			func(rows map[string]any) error { return w.Put(ctx, rows) })
	})
	return err
}

func (h mainChatHost) Changed(ctx context.Context) { h.s.settingsChanged(ctx) }

func (h mainChatHost) Find(ctx context.Context, id, preferred string) (string, proto.Session, bool) {
	return h.s.findSession(ctx, id, preferred)
}

func (h mainChatHost) Row(ctx context.Context, machine, id string) (proto.Session, bool) {
	return h.s.readMainSession(ctx, machine, id)
}

func (h mainChatHost) Available(ctx context.Context, machine, id string) error {
	return h.s.conversationAvailable(ctx, machine, id)
}

func (h mainChatHost) HistoryKnown(ctx context.Context, machine, id string) bool {
	return h.s.historyKnown(ctx, machine, id)
}

func (h mainChatHost) ConfirmedMachine(ctx context.Context, sel mainchat.Selection, assistant string) string {
	return h.s.confirmedMainMachine(ctx, Settings{Main: sel.Main(), MainMachineID: sel.Machine(), MachineID: assistant})
}

func (h mainChatHost) ExternalScope(ctx context.Context, machine, id string) bool {
	return h.s.externalSessionScope(ctx, machine, id)
}

func (h mainChatHost) NewSessionID() string { return newGuestSessionID() }

func (h mainChatHost) StartConversationOn(ctx context.Context, p StartParams, main bool) (proto.Session, error) {
	return h.s.startConversationOn(ctx, p, main)
}

// mainRotationHold is the write guard's rotation as mainchat holds it.
type mainRotationHold struct {
	guard    *conversationWriteGuard
	rotation *conversationRotation
}

func (h mainRotationHold) Reserve() bool { return h.guard.reserveRotation(h.rotation) }
func (h mainRotationHold) End()          { h.guard.endRotation(h.rotation) }

func (h mainChatHost) Watch(id string) (mainchat.Reservation, bool) {
	rotation := h.s.conversationGuard.watchRotation(id)
	return mainRotationHold{&h.s.conversationGuard, rotation}, rotation != nil
}

func (h mainChatHost) Compaction(ref maincompact.Ref) (bool, time.Time, time.Time) {
	return h.s.mainAutoCompact.Activity(ref)
}

func (h mainChatHost) Queued(id string) int { return h.s.queuedFor(id) }

func (h mainChatHost) InMeetingTurn(machine, id string) bool {
	return h.s.meetingHooks().TurnNow(machine, id)
}

func (h mainChatHost) HasPendingInteraction(machine, id string) bool {
	return h.s.autoCompact().HasPendingInteraction(machine, id)
}

func (h mainChatHost) Rename(machine, id, title string) {
	h.s.titleSet(machine, id, title, titleByUser)
}

func (h mainChatHost) Archive(ctx context.Context, machine, id string) error {
	_, err := h.s.archive().Set(ctx, machine, id, true, titleByUser)
	return err
}

func (h mainChatHost) Archived(ctx context.Context, machine, id string) {
	h.s.archive().Archived(ctx, machine, id)
}

func (h mainChatHost) WithdrawCards(id string) { h.s.withdrawWaitingCards(id) }

func (h mainChatHost) TasksFollow(ctx context.Context, from, to string) {
	h.s.handOverMainTasks(ctx, from, to)
}

func (h mainChatHost) FormerTasksFollow(ctx context.Context) { h.s.handOverFormerMainTasks(ctx) }

func (h mainChatHost) GrantsMayFollow(ctx context.Context, from, to string) bool {
	return h.s.mainAlwaysCopyAllowed(ctx, from, to)
}

func (h mainChatHost) GrantsFollow(ctx context.Context, from, to string) {
	h.s.handOverMainAlways(ctx, from, to)
}

// mainRouteMachine is also used by old integrations when no confirmed binding
// exists yet. The execution summary never uses this default as evidence.
func (v Settings) mainRouteMachine() string {
	if v.MainMachineID != "" {
		return v.MainMachineID
	}
	return v.MachineID
}

// confirmedMainMachine upgrades an old binding using an exact assistant row.
// Never take the newly selected default device as proof that it owns Main.
func (s *Service) confirmedMainMachine(ctx context.Context, v Settings) string {
	if v.Main == "" {
		return ""
	}
	if v.MainMachineID != "" {
		if s.fleetOn() {
			if m, ok := s.fleetMachine(v.MainMachineID); ok {
				return m.ID
			}
		}
		return v.MainMachineID
	}
	runs := func(machine string) bool {
		c, ok := s.session(ctx, machine, v.Main)
		// Every id of the computer answers for a root: only the one it is registered under counts.
		return ok && c.Assistant && spaceOf(c) == "" && s.rootMachine(machine, v.Main) == machine
	}
	if runs(v.MachineID) {
		return v.MachineID
	}
	var found string
	for _, d := range s.devices(ctx) {
		if d.ID == v.MachineID {
			continue
		}
		if runs(d.ID) {
			if found != "" {
				return "" // multiple legacy copies; neither is a confirmed binding
			}
			found = d.ID
		}
	}
	return found
}

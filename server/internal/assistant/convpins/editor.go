package convpins

import (
	"context"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	"github.com/nwverse/persona/server/internal/assistant/logicalrow"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

var (
	ErrUnavailable = i18n.Err("http-status.unavailable")
	ErrMissing     = i18n.Err("http-status.not_found")
	ErrRole        = i18n.Err("assistant-conversations.pin_role")
	ErrFull        = i18n.Err("assistant-conversations.pin_limit")
	ErrDeleted     = i18n.Err("assistant-conversation_delete.deleted")
	ErrArchived    = i18n.Err("assistant-conversations.inactive_direction")
	ErrStale       = i18n.Err("assistant-conversations.pin_stale")
)

type deletion struct {
	Hidden  bool   `json:"hidden_segment,omitempty"`
	Machine string `json:"machine_id"`
	ID      string `json:"session_id"`
}

type evidence struct {
	archives    archive.Snapshot
	deleted     map[string]deletion
	sameMachine func(string, string) bool
}

func readEvidence(ctx context.Context, read func(context.Context, string, any) error, sameMachine func(string, string) bool) (evidence, error) {
	facts := evidence{sameMachine: sameMachine}
	var err error
	if facts.archives, err = archive.Read(ctx, read); err != nil {
		return facts, err
	}
	err = read(ctx, db.ConversationDeletionsKey, &facts.deleted)
	return facts, err
}

func (facts evidence) check(machine, id string) error {
	for _, row := range facts.deleted {
		if !row.Hidden && row.ID == id && (machine == "" || facts.sameMachine(row.Machine, machine)) {
			return ErrDeleted
		}
	}
	if facts.archives.Has(id) {
		return ErrArchived
	}
	return nil
}

func (facts evidence) visible(pins []assistantwire.ConversationPin) []assistantwire.ConversationPin {
	return slices.DeleteFunc(slices.Clone(pins), func(pin assistantwire.ConversationPin) bool {
		return facts.check(string(pin.MachineID), string(pin.ConversationID)) != nil
	})
}

func Project(ctx context.Context, store platform.Store, pins []assistantwire.ConversationPin, sameMachine func(string, string) bool) ([]assistantwire.ConversationPin, error) {
	if len(pins) == 0 {
		return nil, nil
	}
	if store == nil {
		return nil, ErrUnavailable
	}
	facts, err := readEvidence(ctx, func(ctx context.Context, key string, out any) error {
		_, err := store.Setting(ctx, key, out)
		return err
	}, sameMachine)
	if err != nil {
		return nil, err
	}
	return facts.visible(pins), nil
}

func CheckLeaders(ctx context.Context, write settings.ProfileEdit, ids []string, sameMachine func(string, string) bool, host func(string) string) error {
	facts, err := readEvidence(ctx, write.ReadGuarded, sameMachine)
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := facts.check(host(id), id); err != nil {
			return err
		}
	}
	return nil
}

// ApplyLeaders validates every leader in next against archive and deletion tombstones,
// updates leaders to next, clears AgentConversations placement for newly added leaders,
// and auto-pins each newly added conversation-backed leader once at the front (matching
// Promote: idempotent when already pinned, skips pre-existing leaders and outside
// directions, preserves pin state on leader removal, and never blocks at Limit).
func ApplyLeaders(
	ctx context.Context,
	write settings.ProfileEdit,
	pins *[]assistantwire.ConversationPin,
	placed *[]assistantwire.ConversationPlacement,
	leaders *[]string,
	next []string,
	sameMachine func(string, string) bool,
	host func(string) string,
) error {
	facts, err := readEvidence(ctx, write.ReadGuarded, sameMachine)
	if err != nil {
		return err
	}
	prev := *leaders
	type addedLeader struct {
		id, machine string
	}
	var added []addedLeader
	for _, id := range next {
		machine := strings.TrimSpace(host(id))
		if err := facts.check(machine, id); err != nil {
			return err
		}
		if !slices.Contains(prev, id) {
			added = append(added, addedLeader{id: id, machine: machine})
		}
	}
	if len(added) > 0 {
		var outside map[string]db.OutsideDirection
		if store, ok := write.Store().(interface {
			OutsideDirections(context.Context) (map[string]db.OutsideDirection, error)
		}); ok {
			outside, err = store.OutsideDirections(ctx)
			if err != nil {
				return err
			}
		}
		active := facts.visible(*pins)
		var prepended []assistantwire.ConversationPin
		for _, item := range added {
			if _, external := outside[item.id]; external {
				continue
			}
			if placed != nil {
				DropPlacement(placed, item.id)
			}
			if item.machine == "" || contains(active, item.id) || contains(prepended, item.id) || len(active)+len(prepended) >= Limit {
				continue
			}
			prepended = append(prepended, pinRef(item.id, item.machine))
		}
		if len(prepended) > 0 {
			*pins = slices.Concat(prepended, active)
		}
	}
	*leaders = slices.Clone(next)
	return nil
}

// Migrate appends existing direction chats in leader order. The manual limit
// applies only to new pins. Offline leads keep their recorded computer.
// Conversations already placed in a sidebar group stay in that single group slot
// rather than being auto-pinned during first-time migration.
func Migrate(ctx context.Context, write settings.ProfileEdit, pins *[]assistantwire.ConversationPin, leaders []string,
	sameMachine func(string, string) bool, fallback func(string) string, grouped ...func() (func(string) bool, error)) error {
	if len(leaders) == 0 {
		return nil
	}
	var shouldSkip func(string) bool
	if len(grouped) > 0 && grouped[0] != nil {
		var err error
		if shouldSkip, err = grouped[0](); err != nil {
			return err
		}
	}
	facts, err := readEvidence(ctx, write.ReadGuarded, sameMachine)
	if err != nil {
		return err
	}
	var directions map[string]struct {
		Machine string     `json:"machine_id"`
		EndedAt *time.Time `json:"ended_at"`
	}
	if err := write.ReadGuarded(ctx, settings.DirectionsKey, &directions); err != nil {
		return err
	}
	var outside map[string]db.OutsideDirection
	if store, ok := write.Store().(interface {
		OutsideDirections(context.Context) (map[string]db.OutsideDirection, error)
	}); ok {
		outside, err = store.OutsideDirections(ctx)
		if err != nil {
			return err
		}
	}
	next := slices.Clone(*pins)
	for _, id := range leaders {
		d := directions[id]
		if _, external := outside[id]; external || d.EndedAt != nil || contains(next, id) || (shouldSkip != nil && shouldSkip(id)) {
			continue
		}
		machine := d.Machine
		if machine == "" {
			machine = fallback(id)
		}
		if machine != "" && facts.check(machine, id) == nil {
			next = append(next, pinRef(id, machine))
		}
	}
	*pins = next
	return nil
}

func pinRef(id, machine string) assistantwire.ConversationPin {
	return assistantwire.ConversationPin{ConversationID: wireids.ConversationID(id), MachineID: wireids.MachineID(machine)}
}

// EndRecord marks an existing or new direction record as ended at now by the user.
func EndRecord(endedAt **time.Time, by *string, userBy string, now time.Time) {
	if *endedAt == nil {
		*endedAt = &now
	}
	*by = userBy
}

// DirectionLimitError returns the localized refusal when active directions reach maxLeaders.
func DirectionLimitError(maxLeaders int) error {
	return i18n.Err("assistant-conversations.direction_limit", i18n.Args{"max": maxLeaders})
}

type localizedSentinelError struct {
	sentinel error
	message  error
}

func (e localizedSentinelError) Error() string           { return e.message.Error() }
func (e localizedSentinelError) Text(l i18n.Lang) string { return i18n.Localize(e.message, l) }
func (e localizedSentinelError) Unwrap() []error         { return []error{e.sentinel, e.message} }

// WrapLocalized attaches a localized message to sentinel while preserving errors.Is(err, sentinel)
// and per-request i18n.Localize translation.
func WrapLocalized(sentinel, message error) error {
	return localizedSentinelError{sentinel: sentinel, message: message}
}

// Promote defaults a new direction to pinned. Repeated requests respect an
// explicit unpin, and a full list never prevents promotion.
func Promote(ctx context.Context, write settings.ProfileEdit, pins *[]assistantwire.ConversationPin, leaders *[]string,
	id, machine string, maxLeaders int, sameMachine func(string, string) bool) (bool, error) {
	facts, err := readEvidence(ctx, write.ReadGuarded, sameMachine)
	if err != nil {
		return false, err
	}
	if err := facts.check(machine, id); err != nil {
		return false, err
	}
	if slices.Contains(*leaders, id) {
		return false, nil
	}
	if len(*leaders) >= maxLeaders {
		return false, DirectionLimitError(maxLeaders)
	}
	*leaders = append(slices.Clone(*leaders), id)
	active := facts.visible(*pins)
	if !contains(active, id) && len(active) < Limit {
		*pins = slices.Insert(active, 0, pinRef(id, machine))
	}
	return true, nil
}

func Eligible(row proto.Session, manager, origin, ref string) bool {
	return row.Assistant && !row.IsDeleted() && !row.Archived && !row.IsAgentIntroduced() &&
		(row.Manager == "" || row.Manager == manager) && row.Space == "" &&
		origin != "aside" && origin != "subagent" && origin != "meeting" && origin != "weekly_review" && ref != assistantwire.PurposeOwnerWordsProgress
}

func Target(id, primary, owner string, machines []string, logical []db.LogicalConversation, sameMachine func(string, string) bool, lookup func(string) (proto.Session, bool)) (proto.Session, error) {
	rows := make(map[string]proto.Session)
	for _, machine := range machines {
		row, ok := lookup(machine)
		if !ok || !row.Assistant || row.SessionID != id || row.MachineID != "" && !sameMachine(row.MachineID, machine) {
			continue
		}
		row.MachineID = machine
		rows[machine] = row
	}
	for _, root := range logical {
		if root.Deleted && root.SessionID == id {
			delete(rows, root.MachineID)
		}
		for _, segment := range root.Segments {
			if segment.SessionID == id && root.SessionID != id {
				delete(rows, segment.MachineID)
			}
		}
	}
	lists := func(machine, _ string) bool { _, found := rows[machine]; return found }
	var target proto.Session
	for machine, row := range rows {
		if logicalrow.IsShadowedAssistant(machine, id, primary, func(string) string { return owner }, sameMachine, logical, lists) {
			continue
		}
		if target.MachineID != "" && !sameMachine(target.MachineID, machine) {
			return proto.Session{}, ErrUnavailable
		}
		target = row
	}
	if target.MachineID == "" {
		return target, ErrMissing
	}
	return target, nil
}

type Command struct {
	id                                string
	pin, convert, internal, endDelete bool
}

func Cleanup(id string) Command { return Command{id: id, internal: true} }

// EndDirectionForDelete builds an internal command that atomically ends an active conversation-backed direction
// and drops its pin during conversation deletion (outside directions are refused with ErrRole).
func EndDirectionForDelete(id string) Command {
	return Command{id: id, internal: true, endDelete: true}
}

func (cmd Command) IsInternal() bool { return cmd.internal }
func (cmd Command) IsPin() bool      { return cmd.pin && !cmd.convert && !cmd.internal }

func (cmd Command) Apply(ctx context.Context, write settings.ProfileEdit, pins *[]assistantwire.ConversationPin, leaders *[]string,
	main, background string, sameMachine func(string, string) bool, resolve func(string) (string, error)) (assistantwire.ConversationPinReceipt, error) {
	return cmd.ApplyTrackedWithLimit(ctx, write, pins, leaders, main, background, ResidentLimit, sameMachine, resolve, nil)
}

// ApplyTracked applies cmd and, when promoted is non-nil, records whether cmd newly added cmd.id to leaders.
func (cmd Command) ApplyTracked(ctx context.Context, write settings.ProfileEdit, pins *[]assistantwire.ConversationPin, leaders *[]string,
	main, background string, sameMachine func(string, string) bool, resolve func(string) (string, error), promoted *bool) (assistantwire.ConversationPinReceipt, error) {
	return cmd.ApplyTrackedWithLimit(ctx, write, pins, leaders, main, background, ResidentLimit, sameMachine, resolve, promoted)
}

// ApplyTrackedWithLimit applies cmd using maxLeaders as the resident leader capacity limit.
func (cmd Command) ApplyTrackedWithLimit(ctx context.Context, write settings.ProfileEdit, pins *[]assistantwire.ConversationPin, leaders *[]string,
	main, background string, maxLeaders int, sameMachine func(string, string) bool, resolve func(string) (string, error), promoted *bool) (assistantwire.ConversationPinReceipt, error) {
	if maxLeaders <= 0 {
		maxLeaders = ResidentLimit
	}
	if promoted != nil {
		*promoted = false
	}
	receipt := assistantwire.ConversationPinReceipt{ConversationID: wireids.ConversationID(cmd.id), Pinned: cmd.pin}
	if cmd.endDelete {
		outside := false
		if store, ok := write.Store().(interface {
			OutsideDirections(context.Context) (map[string]db.OutsideDirection, error)
		}); ok {
			rows, err := store.OutsideDirections(ctx)
			if err != nil {
				return receipt, ErrUnavailable
			}
			_, outside = rows[cmd.id]
		}
		ended, changed, err := DeleteEndDirection(leaders, pins, cmd.id, outside, ErrRole)
		receipt.Ended, receipt.Changed = ended, changed
		return receipt, err
	}
	if cmd.internal {
		receipt.Changed = DropPin(pins, cmd.id)
		return receipt, nil
	}
	if !settings.Conditional(write.Store()) {
		return receipt, ErrUnavailable
	}
	facts, err := readEvidence(ctx, write.ReadGuarded, sameMachine)
	if err != nil {
		return receipt, err
	}
	if err := facts.check("", cmd.id); err != nil && (cmd.pin || err != ErrArchived) {
		return receipt, err
	}
	if !cmd.pin {
		ended := false
		if slices.Contains(*leaders, cmd.id) {
			if store, ok := write.Store().(interface {
				OutsideDirections(context.Context) (map[string]db.OutsideDirection, error)
			}); ok {
				outside, err := store.OutsideDirections(ctx)
				if err != nil {
					return receipt, ErrUnavailable
				}
				if _, external := outside[cmd.id]; external {
					return receipt, ErrRole
				}
			}
			ended = End(leaders, cmd.id)
		}
		dropped := DropPin(pins, cmd.id)
		receipt.Changed = dropped || ended
		receipt.Ended = ended
		return receipt, nil
	}
	if cmd.id == main || cmd.id == background {
		return receipt, ErrRole
	}
	active := facts.visible(*pins)
	if contains(active, cmd.id) {
		if cmd.convert {
			// Legacy conversion still ends a pinned direction. A retry after it ended is a no-op.
			ended := End(leaders, cmd.id)
			receipt.Changed = ended
			receipt.Ended = ended
			return receipt, nil
		}
		// Unifying pin with resident leader: ensure an already-pinned eligible conversation is also in leaders.
		if !slices.Contains(*leaders, cmd.id) {
			if _, err := resolve(cmd.id); err != nil {
				return receipt, err
			}
			if len(*leaders) >= maxLeaders {
				return receipt, DirectionLimitError(maxLeaders)
			}
			*leaders = append(slices.Clone(*leaders), cmd.id)
			if promoted != nil {
				*promoted = true
			}
			receipt.Changed = true
		}
		return receipt, nil
	}
	if cmd.convert && !slices.Contains(*leaders, cmd.id) {
		return receipt, ErrStale
	}
	machine, err := resolve(cmd.id)
	if err != nil {
		return receipt, err
	}
	if len(active) >= Limit {
		return receipt, ErrFull
	}
	if cmd.convert {
		receipt.Ended = End(leaders, cmd.id)
	} else if !slices.Contains(*leaders, cmd.id) {
		if len(*leaders) >= maxLeaders {
			return receipt, DirectionLimitError(maxLeaders)
		}
		*leaders = append(slices.Clone(*leaders), cmd.id)
		if promoted != nil {
			*promoted = true
		}
	}
	*pins = slices.Insert(active, 0, pinRef(cmd.id, machine))
	receipt.Changed = true
	return receipt, nil
}

// HandsBackOnEnd reports whether this command's leader removal should hand active tasks back to the main conversation.
// Regular unpinning keeps open tasks supervised by the conversation under live side supervision; legacy end-and-pin
// and delete-with-end still hand tasks back.
func (cmd Command) HandsBackOnEnd() bool { return cmd.convert || cmd.endDelete }

// FinishPin completes a committed pin/unpin command: running promote when newly added to leaders,
// end (with handBack set only for legacy conversion / delete-with-end) when a leader ended, or publish otherwise.
func (cmd Command) FinishPin(
	receipt assistantwire.ConversationPinReceipt,
	promoted bool,
	promote func(string),
	end func(id string, handBack bool),
	settingsChanged func(),
	publish func(),
) {
	if promoted {
		promote(cmd.id)
	}
	if !receipt.Changed {
		return
	}
	if cmd.convert || receipt.Ended {
		end(cmd.id, cmd.HandsBackOnEnd())
	} else if !cmd.internal {
		if promoted {
			settingsChanged()
		} else {
			publish()
		}
	}
}

func (cmd Command) Finish(receipt assistantwire.ConversationPinReceipt, end func(string), publish func()) {
	if !receipt.Changed {
		return
	}
	if cmd.convert || receipt.Ended {
		end(cmd.id)
	} else if !cmd.internal {
		publish()
	}
}

func Save[T any](changed, migrated *bool) func(context.Context, settings.ProfileEdit, T) error {
	return func(ctx context.Context, write settings.ProfileEdit, record T) error {
		if *changed || *migrated {
			return write.Put(ctx, map[string]any{settings.ProfileKey: record})
		}
		return write.CheckGuards(ctx)
	}
}

// CheckDeleted is ErrDeleted for a conversation deleted from machine, by the deletions write reads guarded.
func CheckDeleted(ctx context.Context, write archive.Write, machine, id string, sameMachine func(string, string) bool) error {
	facts := evidence{sameMachine: sameMachine}
	if err := write.ReadGuarded(ctx, db.ConversationDeletionsKey, &facts.deleted); err != nil {
		return err
	}
	return facts.check(machine, id)
}

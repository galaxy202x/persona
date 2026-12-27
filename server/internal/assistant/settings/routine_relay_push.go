package settings

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/settingshape"
)

// PrepareFoldRoutineRelayReplies prepares a persona_settings update for assistant.fold_routine_relay_replies that
// writes both fold_routine_relay_replies and the internal routine_relay_push_quiet flag together (#37328).
func PrepareFoldRoutineRelayReplies[S any](
	ctx context.Context,
	raw json.RawMessage,
	current func(context.Context) bool,
	read func(S) any,
	fields func(*S) (foldRelay, pushQuiet **bool),
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
) (PreparedChange[S], error) {
	return PrepareBoolSetting[S](ctx, raw, current,
		"assistant.fold_routine_relay_replies is unchanged",
		BoolChangeCard("change_fold_routine_relay_replies"),
		read,
		func(v *S, on bool) {
			foldRelay, pushQuiet := fields(v)
			SetFoldRoutineRelayReplies(foldRelay, pushQuiet, on)
		},
		"assistant.fold_routine_relay_replies is %v for routine reports in the main conversation.",
		hasStore, save, changed,
	)
}

var errRoutineRelayPushQuietMigrated = errors.New("routine_relay_push_quiet already populated")

const routineRelayPushQuietMigrationAttempts = 4

// RoutineRelayPushQuietEffective reports whether routine completed relay replies in the main conversation skip
// ordinary finished notifications (#37328). It first requires fold_routine_relay_replies to be on so downgrading to an
// older server (which preserves unknown routine_relay_push_quiet via settingshape.Preserving), turning the toggle off,
// and upgrading again never silently suppresses notifications. (In the opposite downgrade direction—turning the toggle
// from off to on on an older server—re-upgrading keeps notifications active until the user toggles it once.)
// Once RoutineRelayPushQuiet is populated, push eligibility never reads MainBackgroundFolded; when nil (before startup
// migration completes), it falls back to the legacy coupled condition (main_background_folded nil or true).
func RoutineRelayPushQuietEffective(pushQuiet, foldRelay, mainBgFolded *bool) bool {
	if !BoolOn(foldRelay) {
		return false
	}
	if pushQuiet != nil {
		return *pushQuiet
	}
	return mainBgFolded == nil || *mainBgFolded
}

// SetFoldRoutineRelayReplies updates the user-facing fold_routine_relay_replies flag and synchronizes the internal
// routine_relay_push_quiet flag whenever the toggle's effective value changes. Same-value writes still record
// fold_routine_relay_replies without altering an already-migrated push preference.
func SetFoldRoutineRelayReplies(foldRelay, pushQuiet **bool, on bool) {
	changed := BoolOn(*foldRelay) != on
	*foldRelay = new(on)
	if changed {
		*pushQuiet = new(on)
	}
}

// MigrateRoutineRelayPushQuiet snapshots the legacy coupled push eligibility into RoutineRelayPushQuiet once on
// startup when the field is absent, using revision-checked settings.Update so concurrent edits are never overwritten.
// Caller holds the settings write lock.
func MigrateRoutineRelayPushQuiet[T any](
	ctx context.Context,
	cache *ProfileCache[settingshape.Preserving[T]],
	st platform.Store,
	withDigest func(settingshape.Preserving[T], *int) settingshape.Preserving[T],
	read func(T) (pushQuiet, foldRelay, mainBgFolded *bool),
	set func(*T, bool),
	unread error,
	logf func(string, ...any),
) {
	if st == nil {
		return
	}
	for range routineRelayPushQuietMigrationAttempts {
		_, _, err := Update(ctx, cache, st, withDigest,
			func(v *T, _ ProfileEdit, _ *ChangeSet) error {
				pushQuiet, foldRelay, mainBgFolded := read(*v)
				set(v, RoutineRelayPushQuietEffective(pushQuiet, foldRelay, mainBgFolded))
				return nil
			},
			func(v T) error {
				if pushQuiet, _, _ := read(v); pushQuiet != nil {
					return errRoutineRelayPushQuietMigrated
				}
				return nil
			},
			nil, nil, unread, logf,
		)
		if err == nil || errors.Is(err, errRoutineRelayPushQuietMigrated) {
			return
		}
		if errors.Is(err, ErrProfileConflict) {
			cache.Invalidate(nil)
			continue
		}
		logf("assistant: settings: migrating routine_relay_push_quiet: %v", err)
		return
	}
	logf("assistant: settings: migrating routine_relay_push_quiet: conflict persisted after %d attempts", routineRelayPushQuietMigrationAttempts)
}

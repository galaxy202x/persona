package settings

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"

	"github.com/nwverse/persona/server/internal/i18n"
)

// Automatic supervision mode values, in the settings page's order.
const (
	SupervisionModeAll      = "all"
	SupervisionModeOutcomes = "outcomes"
	SupervisionModeOff      = "off"
)

// MaxSupervisionBatchMinutes is the largest assistant.supervision_batch_minutes value.
const MaxSupervisionBatchMinutes = 1440

var SupervisionModes = []string{SupervisionModeAll, SupervisionModeOutcomes, SupervisionModeOff}

// SupervisionModeOf resolves the effective mode. Unset or unknown values fall
// back to the older boolean switch: false is off, otherwise all.
func SupervisionModeOf(mode string, messages *bool) string {
	if contains(SupervisionModes, mode) {
		return mode
	}
	if messages != nil && !*messages {
		return SupervisionModeOff
	}
	return SupervisionModeAll
}

// AutoSupervisionOf reports whether automatic supervision messages are on.
func AutoSupervisionOf(mode string, messages *bool) bool {
	return SupervisionModeOf(mode, messages) != SupervisionModeOff
}

// SupervisionModeValid reports whether mode is one of the supported values.
func SupervisionModeValid(mode string) bool {
	return contains(SupervisionModes, mode)
}

// SupervisionBatchMinutesOf validates the saved optional interval. Zero keeps
// the legacy shared gather and spacing behavior.
func SupervisionBatchMinutesOf(value *int) int {
	if value == nil || *value < 0 || *value > MaxSupervisionBatchMinutes {
		return 0
	}
	return *value
}

// PreparedReversible is the exact restore image of one setting change. The
// root package supplies typed profile accessors because this package must not
// import the root package.
type PreparedReversible[S any] struct {
	before      any
	after       any
	checkRaw    any
	rawBefore   json.RawMessage
	rawAfter    json.RawMessage
	rawCheck    json.RawMessage
	rawCurrent  func(S) json.RawMessage
	current     func(S) any
	assign      func(*S) error
	applied     string
	customSave  func(context.Context) (string, error)
	afterSave   func(context.Context)
	restoreArgs json.RawMessage
}

// PreparedChange is the package-independent result of validating a setting.
// A nil Apply means the setting was unchanged.
type PreparedChange[S any] struct {
	summary             string
	cardText            func(i18n.Lang) string
	apply               func(context.Context) (string, error)
	reversible          *PreparedReversible[S]
	applyChecksProposal bool
	layoutRestore       json.RawMessage
	stage               func(*BatchRows) error
}

// Summary returns the unchanged or applied summary.
func (c PreparedChange[S]) Summary() string { return c.summary }

// CardText returns the approval-card renderer.
func (c PreparedChange[S]) CardText() func(i18n.Lang) string { return c.cardText }

// ApplyFunc returns the apply closure, or nil when the setting is unchanged.
func (c PreparedChange[S]) ApplyFunc() func(context.Context) (string, error) { return c.apply }

// ReversibleImage returns the restore image.
func (c PreparedChange[S]) ReversibleImage() *PreparedReversible[S] { return c.reversible }

// ApplyChecksProposal reports whether Apply verifies its own prepared state and revision.
func (c PreparedChange[S]) ApplyChecksProposal() bool { return c.applyChecksProposal }

// LayoutRestore returns the optional revision-bound layout restore payload.
func (c PreparedChange[S]) LayoutRestore() json.RawMessage { return c.layoutRestore }

// StageFunc returns the optional batch staging callback.
func (c PreparedChange[S]) StageFunc() func(*BatchRows) error { return c.stage }

// Before returns the previous value.
func (r *PreparedReversible[S]) Before() any { return r.before }

// After returns the new value.
func (r *PreparedReversible[S]) After() any { return r.after }

// RawBefore returns the previous raw value.
func (r *PreparedReversible[S]) RawBefore() json.RawMessage { return r.rawBefore }

// RawAfter returns the new raw value.
func (r *PreparedReversible[S]) RawAfter() json.RawMessage { return r.rawAfter }

// RawCheck returns the raw current value used by the approval check.
func (r *PreparedReversible[S]) RawCheck() json.RawMessage { return r.rawCheck }

// RawCurrent returns the raw current-value reader.
func (r *PreparedReversible[S]) RawCurrent() func(S) json.RawMessage { return r.rawCurrent }

// Current returns the current-value reader.
func (r *PreparedReversible[S]) Current() func(S) any { return r.current }

// Assign returns the profile assignment closure.
func (r *PreparedReversible[S]) Assign() func(*S) error { return r.assign }

// Applied returns the applied confirmation text.
func (r *PreparedReversible[S]) Applied() string { return r.applied }

// CustomSave returns the optional custom save closure for an automatic edit.
func (r *PreparedReversible[S]) CustomSave() func(context.Context) (string, error) {
	return r.customSave
}

// AfterSave returns the post-save side effect.
func (r *PreparedReversible[S]) AfterSave() func(context.Context) { return r.afterSave }

// RestoreArgs returns extra restore tool arguments.
func (r *PreparedReversible[S]) RestoreArgs() json.RawMessage { return r.restoreArgs }

// HasRaw reports whether the image uses raw JSON values.
func (r *PreparedReversible[S]) HasRaw() bool { return len(r.rawBefore) > 0 }

// PrepareAutoSupervisionMode validates assistant.auto_supervision_mode and
// builds its card, apply and restore image.
func PrepareAutoSupervisionMode[S any](
	raw json.RawMessage,
	currentMode string,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
	current func(S) any,
	write func(*S, string, bool) error,
) (PreparedChange[S], error) {
	var mode string
	if err := json.Unmarshal(raw, &mode); err != nil || !SupervisionModeValid(mode) {
		return PreparedChange[S]{}, errors.New("value must be all, outcomes or off")
	}
	if mode == currentMode {
		return PreparedChange[S]{summary: "assistant.auto_supervision_mode is unchanged"}, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, errors.New("no database on this hub")
	}
	name := func(l i18n.Lang, m string) string {
		return i18n.T(l, "assistant-settings_tool.auto_supervision_mode_"+m)
	}
	on := mode != SupervisionModeOff
	applied := fmt.Sprintf("assistant.auto_supervision_mode is %s now (applied at once; what the new mode drops is withdrawn, nothing withdrawn is replayed).", mode)
	assign := func(v *S) error { return write(v, mode, on) }
	return PreparedChange[S]{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_auto_supervision_mode", i18n.Args{"before": name(l, currentMode), "after": name(l, mode)})
		},
		apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			return applied, nil
		},
		reversible: &PreparedReversible[S]{
			before:  currentMode,
			after:   mode,
			current: current,
			assign:  assign,
			applied: applied,
		},
	}, nil
}

// PrepareSupervisionBatchMinutes validates assistant.supervision_batch_minutes
// and builds its card, apply and restore image.
func PrepareSupervisionBatchMinutes[S any](
	raw json.RawMessage,
	before int,
	lang i18n.Lang,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
	afterSave func(context.Context),
	current func(S) any,
	write func(*S, int) error,
) (PreparedChange[S], error) {
	var input *int
	if err := json.Unmarshal(raw, &input); err != nil || input == nil || *input < 0 || *input > MaxSupervisionBatchMinutes {
		return PreparedChange[S]{}, i18n.Err("assistant-settings_tool.bad_supervision_batch_minutes")
	}
	value := *input
	if value == before {
		return PreparedChange[S]{summary: i18n.T(lang, "assistant-settings_tool.supervision_batch_minutes_unchanged")}, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, errors.New("no database on this hub")
	}
	savedMsg := i18n.T(lang, "assistant-settings_tool.supervision_batch_minutes_saved", i18n.Args{"value": value})
	assign := func(v *S) error { return write(v, value) }
	return PreparedChange[S]{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_supervision_batch_minutes", i18n.Args{"before": before, "after": value})
		},
		apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			if afterSave != nil {
				afterSave(ctx)
			}
			return savedMsg, nil
		},
		reversible: &PreparedReversible[S]{
			before:    before,
			after:     value,
			current:   current,
			assign:    assign,
			applied:   savedMsg,
			afterSave: afterSave,
		},
	}, nil
}

// PrepareAutoSupervisionMessages prepares the older boolean switch. A true
// value resolves to all; false resolves to off and withdraws waiting signals.
func PrepareAutoSupervisionMessages[S any](
	ctx context.Context,
	raw json.RawMessage,
	currentMode string,
	currentOn bool,
	currentPair func(S) any,
	write func(*S, bool) error,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
) (PreparedChange[S], error) {
	var on bool
	if err := json.Unmarshal(raw, &on); err != nil {
		return PreparedChange[S]{}, errors.New("value must be true or false")
	}
	if on == currentOn {
		return PreparedChange[S]{summary: "assistant.auto_supervision_messages is unchanged"}, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	applied := fmt.Sprintf("assistant.auto_supervision_messages is %v now (settingsChanged applies the switch at once; turning it off withdraws what waited, turning it on replays nothing).", on)
	assign := func(v *S) error { return write(v, on) }
	return PreparedChange[S]{
		cardText: func(l i18n.Lang) string {
			return i18n.T(l, "assistant-settings_tool.change_auto_supervision_messages", i18n.Args{
				"before": i18n.T(l, word[currentOn]), "after": i18n.T(l, word[on]),
			})
		},
		apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			return applied, nil
		},
		reversible: &PreparedReversible[S]{
			before:      currentOn,
			after:       on,
			current:     currentPair,
			assign:      assign,
			applied:     applied,
			restoreArgs: autoSupervisionRestoreArgs(currentMode),
		},
	}, nil
}

func autoSupervisionRestoreArgs(mode string) json.RawMessage {
	if mode != SupervisionModeOutcomes {
		return nil
	}
	raw, _ := json.Marshal(map[string]any{
		"action": "set", "key": "assistant.auto_supervision_mode", "value": mode,
	})
	return raw
}

// PrepareReversibleBoolSetting prepares the two legacy boolean settings that
// distinguish an explicit default from an unset pointer. The root supplies
// the administrator switch state and typed profile accessors.
func PrepareReversibleBoolSetting[S any](
	ctx context.Context,
	raw json.RawMessage,
	auto bool,
	defaultValue bool,
	current bool,
	beforeRaw json.RawMessage,
	unchanged string,
	card func(l i18n.Lang, before, after string) string,
	readRaw func(S) json.RawMessage,
	write func(*S, *bool) error,
	applied string,
	hasStore func() bool,
	save func(context.Context, func(*S) error) error,
	changed func(context.Context),
) (PreparedChange[S], error) {
	var next *bool
	if err := json.Unmarshal(raw, &next); err != nil {
		return PreparedChange[S]{}, errors.New("value must be true or false")
	}
	if next == nil && !auto {
		next = new(bool)
	}
	after := defaultValue
	if next != nil {
		after = *next
	}
	if auto {
		if bytes.Equal(beforeRaw, SettingJSON(next)) {
			return PreparedChange[S]{summary: unchanged}, nil
		}
	} else if after == current {
		return PreparedChange[S]{summary: unchanged}, nil
	}
	if !hasStore() {
		return PreparedChange[S]{}, errors.New("no database on this hub")
	}
	word := map[bool]string{true: "assistant-settings_tool.on", false: "assistant-settings_tool.off"}
	message := fmt.Sprintf(applied, after)
	assign := func(v *S) error { return write(v, next) }
	return PreparedChange[S]{
		cardText: func(l i18n.Lang) string {
			return card(l, i18n.T(l, word[current]), i18n.T(l, word[after]))
		},
		apply: func(ctx context.Context) (string, error) {
			if err := save(ctx, assign); err != nil {
				return "", err
			}
			changed(ctx)
			return message, nil
		},
		reversible: &PreparedReversible[S]{
			rawBefore: beforeRaw,
			rawAfter:  SettingJSON(next),
			rawCurrent: func(v S) json.RawMessage {
				return readRaw(v)
			},
			assign:  assign,
			applied: message,
		},
	}, nil
}

func contains(values []string, want string) bool {
	for _, value := range values {
		if value == want {
			return true
		}
	}
	return false
}

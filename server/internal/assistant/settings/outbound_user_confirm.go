package settings

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/i18n"
)

// OutboundUserConfirmKey keeps a card of its own for every message sent as the owner (via gated commands
// or message_send), also under autonomous orchestration. It is on until the owner turns it off (#40278).
const OutboundUserConfirmKey = "assistant.outbound_user_confirm"

// OutboundUserConfirm reports whether messages sent as the owner keep their card. Only a saved false turns that off:
// without a store, or with a value that cannot be read, the card stays.
func OutboundUserConfirm(ctx context.Context, st interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
}) bool {
	if st == nil {
		return true
	}
	var on *bool
	found, err := st.Setting(ctx, OutboundUserConfirmKey, &on)
	return err != nil || !found || on == nil || *on
}

// OutboundUserConfirmGet reads the value in effect, so an unreadable one shows as the true it counts as.
func OutboundUserConfirmGet(store func() platform.Store) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		return strconv.FormatBool(OutboundUserConfirm(ctx, store())), nil
	}
}

// OutboundUserConfirmSet prepares an owner-confirmed change to assistant.outbound_user_confirm.
func OutboundUserConfirmSet[C any](
	store func() platform.Store,
	adapt func(string, func(i18n.Lang) string, func(context.Context) (string, error), error) (C, error),
) func(context.Context, json.RawMessage) (C, error) {
	return func(ctx context.Context, raw json.RawMessage) (C, error) {
		var next *bool
		if json.Unmarshal(raw, &next) != nil || next == nil {
			return adapt("", nil, nil, errors.New(OutboundUserConfirmKey+" must be true or false"))
		}
		st := store()
		if st == nil {
			return adapt("", nil, nil, errors.New("no database on this hub"))
		}
		if OutboundUserConfirm(ctx, st) == *next {
			return adapt(OutboundUserConfirmKey+" is unchanged", nil, nil, nil)
		}
		text := "assistant-settings_tool.change_outbound_user_confirm_off"
		if *next {
			text = "assistant-settings_tool.change_outbound_user_confirm_on"
		}
		return adapt("", func(l i18n.Lang) string { return i18n.T(l, text) }, func(ctx context.Context) (string, error) {
			return strconv.FormatBool(*next), st.PutSetting(ctx, OutboundUserConfirmKey, *next)
		}, nil)
	}
}

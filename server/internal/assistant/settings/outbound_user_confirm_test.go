package settings

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/i18n"
)

func TestOutboundUserConfirmSetting(t *testing.T) {
	type change struct {
		summary string
		text    func(i18n.Lang) string
		apply   func(context.Context) (string, error)
	}
	adapt := func(summary string, text func(i18n.Lang) string, apply func(context.Context) (string, error), err error) (change, error) {
		return change{summary, text, apply}, err
	}
	st := &platformtest.MemStore{}
	store := func() platform.Store { return st }
	get, set := OutboundUserConfirmGet(store), OutboundUserConfirmSet(store, adapt)
	want := func(v string) {
		t.Helper()
		if got, err := get(t.Context()); err != nil || got != v {
			t.Fatalf("get = %q, %v; want %q", got, err, v)
		}
	}

	want("true")
	for _, bad := range []string{`null`, `"off"`, `0`, `{}`, ``} {
		if ch, err := set(t.Context(), json.RawMessage(bad)); err == nil || ch.apply != nil {
			t.Errorf("set %q = %+v, %v", bad, ch, err)
		}
	}
	if ch, err := set(t.Context(), json.RawMessage(`true`)); err != nil || ch.apply != nil || ch.summary == "" {
		t.Fatalf("the default again = %+v, %v", ch, err)
	}

	for _, next := range []string{"false", "true"} {
		before, _ := get(t.Context())
		ch, err := set(t.Context(), json.RawMessage(next))
		if err != nil || ch.apply == nil {
			t.Fatalf("set %s = %+v, %v", next, ch, err)
		}
		for _, l := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
			if text := ch.text(l); text == "" || strings.Contains(text, "assistant-settings_tool.") {
				t.Errorf("card text in %v = %q", l, text)
			}
		}
		want(before) // nothing is saved before the owner approves
		if got, err := ch.apply(t.Context()); err != nil || got != next {
			t.Fatalf("apply %s = %q, %v", next, got, err)
		}
		want(next)
	}

	none := OutboundUserConfirmSet(func() platform.Store { return nil }, adapt)
	if _, err := none(t.Context(), json.RawMessage(`false`)); err == nil {
		t.Fatal("saved without a store")
	}
	if got, err := OutboundUserConfirmGet(func() platform.Store { return nil })(t.Context()); err != nil || got != "true" {
		t.Fatalf("without a store = %q, %v", got, err)
	}
}

type brokenStore struct{ value string }

func (b brokenStore) Setting(_ context.Context, _ string, out any) (bool, error) {
	if b.value == "" {
		return false, errors.New("database is away")
	}
	return true, json.Unmarshal([]byte(b.value), out)
}

func TestOutboundUserConfirmFailsClosed(t *testing.T) {
	for value, want := range map[string]bool{"": true, `"off"`: true, `null`: true, `true`: true, `false`: false} {
		if got := OutboundUserConfirm(t.Context(), brokenStore{value}); got != want {
			t.Errorf("saved %q: confirm = %v, want %v", value, got, want)
		}
	}
	if !OutboundUserConfirm(t.Context(), nil) {
		t.Error("no store: want the card")
	}
}

func TestOutboundUserConfirmIsTheOwnersToChange(t *testing.T) {
	for _, action := range []string{"set", "reset"} {
		if got := SettingRiskTier(OutboundUserConfirmKey, action, false, true); got != Tier3HardRedLine {
			t.Errorf("%s: tier = %v", action, got)
		}
	}
	if ReversibleSettingAutoApproved(OutboundUserConfirmKey) || InternalFleetAutoApproved(OutboundUserConfirmKey) {
		t.Error("must never be approved automatically")
	}
}

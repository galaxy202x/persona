package models

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/callerror"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// relayedHost has the switched conversation a relayed message is for.
type relayedHost struct{ segmentHost }

func (h relayedHost) LogicalPickConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return h.conv, nil
}

// relayed relays a message to conversation "chat", which is switched to launcher; own is the launcher that was deleted. typed
// is what a message typed there would do to params. asked says how often it was asked.
func relayed(t *testing.T, launcher string, typed func(params map[string]any) error) (params map[string]any, asked int, err error) {
	t.Helper()
	c := afterRemoval{def: "claude"}.component(t)
	h := c.host.(segmentHost)
	h.conv = switchedLogicalConversation("server", "chat", launcher, "claude", "claude", launcher, "", "high")
	c.host = relayedHost{h}
	params = map[string]any{"text": "continue"}
	err = c.Relay(t.Context(), "server", "chat", "assistant", false, true, params,
		func(_ context.Context, machine, sid string, p map[string]any, _ i18n.Lang, supervisor, follows bool) (bool, error) {
			if machine != "server" || sid != "chat" || !supervisor || !follows {
				t.Errorf("asked for %s/%s, supervisor %v, follows %v", machine, sid, supervisor, follows)
			}
			asked++
			return true, typed(p)
		})
	return params, asked, err
}

// To a conversation whose launcher was deleted a message is relayed on what a typed one runs on, all of it; to any other as
// before, without asking.
func TestRelayAfterRemovalRunsOnWhatATypedMessageDoes(t *testing.T) {
	typed := func(p map[string]any) error {
		p["launcher"], p["model"], p["permission_mode"] = "gw-key", "m-default", "plan"
		return nil
	}
	if p, _, err := relayed(t, "own", typed); err != nil || p["text"] != "continue" || p["launcher"] != "gw-key" || p["model"] != "m-default" || p["permission_mode"] != "plan" {
		t.Errorf("relayed with %v (%v)", p, err)
	}
	if p, asked, err := relayed(t, "shell", typed); err != nil || asked != 0 || p["launcher"] != "shell" || p["effort"] != "high" {
		t.Errorf("shell is there: asked %d times, relayed with %v (%v)", asked, p, err)
	}
	same := func(p map[string]any) error { p["launcher"] = "own"; return nil }
	if p, asked, err := relayed(t, "own", same); err != nil || asked != 1 || p["permission_mode"] != nil {
		t.Errorf("a typed message runs on it all the same: relayed with %v (%v)", p, err)
	}
}

// What the owner has to choose first makes a relayed message wait as for any missing launcher: with that code, and certain
// not to have arrived. What can pass by itself is only not sent now.
func TestRelayAfterRemovalRefused(t *testing.T) {
	coded := func(code string) error {
		return &rpc.Error{Code: code, Message: code, Data: []byte(`{"delivered":"none"}`)}
	}
	for name, one := range map[string]struct {
		err  error
		code string // "" for one that is only not sent now
	}{
		"nothing takes its place":   {noSubstitute(i18n.Args{"launcher": "own", "machine": "server"}, true), proto.CodeLauncherMissing},
		"a pinned model is gone":    {coded(proto.CodeModelNotOffered), proto.CodeModelNotOffered},
		"a launcher sets its model": {i18n.Err("assistant-model_pick.err_locked", i18n.Args{"launcher": "shell"}), proto.CodeLauncherMissing},
		"the pin's launcher":        {coded(proto.CodeLauncherOutOfScope), proto.CodeLauncherOutOfScope},
		"an outdated computer":      {coded(proto.CodeNodeOutdated), proto.CodeNodeOutdated},
		"the picks can't be read":   {i18n.Err("assistant-model_pick.err_unreadable"), ""},
		"the model's limit":         {i18n.Err("assistant-start.model_quota_unavailable", i18n.Args{"model": "m"}), ""},
		"the conversation moves":    {coded(assistantwire.CodeConversationBusy), ""},
		"the computer reconnects":   {ReconnectingLauncherErrorOn("server", apierr.ErrReconnecting), ""},
		"the time ran out":          {context.DeadlineExceeded, ""},
	} {
		p, _, err := relayed(t, "own", func(p map[string]any) error { p["launcher"] = "half done"; return one.err })
		var refusal *rpc.Error
		switch {
		case err == nil || len(p) != 1:
			t.Errorf("%s: relayed with %v (%v)", name, p, err)
		case one.code == "":
			if !errors.Is(err, rpc.ErrNotSent) {
				t.Errorf("%s: %v, want it marked not sent", name, err)
			}
		case !errors.As(err, &refusal) || refusal.Code != one.code || callerror.Delivered(err) != "none" || errors.Is(err, rpc.ErrNotSent):
			t.Errorf("%s: %v, want %s", name, err, one.code)
		case one.code == proto.CodeLauncherMissing && !strings.Contains(string(refusal.Data), `"launcher":"own"`):
			t.Errorf("%s: the refusal does not name the deleted launcher: %s", name, refusal.Data)
		}
	}
}

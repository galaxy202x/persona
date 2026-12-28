package extmgr

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr/sourcechat"
	"github.com/nwverse/persona/server/internal/proto"
)

// Same-source /agent duplicate-send guard.
//
// The decision, anchor reading and fold normalization live in
// internal/extmgr/sourcechat (the extmgr root package is only allowed to
// shrink by the archguard ratchet). This file wires the root Store and the
// optional Postgres peer resolver and returns the model-facing error result.

const sourceGuardRefusalKey = sourcechat.RefusalKey

// sourceChatSendRefusal runs the shared guard and returns the effective call
// name/args after fold unwrapping and source-topic backfill.
func (h *Manager) sourceChatSendRefusal(ctx context.Context, by asker, name string, args json.RawMessage) (proto.ToolResult, bool, string, json.RawMessage) {
	if h.store == nil {
		return proto.ToolResult{}, false, name, args
	}
	resolvePeer := h.larkxPeerUser
	if resolvePeer == nil {
		if database, ok := h.store.(*db.DB); ok {
			resolvePeer = database.LarkxPeerUserForChat
		}
	}
	decision := sourcechat.NewGuard(h.store, resolvePeer).
		Check(ctx, by.session, name, args)
	if decision.Blocked() {
		return proto.TextResult(decision.Text(), true), true, decision.Name(), decision.Args()
	}
	return proto.ToolResult{}, false, decision.Name(), decision.Args()
}

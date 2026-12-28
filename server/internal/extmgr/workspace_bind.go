package extmgr

import (
	"context"
	"encoding/json"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/extmgr/guestdm"
	"github.com/nwverse/persona/server/internal/guestworkspace"
	"github.com/nwverse/persona/server/internal/proto"
)

func (h guestHost) WorkspaceConfigRaw() json.RawMessage {
	if h.h.extensions == nil || h.h.extensions.reg == nil {
		return nil
	}
	p := h.h.extensions.reg.Get(guestdm.WorkspaceProviderID)
	if p == nil {
		return nil
	}
	return h.h.extensions.reg.Config(p)
}

func (h *Manager) workspaceProvider(ctx context.Context) (offeredTool, bool) {
	if h.extensions == nil || h.extensions.reg == nil {
		return offeredTool{}, false
	}
	if p := h.extensions.reg.Snapshot(guestdm.WorkspaceProviderID); p == nil || !p.Record.Enabled {
		return offeredTool{}, false
	}
	t, ok := h.offered(ctx, guestdm.WorkspaceProviderTool, true)
	return t, ok && t.ext.Record.ID == guestdm.WorkspaceProviderID && t.item.Access == wire.MCPToolAccessRead
}

func (h guestHost) WorkspaceRevision(ctx context.Context) (string, bool) {
	provider, ok := h.h.workspaceProvider(ctx)
	if !ok {
		return "", false
	}
	channelRevision := ""
	if h.extension != nil && h.h.extensions != nil && h.h.extensions.reg != nil {
		if _, rev := h.h.extensions.reg.ConfigSnapshot(h.extension); rev != "" {
			channelRevision = rev
		}
	}
	revision := channelRevision + "/" + provider.ext.Record.UpdatedAt.UTC().Format(time.RFC3339Nano)
	return revision, true
}

func (h guestHost) InvokeWorkspaceRead(ctx context.Context, profile, tool string, q assistantwire.LarkxWorkspaceQuery) (string, error) {
	provider, ok := h.h.workspaceProvider(ctx)
	if !ok {
		return "", guestdm.ErrWorkspaceUnavailable
	}
	args, err := json.Marshal(struct {
		Profile string                            `json:"profile"`
		Tool    string                            `json:"tool"`
		Query   assistantwire.LarkxWorkspaceQuery `json:"query"`
	}{Profile: profile, Tool: tool, Query: q})
	if err != nil {
		return "", err
	}
	result := h.h.callMCPTool(ctx, asker{}, provider, args, false)
	content, reviewErr := guestworkspace.ProviderResult(result)
	if reviewErr != nil {
		return "", reviewErr
	}
	return content, nil
}

func (h guestHost) SendWorkspaceAnswer(ctx context.Context, chatID, requestID, text string) error {
	if h.channelID == "" {
		return guestdm.ErrWorkspaceUnavailable
	}
	_, err := h.h.channelSendPiece(ctx, h.channelID, channel.SendParams{
		Ref: "larkxdm:" + requestID, ReplyTo: requestID, Kind: "answer", Text: text,
	}, proto.ToneCardRef{})
	return err
}

func (h guestHost) NotifyWorkspaceRevoked(ctx context.Context) {
	cctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	_ = h.h.callAssistant(cctx, assistantwire.MethodLarkxWorkspaceRevoked, assistantwire.LarkxWorkspaceRevoke{}, nil)
}

var _ guestdm.WorkspaceHost = guestHost{}

package hub

import (
	"context"
	"errors"
	"maps"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/hub/push"
	"github.com/nwverse/persona/server/internal/hub/push/rules"
)

// Extension push grading layer helpers and read-only preview (docs/server/server.md "Push grading", issue #14380).
//
// The persisted singleton extension layer lives under hub_settings key hub.push_grading_layer
// (push_grading_store.go, push_grading_layer_lifecycle.go) and is resolved independently per
// manager through pushGradingEffectiveCache (push_grading_effective_cache.go):
//   - When no extension layer belongs to a push's manager, grading uses only the owner's settings.
//   - System alerts (pairing, computer joining) are never modified or held by base grading config or extension layers.
//   - Active owner attention modes (fragment, immersive, quiet) are never weakened by extension layers.
//   - Extension layer writes never read or write the owner's switch, cannot set enabled, and cannot
//     hold or silence P0.
//   - Removing the layer or disabling / uninstalling / dropping push.grading prunes hub.push_grading_layer,
//     invalidates the effective-config cache, and restores the owner's settings immediately.
//   - POST /api/v1/push/grading/preview evaluates the exact same pure decision function (evaluatePushGradingDecision)
//     as live applyPushGrading without sending, recording, or mutating any notification, dedup, intercept,
//     delivered-push, or layer state.

// previewPushGrading evaluates a notification against the owner's settings and
// the manager-scoped singleton extension layer without writing or mutating any
// push, intercept, delivered-push, dedup, or layer state. When draft is non-nil,
// it substitutes for any persisted layer for this evaluation only and is never
// stored; when dropLayer is true, any persisted layer is excluded for this
// evaluation only.
func (p *Pusher) previewPushGrading(
	ctx context.Context,
	policy pushPolicy,
	draft *pushGradingLayer,
	dropLayer bool,
) (pushGradingPreviewResponse, error) {
	now := time.Now()
	if p != nil && p.now != nil {
		now = p.now()
	}
	attn := assistantwire.Attention{Mode: assistantwire.AttentionNormal}
	if p != nil {
		attn = p.attentionNow()
	}
	attnMode := attn.Mode
	if attnMode == "" {
		attnMode = assistantwire.AttentionNormal
	}

	var snap pushGradingSnapshot
	var supported bool
	if p != nil {
		var err error
		snap, supported, err = p.loadPushGradingSnapshotCached(ctx)
		if err != nil {
			return pushGradingPreviewResponse{}, err
		}
	}
	cfg, baseCfg, layerSource, ownerEnabled := p.resolveEffectiveFromSnapshot(snap, supported, policy.manager, draft, dropLayer)

	var eval pushGradingEvaluation
	if p != nil {
		mgr := normalizeGradingManager(policy.manager)
		p.gradingMu.Lock()
		eval = evaluatePushGradingDecision(now, cfg, baseCfg, attn, p.gradingLastAlert[mgr], policy)
		p.gradingMu.Unlock()
	} else {
		eval = evaluatePushGradingDecision(now, cfg, baseCfg, attn, nil, policy)
	}

	return pushGradingPreviewResponse{
		Allow:              eval.Allow,
		Held:               !eval.Allow,
		Action:             eval.Action,
		Reason:             eval.Reason,
		LiveReason:         eval.LiveReason,
		Hush:               eval.Hush,
		InputLevel:         eval.InputLevel,
		EffectiveLevel:     eval.EffectiveLevel,
		Source:             eval.Source,
		OwnerEnabled:       ownerEnabled,
		EffectiveGrading:   attn.Active() || cfg.Enabled,
		AttentionMode:      attnMode,
		DedupWindowSeconds: int(cfg.DedupWindow.Seconds()),
		DedupHit:           eval.DedupHit,
		LayerSource:        layerSource,
		By:                 maps.Clone(cfg.By),
	}, nil
}

// The HTTP wire records keep their historical lowercase names for the hub's white-box tests. The aliases add no
// fields and no second representation.
type (
	pushDayStats                   = push.DayStats
	heldPushRecord                 = push.HeldPush
	pushGradingLayerView           = push.LayerView
	pushGradingLayerResponse       = push.LayerResponse
	pushGradingLayerDeleteResponse = push.LayerDeleteResponse
	pushGradingPreviewNotification = push.PreviewNotification
	pushGradingPreviewResponse     = push.PreviewResponse
)

const (
	pushGradingLayerBodyLimit = push.GradingLayerBodyLimit
	codeLayerOwnershipDenied  = push.CodeLayerOwnershipDenied
	codePushGradingLayerTaken = push.CodeLayerTaken
)

// pushGradingDeps binds hub/push's HTTP layer to the Pusher and Hub state. Route patterns, request validation,
// response shapes and error mapping live in the subpackage; this adapter only translates identities and host
// operations.
func (h *Hub) pushGradingDeps() push.GradingDeps {
	return push.GradingDeps{
		Principal: func(r *http.Request) push.Principal {
			p := principalOf(r.Context())
			return push.Principal{
				ExtensionToken: p.Role == roleExtension,
				FullCredential: isFullCredential(p),
				Extension:      p.Extension,
				Manager:        extensionManager(r),
			}
		},
		NamedManager:           namedManager,
		InterceptReaderAllowed: h.interceptReaderAllowed,

		GradingEnabled: func() bool { return h.push.pushGradingOn() },
		SetGrading:     h.setPushGrading,
		HeldPushes:     func(manager string) []push.HeldPush { return h.push.heldPushesView(manager, 0) },
		DailyStats:     func(since time.Time, manager string) []push.DayStats { return h.push.pushDailyStats(since, manager) },
		StatsNow:       func() time.Time { return h.push.now() },
		LayerNow:       h.pushGradingNow,
		MaxStatsAge:    heldPushMaxAge,

		OwnerStatus: h.pushGradingOwnerStatus,
		ReadLayer: func(ctx context.Context) (*push.Layer, error) {
			store := h.pushGradingLayerStore()
			if store == nil {
				return nil, errors.New("push grading storage is not available")
			}
			rctx, cancel := context.WithTimeout(ctx, h.pushGradingStoreTimeout())
			snapshot, err := readPushGradingSnapshot(rctx, store)
			cancel()
			if err != nil {
				return nil, err
			}
			return snapshot.Layer, nil
		},
		WriteLayer: func(ctx context.Context, layer push.Layer) (push.Layer, error) {
			var saved push.Layer
			err := h.withPushGradingLayerWrite(ctx, func(wctx context.Context, store Store) error {
				var writeErr error
				saved, writeErr = writePushGradingLayer(wctx, store, layer)
				return writeErr
			})
			return saved, err
		},
		DeleteLayer: func(ctx context.Context, manager, source string, revision int64) (bool, error) {
			var removed bool
			err := h.withPushGradingLayerWrite(ctx, func(wctx context.Context, store Store) error {
				var delErr error
				removed, delErr = deletePushGradingLayer(wctx, store, manager, source, revision)
				return delErr
			})
			return removed, err
		},
		ClearLayer: func(ctx context.Context, manager, source string) (bool, error) {
			var removed bool
			err := h.withPushGradingLayerWrite(ctx, func(wctx context.Context, store Store) error {
				var clearErr error
				removed, clearErr = clearPushGradingLayer(wctx, store, manager, source)
				return clearErr
			})
			return removed, err
		},
		InvalidateCache:  h.push.invalidatePushGradingCache,
		AssistantUpdated: h.assistantUpdated,
		RejectOtherManager: func(w http.ResponseWriter) {
			writeErrCode(w, http.StatusForbidden, codeOtherManager, errOtherManager)
		},
		OwnsRef: h.ownsRef,
		Preview: h.previewPushGradingHTTP,
	}
}

// normalizeGradingManager keeps the historical root name for lifecycle and manager-state callers.
func normalizeGradingManager(manager string) string { return rules.NormalizeManager(manager) }

func isFullCredential(p principal) bool {
	return p.Role == "" || p.Role == roleFull
}

// previewPushGradingHTTP translates the validated HTTP notification into the same pushPolicy live delivery uses.
// The evaluator itself is read-only.
func (h *Hub) previewPushGradingHTTP(ctx context.Context, in push.PreviewInput) (push.PreviewResponse, error) {
	n := in.Notification
	kind := n.Kind
	if kind == "" {
		kind = assistantwire.NotifyPush
	}
	derived := levelFor(kind, n.Level)
	if kind == kindAlert && n.Level == "" {
		derived = assistantwire.LevelP1
	}
	done := n.Done || kind == assistantwire.NotifyDone
	asked := true
	if n.Asked != nil {
		asked = *n.Asked
	}
	mainConv := kind == assistantwire.NotifyPush &&
		h.isMainForManager(in.Manager, n.MachineID, n.SessionID)
	policy := pushPolicy{
		kind:         kind,
		level:        derived,
		relatedKey:   n.RelatedKey,
		todoID:       n.TodoID,
		machineID:    n.MachineID,
		sessionID:    n.SessionID,
		title:        n.Title,
		body:         n.Body,
		manager:      in.Manager,
		extension:    n.Extension,
		depth:        n.Depth,
		track:        n.Track,
		done:         done,
		system:       n.System,
		unverifiedP0: n.UnverifiedP0,
		derivedLevel: n.Level == "",
		asked:        asked,
		mainConv:     mainConv,
		gateClass:    n.GateClass,
	}
	return h.push.previewPushGrading(ctx, policy, in.Draft, in.DropLayer)
}

// checkUniqueObjectKeys supplies the update-policy seam with the same strict JSON-object validation used by the
// grading routes.
func checkUniqueObjectKeys(raw []byte) error { return push.CheckUniqueObjectKeys(raw) }

package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/artifactrules"
	artifactapp "github.com/nwverse/persona/server/internal/hub/artifacts/app"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

// The owner-console response records live with the route registrar; these aliases keep the root's white-box tests
// on the identical wire types.
type artifactConfigResponse = artifactapp.ConfigResponse

type artifactListResponse = artifactapp.ListResponse

type artifactSingleResponse = artifactapp.SingleResponse

type artifactVersionsResponse = artifactapp.VersionsResponse

type artifactDraftListResponse = artifactapp.DraftListResponse

type artifactDraftDetailResponse = artifactapp.DraftDetailResponse

func (h *Hub) artifactRoutesDeps() artifactapp.Deps {
	return artifactapp.Deps{
		Admit:        h.admitArtifactHumanOrWriteErr,
		Err:          h.artifactErr,
		Origin:       h.artifactsOrigin,
		Limits:       h.artifactLimits,
		BundleLimits: artifactBundleLimits,
		Config: func() (mode, defaultNetwork string, defaultAllowDownloads bool) {
			var cfg *ArtifactsConfig
			if h.cfg != nil {
				cfg = h.cfg.Artifacts
			}
			return cfg.effectiveMode(), cfg.effectiveDefaultNetwork(), cfg != nil && cfg.DefaultAllowDownloads
		},
		Paused:       func() bool { return h.artifacts.paused.Load() },
		Options:      h.artifactDraftOptions,
		Presenter:    h.artifactPresenter,
		Blobs:        func() *artifactapp.Blobs { return &h.artifacts.blobs },
		OpenLink:     h.openArtifactLinkToken,
		PublicURL:    h.artifactPublicURL,
		StateUsage:   artifactapp.WithStateUsage,
		ClearViews:   func(artifactID string) { h.artifacts.views.Clear(artifactID) },
		DraftSettled: h.notifyArtifactDraftSettled,
	}
}

func (h *Hub) artifactErr(w http.ResponseWriter, r *http.Request, status int, code, key string) {
	w.Header().Set("Cache-Control", "no-store")
	writeErrCode(routeLanguageWriter{ResponseWriter: w, language: h.requestLang(r)}, status, code, i18n.Err(key))
}

// admitArtifactHumanOwner enforces live Postgres human-only interactive device admission
// for every owner artifact endpoint (no master token, no node/link, no manager/assistant,
// no extension, no watch/scoped/readonly/pair tokens, on both single-user and registered hubs).
func (h *Hub) admitArtifactHumanOwner(r *http.Request) (db.ArtifactHumanCaller, *db.DB, error) {
	if h.peerComponent().IsMember() || forwardedLocal(r) {
		return db.ArtifactHumanCaller{}, nil, db.ErrOwnerAdmission
	}
	p, ok := r.Context().Value(principalKey{}).(principal)
	if !ok || !p.registeredDevice || p.ID == "" || p.Role != roleFull || p.PairHash != "" || p.Extension != "" || p.Machine != "" {
		return db.ArtifactHumanCaller{}, nil, db.ErrOwnerAdmission
	}
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "Bearer ") || len(r.Header.Values("Authorization")) != 1 || r.URL.Query().Has("token") {
		return db.ArtifactHumanCaller{}, nil, db.ErrOwnerAdmission
	}
	rawTok := strings.TrimPrefix(auth, "Bearer ")
	if rawTok == "" {
		return db.ArtifactHumanCaller{}, nil, db.ErrOwnerAdmission
	}
	issuer := h.hubID()
	s, ok := h.artifactStore()
	if !ok || issuer == "" {
		return db.ArtifactHumanCaller{}, nil, errors.New("artifacts store unavailable")
	}
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	tokenHash := hashToken(rawTok)
	caller, err := s.AdmitArtifactHumanOwner(ctx, issuer, p.ID, tokenHash)
	if errors.Is(err, db.ErrArtifactOwnerEnrollmentRequired) {
		if enrollErr := h.enrollArtifactOwnerDevice(ctx, s, tokenHash); enrollErr != nil {
			return db.ArtifactHumanCaller{}, nil, enrollErr // unavailable, not "needs approval"
		}
		// Admit again whether or not this request bound the device: a concurrent first request from the same device
		// may have bound it first (enrollment then does nothing here), and the credential may have changed meanwhile.
		caller, err = s.AdmitArtifactHumanOwner(ctx, issuer, p.ID, tokenHash)
	}
	if err != nil {
		return db.ArtifactHumanCaller{}, nil, err
	}
	return caller, s, nil
}

// enrollArtifactOwnerDevice binds an interactive owner device that no owner has enrolled yet to the sole owner of a
// single-owner hub on its first owner artifact request (#27892), as its first share would (publicshare/sharing_site.go,
// enrollOnFirstShare): AutoEnrollArtifactOwnerDevice runs the same transaction, checks and audit, and never creates
// an owner. Hubs with two or more owners still need an administrator to approve each new device.
func (h *Hub) enrollArtifactOwnerDevice(ctx context.Context, s *db.DB, tokenHash string) error {
	res, err := s.AutoEnrollArtifactOwnerDevice(ctx, h.hubID(), tokenHash)
	if err != nil {
		h.logf("artifacts: owner device enrollment: %v", err)
		return err
	}
	if res != nil {
		h.logf("artifacts: device %s joined the hub's owner on its first published pages request (audited)", res.Binding.CredentialID)
	}
	return nil
}

func (h *Hub) admitArtifactHumanOrWriteErr(w http.ResponseWriter, r *http.Request) (db.ArtifactHumanCaller, *db.DB, bool) {
	caller, s, err := h.admitArtifactHumanOwner(r)
	if err != nil {
		h.writeArtifactAdmissionErr(w, r, err)
		return db.ArtifactHumanCaller{}, nil, false
	}
	return caller, s, true
}

// writeArtifactAdmissionErr answers a refused owner artifact request: an interactive device that still needs an
// owner's enrollment (on a hub with two or more owners, an administrator approves it) is told so in plain words;
// any other credential is not an owner device.
func (h *Hub) writeArtifactAdmissionErr(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, db.ErrArtifactOwnerEnrollmentRequired):
		h.artifactErr(w, r, http.StatusForbidden, "owner_enrollment_required", "artifacts.owner_enrollment_required")
	case errors.Is(err, db.ErrOwnerAdmission):
		h.artifactErr(w, r, http.StatusForbidden, "human_owner_required", "artifacts.human_owner_required")
	default:
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
	}
}

func (h *Hub) artifactPublicURL(rawToken string) string {
	origin := h.artifactsOrigin()
	if origin == "" || rawToken == "" {
		return ""
	}
	return origin + "/s/" + rawToken + "/"
}

func (h *Hub) artifactPreviewURL(rawToken string) string {
	origin := h.artifactsOrigin()
	if origin == "" || rawToken == "" {
		return ""
	}
	return origin + "/p/" + rawToken + "/"
}

func (h *Hub) resolveArtifactOriginDisplay(machineID, sessionID, storedMachineName, storedSessionTitle string) (string, string) {
	machineName := strings.TrimSpace(storedMachineName)
	sessionTitle := strings.TrimSpace(storedSessionTitle)
	if h == nil || machineID == "" {
		return machineName, sessionTitle
	}
	if m := h.localMachine(machineID); m != nil {
		if name := strings.TrimSpace(m.name()); name != "" {
			machineName = name
		}
		if sessionID != "" {
			if sess, ok := m.session(sessionID); ok {
				if title := strings.TrimSpace(sess.Title); title != "" {
					sessionTitle = title
				}
			}
		}
	}
	return machineName, sessionTitle
}

func (h *Hub) artifactPresenter() *artifactapp.Presenter {
	return artifactapp.NewPresenter(h.resolveArtifactOriginDisplay, h.openArtifactLinkToken, h.artifactPublicURL)
}

type artifactDTO = artifactapp.ArtifactDTO

type artifactDraftDTO = artifactapp.DraftDTO

func (h *Hub) notifyArtifactDraftSettled(draft db.PublishedArtifactDraft, status, artifactID string, version int, autoUpdate bool, url string, expiresAt *time.Time) {
	if draft.SourceManager == "" {
		return
	}
	var expTime time.Time
	if expiresAt != nil {
		expTime = *expiresAt
	}
	ev := assistantwire.ArtifactDraftSettledEvent{
		DraftID:        assistantwire.ArtifactDraftID(draft.DraftID),
		InteractionID:  wireids.InteractionID(draft.InteractionID),
		ConversationID: wireids.ConversationID(draft.SourceConversation),
		Status:         assistantwire.ArtifactDraftStatus(status),
		ArtifactID:     assistantwire.ArtifactID(artifactID),
		Version:        version,
		AutoUpdate:     autoUpdate,
		URL:            url,
		ExpiresAt:      expTime,
	}
	if memberHubID, memberMgrID, relayed := parseArtifactPeerManagerKey(draft.SourceManager); relayed {
		if draft.InteractionID != "" {
			h.clearRelayedArtifactCard(draft.SourceManager, draft.InteractionID, time.Time{})
		}
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = h.peerComponent().MeshCall(ctx, memberHubID, meshMethodArtifactsDraftSettled, meshArtifactDraftSettled{
				ManagerID: memberMgrID,
				Event:     ev,
			}, nil)
		}()
		return
	}
	_ = h.notifyBus(draft.SourceManager, assistantwire.EventArtifactDraftSettled, ev)
}

func (h *Hub) writeArtifactMutationErr(w http.ResponseWriter, r *http.Request, err error) {
	artifactapp.WriteMutationError(w, r, err, h.artifactErr)
}

type artifactInteractionResolveResponse struct {
	OK         bool   `json:"ok"`
	Status     string `json:"status"`
	DraftID    string `json:"draft_id"`
	ArtifactID string `json:"artifact_id,omitempty"`
	Version    int    `json:"version,omitempty"`
	AutoUpdate bool   `json:"auto_update,omitempty"`
	URL        string `json:"url,omitempty"`
}

// artifactInteractionGate intercepts POST /api/v1/interactions/{id}/resolve when id
// corresponds to a Hub-tracked web publishing confirmation card (IxQuestion).
//
// This allows iPhone (with zero iOS changes) and Web to confirm or decline a draft
// using the standard question card while enforcing strictly human-only interactive
// device credentials, owner-subject isolation, and draft revision + content_sha256
// verification directly on the center Hub (zero bus publish RPC).
//
// Returns handled=true if this function has already written the HTTP response.
func (h *Hub) artifactInteractionGate(w http.ResponseWriter, r *http.Request, interactionID string, res proto.Resolution) bool {
	if interactionID == "" {
		return false
	}
	s, ok := h.artifactStore()
	if !ok || h.hubID() == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	draft, err := s.GetPendingArtifactDraftByInteraction(ctx, h.hubID(), interactionID)
	if errors.Is(err, db.ErrArtifactNotFound) {
		return h.artifactStateInteractionGate(w, r, interactionID, res)
	}
	if err != nil {
		h.artifactErr(w, r, http.StatusServiceUnavailable, "unavailable", "artifacts.unavailable")
		return true
	}

	caller, _, admitErr := h.admitArtifactHumanOwner(r)
	if admitErr != nil {
		h.writeArtifactAdmissionErr(w, r, admitErr)
		return true
	}
	if caller.OwnerSubject != draft.OwnerSubject {
		h.artifactErr(w, r, http.StatusForbidden, "human_owner_required", "artifacts.human_owner_required")
		return true
	}

	var binding db.ArtifactInteractionBinding
	if err := json.Unmarshal(draft.InteractionBindingJSON, &binding); err != nil ||
		binding.Revision != draft.Revision || binding.ContentSHA256 != draft.ContentSHA256 {
		h.artifactErr(w, r, http.StatusConflict, "draft_changed", "artifacts.draft_changed")
		return true
	}

	// Determine owner's explicit choice from the IxQuestion resolution.
	var action string // "publish" | "publish_auto" | "decline"
	if res.Cancel || res.Dismiss {
		action = "decline"
	} else if len(res.Answers) == 1 {
		var chosen string
		for q, a := range res.Answers {
			if binding.QuestionText == "" || q == binding.QuestionText {
				chosen = a
			}
		}
		switch {
		case chosen != "" && chosen == binding.PublishLabel:
			action = "publish"
		case chosen != "" && binding.PublishAutoLabel != "" && chosen == binding.PublishAutoLabel:
			action = "publish_auto"
		case chosen != "" && chosen == binding.DeclineLabel:
			action = "decline"
		}
	}
	if action == "" {
		h.artifactErr(w, r, http.StatusBadRequest, "invalid_request", "artifacts.invalid_request")
		return true
	}

	now := time.Now().UTC()
	var settledStatus, artifactID, publishedURL string
	var publishedVer int
	var autoUpdate bool
	var expiresAt *time.Time

	if action == "decline" {
		updated, err := s.DeclineArtifactDraftForOwner(ctx, caller.Issuer, caller.OwnerSubject, draft.DraftID, binding.Revision, caller.CredentialID, now)
		if err != nil {
			h.writeArtifactMutationErr(w, r, err)
			return true
		}
		settledStatus = updated.Status
	} else {
		if h.artifactsOrigin() == "" {
			h.artifactErr(w, r, http.StatusConflict, "disabled", "artifacts.disabled")
			return true
		}
		var exp *time.Time
		var expSet bool
		if draft.TargetArtifactID != "" && draft.SuggestedExpiryDays == assistantwire.ArtifactExpiryKeepCurrent {
			// Preserve the target page's current expiry when the update draft did not request a change.
		} else {
			parsed, valid := artifactrules.ParseExpiryDays(draft.SuggestedExpiryDays, now)
			if !valid {
				if draft.TargetArtifactID == "" {
					parsed, _ = artifactrules.ParseExpiryDays(7, now)
					exp = parsed
					expSet = true
				}
			} else {
				exp = parsed
				expSet = true
			}
		}
		rawTok, tokHash, err := newArtifactToken()
		if err != nil {
			h.artifactErr(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
			return true
		}
		sealed, err := h.sealArtifactLinkToken(rawTok)
		if err != nil {
			h.artifactErr(w, r, http.StatusInternalServerError, "unavailable", "artifacts.unavailable")
			return true
		}
		limits := h.artifactLimits()
		art, err := s.PublishArtifactDraft(ctx, db.ArtifactPublishInput{
			DraftID:          draft.DraftID,
			Issuer:           caller.Issuer,
			OwnerSubject:     caller.OwnerSubject,
			ExpectedRevision: binding.Revision,
			ContentSHA256:    binding.ContentSHA256,
			TokenHash:        tokHash,
			TokenSealed:      sealed,
			ExpiresAt:        exp,
			ExpiresAtSet:     expSet,
			AutoUpdate:       action == "publish_auto",
			ByActor:          caller.CredentialID,
			ByCredentialID:   caller.CredentialID,
			MaxActivePerUser: limits.MaxActivePerOwner,
			MaxVersions:      limits.MaxVersionsPerSite,
			Now:              now,
		})
		if err != nil {
			h.writeArtifactMutationErr(w, r, err)
			return true
		}
		settledStatus = "published"
		artifactID = art.ArtifactID
		publishedVer = art.CurrentVersion
		autoUpdate = art.AutoUpdateEnabled
		expiresAt = art.ExpiresAt
		if draft.TargetArtifactID == "" {
			publishedURL = h.artifactPublicURL(rawTok)
		} else if tok, err := h.openArtifactLinkToken(art.TokenSealed); err == nil {
			publishedURL = h.artifactPublicURL(tok)
		}
	}

	h.notifyArtifactDraftSettled(draft, settledStatus, artifactID, publishedVer, autoUpdate, publishedURL, expiresAt)

	// If the interaction is currently tracked in fleetCache and its manager is online,
	// let fleet_link.go forward the resolution so the waiting question card resolves cleanly.
	_, pending := h.pendingInteraction(interactionID)
	if pending && draft.SourceManager != "" && h.busConnOf(draft.SourceManager) != nil {
		return false
	}
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, artifactInteractionResolveResponse{
		OK:         true,
		Status:     settledStatus,
		DraftID:    draft.DraftID,
		ArtifactID: artifactID,
		Version:    publishedVer,
		AutoUpdate: autoUpdate,
		URL:        publishedURL,
	})
	return true
}

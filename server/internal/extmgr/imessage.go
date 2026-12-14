package extmgr

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extmgr/imessageport"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/imessagewire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Messages (modules/imessage, docs/plans/plan-connectors.md "5"): the app reads one Mac's Messages through that Mac's node;
// the hub passes the pages along and keeps none of them. With "Hand to Persona" on (the user's switch, on by default,
// imessageAIKey) the real conversations also go to the knowledge base, the inbox and the assistant's tools
// (modules/imessage/persona.go). No number or message is logged (only the connector, the Mac and the kind of failure).

// imessageAIKey is the settings key of "Hand to Persona": absent means on.
const imessageAIKey = "imessage.ai"

// errNoIMessageModule: this build has no iMessage module (imessageport), so there is no Messages connector to make.
var errNoIMessageModule = errors.New("this build has no iMessage module")

// newIMessageRemote builds the module's Messages Remote for cfg without registering it in the registry. It applies
// the "Hand to Persona" choice and the archive fence exactly as addIMessage did; callers that need an atomic
// hand-off (the package -> built-in rollback) register it through Registry.Replace instead of Add.
func (h *Manager) newIMessageRemote(cfg imessagewire.Config) (imessagewire.Remote, error) {
	newRemote := imessageport.Factory(h.modules())
	if newRemote == nil {
		return nil, errNoIMessageModule
	}
	c := newRemote(cfg, h.machineName(cfg.Machine), h.imessageCall(cfg.Machine))
	c.SetZone(h.userLocation)
	h.configureIMessageReader(c)
	return c, nil
}

func (h *Manager) configureIMessageReader(reader interface {
	Machine() string
	SetAI(bool)
}) {
	h.rememberIMessageMac(reader.Machine())
	on, err := h.imessageAI(context.Background())
	if err != nil {
		on = false
		h.imessageAIPending.Store(true)
	}
	h.imessageArchive.init(on, h.store)
	reader.SetAI(on)
}

func (h *Manager) addIMessage(cfg imessagewire.Config) error {
	c, err := h.newIMessageRemote(cfg)
	if err != nil {
		return err
	}
	return h.addConnector(c)
}

// imessageAI is the user's "Hand to Persona" choice: on unless they turned it off.
func (h *Manager) imessageAI(ctx context.Context) (bool, error) {
	if h.inboxVisibilityBlocksSource(imessagewire.ID) {
		return false, nil
	}
	return h.savedIMessageAI(ctx)
}

func (h *Manager) savedIMessageAI(ctx context.Context) (bool, error) {
	if h.store == nil {
		return true, nil
	}
	var on bool
	ok, err := h.store.Setting(ctx, imessageAIKey, &on)
	if err != nil {
		return false, err
	}
	return !ok || on, nil
}

// A failed startup read or an uncertain settings write stays off until the
// persisted choice can be read again. Serialize recovery with a user's PUT.
func (h *Manager) reconcileIMessageAI(ctx context.Context) {
	if !h.imessageAIPending.Load() {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	if err := h.imessageSettingsMu.lock(ctx); err != nil {
		return
	}
	defer h.imessageSettingsMu.unlock()
	if !h.imessageAIPending.Load() {
		return
	}
	s := h.imessageSurfaceLocked()
	if s == nil {
		return
	}
	on, err := h.imessageAI(ctx)
	if err != nil {
		return
	}
	if on {
		if err := h.imessageArchive.enable(ctx); err != nil {
			return
		}
		h.setIMessageAI(ctx, s, true)
	} else {
		// Fail closed: flip the surface and reconcile the package registry hold before the fallible fence disable
		// so a fence error returns with the package already stopped (the lock order imessageSettingsMu ->
		// connectorChange.mu holds). For the module Remote this only flips its in-module AI flag.
		h.setIMessageAI(ctx, s, false)
		if err := h.imessageArchive.disable(ctx); err != nil {
			return
		}
	}
	h.imessageAIPending.Store(false)
	if on {
		h.kbKick(imessagewire.ID, connector.ScopeChats)
		h.kickInbox()
	}
}

var errNotAMachine = errors.New("「信息」所在的 Mac 不在这台 Persona 服务器的电脑列表里")

// imessageCall asks the Mac's node, turning its failures into the connector's errors.
func (h *Manager) imessageCall(machine string) imessagewire.Caller {
	epoch := h.imessageEpoch.Load()
	return func(ctx context.Context, method string, params, out any) error {
		h.imessageReads.RLock()
		defer h.imessageReads.RUnlock()
		if epoch != h.imessageEpoch.Load() {
			return errIMessageArchiveRetired
		}
		m := h.localMachine(machine)
		if m == nil {
			return errNotAMachine
		}
		m.mu.Lock()
		system := m.info.OS
		m.mu.Unlock()
		if system != "darwin" {
			if system == "" && !m.isOnline() {
				return imessagewire.ErrOffline
			}
			return errNotAMachine
		}
		generation := h.imessageArchive.generation.Load()
		err := m.callBuiltinProgram(ctx, imessageExtensionID, method, params, out)
		if epoch != h.imessageEpoch.Load() || imessageContentMethod(method) && generation != h.imessageArchive.generation.Load() {
			return errIMessageArchiveRetired
		}
		var re *rpc.Error
		switch {
		case err == nil:
			return nil
		case errors.Is(err, errOffline):
			return imessagewire.ErrOffline
		case errors.As(err, &re) && strings.HasPrefix(re.Message, "unknown method"):
			return imessagewire.ErrNodeTooOld
		case errors.As(err, &re) && re.Code == proto.CodeNoPermission:
			return imessagewire.ErrNoPermission
		case errors.As(err, &re) && re.Code == proto.CodeNoChat:
			return imessagewire.ErrNoChat
		case errors.As(err, &re) && re.Code == imessagewire.CodeReaderNotRunning:
			return imessagewire.ErrReaderNotRunning
		}
		return fmt.Errorf("%s: %w", method, err)
	}
}

func (h *Manager) imessage() imessagewire.Remote {
	c, _ := h.connectors.Get(imessagewire.ID).(imessagewire.Remote)
	return c
}

func (h *Manager) imessageRoutes(api *http.ServeMux) {
	// GET /api/v1/imessage: the status with the steps to fix it (Settings › Connectors › Messages), asked of the Mac
	// now: the page is opened (or "Check again" is tapped) right after the permission was given.
	api.HandleFunc("GET /api/v1/imessage", func(w http.ResponseWriter, r *http.Request) {
		h.reconcileIMessageAI(r.Context())
		lang := h.requestLang(r)
		s := h.imessageSurface()
		if s == nil {
			writeCode(w, http.StatusNotFound, "not_configured", i18n.Localize(errNoIMessageMac, lang), nil)
			return
		}
		s.Check(r.Context())
		writeJSON(w, s.Detail(r.Context(), lang))
	})
	// PUT /api/v1/imessage/settings {"ai": bool}: a successful off waits for admitted archive commits; retained data
	// stays until DELETE /api/v1/imessage/data.
	api.HandleFunc("PUT /api/v1/imessage/settings", func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
		defer cancel()
		if err := h.imessageSettingsMu.lock(ctx); err != nil {
			writeErr(w, http.StatusRequestTimeout, errors.New(http.StatusText(http.StatusRequestTimeout)))
			return
		}
		defer h.imessageSettingsMu.unlock()
		lang := h.requestLang(r)
		s := h.imessageSurfaceLocked()
		if s == nil {
			writeCode(w, http.StatusNotFound, "not_configured", i18n.T(lang, "hub-imessage.not_configured"), nil)
			return
		}
		var in struct {
			AI *bool `json:"ai"`
		}
		if err := decodeJSONBody(w, r, &in, 4<<10); err != nil || in.AI == nil {
			writeBodyErr(w, err, errors.New("ai: true or false"))
			return
		}
		if h.store == nil {
			writeErr(w, http.StatusServiceUnavailable, errors.New("no database"))
			return
		}
		if *in.AI && h.inboxVisibilityBlocksSource(imessagewire.ID) {
			// The enable is refused by the visibility policy; record the off state and reconcile the package hold
			// immediately so the registry cannot stay enabled while the block is active.
			h.setIMessageAI(ctx, s, false)
			writeErr(w, http.StatusConflict, errors.New("iMessage cannot preflight inbox_visibility; remove it from visibility.sources before enabling AI reads"))
			return
		}
		h.imessageAIPending.Store(true)
		if *in.AI {
			if err := h.store.PutSetting(ctx, imessageAIKey, true); err != nil {
				// The persisted enable failed: fail closed with the surface and registry held off before the
				// best-effort archive retire and the error response.
				h.setIMessageAI(ctx, s, false)
				retireCtx, cancel := context.WithTimeout(ctx, 2*time.Second)
				_, _ = h.imessageArchive.retire(retireCtx)
				cancel()
				writeErr(w, http.StatusInternalServerError, err)
				return
			}
			if err := h.imessageArchive.enable(ctx); err != nil {
				writeErr(w, http.StatusServiceUnavailable, errors.New(http.StatusText(http.StatusServiceUnavailable)))
				return
			}
			h.setIMessageAI(ctx, s, true)
		} else {
			// Flip the surface and reconcile the package hold immediately, before the fallible archive retire, the
			// settings write and the drain wait: any failure below must leave the package stopped (fail-closed).
			h.setIMessageAI(ctx, s, false)
			// Retire even an off write whose database acknowledgement is lost.
			drained, err := h.imessageArchive.retire(ctx)
			if putErr := h.store.PutSetting(ctx, imessageAIKey, false); putErr != nil {
				writeErr(w, http.StatusInternalServerError, putErr)
				return
			}
			if err == nil {
				err = waitIMessageArchive(ctx, drained)
			}
			if err != nil {
				h.logf("imessage: archive disable did not finish: %v", err)
				writeErrCode(w, http.StatusServiceUnavailable, "imessage_archive_pending", i18n.Err("hub-imessage.archive_pending"))
				return
			}
		}
		h.imessageAIPending.Store(false)
		h.logf("imessage: 交给 Persona %v", *in.AI)
		if *in.AI {
			h.kbKick(imessagewire.ID, connector.ScopeChats)
			h.kickInbox()
		}
		writeJSON(w, s.Detail(r.Context(), lang))
	})
	// DELETE /api/v1/imessage/data: what the hub kept of iMessage (the knowledge base's chats and people, inbox items),
	// once "Hand to Persona" is off — on, the next sync would bring it back.
	api.HandleFunc("DELETE /api/v1/imessage/data", func(w http.ResponseWriter, r *http.Request) {
		h.deleteIMessage(w, r, false)
	})
	api.HandleFunc("GET /api/v1/imessage/chats", func(w http.ResponseWriter, r *http.Request) {
		lang := h.requestLang(r)
		s := h.imessageSurface()
		if s == nil {
			writeCode(w, http.StatusNotFound, "not_configured", i18n.T(lang, "hub-imessage.not_configured"), nil)
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		page, err := s.ChatsPage(r.Context(), limit, r.URL.Query().Get("before"))
		if err != nil {
			h.imessageFailed(w, s, lang, "chats", err)
			return
		}
		writeJSON(w, page)
	})
	api.HandleFunc("GET /api/v1/imessage/chats/{id}/messages", func(w http.ResponseWriter, r *http.Request) {
		lang := h.requestLang(r)
		s := h.imessageSurface()
		if s == nil {
			writeCode(w, http.StatusNotFound, "not_configured", i18n.T(lang, "hub-imessage.not_configured"), nil)
			return
		}
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		page, err := s.MessagesPage(r.Context(), r.PathValue("id"), limit, r.URL.Query().Get("before"))
		if err != nil {
			h.imessageFailed(w, s, lang, "messages", err)
			return
		}
		writeJSON(w, page)
	})
}

// deleteIMessage serves both deletion routes. Hold the AI transition until
// cleanup returns so another device cannot enable it during deletion.
func (h *Manager) deleteIMessage(w http.ResponseWriter, r *http.Request, archiveOnly bool) {
	ctx, cancel := context.WithTimeout(r.Context(), 30*time.Second)
	defer cancel()
	if err := h.imessageSettingsMu.lock(ctx); err != nil {
		writeErr(w, http.StatusRequestTimeout, errors.New(http.StatusText(http.StatusRequestTimeout)))
		return
	}
	defer h.imessageSettingsMu.unlock()
	lang := h.requestLang(r)
	s := h.imessageSurfaceLocked()
	if s == nil {
		writeCode(w, http.StatusNotFound, "not_configured", i18n.T(lang, "hub-imessage.not_configured"), nil)
		return
	}
	on, err := h.savedIMessageAI(ctx)
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return
	}
	if on {
		writeCode(w, http.StatusConflict, "ai_on", i18n.T(lang, "hub-imessage.ai_on"), nil)
		return
	}
	// The stored choice is off; flip the surface and reconcile the package hold before the fallible fence disable
	// so a fence failure returns 503 with the package already stopped (fail-closed). For the module Remote this is
	// only its in-module AI flip, exactly as before the host hold machinery.
	h.setIMessageAI(ctx, s, false)
	if err := h.imessageArchive.disable(ctx); err != nil {
		h.logf("imessage: archive disable did not finish: %v", err)
		writeErrCode(w, http.StatusServiceUnavailable, "imessage_archive_pending", i18n.Err("hub-imessage.archive_pending"))
		return
	}
	h.imessageAIPending.Store(false)
	if archiveOnly {
		h.deleteConnectorArchive(w, r.Context(), imessagewire.ID)
		return
	}
	res, err := h.forgetSource(r.Context(), imessagewire.ID)
	if err != nil {
		h.logf("imessage: delete: %v", err)
		writeForgetErr(w, err)
		return
	}
	h.logf("imessage: deleted %d chat(s), %d person(s), %d inbox item(s)", res.Chats, res.People, res.Inbox)
	writeJSON(w, res)
}

// imessageFailed answers a read that failed, with a code the app acts on; only the kind of failure is logged.
func (h *Manager) imessageFailed(w http.ResponseWriter, s imessageSurface, lang i18n.Lang, what string, err error) {
	msg := s.Explain(err, lang)
	switch {
	case errors.Is(err, imessagewire.ErrNoChat):
		writeCode(w, http.StatusNotFound, proto.CodeNoChat, msg, nil)
	case errors.Is(err, imessagewire.ErrNoPermission):
		writeCode(w, http.StatusForbidden, proto.CodeNoPermission, msg, nil)
	case errors.Is(err, imessagewire.ErrNodeTooOld):
		writeCode(w, http.StatusConflict, proto.CodeNodeOutdated, msg, nil)
	case errors.Is(err, imessagewire.ErrOffline):
		writeCode(w, http.StatusServiceUnavailable, "offline", msg, nil)
	case errors.Is(err, imessagewire.ErrReaderNotRunning):
		// The Mac's reader program is not up yet: a transient state the app already renders as a plain error, with the
		// localized reader_starting sentence as the body's error (writeCode keeps it verbatim instead of the generic
		// 502 summary apierr would substitute for an unmapped plain error).
		writeCode(w, http.StatusBadGateway, imessagewire.CodeReaderNotRunning, msg, nil)
	default:
		h.logf("imessage: %s: %v", what, err)
		writeErr(w, http.StatusBadGateway, errors.New(msg))
	}
}

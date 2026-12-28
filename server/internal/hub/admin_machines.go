package hub

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/hub/federation"
	"github.com/nwverse/persona/server/internal/hub/httpauth"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Machines admin page + hub.json machine-entry helpers live in hub/httpauth/admin_handlers_machines.go; route
// registration is httpauth.Admin.RegisterMachineRoutes. The root keeps the lowercase helpers its other call sites
// and white-box tests use.

var adminMachineID = httpauth.AdminMachineID

type adminMachine = httpauth.Machine
type adminMachinesView = httpauth.MachinesView

func machineEntries(o *jsonObject) ([]json.RawMessage, error) {
	return httpauth.MachineEntries(o)
}

func machineEntryID(raw json.RawMessage) string { return httpauth.MachineEntryID(raw) }

func setMachineField(o *jsonObject, id, key string, v any) error {
	return httpauth.SetMachineField(o, id, key, v)
}

func (h *Hub) adminMachines() []adminMachine { return h.adminCore().Machines() }

// Devices page + owner-sharing projection live in hub/httpauth/admin_handlers_devices.go; route registration is
// httpauth.Admin.RegisterDeviceRoutes. The root keeps the store-adapter accessors owner_subjects.go uses, qrRows for
// pairing.go and the memberRefuses method the other admin route files call.

type ownerBindingsStore = httpauth.OwnerBindingStore
type ownerAutoEnrollmentsStore = httpauth.OwnerAutoStore

func (h *Hub) ownerBindingsStore() ownerBindingsStore {
	s, _ := h.store.(ownerBindingsStore)
	return s
}

func (h *Hub) ownerAutoEnrollmentsStore() ownerAutoEnrollmentsStore {
	s, _ := h.store.(ownerAutoEnrollmentsStore)
	return s
}

type adminDeviceOwner = httpauth.DeviceOwner
type adminDevice = httpauth.Device
type adminDevicesResponse = httpauth.DevicesResponse

func deviceIneligibleReason(role, kind string) string {
	return httpauth.DeviceIneligibleReason(role, kind)
}

func deviceSharingOwner(tok db.DeviceToken, issuer string, binding *db.OwnerBinding) *adminDeviceOwner {
	return httpauth.DeviceSharingOwner(tok, issuer, binding)
}

func qrRows(text string) ([]string, int, error) { return httpauth.QRRows(text) }

func (h *Hub) memberRefuses(w http.ResponseWriter) bool {
	return h.adminCore().MemberRefuses(w)
}

// The GET /api/v1/admin/managers response record and handler live in hub/httpauth/admin_hub_routes.go; the roster
// core below is what the hub still owns.

func (h *Hub) adminManagerList(ctx context.Context, def string) ([]federation.ManagerInfo, error) {
	if h.managerStore() != nil {
		return h.managerList(ctx)
	}
	// Without a manager store, the hub knows the connected managers and the assistant it starts itself.
	const builtinID = assistantwire.AssistantID
	lang := h.contextLang(ctx)
	var list []federation.ManagerInfo
	hasBuiltin := false
	for _, p := range h.busRoster() {
		if p.Role != bus.RoleManager {
			continue
		}
		builtin := h.builtinManager(p.ID)
		hasBuiltin = hasBuiltin || builtin
		list = append(list, federation.ManagerInfo{
			ID: p.ID, Name: managerDisplayName(lang, builtin, p.Name, false), Online: true,
			Default: p.ID == def, Builtin: builtin, Host: p.Host, Version: p.Version,
		})
	}
	if !hasBuiltin && h.builtinManager(builtinID) {
		list = append(list, federation.ManagerInfo{
			ID: builtinID, Name: managerDisplayName(lang, true, defaultBuiltinMgrName, false), Default: builtinID == def, Builtin: true,
		})
	}
	sort.SliceStable(list, func(i, j int) bool {
		if list[i].Default != list[j].Default {
			return list[i].Default
		}
		return list[i].Name < list[j].Name
	})
	return list, nil
}

func (h *Hub) restartManager(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, ok := h.findManager(w, r, id); !ok {
		return
	}
	h.bus.mu.Lock()
	conn := h.bus.current[id]
	var presence busPresence
	if conn != nil {
		presence = conn.presence
	}
	h.bus.mu.Unlock()
	if conn == nil {
		writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
		return
	}
	receipt := assistantwire.ManagerRestartResponse{OK: true, Manager: id, Mode: presence.Deploy}
	if id == assistantwire.AssistantID && h.cfg.Assistant.StartsBuiltin() && presence.Deploy == AssistantModeChild {
		stop, paused := h.assistantProc.RestartTarget()
		switch {
		case paused:
			writeManagerRestartPaused(w)
		case stop == nil:
			writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
		default:
			writeJSON(w, receipt)
			_ = http.NewResponseController(w).Flush()
			go stop()
		}
		return
	}
	if !slices.Contains(presence.Capabilities, assistantwire.CapabilityManagerRestart) {
		writeManagerRestartUnsupported(w)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
	defer cancel()
	_, err := buswire.Call(ctx, conn, assistantwire.ManagerRestartMethod, buswire.None{})
	var refused *rpc.Error
	errors.As(err, &refused)
	switch {
	case err == nil:
		writeJSON(w, receipt)
	case errors.Is(err, errBusOffline):
		writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
	case refused != nil && refused.Code == assistantwire.CodeNotSupervised:
		writeErrCode(w, http.StatusConflict, refused.Code, i18n.Err("hub-manager_restart.not_supervised"))
	case refused != nil && refused.Code == bus.CodeUnknownMethod:
		writeManagerRestartUnsupported(w)
	default:
		writeErr(w, http.StatusBadGateway, err)
	}
}

func writeManagerRestartPaused(w http.ResponseWriter) {
	writeErrCode(w, http.StatusConflict, "manager_quiesced", i18n.Err("hub-selfupdate.err_quiesced"))
}

func writeManagerRestartUnsupported(w http.ResponseWriter) {
	writeErrCode(w, http.StatusConflict, "restart_unsupported", i18n.Err("hub-manager_restart.restart_unsupported"))
}

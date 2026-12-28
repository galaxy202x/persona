package devices

// The file transfer switch (#3065, docs/protocol/file-transfer.md): each machine has one, off until the user turns it
// on. While it is off nothing is sent to the machine to keep (dest=inbox, which the hub checks against this switch as
// the manager reports it on the machine) and no transfer starts from it or to it. Chat attachments and file previews /
// downloads never depend on it. The manager keeps the switches in settings (machine_file_transfer) and answers
// GET / PUT /api/v1/machines/{mid}/file-transfer/settings.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// fileTransferKey is the settings key holding map[machineID]bool: the machines the user turned file transfer on for.
const fileTransferKey = "machine_file_transfer"

func (d *Devices) fileTransferOn(machine string) bool {
	return d.switchOn(&d.fileTransfer, fileTransferKey, "file transfer", machine)
}

func (d *Devices) setFileTransferOn(ctx context.Context, machine string, on bool) error {
	return d.setSwitch(ctx, &d.fileTransfer, fileTransferKey, machine, on)
}

// fileTransferState is proto.Machine.FileTransfer: the switch, and the receive folder while it is on.
func (m *Machine) fileTransferState(enabled bool) *proto.MachineFileTransfer {
	st := &proto.MachineFileTransfer{Enabled: enabled}
	if enabled {
		st.Inbox = strings.TrimSpace(m.cfg.InboxDir)
		if st.Inbox == "" {
			st.Inbox = proto.DefaultInboxDir
		}
	}
	return st
}

// writeFileTransferOff answers 403 file_transfer_disabled for machine m.
func writeFileTransferOff(w http.ResponseWriter, r *http.Request, m *Machine) {
	body := map[string]any{"error": i18n.T(i18n.FromRequest(r), "devices-file_transfer.disabled", i18n.Args{"name": m.cfg.Name}),
		"code": proto.CodeFileTransferDisabled, "machine": m.cfg.ID, "retryable": false}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusForbidden)
	_ = json.NewEncoder(w).Encode(body)
}

// getFileTransferSettings: GET /api/v1/machines/{mid}/file-transfer/settings → {enabled, inbox?}.
func (d *Devices) getFileTransferSettings(w http.ResponseWriter, r *http.Request, m *Machine) {
	writeJSON(w, m.fileTransferState(d.fileTransferOn(m.cfg.ID)))
}

// putFileTransferSettings: PUT /api/v1/machines/{mid}/file-transfer/settings {"enabled": bool} → {enabled, inbox?}.
// Only a full device turns it on or off; stored while the machine is offline too.
func (d *Devices) putFileTransferSettings(w http.ResponseWriter, r *http.Request, m *Machine) {
	if !fullRole(r) {
		writeErrCode(w, http.StatusForbidden, proto.CodeReadOnly, i18n.Err("devices-file_transfer.read_only"))
		return
	}
	var in struct {
		Enabled *bool `json:"enabled"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil || in.Enabled == nil {
		writeErrCode(w, http.StatusBadRequest, "bad_request", i18n.Err("devices-file_transfer.need_enabled"))
		return
	}
	if err := d.setFileTransferOn(r.Context(), m.cfg.ID, *in.Enabled); err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	d.logf("[%s] file transfer turned %s", m.cfg.ID, map[bool]string{true: "on", false: "off"}[*in.Enabled])
	d.changed() // the machine list carries the switch, and the hub checks dest=inbox uploads against it
	writeJSON(w, m.fileTransferState(*in.Enabled))
}

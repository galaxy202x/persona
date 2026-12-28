package healthhost

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

const compatWaterImportSuffix = "/assistant/health/intake/import"

// serveClaimedWaterImport keeps the legacy owner-triggered sequence: read the actual Water installation and storage
// key, stop and join its process through the normal switch, reread final state, then let the claimed intake service
// commit entries and its import receipt. No path is accepted from the client.
func serveClaimedWaterImport(w http.ResponseWriter, r *http.Request, transport CompatTransport, water WaterExtensions) error {
	ctx := r.Context()
	before, err := water.WaterExtension(ctx, true)
	if err != nil {
		writeWaterImportError(w, http.StatusServiceUnavailable, err)
		return err
	}
	if before == nil {
		err := fmt.Errorf("water extension is not installed")
		writeWaterImportError(w, http.StatusNotFound, err)
		return nil
	}
	normalizeRawJSON := func(raw json.RawMessage) (json.RawMessage, bool) {
		trimmed := bytes.TrimSpace(raw)
		if len(trimmed) == 0 {
			return nil, true
		}
		if !json.Valid(trimmed) {
			return nil, false
		}
		return trimmed, true
	}
	beforeState, okState := normalizeRawJSON(before.State)
	beforeConfig, okConfig := normalizeRawJSON(before.Config)
	if !okState || !okConfig {
		err := fmt.Errorf("water extension state or configuration is invalid")
		writeWaterImportError(w, http.StatusBadRequest, err)
		return nil
	}

	post := func(state, config json.RawMessage, v *assistantwire.WaterExtension, validateOnly bool, target http.ResponseWriter) (bool, error) {
		body, err := json.Marshal(struct {
			State        json.RawMessage `json:"state"`
			Config       json.RawMessage `json:"config"`
			Version      string          `json:"version"`
			Enabled      bool            `json:"enabled"`
			ValidateOnly bool            `json:"validate_only,omitempty"`
		}{State: state, Config: config, Version: v.Version, Enabled: before.Enabled, ValidateOnly: validateOnly})
		if err != nil {
			return false, err
		}
		out, err := newCompatRequest(ctx, http.MethodPost, compatWaterImportSuffix, bytes.NewReader(body))
		if err != nil {
			return false, err
		}
		out.ContentLength = int64(len(body))
		out.Header.Set("Content-Type", "application/json")
		out.Header.Set(compatWaterStorageKeyHeader, v.StorageKey)
		if lang := r.Header.Get("Accept-Language"); lang != "" {
			out.Header.Set("Accept-Language", lang)
		}
		return true, dispatchCompat(transport, target, out, compatWaterImportSuffix)
	}
	copyResponse := func(source *httptest.ResponseRecorder) {
		for key, values := range source.Header() {
			for _, value := range values {
				w.Header().Add(key, value)
			}
		}
		w.WriteHeader(source.Code)
		_, _ = w.Write(source.Body.Bytes())
	}

	// Validate the complete snapshot through the same importer before the first disabling write. A malformed or
	// unsupported source must leave Water running, just as the legacy prevalidation did.
	validation := httptest.NewRecorder()
	if _, err := post(beforeState, beforeConfig, before, true, validation); err != nil {
		if validation.Body.Len() == 0 {
			writeWaterImportError(w, http.StatusServiceUnavailable, err)
		} else {
			copyResponse(validation)
		}
		return err
	}
	if validation.Code != http.StatusOK {
		copyResponse(validation)
		return nil
	}

	if before.Enabled && !water.DisableWaterExtension(w, r, before.StorageKey) {
		return nil // the switch wrote the conflict/error response
	}
	after, err := water.WaterExtension(ctx, true)
	if err != nil {
		writeWaterImportError(w, http.StatusServiceUnavailable, err)
		return err
	}
	if after == nil || after.StorageKey != before.StorageKey || after.Version != before.Version ||
		!bytes.Equal(after.Config, before.Config) || after.Enabled {
		err := fmt.Errorf("water extension changed during import; retry from Health")
		writeWaterImportError(w, http.StatusConflict, err)
		return err
	}
	afterState, okAfterState := normalizeRawJSON(after.State)
	afterConfig, okAfterConfig := normalizeRawJSON(after.Config)
	if !okAfterState || !okAfterConfig {
		err := fmt.Errorf("water extension state or configuration is invalid")
		writeWaterImportError(w, http.StatusBadRequest, err)
		return nil
	}
	dispatched, err := post(afterState, afterConfig, after, false, w)
	if err != nil && !dispatched {
		writeWaterImportError(w, http.StatusServiceUnavailable, err)
	}
	return err
}

func writeWaterImportError(w http.ResponseWriter, status int, err error) {
	apierr.WriteCode(w, status, "water_import_failed", err)
}

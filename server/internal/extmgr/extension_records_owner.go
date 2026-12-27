package extmgr

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/storage"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The owner reads and exports the structured records of any extension (#42443), also when it is switched off or
// uninstalled with its data kept. No program is started and nothing is written.

const (
	ownerRecordPage       = 100
	ownerRecordPageMost   = 200
	ownerRecordReadWithin = 10 * time.Second
)

type ownerRecordStorage interface {
	OwnerRecordSpaces(context.Context, extension.StorageScope) ([]db.OwnerRecordSpace, error)
	OpenOwnerRecords(context.Context, extension.StorageScope, string) (*db.OwnerRecords, error)
}

// ownerRecord is one record as the owner reads it. Data is the stored value when it is JSON text; any other value is
// in DataB64.
type ownerRecord struct {
	Collection string          `json:"collection"`
	Key        string          `json:"key"`
	Seq        string          `json:"seq"`
	SortKeyB64 string          `json:"sort_key_b64,omitempty"`
	Data       json.RawMessage `json:"data,omitempty"`
	DataB64    *string         `json:"data_b64,omitempty"`
}

// encodeOwnerRecord is record as one JSON line.
func encodeOwnerRecord(collection extension.RecordCollection, record extension.StorageRecord) ([]byte, error) {
	out := ownerRecord{Collection: string(collection), Key: string(record.Key), Seq: strconv.FormatInt(int64(record.Seq), 10),
		SortKeyB64: base64.StdEncoding.EncodeToString(record.SortKey)}
	if json.Valid(record.Data) && utf8.Valid(record.Data) {
		out.Data = record.Data
	} else {
		encoded := base64.StdEncoding.EncodeToString(record.Data)
		out.DataB64 = &encoded
	}
	var line bytes.Buffer
	encoder := json.NewEncoder(&line)
	encoder.SetEscapeHTML(false)
	err := encoder.Encode(out)
	return line.Bytes(), err
}

func (h *Manager) ownerRecordRoutes(api *http.ServeMux, owner func(http.HandlerFunc) http.HandlerFunc) {
	api.HandleFunc("GET /api/v1/extensions/{id}/-/storage/records", owner(h.ownerRecordSpaces))
	api.HandleFunc("GET /api/v1/extensions/{id}/-/storage/records/{space}", owner(h.ownerRecordPage))
	api.HandleFunc("GET /api/v1/extensions/{id}/-/storage/records/{space}/export", owner(h.ownerRecordExport))
}

func (h *Manager) ownerRecordSpaces(w http.ResponseWriter, r *http.Request) {
	backend, ok := h.opts.Store.(ownerRecordStorage)
	if !ok {
		writeStorageHTTPError(w, r, storage.ErrUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ownerRecordReadWithin)
	defer cancel()
	spaces, err := backend.OwnerRecordSpaces(ctx, storage.Scope{PublicID: r.PathValue("id"), Owner: true})
	if err != nil {
		writeStorageHTTPError(w, r, err)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	writeExtensionJSON(w, r, map[string]any{"spaces": spaces})
}

// openOwnerRecords opens the space the path names; it has answered the request when it returns nil.
func (h *Manager) openOwnerRecords(ctx context.Context, w http.ResponseWriter, r *http.Request) *db.OwnerRecords {
	backend, ok := h.opts.Store.(ownerRecordStorage)
	if !ok {
		writeStorageHTTPError(w, r, storage.ErrUnavailable)
		return nil
	}
	view, err := backend.OpenOwnerRecords(ctx, storage.Scope{PublicID: r.PathValue("id"), Owner: true}, r.PathValue("space"))
	switch {
	case errors.Is(err, extension.ErrStorageScope):
		writeExtensionResponseError(w, r, http.StatusNotFound, "not_found", i18n.Err("extension-storage.not_found"))
		return nil
	case err != nil:
		writeStorageHTTPError(w, r, err)
		return nil
	}
	return view
}

func (h *Manager) ownerRecordPage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	collection, limit := extension.RecordCollection(q.Get("collection")), ownerRecordPage
	after, err := extension.RecordSequence(0), error(nil)
	if q.Has("after") {
		after, err = parseRecordWireSequence(q.Get("after"))
	}
	if err == nil && q.Has("limit") {
		limit, err = strconv.Atoi(q.Get("limit"))
	}
	if err != nil || limit < 1 || limit > ownerRecordPageMost || !collection.Valid() || len(r.PathValue("space")) > 80 {
		writeStorageHTTPError(w, r, storage.ErrInvalid)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), ownerRecordReadWithin)
	defer cancel()
	view := h.openOwnerRecords(ctx, w, r)
	if view == nil {
		return
	}
	defer func() { _ = view.Close() }()
	rows, err := view.RecordsAfter(ctx, collection, after, limit+1)
	if err != nil {
		writeStorageHTTPError(w, r, err)
		return
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	records := make([]json.RawMessage, 0, len(rows))
	for _, row := range rows {
		line, err := encodeOwnerRecord(collection, row)
		if err != nil {
			writeStorageHTTPError(w, r, err)
			return
		}
		records = append(records, line)
		after = row.Seq
	}
	w.Header().Set("Cache-Control", "no-store")
	writeExtensionJSON(w, r, map[string]any{"records": records, "next": strconv.FormatInt(int64(after), 10), "has_more": hasMore})
}

// ownerRecordExport writes a space, or one collection of it, as one JSON line per record from a single snapshot.
func (h *Manager) ownerRecordExport(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	only := extension.RecordCollection(q.Get("collection"))
	if q.Has("collection") && !only.Valid() || len(r.PathValue("space")) > 80 {
		writeStorageHTTPError(w, r, storage.ErrInvalid)
		return
	}
	ctx := r.Context()
	view := h.openOwnerRecords(ctx, w, r)
	if view == nil {
		return
	}
	defer func() { _ = view.Close() }()
	collections := []extension.RecordCollection{only}
	if only == "" {
		var err error
		if collections, err = view.RecordCollections(ctx); err != nil {
			writeStorageHTTPError(w, r, err)
			return
		}
	}
	header := w.Header()
	header.Set("Content-Type", "application/x-ndjson; charset=utf-8")
	header.Set("Cache-Control", "no-store")
	header.Set("X-Content-Type-Options", "nosniff")
	header.Set("Content-Disposition", `attachment; filename="`+r.PathValue("id")+`-records.ndjson"`)
	for _, collection := range collections {
		if err := writeOwnerRecords(ctx, w, view, collection); err != nil {
			h.logf("extensions: exporting the records of %s: %v", r.PathValue("id"), err)
			panic(http.ErrAbortHandler) // cut the response off: a partial export must not look complete
		}
	}
}

func writeOwnerRecords(ctx context.Context, w http.ResponseWriter, view *db.OwnerRecords, collection extension.RecordCollection) error {
	for after := extension.RecordSequence(0); ; {
		rows, err := view.RecordsAfter(ctx, collection, after, ownerRecordPage)
		if err != nil {
			return err
		}
		for _, row := range rows {
			line, err := encodeOwnerRecord(collection, row)
			if err != nil {
				return err
			}
			if _, err := w.Write(line); err != nil {
				return err
			}
			after = row.Seq
		}
		if len(rows) < ownerRecordPage {
			return nil
		}
		_ = http.NewResponseController(w).Flush()
	}
}

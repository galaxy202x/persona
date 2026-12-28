package extmgr

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/url"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// recordingUploadClassifier is implemented by the Assistant's recording Ports. It reports whether a PUT upload must
// use the legacy track/KB writer. The Manager only classifies; it never parses or stores recording business data.
type uploadOwnershipClassifier interface {
	ClassifyUpload(ctx context.Context, id string, body []byte) (int, error)
}

// recordingHostRaw returns the current independent host provider, falling back to the legacy Capture for embedders
// that only supply that.
func (h *Manager) recordingHostRaw() any {
	if h == nil {
		return nil
	}
	if h.opts.RecordingBridge != nil {
		return h.opts.RecordingBridge()
	}
	if h.opts.RecordingCapture != nil {
		return h.opts.RecordingCapture()
	}
	return nil
}

func (h *Manager) uploadClassifier() uploadOwnershipClassifier {
	raw := h.recordingHostRaw()
	if classifier, ok := raw.(uploadOwnershipClassifier); ok {
		return classifier
	}
	if dedicated, ok := raw.(c5c2Provider); ok {
		if classifier, ok := dedicated.HostC5c2Port().(uploadOwnershipClassifier); ok {
			return classifier
		}
	}
	return nil
}

// classifyUploadOwnership applies the bounded ownership rules to a selected recording-extension PUT. The body is
// restored for the selected writer on a pass-through. A nil classifier keeps the historical extension behavior.
func (h *Manager) classifyUploadOwnership(r *http.Request, hp *hubExtension) (owner int, body []byte, err error) {
	if hp == nil || hp.id != recordingExtensionID || r.Method != http.MethodPut {
		return 0, nil, nil
	}
	id := recordingSlot.ItemID(r.URL.EscapedPath())
	if id == "" || r.Body == nil {
		return 0, nil, nil
	}
	classifier := h.uploadClassifier()
	if classifier == nil {
		return 0, nil, meetingbook.ErrRecordingOwnershipUnavailable
	}
	raw, readErr := io.ReadAll(io.LimitReader(r.Body, 16<<20+1))
	if readErr != nil {
		return 0, nil, meetingbook.NewUploadClassificationError(http.StatusBadRequest, "bad_recording_upload")
	}
	r.Body = io.NopCloser(io.MultiReader(bytes.NewReader(raw), r.Body))
	if decoded, decodeErr := url.PathUnescape(id); decodeErr == nil {
		id = decoded
	}
	owner, err = classifier.ClassifyUpload(r.Context(), id, raw)
	return owner, raw, err
}

func writeUploadClassificationError(w http.ResponseWriter, err error) {
	status, code := http.StatusServiceUnavailable, "recording_ownership_unavailable"
	if typedStatus, typedCode, ok := meetingbook.UploadClassificationStatus(err); ok {
		status, code = typedStatus, typedCode
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_, _ = w.Write([]byte(`{"code":"` + code + `","error":"` + code + `"}`))
}

// lockRecordingUploadForRequest acquires the process-wide first-upload gate for a recording PUT. The bool is false
// for other methods, literal resident routes and malformed/escaped ids, which need no ownership serialization.
func lockUploadForRequest(r *http.Request) (func(), bool) {
	if r.Method != http.MethodPut {
		return func() {}, false
	}
	id := recordingSlot.ItemID(r.URL.EscapedPath())
	if id == "" {
		return func() {}, false
	}
	if decoded, err := url.PathUnescape(id); err == nil {
		id = decoded
	}
	key := id
	if canonical, ok := kb.RecordingID(id); ok {
		key = canonical
	}
	return kb.LockRecordingUpload(key), true
}

// forwardRecordingUploadToAssistant replays a legacy-owned upload through the existing authenticated Assistant bus
// path. The caller holds the same process-wide first-upload gate the Assistant wrapper uses; the internal marker
// prevents a recursive lock. The response is replayed verbatim so the old status codes and fields (including lenient
// attendance/private handling) are preserved.
func (h *Manager) forwardRecordingUploadToAssistant(w http.ResponseWriter, r *http.Request, id string, body []byte) {
	header := map[string][]string{}
	if ct := r.Header.Get("Content-Type"); ct != "" {
		header["Content-Type"] = []string{ct}
	}
	principal := principalOf(r.Context())
	if principal.Role != "" {
		header[assistantwire.RoleHeader] = []string{principal.Role}
	}
	if principal.Extension != "" {
		header[assistantwire.ExtensionHeader] = []string{principal.Extension}
	}
	kb.MarkRecordingUploadLockHeld(header)
	path := r.URL.EscapedPath()
	if r.URL.RawQuery != "" {
		path += "?" + r.URL.RawQuery
	}
	var out assistantwire.HTTPResponse
	err := h.callAssistant(r.Context(), assistantwire.MethodHTTP, assistantwire.HTTPRequest{
		Method: http.MethodPut, Path: path, Header: header, Body: body,
	}, &out)
	if err != nil {
		writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeAssistantOffline, errAssistantOffline)
		return
	}
	for k, values := range out.Header {
		for _, value := range values {
			w.Header().Add(k, value)
		}
	}
	w.WriteHeader(out.Status)
	_, _ = w.Write(out.Body)
}

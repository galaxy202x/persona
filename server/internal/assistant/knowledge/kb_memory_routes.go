package knowledge

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/kb"
)

// A project's memory records (#33599, docs/protocol/protocol.md "Project memory"): the owner's apps list what the
// model can retire through kb_get section=memory, and retire one record with a memory_retired tombstone. Like the
// project lessons routes they are full-access only: the routes are not in extwire.RouteScopes (the hub turns an
// extension token away) and a role without full access is refused here.
//
//	GET    /api/v1/kb/projects/{id}/memory           {"records": [...]}
//	DELETE /api/v1/kb/projects/{id}/memory/{record}   a tombstone; the post-request list as well
//
// Repeating a retirement is idempotent: no second line, no change event. A lesson id is refused (lessons keep their
// own route); a missing project or record answers 404.

const memoryReasonMaxRunes = 500

// memoryRecordView is one effective outcome/decision/pitfall the owner's page can name.
type memoryRecordView struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Text       string `json:"text"`
	RecordedAt string `json:"recorded_at,omitempty"`
}

// memoryRetireResponse answers DELETE: status is the engine's resolution (created, already, tombstone or hidden),
// record the tombstone it wrote or already named (null when a target was only hidden by a newer record), and records
// the effective list after the request.
type memoryRetireResponse struct {
	Status  string                  `json:"status"`
	Record  *kb.ProjectMemoryRecord `json:"record"`
	Records []memoryRecordView      `json:"records"`
}

func (c *Component) kbMemoryRoutes(engine func(http.ResponseWriter, *http.Request) *kb.Engine) {
	project := func(w http.ResponseWriter, r *http.Request) (*kb.Engine, string, bool) {
		if !c.full(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("a project's memory is for the owner's apps"))
			return nil, "", false
		}
		e := engine(w, r)
		if e == nil {
			return nil, "", false
		}
		p := e.FindProject(r.PathValue("id"))
		if p == nil {
			apierr.Write(w, http.StatusNotFound, kb.ErrNotFound)
			return nil, "", false
		}
		return e, p.Slug, true
	}
	records := func(e *kb.Engine, slug string) []memoryRecordView {
		entries := e.ProjectMemoryEffective(slug)
		out := make([]memoryRecordView, 0, len(entries))
		for _, en := range entries {
			out = append(out, memoryRecordView{ID: en.ID, Type: en.Kind, Text: en.Text, RecordedAt: en.RecordedAt})
		}
		return out
	}
	c.route(assistantwire.RouteKBProjectMemory, func(w http.ResponseWriter, r *http.Request) {
		e, slug, ok := project(w, r)
		if !ok {
			return
		}
		apierr.WriteJSON(w, map[string]any{"records": records(e, slug)})
	})
	c.route(assistantwire.RouteKBProjectMemoryRetire, func(w http.ResponseWriter, r *http.Request) {
		e, slug, ok := project(w, r)
		if !ok {
			return
		}
		var in struct {
			Reason string `json:"reason"`
		}
		// The body is optional; an empty DELETE body is the normal call.
		if r.Body != nil {
			dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096))
			if err := dec.Decode(&in); err != nil && !errors.Is(err, io.EOF) {
				apierr.Write(w, http.StatusBadRequest, err)
				return
			}
		}
		reason := clipMemoryReason(in.Reason)
		tomb, status, err := e.RetireProjectMemoryDetailed(slug, r.PathValue("record"), reason, kb.ProjectMemoryOwner, time.Now().UTC())
		switch {
		case errors.Is(err, kb.ErrMemoryRecordGone), errors.Is(err, kb.ErrNotFound):
			apierr.Write(w, http.StatusNotFound, err)
		case errors.Is(err, kb.ErrMemoryRetireLesson):
			apierr.Write(w, http.StatusBadRequest, err)
		case errors.Is(err, kb.ErrReadOnly):
			apierr.WriteCode(w, http.StatusForbidden, assistantwire.CodeKBReadOnly, err)
		case errors.Is(err, kb.ErrReferenceOnly):
			apierr.Write(w, http.StatusConflict, err)
		case err != nil:
			apierr.Write(w, http.StatusInternalServerError, err)
		default:
			resp := memoryRetireResponse{Status: status, Records: records(e, slug)}
			if status != "hidden" && tomb.ID != "" {
				resp.Record = &tomb
			}
			apierr.WriteJSON(w, resp)
		}
	})
}

// clipMemoryReason keeps an owner-written audit reason bounded and on one line.
func clipMemoryReason(reason string) string {
	reason = strings.Join(strings.Fields(reason), " ")
	if runes := []rune(reason); len(runes) > memoryReasonMaxRunes {
		return string(runes[:memoryReasonMaxRunes])
	}
	return reason
}

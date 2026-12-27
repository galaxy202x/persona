// Package captures is the Core READ plane for quick capture (#13502, docs/assistant/health.md "Quick capture"):
// the GET /api/v1/assistant/captures list projection and the briefing's BriefLines stay in Core so the historical
// rows remain readable when the optional write module (internal/modules/captures, reached through
// internal/captureshost) is switched off or built out. The write route POST and the sort/tag/file/push loop moved to
// that module in PR-C3 of tracking issue #35361.
//
// The read plane reaches the rest of the assistant only through its Host; the root reaches it through New. It
// depends only on the neutral captureswire/capturetext planes and the leaf libraries, never on internal/db.
//
//persona:layer application
package captures

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/infotag"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/captureswire"
	"github.com/nwverse/persona/server/internal/capturetext"
)

// captureListMax is the most captures one list/briefing read returns.
const captureListMax = 200

var (
	captureStatuses = captureStrings(assistantwire.CaptureNew, assistantwire.CaptureSorted, assistantwire.CaptureFiled,
		assistantwire.CaptureDismissed, assistantwire.CaptureFailed)
	// captureKinds is the closed kind vocabulary the storage CHECK and the POST validation share; the POST check
	// itself lives in the captures module, but the enum stays here for the Core storage-check hook.
	captureKinds = captureStrings(assistantwire.CaptureKindText, assistantwire.CaptureKindURL, assistantwire.CaptureKindVoice)
)

// captureStrings are enum values as plain strings, for validation messages and the storage CHECK hook.
func captureStrings[T ~string](values ...T) []string {
	out := make([]string, len(values))
	for i, v := range values {
		out[i] = string(v)
	}
	return out
}

// Routes registers GET /api/v1/assistant/captures and its export, bound once to c. The POST write route is registered by the
// optional captures module through captureshost.Layer.Routes.
func (c *Component) Routes() {
	c.host.Handle("GET /api/v1/assistant/captures", c.captureList)
	c.host.Handle("GET /api/v1/assistant/captures/export", c.captureExport)
}

func (c *Component) captureList(w http.ResponseWriter, r *http.Request) {
	st, f, ok := c.historyRequest(w, r)
	if !ok {
		return
	}
	paged, err := pageRequest(r.URL.Query(), &f)
	if err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	ctx := r.Context()
	var rows []captureswire.Capture
	var next string
	if paged {
		rows, next, err = readPage(ctx, st, f)
	} else {
		rows, err = st.Captures(ctx, f)
	}
	if err != nil {
		apierr.Write(w, http.StatusInternalServerError, err)
		return
	}
	apierr.WriteJSON(w, assistantwire.Captures{Captures: c.wireCaptures(ctx, rows), Next: next})
}

// wireCaptures are rows as the apps see them, with their categories.
func (c *Component) wireCaptures(ctx context.Context, rows []captureswire.Capture) []assistantwire.Capture {
	cats := c.captureCategories(ctx, rows)
	out := make([]assistantwire.Capture, 0, len(rows))
	for _, row := range rows {
		out = append(out, wireCapture(row, cats[string(row.ID)]))
	}
	return out
}

// captureCategories are the categories of captures rows, by id (capturetext.Cats{} for one never tagged or unreadable).
func (c *Component) captureCategories(ctx context.Context, rows []captureswire.Capture) map[string]capturetext.Cats {
	out := map[string]capturetext.Cats{}
	st, ok := c.host.Store().(infotag.CategoryStore)
	if !ok || len(rows) == 0 {
		return out
	}
	ids := make([]string, 0, len(rows))
	for _, row := range rows {
		ids = append(ids, string(row.ID))
	}
	rctx, cancel := context.WithTimeout(ctx, infotag.StoreTimeout)
	defer cancel()
	tags, err := st.InfoCategories(rctx, infotag.CategoryCapture, ids)
	if err != nil {
		c.host.Logf("captures: read categories: %v", err)
		return out
	}
	for id, list := range tags {
		var cats []string
		tagged := false
		for _, t := range list {
			tagged = true
			if !t.RemovedByUser {
				cats = append(cats, t.Category)
			}
		}
		cats, _ = c.host.NormalCategories(cats)
		out[id] = capturetext.NewCats(cats, tagged)
	}
	return out
}

// wireCapture is row as the apps see it.
func wireCapture(row captureswire.Capture, cats capturetext.Cats) assistantwire.Capture {
	out := assistantwire.Capture{ID: assistantwire.CaptureID(row.ID), ClientID: assistantwire.CaptureClientID(row.ClientID), CreatedAt: row.CreatedAt,
		Source: string(row.Source), Kind: row.Kind, Text: row.Text, URL: row.URL, SpaceHint: string(row.SpaceHint),
		Status: row.Status, Categories: cats.Categories(), Tagged: cats.Tagged()}
	if out.Categories == nil {
		out.Categories = []string{}
	}
	var sort assistantwire.CaptureSort
	if json.Unmarshal(row.Sort, &sort) == nil && sort != (assistantwire.CaptureSort{}) {
		out.Sort = &sort
	}
	var filed assistantwire.CaptureFiledTo
	if json.Unmarshal(row.FiledTo, &filed) == nil && filed.Ref != "" {
		out.FiledTo = &filed
	}
	return out
}

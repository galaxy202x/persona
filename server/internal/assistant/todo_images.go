package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/visualevidence"
	"github.com/nwverse/persona/server/internal/botcard"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// TodoImage is the metadata an app needs to draw a to-do's picture and fetch its bytes privately. In particular it
// never carries Data or a path on the manager or target machine.
type TodoImage struct {
	ID     string `json:"id"`
	Mime   string `json:"mime"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
	URL    string `json:"url"`
	Name   string `json:"name,omitempty"`
	Size   int    `json:"size,omitempty"`
}

type todoImageStore interface {
	TodoImageContent(context.Context, string, string) (db.TodoImage, error)
	TodoImageContents(context.Context, string) ([]db.TodoImage, error)
}

var _ todoImageStore = (*db.DB)(nil)

const maxPhotoBytes = 1 << 20

type todoImageInputJSON struct {
	ID   string `json:"id"`
	Mime string `json:"mime"`
	Data string `json:"data"`
	Name string `json:"name"`
}

func parseTodoImages(in []todoImageInputJSON) ([]db.TodoImage, int, error) {
	return taskapp.ParseTodoImages(in, func(r todoImageInputJSON) (string, string, string, string) {
		return r.ID, r.Mime, r.Data, r.Name
	}, newTodoImageID)
}

// newTodoImageID makes a UUID when an additive client did not supply one. randomHex is 128 bits from crypto/rand.
func newTodoImageID() string {
	raw := randomHex(16)
	raw = raw[:12] + "4" + raw[13:16] + "8" + raw[17:]
	return raw[:8] + "-" + raw[8:12] + "-" + raw[12:16] + "-" + raw[16:20] + "-" + raw[20:]
}

// todoImageMetadata converts stored rows to their API metadata and retains bytes only for the storeless service.
func todoImageMetadata(todoID string, rows []db.TodoImage) ([]TodoImage, map[string][]byte) {
	return taskapp.TodoImageMetadata(todoID, rows, func(id, mime string, w, h int, url, name string, size int) TodoImage {
		return TodoImage{ID: id, Mime: mime, Width: w, Height: h, URL: url, Name: name, Size: size}
	})
}

func (s *Service) todoImageRoutes() {
	s.handle("GET /api/v1/todos/{id}/images/{image}", s.todoImageHandler(func(w http.ResponseWriter) {
		apierr.Write(w, http.StatusNotFound, i18n.Err("assistant-todos.not_found"))
	}))
}

func (s *Service) todoImageHandler(notFound func(http.ResponseWriter)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		// Answer devices may draw the same to-do as full ones. An extension gets no media scope (route_scopes.txt).
		if !fullRole(r) && r.Header.Get(RoleHeader) != "answer" {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-todos.images_forbidden"))
			return
		}
		if !s.todosReadable(r.Context(), w) {
			return
		}
		img, err := s.todoImageContent(r.Context(), r.PathValue("id"), r.PathValue("image"))
		if errors.Is(err, db.ErrTodoImageNotFound) && strings.HasPrefix(r.PathValue("image"), "decision-") {
			img, err = s.decisionImageContent(r.Context(), r.PathValue("id"), r.PathValue("image"))
		}
		if errors.Is(err, db.ErrTodoImageNotFound) {
			notFound(w)
			return
		}
		if err != nil {
			apierr.Write(w, http.StatusInternalServerError, err)
			return
		}
		h := w.Header()
		h.Set("Content-Type", img.Mime)
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Cache-Control", "private, no-store")
		_, _ = w.Write(img.Data)
	}
}

func (s *Service) decisionImageContent(ctx context.Context, todoID, imageID string) (db.TodoImage, error) {
	if at, index, ok := taskapp.ParseDecisionReplyImageID(imageID); ok {
		task, exists := s.todoNow(todoID)
		policyAsk, readable, has := s.askCopyReadable(todoID)
		var askPtr *acceptAsk
		if has && policyAsk.AskedAt.Equal(at) {
			askPtr = &policyAsk
		}
		if !exists || !readable || s.askPolicyBlocked(ctx, task, askPtr) {
			return db.TodoImage{}, db.ErrTodoImageNotFound
		}
		return s.accept.replyImages.ReadOne(ctx, s.store(), todoID, taskapp.DecisionReplyAskKey(at), index)
	}
	at, index, validID := taskapp.ParseDecisionScreenshotID(imageID)
	task, ok := s.todoNow(todoID)
	if !ok || !validID {
		return db.TodoImage{}, db.ErrTodoImageNotFound
	}
	// Privacy gate precedes the direct committed-byte read (the accepted ask leaves the open-round scan).
	if policyAsk, ok := s.askCopy(todoID); ok && policyAsk.AskedAt.Equal(at) && s.askPolicyBlocked(ctx, task, &policyAsk) {
		return db.TodoImage{}, db.ErrTodoImageNotFound
	}
	if data := visualevidence.ReadCommittedImage(ctx, s.store(), todoID, at, index); len(data) > 0 {
		mime, _, _ := botcard.DetectImageMIME(data)
		return db.TodoImage{Mime: mime, Data: data}, nil
	}
	for _, round := range s.acceptanceRoundsOf(ctx, true, map[string]bool{todoID: true}, false) {
		ask := &round.ask
		if round.todo != todoID || !decideAsk(ask) || !ask.AskedAt.Equal(at) ||
			ask.VisualEvidence == nil || index >= len(ask.VisualEvidence.Screenshots) || s.askPolicyBlocked(ctx, task, ask) {
			continue
		}
		// Legacy asks without committed bytes keep one best-effort source read.
		readCtx, cancel := context.WithTimeout(ctx, visualEvidencePerImageTimeout)
		_, data, _, err := s.readVisualScreenshotBytes(readCtx, task, ask.VisualEvidence.Screenshots[index])
		cancel()
		if mime, _, valid := botcard.DetectImageMIME(data); err == nil && valid {
			return db.TodoImage{Mime: mime, Data: data}, nil
		}
	}
	return db.TodoImage{}, db.ErrTodoImageNotFound
}

func todoImageFields(m TodoImage) (string, string, int, int, string) {
	return m.ID, m.Mime, m.Width, m.Height, m.Name
}

func (s *Service) todoImageContent(ctx context.Context, todoID, imageID string) (db.TodoImage, error) {
	if st, ok := s.store().(todoImageStore); ok {
		return st.TodoImageContent(ctx, todoID, imageID)
	}
	t, ok := s.todoNow(todoID)
	if !ok {
		return db.TodoImage{}, db.ErrTodoImageNotFound
	}
	return taskapp.LookupTodoImageInMemory(todoID, imageID, t.Images, t.imageData, todoImageFields)
}

func (s *Service) todoImageContents(ctx context.Context, t Todo) ([]db.TodoImage, error) {
	if len(t.Images) == 0 {
		return nil, nil
	}
	if st, ok := s.store().(todoImageStore); ok {
		return st.TodoImageContents(ctx, t.ID)
	}
	return taskapp.CollectTodoImagesInMemory(t.ID, t.Images, t.imageData, todoImageFields)
}

func todoProtoImages(rows []db.TodoImage) []proto.Image { return taskapp.TodoProtoImages(rows) }

// toolTodoEvidenceAdd imports one explicit image after the same review authorization, privacy
// gate and root/type/size checks as a decision screenshot. No listing, glob or cross-task read.
func (s *Service) toolTodoEvidenceAdd(ctx context.Context, self string, raw json.RawMessage) (string, error) {
	todoID, p, machine, label, err := visualevidence.ParseImportRequest(raw)
	if err != nil {
		return "", err
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return "", err
	}
	t, ok := s.todoNow(todoID)
	if !ok {
		return "", fmt.Errorf("no task %q", todoID)
	}
	if !s.canReviewLedger(ctx, self, t, t.Supervision) {
		return "", fmt.Errorf("task %s was not handed out from this conversation", t.ID)
	}
	if s.askPolicyBlocked(ctx, t, &acceptAsk{}) {
		return "", errors.New("task privacy/isolation policy blocks importing evidence")
	}
	name, data, code, err := s.readVisualScreenshotBytes(ctx, t, visualScreenshot{Label: label, Path: p, MachineID: machine})
	if err != nil {
		return "", fmt.Errorf("evidence import rejected (%s): %s", code, visualevidence.FixEnglish(code))
	}
	st, ok := s.store().(interface {
		PutPendingDecisionImage(context.Context, db.DecisionImage) error
	})
	if !ok {
		return "", errors.New("task evidence storage is unavailable")
	}
	id := "ev_" + randomHex(12)
	mime, _, _ := botcard.DetectImageMIME(data)
	if err := st.PutPendingDecisionImage(ctx, db.DecisionImage{TodoID: t.ID, EvidenceID: id, Mime: mime, Name: name, Data: data}); err != nil {
		return "", err
	}
	return visualevidence.ImportResult(id, t.ID, mime, len(data)), nil
}

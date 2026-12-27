package convpins

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversation/archive"
	"github.com/nwverse/persona/server/internal/assistant/requestrole"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/rpc"
)

func Capabilities(req *http.Request, conditional bool) assistantwire.ConversationPinCapabilities {
	supported := conditional && requestrole.Full(req) && req.Header.Get(assistantwire.ExtensionHeader) == "" && req.Header.Get(assistantwire.ConversationPinsHeader) == "1"
	return assistantwire.ConversationPinCapabilities{ConversationPinsSupported: supported, ConversationPinsOrthogonal: supported}
}

func ArchiveRoutes(handle func(string, http.HandlerFunc), valid func(string) bool, set func(context.Context, string, bool) error) {
	for path, on := range map[string]bool{"archive": true, "unarchive": false} {
		handle("POST /api/v1/assistant/conversations/{id}/"+path, func(writer http.ResponseWriter, req *http.Request) {
			id := req.PathValue("id")
			if !valid(id) {
				apierr.Write(writer, http.StatusBadRequest, i18n.Err("assistant-conversation_delete.invalid"))
				return
			}
			err := set(req.Context(), id, on)
			switch {
			case err == nil:
				apierr.WriteJSON(writer, map[string]any{"ok": true, "archived": on})
			case errors.Is(err, settings.ErrProfileConflict), errors.Is(err, ErrDeleted):
				writeError(writer, err)
			case errors.Is(err, archive.ErrMain), errors.Is(err, archive.ErrBackground):
				apierr.Write(writer, http.StatusBadRequest, err)
			default:
				apierr.Write(writer, http.StatusInternalServerError, err)
			}
		})
	}
}

func Register(handle func(string, http.HandlerFunc), manager string, valid func(string) bool, edit func(context.Context, Command) (assistantwire.ConversationPinReceipt, error)) {
	for pattern, command := range map[string]Command{
		assistantwire.RoutePinConversation:    {pin: true},
		assistantwire.RouteUnpinConversation:  {},
		assistantwire.RouteEndAndPinDirection: {pin: true, convert: true},
	} {
		handle(pattern, func(writer http.ResponseWriter, req *http.Request) {
			if !requestrole.Full(req) || req.Header.Get(assistantwire.ExtensionHeader) != "" {
				apierr.Write(writer, http.StatusForbidden, requestrole.ErrAnswerOnly)
				return
			}
			cmd := command
			cmd.id = strings.TrimSpace(req.PathValue("id"))
			if !valid(cmd.id) {
				apierr.Write(writer, http.StatusBadRequest, i18n.Err("assistant-conversation_delete.invalid"))
				return
			}
			if target := assistantwire.NamedManager(req); target != "" && target != manager || req.URL.Query().Get("space") != "" {
				apierr.Write(writer, http.StatusNotFound, ErrMissing)
				return
			}
			receipt, err := edit(req.Context(), cmd)
			if err != nil {
				writeError(writer, err)
			} else if cmd.convert {
				apierr.WriteJSON(writer, assistantwire.EndAndPinReceipt{ConversationPinReceipt: receipt, Ended: true})
			} else {
				apierr.WriteJSON(writer, receipt)
			}
		})
	}
}

func writeError(writer http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, ErrMissing):
		apierr.Write(writer, http.StatusNotFound, err)
	case errors.Is(err, ErrDeleted):
		apierr.WriteCode(writer, http.StatusGone, "conversation_deleted", err)
	case errors.Is(err, ErrFull):
		apierr.WriteCode(writer, http.StatusConflict, "conversation_pin_limit", err)
	case errors.Is(err, ErrRole):
		apierr.WriteCode(writer, http.StatusConflict, "conversation_role_conflict", err)
	case errors.Is(err, ErrStale):
		apierr.WriteCode(writer, http.StatusConflict, "not_a_direction", err)
	case errors.Is(err, ErrArchived):
		apierr.WriteCode(writer, http.StatusConflict, "conversation_archived", err)
	case errors.Is(err, settings.ErrProfileConflict):
		apierr.WriteCode(writer, http.StatusConflict, "configuration_conflict", err)
	default:
		apierr.Write(writer, http.StatusServiceUnavailable, ErrUnavailable)
	}
}

func Directions[Leader any](handle func(string, http.HandlerFunc), makeDirection func(context.Context, string, string, string, string) (*Leader, error),
	end func(context.Context, string) (bool, error), offer func(context.Context, string) (string, string, string, bool, error)) {
	for _, action := range []string{"make", "start", "end"} {
		handle("POST /api/v1/assistant/directions/{id}/"+action, func(writer http.ResponseWriter, req *http.Request) {
			if !requestrole.Full(req) {
				apierr.Write(writer, http.StatusForbidden, requestrole.ErrAnswerOnly)
				return
			}
			ctx, id := req.Context(), req.PathValue("id")
			if action == "end" {
				ended, err := end(ctx, id)
				if err != nil {
					writeError(writer, err)
					return
				}
				apierr.WriteJSON(writer, struct {
					Ended bool `json:"ended"`
				}{ended})
				return
			}
			var input struct {
				Project string `json:"project"`
				Title   string `json:"title"`
			}
			if req.ContentLength != 0 {
				if err := json.NewDecoder(http.MaxBytesReader(writer, req.Body, 1<<16)).Decode(&input); err != nil {
					apierr.Write(writer, http.StatusBadRequest, err)
					return
				}
			}
			project, newProject, title := strings.TrimSpace(input.Project), "", strings.TrimSpace(input.Title)
			if action == "start" {
				proposed, create, name, found, err := offer(ctx, id)
				if err != nil {
					apierr.Write(writer, http.StatusServiceUnavailable, err)
					return
				}
				if !found {
					apierr.Write(writer, http.StatusNotFound, errors.New("no direction is offered for this conversation: make it one with …/make"))
					return
				}
				if project == "" {
					project, newProject = proposed, create
				}
				if title == "" {
					title = name
				}
			}
			leader, err := makeDirection(ctx, id, project, newProject, title)
			if errors.Is(err, settings.ErrProfileConflict) || errors.Is(err, ErrUnavailable) {
				writeError(writer, err)
			} else if err != nil {
				apierr.Write(writer, http.StatusConflict, err)
			} else {
				apierr.WriteJSON(writer, struct {
					Leader *Leader `json:"leader"`
				}{leader})
			}
		})
	}
}

// ConversationDeleteRoutes registers the conversation deletion preview and delete HTTP routes.
func ConversationDeleteRoutes(
	handle func(string, http.HandlerFunc),
	valid func(string) bool,
	previewCount func(context.Context, string, string) (int, error),
	deleteFn func(context.Context, string, string, bool) (bool, error),
) {
	handle(assistantwire.ConversationDeletePreviewRoute, func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
			return
		}
		id, machine := r.PathValue("id"), r.URL.Query().Get("machine_id")
		if !valid(id) || machine == "" {
			apierr.Write(w, http.StatusBadRequest, i18n.Err("assistant-conversation_delete.invalid"))
			return
		}
		count, err := previewCount(r.Context(), machine, id)
		if errors.Is(err, ErrUnavailable) {
			apierr.Write(w, http.StatusServiceUnavailable, i18n.Err("http-status.unavailable"))
			return
		}
		if err != nil {
			apierr.Call(w, err)
			return
		}
		apierr.WriteJSON(w, map[string]int{"dashboard_count": count})
	})
	handle("DELETE /api/v1/assistant/conversations/{id}", func(w http.ResponseWriter, r *http.Request) {
		if !requestrole.Full(r) {
			apierr.Write(w, http.StatusForbidden, i18n.Err("assistant-model_pick.err_role"))
			return
		}
		var in struct {
			Machine      string `json:"machine_id"`
			EndDirection bool   `json:"end_direction,omitempty"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		directionEnded, err := deleteFn(r.Context(), in.Machine, r.PathValue("id"), in.EndDirection)
		if err != nil {
			var re *rpc.Error
			if errors.As(err, &re) && (re.Code == "bad_request" || re.Code == "not_found") {
				status := http.StatusBadRequest
				if re.Code == "not_found" {
					status = http.StatusNotFound
				}
				apierr.WriteCode(w, status, re.Code, err)
			} else {
				apierr.Call(w, err)
			}
			return
		}
		apierr.WriteJSON(w, DeleteReply(directionEnded))
	})
}

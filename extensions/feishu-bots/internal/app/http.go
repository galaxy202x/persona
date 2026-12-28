package app

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/feishu"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/meeting"
	"github.com/nwverse/persona-extensions/extensions/feishu-bots/internal/store"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	maxAutoJoinBodyBytes = 64 << 10 // 64 KiB

	maxAutoJoinMeetingNoRunes     = 128
	maxAutoJoinTopicRunes         = 256
	maxAutoJoinEventKeyRunes      = 128
	maxAutoJoinBotIDRunes         = 48
	maxAutoJoinPasswordRunes      = 64
	maxAutoJoinSummaryChatIDRunes = 128
)

type autoJoinHTTPRequest struct {
	MeetingNo     string `json:"meeting_no"`
	Topic         string `json:"topic,omitempty"`
	EventKey      string `json:"event_key,omitempty"`
	BotID         string `json:"bot_id,omitempty"`
	Password      string `json:"password,omitempty"`
	SummaryChatID string `json:"summary_chat_id,omitempty"`
}

type autoJoinHTTPResponse struct {
	OK        bool                 `json:"ok"`
	Joined    bool                 `json:"joined"`
	Status    string               `json:"status"`
	Reason    string               `json:"reason,omitempty"`
	BotID     string               `json:"bot_id,omitempty"`
	MeetingID string               `json:"meeting_id,omitempty"`
	Meeting   *store.MeetingRecord `json:"meeting,omitempty"`
}

type httpErrorResponse struct {
	OK    bool   `json:"ok"`
	Code  string `json:"code"`
	Error string `json:"error"`
}

func (s *Service) httpHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/meetings/auto-join", s.handleMeetingsAutoJoin)
	return mux
}

func (s *Service) handleMeetingsAutoJoin(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		writeHTTPJSON(w, http.StatusMethodNotAllowed, httpErrorResponse{
			OK:    false,
			Code:  "method_not_allowed",
			Error: "only POST is allowed",
		})
		return
	}

	if _, ok := requireAllowedCallerRole(r); !ok {
		writeHTTPJSON(w, http.StatusForbidden, httpErrorResponse{
			OK:    false,
			Code:  "forbidden",
			Error: "caller role must be full or extension",
		})
		return
	}

	req, errCode, errMsg, httpStatus := decodeAutoJoinRequest(w, r)
	if httpStatus != 0 {
		writeHTTPJSON(w, httpStatus, httpErrorResponse{
			OK:    false,
			Code:  errCode,
			Error: errMsg,
		})
		return
	}

	s.mu.Lock()
	st := s.store
	mgr := s.meeting
	s.mu.Unlock()
	if st == nil || mgr == nil {
		writeHTTPJSON(w, http.StatusServiceUnavailable, httpErrorResponse{
			OK:    false,
			Code:  "not_initialized",
			Error: "extension is not initialized yet",
		})
		return
	}

	res := mgr.AutoJoinExternal(r.Context(), meeting.ExternalAutoJoinRequest{
		MeetingNo:     req.MeetingNo,
		Topic:         req.Topic,
		EventKey:      req.EventKey,
		BotID:         req.BotID,
		Password:      req.Password,
		SummaryChatID: req.SummaryChatID,
	}, st.ListBots(), s.clientFor)

	writeHTTPJSON(w, http.StatusOK, autoJoinHTTPResponse{
		OK:        true,
		Joined:    res.Joined,
		Status:    res.Status,
		Reason:    res.Reason,
		BotID:     res.BotID,
		MeetingID: res.MeetingID,
		Meeting:   res.Meeting,
	})
}

func decodeAutoJoinRequest(w http.ResponseWriter, r *http.Request) (autoJoinHTTPRequest, string, string, int) {
	var req autoJoinHTTPRequest
	if r.Body == nil {
		return req, "invalid_request", "request body is required", http.StatusBadRequest
	}
	limited := http.MaxBytesReader(w, r.Body, maxAutoJoinBodyBytes)
	raw, err := io.ReadAll(limited)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			return req, "payload_too_large", "request body exceeds 64 KiB limit", http.StatusRequestEntityTooLarge
		}
		return req, "invalid_json", "invalid JSON request body: " + err.Error(), http.StatusBadRequest
	}
	canonical, err := canonicalizeJSONArgs(raw)
	if err != nil {
		if errors.Is(err, errJSONTrailing) {
			return req, "invalid_json", "request body must contain a single JSON object", http.StatusBadRequest
		}
		return req, "invalid_json", "invalid JSON request body: " + err.Error(), http.StatusBadRequest
	}
	dec := json.NewDecoder(bytes.NewReader(canonical))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return req, "invalid_json", "invalid JSON request body: " + err.Error(), http.StatusBadRequest
	}
	var trailing any
	if err := dec.Decode(&trailing); err != io.EOF {
		return req, "invalid_json", "request body must contain a single JSON object", http.StatusBadRequest
	}

	req.MeetingNo = strings.TrimSpace(req.MeetingNo)
	req.Topic = strings.TrimSpace(req.Topic)
	req.EventKey = strings.TrimSpace(req.EventKey)
	req.BotID = strings.TrimSpace(req.BotID)
	req.Password = strings.TrimSpace(req.Password)
	req.SummaryChatID = strings.TrimSpace(req.SummaryChatID)

	if utf8.RuneCountInString(req.MeetingNo) > maxAutoJoinMeetingNoRunes {
		return req, "invalid_meeting_no", "meeting_no exceeds maximum length", http.StatusBadRequest
	}
	if utf8.RuneCountInString(req.Topic) > maxAutoJoinTopicRunes {
		return req, "invalid_topic", "topic exceeds maximum length", http.StatusBadRequest
	}
	if utf8.RuneCountInString(req.EventKey) > maxAutoJoinEventKeyRunes {
		return req, "invalid_event_key", "event_key exceeds maximum length", http.StatusBadRequest
	}
	if utf8.RuneCountInString(req.BotID) > maxAutoJoinBotIDRunes {
		return req, "invalid_bot_id", "bot_id exceeds maximum length", http.StatusBadRequest
	}
	if utf8.RuneCountInString(req.Password) > maxAutoJoinPasswordRunes {
		return req, "invalid_password", "password exceeds maximum length", http.StatusBadRequest
	}
	if utf8.RuneCountInString(req.SummaryChatID) > maxAutoJoinSummaryChatIDRunes {
		return req, "invalid_summary_chat_id", "summary_chat_id exceeds maximum length", http.StatusBadRequest
	}

	if hasControlCharHTTP(req.MeetingNo) || hasControlCharHTTP(req.EventKey) || hasControlCharHTTP(req.BotID) || hasControlCharHTTP(req.Password) || hasControlCharHTTP(req.SummaryChatID) {
		return req, "invalid_request", "control characters are not allowed in identifiers or password", http.StatusBadRequest
	}
	if req.SummaryChatID != "" && !feishu.ValidChatID(req.SummaryChatID) {
		return req, "invalid_summary_chat_id", "summary_chat_id must be a valid Feishu chat_id starting with oc_", http.StatusBadRequest
	}

	extracted := feishu.ExtractMeetingNo(req.MeetingNo)
	if extracted == "" {
		return req, "invalid_meeting_no", "meeting_no must contain a valid 9-digit Feishu meeting number", http.StatusBadRequest
	}
	req.MeetingNo = extracted
	return req, "", "", 0
}

func hasControlCharHTTP(s string) bool {
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return true
		}
	}
	return false
}

// roleHeaderValues returns all values sent for X-Persona-Role, including any non-canonical map keys.
func roleHeaderValues(h http.Header) []string {
	roles := h.Values(wire.HeaderRole)
	var merged []string
	for k, vals := range h {
		if k == wire.HeaderRole || !strings.EqualFold(k, wire.HeaderRole) {
			continue
		}
		if merged == nil {
			merged = append([]string(nil), roles...)
		}
		merged = append(merged, vals...)
	}
	if merged != nil {
		return merged
	}
	return roles
}

// requireAllowedCallerRole fails closed unless X-Persona-Role is present as a single header
// equal to "full" or "extension".
func requireAllowedCallerRole(r *http.Request) (string, bool) {
	roles := roleHeaderValues(r.Header)
	if len(roles) != 1 {
		return "", false
	}
	role := strings.TrimSpace(roles[0])
	switch role {
	case "full", "extension":
		return role, true
	default:
		return "", false
	}
}

func writeHTTPJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

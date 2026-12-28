package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	DomainFeishu = "https://open.feishu.cn"
	DomainLark   = "https://open.larksuite.com"

	responseLimit = 2 << 20
)

// ResolveDomain maps shorthand domain names ("feishu", "lark") to official Open Platform origins.
func ResolveDomain(domain string) string {
	switch strings.ToLower(strings.TrimSpace(domain)) {
	case "", "feishu":
		return DomainFeishu
	case "lark":
		return DomainLark
	default:
		u, err := url.Parse(strings.TrimSpace(domain))
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
			return DomainFeishu
		}
		return u.Scheme + "://" + u.Host
	}
}

// APIError is a non-zero business error returned by the Feishu Open Platform.
type APIError struct {
	Op   string
	Code int
	Msg  string
}

func (e *APIError) Error() string {
	return fmt.Sprintf("feishu %s: code=%d msg=%s", e.Op, e.Code, e.Msg)
}

// Client calls Feishu Open Platform REST endpoints using an auto-refreshed tenant access token.
type Client struct {
	appID     string
	appSecret string
	domain    string
	http      *http.Client

	mu         sync.Mutex
	token      string
	expires    time.Time
	refresh    chan struct{}
	generation uint64
	now        func() time.Time
}

// NewClient constructs a Client for one Feishu app.
func NewClient(appID, appSecret, domain string) *Client {
	return &Client{
		appID:     strings.TrimSpace(appID),
		appSecret: strings.TrimSpace(appSecret),
		domain:    ResolveDomain(domain),
		http: &http.Client{
			Timeout: 30 * time.Second,
			// Open Platform endpoints never legitimately redirect. Following a 3xx
			// could forward the Bearer token or app secret to another listener on
			// the same host, so return the redirect response to the caller.
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		},
	}
}

// WithHTTP replaces the underlying HTTP client (primarily for tests).
func (c *Client) WithHTTP(h *http.Client) *Client {
	if h != nil {
		c.http = h
	}
	return c
}

// WithBaseURL overrides the API origin directly (used in unit tests).
func (c *Client) WithBaseURL(base string) *Client {
	if b := strings.TrimRight(strings.TrimSpace(base), "/"); b != "" {
		c.domain = b
	}
	return c
}

func (c *Client) AppID() string  { return c.appID }
func (c *Client) Domain() string { return c.domain }

func (c *Client) nowTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func tokenTTL(expireSec int) time.Duration {
	switch {
	case expireSec <= 0:
		return 60 * time.Second
	case expireSec > 360:
		return time.Duration(expireSec-300) * time.Second
	case expireSec > 60:
		return 60 * time.Second
	case expireSec > 5:
		return time.Duration(expireSec-5) * time.Second
	default:
		return time.Duration(expireSec) * time.Second
	}
}

var feishuPageTokenParamRe = regexp.MustCompile(`(?i)([?&]page_token=)[^&\s"'<>]+`)

func redactFeishuText(s string, secrets ...string) string {
	out := feishuPageTokenParamRe.ReplaceAllString(s, "${1}[REDACTED]")
	for _, secret := range secrets {
		if sec := strings.TrimSpace(secret); sec != "" {
			out = strings.ReplaceAll(out, sec, "[REDACTED]")
		}
	}
	return out
}

func redactFeishuError(err error, secrets ...string) error {
	if err == nil {
		return nil
	}
	var ue *url.Error
	if errors.As(err, &ue) && ue != nil {
		redURL := redactFeishuText(ue.URL, secrets...)
		redInner := redactFeishuError(ue.Err, secrets...)
		if redURL != ue.URL || redInner != ue.Err {
			return &url.Error{Op: ue.Op, URL: redURL, Err: redInner}
		}
		return err
	}
	var ae *APIError
	if errors.As(err, &ae) && ae != nil {
		redMsg := redactFeishuText(ae.Msg, secrets...)
		if redMsg != ae.Msg {
			return &APIError{Op: ae.Op, Code: ae.Code, Msg: redMsg}
		}
		return err
	}
	orig := err.Error()
	red := redactFeishuText(orig, secrets...)
	if red != orig {
		return errors.New(red)
	}
	return err
}

func (c *Client) tenantToken(ctx context.Context, force bool) (string, error) {
	tok, _, err := c.tenantTokenGen(ctx, force, 0)
	return tok, err
}

func (c *Client) tenantTokenGen(ctx context.Context, force bool, failedGen uint64) (string, uint64, error) {
	var waited bool
	var seenGen uint64
	for {
		if err := ctx.Err(); err != nil {
			return "", 0, err
		}
		c.mu.Lock()
		if force && failedGen > 0 && c.generation > failedGen {
			// Another caller already rotated past the invalidated token generation.
			force = false
		}
		if waited && c.generation != seenGen {
			// The in-flight refresh we waited on succeeded.
			force = false
		}
		if pending := c.refresh; pending != nil {
			waited = true
			seenGen = c.generation
			c.mu.Unlock()
			select {
			case <-ctx.Done():
				return "", 0, ctx.Err()
			case <-pending:
				continue
			}
		}
		if !force && c.token != "" && c.nowTime().Before(c.expires) {
			tok, gen := c.token, c.generation
			c.mu.Unlock()
			return tok, gen, nil
		}
		pending := make(chan struct{})
		c.refresh = pending
		c.mu.Unlock()

		var (
			tok       string
			ttl       time.Duration
			err       error
			gen       uint64
			completed bool
		)
		func() {
			defer func() {
				c.mu.Lock()
				if completed && err == nil && tok != "" {
					c.token = tok
					c.expires = c.nowTime().Add(ttl)
					c.generation++
					gen = c.generation
				}
				c.refresh = nil
				close(pending)
				c.mu.Unlock()
			}()
			tok, ttl, err = c.fetchTenantToken(ctx)
			completed = true
		}()
		return tok, gen, err
	}
}

func (c *Client) fetchTenantToken(ctx context.Context) (string, time.Duration, error) {
	body, _ := json.Marshal(map[string]string{
		"app_id":     c.appID,
		"app_secret": c.appSecret,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.domain+"/open-apis/auth/v3/tenant_access_token/internal", bytes.NewReader(body))
	if err != nil {
		return "", 0, redactFeishuError(err, c.appSecret)
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := c.http.Do(req)
	if err != nil {
		return "", 0, redactFeishuError(err, c.appSecret)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return "", 0, fmt.Errorf("feishu token: HTTP %d: %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}

	var out struct {
		Code   int    `json:"code"`
		Msg    string `json:"msg"`
		Token  string `json:"tenant_access_token"`
		Expire int    `json:"expire"`
	}
	if err := decodeJSON(resp.Body, &out); err != nil {
		return "", 0, fmt.Errorf("feishu token: HTTP %d: %w", resp.StatusCode, err)
	}
	if out.Code != 0 || out.Token == "" {
		return "", 0, redactFeishuError(&APIError{Op: "tenant_token", Code: out.Code, Msg: out.Msg}, c.appSecret)
	}
	return out.Token, tokenTTL(out.Expire), nil
}

func (c *Client) call(ctx context.Context, op, method, path string, in, out any) error {
	return c.callWithToken(ctx, "", op, method, path, in, out)
}

func (c *Client) callAsUser(ctx context.Context, userToken, op, method, path string, in, out any) error {
	if strings.TrimSpace(userToken) == "" {
		return fmt.Errorf("feishu %s: user access token is required", op)
	}
	return c.callWithToken(ctx, strings.TrimSpace(userToken), op, method, path, in, out)
}

func (c *Client) callWithToken(ctx context.Context, explicitToken, op, method, path string, in, out any) error {
	var payload []byte
	if in != nil {
		var err error
		payload, err = json.Marshal(in)
		if err != nil {
			return err
		}
	}

	var lastGen uint64
	for attempt := 0; attempt < 2; attempt++ {
		tok := explicitToken
		if tok == "" {
			var err error
			tok, lastGen, err = c.tenantTokenGen(ctx, attempt > 0, lastGen)
			if err != nil {
				return err
			}
		}

		var bodyReader io.Reader
		if len(payload) > 0 {
			bodyReader = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, c.domain+path, bodyReader)
		if err != nil {
			return redactFeishuError(err, c.appSecret, tok)
		}
		req.Header.Set("Authorization", "Bearer "+tok)
		if len(payload) > 0 {
			req.Header.Set("Content-Type", "application/json; charset=utf-8")
		}
		resp, err := c.http.Do(req)
		if err != nil {
			return redactFeishuError(err, c.appSecret, tok)
		}
		raw, readErr := io.ReadAll(io.LimitReader(resp.Body, responseLimit+1))
		resp.Body.Close()
		if readErr != nil {
			return redactFeishuError(readErr, c.appSecret, tok)
		}
		if len(raw) > responseLimit {
			return fmt.Errorf("feishu %s: response exceeded %d bytes", op, responseLimit)
		}
		if resp.StatusCode >= 300 && resp.StatusCode < 400 {
			return fmt.Errorf("feishu %s: HTTP %d: %s", op, resp.StatusCode, http.StatusText(resp.StatusCode))
		}

		var env struct {
			Code int             `json:"code"`
			Msg  string          `json:"msg"`
			Data json.RawMessage `json:"data"`
			Bot  json.RawMessage `json:"bot"`
		}
		if err := json.Unmarshal(raw, &env); err != nil {
			return fmt.Errorf("feishu %s: HTTP %d: %w", op, resp.StatusCode, err)
		}
		if env.Code != 0 {
			// Retry once with a fresh tenant token when expired/invalid.
			if explicitToken == "" && attempt == 0 && (env.Code == 99991663 || env.Code == 99991664 || env.Code == 99991661) {
				continue
			}
			return redactFeishuError(&APIError{Op: op, Code: env.Code, Msg: env.Msg}, c.appSecret, tok)
		}
		if out != nil {
			target := env.Data
			if len(target) == 0 && len(env.Bot) > 0 {
				target = raw
			}
			if len(target) > 0 {
				if err := json.Unmarshal(target, out); err != nil {
					return fmt.Errorf("feishu %s: decode response: %w", op, err)
				}
			}
		}
		return nil
	}
	return fmt.Errorf("feishu %s: exhausted retries", op)
}

func decodeJSON(r io.Reader, out any) error {
	raw, err := io.ReadAll(io.LimitReader(r, responseLimit+1))
	if err != nil {
		return err
	}
	if len(raw) > responseLimit {
		return fmt.Errorf("response exceeded %d bytes", responseLimit)
	}
	return json.Unmarshal(raw, out)
}

// BotInfo describes a Feishu bot identity from GET /open-apis/bot/v3/info.
type BotInfo struct {
	OpenID  string `json:"open_id"`
	AppName string `json:"app_name"`
}

func (c *Client) BotInfo(ctx context.Context) (BotInfo, error) {
	var out struct {
		Bot BotInfo `json:"bot"`
	}
	if err := c.call(ctx, "bot_info", http.MethodGet, "/open-apis/bot/v3/info", nil, &out); err != nil {
		return BotInfo{}, err
	}
	return out.Bot, nil
}

// SendMessage posts a message into a chat or user DM.
func (c *Client) SendMessage(ctx context.Context, receiveIDType, receiveID, msgType, content, uuid string) (string, error) {
	in := map[string]string{
		"receive_id": receiveID,
		"msg_type":   msgType,
		"content":    content,
	}
	if strings.TrimSpace(uuid) != "" {
		in["uuid"] = strings.TrimSpace(uuid)
	}
	var out struct {
		MessageID string `json:"message_id"`
	}
	path := "/open-apis/im/v1/messages?receive_id_type=" + url.QueryEscape(receiveIDType)
	if err := c.call(ctx, "send_message", http.MethodPost, path, in, &out); err != nil {
		return "", err
	}
	return out.MessageID, nil
}

// ReplyMessage replies to an existing message (optionally inside its thread).
func (c *Client) ReplyMessage(ctx context.Context, messageID, msgType, content string, inThread bool, uuid string) (string, error) {
	in := map[string]any{
		"msg_type":        msgType,
		"content":         content,
		"reply_in_thread": inThread,
	}
	if strings.TrimSpace(uuid) != "" {
		in["uuid"] = strings.TrimSpace(uuid)
	}
	var out struct {
		MessageID string `json:"message_id"`
	}
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/reply"
	if err := c.call(ctx, "reply_message", http.MethodPost, path, in, &out); err != nil {
		return "", err
	}
	return out.MessageID, nil
}

// UpdateCard patches an interactive card message in place.
func (c *Client) UpdateCard(ctx context.Context, messageID, cardJSON string) error {
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID)
	return c.call(ctx, "update_card", http.MethodPatch, path, map[string]string{"content": cardJSON}, nil)
}

// AddReaction adds an emoji reaction (e.g. "OnIt", "DONE") to messageID and returns reaction_id.
func (c *Client) AddReaction(ctx context.Context, messageID, emojiType string) (string, error) {
	in := map[string]any{
		"reaction_type": map[string]string{"emoji_type": emojiType},
	}
	var out struct {
		ReactionID string `json:"reaction_id"`
	}
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/reactions"
	if err := c.call(ctx, "add_reaction", http.MethodPost, path, in, &out); err != nil {
		return "", err
	}
	return out.ReactionID, nil
}

// DeleteReaction removes a reaction previously added by the bot.
func (c *Client) DeleteReaction(ctx context.Context, messageID, reactionID string) error {
	if strings.TrimSpace(reactionID) == "" {
		return nil
	}
	path := "/open-apis/im/v1/messages/" + url.PathEscape(messageID) + "/reactions/" + url.PathEscape(reactionID)
	return c.call(ctx, "delete_reaction", http.MethodDelete, path, nil, nil)
}

// ChatInfo holds metadata for a Feishu group chat.
type ChatInfo struct {
	ChatID      string `json:"chat_id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	ChatMode    string `json:"chat_mode"` // "group" or "topic"
}

// GetChat fetches chat name, description, and mode (group vs topic).
func (c *Client) GetChat(ctx context.Context, chatID string) (ChatInfo, error) {
	var out struct {
		Name        string `json:"name"`
		Description string `json:"description"`
		ChatMode    string `json:"chat_mode"`
	}
	path := "/open-apis/im/v1/chats/" + url.PathEscape(chatID)
	if err := c.call(ctx, "get_chat", http.MethodGet, path, nil, &out); err != nil {
		return ChatInfo{}, err
	}
	return ChatInfo{
		ChatID:      chatID,
		Name:        out.Name,
		Description: out.Description,
		ChatMode:    out.ChatMode,
	}, nil
}

// ListChats lists chats the bot belongs to (one page, up to 100).
func (c *Client) ListChats(ctx context.Context, pageToken string) ([]ChatInfo, string, error) {
	path := "/open-apis/im/v1/chats?page_size=100"
	if strings.TrimSpace(pageToken) != "" {
		path += "&page_token=" + url.QueryEscape(pageToken)
	}
	var out struct {
		Items     []ChatInfo `json:"items"`
		HasMore   bool       `json:"has_more"`
		PageToken string     `json:"page_token"`
	}
	if err := c.call(ctx, "list_chats", http.MethodGet, path, nil, &out); err != nil {
		return nil, "", err
	}
	if !out.HasMore {
		out.PageToken = ""
	}
	return out.Items, out.PageToken, nil
}

// ChatMessage is a lightweight message row returned by ListChatMessages.
type ChatMessage struct {
	MessageID  string `json:"message_id"`
	RootID     string `json:"root_id"`
	ThreadID   string `json:"thread_id"`
	MsgType    string `json:"msg_type"`
	CreateTime string `json:"create_time"`
	Sender     struct {
		ID         string `json:"id"`
		SenderType string `json:"sender_type"`
	} `json:"sender"`
	Body struct {
		Content string `json:"content"`
	} `json:"body"`
}

// ListChatMessages fetches the latest messages of a chat for initial triage context.
func (c *Client) ListChatMessages(ctx context.Context, chatID string, pageSize int) ([]ChatMessage, error) {
	if pageSize <= 0 || pageSize > 50 {
		pageSize = 20
	}
	path := fmt.Sprintf("/open-apis/im/v1/messages?container_id_type=chat&container_id=%s&sort_type=ByCreateTimeDesc&page_size=%d",
		url.QueryEscape(chatID), pageSize)
	var out struct {
		Items []ChatMessage `json:"items"`
	}
	if err := c.call(ctx, "list_messages", http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	return out.Items, nil
}

const (
	codeMeetingNotExist    = 121005 // transient invite->join race on POST /open-apis/vc/v1/bots/join
	meetingJoinMaxAttempts = 4
	meetingJoinRetryWait   = 1500 * time.Millisecond
)

var joinRetrySleep = func(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// BotJoinMeeting joins a live meeting via invite (callID + meetingNo) or meeting number (meetingNo).
// Feishu's join_type=1 requires join_identify.meeting_no even when echoing back an invite call_id,
// and invites may race with room setup (code 121005), which is retried up to 4 attempts.
func (c *Client) BotJoinMeeting(ctx context.Context, callID, meetingNo, password string) (string, error) {
	cid := strings.TrimSpace(callID)
	no := strings.TrimSpace(meetingNo)
	if cid == "" && no == "" {
		return "", errors.New("feishu bot_join: call_id or meeting_no is required")
	}
	in := map[string]any{"join_type": 1}
	if no != "" {
		in["join_identify"] = map[string]string{"meeting_no": no}
	}
	if cid != "" {
		in["call_id"] = cid
	}
	if pw := strings.TrimSpace(password); pw != "" {
		in["password"] = pw
	}

	maxAttempts := 1
	if cid != "" {
		maxAttempts = meetingJoinMaxAttempts
	}

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		var out struct {
			MeetingID string `json:"meeting_id"`
			ID        string `json:"id"`
			Meeting   struct {
				ID string `json:"id"`
			} `json:"meeting"`
		}
		err := c.call(ctx, "bot_join_meeting", http.MethodPost, "/open-apis/vc/v1/bots/join", in, &out)
		if err == nil {
			for _, id := range []string{out.MeetingID, out.Meeting.ID, out.ID} {
				if strings.TrimSpace(id) != "" {
					return strings.TrimSpace(id), nil
				}
			}
			return "", errors.New("feishu bot_join_meeting: missing meeting_id in response")
		}
		lastErr = err
		var apiErr *APIError
		if errors.As(err, &apiErr) && apiErr.Code == codeMeetingNotExist && attempt < maxAttempts {
			if sleepErr := joinRetrySleep(ctx, meetingJoinRetryWait); sleepErr != nil {
				return "", sleepErr
			}
			continue
		}
		return "", err
	}
	return "", lastErr
}

// BotLeaveMeeting leaves a live meeting.
func (c *Client) BotLeaveMeeting(ctx context.Context, meetingID string) error {
	if strings.TrimSpace(meetingID) == "" {
		return nil
	}
	err := c.call(ctx, "bot_leave_meeting", http.MethodPost, "/open-apis/vc/v1/bots/leave", map[string]string{"meeting_id": meetingID}, nil)
	var apiErr *APIError
	if errors.As(err, &apiErr) && (apiErr.Code == 131006 || apiErr.Code == 121104) {
		return nil
	}
	return err
}

// BotMeetingMessage posts a short text notice into the meeting chat.
func (c *Client) BotMeetingMessage(ctx context.Context, meetingID, text, uuid string) error {
	in := map[string]string{
		"meeting_id": strings.TrimSpace(meetingID),
		"msg_type":   "text",
		"content":    strings.TrimSpace(text),
	}
	if strings.TrimSpace(uuid) != "" {
		in["uuid"] = strings.TrimSpace(uuid)
	}
	return c.call(ctx, "bot_meeting_message", http.MethodPost, "/open-apis/vc/v1/bots/message", in, nil)
}

// BotMeetingReaction sends an in-meeting emoji feedback reaction (e.g. "OK", "THUMBSUP", "Get")
// via POST /open-apis/vc/v1/bots/message with msg_type="reaction" (scope vc:meeting.message:write).
func (c *Client) BotMeetingReaction(ctx context.Context, meetingID, emojiKey, uuid string) error {
	mid := strings.TrimSpace(meetingID)
	key := strings.TrimSpace(emojiKey)
	if mid == "" || key == "" {
		return errors.New("feishu bot_meeting_reaction: meeting_id and emoji_key are required")
	}
	in := map[string]string{
		"meeting_id": mid,
		"msg_type":   "reaction",
		"content":    key,
	}
	if strings.TrimSpace(uuid) != "" {
		in["uuid"] = strings.TrimSpace(uuid)
	}
	return c.call(ctx, "bot_meeting_reaction", http.MethodPost, "/open-apis/vc/v1/bots/message", in, nil)
}

// MeetingEvent represents a single caption / chat / lifecycle item returned by GET /open-apis/vc/v1/bots/events.
type MeetingEvent struct {
	EventID   string `json:"event_id"`
	EventType string `json:"event_type"`
	Timestamp string `json:"timestamp"`
	Payload   struct {
		ActivityEventType string `json:"activity_event_type"`
		EventType         string `json:"event_type"`
		SpeakerName       string `json:"speaker_name"`
		SpeakerOpenID     string `json:"speaker_open_id"`
		SenderName        string `json:"sender_name"`
		SenderOpenID      string `json:"sender_open_id"`
		SenderType        string `json:"sender_type"`
		IsBot             bool   `json:"is_bot"`
		Text              string `json:"text"`
		Content           string `json:"content"`
	} `json:"payload"`
}

// PollMeetingEvents polls incremental in-meeting captions and lifecycle events.
func (c *Client) PollMeetingEvents(ctx context.Context, meetingID, pageToken string) ([]MeetingEvent, string, error) {
	path := "/open-apis/vc/v1/bots/events?meeting_id=" + url.QueryEscape(meetingID) + "&page_size=50"
	if strings.TrimSpace(pageToken) != "" {
		path += "&page_token=" + url.QueryEscape(pageToken)
	}
	var out struct {
		Items     []MeetingEvent `json:"items"`
		PageToken string         `json:"page_token"`
	}
	if err := c.call(ctx, "bot_meeting_events", http.MethodGet, path, nil, &out); err != nil {
		return nil, pageToken, err
	}
	next := out.PageToken
	if next == "" {
		next = pageToken
	}
	return out.Items, next, nil
}

// PollMeetingActivities polls GET /open-apis/vc/v1/bots/events and normalizes both
// Feishu's production `events` array (transcript_received_items / chat_received_items)
// and flat `items` responses into MeetingActivityEvent records.
func (c *Client) PollMeetingActivities(ctx context.Context, meetingID, pageToken string) ([]MeetingActivityEvent, string, bool, error) {
	path := "/open-apis/vc/v1/bots/events?meeting_id=" + url.QueryEscape(meetingID) + "&page_size=50"
	if strings.TrimSpace(pageToken) != "" {
		path += "&page_token=" + url.QueryEscape(pageToken)
	}
	var raw json.RawMessage
	if err := c.call(ctx, "bot_meeting_events", http.MethodGet, path, nil, &raw); err != nil {
		return nil, pageToken, false, err
	}
	if len(raw) > maxActivityPayloadBytes {
		return nil, pageToken, false, fmt.Errorf("feishu bot_meeting_events: payload exceeds %d bytes", maxActivityPayloadBytes)
	}
	var data struct {
		Meeting struct {
			Status json.RawMessage `json:"status"`
		} `json:"meeting"`
		Status    json.RawMessage      `json:"status"`
		PageToken string               `json:"page_token"`
		Events    []activityPayloadRaw `json:"events"`
		Items     []activityPayloadRaw `json:"items"`
	}
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &data); err != nil {
			return nil, pageToken, false, fmt.Errorf("feishu bot_meeting_events: %w", err)
		}
	}
	next := strings.TrimSpace(data.PageToken)
	if next == "" {
		next = pageToken
	}
	entries := data.Events
	if len(entries) == 0 && len(data.Items) > 0 {
		entries = data.Items
	}
	ended := IsEndedMeetingStatus(firstNonEmptyStr(rawJSONString(data.Meeting.Status), rawJSONString(data.Status)))
	var out []MeetingActivityEvent
	for _, entry := range entries {
		for _, act := range normalizeActivityPayload("", meetingID, "poll", entry) {
			if act.IsEnded {
				ended = true
			}
			out = append(out, act)
		}
	}
	return out, next, ended, nil
}

// MeetingParticipant represents one participant returned by GET /open-apis/vc/v1/meetings/:meeting_id.
type MeetingParticipant struct {
	Name   string
	OpenID string
	IsBot  bool
}

type rawMeetingParticipant struct {
	ID         json.RawMessage `json:"id"`
	OpenID     string          `json:"open_id"`
	UserName   string          `json:"user_name"`
	Name       string          `json:"name"`
	UserType   json.RawMessage `json:"user_type"`
	SenderType json.RawMessage `json:"sender_type"`
	IsBot      bool            `json:"is_bot"`
}

// GetMeetingParticipants fetches participants for meetingID from
// GET /open-apis/vc/v1/meetings/<meeting_id>?with_participants=true&user_id_type=open_id
// using c.call (tenant token, no 3xx redirects). It tolerates both nested
// data.meeting.participants and top-level data.participants response layouts.
func (c *Client) GetMeetingParticipants(ctx context.Context, meetingID string) ([]MeetingParticipant, error) {
	mid := strings.TrimSpace(meetingID)
	if mid == "" {
		return nil, errors.New("feishu get_meeting_participants: meeting_id is required")
	}
	path := "/open-apis/vc/v1/meetings/" + url.PathEscape(mid) + "?with_participants=true&user_id_type=open_id"
	var out struct {
		Meeting *struct {
			Participants []rawMeetingParticipant `json:"participants"`
		} `json:"meeting"`
		Participants []rawMeetingParticipant `json:"participants"`
	}
	if err := c.call(ctx, "get_meeting_participants", http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	rawList := out.Participants
	if out.Meeting != nil && len(out.Meeting.Participants) > 0 {
		rawList = out.Meeting.Participants
	}
	participants := make([]MeetingParticipant, 0, len(rawList))
	for _, p := range rawList {
		name := firstNonEmptyStr(p.UserName, p.Name)
		oid := firstNonEmptyStr(p.OpenID, extractRawOpenID(p.ID))
		if name == "" && oid == "" {
			continue
		}
		uType := strings.ToLower(firstNonEmptyStr(rawJSONString(p.SenderType), rawJSONString(p.UserType)))
		participants = append(participants, MeetingParticipant{
			Name:   name,
			OpenID: oid,
			IsBot:  p.IsBot || isBotSenderType(uType),
		})
	}
	return participants, nil
}

// CalendarMeeting represents one upcoming Feishu VC meeting on the user's primary calendar.
type CalendarMeeting struct {
	EventID   string
	Summary   string
	MeetingNo string
	URL       string
	StartAt   time.Time
	EndAt     time.Time
	Status    string
}

// PrimaryCalendarIDAsUser fetches the primary calendar ID using a user access token.
func (c *Client) PrimaryCalendarIDAsUser(ctx context.Context, userToken string) (string, error) {
	var out struct {
		Calendars []struct {
			Calendar struct {
				CalendarID string `json:"calendar_id"`
			} `json:"calendar"`
		} `json:"calendars"`
	}
	if err := c.callAsUser(ctx, userToken, "calendar_primary", http.MethodPost, "/open-apis/calendar/v4/calendars/primary?user_id_type=open_id", nil, &out); err != nil {
		return "", err
	}
	for _, item := range out.Calendars {
		if id := strings.TrimSpace(item.Calendar.CalendarID); id != "" {
			return id, nil
		}
	}
	return "", errors.New("feishu calendar_primary: no calendar returned")
}

// UpcomingMeetingsAsUser lists Feishu VC meetings overlapping [from, to].
func (c *Client) UpcomingMeetingsAsUser(ctx context.Context, userToken, calendarID string, from, to time.Time) ([]CalendarMeeting, error) {
	path := fmt.Sprintf("/open-apis/calendar/v4/calendars/%s/events/instance_view?start_time=%d&end_time=%d",
		url.PathEscape(calendarID), from.Unix(), to.Unix())
	var out struct {
		Items []struct {
			EventID   string `json:"event_id"`
			Summary   string `json:"summary"`
			Status    string `json:"status"`
			StartTime struct {
				Timestamp string `json:"timestamp"`
			} `json:"start_time"`
			EndTime struct {
				Timestamp string `json:"timestamp"`
			} `json:"end_time"`
			VChat struct {
				VCType     string `json:"vc_type"`
				MeetingURL string `json:"meeting_url"`
			} `json:"vchat"`
		} `json:"items"`
	}
	if err := c.callAsUser(ctx, userToken, "calendar_meetings", http.MethodGet, path, nil, &out); err != nil {
		return nil, err
	}
	var meetings []CalendarMeeting
	for _, item := range out.Items {
		if strings.EqualFold(item.Status, "cancelled") {
			continue
		}
		startSec, _ := strconv.ParseInt(strings.TrimSpace(item.StartTime.Timestamp), 10, 64)
		endSec, _ := strconv.ParseInt(strings.TrimSpace(item.EndTime.Timestamp), 10, 64)
		if startSec <= 0 || endSec <= 0 {
			continue
		}
		meetingNo := ExtractMeetingNo(item.VChat.MeetingURL)
		if meetingNo == "" {
			continue
		}
		meetings = append(meetings, CalendarMeeting{
			EventID:   item.EventID,
			Summary:   strings.TrimSpace(item.Summary),
			MeetingNo: meetingNo,
			URL:       item.VChat.MeetingURL,
			StartAt:   time.Unix(startSec, 0).UTC(),
			EndAt:     time.Unix(endSec, 0).UTC(),
			Status:    item.Status,
		})
	}
	return meetings, nil
}

// ExtractMeetingNo extracts the trailing 9-digit Feishu meeting number from a VC link or raw input.
func ExtractMeetingNo(raw string) string {
	var digits strings.Builder
	for _, r := range raw {
		if r >= '0' && r <= '9' {
			digits.WriteRune(r)
		}
	}
	s := digits.String()
	if len(s) < 9 {
		return ""
	}
	return s[len(s)-9:]
}

// BuildMarkdownCard constructs a clean Feishu Card JSON 2.0 interactive card.
func BuildMarkdownCard(title, template, markdown string, buttons ...CardButton) string {
	if strings.TrimSpace(template) == "" {
		template = "blue"
	}
	elements := []any{
		map[string]any{
			"tag":     "markdown",
			"content": markdown,
		},
	}
	if len(buttons) > 0 {
		var cols []any
		for _, btn := range buttons {
			btnType := btn.Type
			if btnType == "" {
				btnType = "default"
			}
			cols = append(cols, map[string]any{
				"tag":    "column",
				"width":  "auto",
				"weight": 1,
				"elements": []any{
					map[string]any{
						"tag":  "button",
						"type": btnType,
						"text": map[string]any{"tag": "plain_text", "content": btn.Text},
						"behaviors": []any{
							map[string]any{
								"type":  "callback",
								"value": btn.Value,
							},
						},
					},
				},
			})
		}
		elements = append(elements, map[string]any{
			"tag":                "column_set",
			"flex_mode":          "flow",
			"horizontal_align":   "left",
			"horizontal_spacing": "8px",
			"columns":            cols,
		})
	}
	card := map[string]any{
		"schema": "2.0",
		"config": map[string]any{"wide_screen_mode": true},
		"header": map[string]any{
			"title":    map[string]any{"tag": "plain_text", "content": title},
			"template": template,
		},
		"body": map[string]any{"elements": elements},
	}
	// Use an encoder with HTML escaping disabled so native Feishu Card 2.0
	// mention tags (<at id=ou_xxx></at>) serialize verbatim rather than \u003cat...
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(card)
	return strings.TrimSuffix(buf.String(), "\n")
}

// CardButton defines one callback button on a Card JSON 2.0 card.
type CardButton struct {
	Text  string
	Type  string // "primary", "default", "danger"
	Value map[string]string
}

// TextContent encodes a Feishu plain-text message body.
func TextContent(text string) string {
	b, _ := json.Marshal(map[string]string{"text": text})
	return string(b)
}

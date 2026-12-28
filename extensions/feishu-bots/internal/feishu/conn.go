package feishu

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"

	"github.com/coder/websocket"
)

// Handler receives one decoded Feishu event or card callback JSON payload.
// Returning a non-nil response marshals it back as the callback data (e.g. card toast or updated card).
type Handler func(ctx context.Context, payload []byte) (any, error)

// ConnState describes the live long-connection status of a bot instance.
type ConnState struct {
	Connected bool      `json:"connected"`
	Since     time.Time `json:"since,omitzero"`
	LastEvent time.Time `json:"last_event,omitzero"`
	Error     string    `json:"error,omitempty"`
}

type wsClientConfig struct {
	PingInterval int `json:"PingInterval,omitempty"`
}

// Conn maintains a persistent Feishu WebSocket connection with automatic reconnect,
// ping/pong keepalive, and multi-fragment frame reassembly.
type Conn struct {
	api     *Client
	handler Handler
	logf    func(string, ...any)

	mu           sync.Mutex
	state        ConnState
	ping         time.Duration
	parts        map[string]*partialFrame
	partialBytes int
	now          func() time.Time
}

type partialFrame struct {
	bufs      [][]byte
	bytes     int
	at        time.Time
	createdAt time.Time
}

const (
	defaultPingInterval  = 2 * time.Minute
	minPingInterval      = 5 * time.Second
	maxPingInterval      = 10 * time.Minute
	pongGrace            = 5 * time.Second
	minReconnectBackoff  = 2 * time.Second
	maxReconnectBackoff  = time.Minute
	partialIdleTTL       = 30 * time.Second
	partialMaxAge        = 2 * time.Minute
	maxPartialParts      = 256
	maxCombinedBytes     = 16 << 20
	maxPartialTotalBytes = 32 << 20
	maxPartialMessages   = 64
	maxConcurrentFrames  = 8

	maxActivityItemsPerPayload  = 512
	maxActivityMentionsPerItem  = 64
	maxActivityPayloadBytes     = responseLimit
	maxMeetingEventPayloadBytes = 1 << 20
	maxActivityJSONDepth        = 64
)

// NewConn creates a long-connection runner for api.
func NewConn(api *Client, handler Handler, logf func(string, ...any)) *Conn {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	return &Conn{
		api:     api,
		handler: handler,
		logf:    logf,
		ping:    defaultPingInterval,
		parts:   map[string]*partialFrame{},
		now:     time.Now,
	}
}

func (c *Conn) nowTime() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

// State returns a snapshot of the current connection state.
func (c *Conn) State() ConnState {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// Run connects and reconnects until ctx is cancelled.
func (c *Conn) Run(ctx context.Context) {
	backoff := minReconnectBackoff
	lastErr := ""
	for ctx.Err() == nil {
		start := time.Now()
		err := c.runOnce(ctx)
		if ctx.Err() != nil {
			return
		}
		if time.Since(start) > time.Minute {
			backoff = minReconnectBackoff
		}
		c.mu.Lock()
		c.state.Connected = false
		c.state.Since = time.Now()
		if err != nil {
			c.state.Error = err.Error()
		}
		c.mu.Unlock()
		if err != nil && err.Error() != lastErr {
			c.logf("feishu-bots [%s]: ws disconnected: %v", c.api.AppID(), err)
			lastErr = err.Error()
		}
		wait := backoff + time.Duration(rand.Int64N(int64(time.Second)))
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		backoff = min(backoff*2, maxReconnectBackoff)
	}
}

func (c *Conn) fetchEndpoint(ctx context.Context) (string, *wsClientConfig, error) {
	body, _ := json.Marshal(map[string]string{
		"AppID":     c.api.appID,
		"AppSecret": c.api.appSecret,
	})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.api.domain+"/callback/ws/endpoint", bytes.NewReader(body))
	if err != nil {
		return "", nil, redactFeishuError(err, c.api.appSecret)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("locale", "zh")
	resp, err := c.api.http.Do(req)
	if err != nil {
		return "", nil, redactFeishuError(err, c.api.appSecret)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		return "", nil, fmt.Errorf("endpoint HTTP %d: %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}

	var out struct {
		Code int    `json:"code"`
		Msg  string `json:"msg"`
		Data *struct {
			URL          string          `json:"URL"`
			ClientConfig *wsClientConfig `json:"ClientConfig"`
		} `json:"data"`
	}
	if err := decodeJSON(resp.Body, &out); err != nil {
		return "", nil, fmt.Errorf("endpoint HTTP %d: %w", resp.StatusCode, err)
	}
	if out.Code != 0 {
		return "", nil, redactFeishuError(&APIError{Op: "ws_endpoint", Code: out.Code, Msg: out.Msg}, c.api.appSecret)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", nil, fmt.Errorf("endpoint HTTP %d: %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	if out.Data == nil || out.Data.URL == "" {
		return "", nil, redactFeishuError(&APIError{Op: "ws_endpoint", Code: out.Code, Msg: out.Msg}, c.api.appSecret)
	}
	return out.Data.URL, out.Data.ClientConfig, nil
}

func validateWSEndpoint(apiDomain, rawURL string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || (u.Scheme != "wss" && u.Scheme != "ws") || u.Hostname() == "" {
		return nil, errors.New("feishu ws: invalid endpoint url")
	}
	apiURL, err := url.Parse(strings.TrimSpace(apiDomain))
	if err != nil || apiURL.Hostname() == "" {
		return nil, errors.New("feishu ws: invalid api domain")
	}
	wsHost := strings.ToLower(u.Hostname())
	apiHost := strings.ToLower(apiURL.Hostname())
	if strings.EqualFold(apiURL.Scheme, "https") {
		if u.Scheme != "wss" {
			return nil, errors.New("feishu ws: refusing plaintext ws downgrade from https origin")
		}
		if !allowedWSHostForHTTPS(apiDomain, apiHost, wsHost) {
			return nil, fmt.Errorf("feishu ws: refusing endpoint host %q outside %q", wsHost, apiHost)
		}
		return u, nil
	}
	if wsHost != apiHost {
		return nil, fmt.Errorf("feishu ws: refusing cross-host endpoint %q for %q", wsHost, apiHost)
	}
	return u, nil
}

func allowedWSHostForHTTPS(apiDomain, apiHost, wsHost string) bool {
	switch apiDomain {
	case DomainFeishu, DomainLark:
		cloud := strings.TrimPrefix(apiHost, "open.")
		return hostMatchesDomain(wsHost, cloud)
	default:
		return hostMatchesDomain(wsHost, apiHost)
	}
}

func hostMatchesDomain(host, domain string) bool {
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func (c *Conn) pingEvery() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.ping < minPingInterval || c.ping > maxPingInterval {
		return defaultPingInterval
	}
	return c.ping
}

func (c *Conn) setPing(cfg *wsClientConfig) {
	if cfg == nil || cfg.PingInterval <= 0 {
		return
	}
	minSec := int(minPingInterval / time.Second)
	maxSec := int(maxPingInterval / time.Second)
	sec := cfg.PingInterval
	if sec < minSec {
		sec = minSec
	} else if sec > maxSec {
		sec = maxSec
	}
	c.mu.Lock()
	c.ping = time.Duration(sec) * time.Second
	c.mu.Unlock()
}

func (c *Conn) runOnce(ctx context.Context) error {
	ectx, cancel := context.WithTimeout(ctx, 15*time.Second)
	rawURL, cfg, err := c.fetchEndpoint(ectx)
	cancel()
	if err != nil {
		return err
	}
	c.setPing(cfg)

	u, err := validateWSEndpoint(c.api.domain, rawURL)
	if err != nil {
		return err
	}
	serviceID, _ := strconv.ParseInt(u.Query().Get("service_id"), 10, 32)

	dctx, dcancel := context.WithTimeout(ctx, 15*time.Second)
	ws, resp, err := websocket.Dial(dctx, u.String(), &websocket.DialOptions{HTTPClient: c.api.http})
	dcancel()
	if err != nil {
		return sanitizeDialError(err, resp)
	}
	defer func() {
		c.mu.Lock()
		c.state.Connected = false
		c.state.Since = c.nowTime()
		c.mu.Unlock()
	}()
	var wg sync.WaitGroup
	defer wg.Wait()
	defer ws.CloseNow()
	ws.SetReadLimit(maxCombinedBytes)

	c.mu.Lock()
	clear(c.parts)
	c.partialBytes = 0
	c.state.Connected = true
	c.state.Since = c.nowTime()
	c.state.Error = ""
	c.mu.Unlock()
	c.logf("feishu-bots [%s]: ws connected", c.api.AppID())

	cctx, stop := context.WithCancel(ctx)
	defer stop()

	var wmu sync.Mutex
	writeFrame := func(f *Frame) error {
		wmu.Lock()
		defer wmu.Unlock()
		wctx, wcancel := context.WithTimeout(cctx, 10*time.Second)
		defer wcancel()
		return ws.Write(wctx, websocket.MessageBinary, f.Marshal())
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			ping := &Frame{
				Service: int32(serviceID),
				Method:  FrameControl,
				Headers: []Header{{Key: "type", Value: "ping"}},
			}
			if err := writeFrame(ping); err != nil {
				stop()
				return
			}
			c.sweepParts()
			timer := time.NewTimer(c.pingEvery())
			select {
			case <-cctx.Done():
				timer.Stop()
				return
			case <-timer.C:
			}
		}
	}()

	frameSem := make(chan struct{}, maxConcurrentFrames)
	for {
		rctx, rcancel := context.WithTimeout(cctx, 2*c.pingEvery()+pongGrace)
		typ, data, err := ws.Read(rctx)
		rcancel()
		if err != nil {
			if cctx.Err() != nil && ctx.Err() == nil {
				return errors.New("ping failed")
			}
			return fmt.Errorf("read: %w", err)
		}
		if typ != websocket.MessageBinary {
			continue
		}
		f, err := UnmarshalFrame(data)
		if err != nil {
			continue
		}
		switch f.Method {
		case FrameControl:
			if f.Header("type") == "pong" && len(f.Payload) > 0 {
				var pcfg wsClientConfig
				if json.Unmarshal(f.Payload, &pcfg) == nil {
					c.setPing(&pcfg)
				}
			}
		case FrameData:
			select {
			case frameSem <- struct{}{}:
				wg.Add(1)
				go func(frame *Frame) {
					defer wg.Done()
					defer func() { <-frameSem }()
					c.handleDataFrame(cctx, frame, writeFrame)
				}(f)
			case <-cctx.Done():
				return errors.New("connection closed")
			}
		}
	}
}

func (c *Conn) handleDataFrame(ctx context.Context, f *Frame, writeFrame func(*Frame) error) {
	frameType := f.Header("type")
	if frameType != "event" && frameType != "card" {
		return
	}
	payload := f.Payload
	if f.Header("sum") != "" {
		sum, ok := f.HeaderInt("sum")
		if !ok || sum < 1 {
			return
		}
		if sum > 1 {
			seq, ok := f.HeaderInt("seq")
			if !ok {
				return
			}
			payload = c.combineParts(f.Header("message_id"), sum, seq, payload)
			if payload == nil {
				return
			}
		}
	}

	c.mu.Lock()
	c.state.LastEvent = time.Now()
	c.mu.Unlock()

	start := time.Now()
	var res any
	var err error
	func() {
		defer func() {
			if r := recover(); r != nil {
				err = fmt.Errorf("handler panic: %v", r)
			}
		}()
		res, err = c.handler(ctx, payload)
	}()

	code := http.StatusOK
	var respData []byte
	if err != nil {
		c.logf("feishu-bots [%s]: event handler error: %v", c.api.AppID(), err)
		code = http.StatusInternalServerError
	} else if res != nil {
		respData, _ = json.Marshal(res)
	}

	respBytes, _ := json.Marshal(struct {
		Code    int               `json:"code"`
		Headers map[string]string `json:"headers"`
		Data    []byte            `json:"data"`
	}{Code: code, Data: respData})

	out := *f
	out.Headers = append(append([]Header(nil), f.Headers...), Header{
		Key:   "biz_rt",
		Value: strconv.FormatInt(time.Since(start).Milliseconds(), 10),
	})
	out.Payload = respBytes
	if err := writeFrame(&out); err != nil {
		c.logf("feishu-bots [%s]: write ack error: %v", c.api.AppID(), err)
	}
}

func (c *Conn) combineParts(msgID string, sum, seq int, part []byte) []byte {
	if msgID == "" || sum <= 1 || sum > maxPartialParts || seq < 0 || seq >= sum {
		return nil
	}
	now := c.nowTime()
	c.mu.Lock()
	defer c.mu.Unlock()

	if p := c.parts[msgID]; p != nil && now.Sub(p.createdAt) > partialMaxAge {
		c.dropPartialLocked(msgID)
		return nil
	}
	for k, q := range c.parts {
		if k != msgID && (now.Sub(q.at) > partialIdleTTL || now.Sub(q.createdAt) > partialMaxAge) {
			c.dropPartialLocked(k)
		}
	}

	if part == nil {
		part = []byte{}
	}
	p := c.parts[msgID]
	messageBytes := len(part)
	if p != nil && len(p.bufs) == sum {
		messageBytes = p.bytes - len(p.bufs[seq]) + len(part)
	}
	totalBytes := c.partialBytes + messageBytes
	if p == nil {
		totalBytes += len(msgID)
	} else {
		totalBytes -= p.bytes
	}
	if messageBytes > maxCombinedBytes {
		c.dropPartialLocked(msgID)
		return nil
	}
	if totalBytes > maxPartialTotalBytes || (p == nil && len(c.parts) >= maxPartialMessages) {
		return nil
	}

	if p == nil {
		p = &partialFrame{bufs: make([][]byte, sum), createdAt: now}
		c.parts[msgID] = p
	} else if len(p.bufs) != sum {
		p.bufs = make([][]byte, sum)
	}
	p.bufs[seq] = append([]byte{}, part...)
	p.bytes = messageBytes
	p.at = now
	c.partialBytes = totalBytes

	for _, b := range p.bufs {
		if b == nil {
			return nil
		}
	}
	combined := make([]byte, 0, p.bytes)
	for _, b := range p.bufs {
		combined = append(combined, b...)
	}
	c.dropPartialLocked(msgID)
	return combined
}

func (c *Conn) dropPartialLocked(msgID string) {
	if p := c.parts[msgID]; p != nil {
		c.partialBytes -= p.bytes + len(msgID)
		delete(c.parts, msgID)
	}
}

func (c *Conn) sweepParts() {
	now := c.nowTime()
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, p := range c.parts {
		if now.Sub(p.at) > partialIdleTTL || now.Sub(p.createdAt) > partialMaxAge {
			c.dropPartialLocked(id)
		}
	}
}

// ParseEventEnvelope extracts event type and event body from a Feishu schema 2.0 event or card callback.
type EventEnvelope struct {
	Schema string `json:"schema"`
	Header struct {
		EventID   string `json:"event_id"`
		EventType string `json:"event_type"`
		AppID     string `json:"app_id"`
	} `json:"header"`
	Event json.RawMessage `json:"event"`
}

// MessageEvent represents im.message.receive_v1.
type MessageEvent struct {
	Sender struct {
		SenderID struct {
			OpenID string `json:"open_id"`
			UserID string `json:"user_id"`
		} `json:"sender_id"`
		SenderType string `json:"sender_type"`
	} `json:"sender"`
	Message struct {
		MessageID   string `json:"message_id"`
		RootID      string `json:"root_id"`
		ParentID    string `json:"parent_id"`
		ThreadID    string `json:"thread_id"`
		ChatID      string `json:"chat_id"`
		ChatType    string `json:"chat_type"` // "p2p" or "group"
		MessageType string `json:"message_type"`
		Content     string `json:"content"`
		Mentions    []struct {
			Key  string `json:"key"`
			Name string `json:"name"`
			ID   struct {
				OpenID string `json:"open_id"`
			} `json:"id"`
		} `json:"mentions"`
	} `json:"message"`
}

// BotAddedEvent represents im.chat.member.bot.added_v1.
type BotAddedEvent struct {
	ChatID string `json:"chat_id"`
	Name   string `json:"name"`
}

// MeetingInvitedEvent represents vc.bot.meeting_invited_v1.
type MeetingInvitedEvent struct {
	CallID      string `json:"call_id"`
	MeetingID   string `json:"meeting_id"`
	MeetingNo   string `json:"meeting_no"`
	Topic       string `json:"topic"`
	InviterName string `json:"inviter_name,omitempty"`
	Inviter     struct {
		OpenID string `json:"open_id"`
	} `json:"inviter"`
}

// MeetingEndedEvent represents vc.bot.meeting_ended_v1.
type MeetingEndedEvent struct {
	MeetingID string `json:"meeting_id"`
	MeetingNo string `json:"meeting_no"`
}

// ParseMeetingInvitedEvent decodes vc.bot.meeting_invited_v1 across both flat and nested
// Feishu Open Platform layouts ({call_id, meeting:{id,meeting_no,topic}, inviter:{id:{open_id}|"ou_...",user_type:1,user_name}}).
// It uses a dynamic map decoder so unexpected numeric/object field types (e.g. user_type: 1)
// can never fail JSON unmarshaling.
func ParseMeetingInvitedEvent(raw []byte) (MeetingInvitedEvent, error) {
	if len(raw) > maxMeetingEventPayloadBytes {
		return MeetingInvitedEvent{}, fmt.Errorf("feishu meeting invite payload exceeds %d bytes", maxMeetingEventPayloadBytes)
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return MeetingInvitedEvent{}, err
	}
	ev := mapObjectField(root, "event")
	if ev == nil {
		ev = root
	}
	meeting := firstMapObject(mapObjectField(ev, "meeting"), mapObjectField(root, "meeting"))
	inviter := firstMapObject(mapObjectField(ev, "inviter"), mapObjectField(root, "inviter"))
	operator := firstMapObject(mapObjectField(ev, "operator"), mapObjectField(root, "operator"))

	var out MeetingInvitedEvent
	out.CallID = firstNonEmptyStr(
		mapStringField(ev, "call_id"),
		mapStringField(root, "call_id"),
		mapStringField(meeting, "call_id"),
	)
	out.MeetingID = firstNonEmptyStr(
		mapStringField(meeting, "id"),
		mapStringField(meeting, "meeting_id"),
		mapStringField(ev, "meeting_id"),
		mapStringField(root, "meeting_id"),
	)
	out.MeetingNo = firstNonEmptyStr(
		mapStringField(meeting, "meeting_no"),
		mapStringField(ev, "meeting_no"),
		mapStringField(root, "meeting_no"),
	)
	out.Topic = firstNonEmptyStr(
		mapStringField(meeting, "topic"),
		mapStringField(ev, "topic"),
		mapStringField(root, "topic"),
	)
	out.Inviter.OpenID = firstNonEmptyStr(
		mapEntityOpenID(inviter),
		mapEntityOpenID(operator),
		anyOpenID(ev["operator_id"]),
		anyOpenID(root["operator_id"]),
	)
	out.InviterName = firstNonEmptyStr(
		mapStringField(inviter, "user_name"),
		mapStringField(inviter, "name"),
		mapStringField(operator, "user_name"),
		mapStringField(operator, "name"),
	)
	return out, nil
}

// ParseMeetingEndedEvent decodes vc.bot.meeting_ended_v1 across flat and nested layouts.
func ParseMeetingEndedEvent(raw []byte) (MeetingEndedEvent, error) {
	if len(raw) > maxMeetingEventPayloadBytes {
		return MeetingEndedEvent{}, fmt.Errorf("feishu meeting ended payload exceeds %d bytes", maxMeetingEventPayloadBytes)
	}
	var root map[string]any
	if err := json.Unmarshal(raw, &root); err != nil {
		return MeetingEndedEvent{}, err
	}
	ev := mapObjectField(root, "event")
	if ev == nil {
		ev = root
	}
	meeting := firstMapObject(mapObjectField(ev, "meeting"), mapObjectField(root, "meeting"))

	return MeetingEndedEvent{
		MeetingID: firstNonEmptyStr(
			mapStringField(meeting, "id"),
			mapStringField(meeting, "meeting_id"),
			mapStringField(ev, "meeting_id"),
			mapStringField(root, "meeting_id"),
		),
		MeetingNo: firstNonEmptyStr(
			mapStringField(meeting, "meeting_no"),
			mapStringField(ev, "meeting_no"),
			mapStringField(root, "meeting_no"),
		),
	}, nil
}

func mapObjectField(m map[string]any, key string) map[string]any {
	if m == nil {
		return nil
	}
	sub, _ := m[key].(map[string]any)
	return sub
}

func firstMapObject(candidates ...map[string]any) map[string]any {
	for _, c := range candidates {
		if c != nil {
			return c
		}
	}
	return nil
}

func mapStringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	switch v := m[key].(type) {
	case string:
		return strings.TrimSpace(v)
	case float64:
		return strconv.FormatInt(int64(v), 10)
	default:
		return ""
	}
}

func mapEntityOpenID(entity map[string]any) string {
	if entity == nil {
		return ""
	}
	return firstNonEmptyStr(anyOpenID(entity["id"]), mapStringField(entity, "open_id"))
}

func anyOpenID(v any) string {
	switch x := v.(type) {
	case string:
		return strings.TrimSpace(x)
	case map[string]any:
		return firstNonEmptyStr(mapStringField(x, "open_id"), mapStringField(x, "id"))
	default:
		return ""
	}
}

func extractRawOpenID(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return strings.TrimSpace(str)
	}
	var obj struct {
		OpenID string `json:"open_id"`
		ID     string `json:"id"`
	}
	if json.Unmarshal(raw, &obj) == nil {
		return firstNonEmptyStr(obj.OpenID, obj.ID)
	}
	return ""
}

// MeetingMention represents an explicit @mention inside a meeting chat activity event.
type MeetingMention struct {
	Key    string `json:"key"`
	Name   string `json:"name"`
	OpenID string `json:"open_id"`
}

// MeetingActivityEvent is the normalized form of both vc.bot.meeting_activity_v1 push events
// and GET /open-apis/vc/v1/bots/events polling items.
type MeetingActivityEvent struct {
	EventID       string
	MeetingID     string
	ActivityType  string
	SpeakerName   string
	SpeakerOpenID string
	SenderType    string
	IsBot         bool
	IsChat        bool
	IsEnded       bool
	Text          string
	Mentions      []MeetingMention
	Timestamp     time.Time
	Source        string // "push" or "poll"
}

type activityUser struct {
	Name       string          `json:"name"`
	UserName   string          `json:"user_name"`
	OpenID     string          `json:"open_id"`
	SenderType json.RawMessage `json:"sender_type"`
	UserType   json.RawMessage `json:"user_type"`
	IsBot      bool            `json:"is_bot"`
	ID         json.RawMessage `json:"id"`
}

func (u *activityUser) name() string {
	if u == nil {
		return ""
	}
	return firstNonEmptyStr(u.Name, u.UserName)
}

func (u *activityUser) openID() string {
	if u == nil {
		return ""
	}
	return firstNonEmptyStr(u.OpenID, extractRawOpenID(u.ID))
}

func (u *activityUser) senderType() string {
	if u == nil {
		return ""
	}
	return firstNonEmptyStr(rawJSONString(u.SenderType), rawJSONString(u.UserType))
}

type activityMentionRaw struct {
	Key    string          `json:"key"`
	Name   string          `json:"name"`
	OpenID string          `json:"open_id"`
	ID     json.RawMessage `json:"id"`
}

type activityMessageRaw struct {
	MessageID   string          `json:"message_id"`
	MessageType string          `json:"message_type"`
	MsgType     string          `json:"msg_type"`
	Text        string          `json:"text"`
	Content     string          `json:"content"`
	Mentions    boundedMentions `json:"mentions"`
}

type activityTranscriptItemRaw struct {
	Speaker     *activityUser   `json:"speaker"`
	Text        string          `json:"text"`
	StartTimeMs json.RawMessage `json:"start_time_ms"`
	EndTimeMs   json.RawMessage `json:"end_time_ms"`
	SentenceID  string          `json:"sentence_id"`
}

type activityChatItemRaw struct {
	Sender      *activityUser   `json:"sender"`
	Operator    *activityUser   `json:"operator"`
	Text        string          `json:"text"`
	Content     string          `json:"content"`
	Time        json.RawMessage `json:"time"`
	TimeMs      json.RawMessage `json:"time_ms"`
	CreateTime  json.RawMessage `json:"create_time"`
	MsgID       string          `json:"msg_id"`
	MessageID   string          `json:"message_id"`
	ItemID      string          `json:"item_id"`
	MessageType json.RawMessage `json:"message_type"`
	MsgType     json.RawMessage `json:"msg_type"`
	Mentions    boundedMentions `json:"mentions"`
}

type boundedTranscriptItems []activityTranscriptItemRaw

func (b *boundedTranscriptItems) UnmarshalJSON(data []byte) error {
	*b = nil
	return decodeBoundedJSONArray(data, maxActivityItemsPerPayload, func(dec *json.Decoder) error {
		var item activityTranscriptItemRaw
		if err := dec.Decode(&item); err != nil {
			return err
		}
		*b = append(*b, item)
		return nil
	})
}

type boundedChatItems []activityChatItemRaw

func (b *boundedChatItems) UnmarshalJSON(data []byte) error {
	*b = nil
	return decodeBoundedJSONArray(data, maxActivityItemsPerPayload, func(dec *json.Decoder) error {
		var item activityChatItemRaw
		if err := dec.Decode(&item); err != nil {
			return err
		}
		*b = append(*b, item)
		return nil
	})
}

type boundedMentions []activityMentionRaw

func (b *boundedMentions) UnmarshalJSON(data []byte) error {
	*b = nil
	return decodeBoundedJSONArray(data, maxActivityMentionsPerItem, func(dec *json.Decoder) error {
		var item activityMentionRaw
		if err := dec.Decode(&item); err != nil {
			return err
		}
		*b = append(*b, item)
		return nil
	})
}

func decodeBoundedJSONArray(data []byte, max int, decodeOne func(*json.Decoder) error) error {
	if bytes.Equal(bytes.TrimSpace(data), []byte("null")) {
		return nil
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	if tok != json.Delim('[') {
		return fmt.Errorf("expected JSON array")
	}
	count := 0
	for dec.More() {
		if count < max {
			if err := decodeOne(dec); err != nil {
				return err
			}
			count++
			continue
		}
		if err := skipBoundedJSONValue(dec, 1); err != nil {
			return err
		}
	}
	_, err = dec.Token()
	return err
}

func skipBoundedJSONValue(dec *json.Decoder, depth int) error {
	if depth > maxActivityJSONDepth {
		return fmt.Errorf("JSON nesting exceeds maximum depth")
	}
	tok, err := dec.Token()
	if err != nil {
		return err
	}
	delim, ok := tok.(json.Delim)
	if !ok {
		return nil
	}
	switch delim {
	case '{':
		for dec.More() {
			if _, err := dec.Token(); err != nil {
				return err
			}
			if err := skipBoundedJSONValue(dec, depth+1); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	case '[':
		for dec.More() {
			if err := skipBoundedJSONValue(dec, depth+1); err != nil {
				return err
			}
		}
		_, err = dec.Token()
		return err
	default:
		return fmt.Errorf("unexpected JSON delimiter")
	}
}

type activityPayloadRaw struct {
	EventID           string          `json:"event_id"`
	ID                string          `json:"id"`
	MessageID         string          `json:"message_id"`
	MeetingID         string          `json:"meeting_id"`
	ActivityEventType string          `json:"activity_event_type"`
	ActivityType      string          `json:"activity_type"`
	EventType         string          `json:"event_type"`
	Type              string          `json:"type"`
	SpeakerName       string          `json:"speaker_name"`
	SpeakerOpenID     string          `json:"speaker_open_id"`
	SenderName        string          `json:"sender_name"`
	SenderOpenID      string          `json:"sender_open_id"`
	UserName          string          `json:"user_name"`
	OpenID            string          `json:"open_id"`
	SenderType        json.RawMessage `json:"sender_type"`
	UserType          json.RawMessage `json:"user_type"`
	IsBot             bool            `json:"is_bot"`
	Text              string          `json:"text"`
	Content           string          `json:"content"`
	MsgType           string          `json:"msg_type"`
	MessageType       string          `json:"message_type"`
	Timestamp         json.RawMessage `json:"timestamp"`
	CreateTime        json.RawMessage `json:"create_time"`
	EventTime         json.RawMessage `json:"event_time"`
	TimeMs            json.RawMessage `json:"time_ms"`
	Time              json.RawMessage `json:"time"`
	Speaker           *activityUser   `json:"speaker"`
	Sender            *activityUser   `json:"sender"`
	Operator          *activityUser   `json:"operator"`
	User              *activityUser   `json:"user"`
	Meeting           *struct {
		ID        string `json:"id"`
		MeetingID string `json:"meeting_id"`
	} `json:"meeting"`
	Message                *activityMessageRaw    `json:"message"`
	ChatMessage            *activityMessageRaw    `json:"chat_message"`
	Caption                *activityMessageRaw    `json:"caption"`
	Mentions               boundedMentions        `json:"mentions"`
	TranscriptReceivedItem boundedTranscriptItems `json:"transcript_received_items"`
	ChatReceivedItems      boundedChatItems       `json:"chat_received_items"`
	Payload                *activityPayloadRaw    `json:"payload"`
}

// ParseMeetingActivityEvents decodes a vc.bot.meeting_activity_v1 push event (or a raw
// bots/events entry) into one or more normalized MeetingActivityEvent records, supporting
// both Feishu's batched transcript_received_items/chat_received_items arrays and flat layouts.
func ParseMeetingActivityEvents(headerEventID string, raw []byte) ([]MeetingActivityEvent, error) {
	if len(raw) > maxActivityPayloadBytes {
		return nil, fmt.Errorf("feishu meeting activity payload exceeds %d bytes", maxActivityPayloadBytes)
	}
	var body activityPayloadRaw
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, err
	}
	return normalizeActivityPayload(headerEventID, "", "push", body), nil
}

func normalizeActivityPayload(headerEventID, defaultMeetingID, source string, body activityPayloadRaw) []MeetingActivityEvent {
	sub := body.Payload
	if sub == nil {
		sub = &activityPayloadRaw{}
	}

	meetingID := firstNonEmptyStr(body.MeetingID, sub.MeetingID, defaultMeetingID)
	if meetingID == "" && body.Meeting != nil {
		meetingID = firstNonEmptyStr(body.Meeting.MeetingID, body.Meeting.ID)
	}
	if meetingID == "" && sub.Meeting != nil {
		meetingID = firstNonEmptyStr(sub.Meeting.MeetingID, sub.Meeting.ID)
	}

	activityType := firstNonEmptyStr(
		sub.ActivityEventType, body.ActivityEventType,
		sub.ActivityType, body.ActivityType,
		body.EventType, sub.EventType,
		body.Type, sub.Type,
	)

	// Handle Feishu's batched transcript_received_items / chat_received_items arrays.
	transcripts := body.TranscriptReceivedItem
	if len(sub.TranscriptReceivedItem) > 0 {
		transcripts = sub.TranscriptReceivedItem
	}
	chats := body.ChatReceivedItems
	if len(sub.ChatReceivedItems) > 0 {
		chats = sub.ChatReceivedItems
	}

	if len(transcripts) > 0 || len(chats) > 0 {
		var out []MeetingActivityEvent
		baseEventID := firstNonEmptyStr(body.EventID, sub.EventID, body.ID, sub.ID, headerEventID)
		baseTS := parseFlexibleTimestamp(body.TimeMs, body.CreateTime, body.Time, body.Timestamp, sub.TimeMs, sub.CreateTime, sub.Time, sub.Timestamp)

		remaining := maxActivityItemsPerPayload
		for idx, it := range transcripts {
			if remaining <= 0 {
				break
			}
			text := strings.TrimSpace(it.Text)
			if text == "" {
				continue
			}
			remaining--
			evID := strings.TrimSpace(it.SentenceID)
			if evID == "" && baseEventID != "" {
				evID = fmt.Sprintf("%s:tr:%d", baseEventID, idx)
			}
			senderType := strings.ToLower(it.Speaker.senderType())
			ts := parseFlexibleTimestamp(it.StartTimeMs, it.EndTimeMs)
			if ts.IsZero() {
				ts = baseTS
			}
			out = append(out, MeetingActivityEvent{
				EventID:       evID,
				MeetingID:     meetingID,
				ActivityType:  firstNonEmptyStr(activityType, "transcript_received"),
				SpeakerName:   it.Speaker.name(),
				SpeakerOpenID: it.Speaker.openID(),
				SenderType:    senderType,
				IsBot:         (it.Speaker != nil && it.Speaker.IsBot) || isBotSenderType(senderType),
				IsChat:        false,
				IsEnded:       false,
				Text:          text,
				Timestamp:     ts,
				Source:        source,
			})
		}

		for idx, it := range chats {
			if remaining <= 0 {
				break
			}
			msgType := strings.ToLower(firstNonEmptyStr(rawJSONString(it.MessageType), rawJSONString(it.MsgType)))
			if msgType == "reaction" {
				continue
			}
			rawText := firstNonEmptyStr(it.Text, it.Content)
			text := normalizeActivityText(msgType, rawText)
			if text == "" {
				continue
			}
			remaining--
			evID := firstNonEmptyStr(it.MsgID, it.MessageID, it.ItemID)
			if evID == "" && baseEventID != "" {
				evID = fmt.Sprintf("%s:ch:%d", baseEventID, idx)
			}
			sender := it.Sender
			if sender == nil || (sender.name() == "" && sender.openID() == "") {
				sender = it.Operator
			}
			senderType := strings.ToLower(firstNonEmptyStr(it.Sender.senderType(), it.Operator.senderType()))
			isBot := (it.Sender != nil && it.Sender.IsBot) || (it.Operator != nil && it.Operator.IsBot) || isBotSenderType(senderType)
			ts := parseFlexibleTimestamp(it.TimeMs, it.CreateTime, it.Time)
			if ts.IsZero() {
				ts = baseTS
			}
			mentions := make([]MeetingMention, 0, min(len(it.Mentions), maxActivityMentionsPerItem))
			for _, m := range it.Mentions {
				if len(mentions) >= maxActivityMentionsPerItem {
					break
				}
				oid := firstNonEmptyStr(m.OpenID, extractRawOpenID(m.ID))
				if strings.TrimSpace(m.Key) == "" && strings.TrimSpace(m.Name) == "" && oid == "" {
					continue
				}
				mentions = append(mentions, MeetingMention{
					Key:    strings.TrimSpace(m.Key),
					Name:   strings.TrimSpace(m.Name),
					OpenID: oid,
				})
			}
			out = append(out, MeetingActivityEvent{
				EventID:       evID,
				MeetingID:     meetingID,
				ActivityType:  firstNonEmptyStr(activityType, "chat_received"),
				SpeakerName:   firstNonEmptyStr(sender.name(), it.Operator.name()),
				SpeakerOpenID: firstNonEmptyStr(sender.openID(), it.Operator.openID()),
				SenderType:    senderType,
				IsBot:         isBot,
				IsChat:        true,
				IsEnded:       false,
				Text:          text,
				Mentions:      mentions,
				Timestamp:     ts,
				Source:        source,
			})
		}

		if classifyIsEnded(activityType) {
			out = append(out, MeetingActivityEvent{
				EventID:      baseEventID,
				MeetingID:    meetingID,
				ActivityType: activityType,
				IsEnded:      true,
				Timestamp:    baseTS,
				Source:       source,
			})
		}
		return out
	}

	eventID := firstNonEmptyStr(
		body.EventID, sub.EventID,
		body.MessageID, sub.MessageID,
		msgIDOf(body.Message), msgIDOf(body.ChatMessage), msgIDOf(sub.Message), msgIDOf(sub.ChatMessage),
		body.ID, sub.ID,
		headerEventID,
	)

	speakerName := firstNonEmptyStr(
		body.SpeakerName, sub.SpeakerName,
		body.SenderName, sub.SenderName,
		body.UserName, sub.UserName,
		body.Speaker.name(), sub.Speaker.name(),
		body.Sender.name(), sub.Sender.name(),
		body.Operator.name(), sub.Operator.name(),
		body.User.name(), sub.User.name(),
	)

	speakerOpenID := firstNonEmptyStr(
		body.SpeakerOpenID, sub.SpeakerOpenID,
		body.SenderOpenID, sub.SenderOpenID,
		body.OpenID, sub.OpenID,
		body.Speaker.openID(), sub.Speaker.openID(),
		body.Sender.openID(), sub.Sender.openID(),
		body.Operator.openID(), sub.Operator.openID(),
		body.User.openID(), sub.User.openID(),
	)

	senderType := strings.ToLower(firstNonEmptyStr(
		rawJSONString(body.SenderType), rawJSONString(sub.SenderType),
		rawJSONString(body.UserType), rawJSONString(sub.UserType),
		body.Sender.senderType(), sub.Sender.senderType(),
		body.Speaker.senderType(), sub.Speaker.senderType(),
		body.Operator.senderType(), sub.Operator.senderType(),
		body.User.senderType(), sub.User.senderType(),
	))

	isBot := body.IsBot || sub.IsBot ||
		(body.Sender != nil && body.Sender.IsBot) ||
		(body.Speaker != nil && body.Speaker.IsBot) ||
		(sub.Sender != nil && sub.Sender.IsBot) ||
		(sub.Speaker != nil && sub.Speaker.IsBot) ||
		isBotSenderType(senderType)

	rawText := firstNonEmptyStr(
		body.Text, sub.Text,
		msgTextOf(body.ChatMessage), msgTextOf(body.Message), msgTextOf(body.Caption),
		msgTextOf(sub.ChatMessage), msgTextOf(sub.Message), msgTextOf(sub.Caption),
		body.Content, sub.Content,
	)
	msgType := firstNonEmptyStr(
		body.MessageType, body.MsgType,
		sub.MessageType, sub.MsgType,
		msgTypeOf(body.ChatMessage), msgTypeOf(body.Message),
		msgTypeOf(sub.ChatMessage), msgTypeOf(sub.Message),
	)
	text := normalizeActivityText(msgType, rawText)

	mentions := make([]MeetingMention, 0, maxActivityMentionsPerItem)
	addMentions := func(list boundedMentions) bool {
		for _, m := range list {
			if len(mentions) >= maxActivityMentionsPerItem {
				return false
			}
			oid := firstNonEmptyStr(m.OpenID, extractRawOpenID(m.ID))
			if strings.TrimSpace(m.Key) == "" && strings.TrimSpace(m.Name) == "" && oid == "" {
				continue
			}
			mentions = append(mentions, MeetingMention{
				Key:    strings.TrimSpace(m.Key),
				Name:   strings.TrimSpace(m.Name),
				OpenID: oid,
			})
		}
		return true
	}
	for _, list := range []boundedMentions{
		body.Mentions,
		sub.Mentions,
		msgMentionsOf(body.ChatMessage),
		msgMentionsOf(body.Message),
		msgMentionsOf(sub.ChatMessage),
		msgMentionsOf(sub.Message),
	} {
		if !addMentions(list) {
			break
		}
	}

	hasChatObj := body.ChatMessage != nil || body.Message != nil || sub.ChatMessage != nil || sub.Message != nil
	hasCaptionObj := body.Caption != nil || sub.Caption != nil
	ts := parseFlexibleTimestamp(body.Timestamp, body.CreateTime, body.EventTime, body.TimeMs, body.Time, sub.Timestamp, sub.CreateTime, sub.EventTime, sub.TimeMs, sub.Time)

	return []MeetingActivityEvent{{
		EventID:       eventID,
		MeetingID:     meetingID,
		ActivityType:  activityType,
		SpeakerName:   speakerName,
		SpeakerOpenID: speakerOpenID,
		SenderType:    senderType,
		IsBot:         isBot,
		IsChat:        classifyIsChat(activityType, hasChatObj, hasCaptionObj),
		IsEnded:       classifyIsEnded(activityType),
		Text:          text,
		Mentions:      mentions,
		Timestamp:     ts,
		Source:        source,
	}}
}

func rawJSONString(raw json.RawMessage) string {
	s := strings.TrimSpace(string(raw))
	if s == "" || s == "null" {
		return ""
	}
	var str string
	if json.Unmarshal(raw, &str) == nil {
		return strings.TrimSpace(str)
	}
	var num int64
	if json.Unmarshal(raw, &num) == nil {
		return strconv.FormatInt(num, 10)
	}
	return strings.Trim(s, `"`)
}

// IsEndedMeetingStatus reports whether a bots/events meeting status unambiguously means ended.
func IsEndedMeetingStatus(status string) bool {
	trimmed := strings.TrimSpace(status)
	if trimmed == "" {
		return false
	}
	if trimmed == "3" {
		return true
	}
	tokens := statusTokens(trimmed)
	for i, tok := range tokens {
		switch tok {
		case "ongoing", "start", "started", "starting", "active", "join", "joining", "joined",
			"calling", "ringing", "live", "running", "pending":
			return false
		case "in":
			if i+1 < len(tokens) && tokens[i+1] == "meeting" {
				return false
			}
		}
	}
	for i, tok := range tokens {
		switch tok {
		case "ended", "finished", "finish", "over", "closed", "end":
			if !isNegatedEndedToken(tokens, i) {
				return true
			}
		}
	}
	return false
}

func isNegatedEndedToken(tokens []string, idx int) bool {
	if idx <= 0 {
		return false
	}
	switch tokens[idx-1] {
	case "not", "no", "never", "non":
		return true
	case "yet":
		return idx >= 2 && tokens[idx-2] == "not"
	}
	return false
}

func statusTokens(s string) []string {
	runes := []rune(s)
	var out []string
	start := -1
	flush := func(end int) {
		if start >= 0 && start < end {
			out = append(out, strings.ToLower(string(runes[start:end])))
		}
		start = -1
	}
	for i, r := range runes {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush(i)
			continue
		}
		if start < 0 {
			start = i
			continue
		}
		prev := runes[i-1]
		isBoundary := (unicode.IsLower(prev) && unicode.IsUpper(r)) ||
			(unicode.IsUpper(prev) && unicode.IsUpper(r) && i+1 < len(runes) && unicode.IsLower(runes[i+1])) ||
			(unicode.IsDigit(prev) != unicode.IsDigit(r))
		if isBoundary {
			flush(i)
			start = i
		}
	}
	flush(len(runes))
	return out
}

// ParseMeetingActivityEvent decodes a vc.bot.meeting_activity_v1 push event payload
// across common flat and nested Feishu schema layouts.
func ParseMeetingActivityEvent(headerEventID string, raw []byte) (MeetingActivityEvent, error) {
	evs, err := ParseMeetingActivityEvents(headerEventID, raw)
	if err != nil {
		return MeetingActivityEvent{}, err
	}
	if len(evs) == 0 {
		return MeetingActivityEvent{Source: "push"}, nil
	}
	return evs[0], nil
}

// MeetingEventToActivity normalizes a polled GET /open-apis/vc/v1/bots/events item
// into the same MeetingActivityEvent representation used by real-time push events.
func MeetingEventToActivity(meetingID string, ev MeetingEvent) MeetingActivityEvent {
	actType := firstNonEmptyStr(ev.Payload.ActivityEventType, ev.Payload.EventType, ev.EventType)
	senderType := strings.ToLower(strings.TrimSpace(ev.Payload.SenderType))
	rawText := firstNonEmptyStr(ev.Payload.Text, ev.Payload.Content)
	return MeetingActivityEvent{
		EventID:       strings.TrimSpace(ev.EventID),
		MeetingID:     strings.TrimSpace(meetingID),
		ActivityType:  actType,
		SpeakerName:   firstNonEmptyStr(ev.Payload.SpeakerName, ev.Payload.SenderName),
		SpeakerOpenID: firstNonEmptyStr(ev.Payload.SpeakerOpenID, ev.Payload.SenderOpenID),
		SenderType:    senderType,
		IsBot:         ev.Payload.IsBot || isBotSenderType(senderType),
		IsChat:        classifyIsChat(actType, false, false),
		IsEnded:       classifyIsEnded(ev.EventType) || classifyIsEnded(actType),
		Text:          normalizeActivityText("", rawText),
		Timestamp:     parseTimestampString(ev.Timestamp),
		Source:        "poll",
	}
}

func isBotSenderType(senderType string) bool {
	switch strings.ToLower(strings.TrimSpace(senderType)) {
	case "bot", "app", "assistant", "system":
		return true
	default:
		return false
	}
}

func classifyIsEnded(activityType string) bool {
	lower := strings.ToLower(strings.TrimSpace(activityType))
	if lower == "" {
		return false
	}
	if lower == "ended" || lower == "meeting_ended" || lower == "meeting_end" ||
		strings.Contains(lower, "meeting_ended") || strings.Contains(lower, "meeting_end") {
		return true
	}
	return false
}

func classifyIsChat(activityType string, hasChatObj, hasCaptionObj bool) bool {
	lower := strings.ToLower(strings.TrimSpace(activityType))
	if strings.Contains(lower, "caption") || strings.Contains(lower, "subtitle") ||
		strings.Contains(lower, "transcript") || strings.Contains(lower, "asr") ||
		strings.Contains(lower, "speech") {
		return false
	}
	if strings.Contains(lower, "chat") || strings.Contains(lower, "message") || strings.Contains(lower, "im") {
		return true
	}
	return hasChatObj && !hasCaptionObj
}

func normalizeActivityText(msgType, raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if msgType != "" {
		if extracted := ExtractMessageText(msgType, s); extracted != "" {
			return extracted
		}
	}
	if strings.HasPrefix(s, "{") && strings.HasSuffix(s, "}") {
		var textBody struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(s), &textBody) == nil && strings.TrimSpace(textBody.Text) != "" {
			return strings.TrimSpace(textBody.Text)
		}
		if extracted := ExtractMessageText("post", s); extracted != "" && extracted != s {
			return extracted
		}
	}
	return s
}

func parseFlexibleTimestamp(raws ...json.RawMessage) time.Time {
	for _, raw := range raws {
		s := strings.TrimSpace(string(raw))
		if s == "" || s == "null" {
			continue
		}
		var str string
		if json.Unmarshal(raw, &str) == nil {
			if ts := parseTimestampString(str); !ts.IsZero() {
				return ts
			}
			continue
		}
		var num int64
		if json.Unmarshal(raw, &num) == nil && num > 0 {
			return unixFlexible(num)
		}
	}
	return time.Time{}
}

func parseTimestampString(raw string) time.Time {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}
	}
	if num, err := strconv.ParseInt(s, 10, 64); err == nil && num > 0 {
		return unixFlexible(num)
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if ts, err := time.Parse(layout, s); err == nil {
			return ts.UTC()
		}
	}
	return time.Time{}
}

func unixFlexible(n int64) time.Time {
	if n >= 1_000_000_000_000 {
		return time.UnixMilli(n).UTC()
	}
	return time.Unix(n, 0).UTC()
}

func msgIDOf(m *activityMessageRaw) string {
	if m == nil {
		return ""
	}
	return strings.TrimSpace(m.MessageID)
}

func msgTextOf(m *activityMessageRaw) string {
	if m == nil {
		return ""
	}
	return firstNonEmptyStr(m.Text, m.Content)
}

func msgTypeOf(m *activityMessageRaw) string {
	if m == nil {
		return ""
	}
	return firstNonEmptyStr(m.MessageType, m.MsgType)
}

func msgMentionsOf(m *activityMessageRaw) boundedMentions {
	if m == nil {
		return nil
	}
	return m.Mentions
}

func firstNonEmptyStr(vals ...string) string {
	for _, v := range vals {
		if s := strings.TrimSpace(v); s != "" {
			return s
		}
	}
	return ""
}

// CardActionEvent represents card.action.trigger (schema 2.0).
type CardActionEvent struct {
	Operator struct {
		OpenID string `json:"open_id"`
	} `json:"operator"`
	Action struct {
		Value map[string]string `json:"value"`
	} `json:"action"`
	Context struct {
		OpenMessageID string `json:"open_message_id"`
		OpenChatID    string `json:"open_chat_id"`
	} `json:"context"`
}

// ExtractMessageText parses plain text from Feishu text / post / interactive message JSON content.
func ExtractMessageText(msgType, content string) string {
	switch msgType {
	case "text":
		var body struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(content), &body) == nil {
			return strings.TrimSpace(body.Text)
		}
	case "post":
		var body struct {
			Title   string `json:"title"`
			Content [][]struct {
				Tag  string `json:"tag"`
				Text string `json:"text"`
			} `json:"content"`
		}
		if json.Unmarshal([]byte(content), &body) == nil {
			var lines []string
			if strings.TrimSpace(body.Title) != "" {
				lines = append(lines, strings.TrimSpace(body.Title))
			}
			for _, para := range body.Content {
				var line strings.Builder
				for _, elem := range para {
					if elem.Text != "" {
						line.WriteString(elem.Text)
					}
				}
				if s := strings.TrimSpace(line.String()); s != "" {
					lines = append(lines, s)
				}
			}
			return strings.Join(lines, "\n")
		}
	}
	return strings.TrimSpace(content)
}

// StripMentionKeys removes @_user_1 style mention tokens from message text.
func StripMentionKeys(text string, keys []string) string {
	out := text
	for _, key := range keys {
		if key != "" {
			out = strings.ReplaceAll(out, key, "")
		}
	}
	return strings.TrimSpace(out)
}

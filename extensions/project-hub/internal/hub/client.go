// Package hub accesses the Hub via the official SDK, supplemented with session endpoints per ats/hubapi.go.
package hub

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type RPC interface {
	KBList(context.Context, wire.KBListParams) (wire.KBListResult, error)
	KBGet(context.Context, wire.KBGetParams) (wire.KBGetResult, error)
	KBPutDoc(context.Context, wire.KBPutDocParams) (wire.KBPutDocResult, error)
	KBUpdate(context.Context, wire.KBUpdateParams) (wire.KBUpdateResult, error)
	KBDay(context.Context, wire.KBDayParams) (wire.KBDayResult, error)
	KBOwner(context.Context) (wire.KBOwner, error)
	ModelComplete(context.Context, wire.ModelCompleteParams) (wire.ModelCompleteResult, error)
}

type Client struct {
	RPC
	*ext.HubHTTPClient
	base, token string
	http        *http.Client
}

func New(rpc RPC, base, token string) (*Client, error) {
	h := &http.Client{Timeout: 25 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	c := &Client{RPC: rpc, http: h, base: strings.TrimRight(base, "/"), token: token}
	if base == "" || token == "" {
		return c, nil
	}
	api, err := ext.NewHubHTTPClient(base, token, ext.WithHTTPClient(h))
	c.HubHTTPClient = api
	return c, err
}

func (c *Client) List(ctx context.Context, kind, since string) ([]wire.KBEntry, error) {
	var out []wire.KBEntry
	seen := map[string]bool{}
	for off := 0; ; {
		r, err := c.KBList(ctx, wire.KBListParams{Kind: kind, Limit: 200, Offset: off, Since: since, IncludeUntitled: true})
		if err != nil {
			return nil, err
		}
		for _, v := range r.Items {
			if v.ID != "" && !seen[v.ID] {
				out = append(out, v)
				seen[v.ID] = true
			}
		}
		if r.NextOffset == nil {
			return out, nil
		}
		if *r.NextOffset <= off {
			return nil, errors.New("知识库游标未推进")
		}
		off = *r.NextOffset
	}
}

// Decisions uses todos.read to return active predecessor decisions without relying on post-install event history.
func (c *Client) Decisions(ctx context.Context, id string) ([]ext.TodoDecision, error) {
	path, err := Path(id)
	if err != nil {
		return nil, err
	}
	var out struct {
		Decisions []ext.TodoDecision `json:"decisions"`
	}
	err = c.request(ctx, "GET", "todos/"+path+"/decisions", nil, &out)
	return out.Decisions, err
}

var (
	ErrTodoIncomplete = errors.New("开放待办未完整返回")
	ErrTodoCursor     = errors.New("待办分页游标缺失或重复")
	ErrTodoPages      = errors.New("待办分页超过安全上限")
)

// TodoLineageStep corresponds to an optional structured continuation step in the Persona Hub /api/v1/todos response.
type TodoLineageStep struct {
	TodoID       string     `json:"todo_id"`
	Title        string     `json:"title,omitempty"`
	Machine      string     `json:"machine,omitempty"`
	SessionID    string     `json:"session_id,omitempty"`
	Started      time.Time  `json:"started,omitempty"`
	Ended        *time.Time `json:"ended,omitempty"`
	Why          string     `json:"why,omitempty"`
	Continues    string     `json:"continues,omitempty"`
	SupersededBy string     `json:"superseded_by,omitempty"`
}

// TodoAgentLink parses linked_at, released_at, and the snapshot title for a session attached to a todo.
type TodoAgentLink struct {
	MachineID   string     `json:"machine_id"`
	SessionID   string     `json:"session_id"`
	LinkedAt    time.Time  `json:"linked_at,omitempty"`
	ReleasedAt  *time.Time `json:"released_at,omitempty"`
	Title       string     `json:"title,omitempty"`
	Source      string     `json:"source,omitempty"`
	Via         string     `json:"via,omitempty"`
	DismissedAt *time.Time `json:"dismissed_at,omitempty"`
}

// TodoCausal stores additional structured causal fields for a single todo (continues / lineage / agents timeline).
type TodoCausal struct {
	Continues string            `json:"continues,omitempty"`
	Lineage   []TodoLineageStep `json:"lineage,omitempty"`
	Agents    []TodoAgentLink   `json:"agents,omitempty"`
}

// TodoSnapshot always includes the complete open set; older Hubs may return only recently closed items.
type TodoSnapshot struct {
	Todos         []ext.Todo
	Causal        map[string]TodoCausal
	ClosedHasMore bool
}

func (c *Client) Todos(ctx context.Context) ([]ext.Todo, error) {
	s, err := c.Snapshot(ctx)
	return s.Todos, err
}

type todoListPageResult struct {
	Todos         []json.RawMessage `json:"todos"`
	HasMore       bool              `json:"has_more"`
	NextCursor    string            `json:"next_cursor"`
	Partial       bool              `json:"partial"`
	Oversized     bool              `json:"oversized"`
	ClosedHasMore bool              `json:"closed_has_more"`
	Counts        struct {
		Open     int `json:"open"`
		Sections struct {
			Someday int `json:"someday"`
		} `json:"sections"`
	} `json:"counts"`
}

func (c *Client) listTodosPage(ctx context.Context, opts ext.ListTodosOptions) (todoListPageResult, error) {
	q := url.Values{}
	if opts.Limit > 0 {
		q.Set("limit", fmt.Sprintf("%d", opts.Limit))
	}
	if opts.Cursor != "" {
		q.Set("cursor", opts.Cursor)
	}
	if opts.ClosedLimit > 0 {
		q.Set("closed_limit", fmt.Sprintf("%d", opts.ClosedLimit))
	}
	path := "/api/v1/todos"
	rawURL := c.base + path
	if enc := q.Encode(); enc != "" {
		rawURL += "?" + enc
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return todoListPageResult{}, err
	}
	req.Header = ext.HubHeaders(c.token)
	req.Header.Set("Accept", "application/json")
	res, err := c.http.Do(req)
	if err != nil {
		return todoListPageResult{}, err
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		body, _ := io.ReadAll(io.LimitReader(res.Body, 4096))
		return todoListPageResult{}, &ext.HubHTTPError{Method: http.MethodGet, Path: path, StatusCode: res.StatusCode, Body: bytes.TrimSpace(body)}
	}
	var out todoListPageResult
	if err := json.NewDecoder(io.LimitReader(res.Body, 16<<20)).Decode(&out); err != nil {
		return todoListPageResult{}, err
	}
	return out, nil
}

func (c *Client) Snapshot(ctx context.Context) (TodoSnapshot, error) {
	if c.HubHTTPClient == nil {
		return TodoSnapshot{}, errors.New("缺少 Hub 授权")
	}
	s := TodoSnapshot{Causal: map[string]TodoCausal{}}
	seen, cursors := map[string]bool{}, map[string]bool{}
	var cursor string
	var open, expected int
	for page := 0; page < 50; page++ {
		r, err := c.listTodosPage(ctx, ext.ListTodosOptions{Limit: 200, Cursor: cursor})
		// Fall back only when the initial request does not support pagination parameters; never mask a mid-stream failure with a different snapshot.
		var h *ext.HubHTTPError
		if page == 0 && errors.As(err, &h) && (h.StatusCode == http.StatusBadRequest || h.StatusCode == http.StatusUnprocessableEntity || h.StatusCode == http.StatusNotImplemented) {
			r, err = c.listTodosPage(ctx, ext.ListTodosOptions{})
		}
		if err != nil {
			return TodoSnapshot{}, err
		}
		if r.Oversized {
			return TodoSnapshot{}, ErrTodoIncomplete
		}
		// counts.open excludes deferred items; older servers may omit counts.
		expected = max(expected, r.Counts.Open+r.Counts.Sections.Someday)
		for _, raw := range r.Todos {
			var t ext.Todo
			if err := json.Unmarshal(raw, &t); err != nil {
				return TodoSnapshot{}, ErrTodoIncomplete
			}
			if t.ID == "" {
				return TodoSnapshot{}, ErrTodoIncomplete
			}
			if seen[t.ID] {
				continue
			}
			seen[t.ID] = true
			var causal TodoCausal
			if err := json.Unmarshal(raw, &causal); err == nil {
				if causal.Continues != "" || len(causal.Lineage) > 0 || len(causal.Agents) > 0 {
					s.Causal[t.ID] = causal
				}
			}
			s.Todos = append(s.Todos, t)
			if t.DoneAt == nil && t.CancelledAt == nil {
				open++
			}
		}
		// closed_next_cursor continues closed history only and must not be treated as the open set's next_cursor.
		s.ClosedHasMore = s.ClosedHasMore || r.ClosedHasMore
		if !r.HasMore {
			if open < expected || (r.Partial && !r.ClosedHasMore) || r.NextCursor != "" {
				return TodoSnapshot{}, ErrTodoIncomplete
			}
			return s, nil
		}
		cursor = r.NextCursor
		if strings.TrimSpace(cursor) == "" || cursors[cursor] {
			return TodoSnapshot{}, ErrTodoCursor
		}
		cursors[cursor] = true
	}
	// When the page cap is reached, only if the Hub provided an open total and every open item has been matched can
	// remaining pages be treated as closed history; zero cannot distinguish omitted counts from zero open items.
	if expected > 0 && open == expected {
		s.ClosedHasMore = true
		return s, nil
	}
	return TodoSnapshot{}, ErrTodoPages
}

type Session struct {
	Machine             string `json:"machine_id"`
	ID                  string `json:"session_id"`
	ParentSessionID     string `json:"parent_session_id,omitempty"`
	RootSessionID       string `json:"root_session_id,omitempty"`
	Origin              string `json:"origin,omitempty"`
	OriginRef           string `json:"origin_ref,omitempty"`
	Title               string `json:"title"`
	State               string `json:"state"`
	Status              string `json:"status,omitempty"`
	Agent               string `json:"agent,omitempty"`
	Launcher            string `json:"launcher,omitempty"`
	Model               string `json:"model,omitempty"`
	Cwd                 string `json:"cwd,omitempty"`
	RepoRoot            string `json:"repo_root,omitempty"`
	Started             string `json:"started_at,omitempty"`
	Updated             string `json:"updated_at"`
	StartError          string `json:"start_error"`
	TurnError           string `json:"turn_error"`
	TurnErrorKind       string `json:"turn_error_kind,omitempty"`
	PendingInteractions int    `json:"pending_interactions,omitempty"`
	Starting            bool   `json:"starting"`
	BackgroundWorking   bool   `json:"background_working,omitempty"`
	Assistant           bool   `json:"assistant,omitempty"`
	Space               string `json:"space,omitempty"`
	IsSubagent          bool   `json:"is_subagent,omitempty"`
	StartedByPersona    bool   `json:"started_by_persona,omitempty"`
	ExecutionMachine    string `json:"execution_machine_id,omitempty"`
	Manager             string `json:"manager,omitempty"`
	SourceKind          string `json:"source_kind,omitempty"`
}

type InteractionQuestion struct {
	Header   string `json:"header,omitempty"`
	Question string `json:"question"`
}

// Interaction aligns with Hub GET /api/v1/interactions (see ats/hubapi.go).
type Interaction struct {
	ID        string                `json:"id"`
	MachineID string                `json:"machine_id"`
	SessionID string                `json:"session_id"`
	Kind      string                `json:"kind"` // permission | question | ...
	ToolName  string                `json:"tool_name,omitempty"`
	Summary   string                `json:"summary,omitempty"`
	Questions []InteractionQuestion `json:"questions,omitempty"`
}

type InteractionResolution struct {
	Approve  *bool  `json:"approve,omitempty"`
	Feedback string `json:"feedback,omitempty"`
}

type Machine struct {
	DefaultLauncher string `json:"default_launcher,omitempty"`
	ID              string `json:"id"`
	Name            string `json:"name"`
	Online          bool   `json:"online"`
	Kind            string `json:"kind,omitempty"`
	Hostname        string `json:"hostname,omitempty"`
	OS              string `json:"os,omitempty"`
	Arch            string `json:"arch,omitempty"`
	Trust           string `json:"trust,omitempty"`
}

type Launcher struct {
	Name        string   `json:"name"`
	DisplayName string   `json:"display_name,omitempty"`
	Agent       string   `json:"agent,omitempty"`
	AgentType   string   `json:"agent_type,omitempty"`
	Model       string   `json:"model,omitempty"`
	Source      string   `json:"source,omitempty"`
	Machines    []string `json:"machines,omitempty"`
	Hidden      bool     `json:"hidden,omitempty"`
}

type Start struct {
	Machine  string `json:"machine_id"`
	Cwd      string `json:"cwd"`
	Agent    string `json:"agent_type"`
	Launcher string `json:"launcher,omitempty"`
	Prompt   string `json:"prompt"`
	Mode     string `json:"permission_mode"`
	Async    bool   `json:"async"`
}

func (c *Client) request(ctx context.Context, method, path string, body, out any) error {
	if c.HubHTTPClient == nil {
		return errors.New("缺少 Hub 授权")
	}
	var b bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&b).Encode(body); err != nil {
			return err
		}
	}
	r, err := http.NewRequestWithContext(ctx, method, c.base+"/api/v1/"+path, &b)
	if err != nil {
		return err
	}
	r.Header = ext.HubHeaders(c.token)
	r.Header.Set("Content-Type", "application/json")
	res, err := c.http.Do(r)
	if err != nil {
		return errors.New("会话请求失败，请核对原生记录")
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return &ext.HubHTTPError{Method: method, Path: "/api/v1/" + path, StatusCode: res.StatusCode}
	}
	if out != nil {
		return json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(out)
	}
	return nil
}

func (c *Client) Sessions(ctx context.Context, machine string) ([]Session, error) {
	return c.sessionPages(ctx, machine, false)
}

// Explicit history requests must not misreport a default window or pagination error as complete history.
func (c *Client) AllSessions(ctx context.Context) ([]Session, error) {
	return c.sessionPages(ctx, "", true)
}

func (c *Client) sessionPages(ctx context.Context, machine string, full bool) ([]Session, error) {
	var all []Session
	seen := map[string]bool{}
	cursor := ""
	cursors := map[string]bool{}
	for page := 0; full || page < 5; page++ {
		if page >= 100 {
			return nil, errors.New("会话历史分页超过安全上限")
		}
		var out struct {
			Sessions   []Session `json:"sessions"`
			HasMore    bool      `json:"has_more"`
			NextCursor string    `json:"next_cursor"`
		}
		q := url.Values{}
		if machine != "" {
			q.Set("machine_id", machine)
		}
		if cursor != "" {
			q.Set("cursor", cursor)
			q.Set("limit", "200")
		}
		path := "sessions"
		if enc := q.Encode(); enc != "" {
			path += "?" + enc
		}
		if err := c.request(ctx, "GET", path, nil, &out); err != nil {
			if !full && page > 0 && len(all) > 0 {
				return all, nil
			}
			return nil, err
		}
		for _, s := range out.Sessions {
			key := s.Machine + "/" + s.ID
			if s.ID == "" || seen[key] {
				continue
			}
			seen[key] = true
			all = append(all, s)
		}
		if !out.HasMore {
			break
		}
		if out.NextCursor == "" || cursors[out.NextCursor] {
			if full {
				return nil, errors.New("会话历史游标无效")
			}
			break
		}
		cursor = out.NextCursor
		cursors[cursor] = true
	}
	return all, nil
}

func (c *Client) Interactions(ctx context.Context) ([]Interaction, error) {
	var out struct {
		Interactions []Interaction `json:"interactions"`
	}
	err := c.request(ctx, "GET", "interactions", nil, &out)
	return out.Interactions, err
}

func (c *Client) ResolveInteraction(ctx context.Context, id string, res InteractionResolution) error {
	eid, err := Path(id)
	if err != nil {
		return err
	}
	return c.request(ctx, "POST", "interactions/"+eid+"/resolve", res, nil)
}

func (c *Client) InterruptSession(ctx context.Context, machine, session string) error {
	pair, err := Path(machine, session)
	if err != nil {
		return err
	}
	return c.request(ctx, "POST", "sessions/"+pair+"/interrupt", nil, nil)
}

func (c *Client) Machines(ctx context.Context) ([]Machine, error) {
	var out struct {
		Machines []Machine `json:"machines"`
	}
	err := c.request(ctx, "GET", "machines", nil, &out)
	return out.Machines, err
}

func (c *Client) Launchers(ctx context.Context) ([]Launcher, error) {
	var out struct {
		Launchers []Launcher `json:"launchers"`
	}
	err := c.request(ctx, "GET", "launchers", nil, &out)
	return out.Launchers, err
}

func (c *Client) MachineLaunchers(ctx context.Context, machine string) ([]Launcher, string, error) {
	mid, err := Path(machine)
	if err != nil {
		return nil, "", err
	}
	var out struct {
		Launchers []Launcher `json:"launchers"`
		Default   struct {
			Provider string `json:"provider"`
			Launcher string `json:"launcher"`
		} `json:"default"`
	}
	err = c.request(ctx, "GET", "machines/"+mid+"/launchers", nil, &out)
	def := out.Default.Provider
	if def == "" {
		def = out.Default.Launcher
	}
	return out.Launchers, def, err
}

type AssistantView struct {
	MachineID     string `json:"machine_id"`
	Main          string `json:"main,omitempty"`
	MainMachineID string `json:"main_machine_id,omitempty"`
	Launcher      string `json:"launcher,omitempty"`
}

type StartConversation struct {
	Prompt         string `json:"prompt"`
	Launcher       string `json:"launcher,omitempty"`
	PermissionMode string `json:"permission_mode,omitempty"`
	ReportTasks    bool   `json:"report_tasks,omitempty"`
}

func (c *Client) Assistant(ctx context.Context) (AssistantView, error) {
	var out AssistantView
	err := c.request(ctx, "GET", "assistant", nil, &out)
	return out, err
}

func (c *Client) StartAssistantConversation(ctx context.Context, req StartConversation) (Session, error) {
	if strings.TrimSpace(req.Prompt) == "" {
		return Session{}, errors.New("启动方向主管对话需要初始上下文")
	}
	var out struct {
		Session Session `json:"session"`
	}
	if err := c.request(ctx, "POST", "assistant/conversations", req, &out); err != nil {
		return Session{}, err
	}
	if out.Session.ID == "" {
		return Session{}, errors.New("Hub 未返回方向主管会话 ID")
	}
	return out.Session, nil
}

// PinAssistantConversation calls the native Persona API to pin an assistant conversation in the sidebar (reusing the existing assistant.ask token with no new permissions).
func (c *Client) PinAssistantConversation(ctx context.Context, sessionID string) error {
	id, err := Path(sessionID)
	if err != nil {
		return err
	}
	return c.request(ctx, "POST", "assistant/conversations/"+id+"/pin", nil, nil)
}

// MakeDirection attempts to promote an existing assistant sidebar conversation into a conversational native direction lead; if the Hub does not allow that route, the caller falls back gracefully to SDK CreateDirection.
func (c *Client) MakeDirection(ctx context.Context, sessionID, project, title string) (ext.Leader, error) {
	id, err := Path(sessionID)
	if err != nil {
		return ext.Leader{}, err
	}
	body := map[string]string{}
	if project != "" {
		body["project"] = project
	}
	if title != "" {
		body["title"] = title
	}
	var out struct {
		Leader *ext.Leader `json:"leader"`
	}
	if err := c.request(ctx, "POST", "assistant/directions/"+id+"/make", body, &out); err != nil {
		return ext.Leader{}, err
	}
	if out.Leader == nil {
		return ext.Leader{}, errors.New("Hub 未返回方向主管对象")
	}
	return *out.Leader, nil
}

func (c *Client) SendMessage(ctx context.Context, machine, session, text, msgID string) error {
	pair, err := Path(machine, session)
	if err != nil {
		return err
	}
	if strings.TrimSpace(text) == "" {
		return errors.New("消息内容不能为空")
	}
	body := map[string]any{"text": text}
	if msgID != "" {
		body["client_msg_id"] = msgID
	}
	return c.request(ctx, "POST", "sessions/"+pair+"/messages", body, nil)
}

func (c *Client) Launch(ctx context.Context, r Start) (string, error) {
	var out struct{ Session Session }
	if r.Machine == "" || r.Cwd == "" || r.Prompt == "" || r.Mode != "plan" && r.Mode != "default" {
		return "", errors.New("请核对机器、工作目录与启动模式")
	}
	err := c.request(ctx, "POST", "sessions", r, &out)
	if err != nil {
		return "", err
	}
	if out.Session.ID == "" {
		return "", errors.New("Hub 未返回会话 ID")
	}
	return out.Session.ID, nil
}

func Path(ids ...string) (string, error) {
	for i, id := range ids {
		if id == "" || id == "." || id == ".." || strings.ContainsAny(id, "/\\\r\n\x00") {
			return "", errors.New("无效的资源标识")
		}
		ids[i] = url.PathEscape(id)
	}
	return strings.Join(ids, "/"), nil
}

func (c *Client) Bind(ctx context.Context, node, machine, session string, detach, interrupt bool) error {
	id, err := Path(node)
	if err != nil {
		return err
	}
	pair, err := Path(machine, session)
	if err != nil {
		return err
	}
	verb := "PUT"
	if detach {
		verb = "DELETE"
		if interrupt {
			if err = c.request(ctx, "POST", "sessions/"+pair+"/interrupt", nil, nil); err != nil {
				return err
			}
		}
	}
	return c.request(ctx, verb, "todos/"+id+"/agents/"+pair, nil, nil)
}

// TranscriptItem represents a single readable message in a session transcript for display in the embedded lead conversation drawer.
type TranscriptItem struct {
	Role     string `json:"role"`
	Kind     string `json:"kind"`
	Text     string `json:"text"`
	ToolName string `json:"tool_name,omitempty"`
	At       string `json:"at,omitempty"`
}

// Transcript fetches recent multi-turn messages for a session (reusing the existing agents.read permission with no new permissions).
func (c *Client) Transcript(ctx context.Context, machine, session string, turns int) ([]TranscriptItem, error) {
	pair, err := Path(machine, session)
	if err != nil {
		return nil, err
	}
	if turns <= 0 {
		turns = 8
	}
	if turns > 20 {
		turns = 20
	}
	var out struct {
		Items []struct {
			Role      string `json:"role"`
			Kind      string `json:"kind"`
			Text      string `json:"text"`
			ToolName  string `json:"tool_name,omitempty"`
			At        string `json:"at,omitempty"`
			CreatedAt string `json:"created_at,omitempty"`
			Timestamp string `json:"timestamp,omitempty"`
		} `json:"items"`
	}
	q := fmt.Sprintf("sessions/%s/items?turns=%d&lazy_images=1", pair, turns)
	if err = c.request(ctx, "GET", q, nil, &out); err != nil {
		return nil, err
	}
	items := make([]TranscriptItem, 0, len(out.Items))
	for _, x := range out.Items {
		txt := strings.TrimSpace(x.Text)
		if txt == "" {
			continue
		}
		role := strings.ToLower(strings.TrimSpace(x.Role))
		kind := strings.ToLower(strings.TrimSpace(x.Kind))
		if role != "user" && role != "assistant" {
			continue
		}
		if kind != "" && kind != "text" && kind != "message" && kind != "markdown" {
			continue
		}
		at := strings.TrimSpace(x.At)
		if at == "" {
			at = strings.TrimSpace(x.CreatedAt)
		}
		if at == "" {
			at = strings.TrimSpace(x.Timestamp)
		}
		items = append(items, TranscriptItem{
			Role:     role,
			Kind:     "text",
			Text:     txt,
			ToolName: x.ToolName,
			At:       at,
		})
	}
	return items, nil
}

func (c *Client) Reply(ctx context.Context, machine, session string) (string, error) {
	pair, err := Path(machine, session)
	if err != nil {
		return "", err
	}
	var out struct {
		Items []struct{ Role, Kind, Text string }
	}
	if err = c.request(ctx, "GET", "sessions/"+pair+"/items?turns=1&lazy_images=1", nil, &out); err != nil {
		return "", err
	}
	for i := len(out.Items) - 1; i >= 0; i-- {
		x := out.Items[i]
		if x.Role == "assistant" && x.Kind == "text" && strings.TrimSpace(x.Text) != "" {
			return x.Text, nil
		}
	}
	return "", errors.New("暂无回复")
}

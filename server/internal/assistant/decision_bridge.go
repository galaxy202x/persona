package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// Decision bridge: optional, default-off non-blocking HTTP callback client that mirrors resolved approval/question
// interactions and persisted todo decisions to an external coordinator endpoint (configured under manager.json
// todos.decision_bridge). Errors or timeouts are logged and never disrupt the Persona flow.

const (
	decisionBridgeTokenHeader   = "X-Lead-Token"
	decisionBridgeMaxTokenBytes = 4096

	bridgeEventInteractionResolved = "interaction_resolved"
	bridgeEventTodoDecisionCreated = "todo_decision_created"
	bridgeEventTodoDecisionUpdated = "todo_decision_updated"
)

var defaultDecisionBridgeHTTPClient = &http.Client{
	// A redirect must not forward X-Lead-Token to another origin. Returning the redirect response itself also keeps
	// the bridge's behavior deterministic for 302 and 307 responses.
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
}

type decisionBridgeState struct {
	mu     sync.RWMutex
	client *http.Client   // optional override for tests
	wg     sync.WaitGroup // tracks in-flight background callbacks for deterministic tests
}

func (b *decisionBridgeState) setClient(c *http.Client) {
	b.mu.Lock()
	b.client = c
	b.mu.Unlock()
}

func (b *decisionBridgeState) httpClient() *http.Client {
	b.mu.RLock()
	c := b.client
	b.mu.RUnlock()
	if c != nil {
		return c
	}
	return defaultDecisionBridgeHTTPClient
}

func (b *decisionBridgeState) wait() { b.wg.Wait() }

type decisionBridgePayload struct {
	Event       string             `json:"event"`
	At          time.Time          `json:"at"`
	TodoID      string             `json:"todo_id,omitempty"`
	TodoTitle   string             `json:"todo_title,omitempty"`
	Status      string             `json:"status,omitempty"`
	Approved    *bool              `json:"approved,omitempty"`
	Interaction *bridgeInteraction `json:"interaction,omitempty"`
	Resolution  *bridgeResolution  `json:"resolution,omitempty"`
	Decision    *bridgeDecision    `json:"decision,omitempty"`
}

type bridgeInteraction struct {
	ID           string `json:"id"`
	MachineID    string `json:"machine_id"`
	SessionID    string `json:"session_id"`
	SessionTitle string `json:"session_title,omitempty"`
	TaskTitle    string `json:"task_title,omitempty"`
	Kind         string `json:"kind"`
	ToolName     string `json:"tool_name,omitempty"`
	Summary      string `json:"summary,omitempty"`
}

// bridgeResolution intentionally omits Resolution.Values (which may contain secret password fields).
type bridgeResolution struct {
	Approve    *bool             `json:"approve,omitempty"`
	Allow      *bool             `json:"allow,omitempty"`
	Always     bool              `json:"always,omitempty"`
	Dismiss    bool              `json:"dismiss,omitempty"`
	Cancel     bool              `json:"cancel,omitempty"`
	Action     string            `json:"action,omitempty"`
	Mode       string            `json:"mode,omitempty"`
	Option     string            `json:"option,omitempty"`
	Options    []string          `json:"options,omitempty"`
	Answers    map[string]string `json:"answers,omitempty"`
	Feedback   string            `json:"feedback,omitempty"`
	Message    string            `json:"message,omitempty"`
	Text       string            `json:"text,omitempty"`
	AnsweredBy string            `json:"answered_by,omitempty"`
	Reason     string            `json:"reason,omitempty"`
}

type bridgeDecision struct {
	ID            string    `json:"id"`
	TodoID        string    `json:"todo_id"`
	Question      string    `json:"question"`
	Choice        string    `json:"choice"`
	Reason        string    `json:"reason,omitempty"`
	Source        string    `json:"source,omitempty"`
	SourceMachine string    `json:"source_machine,omitempty"`
	SourceSession string    `json:"source_session,omitempty"`
	SourceMessage string    `json:"source_message,omitempty"`
	SupersedesID  string    `json:"supersedes_id,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
}

// bridgeApproval forwards a non-failed interaction resolution when decision_bridge.enabled && sync_approvals.
func (s *Service) bridgeApproval(ctx context.Context, r InteractionResolved) {
	if r.Status == "failed" {
		return
	}
	cfg := s.todosConfig(ctx)
	if cfg == nil || !cfg.DecisionBridge.SyncApprovalsOn() {
		return
	}
	todoID, todoTitle := s.activeTodoForSession(r.Interaction.MachineID, r.Interaction.SessionID)
	if todoID == "" && r.Interaction.TodoID != "" {
		todoID = string(r.Interaction.TodoID)
		if t, ok := s.todoNow(todoID); ok {
			todoTitle = t.Title
		}
	}
	payload := decisionBridgePayload{
		Event:     bridgeEventInteractionResolved,
		At:        time.Now().UTC(),
		TodoID:    todoID,
		TodoTitle: todoTitle,
		Status:    r.Status,
		Approved:  resolutionApproved(r.Resolution),
		Interaction: &bridgeInteraction{
			ID:           r.Interaction.ID,
			MachineID:    r.Interaction.MachineID,
			SessionID:    r.Interaction.SessionID,
			SessionTitle: r.Interaction.SessionTitle,
			TaskTitle:    r.Interaction.TaskTitle,
			Kind:         r.Interaction.Kind,
			ToolName:     r.Interaction.ToolName,
			Summary:      r.Interaction.Summary,
		},
		Resolution: &bridgeResolution{
			Approve:    copyBoolPtr(r.Resolution.Approve),
			Allow:      copyBoolPtr(r.Resolution.Allow),
			Always:     r.Resolution.Always,
			Dismiss:    r.Resolution.Dismiss,
			Cancel:     r.Resolution.Cancel,
			Action:     r.Resolution.Action,
			Mode:       r.Resolution.Mode,
			Option:     r.Resolution.Option,
			Options:    append([]string(nil), r.Resolution.Options...),
			Answers:    cloneStringMap(r.Resolution.Answers),
			Feedback:   r.Resolution.Feedback,
			Message:    r.Resolution.Message,
			Text:       r.Resolution.Text,
			AnsweredBy: r.Resolution.AnsweredBy,
			Reason:     r.Resolution.Reason,
		},
	}
	s.dispatchDecisionBridge(cfg.DecisionBridge.Clone(), payload)
}

// bridgeTodoDecision forwards a persisted todo decision create/update when decision_bridge.enabled && sync_todo_decisions.
func (s *Service) bridgeTodoDecision(ctx context.Context, event string, row db.TodoDecisionRow) {
	cfg := s.todosConfig(ctx)
	if cfg == nil || !cfg.DecisionBridge.SyncTodoDecisionsOn() {
		return
	}
	var todoTitle string
	if t, ok := s.todoNow(row.TodoID); ok {
		todoTitle = t.Title
	}
	payload := decisionBridgePayload{
		Event:     event,
		At:        time.Now().UTC(),
		TodoID:    row.TodoID,
		TodoTitle: todoTitle,
		Decision: &bridgeDecision{
			ID:            row.ID,
			TodoID:        row.TodoID,
			Question:      row.Question,
			Choice:        row.Choice,
			Reason:        row.Reason,
			Source:        row.Source,
			SourceMachine: row.SourceMachine,
			SourceSession: row.SourceSession,
			SourceMessage: row.SourceMessage,
			SupersedesID:  row.SupersedesID,
			CreatedAt:     row.CreatedAt,
		},
	}
	s.dispatchDecisionBridge(cfg.DecisionBridge.Clone(), payload)
}

func (s *Service) activeTodoForSession(machineID, sessionID string) (string, string) {
	if machineID == "" || sessionID == "" {
		return "", ""
	}
	return s.todos.activeTodoForSession(machineID, sessionID)
}

func (b *todoBook) activeTodoForSession(machineID, sessionID string) (string, string) {
	b.mu.RLock()
	defer b.mu.RUnlock()
	todoID := b.activeBySession[[2]string{machineID, sessionID}]
	if todoID == "" {
		return "", ""
	}
	if t := b.todos[todoID]; t != nil {
		return todoID, t.Title
	}
	return todoID, ""
}

func (s *Service) dispatchDecisionBridge(cfg *assistantwire.DecisionBridgeConfig, payload decisionBridgePayload) {
	if cfg == nil {
		return
	}
	endpoint := strings.TrimSpace(cfg.Endpoint)
	if endpoint == "" {
		s.logf("decision bridge: skipped %s: endpoint is empty", payload.Event)
		return
	}
	body, err := json.Marshal(payload)
	if err != nil {
		s.logf("decision bridge: marshal %s: %v", payload.Event, err)
		return
	}
	s.dbridge.wg.Add(1)
	go func() {
		defer s.dbridge.wg.Done()
		s.postDecisionBridge(cfg, endpoint, payload.Event, body)
	}()
}

func (s *Service) postDecisionBridge(cfg *assistantwire.DecisionBridgeConfig, endpoint, event string, body []byte) {
	if !decisionBridgeEndpointAllowed(endpoint) {
		s.logf("decision bridge: %s: endpoint must use HTTPS or loopback HTTP; skipped", event)
		return
	}
	var token string
	if tf := strings.TrimSpace(cfg.TokenFile); tf != "" {
		var err error
		token, err = readBridgeTokenFile(tf)
		if err != nil {
			s.logf("decision bridge: %s: token file invalid: %v", event, err)
			return
		}
	}
	reqCtx, cancel := context.WithTimeout(context.Background(), cfg.Timeout())
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		s.logf("decision bridge: %s: build request: %v", event, err)
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set(decisionBridgeTokenHeader, token)
	}
	resp, err := s.dbridge.httpClient().Do(req)
	if err != nil {
		s.logf("decision bridge: %s: request failed: %v", event, err)
		return
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 4096))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		s.logf("decision bridge: %s: endpoint returned HTTP %d", event, resp.StatusCode)
	}
}

// decisionBridgeEndpointAllowed permits encrypted endpoints anywhere, but plaintext HTTP only on this machine.
// Hostname comparison uses URL parsing so lookalikes such as 127.0.0.1.example.com are not treated as loopback.
func decisionBridgeEndpointAllowed(endpoint string) bool {
	u, err := url.Parse(endpoint)
	if err != nil || u.Hostname() == "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return true
	case "http":
		host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
		if host == "localhost" {
			return true
		}
		if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
			return true
		}
	}
	return false
}

// readBridgeTokenFile reads a token from a regular file with no group/other permissions (0600 or stricter).
// Returned errors never include file contents.
func readBridgeTokenFile(path string) (string, error) {
	p, err := expandBridgeHome(path)
	if err != nil {
		return "", err
	}
	fi, err := os.Lstat(p)
	if err != nil {
		return "", fmt.Errorf("stat: %w", err)
	}
	if !fi.Mode().IsRegular() {
		return "", errors.New("must be a regular file")
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("permissions %#o are too open (want 0600)", fi.Mode().Perm())
	}
	f, err := os.Open(p)
	if err != nil {
		return "", fmt.Errorf("open: %w", err)
	}
	defer f.Close()
	ffi, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("fstat: %w", err)
	}
	if !os.SameFile(fi, ffi) {
		return "", errors.New("file changed while opening")
	}
	raw, err := io.ReadAll(io.LimitReader(f, decisionBridgeMaxTokenBytes+1))
	if err != nil {
		return "", fmt.Errorf("read: %w", err)
	}
	if len(raw) > decisionBridgeMaxTokenBytes {
		return "", errors.New("file too large")
	}
	tok := strings.TrimSpace(string(raw))
	if tok == "" {
		return "", errors.New("file is empty")
	}
	return tok, nil
}

func expandBridgeHome(path string) (string, error) {
	p := strings.TrimSpace(path)
	if p == "~" || strings.HasPrefix(p, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", fmt.Errorf("home dir: %w", err)
		}
		if p == "~" {
			return home, nil
		}
		return filepath.Join(home, p[2:]), nil
	}
	return p, nil
}

func resolutionApproved(r proto.Resolution) *bool {
	if r.Approve != nil {
		return copyBoolPtr(r.Approve)
	}
	if r.Allow != nil {
		return copyBoolPtr(r.Allow)
	}
	if r.Dismiss || r.Cancel {
		v := false
		return &v
	}
	return nil
}

func copyBoolPtr(b *bool) *bool {
	if b == nil {
		return nil
	}
	v := *b
	return &v
}

func cloneStringMap(m map[string]string) map[string]string {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]string, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

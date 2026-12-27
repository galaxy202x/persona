package cursor

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Pure Cursor pane/transcript/assistant-send helpers extracted from internal/node so node root
// keeps only thin wiring against agentexec/cursor.

// findTranscript locates the JSONL transcript file for a Cursor conversation UUID under home.
func findTranscript(home, native string) string {
	projects := filepath.Join(cursorRoot(home), "projects")
	for _, project := range cursorDirs(projects) {
		folder := filepath.Join(projects, project, "agent-transcripts")
		for _, p := range []string{
			filepath.Join(folder, native, native+".jsonl"),
			filepath.Join(folder, native+".jsonl"),
		} {
			if st, err := os.Lstat(p); err == nil && st.Mode().IsRegular() && st.Size() <= cursorTranscriptMax {
				return p
			}
		}
	}
	return ""
}

// readTranscriptEnded inspects the final JSONL line of path to report whether the last event is turn_ended.
func readTranscriptEnded(path string, size int64) (ended, ok bool) {
	f, err := os.Open(path)
	if err != nil {
		return false, false
	}
	defer f.Close()
	if size <= 0 {
		return false, true
	}
	const tail = 8 << 10
	off := max(size-tail, 0)
	buf := make([]byte, size-off)
	n, err := f.ReadAt(buf, off)
	if err != nil && !errors.Is(err, io.EOF) {
		return false, false
	}
	buf = bytes.TrimRight(buf[:n], " \t\r\n")
	if i := bytes.LastIndexByte(buf, '\n'); i >= 0 {
		buf = buf[i+1:]
	}
	var rec struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(buf, &rec) == nil && rec.Type == "turn_ended", true
}

// SanitizeHookTranscriptPath accepts tp only when it is an absolute path inside the Cursor home
// (resolving the deepest existing ancestor symlink of both) and its basename matches "<conv>.jsonl".
func SanitizeHookTranscriptPath(home, conv, tp string) string {
	conv = strings.TrimSpace(conv)
	if conv == "" || tp == "" || strings.ContainsAny(conv, `/\`) {
		return ""
	}
	if !filepath.IsAbs(tp) || !pathUnderRoot(cursorRoot(home), tp) || !strings.EqualFold(filepath.Base(tp), conv+".jsonl") {
		return ""
	}
	return tp
}

func pathUnderRoot(dir, path string) bool {
	if dir == "" || path == "" {
		return false
	}
	real := func(p string) string {
		p = filepath.Clean(p)
		if r, err := filepath.EvalSymlinks(p); err == nil {
			return r
		}
		cur := p
		var tail []string
		for {
			parent := filepath.Dir(cur)
			if parent == cur {
				return p
			}
			tail = append(tail, filepath.Base(cur))
			cur = parent
			if r, err := filepath.EvalSymlinks(cur); err == nil {
				slices.Reverse(tail)
				return filepath.Join(append([]string{r}, tail...)...)
			}
		}
	}
	d, p := real(dir), real(path)
	rel, err := filepath.Rel(d, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// NormalizeDefaultMode normalizes a Cursor ACP default permission mode, falling back to
// bypassPermissions when mode is empty or unsupported.
func NormalizeDefaultMode(mode string) string {
	mode = strings.TrimSpace(mode)
	if mode != "" {
		mode = normalizeCursorACPMode(mode)
	}
	if !cursorACPPermissionModes.Has(mode) {
		return proto.ModeBypass
	}
	return mode
}

// HasACPDiskSession reports whether id is a valid Cursor ACP session ID with an existing
// session directory on disk under home.
func HasACPDiskSession(home, id string) bool {
	uuid, ok := cursorACPUUIDFromID(id)
	if !ok {
		return false
	}
	dir := filepath.Join(cursorACPSessionsRoot(home), uuid)
	_, ok = readCursorACPDiskSession(dir, uuid)
	return ok
}

// ShouldFallbackStartError reports whether a Cursor ACP start failure RPC code allows falling back to a local terminal engine.
func ShouldFallbackStartError(code string) bool {
	return code == codeCursorACPUnavailable || code == codeCursorACPHandshakeFailed
}

// IsAuthoritativeAssistantID reports whether sessionID is a canonical, non-pending Cursor ACP session ID eligible
// for authoritative assistant session identity.
func IsAuthoritativeAssistantID(sessionID string) bool {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || strings.HasPrefix(sessionID, AssistantPendingPrefix) {
		return false
	}
	_, ok := cursorACPUUIDFromID(sessionID)
	return ok
}

// ClassifyPaneTransition classifies a live Cursor pane's transition from oldID (previous live map ID) and prevBound
// (previous pane binding) to newID. At most one of upgradeFallback or rebindConversation is true.
func ClassifyPaneTransition(oldID, prevBound, newID string) (upgradeFallback, rebindConversation bool) {
	if oldID != "" && oldID != newID && !isCursorSessionID(oldID) && isCursorSessionID(newID) {
		return true, false
	}
	if isCursorSessionID(newID) && prevBound != newID {
		return false, true
	}
	return false, false
}

// applyPaneHookEvent transitions a pane's cursorPaneReport for one non-preCompact hook event.
func applyPaneHookEvent(prev PaneReport, had bool, h HookInput, transcriptPath string, now time.Time) (next PaneReport, ignore bool) {
	conv := h.Conversation()
	next = prev
	switch h.Event() {
	case "sessionStart":
		next = cursorPaneReport{conversation: conv}
	case "beforeSubmitPrompt":
		if conv != prev.conversation {
			next = cursorPaneReport{conversation: conv}
		}
		next.turnAt = now
		next.command = ""
	default:
		// A tool event or a stop of another conversation (a subagent's) does not move the pane's link.
		if had && prev.conversation != "" && conv != prev.conversation {
			return prev, true
		}
		next.conversation = conv
		switch h.Event() {
		case "beforeShellExecution", "beforeMCPExecution":
			next.command = h.Command()
			next.commandAt = now
			if next.turnAt.IsZero() {
				next.turnAt = now
			}
		case "postToolUse":
			next.command = ""
			if next.turnAt.IsZero() {
				next.turnAt = now
			}
		case "stop", "sessionEnd":
			next.turnAt = time.Time{}
			next.command = ""
		}
	}
	if transcriptPath != "" {
		next.path = transcriptPath
	}
	next.event = h.Event()
	next.at = now
	return next, false
}

// guessConversation matches a single newly created Cursor conversation in candidateCwds to title.
func guessConversation(
	home, title string,
	launchAt time.Time,
	candidateCwds []string,
	taken map[string]bool,
	transcriptOf func(string) string,
) string {
	title = strings.TrimSpace(title)
	if title == "" {
		return ""
	}
	var cwds []string
	for _, d := range candidateCwds {
		if d == "" {
			continue
		}
		for _, cand := range []string{d, filepath.Clean(d)} {
			if cand != "" && !slices.Contains(cwds, cand) {
				cwds = append(cwds, cand)
			}
		}
		if real, err := filepath.EvalSymlinks(d); err == nil {
			if clean := filepath.Clean(real); clean != "" && !slices.Contains(cwds, clean) {
				cwds = append(cwds, clean)
			}
		}
	}
	var hits []string
	for _, cwd := range cwds {
		dir := cursorWorkspaceDir(cursorRoot(home), cwd)
		for _, native := range cursorDirs(dir) {
			lower := strings.ToLower(native)
			if !cursorUUID.MatchString(native) || slices.Contains(hits, lower) {
				continue
			}
			m, ok := readCursorChatMeta(filepath.Join(dir, native, "meta.json"))
			if !ok || m.CreatedAtMs < launchAt.UnixMilli() {
				continue
			}
			chatTitle := strings.TrimSpace(m.Title)
			if chatTitle == "" && transcriptOf != nil {
				if tp := transcriptOf(lower); tp != "" {
					chatTitle = strings.TrimSpace(cursorTranscriptTitle(tp))
				}
			}
			if chatTitle != title {
				continue
			}
			hits = append(hits, lower)
		}
	}
	if len(hits) == 1 && !taken[hits[0]] {
		return hits[0]
	}
	return ""
}

// DecoratePaneSession updates a proto.Session row with rev, updated_at, and last assistant text from snap.
func DecoratePaneSession(s *proto.Session, snap *Snapshot, makeSnippet func(string) string) {
	if s == nil || snap == nil {
		return
	}
	if rev := snap.size; rev > s.Rev {
		s.Rev = rev
	}
	if s.UpdatedAt.IsZero() || snap.mtime.After(s.UpdatedAt) {
		s.UpdatedAt = snap.mtime.UTC()
	}
	if s.LastText == "" {
		for i := len(snap.items) - 1; i >= 0; i-- {
			if it := snap.items[i]; it.Role == "assistant" && it.Kind == "text" {
				s.LastText = makeSnippet(it.Text)
				break
			}
		}
	}
}

// ResolvePaneStatus computes a Cursor terminal pane's status from baseStatus, hook state, and transcript tail.
func ResolvePaneStatus(
	baseStatus string,
	r PaneReport,
	hooked bool,
	now time.Time,
	transcriptOf func(string) string,
	transcriptEnded func(string) (bool, time.Time, bool),
	fallbackPath func() string,
) string {
	switch baseStatus {
	case proto.StatusWorking:
		return baseStatus
	case proto.StatusBlocked:
		if hooked && r.turnAt.IsZero() && (r.event == "stop" || r.event == "sessionEnd" || r.event == "sessionStart") {
			return proto.StatusIdle
		}
		return baseStatus
	}
	if hooked {
		if r.turnAt.IsZero() || now.Sub(r.at) > cursorTurnStale {
			return baseStatus
		}
		path := r.path
		if path == "" && transcriptOf != nil {
			path = transcriptOf(r.conversation)
		}
		if path != "" && transcriptEnded != nil {
			if ended, mtime, ok := transcriptEnded(path); ok && ended && mtime.After(r.turnAt) {
				return baseStatus
			}
		}
		return proto.StatusWorking
	}
	if fallbackPath != nil && transcriptEnded != nil {
		if path := fallbackPath(); path != "" {
			if ended, mtime, ok := transcriptEnded(path); ok && !ended && now.Sub(mtime) < cursorWriteFresh {
				return proto.StatusWorking
			}
		}
	}
	return baseStatus
}

// WithAssistantCap advertises Assistant=true on the built-in Cursor launcher only when capable.
func WithAssistantCap(ls []proto.Launcher, capable bool) []proto.Launcher {
	if len(ls) == 0 {
		return ls
	}
	var out []proto.Launcher
	for i, l := range ls {
		if l.Agent == "cursor" && !proto.IsExternalLauncher(l.Name) && l.Source != proto.SourceRuntime {
			if l.Assistant != capable {
				if out == nil {
					out = append([]proto.Launcher(nil), ls...)
				}
				out[i].Assistant = capable
			}
		}
	}
	if out != nil {
		return out
	}
	return ls
}

// LendsAssistantCap: runtime names no launcher in its hello, but its connection makes the shell's Cursor launcher an
// assistant (WithAssistantCap). The hub has to list the launchers again when it connects, else it goes on refusing Cursor.
func LendsAssistantCap(runtime string) bool { return runtime == cursorACPRuntimeID }

// SwitchACP sets the manager's cursor_acp switch. What the launchers can run changes with it, so a change is announced
// to hub (nil: none connected) as launchers.changed.
func SwitchACP(off *atomic.Bool, on bool, hub *rpc.Peer) {
	if off.Swap(!on) == on && hub != nil {
		_ = hub.Notify("launchers.changed", buswire.None{})
	}
}

// ValidateAssistantSend checks Cursor ACP assistant pre-flight constraints before starting or sending a turn.
func ValidateAssistantSend(
	ctx context.Context,
	enabled, connected, isInbox, strict, hasConfigDir, hasOrchestrator bool,
	refusal func(code, msg string, retryable bool, reason string) error,
) error {
	if !enabled {
		return refusal(proto.CodeLauncherIncompatible, errAssistantDisabled.Error(), false, "cursor_assistant_disabled")
	}
	if !connected {
		return refusal(codeCursorACPUnavailable, "Cursor ACP runtime is not connected.", true, "")
	}
	if isInbox {
		return refusal(
			proto.CodeLauncherIncompatible,
			i18n.T(i18n.From(ctx), "rpc-errors.inbox_launcher_unsupported"),
			false,
			"inbox_launcher_unsupported",
		)
	}
	if strict {
		return refusal(proto.CodeLauncherIncompatible, "Cursor ACP assistant supports Main Chat only.", false, "cursor_assistant_main_only")
	}
	if hasConfigDir {
		return errors.New(assistantwire.ConfigDirClaudeOnly)
	}
	if hasOrchestrator {
		return errors.New("orchestrator settings require an Antigravity runtime")
	}
	return nil
}

// AssistantError words an expired cursor-agent sign-in for an assistant chat; every other error passes as it is. The
// message is never moved to another launcher. The bridge refuses with this code only before it queues the prompt, so
// nothing reached Cursor: without saying so the send would count as one that may have gone in (sessionexec.Uncertain).
func AssistantError(ctx context.Context, err error) error {
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != codeCursorACPAuthRequired {
		return err
	}
	return &rpc.Error{Code: codeCursorACPAuthRequired, Message: i18n.T(i18n.From(ctx), "rpc-errors.assistant_cursor_signed_out"), Data: json.RawMessage(`{"delivered":"none","retryable":false}`)}
}

type noticeLangKey struct{}

// WithNoticeLang carries the reader's language for signedOutNotice alone. It is not i18n.With: the node's other texts,
// other launchers' among them, keep the language they had.
func WithNoticeLang(ctx context.Context, lang i18n.Lang) context.Context {
	return context.WithValue(ctx, noticeLangKey{}, lang)
}

func noticeLang(ctx context.Context) i18n.Lang {
	lang, _ := ctx.Value(noticeLangKey{}).(i18n.Lang)
	return lang
}

// signedOutNotice is what a turn that found cursor-agent signed out says in an assistant chat: AssistantError's words.
// Without a language it knows (an older manager names none) it stays text.
func signedOutNotice(lang i18n.Lang, text string) string {
	if !i18n.Valid(lang) {
		return text
	}
	return i18n.T(lang, "rpc-errors.assistant_cursor_signed_out")
}

// NormalizeAssistantMode normalizes an assistant permission mode or applies defaultMode for new sessions.
func NormalizeAssistantMode(mode string, isNew bool, defaultMode func() string) string {
	if mode != "" {
		mode = normalizeCursorACPMode(mode)
		if !cursorACPPermissionModes.Has(mode) {
			return defaultMode()
		}
		return mode
	}
	if isNew {
		return defaultMode()
	}
	return ""
}

// AssistantSendParams is the typed session.send RPC payload for a Cursor ACP assistant turn.
type AssistantSendParams struct {
	sessionID          string
	text               string
	assistantSessionID string
	liveContext        string
	images             []proto.Image
	permissionMode     string
	model              string
	effort             string
	lang               i18n.Lang
}

// MarshalJSON encodes the Cursor ACP assistant session.send RPC payload.
func (p AssistantSendParams) MarshalJSON() ([]byte, error) {
	type wire struct {
		SessionID          string        `json:"session_id"`
		Text               string        `json:"text"`
		AssistantSessionID string        `json:"assistant_session_id"`
		Context            string        `json:"context,omitempty"`
		Images             []proto.Image `json:"images,omitempty"`
		PermissionMode     string        `json:"permission_mode,omitempty"`
		Model              string        `json:"model,omitempty"`
		Effort             string        `json:"effort,omitempty"`
		Lang               i18n.Lang     `json:"lang,omitempty"`
	}
	return json.Marshal(wire{
		SessionID:          p.sessionID,
		Text:               p.text,
		AssistantSessionID: p.assistantSessionID,
		Context:            p.liveContext,
		Images:             p.images,
		PermissionMode:     p.permissionMode,
		Model:              p.model,
		Effort:             p.effort,
		Lang:               p.lang,
	})
}

// BuildAssistantSendParams builds the typed session.send RPC payload for a Cursor ACP assistant turn.
func BuildAssistantSendParams(ctx context.Context, id, text, liveContext string, images []proto.Image, callerModeExplicit bool, mode, resolvedModel, effort string) AssistantSendParams {
	p := AssistantSendParams{
		sessionID:          id,
		text:               text,
		assistantSessionID: id,
		liveContext:        liveContext,
		model:              resolvedModel,
		effort:             effort,
		lang:               noticeLang(ctx),
	}
	if len(images) > 0 {
		p.images = images
	}
	if callerModeExplicit && mode != "" {
		p.permissionMode = mode
	}
	return p
}

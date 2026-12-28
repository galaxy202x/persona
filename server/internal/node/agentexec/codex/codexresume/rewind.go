package codexresume

import (
	"context"
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Wire codes for a Codex rewind that did not happen. They mirror the node's
// rewind codes so the clients see identical structured errors.
const (
	CodeBusy        = "rewind_busy"
	CodeUnsupported = "rewind_unsupported"
	CodeMismatch    = "rewind_mismatch"
	CodeFailed      = "rewind_failed"
)

func rewindError(code, message string) error {
	return &rpc.Error{Code: code, Message: message}
}

// Turn is one decoded Codex history turn with the fields target planning needs.
// Cross-package data keeps its fields unexported and goes through accessors.
type Turn struct {
	id     string
	status string
	// userTexts holds one entry per userMessage item: that item's text parts joined.
	userTexts []string
}

// NewTurn builds a turn snapshot.
func NewTurn(id, status string, userTexts []string) Turn {
	return Turn{id: id, status: status, userTexts: userTexts}
}

// ID returns the turn id.
func (t Turn) ID() string { return t.id }

// Status returns the turn status.
func (t Turn) Status() string { return t.status }

// UserTexts returns the per-user-message texts.
func (t Turn) UserTexts() []string { return t.userTexts }

// Options is the resolved rewind target selection.
type Options struct {
	prompt       string
	occurrence   int
	promptsAfter *int
}

// NewOptions builds the target selection.
func NewOptions(prompt string, occurrence int, promptsAfter *int) Options {
	return Options{prompt: prompt, occurrence: occurrence, promptsAfter: promptsAfter}
}

// Prompt returns the target prompt text.
func (o Options) Prompt() string { return o.prompt }

// Occurrence returns the counting-from-the-end occurrence.
func (o Options) Occurrence() int { return o.occurrence }

// PromptsAfter returns the optional prompts-after constraint.
func (o Options) PromptsAfter() *int { return o.promptsAfter }

// Items are the items of one turn of an app-server's history, as thread/turns/list and thread/read answer them.
type Items []struct {
	Type     string `json:"type"`
	ClientID string `json:"clientId"`
	Content  []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

// UserTexts is what each user message among them says. Persona's word on a refused action is none, as in the parsed conversation
// that the counts are compared with.
func (items Items) UserTexts() (texts []string) {
	for i, item := range items {
		if item.Type != "userMessage" {
			continue
		}
		var parts []string
		for _, part := range item.Content {
			if part.Type == "text" {
				parts = append(parts, part.Text)
			}
		}
		if text := strings.Join(parts, "\n"); !prompts.SaidByPersona(text, item.ClientID, i == 0) {
			texts = append(texts, text)
		}
	}
	return texts
}

// JSON page envelopes. T is the caller's row type (the node keeps its own
// codexRewindTurn so non-extracted callers and tests keep their shape).
type turnsPage[T any] struct {
	Data       []T    `json:"data"`
	NextCursor string `json:"nextCursor"`
}

type legacyTurnsPage[T any] struct {
	Thread struct {
		ID    string `json:"id"`
		Turns []T    `json:"turns"`
	} `json:"thread"`
}

type turnsListParams struct {
	ThreadID      string `json:"threadId"`
	SortDirection string `json:"sortDirection"`
	ItemsView     string `json:"itemsView"`
	Limit         int    `json:"limit"`
	Cursor        string `json:"cursor,omitempty"`
}

type threadReadParams struct {
	ThreadID     string `json:"threadId"`
	IncludeTurns bool   `json:"includeTurns"`
}

// Caller is the narrow app-server RPC surface the rewind core needs.
type Caller interface {
	Call(ctx context.Context, method string, params, out any) error
}

// CallerFunc adapts a function to Caller.
type CallerFunc func(ctx context.Context, method string, params, out any) error

// Call implements Caller.
func (f CallerFunc) Call(ctx context.Context, method string, params, out any) error {
	return f(ctx, method, params, out)
}

// MethodMissing reports whether an RPC error is JSON-RPC -32601 (method absent),
// which selects the legacy thread/read fallback.
type MethodMissing func(error) bool

// ReadTurns reads oldest first, following nextCursor and decoding each row into
// T. A missing turns/list method falls back to thread/read once. A repeated page
// cursor is a failure rather than an infinite loop.
func ReadTurns[T any](ctx context.Context, c Caller, threadID string, missing MethodMissing) ([]T, error) {
	var turns []T
	cursor := ""
	seen := map[string]bool{}
	for {
		params := turnsListParams{
			ThreadID:      threadID,
			SortDirection: "asc",
			ItemsView:     "full",
			Limit:         100,
			Cursor:        cursor,
		}
		var page turnsPage[T]
		err := c.Call(ctx, "thread/turns/list", params, &page)
		if missing(err) && cursor == "" {
			var old legacyTurnsPage[T]
			err = c.Call(ctx, "thread/read", threadReadParams{ThreadID: threadID, IncludeTurns: true}, &old)
			if err == nil && old.Thread.ID != "" && old.Thread.ID != threadID {
				return nil, rewindError(CodeMismatch, "The Codex conversation changed.")
			}
			return old.Thread.Turns, err
		}
		if err != nil {
			return nil, err
		}
		turns = append(turns, page.Data...)
		if page.NextCursor == "" {
			return turns, nil
		}
		if seen[page.NextCursor] {
			return nil, rewindError(CodeFailed, "Codex repeated a history page. Reload the conversation before rewinding.")
		}
		seen[page.NextCursor], cursor = true, page.NextCursor
	}
}

// PlanTarget selects the turn index and prompt text to rewind to. A target's
// occurrence and prompts_after count the first user input of each turn, as the
// apps do: one that came into a running turn is queued there and in no list. The match ignores all whitespace.
func PlanTarget(turns []Turn, o Options) (int, string, error) {
	return planTarget(turns, o, func(text string) (string, bool) { return text, squash(text) == squash(o.prompt) })
}

func squash(s string) string { return strings.Join(strings.Fields(s), "") }

// planTarget is PlanTarget with match saying whether an input is the prompt, and the words it goes back as.
func planTarget(turns []Turn, o Options, match func(text string) (prompt string, same bool)) (int, string, error) {
	type input struct {
		turn int
		text string
	}
	var all, opening []input // opening: the first of each turn, the only ones that Codex can go back to
	steered := false         // a message that came into a running turn has these words
	for ti, turn := range turns {
		if turn.status == "inProgress" {
			return 0, "", rewindError(CodeBusy, "Codex has an unfinished turn.")
		}
		for n, text := range turn.userTexts {
			all = append(all, input{ti, text})
			if n == 0 {
				opening = append(opening, all[len(all)-1])
			} else if _, same := match(text); same {
				steered = true
			}
		}
	}
	// pick finds the message in inputs that o names, seen: how many had its words.
	pick := func(inputs []input) (turn int, prompt string, seen int, ok bool) {
		for i := len(inputs) - 1; i >= 0; i-- {
			words, same := match(inputs[i].text)
			if !same {
				continue
			}
			if seen++; seen < o.occurrence {
				continue
			}
			return inputs[i].turn, words, seen, o.promptsAfter == nil || len(inputs)-1-i == *o.promptsAfter
		}
		return 0, "", seen, false
	}
	turn, prompt, seen, ok := pick(opening)
	// A caller that cannot tell which messages came into a running turn (the turn's start is not in what it read) counted them all.
	// Where that names a message of another turn, nobody knows which one was meant.
	other, _, _, both := pick(all)
	if ok && (!both || other == turn) {
		return turn, prompt, nil
	}
	if steered && (ok || seen < o.occurrence) {
		return 0, "", rewindError(CodeUnsupported, "Codex can rewind to the first message of a turn. Select that message to rewind this turn.")
	}
	return 0, "", rewindError(CodeMismatch, "The selected message moved. Reload the conversation before rewinding.")
}

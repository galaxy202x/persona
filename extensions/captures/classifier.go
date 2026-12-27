package main

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

const (
	noteMost  = 2000 // how much of a capture the model reads, in characters
	titleMost = 60

	// sortTimeout bounds one model call on the hub; sortWait also covers a hub that never answers.
	sortTimeout = time.Minute
	sortWait    = 90 * time.Second
)

//go:embed prompts/capture_sort.md
var sortPrompt string

// The closed vocabularies of a sorting answer, the same as the built-in module's.
var (
	sortActions    = []string{"keep", "discuss", "research"}
	sortCategories = []string{"health", "finance", "relationships", "emotion", "legal_id"}
	sortSchema     = sortAnswerSchema()
)

// errClassifierUnavailable means no model can answer now: none is configured, its connection is held, or the owner took
// the permission back. The capture stays new and no try is counted.
var errClassifierUnavailable = errors.New("no model can sort captures now")

type modelCompleter interface {
	ModelComplete(context.Context, wire.ModelCompleteParams) (wire.ModelCompleteResult, error)
}

// modelClassifier sorts a capture with one model.complete call on the model the owner picked for this extension.
type modelClassifier struct{ model modelCompleter }

func newModelClassifier(model modelCompleter) *modelClassifier { return &modelClassifier{model: model} }

type sortAnswer struct {
	Action     string   `json:"action"`
	Title      string   `json:"title"`
	Deep       bool     `json:"deep"`
	Categories []string `json:"categories"`
}

func sortAnswerSchema() json.RawMessage {
	raw, err := json.Marshal(map[string]any{
		"type":     "object",
		"required": []string{"action", "title", "deep", "categories"},
		"properties": map[string]any{
			"action":     map[string]any{"enum": sortActions},
			"title":      map[string]any{"type": "string"},
			"deep":       map[string]any{"type": "boolean"},
			"categories": map[string]any{"type": "array", "items": map[string]any{"enum": sortCategories}},
		},
	})
	if err != nil {
		panic(err) // fixed literals
	}
	return raw
}

func (c *modelClassifier) Classify(ctx context.Context, capture Capture) (Classification, error) {
	if err := ctx.Err(); err != nil {
		return Classification{}, err
	}
	note := buildSortNote(capture.Text, capture.URL, noteMost)
	var input bytes.Buffer
	encoder := json.NewEncoder(&input)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(struct {
		Note   string `json:"note"`
		Source Source `json:"source"`
	}{note, capture.Source}); err != nil {
		return Classification{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, sortWait)
	defer cancel()
	result, err := c.model.ModelComplete(ctx, wire.ModelCompleteParams{
		System:         sortPrompt,
		Messages:       []wire.ModelMessage{{Role: "user", Content: strings.TrimSuffix(input.String(), "\n")}},
		JSONSchema:     sortSchema,
		TimeoutSeconds: int(sortTimeout / time.Second),
		Label:          "sort",
	})
	if err != nil {
		if modelUnavailable(err) {
			return Classification{}, fmt.Errorf("%w: %w", errClassifierUnavailable, err)
		}
		return Classification{}, err
	}
	raw := bytes.TrimSpace(result.JSON)
	if len(raw) == 0 || raw[0] != '{' {
		return Classification{}, errors.New("decode the sorting answer: expected a JSON object")
	}
	var answer sortAnswer
	if err := json.Unmarshal(raw, &answer); err != nil {
		return Classification{}, fmt.Errorf("decode the sorting answer: %w", err)
	}
	// Failing to supply a categories array must fail closed; defaulting to empty would make a sensitive capture nameable.
	if answer.Categories == nil {
		return Classification{}, errors.New("the sorting answer omitted categories")
	}
	out := Classification{Title: clipRunes(oneLine(answer.Title), titleMost), Action: answer.Action, Deep: answer.Deep, Tagged: true}
	if !slices.Contains(sortActions, out.Action) {
		out.Action = "keep"
	}
	for _, name := range answer.Categories {
		// Dropping a category this version does not know would make a sensitive capture nameable.
		if !slices.Contains(sortCategories, name) {
			return Classification{}, errors.New("the sorting answer has an unknown category")
		}
		out.Categories = append(out.Categories, Category{Name: name})
	}
	return out, nil
}

// buildSortNote bounds the prompt payload to limit runes while keeping a present URL visible to the classifier
// even when the note text itself exceeds the budget.
func buildSortNote(text, rawURL string, limit int) string {
	text = strings.TrimSpace(text)
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return truncateRunes(text, limit)
	}
	if text == "" {
		return truncateRunes(rawURL, limit)
	}
	textRunes := []rune(text)
	urlRunes := []rune(rawURL)
	if len(textRunes)+1+len(urlRunes) <= limit {
		return text + "\n" + rawURL
	}
	if len(urlRunes) >= limit {
		return string(urlRunes[:limit])
	}
	textBudget := limit - 1 - len(urlRunes)
	if textBudget <= 0 {
		return rawURL
	}
	return string(textRunes[:textBudget]) + "\n" + rawURL
}

func truncateRunes(value string, limit int) string {
	if limit <= 0 {
		return ""
	}
	runes := []rune(value)
	if len(runes) <= limit {
		return value
	}
	return string(runes[:limit])
}

// modelUnavailable tells a model that cannot be asked now from a call that failed. With several candidates it holds only
// when none of them could be asked.
func modelUnavailable(err error) bool {
	if errors.Is(err, ext.ErrClosed) {
		return true
	}
	var failure *ext.Error
	if !errors.As(err, &failure) {
		return false
	}
	if failure.Code != wire.ModelErrorCodeModelCandidatesFailed {
		return unavailableCode(failure.Code)
	}
	var data wire.ModelCandidatesFailed
	if json.Unmarshal(failure.Data, &data) != nil || len(data.Attempts) == 0 {
		return false
	}
	return !slices.ContainsFunc(data.Attempts, func(a wire.ModelAttempt) bool { return !unavailableCode(a.Code) })
}

func unavailableCode(code string) bool {
	switch code {
	case wire.ModelErrorCodeModelPaused, wire.ModelErrorCodeModelUnavailable, wire.ModelErrorCodeAssistantOffline,
		wire.ErrorCodePermissionDenied:
		return true
	}
	return false
}

package askround

import (
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/askround/askroundwire"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// SourceCheck drops the private basis and any report predating the
// owner's reopening of this question.
func (a AskTodo) SourceCheck(reopened *time.Time) assistantwire.DecisionCheck {
	c := a.Recheck
	if c == nil || c.At.IsZero() || c.At.Before(a.AskedAt) || !a.AskerClosedAt.IsZero() || reopened != nil && !c.At.After(*reopened) || strings.TrimSpace(c.Basis) == "" {
		return assistantwire.DecisionCheck{}
	}
	switch c.Outcome {
	case askroundwire.RecheckValid:
		return assistantwire.DecisionCheck{At: c.At, Outcome: assistantwire.DecisionCheckValid}
	case askroundwire.RecheckUnknown:
		return assistantwire.DecisionCheck{At: c.At, Outcome: assistantwire.DecisionCheckUnknown}
	}
	return assistantwire.DecisionCheck{}
}

func (a AskTodo) recheckDue(now time.Time) bool {
	check := a.SourceCheck(nil)
	return check.At.IsZero() || check.At.After(now) || now.Sub(check.At) >= assistantwire.DecisionCheckPeriod
}

func (a AskTodo) asker(machine, self string) bool {
	return machine != "" && self != "" && string(a.MachineID) == machine && string(a.SessionID) == self
}

// CheckNote is private to the caller that recorded the source check. Do not
// copy source material into the shared snapshot or the owner's original notes.
func (a AskTodo) CheckNote(machine, self string, outward bool) string {
	if outward || a.Recheck == nil || !a.asker(machine, self) {
		return ""
	}
	return fmt.Sprintf("asker source check (%s): %s, %q\n", a.Recheck.At.UTC().Format(time.RFC3339), a.Recheck.Outcome, a.Recheck.Basis)
}

func parseCheck(raw json.RawMessage, now time.Time) (*askroundwire.AskRecheck, error) {
	var fields map[string]string
	if err := jsonv2.Unmarshal(raw, &fields); err != nil {
		return nil, err
	}
	if len(fields) != 2 || strings.TrimSpace(fields["id"]) == "" {
		return nil, errors.New("record a question check separately: id and either ask_valid or ask_unknown")
	}
	c := &askroundwire.AskRecheck{At: now.UTC()}
	if value, ok := fields["ask_valid"]; ok {
		c.Basis = value
		c.Outcome = askroundwire.RecheckValid
	} else {
		c.Basis = fields["ask_unknown"]
		c.Outcome = askroundwire.RecheckUnknown
	}
	if strings.TrimSpace(c.Basis) == "" || utf8.RuneCountInString(c.Basis) > 500 || strings.ContainsRune(c.Basis, 0) {
		return nil, errors.New("give the source checked or what prevented verification in 1 to 500 characters")
	}
	c.Basis = strings.TrimSpace(c.Basis)
	return c, nil
}

type checkHost interface {
	Host
	todoOpenReader
}

// RecordCheck saves an open question's latest source assessment, not a
// decision. The ordinary owner-confirmation and answer paths are untouched.
func RecordCheck(ctx context.Context, h checkHost, b *AskTodoBook, machine, self, id string, args json.RawMessage, now time.Time, stale func(), prior *AskTodo) (string, error) {
	check, err := parseCheck(args, now)
	if err != nil {
		return "", err
	}
	if open, known := h.AskTodoStillOpen(ctx, id); !known || !open {
		return "", errors.New("the question is no longer open or could not be read")
	}
	b.Lock()
	defer b.Unlock()
	if h.Store() == nil || !LoadAskTodos(ctx, h, b) {
		return "", ErrUnreadable
	}
	i := IndexAskTodo(b, id)
	if !IsAskTodo(id) || i < 0 {
		return "", errors.New("only the asking conversation can record a question check")
	}
	a := b.list[i]
	if !a.asker(machine, self) && (prior == nil || prior.TodoID != a.TodoID || prior.SessionID != a.SessionID ||
		prior.MachineID != a.MachineID || !prior.AskedAt.Equal(a.AskedAt) || !a.recheckDue(now)) {
		return "", errors.New("only the asker or its scheduled successor can record a question check")
	}
	if !a.AskerClosedAt.IsZero() || !a.AnsweredAt.IsZero() || !a.DroppedAt.IsZero() || a.ByDefault || a.Held(now) {
		return "", errors.New("the question is already being handled")
	}
	if a.Recheck != nil && a.Recheck.At.After(check.At) {
		return "", errors.New("the question has a newer check")
	}
	previous := slices.Clone(b.list)
	b.list[i].Recheck = check
	if err := SaveAskTodos(ctx, h, b); err != nil {
		b.list = previous
		return "", err
	}
	stale()
	return "Source check recorded; the question remains open.", nil
}

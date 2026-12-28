package summarywriter

import (
	"context"
	"encoding/json"
	"errors"

	matwire "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo/wire"
	recapalgo "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/recapalgo"
	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// ArmMinutes validates a manual minutes request and persists its pending
// marker without calling the model; the background minutes round picks it up.
func (s *Service) ArmMinutes(ctx context.Context, id string) error {
	did, err := domainID(id)
	if err != nil {
		return err
	}
	m, _, exists, err := s.loadMeta(ctx, did)
	if err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	if m.Trimmed() {
		return ErrTranscriptExpired
	}
	if m.Kind == KindDay {
		return ErrInvalidRequest
	}
	if !m.Complete || m.Chars == 0 {
		return ErrRecordingIncomplete
	}
	return s.armMinutesAsk(ctx, did)
}

// ArmDayRecap validates a manual day-recap request and persists its due
// marker without calling the model; the background recap round writes it.
func (s *Service) ArmDayRecap(ctx context.Context, id string) error {
	return s.armDayRecap(ctx, id, false)
}

func (s *Service) armDayRecap(ctx context.Context, id string, silent bool) error {
	did, err := domainID(id)
	if err != nil {
		return err
	}
	now := s.clock()
	if m, _, exists, err := s.loadMeta(ctx, did); err != nil {
		return err
	} else if exists && m.Kind == KindDay && !m.Trimmed() && m.Chars > 0 {
		if err := s.retryDayNotes(ctx, did, m.Base); err != nil { // before the request is taken: it fails whole or not at all
			return err
		}
	}
	_, err = s.commit(ctx, "", func(attempt int) (kbdoc.Commit, error) {
		cur, curRev, exists, rerr := s.loadMeta(ctx, did)
		if rerr != nil {
			return kbdoc.Commit{}, rerr
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		if cur.Trimmed() {
			return kbdoc.Commit{}, ErrTranscriptExpired
		}
		if cur.Kind != KindDay {
			return kbdoc.Commit{}, ErrInvalidRequest
		}
		if cur.Chars == 0 {
			return kbdoc.Commit{}, ErrRecordingIncomplete
		}
		silent := silent && (cur.RecapDue == nil || cur.RecapDue.Silent) // one that is to be told stays so
		cur.RecapAsks++
		armRecap(cur, dueAsked, now)
		cur.RecapDue.Silent = silent
		rawMeta, err := encodeMeta(cur)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		return kbdoc.Commit{
			DomainID:     did,
			BaseRevision: curRev,
			Docs:         []kbdoc.DocPart{{Kind: kbdoc.DocMeta, Content: rawMeta}},
		}, nil
	})
	if err != nil {
		return err
	}
	s.later.drop(did)
	s.parts.drop(did) // the owner wants another answer, not the one kept
	return nil
}

// ArmRegeneration persists a manual regeneration request and returns without waiting for the model. The durable
// pending marker is the contract; the caller wakes the single background lane after a successful commit. A silent
// request never downgrades an existing non-silent request.
func (s *Service) ArmRegeneration(ctx context.Context, id string, silent bool) error {
	did, err := domainID(id)
	if err != nil {
		return err
	}
	m, _, exists, err := s.loadMeta(ctx, did)
	if err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	if m.Trimmed() {
		return ErrTranscriptExpired
	}
	if m.Kind == KindDay {
		return s.armDayRecap(ctx, id, silent)
	}
	if !m.Complete || m.Chars == 0 {
		return ErrRecordingIncomplete
	}
	if silent {
		return s.armMinutesQuiet(ctx, did)
	}
	return s.armMinutesAsk(ctx, did)
}

// MaterialChanged has the minutes of recording id made again after a photo was added or deleted or a document was shared.
// Finished minutes are made again without a notice; the model may be writing the first ones right now, which do not have
// it. A recording without minutes to change (still going on, all day, its text expired, failed before any was written) is
// left alone.
func (s *Service) MaterialChanged(ctx context.Context, id string) error {
	did, err := domainID(id)
	if err != nil {
		return err
	}
	m, _, exists, err := s.loadMeta(ctx, did)
	if err != nil || !exists || m.Trimmed() || m.Kind == KindDay || !m.Complete || m.Chars == 0 {
		return err
	}
	if m.MinutesState == stateFailed && m.MinutesVersion == 0 {
		return nil
	}
	return s.armMinutesQuiet(ctx, did)
}

// ReadMinutes loads recording id's persisted minutes.json.
func (s *Service) ReadMinutes(ctx context.Context, id string) (*MinutesDoc, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, ErrNotFound
	}
	raw, err := s.loadPart(ctx, did, kbdoc.DocMinutes)
	if err != nil {
		if isNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if len(raw) == 0 {
		return nil, ErrNotFound
	}
	var doc minutesDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return &doc, nil
}

// ReadRecap loads recording id's persisted recap.json.
func (s *Service) ReadRecap(ctx context.Context, id string) (*RecapDoc, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, ErrNotFound
	}
	raw, err := s.loadPart(ctx, did, kbdoc.DocRecap)
	if err != nil {
		if isNotFound(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if len(raw) == 0 {
		return nil, ErrNotFound
	}
	var doc recapDoc
	if err := json.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return &doc, nil
}

// SetDayRecapTodos records confirmed recap action to-do ids and remembers each
// task in meta.recap_todos, mirroring the legacy writer's v1 behavior.
func (s *Service) SetDayRecapTodos(ctx context.Context, id string, version int, confirmed []RecapAction) (*RecapDoc, error) {
	did, err := domainID(id)
	if err != nil {
		return nil, ErrNotFound
	}
	var out recapDoc
	_, err = s.commit(ctx, "", func(attempt int) (kbdoc.Commit, error) {
		cur, curRev, exists, rerr := s.loadMeta(ctx, did)
		if rerr != nil {
			return kbdoc.Commit{}, rerr
		}
		if !exists {
			return kbdoc.Commit{}, ErrNotFound
		}
		raw, rerr := s.loadPart(ctx, did, kbdoc.DocRecap)
		if rerr != nil {
			if isNotFound(rerr) {
				return kbdoc.Commit{}, ErrNotFound
			}
			return kbdoc.Commit{}, rerr
		}
		if len(raw) == 0 {
			return kbdoc.Commit{}, ErrNotFound
		}
		var doc recapDoc
		if err := json.Unmarshal(raw, &doc); err != nil {
			return kbdoc.Commit{}, err
		}
		metaChanged := false
		docChanged := false
		for _, a := range confirmed {
			if a.TodoID == "" {
				continue
			}
			if rememberRecapTodo(cur, a) {
				metaChanged = true
			}
			if doc.Version != version {
				continue
			}
			for i := range doc.Actions {
				if doc.Actions[i].ID == a.ID && doc.Actions[i].TodoID != a.TodoID {
					doc.Actions[i].TodoID = a.TodoID
					docChanged = true
				}
			}
		}
		if applyKeepRecapTodos(&doc, cur) {
			docChanged = true
		}
		out = doc
		if !docChanged && !metaChanged {
			return kbdoc.Commit{}, errRecapTodosNoop
		}
		docs := make([]kbdoc.DocPart, 0, 2)
		if docChanged {
			docRaw, err := encodeDoc(&doc)
			if err != nil {
				return kbdoc.Commit{}, err
			}
			docs = append(docs, kbdoc.DocPart{Kind: kbdoc.DocRecap, Content: docRaw})
		}
		rawMeta, err := encodeMeta(cur)
		if err != nil {
			return kbdoc.Commit{}, err
		}
		docs = append(docs, kbdoc.DocPart{Kind: kbdoc.DocMeta, Content: rawMeta})
		return kbdoc.Commit{DomainID: did, BaseRevision: curRev, Docs: docs}, nil
	})
	if err != nil && !errors.Is(err, errRecapTodosNoop) {
		return nil, err
	}
	return &out, nil
}

var errRecapTodosNoop = errors.New("recap todos unchanged")

func rememberRecapTodo(m *Meta, a RecapAction) bool {
	task := recapalgo.TaskKey(a.Who, a.What)
	for _, t := range m.RecapTodos {
		if t.Task == task && t.At == a.At && t.Todo == a.TodoID {
			return false
		}
	}
	m.RecapTodos = append(m.RecapTodos, matwire.RecapTodo{Task: task, At: a.At, Todo: a.TodoID})
	return true
}

// applyKeepRecapTodos gives the recap's actions the saved same-task to-dos.
func applyKeepRecapTodos(doc *recapDoc, m *Meta) bool {
	actions := make([]recapalgo.Action, len(doc.Actions))
	for i, a := range doc.Actions {
		actions[i] = recapalgo.Action{
			ID: recapalgo.ActionID(a.ID), Who: a.Who, What: a.What, By: a.By,
			DueDate: a.DueDate, At: a.At, TodoID: recapalgo.TodoID(a.TodoID),
		}
	}
	todos := make([]recapalgo.Todo, 0, len(m.RecapTodos))
	for _, t := range m.RecapTodos {
		todos = append(todos, recapalgo.Todo{Task: t.Task, At: t.At, Todo: recapalgo.TodoID(t.Todo)})
	}
	changed := recapalgo.KeepRecapTodos(actions, todos)
	if changed {
		for i := range doc.Actions {
			doc.Actions[i].TodoID = string(actions[i].TodoID)
		}
	}
	return changed
}

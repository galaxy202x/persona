package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
)

// Membership indexes follow the same lock and write order as the to-do book.
type todoMembership map[string]map[string]struct{}

func (m *todoMembership) add(key, id string) {
	records.Membership((*map[string]map[string]struct{})(m), key, id, true)
}

func (m todoMembership) remove(key, id string) {
	records.Membership((*map[string]map[string]struct{})(&m), key, id, false)
}

// indexTodoLocked records or removes the indexed facts of a to-do. The book lock is held.
func (b *todoBook) indexTodoLocked(t *Todo, add bool) {
	b.touched(t.ID)
	index := func(m *todoMembership, key string) {
		if add {
			m.add(key, t.ID)
		} else {
			m.remove(key, t.ID)
		}
	}
	if t.PartOf != "" && t.PartOf != t.ID {
		index(&b.childrenByTodo, t.PartOf)
	}
	for _, key := range todoWorkIdentityKeys(t) {
		index(&b.byWorkIdentity, key)
	}
	if t.DoneAt != nil {
		for _, key := range todoRelatedKeys(t) {
			index(&b.closedByRelation, key)
		}
	}
}

// todoNeighborIDsLocked selects the row, its known parent and its immediate children.
func (b *todoBook) todoNeighborIDsLocked(t *Todo) map[string]bool {
	return records.Neighbors(b.todos, t.ID, t.PartOf, b.childrenByTodo[t.ID])
}

func todoWorkIdentityKeys(t *Todo) []string {
	return projection.WorkIdentityKeys(projection.Facts{Title: t.Title, PRURL: t.PRURL})
}

func todoRelatedKeys(t *Todo) []string {
	return projection.RelatedKeys(projection.Facts{Title: t.Title, PlanID: t.PlanID, PRURL: t.PRURL})
}

// todoSupersededFor maps each superseded failed start in rows to its covering to-do's [id, title].
func (s *Service) todoSupersededFor(rows []listedTodo, now time.Time) map[string][2]string {
	var groups [][]projection.Facts
	s.todos.mu.RLock()
	for i := range rows {
		if row := &rows[i]; row.StartError != "" && !row.Cancelled() {
			facts := []projection.Facts{supersededFacts(row.Todo)}
			s.todos.collectRelatedLocked(&row.Todo, func(rel *Todo) { facts = append(facts, supersededFacts(*rel)) })
			groups = append(groups, facts)
		}
	}
	s.todos.mu.RUnlock()
	out := make(map[string][2]string)
	for _, facts := range groups {
		if target, ok := projection.SupersededTargetsWithSessionsAt(facts, now, s.nodeSession)[facts[0].ID]; ok {
			out[facts[0].ID] = target
		}
	}
	return out
}

func (b *todoBook) collectRelatedLocked(t *Todo, visit func(*Todo)) {
	added := map[string]bool{t.ID: true}
	records.Related(b.todos, b.byWorkIdentity, t.ID, t, todoWorkIdentityKeys, added, visit)
	if t.DoneAt != nil {
		records.Related(b.todos, b.closedByRelation, t.ID, t, todoRelatedKeys, added, visit)
	}
}

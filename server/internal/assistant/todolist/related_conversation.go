package todolist

import "cmp"

// RelatedConversationIDs returns the to-do IDs belonging to sid by origin, conversation_id, supervision,
// effective_direction_id, or direction_id, together with direct part_of child slices (excluding children whose own
// direction points to another conversation) and any unowned parent container inferred from a matching child.
func RelatedConversationIDs[T any](
	items []T,
	sid string,
	fieldsOf func(T) (id, origin, convID, supervisor, directionID, effectiveDirectionID, partOf string),
) map[string]bool {
	if sid == "" {
		return make(map[string]bool)
	}
	direct := make(map[string]bool)
	unowned := make(map[string]bool)
	parents := make([]struct{ id, partOf, dir string }, 0)
	for _, item := range items {
		id, origin, convID, supervisor, directionID, effectiveDirectionID, partOf := fieldsOf(item)
		if origin == sid || convID == sid || supervisor == sid || effectiveDirectionID == sid || directionID == sid {
			direct[id] = true
		} else if origin == "" && convID == "" && supervisor == "" && directionID == "" && effectiveDirectionID == "" {
			unowned[id] = true
		}
		if partOf != "" {
			parents = append(parents, struct{ id, partOf, dir string }{
				id:     id,
				partOf: partOf,
				dir:    cmp.Or(effectiveDirectionID, directionID),
			})
		}
	}
	matched := make(map[string]bool, len(direct))
	for id := range direct {
		matched[id] = true
	}
	for _, ref := range parents {
		if direct[ref.partOf] && (ref.dir == "" || ref.dir == sid) {
			matched[ref.id] = true
		}
		if direct[ref.id] && unowned[ref.partOf] {
			matched[ref.partOf] = true
		}
	}
	return matched
}

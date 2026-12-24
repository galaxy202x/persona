package todolist

import "cmp"

// RelatedConversationIDs returns the to-do IDs belonging to sid by origin, conversation_id, supervision,
// effective_direction_id, or direction_id, together with direct part_of child slices (excluding children whose own
// direction conflicts with their parent's or with a direction query) and any unowned parent container inferred from a
// matching child.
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
	dirByID := make(map[string]string, len(items))
	sidIsDir := false
	parents := make([]struct{ id, partOf, dir string }, 0)
	for _, item := range items {
		id, origin, convID, supervisor, directionID, effectiveDirectionID, partOf := fieldsOf(item)
		dir := cmp.Or(effectiveDirectionID, directionID)
		dirByID[id] = dir
		if effectiveDirectionID == sid || directionID == sid {
			sidIsDir = true
		}
		if origin == sid || convID == sid || supervisor == sid || effectiveDirectionID == sid || directionID == sid {
			direct[id] = true
		} else if origin == "" && convID == "" && supervisor == "" && directionID == "" && effectiveDirectionID == "" {
			unowned[id] = true
		}
		if partOf != "" {
			parents = append(parents, struct{ id, partOf, dir string }{
				id:     id,
				partOf: partOf,
				dir:    dir,
			})
		}
	}
	matched := make(map[string]bool, len(direct))
	for id := range direct {
		matched[id] = true
	}
	for _, ref := range parents {
		if direct[ref.partOf] && (ref.dir == "" || ref.dir == sid || (!sidIsDir && ref.dir == dirByID[ref.partOf])) {
			matched[ref.id] = true
		}
		if direct[ref.id] && unowned[ref.partOf] {
			matched[ref.partOf] = true
		}
	}
	return matched
}

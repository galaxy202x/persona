package assistant

import (
	"cmp"
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// minutesTodoID is the to-do an action of a version of a recording's minutes becomes.
func minutesTodoID(recording string, version int, action string) string {
	return recordingwire.MinutesTodoID(recording, version, action)
}

func minutesTodoTitle(a kb.MinutesAction) string {
	if a.Who != "" {
		return a.Who + ": " + a.What
	}
	return a.What
}

// minutesActionLines is what kb_get adds to minutes m of recording id: each action item (who, what, the deadline as
// said) with what became of it, a suggestion the user has not confirmed or its to-do as it is now (open and when due,
// done, cancelled, deleted), so "what is still open from that meeting" needs no other tool; "" without action items.
func (s *Service) minutesActionLines(ctx context.Context, id string, m *kb.Minutes) string {
	return s.actionLines(ctx, "\nAction items as they stand (one becomes a to-do only when the user confirms it):\n", m.Actions,
		func(aid string) string { return minutesTodoID(id, m.Version, aid) })
}

// actionLines is head, then a line per action of list with what became of it (minutesActionLines); todoID is the
// to-do an action without one would have become. "" without actions.
func (s *Service) actionLines(ctx context.Context, head string, list []kb.MinutesAction, todoID func(aid string) string) string {
	if len(list) == 0 {
		return ""
	}
	loaded := s.ensureTodosLoaded(ctx) == nil
	now, loc := time.Now(), s.location(ctx)
	var b strings.Builder
	b.WriteString(head)
	for _, a := range list {
		b.WriteString("- " + a.ID + " " + minutesTodoTitle(a))
		switch {
		case a.By != "" && a.DueDate != "" && a.By != a.DueDate:
			b.WriteString(" (by " + a.By + ", " + a.DueDate + ")")
		case a.By != "" || a.DueDate != "":
			b.WriteString(" (by " + cmp.Or(a.By, a.DueDate) + ")")
		}
		tid := a.TodoID
		if tid == "" {
			tid = todoID(a.ID) // made, though writing it into the minutes failed
		}
		t, ok := s.todoNow(tid)
		b.WriteString(" → ")
		switch {
		case !loaded:
			b.WriteString("to-do state unknown (the to-dos can't be read now)")
		case ok:
			b.WriteString("to-do " + t.ID)
			if t.Title != minutesTodoTitle(a) {
				fmt.Fprintf(&b, " %q", clip(oneLine(t.Title), 120))
			}
			switch {
			case t.Cancelled():
				b.WriteString(" cancelled")
			case t.DoneAt != nil:
				b.WriteString(" done " + t.DoneAt.In(loc).Format("2006-01-02"))
			default:
				b.WriteString(" open" + todoDue(t, now, loc))
			}
		case a.TodoID != "":
			b.WriteString("its to-do " + a.TodoID + " was deleted")
		default:
			b.WriteString("suggested only, not a to-do")
		}
		b.WriteByte('\n')
	}
	return b.String()
}

// minutesTodoRow is the plain to-do (no conversation, no task) action a becomes: due on its date when it has one.
func minutesTodoRow(id string, a kb.MinutesAction, notes string) db.TodoRow {
	now := time.Now().UTC()
	row := db.TodoRow{ID: id, Title: minutesTodoTitle(a), Notes: strings.TrimSpace(notes), CreatedAt: now, UpdatedAt: now}
	if d, err := time.Parse("2006-01-02", a.DueDate); err == nil {
		db.TodoEdit{SetDue: true, DueDate: &d}.Apply(&row, now)
	}
	return row
}

// dedupe is list without repeats, in order.
func dedupe(list []string) []string {
	seen := map[string]bool{}
	var out []string
	for _, v := range list {
		if !seen[v] {
			seen[v] = true
			out = append(out, v)
		}
	}
	return out
}

// dayRecapTodoID is the to-do an action of a version of a day recording's recap becomes.
func dayRecapTodoID(recording string, version int, action string) string {
	return recordingwire.DayRecapTodoID(recording, version, action)
}

// recapActionLines is what kb_get adds to recap rc of day recording id: each suggested to-do with what became of it,
// as minutesActionLines says a meeting's.
func (s *Service) recapActionLines(ctx context.Context, id string, rc *kb.DayRecap) string {
	return s.actionLines(ctx, "\nSuggested to-dos as they stand (one becomes a to-do only when the user confirms it):\n", rc.Actions,
		func(aid string) string { return dayRecapTodoID(id, rc.Version, aid) })
}

// actionTodo is whether the to-do made of an action item is open or done: only that of it, never its title, notes or
// thread. suggestion: the action was never made a to-do; "": its to-do is not known (deleted, or unreadable now).
func (s *Service) actionTodo(ctx context.Context, todoID string) string {
	if todoID == "" {
		return "suggestion"
	}
	t, ok, err := s.todo(ctx, todoID)
	switch {
	case err != nil || !ok:
		return ""
	case t.DoneAt != nil:
		return "done"
	}
	return "open"
}

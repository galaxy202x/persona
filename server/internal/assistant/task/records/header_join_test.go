package records

import (
	"context"
	"errors"
	"github.com/nwverse/persona/server/internal/db"
	"testing"
	"time"
)

type headerJoinStore struct {
	WindowStore
	stageStarted chan struct{}
	briefStarted chan struct{}
	fail         error
}

func (s *headerJoinStore) TaskBriefWindow(ctx context.Context, since time.Time) ([]db.TaskBriefRow, map[string]db.TaskBriefHeader, []db.TaskBriefTodoRow, error) {
	close(s.briefStarted)
	select {
	case <-s.stageStarted:
	case <-ctx.Done():
		return nil, nil, nil, ctx.Err()
	}
	return nil, map[string]db.TaskBriefHeader{"b": {WorkMode: "plan"}}, []db.TaskBriefTodoRow{{TodoID: "t", BriefID: "b"}}, s.fail
}
func (s *headerJoinStore) TodoStagesByID(ctx context.Context, ids []string, out any) error {
	close(s.stageStarted)
	<-s.briefStarted
	if s.fail != nil {
		<-ctx.Done()
		return ctx.Err()
	}
	(*out.(*map[string]*int))["t"] = new(42)
	return nil
}
func TestHeaderJoinOverlapsReadsAndPublishesOnlyOnSuccess(t *testing.T) {
	for _, fail := range []error{nil, errors.New("brief failed")} {
		st := &headerJoinStore{stageStarted: make(chan struct{}), briefStarted: make(chan struct{}), fail: fail}
		ctx, cancel := context.WithTimeout(WithHeaderOnly(t.Context()), time.Second)
		row := 0
		err := HistoryRows(ctx, st, true, []string{"t"}, map[string]*int{"t": &row}, func(db.TaskBriefRow) *int { return nil }, func(dst, b *int, h db.TaskBriefHeader, l db.TaskBriefTodoRow, stage *int) {
			if h.WorkMode != "plan" || stage == nil {
				t.Fatal("incomplete join")
			}
			*dst = *stage
		})
		cancel()
		if err != fail || fail == nil && row != 42 || fail != nil && row != 0 {
			t.Fatalf("joined row %d, error %v, expected error %v", row, err, fail)
		}
	}
}

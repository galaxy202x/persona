package program

import (
	"context"
	"slices"
	"time"

	portable "github.com/nwverse/persona-extensions/extensions/mail/internal/mail"
)

const intakeTTL = 10 * time.Minute

type intakeEntry struct {
	ready   chan struct{}
	boxes   []string
	expires time.Time
}

// Share one LIST per account. Removing the entry during a refresh also
// detaches any pending result, so it cannot repopulate the cache.
func (s *Service) IntakeMailboxes(ctx context.Context, accountID string) ([]string, error) {
	return s.cachedIntake(ctx, accountID, func() ([]string, error) {
		boxes, err := s.imap().IntakeMailboxes(ctx, accountID)
		return boxes, hostError(err)
	})
}

func (s *Service) cachedIntake(ctx context.Context, accountID string, list func() ([]string, error)) ([]string, error) {
	for {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		s.mu.Lock()
		if s.closedLocked() {
			s.mu.Unlock()
			return nil, portable.ErrRetired
		}
		if e := s.intake[accountID]; e != nil {
			if ready := e.ready; ready != nil {
				s.mu.Unlock()
				select {
				case <-ready:
					continue
				case <-ctx.Done():
					return nil, ctx.Err()
				}
			}
			if s.now().Before(e.expires) {
				s.mu.Unlock()
				return slices.Clone(e.boxes), nil
			}
		}
		if s.intake == nil {
			s.intake = make(map[string]*intakeEntry)
		}
		e := &intakeEntry{ready: make(chan struct{})}
		s.intake[accountID] = e
		s.mu.Unlock()

		boxes, err := list()
		if ctx.Err() != nil {
			boxes, err = nil, ctx.Err()
		}
		s.mu.Lock()
		closed := s.closedLocked()
		close(e.ready)
		e.ready = nil
		if err == nil && !closed {
			e.boxes = slices.Clone(boxes)
			e.expires = s.now().Add(intakeTTL)
		} else if s.intake[accountID] == e {
			delete(s.intake, accountID)
		}
		s.mu.Unlock()
		if closed {
			return nil, portable.ErrRetired
		}
		return boxes, err
	}
}

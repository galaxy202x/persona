package docwriter

import (
	"context"
	"time"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// WithTextDays sets how many days the text of a recording is kept, asked for an upload that may be past them: 0 for
// ever, or not known.
func WithTextDays(days func(context.Context) int) Option {
	return func(s *Service) { s.textDays = days }
}

// WithTranscriptionReady sets whether the hub can transcribe a meeting now, asked when its first upload wants that.
// Without it the hub is taken to.
func WithTranscriptionReady(ready func(context.Context) bool) Option {
	return func(s *Service) { s.hubReady = ready }
}

// WithAudioEnd sets where the audio the hub holds of a recording ends, in seconds: 0 with none.
func WithAudioEnd(end func(ctx context.Context, id string) float64) Option {
	return func(s *Service) { s.audioEnd = end }
}

// pastTextDays: a recording that started at start is past its days, so no upload of it is taken any more. The shortest
// setting is one day: whatever is younger, as every recording in progress, is not asked about.
func (s *Service) pastTextDays(ctx context.Context, start, now time.Time) bool {
	if s.textDays == nil || start.IsZero() || !start.Before(now.AddDate(0, 0, -1)) {
		return false
	}
	days := s.textDays(ctx)
	return days > 0 && start.Before(now.AddDate(0, 0, -days))
}

// held is what there is of a recording: its text of record, the phone's and the hub's, and how far its audio on the hub
// goes. It alone says whether a recording is empty: the length and the state shown, whether minutes are made and with
// them how long the audio stays all follow from what it sets.
type held struct {
	record   []Segment
	audioEnd float64
}

// heldOf reads it for recording did, whose phone text is device. ended asks for the audio too: only the end of a
// recording goes by it.
func (s *Service) heldOf(ctx context.Context, did kbdoc.DomainID, hubMode, ended bool, device []Segment) (held, error) {
	record, _, err := s.recordText(ctx, string(did), hubMode, device)
	if err != nil {
		return held{}, err
	}
	h := held{record: record}
	if hubMode && ended && s.audioEnd != nil {
		h.audioEnd = s.audioEnd(ctx, string(did))
	}
	return h, nil
}

// settle puts h in m: its characters and, once it has ended, a length no shorter than the audio. A phone killed in the
// middle of a segment loses that one, and the hub has it.
func (h held) settle(m *Meta) {
	m.Chars = recordChars(h.record)
	if m.EndedAt.IsZero() || h.audioEnd <= m.Duration {
		return
	}
	m.Duration = h.audioEnd
	if end := m.StartedAt.Add(durationSeconds(h.audioEnd)).UTC(); end.After(m.EndedAt) {
		m.EndedAt = end
	}
}

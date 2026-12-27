package capturelive

import (
	"context"
	"errors"
	"sort"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
)

// FinalPassRunner is the original replay seam: Run receives one contiguous
// PCM window. New implementations should expose RunAt (or the offset-aware
// Run signature below) so returned windows can be placed at their absolute
// recording positions.
type FinalPassRunner interface {
	Run(ctx context.Context, id string, pcm []byte) ([]livealgo.FinalWindow, error)
}

// AbsoluteFinalPassRunner receives the absolute sample offset of pcm within
// the recording. fromSamples is measured at audioRate from sample zero, even
// when earlier spans were holes.
type AbsoluteFinalPassRunner interface {
	RunAt(ctx context.Context, id string, fromSamples int64, pcm []byte) ([]livealgo.FinalWindow, error)
}

// offsetFinalPassRunner is the offset-aware Run signature. It is kept separate
// from FinalPassRunner because Go has no overloaded methods; RunFinalPass
// accepts either shape for source compatibility with existing replay wiring.
type offsetFinalPassRunner interface {
	Run(ctx context.Context, id string, fromSamples int64, pcm []byte) ([]livealgo.FinalWindow, error)
}

// FinalProgressKeeper is the runner's durable record of the windows a pass has
// finished: a pass that failed or was cut off by a restart goes on after them,
// so no window is asked (and paid) for twice. done is the absolute sample the
// pass is done to. A runner without it starts over.
type FinalProgressKeeper interface {
	FinalProgress(ctx context.Context, id string) (windows []livealgo.FinalWindow, done int64, err error)
	SaveFinalProgress(ctx context.Context, id string, windows []livealgo.FinalWindow, done int64) error
}

// HeldAudio reads the audio held at or after sample from: the sample it starts
// at, its PCM, and the sample to read on from. No PCM: there is none left.
type HeldAudio = func(ctx context.Context, from int64) (at int64, pcm []byte, next int64, err error)

// StreamFinalPassRunner runs the audio a pass has left as one job, when it
// Streams: a job's speaker labels mean the same voice only within that job. It
// keeps its own progress, and returns windows with those it finished added, also
// when it fails, and the sample it is done to: the audio after that goes window
// by window.
type StreamFinalPassRunner interface {
	Streams() bool
	RunStream(ctx context.Context, id string, windows []livealgo.FinalWindow, from int64, audio HeldAudio) (all []livealgo.FinalWindow, done int64, err error)
}

// finalWindowBytes is the PCM one job gets when the pass goes window by window.
const finalWindowBytes = int64(1 << 20)

// FinalWindowSamples is that in samples: the most a pass that was cut off sends
// again, whichever way it goes.
const FinalWindowSamples = finalWindowBytes / 2

// finalPassSlack is what a pass may take beyond its audio's own length.
const finalPassSlack = 5 * time.Minute

// finalPassLimit bounds one try over the samples left. A replay runs at four
// times real time, so real time leaves room for a slow service; a service that
// stops answering is given up much sooner, by the runner.
func finalPassLimit(samples int64) time.Duration {
	return finalPassSlack + time.Duration(float64(samples)/audioRate*float64(time.Second))
}

// FinalResult is the merged final transcript. It is an alias to the
// unexported record so the library's app-exported-record count stays zero
// (same shape as summarywriter's MinutesResult).
type FinalResult = finalResult

type finalResult struct {
	Segments []livealgo.TranscriptSegment
	Timing   livealgo.TranscriptTiming
	Windows  []livealgo.FinalWindow
}

// RunFinalPass streams the held PCM spans for id that the pass has not done yet
// through the final runner and merges all its windows with the live projection.
// Span boundaries come from the durable audio state, so a hole at zero or in the
// middle does not end the pass: iteration jumps to the next held span and
// continues transcribing the audio after the hole. Every offset passed to the
// runner is absolute. A pass that fails returns its error with the transcript of
// the windows done so far; the result is nil only when those could not be read.
func (s *Service) RunFinalPass(ctx context.Context, id string, runner any) (*FinalResult, error) {
	if runner == nil {
		return nil, newWireError(501, codeCapabilityDisabled, "final pass runner is not configured")
	}
	if s.Quiescing() {
		return nil, ErrQuiescing
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var windows []livealgo.FinalWindow
	var done int64
	keeper, _ := runner.(FinalProgressKeeper)
	if keeper != nil {
		var err error
		if windows, done, err = keeper.FinalProgress(ctx, id); err != nil {
			return nil, err
		}
	}
	var passErr error
	if s.audio != nil {
		windows, passErr = s.replayHeld(ctx, id, runner, keeper, windows, done)
	}

	s.recMu.RLock()
	var live []livealgo.TranscriptSegment
	if st := s.recs[id]; st != nil {
		live = make([]livealgo.TranscriptSegment, 0, len(st.live))
		for _, sg := range st.live {
			if sg.Source != sourceDevice { // the phone's text is no sentence of the hub's
				live = append(live, livealgo.TranscriptSegment{Start: sg.Start, End: sg.End, Text: sg.Text})
			}
		}
	}
	s.recMu.RUnlock()
	liveTiming := livealgo.TranscriptSpread // what is in memory does not say
	// The persisted hub transcript is the reference of record for a final
	// replay across a restart; use it when available.
	if s.hubRefs != nil {
		ref, timing, err := s.hubRefs(ctx, id)
		if err != nil {
			return nil, err // the transcript would be stored without the live sentences the pass keeps
		}
		if len(ref) > 0 {
			live, liveTiming = ref, timing
		}
	}

	merged := livealgo.MergeFinal(windows, live)
	timing := livealgo.FinalTiming(windows, live, liveTiming)
	if merged == nil {
		merged = []livealgo.TranscriptSegment{}
	}
	return &FinalResult{Segments: merged, Timing: timing, Windows: windows}, passErr
}

// replayHeld runs the held audio after sample done through runner, one PCM
// window at a time, and returns windows with those it finished added, also when
// it fails. Each is saved before the next one is asked for.
func (s *Service) replayHeld(ctx context.Context, id string, runner any, keeper FinalProgressKeeper,
	windows []livealgo.FinalWindow, done int64) ([]livealgo.FinalWindow, error) {
	state, err := s.audio.State(ctx, id)
	if err != nil {
		return windows, err
	}
	spans := append([][2]int64(nil), state.spans...)
	if len(spans) == 0 && state.confirmedTo > 0 {
		// Narrow fakes and older hosts may expose only the held-to mark.
		// Treat that as one span; ReadRange still stops at any real hole.
		spans = [][2]int64{{0, state.confirmedTo}}
	}
	sort.Slice(spans, func(i, j int) bool { return spans[i][0] < spans[j][0] })
	var left int64
	for _, span := range spans {
		left += max(0, span[1]-max(span[0], done))
	}
	runCtx, cancel := context.WithTimeout(ctx, finalPassLimit(left))
	defer cancel()

	if stream, ok := runner.(StreamFinalPassRunner); ok && stream.Streams() {
		windows, done, err = stream.RunStream(runCtx, id, windows, done, func(ctx context.Context, from int64) (int64, []byte, int64, error) {
			if s.Quiescing() {
				return 0, nil, 0, ErrQuiescing
			}
			for _, span := range spans {
				at := max(from, span[0])
				if at >= span[1] {
					continue
				}
				r, err := s.audio.ReadRange(ctx, id, at, finalWindowBytes)
				if err != nil || len(r.pcm) > 0 {
					return at, r.pcm, r.next, err
				}
			}
			return 0, nil, 0, nil
		})
		if err != nil {
			return windows, err
		}
	}
	for _, span := range spans {
		from, end := max(span[0], done), span[1]
		for from < end {
			if err := runCtx.Err(); err != nil {
				return windows, err
			}
			if s.Quiescing() {
				return windows, ErrQuiescing
			}
			r, err := s.audio.ReadRange(runCtx, id, from, finalWindowBytes)
			if err != nil {
				return windows, err
			}
			if len(r.pcm) > 0 {
				win, runErr := runFinalPassPCM(runCtx, runner, id, from, r.pcm)
				if runErr == nil {
					done = r.next
				}
				for _, w := range win { // of a failed run: the windows it closed before it failed
					done = max(done, min(int64(w.To*audioRate), r.next))
				}
				windows = append(windows, win...)
				if keeper != nil && (runErr == nil || len(win) > 0) {
					// Paid for: kept even when the pass was told to stop meanwhile.
					if err := keeper.SaveFinalProgress(context.WithoutCancel(ctx), id, windows, done); err != nil && runErr == nil {
						return windows, err
					}
				}
				if runErr != nil {
					return windows, runErr
				}
			}
			if r.eof || r.next <= from {
				// No forward progress at this position. If this is a hole
				// inside the advertised span, move on to the next span
				// instead of aborting the whole recording.
				break
			}
			from = r.next
		}
	}
	return windows, nil
}

// runFinalPassPCM dispatches to the offset-aware runner shape when available.
// The legacy three-argument Run remains supported for existing replay
// implementations; it simply cannot place windows after a hole by itself.
func runFinalPassPCM(ctx context.Context, runner any, id string, from int64, pcm []byte) ([]livealgo.FinalWindow, error) {
	switch r := runner.(type) {
	case AbsoluteFinalPassRunner:
		return r.RunAt(ctx, id, from, pcm)
	case offsetFinalPassRunner:
		return r.Run(ctx, id, from, pcm)
	case FinalPassRunner:
		return r.Run(ctx, id, pcm)
	default:
		return nil, newWireError(501, codeCapabilityDisabled, "final pass runner has no supported Run method")
	}
}

// FinalizeAudio marks the audio range final after a successful final pass. It
// is the extension-side counterpart of the Core AudioMarkFinal decision:
// idempotent and safe when the audio directory is absent (the port maps that
// to a no-op classified success where supported).
func (s *Service) FinalizeAudio(ctx context.Context, id string) error {
	if s.audio == nil {
		return nil
	}
	if err := s.audio.MarkFinal(ctx, id); err != nil {
		var we *wireError
		if errors.As(err, &we) && we.Code() == codeNotFound {
			return nil
		}
		return err
	}
	s.recMu.Lock()
	if st := s.recs[id]; st != nil {
		st.final = true
	}
	s.recMu.Unlock()
	return nil
}

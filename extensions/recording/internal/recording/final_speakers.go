package recordingext

import (
	"context"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/capturelive"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/echo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
	"github.com/nwverse/persona/sdk/go/wire"
)

// The speakers of the final pass (docs/assistant/meeting-minutes.md "Speakers
// from the final pass"). A label means the same voice within one job only, so a
// try that asks for them sends the audio left to one job. A try that goes on
// after one that was cut off has labels of its own: nothing says who is who, and
// two people are never made one. The owner merges them.

const (
	finalInfoWait = 10 * time.Second
	finalMinTurn  = 0.05 // seconds: a shorter labelled sentence is no speaker turn

	// A try with speakers that is cut off must not send more audio again than one that goes window by window would,
	// also when the process dies: what the job said is saved before more than a window's audio goes unsaved. A stretch
	// that long without a sentence is passed over but for its last finalAgainMost, and keeps the live text.
	finalAgainMost = 20 * livealgo.AudioRate
	// The job is kept this close to what it took, so that what is passed over was heard.
	finalStreamAhead = 10 * livealgo.AudioRate
)

// asksSpeakers says whether the try t counts asks for speaker labels: the
// service gives them with exact times, the recording is a meeting whose speakers
// the owner did not delete, and it is not the last try, which asks for the text
// alone. A service that does not say it can is not asked.
func (f *finalCoordinator) asksSpeakers(ctx context.Context, id string, t *docwriter.TranscriptionInfo) bool {
	if t.FinalTries-t.FinalUnreachable > len(f.retry.normal) {
		return false
	}
	state, err := f.app.recordingState(ctx, id)
	if err != nil || !state.SpeakerSupported || state.SpeakersCleared || state.Meta.Kind == docwriter.KindDay {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, finalInfoWait)
	defer cancel()
	info, err := f.app.transcribe.Info(ctx)
	return err == nil && slices.Contains(info.Features, wire.TranscriptionSpeakers) &&
		slices.Contains(info.Features, wire.TranscriptionExactTimes)
}

// Streams reports whether the audio left goes to one job.
func (r *finalReplayRunner) Streams() bool { return r.speakers }

// RunStream implements capturelive.StreamFinalPassRunner. It ends before the
// audio does, without an error, when the job tells no speakers apart.
func (r *finalReplayRunner) RunStream(ctx context.Context, id string, had []livealgo.FinalWindow, from int64,
	audio capturelive.HeldAudio) ([]livealgo.FinalWindow, int64, error) {
	at, pcm, next, err := audio(ctx, from)
	if err != nil || len(pcm) == 0 {
		return had, from, err
	}
	saved := at
	keep := func(j *replayJob, again int64) ([]livealgo.FinalWindow, int64, error) {
		heard, done := j.heard(again)
		all := slices.Concat(had, heard)
		// Paid for: kept even when the pass was told to stop meanwhile.
		return all, done, r.SaveFinalProgress(context.WithoutCancel(ctx), id, all, done)
	}
	job := &replayJob{r: r, id: id, at: at, to: math.MaxInt64, speakers: true, save: func(j *replayJob, more int64) error {
		if j.resent(saved)+more <= capturelive.FinalWindowSamples {
			return nil
		}
		_, done, err := keep(j, finalAgainMost)
		saved = done
		return err
	}}
	err = job.run(ctx, pcm, finalStreamAhead, func(ctx context.Context) (at int64, pcm []byte, err error) {
		at, pcm, next, err = audio(ctx, next)
		return at, pcm, err
	})
	if errors.Is(err, errNoSpeakers) {
		return had, from, nil
	}
	if job.finished() { // the job answered for all it was sent
		all := slices.Concat(had, job.windows)
		if saveErr := r.SaveFinalProgress(context.WithoutCancel(ctx), id, all, job.pos); err == nil {
			err = saveErr
		}
		return all, job.pos, err
	}
	if job.pos == at { // it was sent nothing
		return had, from, err
	}
	all, done, _ := keep(job, capturelive.FinalWindowSamples)
	return all, done, err
}

// storeSpeakers stores who spoke when in the pass as the meeting's speaker
// timeline, once its transcript is stored and before its state says final, so
// that the minutes have it. Persona's own voice is left out. Only a transcript
// with exact times gets one. What fails costs the speakers only.
func (f *finalCoordinator) storeSpeakers(ctx context.Context, id string, res *capturelive.FinalResult, tl echo.Timeline) {
	if res == nil || res.Timing != livealgo.TranscriptExact {
		return
	}
	var turns []docwriter.RawSpeakerTurn
	var spans [][2]float64
	voices := map[docwriter.SpeakerClusterID]bool{}
	for _, w := range res.Windows {
		if !w.Separated {
			continue
		}
		spans = append(spans, [2]float64{w.From, w.To})
		for _, sg := range w.Sentences {
			if sg.Speaker == "" || sg.End-sg.Start < finalMinTurn || echo.Of(tl, sg.Start, sg.End, sg.Text) {
				continue
			}
			turns = append(turns, docwriter.RawSpeakerTurn{Start: sg.Start, End: sg.End, Cluster: string(sg.Speaker)})
			voices[string(sg.Speaker)] = true
		}
	}
	if len(turns) == 0 {
		return
	}
	held, err := f.app.audio.State(ctx, id)
	if err != nil {
		return
	}
	st, ok := f.app.docs.(interface {
		ImportSpeakerTurns(context.Context, string, docwriter.SpeakerTurnsImportRequest) (bool, error)
	})
	if !ok {
		return
	}
	_, _ = st.ImportSpeakerTurns(ctx, id, docwriter.SpeakerTurnsImportRequest{
		Run:     "final " + time.Now().UTC().Format(time.RFC3339Nano),
		Engine:  "transcription, final pass",
		Source:  "hub",
		Covered: livealgo.CoveredHeld(spans, spansToSeconds(held.Spans())),
		Turns:   turns,
		Signals: map[string]docwriter.SpeakerSignal{"voices": {Number: float64(len(voices))}},
	})
}

// addTranscriptionUsage adds the seconds a transcription service billed for
// recording id to what the recording keeps, for diagnostics only.
func (a *runtimeApp) addTranscriptionUsage(ctx context.Context, id string, seconds float64) {
	_ = a.updateTranscription(context.WithoutCancel(ctx), id, func(tr *docwriter.TranscriptionInfo) (bool, error) {
		tr.UsageSeconds += seconds
		return true, nil
	})
}

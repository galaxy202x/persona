package recordingext

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/livealgo"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/transcribeport"
	"github.com/nwverse/persona/sdk/go/wire"
)

// replayJob is one replay transcription job and what it said so far.
type replayJob struct {
	r  *finalReplayRunner
	id string
	at int64 // the sample its audio starts at
	to int64 // where the audio it is for ends

	speakers bool                                 // it is asked for speaker labels, and not run without
	save     func(j *replayJob, more int64) error // keeps what it said before it is sent more samples

	mu      sync.Mutex // the fields below: the job is read while it is sent audio
	windows []livealgo.FinalWindow
	open    []livealgo.TranscriptSegment // the sentences after the last window
	exact   bool
	labels  bool       // it tells voices apart: from ready until a window has sentences and none has a label
	pos     int64      // the end of the audio it was sent
	holes   [][2]int64 // intervals skipped in [at, pos): missing audio and digital silence
	acked   int64
	over    bool // it was sent end
	done    bool // and answered for all of its audio
}

// run runs the job over pcm, then over what more returns until that is nothing.
// ahead, unless 0, is the most samples it is sent before it took them. An error
// of more ends the audio there: the job still answers for what it was sent, and
// the error is returned after that.
func (j *replayJob) run(ctx context.Context, pcm []byte, ahead int64, more func(context.Context) (at int64, pcm []byte, err error)) error {
	j.pos, j.acked = j.at, j.at
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	silent := time.AfterFunc(j.r.replyWait, func() { cancel(errReplaySilent) })
	defer silent.Stop()
	sess, err := j.r.client.Dial(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", errReplayDial, err)
	}
	ready, took, sent := make(chan struct{}), make(chan struct{}, 1), make(chan struct{})
	defer func() {
		cancel(nil)
		_ = sess.Close()
		<-sent
	}()
	var audioErr error // read once sent is closed
	go func() {        // a failed send ends the reads too, after what the job said before: its own error, its windows
		defer close(sent)
		if sess.Send(ctx, wire.TranscriptionFrame{
			Type: wire.TFStart, Mode: wire.TranscriptionReplay, Speed: 4, Language: j.r.language, Glossary: j.r.glossary,
			Speakers: j.speakers, At: sampleSeconds(j.at),
		}) != nil {
			return
		}
		select {
		case <-ready:
		case <-ctx.Done():
			return
		}
		for _, f := range j.r.references(j.at, j.to) {
			if sess.Send(ctx, f) != nil {
				return
			}
		}
		for at := j.at; len(pcm) > 0; {
			if !j.send(ctx, cancel, sess, at, pcm, ahead, took) {
				return
			}
			if more == nil || j.gaveUpLabels() {
				break
			}
			if at, pcm, audioErr = more(ctx); audioErr != nil {
				break
			}
		}
		j.mu.Lock()
		j.over = true
		j.mu.Unlock()
		_ = sess.Send(ctx, wire.TranscriptionFrame{Type: wire.TFEnd})
	}()

	answered, billed := false, 0.0
	for {
		frame, err := sess.Read(ctx)
		if err != nil {
			return cmp.Or(context.Cause(ctx), err)
		}
		silent.Reset(j.r.replyWait)
		switch frame.Type {
		case wire.TFReady:
			if answered {
				continue
			}
			answered = true
			has := func(f string) bool { return slices.Contains(frame.Features, f) }
			j.mu.Lock()
			j.exact = has(wire.TranscriptionExactTimes)
			j.labels = j.speakers && j.exact && has(wire.TranscriptionSpeakers)
			j.mu.Unlock()
			if j.speakers && !j.labels {
				return errNoSpeakers // before any audio, so nothing is billed
			}
			close(ready)
		case wire.TFError:
			if frame.Fatal {
				return replayError{frame.Code}
			}
		case wire.TFAck:
			if frame.At != nil {
				j.mu.Lock()
				j.acked = max(j.acked, int64(*frame.At*livealgo.AudioRate))
				j.mu.Unlock()
				select {
				case took <- struct{}{}:
				default:
				}
			}
		case wire.TFUsage:
			if frame.Seconds > billed {
				j.r.billed = true
				j.r.app.addTranscriptionUsage(ctx, j.id, frame.Seconds-billed)
				billed = frame.Seconds
			}
		case wire.TFSentence:
			j.sentence(frame)
		case wire.TFWindow:
			j.window(frame)
		case wire.TFDone:
			if !answered {
				return errors.New("transcription replay ended before ready")
			}
			if !j.closeLast() {
				return errReplayShort
			}
			<-sent
			return audioErr
		}
	}
}

// replayPart returns the byte length to send and the byte offset to resume at.
// Skip only digital silence: even a one-bit PCM16 sample may be quiet speech
// the live pass missed. Keep a second on each side for the transcriber. Each
// read stands alone so a retry or a hole never needs the previous buffer.
func replayPart(pcm []byte) (send, next int) {
	const second = 2 * audioRate
	for i := 0; i+1 < len(pcm); {
		if pcm[i] != 0 || pcm[i+1] != 0 {
			i += 2
			continue
		}
		start := i
		for i+1 < len(pcm) && pcm[i] == 0 && pcm[i+1] == 0 {
			i += 2
		}
		if i-start >= 5*second {
			return start + second, i - second
		}
	}
	return len(pcm), len(pcm)
}

// send uses the same absolute seek for a pause as for missing audio so that
// acknowledgements, retry budgets and sentence times stay on the recording clock.
func (j *replayJob) send(ctx context.Context, cancel context.CancelCauseFunc, sess *transcribeport.Session, at int64, pcm []byte,
	ahead int64, took <-chan struct{}) bool {
	for len(pcm) > 0 {
		n, next := replayPart(pcm)
		if !j.sendPart(ctx, cancel, sess, at, pcm[:n], ahead, took) {
			return false
		}
		at += int64(next / 2)
		pcm = pcm[next:]
	}
	return true
}

func (j *replayJob) sendPart(ctx context.Context, cancel context.CancelCauseFunc, sess *transcribeport.Session, at int64, pcm []byte,
	ahead int64, took <-chan struct{}) bool {
	if at != j.pos { // only written here
		if sess.Send(ctx, wire.TranscriptionFrame{Type: wire.TFSeek, At: sampleSeconds(at)}) != nil {
			return false
		}
		j.mu.Lock()
		j.holes = append(j.holes, [2]int64{j.pos, at})
		j.pos = at
		j.mu.Unlock()
	}
	for off := 0; off < len(pcm); off += finalReplayFramePCM {
		frame := pcm[off:min(off+finalReplayFramePCM, len(pcm))]
		for ahead > 0 && j.unacked() > ahead {
			select {
			case <-took:
			case <-ctx.Done():
				return false
			}
		}
		if j.save != nil {
			if err := j.save(j, int64(len(frame)/2)); err != nil {
				cancel(err)
				return false
			}
		}
		if sess.SendAudio(ctx, frame) != nil {
			return false
		}
		j.mu.Lock()
		j.pos += int64(len(frame) / 2)
		j.mu.Unlock()
	}
	return true
}

func (j *replayJob) unacked() int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return livealgo.UnackedSamples(j.acked, j.pos, j.holes)
}

func (j *replayJob) gaveUpLabels() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.speakers && !j.labels
}

func (j *replayJob) sentence(f wire.TranscriptionFrame) {
	if f.Start == nil || f.End == nil || f.Text == nil {
		return
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	sg := livealgo.TranscriptSegment{Start: *f.Start, End: max(*f.End, *f.Start), Text: *f.Text, Source: "hub"}
	if j.labels && f.Speaker != "" {
		sg.Speaker = livealgo.SpeakerID(fmt.Sprintf("%d-%s", j.r.try, f.Speaker)) // no other try has the same label
	}
	j.open = append(j.open, sg)
}

func (j *replayJob) window(f wire.TranscriptionFrame) {
	j.mu.Lock()
	defer j.mu.Unlock()
	from, to := float64(j.at)/livealgo.AudioRate, float64(j.pos)/livealgo.AudioRate
	if f.From != nil {
		from = *f.From
	}
	if f.To != nil {
		to = *f.To
	}
	w := j.asWindow(from, to)
	w.Kept, w.Separated = f.Kept, w.Separated && !f.Kept
	j.labels = j.labels && (w.Separated || w.Kept)
	j.windows, j.open = append(j.windows, w), nil
}

// asWindow is the open sentences as a window. Voices are told apart in it when a sentence has a label, or none was said.
func (j *replayJob) asWindow(from, to float64) livealgo.FinalWindow {
	told := len(j.open) == 0 || slices.ContainsFunc(j.open, func(sg livealgo.TranscriptSegment) bool { return sg.Speaker != "" })
	return livealgo.FinalWindow{From: from, To: to, Exact: j.exact, Separated: j.labels && told, Sentences: slices.Clip(j.open)}
}

// openWindow is the open sentences as a window from the end of the last one to
// to, or to their own end.
func (j *replayJob) openWindow(to float64) livealgo.FinalWindow {
	for _, sg := range j.open {
		to = max(to, sg.End)
	}
	return j.asWindow(max(float64(j.at)/livealgo.AudioRate, windowsEnd(j.windows)), to)
}

// closeLast ends the job's windows as it is done. False: it was not sent all its audio.
func (j *replayJob) closeLast() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	if len(j.open) > 0 {
		j.windows, j.open = append(j.windows, j.openWindow(float64(j.pos)/livealgo.AudioRate)), nil
	}
	j.done = j.over
	return j.done
}

func (j *replayJob) finished() bool {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.done
}

// heard is what the job said so far, the sentences of the window still open
// included, and the sample to go on from: the end of the last of them. Of the
// audio sent after that, at most again samples are sent once more; what is
// before those keeps the live text.
func (j *replayJob) heard(again int64) (windows []livealgo.FinalWindow, done int64) {
	j.mu.Lock()
	defer j.mu.Unlock()
	windows = slices.Clip(j.windows)
	if len(j.open) > 0 {
		windows = append(windows, j.openWindow(0))
	}
	done = max(j.at, min(int64(windowsEnd(windows)*livealgo.AudioRate), j.pos))
	back := j.pos
	for _, h := range slices.Backward(j.holes) { // no audio was sent for these
		if back-h[1] >= again {
			break
		}
		again -= back - h[1]
		back = h[0]
	}
	return windows, max(done, back-again)
}

// resent is how much audio a job from sample from on would be sent again.
func (j *replayJob) resent(from int64) int64 {
	j.mu.Lock()
	defer j.mu.Unlock()
	return livealgo.UnackedSamples(from, j.pos, j.holes)
}

func sampleSeconds(sample int64) *float64 { return wire.F(float64(sample) / livealgo.AudioRate) }

// windowsEnd is where windows end (0: none).
func windowsEnd(windows []livealgo.FinalWindow) float64 {
	end := 0.0
	for _, w := range windows {
		end = max(end, w.To)
	}
	return end
}

// references are the frames that tell a job the transcript of record from
// sample from to sample to, each line of it told to one job only.
func (r *finalReplayRunner) references(from, to int64) []wire.TranscriptionFrame {
	var out []wire.TranscriptionFrame
	for _, sg := range r.record {
		if at := int64((sg.Start + sg.End) / 2 * livealgo.AudioRate); sg.Text != "" && at >= from && at < to {
			out = append(out, wire.TranscriptionFrame{Type: wire.TFReference, From: &sg.Start, To: &sg.End, Text: &sg.Text})
		}
	}
	return out
}

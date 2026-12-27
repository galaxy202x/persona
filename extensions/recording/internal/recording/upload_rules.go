package recordingext

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
	"github.com/nwverse/persona/sdk/go/wire"
)

// transcriptionInfoWait is how long an upload waits to hear whether the hub can transcribe: the host asks the service's
// extension, which has three seconds.
const transcriptionInfoWait = 4 * time.Second

// uploadRules is what the writer of uploads asks the host.
func (a *runtimeApp) uploadRules() []docwriter.Option {
	return []docwriter.Option{docwriter.WithTextDays(a.textDays), docwriter.WithTranscriptionReady(a.transcriptionReady), docwriter.WithAudioEnd(a.audioEnd)}
}

// textDays is how many days the owner keeps a recording's text: 0 for ever, and while the host does not say.
func (a *runtimeApp) textDays(ctx context.Context) int {
	if a.policySnapshot == nil {
		return 0
	}
	snap, err := a.policySnapshot(ctx, "")
	if err != nil {
		return 0
	}
	return snap.Owner.TextDays
}

// transcriptionReady is the host's own rule for meeting_transcription_ready: the chosen service answers, is set up and
// transcribes live.
func (a *runtimeApp) transcriptionReady(ctx context.Context) bool {
	if a.transcribe == nil {
		return false
	}
	ctx, cancel := context.WithTimeout(ctx, transcriptionInfoWait)
	defer cancel()
	info, err := a.transcribe.Info(ctx)
	return err == nil && info.Protocol == wire.TranscriptionProtocol && info.Setup == "" && slices.Contains(info.Features, wire.TranscriptionLive)
}

// audioEnd is where the audio the hub holds of recording id ends, in seconds: 0 with none, or once it is gone.
func (a *runtimeApp) audioEnd(ctx context.Context, id string) float64 {
	if a.audio == nil {
		return 0
	}
	state, err := a.audio.State(ctx, id)
	if err != nil {
		return 0
	}
	end := int64(0)
	for _, span := range state.Spans() {
		end = max(end, span[1])
	}
	return float64(end) / float64(materialalgo.AudioRate)
}

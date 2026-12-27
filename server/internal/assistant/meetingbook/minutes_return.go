package meetingbook

import (
	"context"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// captureKindOf is the integration that captured rec's meeting; "" for a recording a device made.
func captureKindOf(rec recordingwire.Recording) recordingwire.CaptureKind {
	if rec.Conv != nil && rec.Conv.Capture != nil && rec.Conv.Capture.Kind != "" {
		return rec.Conv.Capture.Kind
	}
	if rec.Device == recordingwire.DeviceLark {
		return recordingwire.CaptureKindLark
	}
	return ""
}

// returnMinutes gives recording id's stored minutes to the integration that captured the meeting, which shows them on
// the meeting's own card: whether it took them, and the general Feishu notice is then left out. It runs only when the
// extension tells of minutes it just wrote, so minutes from before an upgrade are never sent again. The integration
// goes by the minutes' version: a version told again changes nothing, a later one updates the same card. On an error
// it is not known whose meeting this was, so the caller must not send the general notice either.
func (b *c5c2Backend) returnMinutes(ctx context.Context, id string) (bool, error) {
	if b.ports.knowledge == nil || b.ports.room == nil {
		return false, nil
	}
	runtime := b.ports.room.runtime()
	if runtime == nil || runtime.captureFacade == nil {
		return false, nil
	}
	e, err := b.ports.knowledge.Get(ctx)
	if err != nil {
		return false, err
	}
	_, rec, err := e.MeetingRead(id)
	if err != nil {
		return false, err
	}
	if captureKindOf(rec) == "" {
		return false, nil
	}
	minutes, err := e.Store.ReadMinutes(id)
	if err != nil {
		return false, err
	}
	// The extension waits for this answer only briefly; the card's own time limits bound the update.
	return runtime.captureFacade.DispatchMinutes(context.WithoutCancel(ctx), rec, *minutes), nil
}

package capturelive

import (
	"context"
	"testing"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona/sdk/go/wire"
)

type usageDocs struct {
	*fakeDocs
	tr docwriter.TranscriptionInfo
}

func (d *usageDocs) UpdateTranscription(_ context.Context, _ string, fn func(*docwriter.TranscriptionInfo) (bool, error)) error {
	_, err := fn(&d.tr)
	return err
}

// A live job says what it was billed so far, over and over: the recording keeps the total of its jobs.
func TestLiveTranscriptionKeepsWhatItWasBilled(t *testing.T) {
	docs := &usageDocs{fakeDocs: newFakeDocs()}
	s, _, _ := newTestService(t, WithDocWriter(docs))
	for _, job := range [][]float64{{30, 30, 45}, {12.5}} {
		lt := &LiveTranscriber{s: s, id: "rec-usage"}
		for _, total := range job {
			lt.handleFrame(wire.TranscriptionFrame{Type: wire.TFUsage, Seconds: total})
		}
	}
	if docs.tr.UsageSeconds != 57.5 {
		t.Fatalf("usage = %v s, want 57.5", docs.tr.UsageSeconds)
	}
}

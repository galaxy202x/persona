package recordingext

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/capturelive"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/sessionport"
)

// startRecorder keeps the start frames of the jobs opened on it.
type startRecorder struct {
	*reviewTranscriptionSession
	starts chan wire.TranscriptionFrame
}

func (r *startRecorder) Dial(context.Context) (capturelive.TranscriptionSession, error) {
	return r, nil
}

func (r *startRecorder) Send(_ context.Context, f wire.TranscriptionFrame) error {
	if f.Type == wire.TFStart {
		r.starts <- f
	}
	return nil
}

// A phone that comes back mid-meeting gets a job that starts where its audio
// goes on and knows the meeting's language, names and words.
func TestPhoneLiveJobStartsWithPositionLanguageAndGlossary(t *testing.T) {
	docs := audioRecordMeta(audioTestID, docwriter.KindMeeting, 0)
	docs.state.Meta.Language = " zh-CN "
	docs.state.Meta.Title = "Weekly  sync"
	docs.state.Meta.Calendar = &docwriter.Calendar{Title: "weekly sync", Attendees: []string{"Ann", "Bo"}}
	_, client := newFakeAudio(t)
	app := &runtimeApp{docs: docs, audio: client,
		policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
			return sessionport.PolicySnapshot{Glossary: []string{"Persona", "ann"}}, nil
		}}
	rec := &startRecorder{reviewTranscriptionSession: newReviewTranscriptionSession(), starts: make(chan wire.TranscriptionFrame, 1)}
	capture, err := capturelive.New(capturelive.WithToken("token"), capturelive.WithTranscriber(rec),
		capturelive.WithDocWriter(docs), capturelive.WithLiveHints(app.liveHints))
	if err != nil {
		t.Fatal(err)
	}
	app.capture = capture

	p := dialAudioWS(t, startAudioServer(t, app), audioTestID)
	p.writeText(`{"type":"start"}`)
	_, _ = p.readRaw()
	p.writeText(`{"type":"seek","at":90}`)
	p.writeBinary(make([]byte, 3200))
	select {
	case f := <-rec.starts:
		if f.At == nil || *f.At != 90 || f.Language != "zh-CN" || !slices.Equal(f.Glossary, []string{"Weekly sync", "Ann", "Bo", "Persona"}) {
			t.Fatalf("start = %+v (at %v)", f, f.At)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no transcription job was opened")
	}
}

func TestLiveHintsWithoutMetadataOrPolicy(t *testing.T) {
	app := &runtimeApp{docs: &fakeMediaDocs{stateErr: errors.New("unavailable")},
		policySnapshot: func(context.Context, string) (sessionport.PolicySnapshot, error) {
			return sessionport.PolicySnapshot{}, errors.New("unavailable")
		}}
	if lang, terms := app.liveHints(context.Background(), audioTestID); lang != "" || len(terms) != 0 {
		t.Fatalf("hints = %q %v, want none", lang, terms)
	}
}

func TestGlossaryTermsLimits(t *testing.T) {
	in := []string{" ", strings.Repeat("é", glossaryTermMost), strings.Repeat("é", glossaryTermMost+1)}
	for i := range 2 * glossaryMost {
		in = append(in, fmt.Sprint("term ", i))
	}
	got := glossaryTerms(in)
	if len(got) != glossaryMost || got[0] != in[1] || got[1] != "term 0" {
		t.Fatalf("terms = %d, first %q %q", len(got), got[0], got[1])
	}
}

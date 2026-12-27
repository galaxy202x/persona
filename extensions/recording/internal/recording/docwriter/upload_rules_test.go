package docwriter_test

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/materialalgo"
)

func keptDays(days int) docwriter.Option {
	return docwriter.WithTextDays(func(context.Context) int { return days })
}

// An upload of a recording past the days its text is kept is answered as expired, not refused, and stores nothing. A
// second younger it is stored, as every one is while the text is kept for ever or an older host does not say.
func TestAnUploadPastItsDaysIsExpired(t *testing.T) {
	const day = 24 * time.Hour
	for name, tc := range map[string]struct {
		opts []docwriter.Option
		age  time.Duration
		want docwriter.RecordingStatus
	}{
		"a second before the end":  {[]docwriter.Option{keptDays(30)}, 30*day - time.Second, docwriter.StatusStored},
		"just at the end":          {[]docwriter.Option{keptDays(30)}, 30 * day, docwriter.StatusStored},
		"a second past the end":    {[]docwriter.Option{keptDays(30)}, 30*day + time.Second, docwriter.StatusExpired},
		"the shortest time, past":  {[]docwriter.Option{keptDays(1)}, day + time.Second, docwriter.StatusExpired},
		"kept for ever":            {[]docwriter.Option{keptDays(0)}, 4000 * day, docwriter.StatusStored},
		"a host that does not say": {nil, 4000 * day, docwriter.StatusStored},
	} {
		t.Run(name, func(t *testing.T) {
			st, svc := newMemService(t, tc.opts...)
			u := meetingUpload()
			u.StartedAt = fixedClock.Add(-tc.age)
			out, err := svc.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: testDomain, Upload: u})
			if err != nil || out.Status != tc.want {
				t.Fatalf("%+v, %v; want %s", out, err, tc.want)
			}
			if stored := st.revision(did(testDomain)) > 0; stored != (tc.want == docwriter.StatusStored) {
				t.Errorf("stored %t", stored)
			}
		})
	}
}

// What is stored of an expired recording stays as it is: an upload takes nothing away, before the trim or after.
func TestAnExpiredUploadLeavesTheRecordingAlone(t *testing.T) {
	for name, trimmed := range map[string]bool{"not trimmed yet": false, "trimmed": true} {
		t.Run(name, func(t *testing.T) {
			days := 0
			st, svc := newMemService(t, docwriter.WithTextDays(func(context.Context) int { return days }))
			u := meetingUpload()
			u.StartedAt = fixedClock.AddDate(0, 0, -40)
			if _, err := svc.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: testDomain, Upload: u}); err != nil {
				t.Fatal(err)
			}
			if trimmed {
				commitStoredMeta(t, t.Context(), st, testDomain, func(m *docwriter.Meta) { m.TrimmedAt = fixedClock })
			} else {
				days = 30
			}
			before, text := st.revision(did(testDomain)), string(st.segmentsBytes(did(testDomain)))
			u.Revision, u.Segments = 2, nil
			out, err := svc.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: testDomain, Upload: u, Complete: true})
			if err != nil || out.Status != docwriter.StatusExpired || out.MetaRevision != 1 || out.MinutesDue || out.TitleDue {
				t.Errorf("%+v, %v", out, err)
			}
			if st.revision(did(testDomain)) != before || string(st.segmentsBytes(did(testDomain))) != text {
				t.Error("the recording was changed")
			}
		})
	}
}

// Lines added to an all-day recording go by the same days.
func TestAnAppendPastItsDaysIsExpired(t *testing.T) {
	for want, age := range map[docwriter.RecordingStatus]time.Duration{
		docwriter.StatusStored: 30*24*time.Hour - time.Second, docwriter.StatusExpired: 30*24*time.Hour + time.Second,
	} {
		days := 0
		st, svc := newMemService(t, docwriter.WithTextDays(func(context.Context) int { return days }))
		start := fixedClock.Add(-age)
		if _, err := svc.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: testDomain, Upload: materialalgo.Upload{
			Revision: 1, StartedAt: start, Device: "phone", Kind: materialalgo.KindDay, Day: start.Format(time.DateOnly), TZ: "UTC", Part: 1,
		}}); err != nil {
			t.Fatal(err)
		}
		days = 30
		from, before := 0, st.revision(did(testDomain))
		out, err := svc.AppendDay(t.Context(), docwriter.AppendDayRequest{ID: testDomain, Append: materialalgo.Append{
			Base: 1, Revision: 2, From: &from, Segments: []materialalgo.Segment{{Start: 1, End: 2, Text: "late"}},
		}})
		if err != nil || out.Status != want || (st.revision(did(testDomain)) == before) != (want == docwriter.StatusExpired) {
			t.Errorf("%v old: %+v, %v; want %s", age, out, err, want)
		}
	}
}

// endingMeeting is a meeting the hub transcribes, going on, of which the phone sent lines lines, the hub heard words and
// holds audio seconds.
func endingMeeting(t *testing.T, lines int, words string, audio float64) (*memKBStore, *docwriter.Service, materialalgo.Upload) {
	t.Helper()
	st, svc := newMemService(t, docwriter.WithAudioEnd(func(context.Context, string) float64 { return audio }))
	u := meetingUpload()
	u.Title, u.Segments = "", u.Segments[:lines]
	if _, err := svc.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: testDomain, Upload: u, Transcription: "hub"}); err != nil {
		t.Fatal(err)
	}
	if words != "" {
		if _, err := svc.WriteHubTranscriptFinal(t.Context(), testDomain, "exact", []docwriter.HubSegment{{End: 9, Text: words}}); err != nil {
			t.Fatal(err)
		}
	}
	return st, svc, u
}

// A recording is empty only without the phone's text, the hub's and audio, whether the hub ends it or the phone does.
// What is shown of it and whether minutes come of it say the same.
func TestARecordingIsEmptyOnlyWithoutTextAndAudio(t *testing.T) {
	for name, tc := range map[string]struct {
		lines    int
		words    string
		audio    float64
		duration float64
		minutes  bool
	}{
		"nothing":              {0, "", 0, 0, false},
		"only audio":           {0, "", 90, 90, false}, // the final pass makes its text
		"only the hub's text":  {0, "the hub heard this", 0, 0, true},
		"the hub's and audio":  {0, "the hub heard this", 90, 90, true},
		"only the phone's":     {2, "", 0, 0, true},
		"the phone's and more": {2, "", 90, 90, true},
	} {
		for ends, end := range map[string]func(*docwriter.Service, materialalgo.Upload) (*docwriter.WriteOutcome, error){
			"the hub ends it": func(svc *docwriter.Service, _ materialalgo.Upload) (*docwriter.WriteOutcome, error) {
				return svc.Stop(t.Context(), docwriter.StopRequest{ID: testDomain, At: fixedClock.Add(time.Hour)})
			},
			"the phone does": func(svc *docwriter.Service, u materialalgo.Upload) (*docwriter.WriteOutcome, error) {
				u.Revision = 2
				return svc.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: testDomain, Upload: u, Transcription: "hub", Complete: true, EndedAt: u.StartedAt})
			},
		} {
			t.Run(name+", "+ends, func(t *testing.T) {
				st, svc, u := endingMeeting(t, tc.lines, tc.words, tc.audio)
				out, err := end(svc, u)
				if err != nil {
					t.Fatal(err)
				}
				m := metaOf(t, st, testDomain)
				if !m.Complete || m.Duration != tc.duration || !m.EndedAt.Equal(u.StartedAt.Add(time.Duration(tc.duration)*time.Second)) {
					t.Errorf("complete %t, %v seconds, ended %v; want %v seconds", m.Complete, m.Duration, m.EndedAt, tc.duration)
				}
				if (m.Chars > 0) != tc.minutes || out.MinutesDue != tc.minutes {
					t.Errorf("%d characters, minutes due %t; want %t", m.Chars, out.MinutesDue, tc.minutes)
				}
				var tr docwriter.TranscriptionInfo
				if err := json.Unmarshal(meetingJSON(t, t.Context(), st, testDomain)["transcription"], &tr); err != nil {
					t.Fatal(err)
				}
				if tr.End != tc.duration {
					t.Errorf("the final pass goes to %v, want %v", tr.End, tc.duration)
				}
			})
		}
	}
}

// The upload's length stands where it is the longer one, and while the recording goes on.
func TestTheAudioOnlyMakesAnEndedRecordingLonger(t *testing.T) {
	asked := 0
	st, svc := newMemService(t, docwriter.WithAudioEnd(func(context.Context, string) float64 { asked++; return 90 }))
	u := meetingUpload()
	for u.Revision = 1; u.Revision < 3; u.Revision++ {
		if _, err := svc.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: testDomain, Upload: u, Transcription: "hub"}); err != nil {
			t.Fatal(err)
		}
	}
	if m := metaOf(t, st, testDomain); m.Duration != 0 || !m.EndedAt.IsZero() || asked != 0 {
		t.Errorf("going on: %v seconds, ended %v, the host asked %d times", m.Duration, m.EndedAt, asked)
	}
	if _, err := svc.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: testDomain, Upload: u, Duration: 120, Complete: true,
		EndedAt: u.StartedAt.Add(125 * time.Second)}); err != nil {
		t.Fatal(err)
	}
	if m := metaOf(t, st, testDomain); m.Duration != 120 || !m.EndedAt.Equal(u.StartedAt.Add(125*time.Second)) {
		t.Errorf("%v seconds, ended %v; want the upload's", m.Duration, m.EndedAt)
	}
}

// A meeting that asks for the hub while the hub cannot is the phone's to transcribe, says why, and stays so.
func TestAMeetingFallsBackToThePhone(t *testing.T) {
	ready, asked := false, 0
	st, svc := newMemService(t, docwriter.WithTranscriptionReady(func(context.Context) bool { asked++; return ready }))
	put := func(id string, revision int64, mode string) *docwriter.WriteOutcome {
		t.Helper()
		u := meetingUpload()
		u.Revision = revision
		out, err := svc.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: docwriter.RecordID(id), Upload: u, Transcription: mode})
		if err != nil {
			t.Fatal(err)
		}
		return out
	}
	check := func(when string, out *docwriter.WriteOutcome, mode, problem string) {
		t.Helper()
		if out.Transcription != mode || out.TranscriptionProblem != problem {
			t.Errorf("%s: %q, %q; want %q, %q", when, out.Transcription, out.TranscriptionProblem, mode, problem)
		}
	}
	check("the hub cannot", put(testDomain, 1, "hub"), "device", "unavailable")
	var tr docwriter.TranscriptionInfo
	if err := json.Unmarshal(meetingJSON(t, t.Context(), st, testDomain)["transcription"], &tr); err != nil || tr.Mode != "device" {
		t.Errorf("stored %+v, %v", tr, err)
	}
	ready = true
	check("it can later", put(testDomain, 2, "hub"), "device", "unavailable")
	if asked != 1 {
		t.Errorf("asked %d times, want once: the mode was decided", asked)
	}
	const second, third = "00000000-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000003"
	check("it can", put(second, 1, "hub"), "hub", "")
	ready = false
	check("it cannot any more", put(second, 2, "hub"), "hub", "")
	check("the phone was chosen", put(third, 1, "device"), "device", "")
	if asked != 2 {
		t.Errorf("asked %d times, want 2", asked)
	}
}

// A new recording nobody named is named in the owner's language; one that has such a name keeps its words.
func TestDefaultNamesAreInTheOwnersLanguage(t *testing.T) {
	const at = "2026-12-01 10:00"
	for _, tc := range []struct{ language, meeting, day string }{
		{"en", "Recording " + at, "Day · 2026-12-01"}, {"en-US", "Recording " + at, "Day · 2026-12-01"},
		{"ja", "録音 " + at, "終日 · 2026-12-01"},
		{"zh-Hans", "录音 " + at, "全天录音 2026-12-01"}, {"", "录音 " + at, "全天录音 2026-12-01"}, {"ko", "录音 " + at, "全天录音 2026-12-01"},
	} {
		for want, kind := range map[string]materialalgo.UploadKind{tc.meeting: materialalgo.KindMeeting, tc.day: materialalgo.KindDay} {
			language := tc.language
			st, svc := newMemService(t, docwriter.WithLanguageFrom(func() string { return language }))
			u := meetingUpload()
			u.Title, u.Kind, u.Language = "", kind, "fr-FR"
			if kind == materialalgo.KindDay {
				u.Day, u.TZ, u.Part = "2026-12-01", "UTC", 1
			}
			put := func() string {
				t.Helper()
				if _, err := svc.PutRecording(t.Context(), docwriter.PutRecordingRequest{ID: testDomain, Upload: u}); err != nil {
					t.Fatal(err)
				}
				return metaOf(t, st, testDomain).Name
			}
			if got := put(); got != want {
				t.Errorf("%s: %q, want %q", tc.language, got, want)
			}
			for _, language = range []string{"en", "ja", "zh-Hans"} { // the owner changes it
				if u.Revision++; put() != want {
					t.Errorf("%s: became %q for %s", tc.language, metaOf(t, st, testDomain).Name, language)
				}
			}
			u.Title = "Recording plans" // the owner's own words, taken back: named anew
			u.Revision++
			put()
			u.Title, language = "", tc.language
			if u.Revision++; put() != want {
				t.Errorf("%s: %q after a title was taken back, want %q", tc.language, metaOf(t, st, testDomain).Name, want)
			}
		}
	}
}

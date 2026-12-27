//go:build !persona_without_recording && !persona_core_only

package all_test

import (
	"context"
	"encoding/json"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/extensions/recording/docwriter"
	matwire "github.com/nwverse/persona/server/extensions/recording/materialalgo/wire"
	"github.com/nwverse/persona/server/extensions/recording/summarywriter"
	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// disputeModel answers with minutes that have two disagreements. It says who holds a position, and who backs one, when
// told, as the model does only for lines with speaker numbers.
type disputeModel struct {
	calls   int
	during  func()
	holders []string // of the four positions and the backing line, nil: it says none
	who     string
	read    string
}

func (m *disputeModel) CompleteJSON(_ context.Context, _, system, user string, _ int) ([]byte, error) {
	m.calls++
	m.read = system + user
	if during := m.during; during != nil {
		m.during = nil
		during()
	}
	type obj = map[string]any
	position := func(i, line int, stance string) obj {
		p := obj{"stance": stance, "line": line}
		if m.holders != nil {
			p["holder"] = m.holders[i]
		}
		return p
	}
	first := position(0, 1, "Per *recording*")
	first["who"] = m.who
	if m.holders != nil {
		first["also"] = []obj{{"line": 3, "holder": m.holders[4]}}
	}
	return json.Marshal(obj{
		"title": "Cap review", "headline": "Keep the cap",
		"topics":  []obj{{"title": "Cap", "points": []obj{{"text": "The cap stays", "line": 1}}, "decisions": []obj{{"text": "Keep it", "line": 5}}}},
		"actions": []obj{{"who": "Ada", "what": "Write it down", "line": 6}},
		"debates": []obj{
			{"question": "Count what?", "status": "settled", "positions": []obj{first, position(1, 2, "Per item")}, "outcome": obj{"text": "Keep it", "line": 5}},
			{"question": "Ship when?", "status": "open", "positions": []obj{position(2, 4, "Now"), position(3, 6, "Later")}},
		},
	})
}

// spokenMeeting is one meeting of six lines of 30 seconds in a real knowledge base, with the extension's writers.
type spokenMeeting struct {
	t         *testing.T
	e         *kb.Engine
	model     *disputeModel
	start     func(...summarywriter.Option) (*docwriter.Service, *summarywriter.Service)
	docs      *docwriter.Service
	summaries *summarywriter.Service
	told      int
}

var spokenAt = time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)

func newSpokenMeeting(t *testing.T, model *disputeModel, timing string) *spokenMeeting {
	f := &spokenMeeting{t: t, e: openCutoverEngine(t, t.TempDir()), model: model}
	f.e.RecordingDaysFunc = func() int { return 30 }
	f.start = recordingProgram(t, f.e, model, func() time.Time { return spokenAt })
	f.restart()
	u := cutoverUpload(1, spokenAt)
	if _, err := f.docs.PutRecording(t.Context(), docwriter.PutRecordingRequest{
		ID: cutoverReplayID, Upload: candidateUpload(u), Duration: 180, Complete: true, Transcription: "hub",
	}); err != nil {
		t.Fatal(err)
	}
	var segs []docwriter.HubSegment
	for i := range 6 {
		segs = append(segs, docwriter.HubSegment{Start: float64(30 * i), End: float64(30*i + 30), Text: "Ada and Bo talk about the cap"})
	}
	if _, err := f.docs.WriteHubTranscriptFinal(t.Context(), cutoverReplayID, timing, segs); err != nil {
		t.Fatal(err)
	}
	if err := f.docs.FinishTranscription(t.Context(), cutoverReplayID, func(tr *docwriter.TranscriptionInfo) {
		tr.State, tr.FinalAt = "final", spokenAt
	}); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *spokenMeeting) restart() {
	f.docs, f.summaries = f.start(summarywriter.WithNotifier(summarywriter.Notifier{
		OnMinutesWritten: func(context.Context, summarywriter.MinutesWrittenEvent) { f.told++ },
	}))
}

func (f *spokenMeeting) writes() {
	f.t.Helper()
	if n, err := f.summaries.WriteMinutes(f.t.Context(), 1); n != 1 || err != nil {
		f.t.Fatalf("%d minutes: %v", n, err)
	}
}

func (f *spokenMeeting) edit(ops ...docwriter.SpeakerEditOp) ([]docwriter.SpeakerEditOp, error) {
	f.t.Helper()
	state, err := f.docs.ReadRecordingState(f.t.Context(), cutoverReplayID)
	if err != nil {
		f.t.Fatal(err)
	}
	out, err := f.docs.EditSpeakers(f.t.Context(), cutoverReplayID, docwriter.SpeakerEditRequest{Rev: state.Revs["speakers"], Ops: ops}, "Owner")
	if err != nil {
		return nil, err
	}
	return out.Undo, nil
}

func (f *spokenMeeting) file(name string) string {
	raw, err := os.ReadFile(f.e.Store.Path(kb.KindRecording, cutoverReplayID, name))
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	return string(raw)
}

func (f *spokenMeeting) minutes() *recordingwire.Minutes {
	f.t.Helper()
	m, err := f.e.Store.ReadMinutes(cutoverReplayID)
	if err != nil {
		f.t.Fatal(err)
	}
	return m
}

// heldBy lists who holds each position, "?" when unsure, and after it who backs it.
func heldBy(debates []recordingwire.MinutesDebate) (held []string) {
	add := func(speaker recordingwire.SpeakerID, unsure bool) {
		if unsure {
			speaker += "?"
		}
		held = append(held, string(speaker))
	}
	for _, d := range debates {
		for _, p := range d.Positions {
			add(p.Speaker, p.SpeakerUnsure)
			for _, a := range p.Also {
				add(a.Speaker, a.SpeakerUnsure)
			}
		}
	}
	return held
}

// hostSays is who holds the positions of m by the host's own rule (recordingspeakers), which the extension repeats.
// Where the speakers cannot be relied on, or there are none, nobody holds one.
func (f *spokenMeeting) hostSays(m *recordingwire.Minutes, timing string, expired bool) []string {
	f.t.Helper()
	r, _ := f.e.Store.Recording(cutoverReplayID)
	speakers := r.Conv.Speakers
	if speakers == nil || speakers.State != recordingwire.SpeakerStateReady || speakers.Quality != "ok" {
		return make([]string, len(heldBy(m.Debates)))
	}
	in := recordingwire.SpeakerDebatesAttrInput{Debates: m.Debates, Speakers: *speakers, Timing: recordingwire.TranscriptTiming(timing), Trimmed: expired}
	if !expired {
		var turns recordingwire.SpeakerTurnsFile
		if err := json.Unmarshal([]byte(f.file("speaker_turns.json")), &turns); err != nil {
			f.t.Fatal(err)
		}
		in.Turns, in.Covered = turns.Turns, turns.Covered
	}
	out, err := f.e.RecordingCore().AttributeDebateSpeakers(in)
	if err != nil {
		f.t.Fatal(err)
	}
	return heldBy(out.Debates)
}

// Any run of names, merges, undos, timelines, restarts, a deleted list and an expired transcript, before, while and after
// the minutes are written: they read as minutes made from the start with the speakers as they are now. The twin is the
// same meeting, whose transcript stays and whose minutes are made again in the end. No model is asked for the others,
// nobody is told, the version and a confirmed to-do stay, and minutes.md is the same text. Who holds a position is as
// the host's own rule has it.
func TestMinutesReadAsMadeWithTheSpeakersOfNowProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		timing := rapid.SampledFrom([]string{"exact", "exact", "exact", "turn", "turn", "spread"}).Draw(rt, "timing")
		model := &disputeModel{who: rapid.SampledFrom([]string{"", "Ada", "Bo"}).Draw(rt, "who")}
		again := &disputeModel{who: model.who}
		f, twin := newSpokenMeeting(t, model, timing), newSpokenMeeting(t, again, timing)
		var undo []docwriter.SpeakerEditOp
		expired, run := false, 0
		speaker := rapid.Custom(func(rt *rapid.T) matwire.SpeakerID {
			return matwire.SpeakerID(rapid.SampledFrom([]string{"s1", "s2", "s3", "s4"}).Draw(rt, "speaker"))
		})
		edit := func(ops ...docwriter.SpeakerEditOp) {
			back, err := f.edit(ops...)
			_, twinErr := twin.edit(ops...)
			if (err == nil) != (twinErr == nil) {
				rt.Fatalf("%+v: %v, and %v with the transcript", ops, err, twinErr)
			}
			if err == nil {
				undo = back
			}
		}
		timeline := func() {
			if expired {
				return
			}
			run++
			req := docwriter.SpeakerTurnsImportRequest{Run: time.Duration(run).String(), Engine: "e", Source: "hub",
				Covered: [][2]float64{{0, rapid.SampledFrom([]float64{180, 180, 180, 120, 60}).Draw(rt, "covered")}}}
			for i := range 6 { // most lines are one voice's, some are shared
				voice := rapid.SampledFrom([]string{"a", "b", "c"})
				first := voice.Draw(rt, "voice")
				second := first
				if rapid.IntRange(0, 4).Draw(rt, "shared") == 0 {
					second = voice.Draw(rt, "other voice")
				}
				req.Turns = append(req.Turns, docwriter.RawSpeakerTurn{Start: float64(30 * i), End: float64(30*i + 15), Cluster: first},
					docwriter.RawSpeakerTurn{Start: float64(30*i + 15), End: float64(30*i + 30), Cluster: second})
			}
			_, err := f.docs.ImportSpeakerTurns(t.Context(), cutoverReplayID, req)
			_, twinErr := twin.docs.ImportSpeakerTurns(t.Context(), cutoverReplayID, req)
			if (err == nil) != (twinErr == nil) {
				rt.Fatalf("timeline: %v and %v", err, twinErr)
			}
		}
		step := func() {
			switch rapid.SampledFrom([]string{"name", "name", "name", "merge", "unmerge", "undo", "undo", "timeline", "expire", "restart", "clear"}).Draw(rt, "step") {
			case "name":
				edit(docwriter.SpeakerEditOp{Op: "name", ID: speaker.Draw(rt, "id"), Name: rapid.SampledFrom([]string{"Ada", "Bo", "C*y", ""}).Draw(rt, "name"), Me: rapid.Bool().Draw(rt, "me")})
			case "merge":
				edit(docwriter.SpeakerEditOp{Op: "merge", From: speaker.Draw(rt, "from"), Into: speaker.Draw(rt, "into")})
			case "unmerge":
				edit(docwriter.SpeakerEditOp{Op: "unmerge", ID: speaker.Draw(rt, "id")})
			case "undo":
				if len(undo) > 0 {
					edit(undo...)
				}
			case "timeline":
				timeline()
			case "expire":
				if !expired && model.calls == 1 && model.during == nil && f.minutesThere() {
					expired = true
					f.e.PruneRecordings(spokenAt.AddDate(0, 0, 60))
					if f.file("segments.json")+f.file("speaker_turns.json")+f.file("hub_segments.json") != "" || f.file("minutes.json") == "" {
						rt.Fatal("the transcript did not expire")
					}
				}
			case "restart":
				if f.minutesThere() {
					f.restart()
				}
			case "clear":
				if rapid.IntRange(0, 5).Draw(rt, "sure") == 5 {
					edit(docwriter.SpeakerEditOp{Op: "clear"})
				}
			}
		}
		steps := func(most int, label string) {
			for range rapid.IntRange(0, most).Draw(rt, label) {
				step()
			}
		}

		if rapid.IntRange(0, 3).Draw(rt, "early timeline") > 0 {
			timeline()
		}
		steps(3, "before")
		holders := rapid.SliceOfN(rapid.SampledFrom([]string{"S1", "S2", "", ""}), 5, 5).Draw(rt, "holders")
		model.during = func() {
			if strings.Contains(model.read, "〔S") { // the lines had numbers, so the model says who
				model.holders, again.holders = holders, holders
			}
			steps(3, "while the model writes")
		}
		f.writes()
		twin.writes()
		if _, err := f.summaries.SetMinutesTodos(t.Context(), cutoverReplayID, 1, map[string]string{"a1": "todo"}, nil); err != nil {
			rt.Fatal(err)
		}
		steps(8, "after")
		if err := twin.summaries.ArmMinutes(t.Context(), cutoverReplayID); err != nil {
			rt.Fatal(err)
		}
		twin.writes()
		got := f.minutes()
		text := got.Markdown
		if want := twin.minutes().Markdown; text != want {
			rt.Fatalf("transcript expired %t: the text is\n%s\nwant\n%s", expired, text, want)
		}
		if held, want := heldBy(got.Debates), f.hostSays(got, timing, expired); !slices.Equal(held, want) {
			rt.Fatalf("transcript expired %t: held by %q, by the host's rule %q", expired, held, want)
		}
		if f.file("minutes.md") != text+"\n" {
			rt.Fatalf("minutes.md is\n%s\nwant\n%s", f.file("minutes.md"), text)
		}
		if n, err := f.summaries.WriteMinutes(t.Context(), 1); n != 0 || err != nil {
			rt.Fatalf("a round made %d minutes again: %v", n, err)
		}
		if model.calls != 1 || f.told != 1 || got.Version != 1 || got.Actions[0].TodoID != "todo" {
			rt.Fatalf("%d model calls, told %d times, version %d, to-do %q", model.calls, f.told, got.Version, got.Actions[0].TodoID)
		}
		if expired && f.file("segments.json")+f.file("transcript.md") != "" {
			rt.Fatal("the expired transcript is back")
		}
	})
}

func (f *spokenMeeting) minutesThere() bool {
	_, err := f.e.Store.ReadMinutes(cutoverReplayID)
	return err == nil
}

package recordingext

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/recording/internal/recording/docwriter"
)

// The final transcript's times are exact only when those of every sentence in it are: a live sentence the pass kept
// brings the precision it was stored with.
func TestTheFinalTranscriptIsAsExactAsTheLiveTextItKeeps(t *testing.T) {
	for name, tc := range map[string]struct {
		live string // the live transcript's timing
		kept bool   // the pass keeps the live text
		want string
		text string
	}{
		"exact, kept":              {"exact", true, "exact", "live text"},
		"estimated, kept":          {"spread", true, "spread", "live text"},
		"of a turn, kept":          {"turn", true, "spread", "live text"},
		"from before it was noted": {"", true, "spread", "live text"},
		"estimated, replaced":      {"spread", false, "exact", "paid text"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newFinalRig(t, 10, time.Hour, [2]float64{0, 10})
			rig.docs.hub = docwriter.HubTranscript{Rev: 1, Pass: docwriter.HubPassLive, Timing: tc.live,
				Segments: []docwriter.HubSegment{{Start: 1, End: 2, Text: "live text", Source: "hub"}}}
			rig.replay.script = func(int) replayEnd { return replayEnd{kept: tc.kept} }
			rig.look(t)
			if text := rig.docs.finalText(); len(text) != 1 || text[0].Text != tc.text {
				t.Fatalf("final transcript = %+v, want %q", text, tc.text)
			}
			if got := rig.docs.hub.Timing; got != tc.want || rig.docs.hub.Pass != docwriter.HubPassFinal {
				t.Fatalf("its times are %q, want %q", got, tc.want)
			}
		})
	}
}

// A meeting bot's recording without any audio has the platform's captions for its transcript: the pass ends final, and
// no gap is left to upload. A phone's text stands in for a hub that failed it, so its recording still ends failed, and
// so does a bot's that has no words, or audio the pass made nothing of.
func TestABotMeetingWithOnlyCaptionsEndsFinal(t *testing.T) {
	said := []docwriter.Segment{{Start: 1, End: 5, Text: "We agreed to ship the fix today."}}
	for name, tc := range map[string]struct {
		device  string
		capture string
		record  []docwriter.Segment
		held    [][2]float64
		want    string
	}{
		"captions":                      {device: "lark", record: said, want: "final"},
		"captions of a marked capture":  {device: "phone", capture: `{"kind":"lark"}`, record: said, want: "final"},
		"a phone's text":                {device: "phone", record: said, want: "failed"},
		"no words":                      {device: "lark", record: []docwriter.Segment{{Start: 1, End: 5, Text: "  "}}, want: "failed"},
		"only what Persona said":        {device: "lark", record: []docwriter.Segment{{Start: 1, End: 5, Text: "Sure.", Echo: true}}, want: "failed"},
		"audio the pass heard no words": {device: "lark", record: said, held: [][2]float64{{0, 900}}, want: "failed"},
	} {
		t.Run(name, func(t *testing.T) {
			rig := newFinalRig(t, 900, time.Minute, tc.held...)
			gap := [][2]float64{{0, 900}}
			rig.docs.meta.Device, rig.docs.record, rig.docs.tr.Gaps = tc.device, tc.record, gap
			if tc.capture != "" {
				rig.docs.capture = json.RawMessage(tc.capture)
			}
			rig.replay.script = func(int) replayEnd { return replayEnd{silent: true} }
			rig.look(t)
			tr := rig.docs.transcription()
			if tr.State != tc.want || tr.FinalAt.IsZero() {
				t.Fatalf("state = %q at %v, want %q", tr.State, tr.FinalAt, tc.want)
			}
			if tc.want == "failed" {
				if !slices.Equal(tr.Gaps, gap) {
					t.Fatalf("gaps = %v, want %v left", tr.Gaps, gap)
				}
			} else if len(tr.Gaps) != 0 || len(rig.replay.paid()) != 0 {
				t.Fatalf("gaps %v and jobs at %v, want none", tr.Gaps, rig.replay.paid())
			}
		})
	}
}

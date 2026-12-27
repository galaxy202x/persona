package summarywriter

import (
	"reflect"
	"testing"
	"time"

	minutesalgo "github.com/nwverse/persona-extensions/extensions/recording/internal/recording/minutesalgo"
)

// The text is written from the stored minutes, so everything the text says has to come back from them.
func TestStoredMinutesKeepAllTheTextSays(t *testing.T) {
	span, decision := minutesalgo.Span{30, 60}, 0
	over := map[minutesalgo.SpeakerID]float64{"s1": 20, "s2": 10}
	made := &minutesalgo.Minutes{
		Title: "Cap", When: "2026-11-10 14:00–14:02", Where: "Room", Attendees: []string{"Ada", "Bo"}, Language: "en",
		Start: time.Date(2026, 11, 10, 14, 0, 0, 0, time.UTC), End: time.Date(2026, 11, 10, 14, 2, 0, 0, time.UTC),
		Points:    []minutesalgo.BuiltPoint{{Text: "Point", At: 1, Photo: 2, Artifact: 3, Who: "Ada"}},
		Decisions: []minutesalgo.BuiltPoint{{Text: "Decision", At: 4, Photo: 5, Artifact: 6}},
		Actions:   []minutesalgo.BuiltAction{{ID: "a1", Who: "Bo", What: "Do", By: "Friday", DueDate: "2026-11-13", At: 7, Photo: 8, Artifact: 9}},
		Open:      []minutesalgo.BuiltItem{{Text: "Open", At: 10, Photo: 11, Artifact: 12}},
		Overview: &minutesalgo.Overview{Headline: "Headline",
			Conclusions: []minutesalgo.CardConclusion{{Text: "Conclusion", Strong: []string{"Con"}, At: 13, Photo: 14, Artifact: 15}},
			Groups: []minutesalgo.CardGroup{{Title: "Group", Topics: []minutesalgo.CardTopic{{Title: "Topic", Icon: "risk",
				Bullets: []minutesalgo.CardBullet{{Text: "Bullet", Strong: []string{"Bul"}, At: 16, Photo: 17, Artifact: 18, Who: "Ada", Decision: true}}}}}}},
		Debates: []minutesalgo.StoredDebate{{Question: "Which?", Topic: "Topic", Status: minutesalgo.DebateSettled, At: 19,
			Positions: []minutesalgo.StoredPosition{{Stance: "This", At: 30, Span: &span, Est: true, Over: over, SaidBy: "s1", Speaker: "s1", SpeakerUnsure: true, Who: "Ada",
				Also: []minutesalgo.StoredAlso{{At: 30, Span: &span, Est: true, Over: over, SaidBy: "s2", Speaker: "s2", SpeakerUnsure: true}}}},
			Outcome: &minutesalgo.StoredOutcome{Text: "That", At: 20, Decision: &decision}}},
		References: []minutesalgo.MinutesReference{{N: 1, Kind: minutesalgo.ArtifactLink, Title: "Link", URL: "https://example.com", Sharer: "Bo", At: 21, Cited: true, HasImage: true, UnreadableReason: "No access"}},
		Partial:    true, MaterialsTruncated: true, Markdown: "# Cap",
	}
	for i := range reflect.TypeFor[minutesalgo.Minutes]().NumField() {
		if field := reflect.TypeFor[minutesalgo.Minutes]().Field(i); field.Name != "ModelTitle" && reflect.ValueOf(*made).Field(i).IsZero() {
			t.Errorf("the example has no %s", field.Name) // ModelTitle is the recording's, not in the text
		}
	}
	if got := toAlgoMinutes(toMinutesDoc(made, 1, 1, made.End, "en")); !reflect.DeepEqual(got, made) {
		t.Errorf("came back as\n%+v\nwant\n%+v", got, made)
	}
}

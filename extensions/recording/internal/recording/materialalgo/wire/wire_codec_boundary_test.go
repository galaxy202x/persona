package wire

import (
	"bytes"
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func matEqual[T any](t *testing.T, got, want T, label string) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s:\n got %#v\nwant %#v", label, got, want)
	}
}

func TestMaterialWireClosedSetValidators(t *testing.T) {
	mimes := map[MIME]bool{
		MIMEJPEG: true, MIMEPNG: true,
		"": false, "IMAGE/JPEG": false, "image/jpg": false, "image/webp": false, "image/jpeg ": false,
	}
	for m, want := range mimes {
		if got := m.Valid(); got != want {
			t.Errorf("MIME(%q).Valid() = %v, want %v", m, got, want)
		}
	}
	kinds := map[ArtifactKind]bool{
		ArtifactDoc: true, ArtifactImage: true, ArtifactFile: true, ArtifactLink: true,
		"": false, "DOC": false, "pdf": false, "doc ": false,
	}
	for k, want := range kinds {
		if got := k.Valid(); got != want {
			t.Errorf("ArtifactKind(%q).Valid() = %v, want %v", k, got, want)
		}
	}
	sources := map[ArtifactSource]bool{
		ArtifactSourceMagicShare: true, ArtifactSourceChat: true,
		"": false, "MAGIC_SHARE": false, "magic_share ": false, "manual": false,
	}
	for s, want := range sources {
		if got := s.Valid(); got != want {
			t.Errorf("ArtifactSource(%q).Valid() = %v, want %v", s, got, want)
		}
	}
}

func TestMaterialWireJSONRoundTrip(t *testing.T) {
	when := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
	values := []struct {
		name  string
		value any
	}{
		{"PhotoRef", PhotoRef{N: 1, ID: PhotoID("p1")}},
		{"Photo", Photo{N: 1, ID: "p1", At: 1.5, Mime: MIMEJPEG, Width: 10, Height: 20,
			Text: "t", Caption: "c", Note: "n", Cited: true, Forwarded: true, AddedAt: when}},
		{"StoredPhoto", StoredPhoto{N: 1, ID: "p1", At: 1.5, Mime: MIMEPNG, Width: 10, Height: 20,
			Text: "t", Caption: "c", Note: "n", Forwarded: true, Queued: true, AddedAt: when, Digest: "d"}},
		{"PhotoBook", PhotoBook{Next: 3, Rev: 7, Photos: []StoredPhoto{{N: 1, ID: "p1", AddedAt: when}},
			Deleted: []PhotoRef{{N: 2, ID: "p2"}}, Withdraw: []PhotoRef{{N: 3, ID: "p3"}}}},
		{"PhotoUpload", PhotoUpload{ID: "p1", At: 1.5, Mime: MIMEPNG, Data: []byte{1, 2, 3}, Width: 4, Height: 5,
			Text: "t", Caption: "c", Digest: "d"}},
		{"Artifact", Artifact{N: 1, ID: "a1", Kind: ArtifactDoc, Source: ArtifactSourceChat, At: 2.5,
			SharedAt: when, EndedAt: when.Add(time.Minute), Sharer: "Ann", ShareID: "s1", Title: "T", URL: "https://e/x",
			Content: "c", Caption: "cap", Note: "n", UnreadableReason: "r", HasImage: true, Mime: MIMEPNG,
			Width: 10, Height: 20, Cited: true, AddedAt: when, OwnerShared: true}},
		{"ArtifactUpsert", ArtifactUpsert{ID: "a1", Kind: ArtifactLink, Source: ArtifactSourceMagicShare, At: 2.5,
			SharedAt: when, EndedAt: when, Sharer: "Ann", ShareID: "s1", MessageID: "m1", ResourceKey: "k1",
			Title: "T", URL: "https://e/x", Content: "c", Caption: "cap", Note: "n", UnreadableReason: "r",
			ImageData: []byte{1, 2}, Mime: MIMEJPEG, Width: 3, Height: 4, UsedOwnerToken: true, OwnerShared: true}},
		{"StoredArtifact", StoredArtifact{N: 1, ID: "a1", Kind: ArtifactImage, Source: ArtifactSourceMagicShare, At: 2.5,
			SharedAt: when, EndedAt: when.Add(time.Minute), Sharer: "Ann", ShareID: "s1", MessageID: "m1", ResourceKey: "k1",
			Title: "T", URL: "https://e/x", Content: "c", Caption: "cap", Note: "n", UnreadableReason: "r",
			HasImage: true, Mime: MIMEJPEG, Width: 10, Height: 20, AddedAt: when, Version: 2,
			RoomQueued: true, RoomSentVersion: 1, LastRoomQueuedAt: when, RoomNotBefore: when.Add(time.Minute), OwnerShared: true}},
		{"ArtifactBook", ArtifactBook{Next: 2, Rev: 5, Artifacts: []StoredArtifact{{N: 1, ID: "a1", AddedAt: when}}}},
		{"ArtifactText", ArtifactText{N: 1, Kind: ArtifactFile, Source: ArtifactSourceChat, At: 1, Sharer: "Ann",
			Title: "T", URL: "u", Content: "c", Caption: "cap", Note: "n", UnreadableReason: "r", HasImage: true}},
		{"RoomArtifact", RoomArtifact{Artifact: Artifact{N: 1, ID: "a1", Kind: ArtifactDoc, AddedAt: when},
			Version: 2, Updated: true, NotBefore: when.Add(time.Minute)}},
		{"Minutes", Minutes{Points: []Point{{Text: "p", At: 1, Photo: 2, Artifact: 3, Who: "Ann"}},
			Decisions: []Point{{Text: "d", At: 2}}, Actions: []Action{{ID: "a1", Who: "Ann", What: "w", By: "b", DueDate: "d", At: 3, Photo: 1, Artifact: 2, TodoID: "t1"}},
			Open: []Item{{Text: "o", At: 4, Photo: 1, Artifact: 2}}}},
		{"Append", Append{Base: 1, Revision: 2, From: func() *int { v := 3; return &v }(), Segments: []Segment{{Start: 0, End: 1, Text: "t", N: 1, Echo: true}},
			Duration: func() *float64 { v := 1.5; return &v }(), Bookmarks: &[]TranscriptBookmark{{At: 0.5, Label: "mark"}},
			Coverage: &Coverage{To: 1, Gaps: []Gap{{From: 0, To: 0.5, Reason: "paused"}}}}},
		{"AudioChunk", AudioChunk{From: 1024, N: 512}},
		{"DayAudioMeta", DayAudioMeta{Until: when, UploadComplete: true, SealedAt: when.Add(time.Minute)}},
		{"DayAudioSealResult", DayAudioSealResult{Held: [][2]float64{{0, 1}, {2, 3}}, Meta: DayAudioMeta{UploadComplete: true}, Changed: true}},
		{"TranscriptSegment", TranscriptSegment{Start: 0.5, Text: "t", Echo: true}},
		{"TranscriptBookmark", TranscriptBookmark{At: 0.5, Label: "mark"}},
		{"TranscriptInput", TranscriptInput{Title: "T", AITitle: "A", StartedAt: when,
			Segments: []TranscriptSegment{{Start: 0, Text: "x"}}, Bookmarks: []TranscriptBookmark{{At: 1, Label: "b"}}}},
		{"Coverage", Coverage{To: 3, Gaps: []Gap{{From: 1, To: 2, Reason: "lost"}}}},
		{"Gap", Gap{From: 1, To: 2, Reason: "paused"}},
		{"Segment", Segment{Start: 0, End: 1, Text: "t", N: 1, Echo: true}},
		{"SpokenSpan", SpokenSpan{Start: 0, End: 1, Text: "t"}},
		{"Calendar", Calendar{Title: "C", Attendees: []string{"Ann"}, Location: "R"}},
		{"Capture", Capture{Participants: []string{"Ann"}, Kind: "lark", MeetingID: "m1", MeetingNo: "n1",
			BotOpenID: "b1", PageToken: "p1", CardMessageID: "c1", CardChatID: "c2", Owner: "o1",
			JoinedAt: when, OwnerAskedAt: when.Add(time.Minute)}},
		{"Upload", Upload{Revision: 2, StartedAt: when, Device: "d", Kind: "day",
			Segments: []Segment{{Start: 0, End: 1, Text: "t"}}, Bookmarks: []TranscriptBookmark{{At: 0, Label: "b"}},
			Spoken: []SpokenSpan{{Start: 0, End: 1, Text: "s"}}, Title: "T", Language: "en",
			Calendar: &Calendar{Title: "C"}, Capture: &Capture{Kind: "lark"},
			Day: "2026-06-07", TZ: "UTC", Part: 1, Coverage: &Coverage{To: 2}, Next: 3, DayFull: true}},
		{"RecordingSegment", RecordingSegment{Start: 0.5, End: 1.5, Text: "t", N: 2, Source: "hub", Echo: true,
			Speaker: "s2", SpeakerUnsure: true}},
		{"RecordingBookmark", RecordingBookmark{At: 0.5, Label: "mark"}},
		{"RecordingCalendar", RecordingCalendar{Title: "C", Attendees: []string{"Ann"}, Location: "R"}},
		{"RecordingCoverage", RecordingCoverage{To: 3, Gaps: []RecordingGap{{From: 1, To: 2, Reason: "paused"}}}},
		{"RecordingGap", RecordingGap{From: 1, To: 2, Reason: "paused"}},
		{"MeetingRef", MeetingRef{Kind: "meetings", ID: "m1", Name: "M"}},
		{"CalendarEntry", CalendarEntry{Kind: "events", ID: "e1", Title: "E", At: when, EndAt: when.Add(time.Hour), Folded: true}},
		{"SessionRef", SessionRef{MachineID: "m1", SessionID: "s1"}},
		{"RecapTarget", RecapTarget{N: 1, Reason: "evening", Base: 2, Revision: 3, To: 4, At: when,
			Fails: 1, Timeouts: 2, RetryAt: when.Add(time.Minute), Silent: true}},
		{"RecapTodo", RecapTodo{Task: "k", At: 1.5, Todo: "t1"}},
		{"RecordingWriter", RecordingWriter{KeySum: "k", By: "b", Sum: "s", At: when}},
		{"Provenance", Provenance{By: "b", At: when, Evidence: []Evidence{{Chat: "c", Day: "2026-06-07", N: 1, Note: "n"}}}},
		{"Evidence", Evidence{Chat: "c", Day: "2026-06-07", N: 1, Note: "n"}},
		{"Tagging", Tagging{Importance: "high", Relevance: 3, Tags: []string{"t1"}, SensitiveCategories: []string{"s"},
			Locked: true, TaggedAt: when, Pinned: "p", LockedFields: []string{"f"},
			Provenance: map[string]Provenance{"f": {By: "b", At: when}},
			Excluded:   map[string][]string{"f": {"x"}}}},
	}
	for _, tc := range values {
		t.Run(tc.name, func(t *testing.T) {
			first, err := json.Marshal(tc.value)
			if err != nil {
				t.Fatalf("marshal: %v", err)
			}
			decoded := reflect.New(reflect.TypeOf(tc.value)).Interface()
			if err := json.Unmarshal(first, decoded); err != nil {
				t.Fatalf("unmarshal %s: %v", first, err)
			}
			second, err := json.Marshal(decoded)
			if err != nil {
				t.Fatalf("re-marshal: %v", err)
			}
			if !bytes.Equal(first, second) {
				t.Fatalf("round trip changed JSON:\n first %s\nsecond %s", first, second)
			}
		})
	}
}

func TestMaterialWireJSONTagsAndOmitRules(t *testing.T) {
	// Exact persisted keys of the small on-disk contracts.
	raw, err := json.Marshal(AudioChunk{From: 10, N: 20})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"from":10,"samples":20}` {
		t.Errorf("AudioChunk JSON = %s", raw)
	}
	raw, err = json.Marshal(DayAudioMeta{UploadComplete: true})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"upload_complete":true}` {
		t.Errorf("zero DayAudioMeta should omit zero times: %s", raw)
	}
	raw, err = json.Marshal(RecordingSegment{Start: 0, End: 1, Text: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `{"start":0,"end":1,"text":"t"}` {
		t.Errorf("zero RecordingSegment should omit optional fields: %s", raw)
	}
	raw, err = json.Marshal(Photo{N: 1, ID: "p1", Mime: MIMEJPEG, AddedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"n":1`, `"id":"p1"`, `"at":0`, `"mime":"image/jpeg"`, `"cited":false`, `"forwarded":false`, `"added_at":"2026-01-01T00:00:00Z"`} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("Photo JSON missing %s: %s", want, raw)
		}
	}
	if strings.Contains(string(raw), `"text"`) || strings.Contains(string(raw), `"caption"`) || strings.Contains(string(raw), `"note"`) {
		t.Errorf("empty optional Photo text fields should be omitted: %s", raw)
	}

	// OwnerShared is json:"-": never serialized and never decoded.
	art := Artifact{N: 1, ID: "a1", OwnerShared: true, AddedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}
	raw, err = json.Marshal(art)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "OwnerShared") || strings.Contains(string(raw), "owner_shared") {
		t.Errorf("OwnerShared must not serialize: %s", raw)
	}
	var decodedArt Artifact
	if err := json.Unmarshal([]byte(`{"n":1,"id":"a1","owner_shared":true,"OwnerShared":true}`), &decodedArt); err != nil {
		t.Fatal(err)
	}
	if decodedArt.OwnerShared {
		t.Error("OwnerShared must stay false after decoding")
	}

	// StoredArtifact carries owner_shared as an explicit tag; Artifact does not.
	stored := StoredArtifact{N: 1, ID: "a1", OwnerShared: true}
	raw, err = json.Marshal(stored)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"owner_shared":true`) {
		t.Errorf("StoredArtifact should persist owner_shared: %s", raw)
	}

	// PhotoBook and StoredArtifact omitempty fields disappear when zero.
	raw, err = json.Marshal(PhotoBook{Next: 1, Photos: []StoredPhoto{{N: 1, ID: "p1"}}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"deleted"`) || strings.Contains(string(raw), `"withdraw"`) {
		t.Errorf("empty deleted/withdraw should be omitted: %s", raw)
	}
	raw, err = json.Marshal(CalendarEntry{Kind: "events", ID: "e1", Title: "E", At: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"end_at"`) || strings.Contains(string(raw), `"folded"`) {
		t.Errorf("zero end_at/folded should be omitted: %s", raw)
	}

	// Tagging omits empty optional fields and maps; relevance stays required.
	raw, err = json.Marshal(Tagging{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"relevance":0`) {
		t.Errorf("zero Tagging should keep relevance: %s", raw)
	}
	for _, key := range []string{`"importance"`, `"tags"`, `"sensitive_categories"`, `"locked"`, `"pinned"`, `"locked_fields"`, `"provenance"`, `"excluded"`} {
		if strings.Contains(string(raw), key) {
			t.Errorf("zero Tagging should omit %s: %s", key, raw)
		}
	}
}

func TestMaterialWireRecordingMetaRoundTrip(t *testing.T) {
	when := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
	rec := Recording{
		ID: "r1", Name: "Meeting", Title: "T", Revision: 4, StartedAt: when, EndedAt: when.Add(time.Hour),
		Duration: 3600, Language: "en", Device: "phone",
		Bookmarks: []RecordingBookmark{{At: 10, Label: "mark"}},
		Complete:  true, Segments: 2, Chars: 100, Projects: []string{"proj"}, OneLine: "one",
		Renamed: "R", RenamedAt: when, AITitle: "A", AITitleFrom: "summary", LiveTitles: 2,
		LiveTitleAt: when, LiveTitleChars: 12, SummarizedRev: 1, SummarizedFinal: true, Updated: when,
		Kind: "meeting", Calendar: &RecordingCalendar{Title: "C", Attendees: []string{"Ann"}, Location: "R"},
		Attendance: "owner", AttendingSession: &SessionRef{MachineID: "m1", SessionID: "s1"},
		Meeting: &MeetingRef{Kind: "meetings", ID: "m1", Name: "M"}, ImportedMeeting: &MeetingRef{Kind: "events", ID: "e1", Name: "E"},
		Items: []string{"i1"}, MatchedRev: 2, MatchVersion: 1, MinutesState: "ready", MinutesAsked: true,
		MinutesRev: 3, MinutesVersion: 2, MinutesFails: 1, MinutesFailRev: 2, MinutesFailReason: "r",
		MinutesTimeouts: 1, MinutesRetryAt: when, MinutesAsks: 1, MinutesQuiet: 1,
		TrimmedAt: when, StoppedAt: when, Day: "2026-06-07", TZ: "UTC", Part: 1,
		Coverage: &RecordingCoverage{To: 100, Gaps: []RecordingGap{{From: 10, To: 20, Reason: "paused"}}},
		Next:     5, Base: 6, TextRev: 7, RecapState: "final", RecapFinal: true, RecapFinalAt: when,
		RecapRev: 8, RecapText: 9, RecapVersion: 2, RecapDue: &RecapTarget{N: 1, Reason: "evening", Base: 2, Revision: 3, To: 4, At: when},
		RecapTargets: 1, RecapAsks: 2, RecapEvening: "2026-06-07", RecapComplete: true, RecapCutoff: true,
		RecapNotedText: 10, RecapWait: true, RecapPush: true, RecapPushed: true, RecapPushSince: when,
		RecapPushTries: 1, RecapPushAt: when, RecapPushTook: []string{"a", "b"}, RecapPushFailed: true,
		RecapTodos: []RecapTodo{{Task: "k", At: 1, Todo: "t1"}},
		Writer:     &RecordingWriter{KeySum: "k", By: "b", Sum: "s", At: when},
		Tagging: Tagging{Importance: "high", Relevance: 3, Tags: []string{"t1"}, SensitiveCategories: []string{"s"},
			Locked: true, TaggedAt: when, Pinned: "p", LockedFields: []string{"f"},
			Provenance: map[string]Provenance{"f": {By: "b", At: when}},
			Excluded:   map[string][]string{"f": {"x"}}},
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	// Embedded Tagging flattens to top-level keys; no nested "Tagging" object.
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(raw, &obj); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"id", "started_at", "relevance", "tags", "provenance", "excluded", "recap_due", "writer", "calendar", "coverage"} {
		if _, ok := obj[key]; !ok {
			t.Errorf("Recording JSON missing top-level key %q", key)
		}
	}
	if _, ok := obj["Tagging"]; ok {
		t.Errorf("embedded Tagging must be flattened, got %s", raw)
	}
	var back Recording
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	matEqual(t, back, rec, "Recording meta round trip")
	if !back.Stopped() || !back.Trimmed() {
		t.Errorf("Stopped/Trimmed should be true after round trip: %v %v", back.Stopped(), back.Trimmed())
	}

	// Zero times are omitted and leave Stopped/Trimmed false.
	open := Recording{ID: "r2", Name: "Open", StartedAt: when, Updated: when}
	raw, err = json.Marshal(open)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), `"ended_at"`) || strings.Contains(string(raw), `"stopped_at"`) || strings.Contains(string(raw), `"trimmed_at"`) {
		t.Errorf("zero times should be omitted: %s", raw)
	}
	var openBack Recording
	if err := json.Unmarshal(raw, &openBack); err != nil {
		t.Fatal(err)
	}
	if openBack.Stopped() || openBack.Trimmed() {
		t.Error("zero stopped_at/trimmed_at must report not stopped/trimmed")
	}
}

func TestMaterialWireJSONBoundaryValues(t *testing.T) {
	// Multi-byte UTF-8 and control characters survive intact.
	text := "共享材料 café 📝 \x00 \r\n\t\"\\"
	var photo Photo
	raw, err := json.Marshal(Photo{N: 1, ID: "p1", At: 1.25, Mime: MIMEPNG, Text: text, Caption: text, Note: text})
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &photo); err != nil {
		t.Fatal(err)
	}
	if photo.Text != text || photo.Caption != text || photo.Note != text || photo.At != 1.25 {
		t.Errorf("text/float round trip lost data: %+v", photo)
	}

	// Unknown enum values survive decoding unchanged and stay invalid.
	var artifact StoredArtifact
	if err := json.Unmarshal([]byte(`{"n":1,"id":"a1","kind":"video","source":"manual","extra_field":{"x":1}}`), &artifact); err != nil {
		t.Fatal(err)
	}
	if artifact.Kind.Valid() || artifact.Source.Valid() {
		t.Errorf("unknown artifact enums must stay invalid: %q %q", artifact.Kind, artifact.Source)
	}
	if artifact.Title != "" || artifact.Version != 0 || artifact.HasImage {
		t.Errorf("missing fields should decode to zero values: %+v", artifact)
	}

	var photoUnknown MIME
	if err := json.Unmarshal([]byte(`"image/webp"`), &photoUnknown); err != nil {
		t.Fatal(err)
	}
	if photoUnknown.Valid() || string(photoUnknown) != "image/webp" {
		t.Errorf("unknown MIME should decode verbatim and stay invalid: %q", photoUnknown)
	}

	// Invalid JSON types and truncated documents fail closed.
	bad := []struct {
		in  string
		out any
	}{
		{`{"n":"one"}`, new(Photo)},
		{`{"at":"soon"}`, new(StoredPhoto)},
		{`{"from":"start"}`, new(AudioChunk)},
		{`{"held":"span"}`, new(DayAudioSealResult)},
		{`{"photos":{"n":1}}`, new(PhotoBook)},
		{`{"started_at":"not-a-time"}`, new(Recording)},
		{`{"revision":`, new(Recording)},
		{`not json`, new(Recording)},
		{`{"id":"r1"} extra`, new(Recording)},
	}
	for _, tc := range bad {
		if err := json.Unmarshal([]byte(tc.in), tc.out); err == nil {
			t.Errorf("Unmarshal(%s) into %T succeeded, want error", tc.in, tc.out)
		}
	}

	// nil and empty slices marshal distinctly and round-trip faithfully.
	rawNil, err := json.Marshal(PhotoBook{Photos: nil})
	if err != nil {
		t.Fatal(err)
	}
	rawEmpty, err := json.Marshal(PhotoBook{Photos: []StoredPhoto{}})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(rawNil), `"photos":null`) || !strings.Contains(string(rawEmpty), `"photos":[]`) {
		t.Errorf("nil/empty marshal wrong: %s / %s", rawNil, rawEmpty)
	}
	var backNil, backEmpty PhotoBook
	if err := json.Unmarshal(rawNil, &backNil); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(rawEmpty, &backEmpty); err != nil {
		t.Fatal(err)
	}
	if backNil.Photos != nil || backEmpty.Photos == nil || len(backEmpty.Photos) != 0 {
		t.Errorf("nil/empty decode wrong: %#v / %#v", backNil.Photos, backEmpty.Photos)
	}

	// A large slice survives without truncation or reordering.
	big := make([]StoredPhoto, 2000)
	for i := range big {
		big[i] = StoredPhoto{N: i, ID: PhotoID("p"), At: float64(i), Mime: MIMEJPEG, AddedAt: time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)}
	}
	raw, err = json.Marshal(big)
	if err != nil {
		t.Fatal(err)
	}
	var decoded []StoredPhoto
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatal(err)
	}
	matEqual(t, decoded, big, "large stored photo slice")
}

func TestMaterialWireAppendErrors(t *testing.T) {
	base := BaseChangedError{Base: 4, Next: 9}
	if !errors.Is(base, ErrBaseChanged) || !errors.Is(&base, ErrBaseChanged) {
		t.Error("BaseChangedError must unwrap to ErrBaseChanged")
	}
	if !strings.Contains(base.Error(), "base 4") || !strings.Contains(base.Error(), "next 9") {
		t.Errorf("BaseChangedError message = %q", base.Error())
	}
	gap := SegmentsGapError{Next: 7}
	if !errors.Is(gap, ErrSegmentsGap) || !strings.Contains(gap.Error(), "send from 7") {
		t.Errorf("SegmentsGapError = %v", gap)
	}
	full := DayFullError{Next: 11}
	if !errors.Is(full, ErrDayFull) || !strings.Contains(full.Error(), "next 11") {
		t.Errorf("DayFullError = %v", full)
	}
	if errors.Is(base, ErrSegmentsGap) || errors.Is(gap, ErrDayFull) || errors.Is(full, ErrBaseChanged) {
		t.Error("append sentinels must stay distinct")
	}
}

func TestMaterialWireConcurrentCodecRace(t *testing.T) {
	when := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
	book := PhotoBook{Next: 2, Rev: 3, Photos: []StoredPhoto{{N: 1, ID: "p1", At: 1, Mime: MIMEJPEG, AddedAt: when, Digest: "d"}}}
	encoded, err := json.Marshal(book)
	if err != nil {
		t.Fatal(err)
	}
	rec := Recording{ID: "r1", Name: "并发", StartedAt: when, Updated: when, Revision: 1, Tagging: Tagging{Relevance: 1}}
	recRaw, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}

	var once sync.Once
	start := make(chan struct{})
	release := func() { once.Do(func() { close(start) }) }
	t.Cleanup(release)

	const workers = 16
	errs := make(chan error, workers)
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for n := 0; n < 20; n++ {
				out, err := json.Marshal(book)
				if err != nil {
					errs <- err
					return
				}
				if !bytes.Equal(out, encoded) {
					errs <- errMatMismatch("book marshal changed")
					return
				}
				var backBook PhotoBook
				if err := json.Unmarshal(encoded, &backBook); err != nil {
					errs <- err
					return
				}
				if !reflect.DeepEqual(backBook, book) {
					errs <- errMatMismatch("book decode changed")
					return
				}
				out, err = json.Marshal(rec)
				if err != nil {
					errs <- err
					return
				}
				if !bytes.Equal(out, recRaw) {
					errs <- errMatMismatch("recording marshal changed")
					return
				}
				var backRec Recording
				if err := json.Unmarshal(recRaw, &backRec); err != nil {
					errs <- err
					return
				}
				if !reflect.DeepEqual(backRec, rec) {
					errs <- errMatMismatch("recording decode changed")
					return
				}
			}
		}()
	}
	release()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatal(err)
	}
}

type errMatMismatch string

func (e errMatMismatch) Error() string { return string(e) }

package docwriter

import (
	"context"
	"maps"
	"slices"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// speakersNow is what a recording says of its speakers at one moment: the owner's list, and the timeline while the
// transcript is kept. It tells who holds a position of the minutes.
type speakersNow struct {
	possible bool // the recording has a timeline, or one may still come
	reliable bool
	people   []SpeakerPerson
	timeline bool
	ids      []SpeakerID
	spans    map[SpeakerID][]spSpan
	covered  []spSpan
}

// Speakers is the exported alias of the speakers at one moment.
type Speakers = speakersNow

func newSpeakers(supported bool, block *MeetingSpeakers, turns *SpeakerTurnsFile) *Speakers {
	sp := &speakersNow{possible: supported && (block == nil || block.State != SpeakerStateCleared)}
	if block != nil {
		sp.reliable, sp.people = block.reliable(), block.People
	}
	if turns != nil {
		sp.timeline, sp.covered = true, coveredSpSpans(turns.Covered)
		sp.ids, sp.spans = spTurnsIndex(turns.Turns)
	}
	return sp
}

// Possible reports whether the recording has or can still get a timeline: not once the owner deleted its speakers.
func (sp *speakersNow) Possible() bool { return sp.possible }

// Heard is how many seconds of the line from start to end each original speaker talks in, none in a hole of the
// timeline. ok is false when there is no timeline to say it (the transcript expired).
func (sp *speakersNow) Heard(start, end float64) (over map[SpeakerID]float64, ok bool) {
	if !sp.timeline {
		return nil, false
	}
	if lineInSpHole(spSpan{start, end}, sp.covered) {
		return nil, true
	}
	for _, o := range spOverlapLine(sp.ids, sp.spans, spSegment{Start: start, End: end}) {
		if over == nil {
			over = map[SpeakerID]float64{}
		}
		over[o.Speaker] = o.Seconds
	}
	return over, true
}

// Holder is the speaker of a line with those seconds, as the owner merged them; "" when nobody can be told.
func (sp *speakersNow) Holder(over map[SpeakerID]float64) (id SpeakerID, unsure bool) {
	if !sp.reliable {
		return "", false
	}
	var heard []spHeard
	for _, id := range slices.SortedFunc(maps.Keys(over), compareSpeakerID) {
		heard = append(heard, spHeard{id, over[id]})
	}
	label := spAlignOverlap(heard, sp.people, speakerQualityOk)
	return label.Speaker, label.Unsure
}

// Merged is the speaker the owner merged id into, or id.
func (sp *speakersNow) Merged(id SpeakerID) SpeakerID { return spCanonicalID(sp.people, id) }

// Name is the name the owner gave id, if any.
func (sp *speakersNow) Name(id SpeakerID) string {
	if i := spIndexPerson(sp.people, id); i >= 0 {
		return sp.people[i].Name
	}
	return ""
}

// reliable: the timeline is there and good enough to say who spoke. A block without a quality counts as ok.
func (b *meetingSpeakers) reliable() bool {
	return b.State == SpeakerStateReady && b.effectiveQuality() == speakerQualityOk
}

func (b *meetingSpeakers) effectiveQuality() string {
	if b.Quality == "" {
		return speakerQualityOk
	}
	return b.Quality
}

// LabelSpeakers sets who said each line of segs, recording id's text of record
// as ReadRecord gave it with timing, by its stored speaker timeline. A line
// whose time says nothing keeps no speaker, and an unsure one says so. Without a
// timeline that can be relied on segs are left as they are.
func (s *Service) LabelSpeakers(ctx context.Context, id string, segs []Segment, timing string) error {
	did, err := domainID(id)
	if err != nil {
		return ErrNotFound
	}
	rec, err := s.readRecord(ctx, did)
	if err != nil || !rec.hubTranscribed() {
		return err
	}
	block, err := rec.speakersBlock()
	if err != nil || block == nil || !block.reliable() {
		return err
	}
	turns, err := s.readSpeakerTurns(ctx, did)
	if err != nil || turns == nil {
		return err
	}
	lines := make([]spSegment, len(segs))
	for i, sg := range segs {
		lines[i] = spSegment{Start: sg.Start, End: sg.End, Text: sg.Text, Source: sg.Source, Echo: sg.Echo}
	}
	for i, label := range spAlignSegments(lines, turns.Turns, turns.Covered, effectiveTiming(timing), block.People, speakerQualityOk) {
		segs[i].Speaker, segs[i].SpeakerUnsure = label.Speaker, label.Unsure
	}
	return nil
}

// SpeakersForMinutes reads recording id's speakers for a save of its minutes. unchanged goes into that save: it changes
// nothing, and has the save refused when the speakers changed since they were read.
func (s *Service) SpeakersForMinutes(ctx context.Context, id kbdoc.DomainID) (sp *Speakers, unchanged []kbdoc.DocPart, err error) {
	rec, err := s.readRecord(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	if !rec.speakerSupported() {
		return newSpeakers(false, nil, nil), nil, nil
	}
	block, err := rec.speakersBlock()
	if err != nil {
		return nil, nil, err
	}
	var turns *SpeakerTurnsFile
	if block != nil {
		if turns, err = s.readSpeakerTurns(ctx, id); err != nil {
			return nil, nil, err
		}
	}
	if rec.hasMeet {
		unchanged = rec.meetingCommit(id).Docs
	}
	return newSpeakers(true, block, turns), unchanged, nil
}

// MinutesUpdate gives recording id's minutes.json with who holds each position as the speakers sp have it, about to be
// stored; nil when the minutes stay as they are.
type MinutesUpdate func(ctx context.Context, id kbdoc.DomainID, sp *Speakers) ([]byte, error)

// WithMinutesUpdate sets what a change of a recording's speakers does to its minutes.
func WithMinutesUpdate(update MinutesUpdate) Option {
	return func(s *Service) { s.updateMinutes = update }
}

// addMinutes puts the minutes as the speakers of rec's meeting.json now have them into commit, the save of those
// speakers. meta.json goes with them, as with every save of minutes: it moves the record's number, so that nobody saves
// over them what they read before.
func (s *Service) addMinutes(ctx context.Context, did kbdoc.DomainID, rec *rawMeeting, block *MeetingSpeakers, turns *SpeakerTurnsFile, commit *kbdoc.Commit) error {
	if s.updateMinutes == nil || rec.meta.Kind == KindDay {
		return nil
	}
	minutes, err := s.updateMinutes(ctx, did, newSpeakers(true, block, turns))
	if err != nil || minutes == nil {
		return err
	}
	meta, err := encodeMeta(rec.meta)
	if err != nil {
		return err
	}
	commit.Docs = append(commit.Docs, kbdoc.DocPart{Kind: kbdoc.DocMinutes, Content: minutes}, kbdoc.DocPart{Kind: kbdoc.DocMeta, Content: meta})
	return nil
}

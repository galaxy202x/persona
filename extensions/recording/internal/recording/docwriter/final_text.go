package docwriter

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/sdk/go/kbdoc"
)

// WithMinutesRemake sets what has the minutes in a record made again without a notice.
func WithMinutesRemake(remake func(*Meta)) Option {
	return func(s *Service) { s.remakeMinutes = remake }
}

// FinishTranscription ends recording id's final pass in one save: end sets the state, transcript.md (which search
// reads) and the character count follow the transcript of record, and with a final transcript the minutes are to be
// made again. A pass that has ended is left alone, so they are made again once; one that leaves no sentence of the hub's
// (a bot's meeting with only captions) changes none of the text they were made from, so they stay.
func (s *Service) FinishTranscription(ctx context.Context, id string, end func(*TranscriptionInfo)) error {
	did, err := domainID(id)
	if err != nil {
		return err
	}
	_, _, err = s.commitMeeting(ctx, did, "", func(rec *rawMeeting) (kbdoc.Commit, bool, error) {
		m := rec.meta
		if m.Trimmed() {
			return kbdoc.Commit{}, false, ErrTranscriptExpired
		}
		t, err := rec.transcription()
		if err != nil || !t.hub() || t.done() {
			return kbdoc.Commit{}, false, err
		}
		before, _ := json.Marshal(t)
		end(t)
		after, _ := json.Marshal(t)
		if err := putRaw(rec.meeting, "transcription", t); err != nil {
			return kbdoc.Commit{}, false, err
		}
		if transcriptionShownChanged(before, after) {
			if err := bumpMeetingRevs(rec.meeting, partTranscription); err != nil {
				return kbdoc.Commit{}, false, err
			}
		}
		device, err := s.loadSegments(ctx, did)
		if err != nil {
			return kbdoc.Commit{}, false, err
		}
		segs, _, err := s.recordText(ctx, id, true, device)
		if err != nil {
			return kbdoc.Commit{}, false, err
		}
		m.Chars = recordChars(segs)
		neverWritten := m.MinutesState == minutesFailed && m.MinutesVersion == 0
		heard := slices.ContainsFunc(segs, func(sg Segment) bool { return sg.Source == "hub" })
		if t.State == HubPassFinal && heard && s.remakeMinutes != nil && m.Complete && m.Chars > 0 && GetsMinutes(m) && !neverWritten {
			s.remakeMinutes(m)
		}
		metaRaw, err := encodeMeta(m)
		if err != nil {
			return kbdoc.Commit{}, false, err
		}
		commit := rec.meetingCommit(did)
		commit.Docs = append(commit.Docs,
			kbdoc.DocPart{Kind: kbdoc.DocMeta, Content: metaRaw},
			kbdoc.DocPart{Kind: kbdoc.DocTranscript, Content: []byte(renderTranscriptAt(m, segs, s.zoneFor(m)))})
		return commit, true, nil
	})
	return err
}

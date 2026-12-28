package feishu

import "testing"

func TestIsEndedMeetingStatusNegationAndCamelCaseContract(t *testing.T) {
	ended := []string{
		"3",
		"ended",
		"finished",
		"meeting_ended",
		"meetingEnded",
		"meeting_end",
		"end",
		"over",
		"closed",
		"meeting_over",
	}
	for _, status := range ended {
		if !IsEndedMeetingStatus(status) {
			t.Fatalf("IsEndedMeetingStatus(%q) = false, want true", status)
		}
	}
	liveOrNegated := []string{
		"",
		"2",
		"pending",
		"attending",
		"overtime",
		"ongoing",
		"in_meeting",
		"meeting_started",
		"not_ended",
		"not ended",
		"not_finished",
		"not finished yet",
		"unclosed",
	}
	for _, status := range liveOrNegated {
		if IsEndedMeetingStatus(status) {
			t.Fatalf("IsEndedMeetingStatus(%q) = true, want false", status)
		}
	}
}

package taskapp

import (
	"strconv"
	"time"
)

const parkedState = "parked"

// RestoreParkAfterSideTurn restores the park ended by this stretch and stamps its original review.
// A repeated judgment still clears the side-turn check without rewriting the ledger.
func RestoreParkAfterSideTurn(state *string, until, work, now time.Time, endedAt, restoredAt *time.Time, blocked bool) (changed, absorb bool) {
	if blocked || !now.Before(until) {
		return false, false
	}
	switch *state {
	case parkedState:
		return false, endedAt.IsZero() && !restoredAt.IsZero() && !restoredAt.Before(work)
	case "", "rework":
		if endedAt.IsZero() || endedAt.Before(work) {
			return false, false
		}
		*state, *endedAt, *restoredAt = parkedState, time.Time{}, now.UTC()
		return true, true
	default:
		return false, false
	}
}

// ActiveTimeOutsideParks discounts parked intervals from the current period of inactivity.
func ActiveTimeOutsideParks(since, now time.Time, reviews int, interval func(int) (time.Time, time.Time)) time.Duration {
	active, cursor := now.Sub(since), since
	for i := 0; i < reviews; i++ {
		start, end := interval(i)
		if start.IsZero() {
			continue
		}
		if end.After(now) {
			end = now
		}
		if cursor.After(start) {
			start = cursor
		}
		if end.After(start) {
			active -= end.Sub(start)
			cursor = end
		}
	}
	return active
}

// ParkReminderReceipt accepts the next reminder or the last one admitted to the durable relay.
func ParkReminderReceipt(key, parkKey string, told bool, resends int) (int, bool) {
	if !told {
		return 0, key == parkKey
	}
	if key == parkKey+"#resend="+strconv.Itoa(resends+1) {
		return resends + 1, true
	}
	if resends > 0 {
		parkKey += "#resend=" + strconv.Itoa(resends)
	}
	if key == parkKey {
		return resends, true
	}
	return 0, false
}

// ParkEvidenceContract summarizes the accepted field matrix for one evidence kind. It is appended to every validation
// failure so a supervisor can correct all fields in one retry instead of discovering mutual-exclusion rules one field
// at a time (#40662). It names fields only and never echoes submitted values.
func ParkEvidenceContract(kind string) string {
	switch kind {
	case "person_reply":
		return `evidence contract for kind "person_reply": waiting_on="someone_else"; required: target, wake, next_actor="external", contact{channel,url,sender,sent_at,request,status="sent"}; optional: reply or wake_on (mutually exclusive); forbidden: url, ready, pr_event, deploy_contains, watch, interaction_id; minimal evidence: {"kind":"person_reply","next_actor":"external","target":"...","wake":"...","contact":{"channel":"...","url":"https://...","sender":"...","sent_at":"<RFC3339>","request":"...","status":"sent"}}`
	case "merge_review":
		return `evidence contract for kind "merge_review": waiting_on="someone_else"; required: target, wake, next_actor="external", contact{channel,url,sender,sent_at,request,status="sent"}, ready=true, url (the ready PR/MR link); optional: pr_event="merged" for any PR/MR, or "terminal_or_review" only for a bare /merge_requests/<n> link (GitHub review/terminal events use external_event); "terminal" is external_event-only, wake_on; forbidden: deploy_contains, watch, reply, interaction_id; minimal evidence: {"kind":"merge_review","next_actor":"external","target":"...","wake":"...","ready":true,"url":"https://...","contact":{"channel":"...","url":"https://...","sender":"...","sent_at":"<RFC3339>","request":"...","status":"sent"}}`
	case "external_event":
		return `evidence contract for kind "external_event": waiting_on="external_event"; required: target, wake, next_actor="external", and one observable binding: url OR deploy_contains (deploy_contains is the sole binding: no url, pr_event or interaction_id alongside it); optional: pr_event="merged", "terminal" or "terminal_or_review" with the matching GitHub PR or bare /merge_requests/<n> url (other review hosts accept merged/terminal only; terminal_or_review on a GitHub PR belongs here), interaction_id for an existing pending owner request; forbidden: watch, reply, wake_on, contact, ready; minimal evidence: {"kind":"external_event","next_actor":"external","target":"...","wake":"...","url":"https://..."}`
	case "watch":
		return `evidence contract for kind "watch": waiting_on="external_event"; required: target, wake, next_actor="external", watch{machine,command,trigger}; trigger is exit_code, changed, match, match_any or match_regex; watch must be the sole external binding; forbidden: url, pr_event, deploy_contains, wake_on, reply, contact, ready, interaction_id; minimal evidence: {"kind":"watch","next_actor":"external","target":"...","wake":"...","watch":{"machine":"...","command":"...","trigger":"exit_code"}}`
	case "date":
		return `evidence contract for kind "date": waiting_on="date"; required: target, wake, next_actor="external" (or internal with the owner consent card), until as RFC 3339; optional: url as the date's source; forbidden: watch, pr_event, deploy_contains, contact, ready, reply, wake_on, interaction_id; minimal evidence: {"kind":"date","next_actor":"external","target":"...","wake":"..."} with until="<RFC3339>"`
	default:
		return `evidence.kind must be one of: person_reply (waiting_on="someone_else"), merge_review (waiting_on="someone_else"), external_event (waiting_on="external_event"), watch (waiting_on="external_event"), date (waiting_on="date")`
	}
}

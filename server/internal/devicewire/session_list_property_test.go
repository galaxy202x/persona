package devicewire_test

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// Whatever order, case, escaping or repetition a reply's members come in, the list is complete exactly when some
// member is "sessions", null included, and the last "incomplete" that says anything is not true.
func TestSessionsListReplyCompletenessProperty(t *testing.T) {
	type value struct {
		raw  string
		rows int
	}
	lists := []value{{"null", 0}, {"[]", 0}, {`[{"session_id":"a"}]`, 1}, {`[{"session_id":"a"},{"session_id":"b"}]`, 2}}
	rapid.Check(t, func(rt *rapid.T) {
		var members []string
		present, incomplete, rows := false, false, 0
		for range rapid.IntRange(0, 6).Draw(rt, "members") {
			switch rapid.IntRange(0, 2).Draw(rt, "kind") {
			case 0:
				key := rapid.SampledFrom([]string{`"sessions"`, `"\u0073essions"`, `"Sessions"`, `"SESSIONS"`}).Draw(rt, "key")
				v := rapid.SampledFrom(lists).Draw(rt, "list")
				members = append(members, key+":"+v.raw)
				present, rows = true, v.rows
			case 1:
				v := rapid.SampledFrom([]string{"true", "false", "null"}).Draw(rt, "incomplete")
				members = append(members, `"incomplete":`+v)
				if v != "null" { // null leaves a bool as it was
					incomplete = v == "true"
				}
			case 2: // members that only look like the list
				key := rapid.SampledFrom([]string{"session", "sessions_total", "sessions ", "future"}).Draw(rt, "other")
				v := rapid.SampledFrom([]string{"null", "[]", `{"sessions":[]}`, `"sessions"`}).Draw(rt, "value")
				members = append(members, `"`+key+`":`+v)
			}
		}
		raw := "{" + strings.Join(members, ",") + "}"
		var reply devicewire.SessionsListReply
		if err := json.Unmarshal([]byte(raw), &reply); err != nil {
			rt.Fatalf("%s: %v", raw, err)
		}
		if reply.SessionsPresent != present || reply.Complete() != (present && !incomplete) || len(reply.Sessions) != rows {
			rt.Fatalf("%s: present=%v complete=%v rows=%d, want %v %v %d",
				raw, reply.SessionsPresent, reply.Complete(), len(reply.Sessions), present, present && !incomplete, rows)
		}
	})
}

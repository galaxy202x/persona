package devices

import (
	"encoding/json"
	"strings"
	"testing"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/devicewire"
)

// sessions.changed is read by a scanner or by json.Unmarshal, sessions.list only by the latter. The same members must
// mean the same list, present and incomplete in both, whichever way the event was read.
func TestSessionsChangedReadsAsSessionsListProperty(t *testing.T) {
	d := newTestDevices(t)
	m := newMachine(d, MachineConfig{ID: "box", Name: "box", Kind: "ssh"})
	rapid.Check(t, func(rt *rapid.T) {
		pool := []string{
			`"sessions":null`, `"sessions":[]`, `"sessions":[{"session_id":"a","status":"idle"}]`, `"Sessions":null`, `"\u0073essions":[]`,
			`"incomplete":true`, `"incomplete":false`, `"incomplete":null`, `"future":{"sessions":[]}`,
		}
		members := rapid.SliceOfN(rapid.SampledFrom(pool), 0, 5).Draw(rt, "members")
		raw := []byte("{" + strings.Join(members, ",") + "}")
		var want devicewire.SessionsListReply
		if err := json.Unmarshal(raw, &want); err != nil {
			rt.Fatal(err)
		}
		list, _, incomplete, present, ok := m.decodeSessions(raw)
		if !ok || present != want.SessionsPresent || incomplete != want.Incomplete || len(list) != len(want.Sessions) {
			rt.Fatalf("%s: event ok=%v present=%v incomplete=%v rows=%d, reply present=%v incomplete=%v rows=%d",
				raw, ok, present, incomplete, len(list), want.SessionsPresent, want.Incomplete, len(want.Sessions))
		}
	})
}

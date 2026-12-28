package pushburst

import (
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
)

var recordingRe = lazyre.New(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// RecordingID is the recording id a manager's push names (assistantwire.Notification.RecordingID), lowercased, or "" when it is not
// a recording id (a UUID): the push carries it as it is and an app opens it.
func RecordingID(id string) string {
	id = strings.ToLower(strings.TrimSpace(id))
	if !recordingRe.MatchString(id) {
		return ""
	}
	return id
}

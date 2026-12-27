package nodeclient

import (
	"bytes"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// preflightWorkerReportArgs checks the argument shapes the node can verify without hub task
// state, before a report is spooled into the local outbox. The hub stays authoritative for
// criterion number bounds, observed PR heads, machine linkage and artifact paths.
func preflightWorkerReportArgs(args json.RawMessage) error {
	if len(bytes.TrimSpace(args)) == 0 {
		return nil
	}
	var object map[string]json.RawMessage
	if err := json.Unmarshal(args, &object); err == nil && object == nil {
		// JSON null: keep the historical direct-send path.
		return nil
	}
	if _, err := assistantwire.DecodeWorkerReport(args); err != nil {
		return assistantwire.FormatWorkerReportArgsError(err)
	}
	return nil
}

// preflightReportResult is a plain tool failure: nothing was stored in the outbox or sent,
// so the worker can correct the arguments and retry with a new report ID.
func preflightReportResult(err error) []byte {
	line, _ := json.Marshal(proto.TextResult("report_to_supervisor was not queued or sent: "+err.Error(), true))
	return line
}

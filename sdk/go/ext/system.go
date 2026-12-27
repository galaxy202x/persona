package ext

import (
	"context"
	"encoding/json"
	"regexp"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/wire"
)

// Places outside the app (docs/extensions/extensions.md "System-level placements"): widgets are ui contributions with placement widget (Page,
// drawn per family); shortcuts are the shortcuts extension point, answered here.

// Shortcut runs one shortcut: r.Values are its params' values (strings). Its result is a sentence Siri says or shows
// and, optionally, a view the hub holds to the large widget's subset.
type Shortcut func(ctx context.Context, r *ShortcutRequest) (*wire.ShortcutResult, error)

// ShortcutRequest is a shortcut.run, and the hub to call while running.
type ShortcutRequest struct {
	wire.ShortcutRunParams
	Hub *Hub
}

// Widget says whether r draws a widget (placement widget); Family is then which (small, medium, large,
// accessory_circular, accessory_rectangular, accessory_inline): draw less for the small ones, nothing to tap.
func (r *UIRequest) Widget() bool { return r != nil && r.Placement == wire.PlacementWidget }

// Family is the widget family r draws ("" when it is not a widget).
func (r *UIRequest) Family() string {
	if !r.Widget() {
		return ""
	}
	return r.Size
}

// quickOperationPattern is the public idempotency-key shape shared by every quick action.
var quickOperationPattern = regexp.MustCompile(`^[A-Za-z0-9._:-]{8,128}$`)

// validateQuickEnvelope rejects a malformed typed call at the SDK boundary. The Manager remains the authority on
// audience, sources, approval, tickets and the action's declared input bounds; this only keeps impossible shapes
// away from extension code.
func validateQuickEnvelope(q *wire.QuickRequest) error {
	switch q.Mode {
	case wire.QuickModeSnapshot:
		if q.OperationID != "" || q.Ticket != "" || q.OccurrenceRef != "" || q.Input != nil {
			return &Error{Code: "invalid", Message: "snapshot takes no operation, ticket, occurrence or input"}
		}
	case wire.QuickModePrepare, wire.QuickModeExecute, wire.QuickModeReceipt:
		if !quickOperationPattern.MatchString(string(q.OperationID)) {
			return &Error{Code: "invalid", Message: "quick operation id is invalid"}
		}
	default:
		return &Error{Code: "invalid", Message: "unknown quick mode"}
	}
	if q.Input != nil {
		values := 0
		if q.Input.OptionID != "" {
			values++
		}
		if q.Input.Integer != nil {
			values++
		}
		if q.Input.Text != "" {
			values++
		}
		if values > 1 || !utf8.ValidString(q.Input.Text) || len(q.Input.Text) > 8192 {
			return &Error{Code: "invalid", Message: "quick input must contain one valid value"}
		}
	}
	return nil
}

func (s *server) shortcut(ctx context.Context, method string, raw json.RawMessage) (any, error) {
	if method != "run" {
		return nil, UnknownMethod("shortcut." + method)
	}
	r := &ShortcutRequest{Hub: s.hub}
	if err := json.Unmarshal(raw, &r.ShortcutRunParams); err != nil {
		return nil, &Error{Code: "invalid", Message: err.Error()}
	}
	run, ok := s.prog.Shortcuts[r.Contribution]
	if !ok || run == nil {
		return nil, NoContribution(r.Contribution)
	}
	if r.Values == nil {
		r.Values = map[string]string{}
	}
	if r.Quick != nil {
		if err := validateQuickEnvelope(r.Quick); err != nil {
			return nil, err
		}
	}
	res, err := run(ctx, r)
	if err != nil {
		return nil, err
	}
	if res == nil {
		res = &wire.ShortcutResult{}
	}
	return res, nil
}

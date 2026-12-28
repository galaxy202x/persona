package kbtools

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/kb"
	"github.com/nwverse/persona/server/internal/kbwire"
)

type entryFilters struct {
	Since     string   `json:"since"`
	Until     string   `json:"until"`
	Source    string   `json:"source"`
	Tag       string   `json:"tag"`
	Status    string   `json:"status"`
	BodyState []string `json:"body_state"`
}

func filterTime(raw string) (*time.Time, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, nil
	}
	t, err := time.Parse(time.RFC3339, raw)
	// time.Parse also accepts single-digit hours, decimal commas and
	// out-of-range zone components such as +08:60.
	if err != nil || raw[13] != ':' || strings.Contains(raw, ",") ||
		(!strings.HasSuffix(raw, "Z") && (raw[len(raw)-5:len(raw)-3] > "23" || raw[len(raw)-2:] > "59")) {
		return nil, fmt.Errorf("expected RFC3339 timestamp with time zone")
	}
	return &t, nil
}

func (f entryFilters) predicate(scoped bool) (func(kb.Entry) bool, error) {
	since, err := filterTime(f.Since)
	if err != nil {
		return nil, fmt.Errorf("since: %w", err)
	}
	until, err := filterTime(f.Until)
	if err != nil {
		return nil, fmt.Errorf("until: %w", err)
	}
	if since != nil && until != nil && !since.Before(*until) {
		return nil, fmt.Errorf("since must precede until")
	}
	f.Source = strings.TrimSpace(f.Source)
	f.Status = strings.TrimSpace(f.Status)
	switch f.Status {
	case "", "active", "paused", "done", "ignored":
	default:
		return nil, fmt.Errorf("invalid project status")
	}
	if !kbwire.ValidBodyFilter(f.BodyState) {
		return nil, fmt.Errorf("invalid body_state")
	}
	if since == nil && until == nil && f.Source == "" && f.Status == "" && f.Tag == "" && len(f.BodyState) == 0 {
		return nil, nil
	}
	return func(x kb.Entry) bool {
		// The guest projection deliberately omits connector identity.
		if f.Source != "" && (scoped || x.Source != f.Source) {
			return false
		}
		if (since != nil || until != nil) && x.Updated.IsZero() {
			return false
		}
		if len(f.BodyState) > 0 {
			switch x.Kind {
			case kb.KindDoc, kb.KindMeeting, kb.KindEvent:
				if !slices.Contains(f.BodyState, x.BodyState) {
					return false
				}
			default:
				return false
			}
		}
		return (since == nil || !x.Updated.Before(*since)) && (until == nil || x.Updated.Before(*until)) &&
			(f.Status == "" || x.ProjectStatus == f.Status) && (f.Tag == "" || slices.Contains(x.Tags, f.Tag))
	}, nil
}

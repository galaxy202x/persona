package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

type sensorSource struct {
	owner  *app
	client *ha
	zone   *time.Location
	hidden []string
}

func (a *app) rangeSource() sensorSource {
	a.mu.Lock()
	defer a.mu.Unlock()
	loc := a.tz
	if loc == nil {
		loc = time.Local
	}
	return sensorSource{owner: a, client: a.ha, zone: loc, hidden: slices.Clone(a.cfg.HiddenAreas)}
}

func (s sensorSource) active(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	s.owner.mu.Lock()
	defer s.owner.mu.Unlock()
	loc := s.owner.tz
	if loc == nil {
		loc = time.Local
	}
	if s.owner.ha != s.client || s.zone != loc || !slices.Equal(s.owner.cfg.HiddenAreas, s.hidden) {
		return errRangeChanged
	}
	return nil
}

func (s sensorSource) readTarget(ctx context.Context, entity, unit string) error {
	if err := s.active(ctx); err != nil {
		return err
	}
	data, _, err := s.client.sendTypedLimit(ctx, http.MethodGet, "/api/states/"+url.PathEscape(entity), nil, 1<<20)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return errRangeTarget
	}
	var current struct {
		Entity     string `json:"entity_id"`
		Attributes struct {
			Unit string `json:"unit_of_measurement"`
		} `json:"attributes"`
	}
	if !utf8.Valid(data) || checkStrictJSON(data, 1<<20, true) != nil || json.Unmarshal(data, &current) != nil ||
		current.Entity != entity || unit != "" && current.Attributes.Unit != unit {
		return errRangeTarget
	}
	return nil
}

// If areas are hidden, require fresh affirmative evidence for every
// selected entity. Falling back to a grouping by device type cannot
// establish which physical area an entity is in.
func (s sensorSource) checkAreas(ctx context.Context, entities []string) error {
	if !slices.ContainsFunc(s.hidden, func(name string) bool { return strings.TrimSpace(name) != "" }) {
		return nil
	}
	if err := s.active(ctx); err != nil {
		return err
	}
	raw, _, err := s.client.sendTypedLimit(ctx, http.MethodPost, "/api/template", map[string]string{"template": areasTemplate}, 1<<20)
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		// The state reads just succeeded. Permission to render area
		// metadata is separate from permission to use the connection.
		if errors.Is(err, errUnauthorized) {
			s.client.note(nil)
		}
		return errRangeTarget
	}
	if !utf8.Valid(raw) || checkStrictJSON(raw, 1<<20, true) != nil {
		return errRangeTarget
	}
	var list [][]json.RawMessage
	if json.Unmarshal(raw, &list) != nil {
		return errRangeTarget
	}
	visible := map[string]bool{}
	cfg := Config{HiddenAreas: s.hidden}
	for _, row := range list {
		var area Area
		if len(row) != 3 || json.Unmarshal(row[0], &area.ID) != nil || area.ID == "" ||
			json.Unmarshal(row[1], &area.Name) != nil || strings.TrimSpace(area.Name) == "" ||
			json.Unmarshal(row[2], &area.Entities) != nil || area.Entities == nil {
			return errRangeTarget
		}
		for _, entity := range entities {
			if !slices.Contains(area.Entities, entity) {
				continue
			}
			if hidden(cfg, area) {
				return errRangeTarget
			}
			visible[entity] = true
		}
	}
	if len(visible) != len(entities) {
		return errRangeTarget
	}
	return nil
}

type rangePoint struct {
	at          time.Time
	state, unit string
}

type rangeHistory struct {
	sensor, appliance []rangePoint
}

type recordedState struct {
	Entity      string    `json:"entity_id"`
	Value       *string   `json:"state"`
	LastUpdated time.Time `json:"last_updated"`
	LastChanged time.Time `json:"last_changed"`
	Attributes  struct {
		Unit string `json:"unit_of_measurement"`
	} `json:"attributes"`
}

func decodeRangeHistory(ctx context.Context, data []byte, q rangeQuery) (rangeHistory, error) {
	var none, out rangeHistory
	if !utf8.Valid(data) || checkStrictJSON(data, maxRangeResponse, true) != nil {
		return none, errRangeHistory
	}
	d := json.NewDecoder(bytes.NewReader(data))
	if open, err := d.Token(); err != nil || open != json.Delim('[') {
		return none, errRangeHistory
	}
	seen := map[string]bool{}
	groups, count := 0, 0
	for d.More() {
		groups++
		if groups > 2 || groups > 1 && q.Appliance == "" {
			return none, errRangeHistory
		}
		if token, err := d.Token(); err != nil || token != json.Delim('[') {
			return none, errRangeHistory
		}
		var stream string
		var points []rangePoint
		for d.More() {
			if err := ctx.Err(); err != nil {
				return none, err
			}
			count++
			if count > maxRangePoints {
				return none, errRangeHistory
			}
			var record recordedState
			if d.Decode(&record) != nil || record.Value == nil || record.Entity == "" ||
				record.Entity != q.Sensor && record.Entity != q.Appliance || len(*record.Value) > 256 ||
				len(record.Attributes.Unit) > 128 {
				return none, errRangeHistory
			}
			if stream == "" {
				stream = record.Entity
				if seen[stream] {
					return none, errRangeHistory
				}
				seen[stream] = true
			} else if stream != record.Entity {
				return none, errRangeHistory
			}
			at := record.LastUpdated
			if at.IsZero() {
				at = record.LastChanged
			}
			if at.IsZero() || at.After(q.until) {
				return none, errRangeHistory
			}
			point := rangePoint{at: at.UTC(), state: *record.Value, unit: record.Attributes.Unit}
			if n := len(points); n > 0 {
				prev := points[n-1]
				if point.at.Before(prev.at) {
					return none, errRangeHistory
				}
				if point.at.Equal(prev.at) {
					if point.state != prev.state || point.unit != prev.unit {
						return none, errRangeHistory
					}
					continue
				}
			}
			points = append(points, point)
		}
		if close, err := d.Token(); err != nil || close != json.Delim(']') {
			return none, errRangeHistory
		}
		switch stream {
		case q.Sensor:
			out.sensor = points
		case q.Appliance:
			out.appliance = points
		}
	}
	if close, err := d.Token(); err != nil || close != json.Delim(']') {
		return none, errRangeHistory
	}
	return out, nil
}

func (s sensorSource) read(ctx context.Context, q rangeQuery) (rangeHistory, error) {
	var none rangeHistory
	if !s.client.configured() {
		return none, errNotConfigured
	}
	entities := []string{q.Sensor}
	if err := s.readTarget(ctx, q.Sensor, q.Unit); err != nil {
		return none, err
	}
	if q.Appliance != "" {
		if err := s.readTarget(ctx, q.Appliance, ""); err != nil {
			return none, err
		}
		entities = append(entities, q.Appliance)
	}
	if err := s.checkAreas(ctx, entities); err != nil {
		return none, err
	}
	if err := s.active(ctx); err != nil {
		return none, err
	}
	// Request all reported updates, retaining attributes so historical
	// readings in another unit can never enter the same average.
	params := url.Values{"filter_entity_id": {strings.Join(entities, ",")},
		"end_time": {q.until.Format(time.RFC3339)}, "significant_changes_only": {"0"}}
	path := "/api/history/period/" + url.PathEscape(q.from.Format(time.RFC3339)) + "?" + params.Encode()
	data, _, err := s.client.sendTypedLimit(ctx, http.MethodGet, path, nil, maxRangeResponse)
	if err != nil {
		if ctx.Err() != nil {
			return none, ctx.Err()
		}
		return none, errRangeHistory
	}
	if err := s.active(ctx); err != nil {
		return none, err
	}
	return decodeRangeHistory(ctx, data, q)
}

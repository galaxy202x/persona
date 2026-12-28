package desk

import (
	"errors"
	"strconv"
	"strings"

	"github.com/nwverse/persona-extensions/extensions/project-hub/internal/store"
)

func (d *Desk) usageStore() *store.UsageStore {
	d.mu.RLock()
	u := d.usage
	d.mu.RUnlock()
	if u != nil {
		return u
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.usage == nil {
		d.usage = store.NewUsageStore(d.dir)
	}
	return d.usage
}

func (d *Desk) uiPrefs() store.UIPrefs {
	return d.usageStore().UIPrefs()
}

func (d *Desk) usageStats() store.UsageStatsSummary {
	return d.usageStore().Stats(d.now().In(d.zone))
}

// trackUsage accepts batches of sanitized enum telemetry events and writes them to standalone usage.json (never touching state.json or triggering UI invalidate).
func (d *Desk) trackUsage(a args) (string, error) {
	for k := range a {
		if k != "events" {
			return "", errors.New("未知埋点参数")
		}
	}
	events, err := store.ParseUsageEvents(a["events"])
	if err != nil {
		return "", err
	}
	n, err := d.usageStore().Record(d.now().In(d.zone), events)
	if err != nil {
		return "", err
	}
	return strconv.Itoa(n), nil
}

// saveUIPrefs saves lightweight view preferences (restricted to enums and clamped zoom) to standalone usage.json.
func (d *Desk) saveUIPrefs(a args) (string, error) {
	var lastSubview, topologyMode, canvasFilter *string
	var canvasZoom *float64
	for k, v := range a {
		switch k {
		case "last_subview":
			val := strings.TrimSpace(v)
			lastSubview = &val
		case "topology_mode":
			val := strings.TrimSpace(v)
			topologyMode = &val
		case "canvas_filter":
			val := strings.TrimSpace(v)
			canvasFilter = &val
		case "canvas_zoom":
			f, err := strconv.ParseFloat(strings.TrimSpace(v), 64)
			if err != nil {
				return "", errors.New("缩放值格式错误")
			}
			canvasZoom = &f
		default:
			return "", errors.New("未知视图偏好参数")
		}
	}
	if lastSubview == nil && topologyMode == nil && canvasFilter == nil && canvasZoom == nil {
		return "", errors.New("请提供至少一项视图偏好")
	}
	prefs, err := d.usageStore().PatchUIPrefs(d.now().In(d.zone), lastSubview, topologyMode, canvasFilter, canvasZoom)
	if err != nil {
		return "", err
	}
	return prefs.LastSubview, nil
}

// clearUsageStats clears local telemetry statistics while preserving UI view preferences and leaving state.json untouched.
func (d *Desk) clearUsageStats(a args) (string, error) {
	if len(a) > 0 {
		return "", errors.New("清空统计不接受额外参数")
	}
	if err := d.usageStore().Clear(d.now().In(d.zone)); err != nil {
		return "", err
	}
	return "cleared", nil
}

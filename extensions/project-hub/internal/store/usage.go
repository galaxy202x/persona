package store

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

const (
	UsageRetentionDays   = 30
	UsageMaxBatchEvents  = 32
	UsageMaxEventsPerDay = 20000
	UsageMaxDwellMS      = int64(30 * 60 * 1000) // Cap single continuous dwell segments at 30 minutes to prevent idle/sleep pollution.
	UsageMaxFileBytes    = 256 << 10
)

type UsageTargetMeta struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type UsageFeatureMeta struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Category string `json:"category"`
}

// Strict sanitization allowlist: accept only predefined enum event kinds, never free text, content bodies, or file paths.
var AllowedEventKinds = []string{
	"view_enter",
	"view_leave",
	"action_click",
	"canvas_interact",
	"modal_open",
	"cmdk_use",
	"project_switch",
}

var RegisteredViews = []UsageTargetMeta{
	{ID: "topology", Label: "拓扑画布"},
	{ID: "overview", Label: "概览与拍板"},
	{ID: "charter", Label: "原则与自验"},
	{ID: "routines", Label: "例行维护"},
	{ID: "knowledge", Label: "沉淀与讲解"},
	{ID: "home", Label: "项目首页"},
}

var RegisteredFeatures = []UsageFeatureMeta{
	{ID: "nav_decisions_shortcut", Label: "等你拍板快捷入口", Category: "导航总控"},
	{ID: "leader_open_chat", Label: "进入主管对话", Category: "导航总控"},
	{ID: "leader_nudge", Label: "唤醒主管同步", Category: "导航总控"},
	{ID: "leader_sync_progress", Label: "同步方向卡", Category: "导航总控"},
	{ID: "leader_settings", Label: "方向主管设置", Category: "导航总控"},

	{ID: "canvas_focus_latest", Label: "画布定位最新", Category: "拓扑画布"},
	{ID: "canvas_fit_all", Label: "画布查看全部", Category: "拓扑画布"},
	{ID: "canvas_auto_layout", Label: "画布整理排版", Category: "拓扑画布"},
	{ID: "canvas_zoom", Label: "画布缩放", Category: "拓扑画布"},
	{ID: "canvas_drag_node", Label: "画布拖拽节点", Category: "拓扑画布"},
	{ID: "canvas_select_node", Label: "画布选中节点", Category: "拓扑画布"},
	{ID: "canvas_filter", Label: "画布状态筛选", Category: "拓扑画布"},

	{ID: "session_launch", Label: "启动新会话", Category: "会话协作"},
	{ID: "session_pin", Label: "收录已有会话", Category: "会话协作"},
	{ID: "session_load_history", Label: "加载历史会话", Category: "会话协作"},
	{ID: "session_inspect", Label: "查看会话详情", Category: "会话协作"},
	{ID: "session_send", Label: "会话追加指令", Category: "会话协作"},
	{ID: "session_accept", Label: "确认收口验收", Category: "会话协作"},
	{ID: "session_reject", Label: "写意见打回", Category: "会话协作"},
	{ID: "session_halt", Label: "停止异常会话", Category: "会话协作"},
	{ID: "session_wait", Label: "设置等待门禁", Category: "会话协作"},

	{ID: "charter_run_verify", Label: "执行端到端自验", Category: "原则自验"},
	{ID: "charter_edit_paths", Label: "编辑原则路径", Category: "原则自验"},
	{ID: "target_save", Label: "新增/编辑可测目标", Category: "概览拍板"},

	{ID: "routine_save", Label: "新建/编辑例行维护", Category: "例行维护"},
	{ID: "routine_run", Label: "立即运行例行维护", Category: "例行维护"},

	{ID: "knowledge_add_record", Label: "新增项目沉淀", Category: "沉淀讲解"},
	{ID: "knowledge_add_explainer", Label: "新建交互讲解", Category: "沉淀讲解"},
	{ID: "knowledge_writeback", Label: "知识库受控反写", Category: "沉淀讲解"},
	{ID: "knowledge_refresh_summary", Label: "刷新项目总结", Category: "沉淀讲解"},

	{ID: "project_create", Label: "新建项目", Category: "项目与通用"},
	{ID: "project_settings", Label: "项目设置", Category: "项目与通用"},
	{ID: "project_pin", Label: "置顶/取消置顶项目", Category: "项目与通用"},
	{ID: "scan_minutes", Label: "同步会议与日程", Category: "项目与通用"},
	{ID: "cmdk_open", Label: "打开 ⌘K 命令面板", Category: "项目与通用"},
	{ID: "cmdk_execute", Label: "执行 ⌘K 快捷命令", Category: "项目与通用"},
	{ID: "theme_toggle", Label: "切换深浅主题", Category: "项目与通用"},
	{ID: "usage_stats_open", Label: "查看使用统计面板", Category: "项目与通用"},
}

var (
	allowedKindSet    = map[string]bool{}
	allowedViewSet    = map[string]UsageTargetMeta{}
	allowedFeatureSet = map[string]UsageFeatureMeta{}
	allowedSwitchSet  = map[string]bool{"project": true, "home": true, "workspace": true}
	allowedSubviewSet = map[string]bool{"topology": true, "overview": true, "charter": true, "routines": true, "knowledge": true}
	allowedTopoMode   = map[string]bool{"canvas": true, "list": true}
	allowedCanvasFlt  = map[string]bool{"": true, "active": true, "needs_you": true, "error": true, "waiting": true}
)

func init() {
	for _, k := range AllowedEventKinds {
		allowedKindSet[k] = true
	}
	for _, v := range RegisteredViews {
		allowedViewSet[v.ID] = v
	}
	for _, f := range RegisteredFeatures {
		allowedFeatureSet[f.ID] = f
	}
}

// UIPrefs stores lightweight desk view preferences (only allowlisted enums and clamped zoom, zero private content).
type UIPrefs struct {
	LastSubview  string  `json:"last_subview,omitempty"`
	TopologyMode string  `json:"topology_mode,omitempty"` // canvas (default) | list
	CanvasFilter string  `json:"canvas_filter,omitempty"`
	CanvasZoom   float64 `json:"canvas_zoom,omitempty"`
}

// UsageEvent is a single sanitized telemetry event reported in batches by the frontend (unknown fields strictly forbidden).
type UsageEvent struct {
	Kind         string `json:"kind"`
	Target       string `json:"target"`
	DwellMS      int64  `json:"dwell_ms,omitempty"`
	Bounced      bool   `json:"bounced,omitempty"`
	SessionStart bool   `json:"session_start,omitempty"`
	Count        int    `json:"count,omitempty"`
}

type UsageDay struct {
	Sessions      int              `json:"sessions,omitempty"`
	TotalEvents   int              `json:"total_events,omitempty"`
	ViewEnters    map[string]int   `json:"view_enters,omitempty"`
	ViewDwellMS   map[string]int64 `json:"view_dwell_ms,omitempty"`
	ViewBounces   map[string]int   `json:"view_bounces,omitempty"`
	FeatureClicks map[string]int   `json:"feature_clicks,omitempty"`
	EventKinds    map[string]int   `json:"event_kinds,omitempty"`
}

type UsageData struct {
	Version   int                  `json:"version"`
	UpdatedAt time.Time            `json:"updated_at,omitempty"`
	UIPrefs   UIPrefs              `json:"ui_prefs"`
	Days      map[string]*UsageDay `json:"days"`
}

type UsageViewStat struct {
	View       string `json:"view"`
	Label      string `json:"label"`
	Enters     int    `json:"enters"`
	DwellMS    int64  `json:"dwell_ms"`
	AvgDwellMS int64  `json:"avg_dwell_ms"`
	Bounces    int    `json:"bounces"`
	BounceRate int    `json:"bounce_rate_pct"`
}

type UsageFeatureStat struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Category string `json:"category"`
	Count    int    `json:"count"`
}

type UsageWindowSummary struct {
	Days            int                `json:"days"`
	ActiveDays      int                `json:"active_days"`
	Sessions        int                `json:"sessions"`
	TotalEvents     int                `json:"total_events"`
	ProjectSwitches int                `json:"project_switches"`
	CmdKUses        int                `json:"cmdk_uses"`
	TotalDwellMS    int64              `json:"total_dwell_ms"`
	BounceTotal     int                `json:"bounce_total"`
	BounceRatePct   int                `json:"bounce_rate_pct"`
	Views           []UsageViewStat    `json:"views"`
	TopFeatures     []UsageFeatureStat `json:"top_features"`
	UnusedFeatures  []UsageFeatureMeta `json:"unused_features"`
}

type UsageStatsSummary struct {
	RetentionDays int                `json:"retention_days"`
	Last7d        UsageWindowSummary `json:"last_7d"`
	Last30d       UsageWindowSummary `json:"last_30d"`
	UIPrefs       UIPrefs            `json:"ui_prefs"`
	UpdatedAt     string             `json:"updated_at,omitempty"`
}

const (
	usageFileName = "usage.json"
	usageLockName = "usage.lock"
)

// UsagePath returns the usage.json path under the data directory.
func UsagePath(dir string) string {
	if dir == "" {
		return ""
	}
	return filepath.Join(dir, usageFileName)
}

// UsageStore persists local telemetry and UI preferences separately in <DataDir>/usage.json without touching state.json.
type UsageStore struct {
	mu    sync.Mutex
	dir   string
	data  *UsageData
	stamp FileStamp // Disk stamp corresponding to in-memory data
	seen  FileStamp // Last version loaded/saved by this process or observed via Changed()
}

func emptyUsageData() *UsageData {
	return &UsageData{
		Version: 1,
		UIPrefs: UIPrefs{LastSubview: "topology", TopologyMode: "canvas"},
		Days:    map[string]*UsageDay{},
	}
}

func readUsageDisk(dir string) (*UsageData, FileStamp) {
	if dir == "" {
		return emptyUsageData(), FileStamp{}
	}
	path := UsagePath(dir)
	st := StatFile(path)
	raw, err := os.ReadFile(path)
	if err != nil {
		return emptyUsageData(), st
	}
	var parsed UsageData
	if err := json.Unmarshal(raw, &parsed); err != nil || parsed.Version != 1 {
		return emptyUsageData(), st
	}
	if parsed.Days == nil {
		parsed.Days = map[string]*UsageDay{}
	}
	parsed.UIPrefs = sanitizePrefs(parsed.UIPrefs)
	return &parsed, st
}

func NewUsageStore(dir string) *UsageStore {
	data, st := readUsageDisk(dir)
	return &UsageStore{dir: dir, data: data, stamp: st, seen: st}
}

// reloadIfChangedLocked automatically hot-reloads the latest data when usage.json changes on disk.
func (s *UsageStore) reloadIfChangedLocked() {
	if s.dir == "" {
		return
	}
	st := StatFile(UsagePath(s.dir))
	if st.Same(s.stamp) {
		return
	}
	data, st := readUsageDisk(s.dir)
	s.data = data
	s.stamp = st
}

// Changed reports whether an external process modified usage.json (local saves update seen so they do not false-trigger).
func (s *UsageStore) Changed() bool {
	if s.dir == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st := StatFile(UsagePath(s.dir))
	if st.Same(s.seen) {
		return false
	}
	s.seen = st
	if !st.Same(s.stamp) {
		data, loaded := readUsageDisk(s.dir)
		s.data = data
		s.stamp = loaded
		s.seen = loaded
	}
	return true
}

func sanitizePrefs(p UIPrefs) UIPrefs {
	if !allowedSubviewSet[p.LastSubview] {
		p.LastSubview = "topology"
	}
	if !allowedTopoMode[p.TopologyMode] {
		p.TopologyMode = "canvas"
	}
	if !allowedCanvasFlt[p.CanvasFilter] {
		p.CanvasFilter = ""
	}
	if math.IsNaN(p.CanvasZoom) || math.IsInf(p.CanvasZoom, 0) || p.CanvasZoom <= 0 {
		p.CanvasZoom = 0
	} else {
		p.CanvasZoom = math.Round(math.Max(0.25, math.Min(2.0, p.CanvasZoom))*100) / 100
	}
	return p
}

// ParseUsageEvents decodes and validates event batches against a strict allowlist, rejecting unknown fields and free text.
func ParseUsageEvents(raw string) ([]UsageEvent, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, errors.New("缺少埋点事件列表")
	}
	dec := json.NewDecoder(bytes.NewBufferString(raw))
	dec.DisallowUnknownFields()
	var events []UsageEvent
	if err := dec.Decode(&events); err != nil {
		return nil, errors.New("埋点事件格式非法或包含未允许字段")
	}
	if len(events) == 0 || len(events) > UsageMaxBatchEvents {
		return nil, errors.New("埋点批次数量需在 1–32 条之间")
	}
	for i := range events {
		ev := &events[i]
		if len(ev.Kind) > 32 || !allowedKindSet[ev.Kind] {
			return nil, errors.New("未允许的埋点事件类别")
		}
		if len(ev.Target) > 48 || ev.Target == "" {
			return nil, errors.New("埋点目标标识无效或超长")
		}
		switch ev.Kind {
		case "view_enter", "view_leave":
			if _, ok := allowedViewSet[ev.Target]; !ok {
				return nil, errors.New("未注册的视图标识")
			}
		case "project_switch":
			if !allowedSwitchSet[ev.Target] {
				return nil, errors.New("未允许的切换目标标识")
			}
		default:
			if _, ok := allowedFeatureSet[ev.Target]; !ok {
				return nil, errors.New("未注册的功能标识")
			}
		}
		if ev.DwellMS < 0 {
			return nil, errors.New("停留时长不能为负数")
		}
		if ev.DwellMS > 0 && ev.Kind != "view_leave" {
			return nil, errors.New("仅 view_leave 事件允许记录停留时长")
		}
		if ev.DwellMS > UsageMaxDwellMS {
			ev.DwellMS = UsageMaxDwellMS
		}
		if ev.Count < 0 || ev.Count > 100 {
			return nil, errors.New("事件合并计数超出范围")
		}
		if ev.Count == 0 {
			ev.Count = 1
		}
	}
	return events, nil
}

func dayKey(t time.Time) string {
	return t.Format("2006-01-02")
}

func (s *UsageStore) pruneLocked(now time.Time) {
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -(UsageRetentionDays - 1))
	maxDate := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)
	for k := range s.data.Days {
		d, err := time.Parse("2006-01-02", k)
		if err != nil || d.Before(cutoff) || d.After(maxDate) {
			delete(s.data.Days, k)
		}
	}
}

func (s *UsageStore) saveLocked(after time.Time) error {
	if s.dir == "" {
		return nil
	}
	if err := os.MkdirAll(s.dir, 0700); err != nil {
		return err
	}
	var payload []byte
	for {
		var err error
		payload, err = json.Marshal(s.data)
		if err != nil {
			return err
		}
		if len(payload) <= UsageMaxFileBytes || len(s.data.Days) == 0 {
			break
		}
		// Prune the oldest day when exceeding the capacity cap.
		keys := make([]string, 0, len(s.data.Days))
		for k := range s.data.Days {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		delete(s.data.Days, keys[0])
	}
	path := UsagePath(s.dir)
	if err := writeAtomic(path, payload, after); err != nil {
		return err
	}
	st := StatFile(path)
	s.stamp = st
	s.seen = st
	return nil
}

func ensureDay(days map[string]*UsageDay, key string) *UsageDay {
	d := days[key]
	if d == nil {
		d = &UsageDay{
			ViewEnters:    map[string]int{},
			ViewDwellMS:   map[string]int64{},
			ViewBounces:   map[string]int{},
			FeatureClicks: map[string]int{},
			EventKinds:    map[string]int{},
		}
		days[key] = d
		return d
	}
	if d.ViewEnters == nil {
		d.ViewEnters = map[string]int{}
	}
	if d.ViewDwellMS == nil {
		d.ViewDwellMS = map[string]int64{}
	}
	if d.ViewBounces == nil {
		d.ViewBounces = map[string]int{}
	}
	if d.FeatureClicks == nil {
		d.FeatureClicks = map[string]int{}
	}
	if d.EventKinds == nil {
		d.EventKinds = map[string]int{}
	}
	return d
}

// Record writes a sanitized allowlisted telemetry batch, aggregating per day, enforcing caps, and auto-pruning entries older than 30 days.
func (s *UsageStore) Record(now time.Time, events []UsageEvent) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := lockFile(s.dir, usageLockName)
	if err != nil {
		return 0, err
	}
	defer unlock()
	prev := StatFile(UsagePath(s.dir))
	s.reloadIfChangedLocked()

	s.pruneLocked(now)
	dk := dayKey(now)
	day := ensureDay(s.data.Days, dk)
	recorded := 0
	for _, ev := range events {
		if day.TotalEvents >= UsageMaxEventsPerDay {
			break
		}
		n := ev.Count
		if n <= 0 {
			n = 1
		}
		if day.TotalEvents+n > UsageMaxEventsPerDay {
			n = UsageMaxEventsPerDay - day.TotalEvents
		}
		day.TotalEvents += n
		day.EventKinds[ev.Kind] += n
		recorded += n
		switch ev.Kind {
		case "view_enter":
			day.ViewEnters[ev.Target] += n
			if ev.SessionStart {
				day.Sessions++
			}
		case "view_leave":
			if ev.DwellMS > 0 {
				day.ViewDwellMS[ev.Target] += ev.DwellMS
			}
			if ev.Bounced {
				day.ViewBounces[ev.Target] += n
			}
		case "action_click", "canvas_interact", "modal_open", "cmdk_use":
			day.FeatureClicks[ev.Target] += n
		case "project_switch":
			// Already counted in day.EventKinds["project_switch"]; do not store project names or IDs.
		}
	}
	s.data.UpdatedAt = now.UTC()
	if err := s.saveLocked(prev.ModTime); err != nil {
		return 0, err
	}
	return recorded, nil
}

// UIPrefs returns a copy of the currently persisted view preferences (auto-detecting external process writes).
func (s *UsageStore) UIPrefs() UIPrefs {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadIfChangedLocked()
	return sanitizePrefs(s.data.UIPrefs)
}

// PatchUIPrefs updates only the provided valid view preference fields and atomically writes to disk (never touching state.json).
func (s *UsageStore) PatchUIPrefs(now time.Time, lastSubview, topologyMode, canvasFilter *string, canvasZoom *float64) (UIPrefs, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := lockFile(s.dir, usageLockName)
	if err != nil {
		return sanitizePrefs(s.data.UIPrefs), err
	}
	defer unlock()
	prev := StatFile(UsagePath(s.dir))
	s.reloadIfChangedLocked()

	next := sanitizePrefs(s.data.UIPrefs)
	if lastSubview != nil {
		v := strings.TrimSpace(*lastSubview)
		if !allowedSubviewSet[v] {
			return next, errors.New("未允许的视图偏好")
		}
		next.LastSubview = v
	}
	if topologyMode != nil {
		v := strings.TrimSpace(*topologyMode)
		if !allowedTopoMode[v] {
			return next, errors.New("未允许的拓扑显示模式")
		}
		next.TopologyMode = v
	}
	if canvasFilter != nil {
		v := strings.TrimSpace(*canvasFilter)
		if !allowedCanvasFlt[v] {
			return next, errors.New("未允许的画布筛选偏好")
		}
		next.CanvasFilter = v
	}
	if canvasZoom != nil {
		z := *canvasZoom
		if math.IsNaN(z) || math.IsInf(z, 0) || z < 0 {
			return next, errors.New("缩放值无效")
		}
		if z == 0 {
			next.CanvasZoom = 0
		} else {
			next.CanvasZoom = math.Round(math.Max(0.25, math.Min(2.0, z))*100) / 100
		}
	}
	s.data.UIPrefs = next
	s.data.UpdatedAt = now.UTC()
	if err := s.saveLocked(prev.ModTime); err != nil {
		return next, err
	}
	return next, nil
}

// Clear wipes all local telemetry statistics while preserving UI view preferences.
func (s *UsageStore) Clear(now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	unlock, err := lockFile(s.dir, usageLockName)
	if err != nil {
		return err
	}
	defer unlock()
	prev := StatFile(UsagePath(s.dir))
	s.reloadIfChangedLocked()
	s.data.Days = map[string]*UsageDay{}
	s.data.UpdatedAt = now.UTC()
	return s.saveLocked(prev.ModTime)
}

// Stats aggregates usage summaries for the last 7 and 30 days (auto-detecting external process writes).
func (s *UsageStore) Stats(now time.Time) UsageStatsSummary {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.reloadIfChangedLocked()

	s.pruneLocked(now)
	out := UsageStatsSummary{
		RetentionDays: UsageRetentionDays,
		Last7d:        s.aggregateLocked(now, 7),
		Last30d:       s.aggregateLocked(now, UsageRetentionDays),
		UIPrefs:       sanitizePrefs(s.data.UIPrefs),
	}
	if !s.data.UpdatedAt.IsZero() {
		out.UpdatedAt = s.data.UpdatedAt.Format(time.RFC3339)
	}
	return out
}

func (s *UsageStore) aggregateLocked(now time.Time, windowDays int) UsageWindowSummary {
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -(windowDays - 1))
	maxDate := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, 1)

	w := UsageWindowSummary{
		Days:           windowDays,
		Views:          []UsageViewStat{},
		TopFeatures:    []UsageFeatureStat{},
		UnusedFeatures: []UsageFeatureMeta{},
	}
	viewEnters := map[string]int{}
	viewDwell := map[string]int64{}
	viewBounces := map[string]int{}
	featureCounts := map[string]int{}
	totalLeaves := 0

	for k, day := range s.data.Days {
		if day == nil {
			continue
		}
		d, err := time.Parse("2006-01-02", k)
		if err != nil || d.Before(cutoff) || d.After(maxDate) {
			continue
		}
		if day.TotalEvents > 0 {
			w.ActiveDays++
		}
		w.Sessions += day.Sessions
		w.TotalEvents += day.TotalEvents
		w.ProjectSwitches += day.EventKinds["project_switch"]
		w.CmdKUses += day.EventKinds["cmdk_use"]
		totalLeaves += day.EventKinds["view_leave"]
		for v, n := range day.ViewEnters {
			viewEnters[v] += n
		}
		for v, ms := range day.ViewDwellMS {
			viewDwell[v] += ms
			w.TotalDwellMS += ms
		}
		for v, n := range day.ViewBounces {
			viewBounces[v] += n
			w.BounceTotal += n
		}
		for f, n := range day.FeatureClicks {
			featureCounts[f] += n
		}
	}

	if totalLeaves > 0 {
		w.BounceRatePct = min(100, int(math.Round(float64(w.BounceTotal)*100/float64(totalLeaves))))
	}

	for _, meta := range RegisteredViews {
		enters := viewEnters[meta.ID]
		dwell := viewDwell[meta.ID]
		bounces := viewBounces[meta.ID]
		var avg int64
		if enters > 0 {
			avg = dwell / int64(enters)
		}
		bounceRate := 0
		if enters > 0 {
			bounceRate = min(100, int(math.Round(float64(bounces)*100/float64(enters))))
		}
		w.Views = append(w.Views, UsageViewStat{
			View:       meta.ID,
			Label:      meta.Label,
			Enters:     enters,
			DwellMS:    dwell,
			AvgDwellMS: avg,
			Bounces:    bounces,
			BounceRate: bounceRate,
		})
	}
	slices.SortStableFunc(w.Views, func(a, b UsageViewStat) int {
		return cmp.Or(cmp.Compare(b.DwellMS, a.DwellMS), cmp.Compare(b.Enters, a.Enters))
	})

	for _, meta := range RegisteredFeatures {
		cnt := featureCounts[meta.ID]
		if cnt > 0 {
			w.TopFeatures = append(w.TopFeatures, UsageFeatureStat{
				ID:       meta.ID,
				Label:    meta.Label,
				Category: meta.Category,
				Count:    cnt,
			})
		} else {
			w.UnusedFeatures = append(w.UnusedFeatures, meta)
		}
	}
	slices.SortStableFunc(w.TopFeatures, func(a, b UsageFeatureStat) int {
		return cmp.Or(cmp.Compare(b.Count, a.Count), strings.Compare(a.ID, b.ID))
	})
	return w
}

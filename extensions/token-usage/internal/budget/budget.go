// Package budget keeps the token budgets and says which of them a day's or a week's usage has crossed. A budget is a
// daily or a weekly limit, for one model or for everything (model ""). The alerts already sent are remembered, so the
// same threshold on the same day is reported once.
package budget

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/extensions/token-usage/internal/store"
	"github.com/nwverse/persona-extensions/pluginkit"
)

const (
	fileName = "budgets.json"
	format   = 1

	Daily  = "day"
	Weekly = "week"

	// WarnAt is the first threshold, LimitAt the second. Each is alerted once per day.
	WarnAt  = 0.8
	LimitAt = 1.0

	// SpikeTimes is how many times a model's hour must exceed its mean of the same hour over the past week to be a
	// spike, and SpikeMin is the least it must be on its own, so a quiet hour cannot alert.
	SpikeTimes = 5
	SpikeMin   = 1000

	maxBudgetBytes int64 = 8 << 20
)

// Budget is one limit. Model "" is the global limit.
type Budget struct {
	Model string `json:"model,omitempty"`
	Span  string `json:"span"` // day or week
	Limit int64  `json:"limit"`
}

// ID is the budget's identity: one per model and span.
func (b Budget) ID() string {
	return b.Span + ":" + b.Model
}

// Alert is one threshold already reported, so it is not reported again the same day.
type Alert struct {
	Key  string `json:"key"`
	Date string `json:"date"`
}

// State is the whole file.
type State struct {
	Format  int      `json:"format"`
	Budgets []Budget `json:"budgets"`
	Sent    []Alert  `json:"sent"`
}

// Sentinel validation errors returned by File.Set.
var (
	ErrInvalidSpan  = errors.New("预算的周期只能是 day 或 week")
	ErrInvalidLimit = errors.New("预算上限必须大于 0")
)

// File is the budgets file in dir, or memory when dir is "".
type File struct {
	mu     sync.Mutex
	dir    string
	mem    *State
	locale string
}

// Open returns the budgets in dir; dir "" keeps them in memory.
func Open(dir string) *File { return &File{dir: dir} }

// SetLocale sets the default locale used by Alerts for notification text.
func (f *File) SetLocale(locale string) {
	f.mu.Lock()
	f.locale = locale
	f.mu.Unlock()
}

// Set adds or replaces the budget for its model and span.
func (f *File) Set(b Budget) error {
	if b.Span != Daily && b.Span != Weekly {
		return ErrInvalidSpan
	}
	if b.Limit <= 0 {
		return ErrInvalidLimit
	}
	return f.update(func(st *State) bool {
		for i := range st.Budgets {
			if st.Budgets[i].ID() == b.ID() {
				st.Budgets[i] = b
				return true
			}
		}
		st.Budgets = append(st.Budgets, b)
		return true
	})
}

// Delete removes the budget for a model and span. Model "" is the global one.
func (f *File) Delete(span, model string) error {
	_, err := f.DeleteIfPresent(span, model)
	return err
}

// DeleteIfPresent reports whether a matching budget was removed and the change was saved.
func (f *File) DeleteIfPresent(span, model string) (bool, error) {
	var deleted bool
	err := f.update(func(st *State) bool {
		before := len(st.Budgets)
		st.Budgets = slices.DeleteFunc(st.Budgets, func(b Budget) bool {
			return b.Span == span && b.Model == model
		})
		deleted = len(st.Budgets) != before
		return deleted
	})
	return deleted && err == nil, err
}

// List returns the budgets.
func (f *File) List() ([]Budget, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	st, err := f.loadLocked()
	if err != nil {
		return nil, err
	}
	return append([]Budget{}, st.Budgets...), nil
}

// Balance distinguishes exactly reaching a limit from exceeding it.
// Omit both counts for invalid limits or unreliable sums.
type Balance struct {
	Remaining int64 `json:"remaining"`
	OverBy    int64 `json:"over_by"`
}

// Status is one budget against the usage so far.
type Status struct {
	Budget   Budget  `json:"budget"`
	Used     int64   `json:"used"`
	Ratio    float64 `json:"ratio"`
	ResetsOn string  `json:"resets_on"`
	*Balance
}

// Statuses compares every budget with the usage in st. today is the current time; loc decides the day and the week
// (a week starts on Monday).
func (f *File) Statuses(st *store.State, today time.Time, loc *time.Location) ([]Status, error) {
	budgets, err := f.List()
	if err != nil {
		return nil, err
	}
	out := make([]Status, len(budgets))
	for i, b := range budgets {
		out[i] = b.status(st, today, loc)
	}
	return out, nil
}

// Notice is one alert to send.
type Notice struct {
	Key   string // remembered, so the same one is not sent again the same day
	Title string
	Body  string
}

// Alerts returns the alerts that should be sent now and remembers them, so a later call the same day returns none of
// them. A budget alerts at 80% and at 100%, each once a day. A model whose current hour is over five times its mean
// for that hour across the past seven days alerts once.
func (f *File) Alerts(st *store.State, now time.Time, loc *time.Location) ([]Notice, error) {
	f.mu.Lock()
	locale := f.locale
	f.mu.Unlock()
	return f.AlertsForLocale(st, now, loc, locale)
}

// AlertsForLocale is like Alerts, formatted for the given locale (English when locale starts with "en", Chinese otherwise).
func (f *File) AlertsForLocale(st *store.State, now time.Time, loc *time.Location, locale string) ([]Notice, error) {
	var fresh []Notice
	err := f.update(func(s *State) bool {
		fresh = s.takeAlerts(st, now, loc, isEnglish(locale))
		return len(fresh) != 0
	})
	if err != nil {
		return nil, err
	}
	return fresh, nil
}

// takeAlerts selects and records notices against the same snapshot of budgets and sent alerts.
func (s *State) takeAlerts(st *store.State, now time.Time, loc *time.Location, en bool) []Notice {
	today := now.In(loc).Format("2006-01-02")
	sent := map[string]bool{}
	for _, a := range s.Sent {
		if a.Date == today {
			sent[a.Key] = true
		}
	}
	var fresh []Notice
	for _, b := range s.Budgets {
		if b.Limit <= 0 {
			continue
		}
		status := b.status(st, now, loc)
		for _, at := range []struct {
			num, den uint64
			pct      int
			reached  bool
		}{{1, 1, 100, true}, {4, 5, 80, false}} {
			if !crossedThreshold(status.Used, b.Limit, at.num, at.den) {
				continue
			}
			key := fmt.Sprintf("budget:%s:%d", b.ID(), at.pct)
			if sent[key] {
				break
			}
			fresh = append(fresh, Notice{Key: key, Title: budgetTitle(b, at.reached, en), Body: budgetBody(b, status.Used, en)})
			break // the higher threshold wins; the lower one stays unsent and can still fire on a later, smaller day
		}
	}
	fresh = append(fresh, spikes(st, now, loc, sent, en)...)
	if len(fresh) == 0 {
		return nil
	}
	kept := s.Sent[:0]
	for _, a := range s.Sent {
		if a.Date == today {
			kept = append(kept, a)
		}
	}
	for _, n := range fresh {
		kept = append(kept, Alert{Key: n.Key, Date: today})
	}
	s.Sent = kept
	return fresh
}

// crossedThreshold reports whether used/limit >= num/den without float64 rounding or int64 overflow.
func crossedThreshold(used, limit int64, num, den uint64) bool {
	if limit <= 0 || used < 0 {
		return false
	}
	uhi, ulo := bits.Mul64(uint64(used), den)
	lhi, llo := bits.Mul64(uint64(limit), num)
	return uhi > lhi || (uhi == lhi && ulo >= llo)
}

type u128 struct{ hi, lo uint64 }

func (u u128) isZero() bool { return u.hi == 0 && u.lo == 0 }

func (u u128) addU128(v u128) u128 {
	lo, c := bits.Add64(u.lo, v.lo, 0)
	return u128{hi: u.hi + v.hi + c, lo: lo}
}

func (u u128) mulSmall(k uint64) (hi, mid, lo uint64) {
	m1, l := bits.Mul64(u.lo, k)
	h, m2 := bits.Mul64(u.hi, k)
	mid, c := bits.Add64(m1, m2, 0)
	return h + c, mid, l
}

func (u u128) float64() float64 {
	return float64(u.hi)*math.Exp2(64) + float64(u.lo)
}

func (u u128) clampInt64() int64 {
	if u.hi > 0 || u.lo > math.MaxInt64 {
		return math.MaxInt64
	}
	return int64(u.lo)
}

// exceedsSpike reports whether cur >= SpikeMin and cur > SpikeTimes * (pastSum / pastHours)
// using exact multi-word arithmetic with no float64 rounding or int64 overflow.
func exceedsSpike(cur, pastSum u128, pastHours int) bool {
	if (cur.hi == 0 && cur.lo < SpikeMin) || pastSum.isZero() || pastHours <= 0 {
		return false
	}
	cHi, cMid, cLo := cur.mulSmall(uint64(pastHours))
	pHi, pMid, pLo := pastSum.mulSmall(SpikeTimes)
	if cHi != pHi {
		return cHi > pHi
	}
	if cMid != pMid {
		return cMid > pMid
	}
	return cLo > pLo
}

// bucketTotalPositive computes b's exact positive token sum without signed wrap-around.
// Non-positive totals return zero.
func bucketTotalPositive(b store.Bucket) u128 {
	var posHi, posLo, negHi, negLo uint64
	for _, n := range [...]int64{b.Input, b.CacheWrite, b.CacheRead, b.Output} {
		if n >= 0 {
			var c uint64
			posLo, c = bits.Add64(posLo, uint64(n), 0)
			posHi += c
		} else {
			mag := uint64(-(n + 1)) + 1
			var c uint64
			negLo, c = bits.Add64(negLo, mag, 0)
			negHi += c
		}
	}
	if posHi < negHi || (posHi == negHi && posLo <= negLo) {
		return u128{}
	}
	diffLo, borrow := bits.Sub64(posLo, negLo, 0)
	diffHi := posHi - negHi - borrow
	return u128{hi: diffHi, lo: diffLo}
}

// spikes reports a model whose current hour exceeds SpikeTimes times its mean of the same hour over the past seven
// days. sent holds the keys already reported today.
func spikes(st *store.State, now time.Time, loc *time.Location, sent map[string]bool, en bool) []Notice {
	if st == nil {
		return nil
	}
	localNow := now.In(loc)
	hour := localNow.Hour()
	_, nowOffset := localNow.Zone()
	y, m, dayNum := localNow.Date()
	date := time.Date(y, m, dayNum, 0, 0, 0, 0, time.UTC)
	today := date.Format(time.DateOnly)
	from := date.AddDate(0, 0, -7).Format(time.DateOnly)
	type hourKey struct {
		day    string
		offset int
	}
	type acc struct {
		sum   u128
		hours map[hourKey]struct{}
	}
	past := map[string]*acc{}
	current := map[string]u128{}
	for _, d := range st.Days {
		for _, b := range d.Buckets {
			total := bucketTotalPositive(b)
			if total.isZero() {
				continue
			}
			at := time.Unix(b.Minute, 0).In(loc)
			if at.Hour() != hour {
				continue
			}
			day := at.Format(time.DateOnly)
			_, atOffset := at.Zone()
			if day == today {
				if atOffset != nowOffset {
					continue
				}
				current[b.Model] = current[b.Model].addU128(total)
			} else if day >= from && day < today {
				a := past[b.Model]
				if a == nil {
					a = &acc{hours: map[hourKey]struct{}{}}
					past[b.Model] = a
				}
				a.sum = a.sum.addU128(total)
				a.hours[hourKey{day, atOffset}] = struct{}{}
			}
		}
	}
	models := make([]string, 0, len(current))
	for model := range current {
		models = append(models, model)
	}
	slices.Sort(models)
	var out []Notice
	for _, model := range models {
		cur := current[model]
		a := past[model]
		if a == nil || len(a.hours) == 0 {
			continue
		}
		if !exceedsSpike(cur, a.sum, len(a.hours)) {
			continue
		}
		mean := a.sum.float64() / float64(len(a.hours))
		key := "spike:" + model
		if sent[key] {
			continue
		}
		if en {
			out = append(out, Notice{
				Key:   key,
				Title: fmt.Sprintf("Unusual hourly usage for model %s", modelName(model, true)),
				Body:  fmt.Sprintf("%s tokens this hour, %.0fx the 7-day average for this hour.", comma(cur.clampInt64()), cur.float64()/mean),
			})
		} else {
			out = append(out, Notice{
				Key:   key,
				Title: fmt.Sprintf("模型 %s 本小时用量异常", modelName(model, false)),
				Body:  fmt.Sprintf("本小时 %s，是过去 7 天同一小时均值的 %.0f 倍。", comma(cur.clampInt64()), cur.float64()/mean),
			})
		}
	}
	return out
}

// Derive the counting window and the next reset from the same local date.
// Work with calendar labels in UTC so clock changes cannot move a boundary.
func (b Budget) status(st *store.State, now time.Time, loc *time.Location) Status {
	y, m, day := now.In(loc).Date()
	date := time.Date(y, m, day, 0, 0, 0, 0, time.UTC)
	start, days := date, 1
	if b.Span == Weekly {
		sinceMonday := (int(date.Weekday()) + 6) % 7
		start, days = date.AddDate(0, 0, -sinceMonday), 7
	}
	from, today := start.Format(time.DateOnly), date.Format(time.DateOnly)
	s := Status{Budget: b, ResetsOn: start.AddDate(0, 0, days).Format(time.DateOnly)}
	valid := b.Limit > 0
	overflowed := false
	if st != nil {
		for _, d := range st.Days {
			if len(d.Date) != len(time.DateOnly) || d.Date < from || d.Date > today {
				continue
			}
			if _, err := time.Parse(time.DateOnly, d.Date); err != nil {
				continue
			}
			for _, bk := range d.Buckets {
				if b.Model != "" && b.Model != bk.Model {
					continue
				}
				for _, n := range [...]int64{bk.Input, bk.CacheWrite, bk.CacheRead, bk.Output} {
					if n < 0 {
						valid = false
						if !overflowed {
							if s.Used < 0 && n < math.MinInt64-s.Used {
								s.Used = math.MinInt64
							} else {
								s.Used += n
							}
						}
						continue
					}
					if overflowed || (s.Used >= 0 && n > math.MaxInt64-s.Used) {
						valid = false
						overflowed = true
						s.Used = math.MaxInt64
						continue
					}
					s.Used += n
				}
			}
		}
	}
	if b.Limit > 0 {
		s.Ratio = float64(s.Used) / float64(b.Limit)
	}
	if valid {
		s.Balance = &Balance{Remaining: max(0, b.Limit-s.Used), OverBy: max(0, s.Used-b.Limit)}
	}
	return s
}

func isEnglish(locale string) bool {
	l := strings.ToLower(strings.TrimSpace(locale))
	return l == "en" || strings.HasPrefix(l, "en-") || strings.HasPrefix(l, "en_")
}

func budgetTitle(b Budget, reached, en bool) string {
	if en {
		span := "Today's"
		if b.Span == Weekly {
			span = "This week's"
		}
		who := "all models"
		if b.Model != "" {
			who = "model " + modelName(b.Model, true)
		}
		if reached {
			return fmt.Sprintf("%s budget for %s reached", span, who)
		}
		return fmt.Sprintf("%s budget for %s is 80%% used", span, who)
	}
	span := "今日"
	if b.Span == Weekly {
		span = "本周"
	}
	who := "全部模型"
	if b.Model != "" {
		who = "模型 " + modelName(b.Model, false)
	}
	word := "已用了八成"
	if reached {
		word = "已用完"
	}
	return fmt.Sprintf("%s%s的预算%s", span, who, word)
}

func budgetBody(b Budget, used int64, en bool) string {
	if en {
		word := "today"
		if b.Span == Weekly {
			word = "this week"
		}
		return fmt.Sprintf("Used %s / %s tokens %s.", comma(used), comma(b.Limit), word)
	}
	word := "今日"
	if b.Span == Weekly {
		word = "本周"
	}
	return fmt.Sprintf("%s已用 %s / %s token。", word, comma(used), comma(b.Limit))
}

// modelName is a model with no name shown as such, rather than as an empty string.
func modelName(model string, en bool) string {
	if model == "" {
		if en {
			return "(unnamed)"
		}
		return "（未命名）"
	}
	return model
}

// comma groups a number in thousands, for the notification text.
func comma(n int64) string {
	neg := n < 0
	var mag uint64
	if neg {
		mag = uint64(-(n + 1)) + 1
	} else {
		mag = uint64(n)
	}
	s := strconv.FormatUint(mag, 10)
	out := make([]byte, 0, len(s)+len(s)/3+1)
	if neg {
		out = append(out, '-')
	}
	for i, c := range s {
		if i > 0 && (len(s)-i)%3 == 0 {
			out = append(out, ',')
		}
		out = append(out, byte(c))
	}
	return string(out)
}

// update holds the directory lock from the initial read through the atomic rename.
// The assistant and the extension open separate handles, each with its own mutex.
func (f *File) update(change func(*State) bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	unlock, err := store.LockDir(f.dir)
	if err != nil {
		return err
	}
	defer unlock()
	st, err := f.loadLocked()
	if err != nil || !change(st) {
		return err
	}
	return f.saveLocked(st)
}

func (f *File) loadLocked() (*State, error) {
	if f.dir == "" {
		if f.mem == nil {
			return &State{Format: format}, nil
		}
		cp := &State{
			Format:  f.mem.Format,
			Budgets: append([]Budget{}, f.mem.Budgets...),
			Sent:    append([]Alert{}, f.mem.Sent...),
		}
		return cp, nil
	}
	raw, err := store.ReadFileBounded(f.path(), maxBudgetBytes)
	if errors.Is(err, os.ErrNotExist) {
		return &State{Format: format}, nil
	}
	if errors.Is(err, store.ErrFileTooLarge) {
		return nil, fmt.Errorf("预算文件 %s 超过大小限制，已拒绝读取", fileName)
	}
	if errors.Is(err, store.ErrNotRegularFile) {
		return nil, fmt.Errorf("预算文件 %s 不是普通文件，已拒绝读取", fileName)
	}
	if err != nil {
		return nil, fmt.Errorf("无法读取预算文件 %s：%w", fileName, err)
	}
	// A write replaces the whole document. Reject fields we cannot round-trip,
	// including unknown fields inside a budget or a sent alert.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var st State
	if err := dec.Decode(&st); err != nil {
		return nil, fmt.Errorf("预算文件 %s 不能解析，已拒绝读取：%w", fileName, err)
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return nil, errors.New("unexpected data after the budget document")
	}
	if st.Format != format {
		return nil, fmt.Errorf("预算文件 %s 的格式是 %d，只能读取格式 %d", fileName, st.Format, format)
	}
	// Edits and alert keys both assume one limit per model and span, and only day/week spans are understood.
	seen := make(map[string]bool, len(st.Budgets))
	for _, b := range st.Budgets {
		if b.Span != Daily && b.Span != Weekly {
			return nil, fmt.Errorf("预算文件 %s 含有不支持的周期 %q，已拒绝读取", fileName, b.Span)
		}
		id := b.ID()
		if seen[id] {
			return nil, errors.New("duplicate budget for the same model and span")
		}
		seen[id] = true
	}
	return &st, nil
}

func (f *File) saveLocked(st *State) error {
	st.Format = format
	if st.Budgets == nil {
		st.Budgets = []Budget{}
	}
	if st.Sent == nil {
		st.Sent = []Alert{}
	}
	if f.dir == "" {
		f.mem = &State{
			Format:  st.Format,
			Budgets: append([]Budget{}, st.Budgets...),
			Sent:    append([]Alert{}, st.Sent...),
		}
		return nil
	}
	out, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	out = append(out, '\n')
	if int64(len(out)) > maxBudgetBytes {
		return fmt.Errorf("预算文件 %s 超过大小限制，未写入：%w", fileName, store.ErrFileTooLarge)
	}
	if info, err := os.Lstat(f.path()); err == nil && info.IsDir() {
		return fmt.Errorf("无法写入预算文件 %s：路径是一个目录", fileName)
	}
	if err := os.MkdirAll(f.dir, 0o700); err != nil {
		return fmt.Errorf("无法创建预算目录：%w", store.WithoutPath(err))
	}
	if err := pluginkit.WriteFileAtomic(f.path(), out, 0o600); err != nil {
		return fmt.Errorf("无法写入预算文件 %s：%w", fileName, store.WithoutPath(err))
	}
	return nil
}

func (f *File) path() string { return filepath.Join(f.dir, fileName) }

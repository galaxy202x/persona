package remoteimage

import (
	"bytes"
	"cmp"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// diskCache keeps sources and the sizes drawn from them, one file each named by its key: a first line "<type> <width>
// <height>", then the bytes. A key may put its file one directory down ("<sub>/<hash>", inSub: a source's own), all of
// them under the one cap. It is a cache, not state: the directory may be deleted at any time. A read marks the file
// used (its modification time); past max bytes the least recently used go until it holds 80% of max. A nil
// *diskCache keeps nothing.
type diskCache struct {
	dir  string
	max  int64
	logf func(string, ...any)

	mu      sync.Mutex
	counted bool  // total was read from the directory
	total   int64 // bytes in the directory, as far as this process knows
}

func (c *diskCache) path(k string) string { return filepath.Join(c.dir, filepath.FromSlash(k)) }

// validSub says whether sub may name a subdirectory of the cache: "" (none), or a plain name of letters, digits and
// ".-_" that is not hidden (the cache's own temporary files start with a dot) and not "." or "..".
func validSub(sub string) bool {
	if sub == "" {
		return true
	}
	if len(sub) > 64 || sub[0] == '.' {
		return false
	}
	for _, r := range sub {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-' || r == '_') {
			return false
		}
	}
	return true
}

// inSub is key k kept in sub ("" the cache's own directory).
func inSub(sub, k string) string {
	if sub == "" {
		return k
	}
	return sub + "/" + k
}

// image is the file under k, or nil.
func (c *diskCache) image(k string) *Image {
	if c == nil {
		return nil
	}
	data, err := os.ReadFile(c.path(k))
	if err != nil {
		return nil
	}
	nl := bytes.IndexByte(data, '\n')
	if nl < 0 {
		return nil
	}
	img := &Image{}
	if _, err := fmt.Sscanf(string(data[:nl]), "%s %d %d", &img.Type, &img.Width, &img.Height); err != nil {
		return nil
	}
	img.Data = data[nl+1:]
	now := time.Now()
	_ = os.Chtimes(c.path(k), now, now)
	return img
}

// put keeps img under k, then trims the directory if it went over max.
func (c *diskCache) put(k string, img *Image) {
	if c == nil {
		return
	}
	dir := filepath.Dir(c.path(k))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		c.logf("remote images: cache: %v", err)
		return
	}
	head := fmt.Sprintf("%s %d %d\n", img.Type, img.Width, img.Height)
	tmp, err := os.CreateTemp(dir, ".put-*")
	if err != nil {
		c.logf("remote images: cache: %v", err)
		return
	}
	_, err = tmp.WriteString(head)
	if err == nil {
		_, err = tmp.Write(img.Data)
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), c.path(k))
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		c.logf("remote images: cache: %v", err)
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.counted {
		c.total, c.counted = c.size(), true
	} else {
		c.total += int64(len(head) + len(img.Data))
	}
	if c.total > c.max {
		c.trim()
	}
}

type cached struct {
	name string
	size int64
	used time.Time
}

// list is every kept file, those one directory down too (named "<sub>/<file>"), skipping dot-prefixed staging files.
func (c *diskCache) list() []cached {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return nil
	}
	out := make([]cached, 0, len(entries))
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), ".") {
			continue
		}
		if e.IsDir() {
			sub, err := os.ReadDir(filepath.Join(c.dir, e.Name()))
			if err != nil {
				continue
			}
			for _, f := range sub {
				if strings.HasPrefix(f.Name(), ".") {
					continue
				}
				if info, err := f.Info(); err == nil && info.Mode().IsRegular() {
					out = append(out, cached{e.Name() + "/" + f.Name(), info.Size(), info.ModTime()})
				}
			}
			continue
		}
		if info, err := e.Info(); err == nil && info.Mode().IsRegular() {
			out = append(out, cached{e.Name(), info.Size(), info.ModTime()})
		}
	}
	return out
}

// drop removes sub's directory and all it keeps (a source that is gone).
func (c *diskCache) drop(sub string) {
	if c == nil || sub == "" || !validSub(sub) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := os.RemoveAll(filepath.Join(c.dir, sub)); err != nil {
		c.logf("remote images: cache: %v", err)
	}
	c.counted = false // counted again from the directory by the next put
}

func (c *diskCache) size() int64 {
	var n int64
	for _, f := range c.list() {
		n += f.size
	}
	return n
}

// trim removes the least recently used files until the directory holds 80% of max (counted again from the
// directory, so files removed by hand or another process are not counted twice).
func (c *diskCache) trim() {
	files := c.list()
	slices.SortFunc(files, func(a, b cached) int {
		return cmp.Or(a.used.Compare(b.used), strings.Compare(a.name, b.name))
	})
	var total int64
	for _, f := range files {
		total += f.size
	}
	goal := c.max * 8 / 10
	for _, f := range files {
		if total <= goal {
			break
		}
		if err := os.Remove(c.path(f.name)); err == nil || os.IsNotExist(err) {
			total -= f.size
		}
	}
	c.total = total
}

const (
	limiterSweepAbove = 256
	limiterMaxBuckets = 4096
)

// limiter allows each caller n events per window, as a bucket that refills evenly; callers not seen for a window are
// forgotten, and tracked caller keys are bounded by limiterMaxBuckets.
type limiter struct {
	n          float64
	window     time.Duration
	now        func() time.Time
	sweepAbove int
	maxBuckets int

	mu         sync.Mutex
	buckets    map[string]*bucket
	swept      time.Time
	nextExpiry time.Time // conservative lower bound on earliest bucket expiry (min(v.at) + window)
}

type bucket struct {
	tokens float64
	at     time.Time
}

func newLimiter(n int, window time.Duration, now func() time.Time) *limiter {
	return &limiter{
		n:          float64(n),
		window:     window,
		now:        now,
		sweepAbove: limiterSweepAbove,
		maxBuckets: limiterMaxBuckets,
		buckets:    map[string]*bucket{},
	}
}

// take spends one of caller's events: false, with how long until the next, when none is left.
func (l *limiter) take(caller string) (time.Duration, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	rate := l.n / l.window.Seconds() // per second
	sweepAbove := l.sweepAbove
	if sweepAbove <= 0 {
		sweepAbove = limiterSweepAbove
	}
	maxBuckets := l.maxBuckets
	if maxBuckets <= 0 {
		maxBuckets = limiterMaxBuckets
	}
	b := l.buckets[caller]
	if b == nil {
		atCap := len(l.buckets) >= maxBuckets
		if len(l.buckets) > sweepAbove || atCap {
			steppedBack := !l.swept.IsZero() && now.Before(l.swept)
			needSweep := l.swept.IsZero() || now.Sub(l.swept) >= l.window || steppedBack ||
				(atCap && (l.nextExpiry.IsZero() || now.After(l.nextExpiry)))
			if needSweep {
				l.swept = now
				var minAt time.Time
				for k, v := range l.buckets {
					if now.Sub(v.at) > l.window {
						delete(l.buckets, k)
						continue
					}
					if now.Before(v.at) {
						v.at = now
					}
					if minAt.IsZero() || v.at.Before(minAt) {
						minAt = v.at
					}
				}
				if minAt.IsZero() {
					l.nextExpiry = time.Time{}
				} else {
					l.nextExpiry = minAt.Add(l.window)
				}
			}
		}
		if len(l.buckets) >= maxBuckets {
			return max(time.Second, time.Duration(float64(time.Second)/rate)), false
		}
		b = &bucket{tokens: l.n, at: now}
		l.buckets[caller] = b
		if exp := now.Add(l.window); l.nextExpiry.IsZero() || exp.Before(l.nextExpiry) {
			l.nextExpiry = exp
		}
	}
	if elapsed := now.Sub(b.at); elapsed > 0 {
		b.tokens = min(l.n, b.tokens+elapsed.Seconds()*rate)
		b.at = now
	} else if elapsed < 0 {
		b.at = now
		if exp := now.Add(l.window); l.nextExpiry.IsZero() || exp.Before(l.nextExpiry) {
			l.nextExpiry = exp
		}
	}
	if b.tokens < 1 {
		wait := time.Duration(math.Ceil((1 - b.tokens) / rate * float64(time.Second)))
		if wait <= 0 {
			wait = time.Nanosecond
		}
		return wait, false
	}
	b.tokens--
	return 0, true
}

package causaltrace

import (
	"bufio"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"sync"
	"time"
)

const sampleLogBytes = 2 << 20

type sampleLog struct {
	path      string
	process   Process
	queue     chan Span
	done      chan struct{}
	closeOnce sync.Once
}

func (l *sampleLog) stop() {
	l.closeOnce.Do(func() { close(l.queue) })
	<-l.done
}

// StartSampleLog enables persistence for a serving hub or manager process.
func StartSampleLog(home string, process Process) func() {
	return Default().EnableSampleLog(filepath.Join(home, "logs", "trace-samples.jsonl"), process)
}

// EnableSampleLog attaches a best-effort writer for exceptional spans. The
// returned function detaches it and drains pending writes at shutdown.
// A built-in manager can share the hub's home. Each reports its own samples.
func (r *Ring) EnableSampleLog(path string, process Process) func() {
	if r == nil {
		return func() {}
	}
	l := &sampleLog{path: path, process: process, queue: make(chan Span, sampleCapacity), done: make(chan struct{})}
	r.mu.Lock()
	prev := r.log
	r.log = l
	r.mu.Unlock()
	if prev != nil {
		prev.stop()
	}
	go func() {
		defer close(l.done)
		for s := range l.queue {
			l.append(s)
		}
	}()
	return func() {
		r.mu.Lock()
		if r.log == l {
			r.log = nil
		}
		r.mu.Unlock()
		l.stop()
	}
}

// Only bounded Span metadata crosses the disk boundary. Keep the wire names
// local so the node's tracing library needs no manager protocol dependencies.
type sampleRecord struct {
	TraceID   string       `json:"trace_id"`
	SpanID    string       `json:"span_id"`
	Parent    string       `json:"parent_span_id,omitempty"`
	Lineage   string       `json:"lineage_id,omitempty"`
	Process   string       `json:"process"`
	Instance  string       `json:"instance,omitempty"`
	Component string       `json:"component,omitempty"`
	Method    string       `json:"method"`
	Started   time.Time    `json:"started_at"`
	Duration  int64        `json:"duration_ms"`
	Status    string       `json:"status"`
	ErrorCode string       `json:"error_code,omitempty"`
	Links     []sampleLink `json:"links,omitempty"`
	Tags      []sampleTag  `json:"tags,omitempty"`
}
type sampleLink struct {
	Trace string `json:"trace_id"`
	Span  string `json:"span_id"`
}
type sampleTag struct {
	Key   string `json:"key"`
	Value string `json:"value"`
}

func (l *sampleLog) append(s Span) {
	rec := sampleRecord{TraceID: s.trace, SpanID: s.span, Parent: s.parent, Lineage: s.lineage,
		Process: s.proc.String(), Instance: s.instance, Component: s.component, Method: s.method,
		Started: s.startedAt, Duration: s.durationMS, Status: s.stat.String(), ErrorCode: s.errCode}
	for _, v := range s.links {
		rec.Links = append(rec.Links, sampleLink{v.trace, v.span})
	}
	for _, v := range s.tags {
		rec.Tags = append(rec.Tags, sampleTag{v.key, v.val})
	}
	b, err := json.Marshal(rec)
	if err != nil || len(b) >= sampleLogBytes {
		return
	}
	dir := filepath.Dir(l.path)
	if os.MkdirAll(dir, 0700) != nil {
		return
	}
	unlock, err := lockSampleDir(dir)
	if err != nil {
		return
	}
	defer unlock()
	info, err := os.Stat(l.path)
	if err != nil && !os.IsNotExist(err) {
		return
	}
	if info != nil && info.Size()+int64(len(b)+1) > sampleLogBytes {
		if os.Rename(l.path, l.path+".1") != nil {
			return
		}
	}
	f, err := os.OpenFile(l.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return
	}
	defer f.Close()
	_, _ = f.Write(append(b, '\n'))
}

func (l *sampleLog) read(visit func(Span)) {
	cutoff := time.Now().Add(-7 * 24 * time.Hour)
	for _, path := range []string{l.path, l.path + ".1"} {
		f, err := os.Open(path)
		if err != nil {
			continue
		}
		scan := bufio.NewScanner(io.LimitReader(f, sampleLogBytes))
		for scan.Scan() {
			var rec sampleRecord
			if json.Unmarshal(scan.Bytes(), &rec) != nil || rec.Process != l.process.String() || rec.Started.Before(cutoff) || !ValidTraceID(rec.TraceID) || !validSpanID(rec.SpanID) {
				continue
			}
			var links []Link
			for _, v := range rec.Links {
				links = append(links, Link{v.Trace, v.Span})
			}
			var tags []Tag
			for _, v := range rec.Tags {
				tags = append(tags, Tag{v.Key, v.Value})
			}
			s := NewSpan(rec.TraceID, rec.SpanID, rec.Parent, rec.Lineage, links, l.process, rec.Instance, rec.Component, rec.Method, rec.Started, rec.Duration, SpanStatus{rec.Status}, rec.ErrorCode, tags)
			if exceptional(s) {
				visit(s)
			}
		}
		f.Close()
	}
}

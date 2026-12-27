package assistant

import (
	"bufio"
	"bytes"
	"io"
	"os"
	"slices"
	"sync"

	"github.com/nwverse/persona/server/internal/transcript"
	"github.com/nwverse/persona/server/internal/transcript/bgmatch"
)

const (
	bgMetaRefusal uint8 = 1 << iota
	bgMetaNaming
	bgMetaSpeed
	bgMetaModelSet
)

// BackgroundMatch is built lazily so short-lived CLI invocations (personad hook) pay zero startup cost.
var BackgroundMatch = sync.OnceValue(func() *bgmatch.Matcher {
	return bgmatch.New(slices.Concat(BackgroundMarkers, transcript.GoalMarkers, transcript.UltracodeMarkers, transcript.PlanMarkers))
})

// bgMetaMatch groups refusal, naming, speed and model-switch markers into one byte-class table so ScanBackground
// scans non-matching lines once instead of running 13 separate bytes.Contains passes.
var bgMetaMatch = sync.OnceValue(func() *bgmatch.Matcher {
	return bgmatch.NewGroups(transcript.ModelRefusalMarkers, transcript.NamingMarkers, transcript.SpeedMarkers, transcript.ClaudeModelSetMarkers)
})

// BackgroundMarkers name the lines that can start or finish a background task; ScanBackground looks for them together with
// transcript's goal, ultracode and plan markers (BackgroundMatch).
var BackgroundMarkers = [][]byte{[]byte("ScheduleWakeup"), []byte("Next wakeup scheduled"), []byte("CronCreate"), []byte("CronDelete"), []byte("task_fire"),
	[]byte("run_in_background"), []byte("in background with ID"), []byte("moved to the background"), []byte("manually ba"), []byte("Async agent launched"),
	[]byte("task-notification"), []byte(`"name":"Agent"`), []byte(`"name":"Task"`), []byte(`"TaskStop"`), []byte(`"Kill`),
	[]byte(`"name":"Workflow"`), []byte("Workflow launched in background"), []byte(`"name":"Monitor"`), []byte("Monitor started")}

// bgReaders are ScanBackground's 256 KiB buffers: every session list scans each growing transcript, and a fresh
// buffer per scan was nearly all the bytes it allocated.
var bgReaders = sync.Pool{New: func() any { return bufio.NewReaderSize(nil, 256<<10) }}

// ScanBackground reads the marker lines between *off and size into m, streamed (the first look at a 300 MB
// transcript once held all of it in memory). A last line not complete yet is read next time.
func ScanBackground(f *os.File, off *int64, m *transcript.Meta, size int64) {
	r := bgReaders.Get().(*bufio.Reader)
	r.Reset(io.NewSectionReader(f, *off, size-*off))
	defer func() {
		r.Reset(nil) // drop the file; what m keeps of a line is a copy (below)
		bgReaders.Put(r)
	}()
	var lines bgmatch.Lines
	match, metaMatch := BackgroundMatch(), bgMetaMatch()
	for {
		line, n, err := lines.Read(r)
		if err != nil {
			return
		}
		*off += n
		if line == nil {
			continue
		}
		// Split rows only need the notification marker and the existing fallback and naming observers.
		mask := bgMetaRefusal | bgMetaNaming
		hit, pending := false, false
		if len(line) > r.Size() {
			hit = bytes.Contains(line, bgmatch.NotificationMarker)
		} else {
			mask, hit = metaMatch.Mask(line), match.Match(line)
			// Plan and Stop result lines name only the pending call's id.
			pending = ContainsAny(line, m.PlanPending()) || ContainsAny(line, m.BackgroundPending())
		}
		raw := bytes.TrimSuffix(line, []byte("\n"))
		if bgmatch.ParseEligible(line, hit, pending) {
			// The parser retains raw records beyond the lifetime of both reusable buffers (#8440).
			transcript.ParseLine(0, bytes.Clone(raw), m)
		} else if m.ModelFallback != nil || mask&bgMetaRefusal != 0 {
			m.ObserveModelFallback(raw)
		}
		if mask&bgMetaNaming != 0 {
			m.ObserveNamingMetadata(line)
		}
		if mask&bgMetaSpeed != 0 {
			m.ObserveSpeed(line)
		}
		if mask&bgMetaModelSet != 0 {
			m.ObserveClaudeModelSet(line)
		}
	}
}

// ContainsAny reports whether b holds any of subs.
func ContainsAny(b []byte, subs [][]byte) bool {
	for _, s := range subs {
		if bytes.Contains(b, s) {
			return true
		}
	}
	return false
}

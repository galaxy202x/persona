package causaltrace_test

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/causaltrace"
)

func traceSample(n int, at time.Time, component, method string, ms int64, status causaltrace.SpanStatus) causaltrace.Span {
	tag, _ := causaltrace.NewTag("operation", "token=private-value")
	return causaltrace.NewSpan("4bf92f3577b34da6a3ce929d0e0e4736", fmt.Sprintf("%016x", n), "", "lin_probe", nil, causaltrace.ProcessHub, "hub", component, method, at, ms, status, "", []causaltrace.Tag{tag})
}

func TestRingHeartbeatThresholdAndFiltering(t *testing.T) {
	for _, probe := range [][2]string{{"bus", "assistant.health_deep"}, {"http", "GET /api/v1/health"}, {"http", "GET /api/v1/health/deep"}, {"http", "GET /api/v1/ready"}} {
		r := causaltrace.NewRing(3)
		now := time.Now()
		r.Record(traceSample(1, now, "http", "GET /api/v1/health/history", 1, causaltrace.StatusOK))
		for i := range 5 {
			r.Record(traceSample(i+4, now, probe[0], probe[1], 999, causaltrace.StatusOK))
		}
		r.Record(traceSample(2, now, probe[0], probe[1], 1000, causaltrace.StatusOK))
		r.Record(traceSample(3, now, probe[0], probe[1], 2, causaltrace.StatusError))
		if _, n, lost := r.Stats(); n != 3 || lost != 0 {
			t.Fatalf("%v count %d lost %d", probe, n, lost)
		}
		if got, cut := r.Query("", 1); cut || len(got) != 1 || causaltrace.IsHeartbeatSpan(got[0]) {
			t.Fatalf("recent %v", got)
		}
		if got, _ := r.Query("lin_probe", 3); len(got) != 3 {
			t.Fatal("exact query omitted probes")
		}
		got, cut, _, _ := r.QueryFiltered("", 3, causaltrace.QueryFilter{IncludeHealth: true, ErrorsOnly: true})
		if cut || len(got) != 1 || got[0].Status() != causaltrace.StatusError {
			t.Fatalf("errors %v", got)
		}
	}
}

func TestRingRecentSamplesBeforeLimit(t *testing.T) {
	r := causaltrace.NewRing(1)
	now := time.Now()
	r.Record(traceSample(1, now, "bus", "failed", 500, causaltrace.StatusError))
	r.Record(traceSample(2, now.Add(time.Second), "bus", "slow", 5000, causaltrace.StatusOK))
	r.Record(traceSample(3, now.Add(2*time.Second), "bus", "fast", 1, causaltrace.StatusOK))
	if got, cut := r.Query("", 2); !cut || len(got) != 2 || got[1].Method() != "slow" {
		t.Fatalf("recent %v", got)
	}
	got, cut, _, _ := r.QueryFiltered("", 1, causaltrace.QueryFilter{ErrorsOnly: true, MinDurationMS: 500})
	if cut || len(got) != 1 || got[0].Method() != "failed" {
		t.Fatalf("errors %v", got)
	}
	got, cut, _, _ = r.QueryFiltered("", 1, causaltrace.QueryFilter{MinDurationMS: 501})
	if cut || len(got) != 1 || got[0].Method() != "slow" {
		t.Fatalf("slow %v", got)
	}
}

func TestSampleLogRestartRotationAndRetention(t *testing.T) {
	path := filepath.Join(t.TempDir(), "logs", "trace-samples.jsonl")
	r := causaltrace.NewRing(1)
	stop := r.EnableSampleLog(path, causaltrace.ProcessHub)
	now := time.Now().UTC()
	failed := traceSample(1, now, "bus", "failed", 1, causaltrace.StatusError)
	r.Record(failed)
	r.Record(traceSample(2, now.Add(-8*24*time.Hour), "bus", "expired", 5000, causaltrace.StatusOK))
	r.Record(traceSample(3, now, "bus", "fast", 4999, causaltrace.StatusOK))
	stop()
	data, err := os.ReadFile(path)
	if err != nil || bytes.Count(data, []byte("\n")) != 2 || bytes.Contains(data, []byte("private-value")) || bytes.Contains(data, []byte("fast")) {
		t.Fatalf("unexpected log %q %v", data, err)
	}
	if err := os.Truncate(path, 2<<20); err != nil {
		t.Fatal(err)
	}
	stop = r.EnableSampleLog(path, causaltrace.ProcessHub)
	r.Record(traceSample(4, now.Add(time.Second), "bus", "slow", 5000, causaltrace.StatusOK))
	stop()
	for _, f := range []string{path, path + ".1"} {
		if info, err := os.Stat(f); err != nil || info.Size() > 2<<20 || info.Mode().Perm()&0077 != 0 {
			t.Fatalf("file %v %v", info, err)
		}
	}
	manager := causaltrace.NewRing(1)
	defer manager.EnableSampleLog(path, causaltrace.ProcessManager)()
	if got, _ := manager.Query("", 2); len(got) != 0 {
		t.Fatal("manager reported hub samples")
	}
	fresh := causaltrace.NewRing(1)
	defer fresh.EnableSampleLog(path, causaltrace.ProcessHub)()
	got, cut, earliest, _ := fresh.QueryFiltered("", 2, causaltrace.QueryFilter{})
	if cut || len(got) != 2 || got[0].Method() != "slow" || got[1].Method() != "failed" || earliest == nil || !earliest.Equal(now) {
		t.Fatalf("restart %v earliest %v", got, earliest)
	}
	fresh.Record(failed)
	if got, cut := fresh.Query("lin_probe", 2); cut || len(got) != 2 || got[0].Method() != "failed" {
		t.Fatalf("merged %v", got)
	}
}

func TestSampleLogConcurrentAndUnavailable(t *testing.T) {
	dir := t.TempDir()
	for _, path := range []string{filepath.Join(dir, "samples"), dir} {
		r := causaltrace.NewRing(2)
		stop := r.EnableSampleLog(path, causaltrace.ProcessHub)
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				r.Record(traceSample(i+1, time.Now(), "bus", "failed", 1, causaltrace.StatusError))
				r.Query("", 10)
			})
		}
		wg.Wait()
		stop()
		if got, _ := r.Query("", 10); len(got) != 8 {
			t.Fatalf("lost in-memory records: %d", len(got))
		}
	}
}

func TestEnableSampleLogNilIdempotentAndReplace(t *testing.T) {
	dir := t.TempDir()
	var nilRing *causaltrace.Ring
	nilStop := nilRing.EnableSampleLog(filepath.Join(dir, "nil.jsonl"), causaltrace.ProcessHub)
	nilStop()
	nilStop()

	r := causaltrace.NewRing(4)
	path1 := filepath.Join(dir, "first.jsonl")
	path2 := filepath.Join(dir, "second.jsonl")
	now := time.Now().UTC()

	stop1 := r.EnableSampleLog(path1, causaltrace.ProcessHub)
	r.Record(traceSample(1, now, "bus", "first_err", 1, causaltrace.StatusError))

	// Replacing the attached writer must drain and close the previous writer cleanly.
	stop2 := r.EnableSampleLog(path2, causaltrace.ProcessHub)
	if data, err := os.ReadFile(path1); err != nil || !bytes.Contains(data, []byte("first_err")) {
		t.Fatalf("replaced sample log was not drained: %q %v", data, err)
	}

	// Stopping the replaced handle after replacement must be a safe no-op.
	stop1()
	stop1()

	r.Record(traceSample(2, now.Add(time.Second), "bus", "second_err", 1, causaltrace.StatusError))

	// Calling the active stop handle concurrently and repeatedly must be idempotent.
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() { stop2() })
	}
	wg.Wait()
	stop2()

	if data, err := os.ReadFile(path2); err != nil || !bytes.Contains(data, []byte("second_err")) {
		t.Fatalf("replacement sample log missing span: %q %v", data, err)
	}
}

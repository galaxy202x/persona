package store

import (
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestTranscriptConcurrentDeleteAndAppend(t *testing.T) {
	dir := t.TempDir()
	st, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	meetings := filepath.Join(dir, "meetings")
	entry := TranscriptEntry{Speaker: "Alice", Text: "hello", At: time.Date(2026, 12, 28, 6, 0, 0, 0, time.UTC)}
	if err := st.AppendMeetingTranscript("mt_race", entry); err != nil {
		t.Fatalf("seed append failed: %v", err)
	}
	for i := 0; i < 100; i++ {
		if err := os.RemoveAll(meetings); err != nil {
			t.Fatal(err)
		}
		start := make(chan struct{})
		var wg sync.WaitGroup
		ops := []func() error{
			func() error { return st.DeleteMeetingTranscript("mt_race") },
			func() error { return st.DeleteMeetingTranscript("mt_race") },
			func() error { return st.AppendMeetingTranscript("mt_race", entry) },
		}
		for _, op := range ops {
			wg.Add(1)
			go func(fn func() error) {
				defer wg.Done()
				<-start
				_ = fn()
			}(op)
		}
		close(start)
		wg.Wait()
	}
}

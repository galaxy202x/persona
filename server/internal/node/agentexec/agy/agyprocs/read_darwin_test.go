//go:build darwin

package agyprocs

import (
	"reflect"
	"testing"
	"time"
)

func TestParseLine(t *testing.T) {
	at := time.Date(2026, 12, 2, 4, 10, 1, 0, time.UTC).UnixMilli()
	for line, want := range map[string]process{
		"    1 Wed Dec  2 04:10:01 2026     /sbin/launchd":         {pid: 1, at: at, names: []string{"/sbin/launchd"}},
		"90412 Wed Dec  2 04:10:01 2026     /Applications/A B/agy": {pid: 90412, at: at, names: []string{"/Applications/A B/agy"}},
	} {
		if got, err := parseLine(line); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %+v, %v", line, got, err)
		}
	}
	for _, line := range []string{"", "x Wed Dec  2 04:10:01 2026 /bin/agy", "12 not a time at all, but /bin/agy", "12 Wed Dec"} {
		if got, err := parseLine(line); err == nil {
			t.Errorf("%q is read as %+v", line, got)
		}
	}
}

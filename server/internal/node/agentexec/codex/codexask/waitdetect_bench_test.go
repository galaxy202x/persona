package codexask

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
)

func BenchmarkThreadFilterMetaAccepts(b *testing.B) {
	root := b.TempDir()
	foreign := filepath.Join(root, "foreign")
	if err := os.Mkdir(foreign, 0o700); err != nil {
		b.Fatal(err)
	}
	cutoff := time.Unix(1_700_000_000, 0).UTC()
	f := NewThreadFilter("pane", root, root, cutoff, nil, nil, localpath.SameDir)

	for _, tc := range []struct {
		name  string
		cwd   string
		mtime time.Time
	}{
		{name: "fresh exact", cwd: root, mtime: cutoff},
		{name: "fresh foreign", cwd: foreign, mtime: cutoff},
		{name: "stale foreign", cwd: foreign, mtime: cutoff.Add(-time.Second - time.Nanosecond)},
	} {
		b.Run(tc.name, func(b *testing.B) {
			b.ReportAllocs()
			for i := 0; i < b.N; i++ {
				_ = f.MetaAccepts(false, tc.cwd, tc.mtime)
			}
		})
	}
}

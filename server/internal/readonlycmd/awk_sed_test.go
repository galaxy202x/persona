package readonlycmd

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func TestAwkSedWorkspace(t *testing.T) {
	cwd := t.TempDir()
	for _, name := range []string{"data", "-report.txt", "-weird.txt", "-", "--", ".env"} {
		if err := os.WriteFile(filepath.Join(cwd, name), nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	check := func(want bool, cmds ...string) {
		t.Helper()
		for _, cmd := range cmds {
			raw, _ := json.Marshal(map[string]string{"command": cmd})
			if SafeForDispatch(raw, cwd) != want {
				t.Errorf("%q want allowed=%v", cmd, want)
			}
		}
	}
	check(true,
		`awk '{print label[NR > 1]}' data`,
		`awk '{printf "%s\n", m[$1 > 15]}' -`,
		`awk '{print}' - data -`,
		`awk -- '{print}' -report.txt`,
		`awk '{print}' -- -report.txt`,
		`awk -- '{print}' --`,
		`sed -n -- 1p -weird.txt`,
		`sed -n 1p -- -weird.txt`,
		`sed -n -- 1p --`,
		`sed -n 1p -`)
	check(false,
		`awk '{print a[x > 0] > "out.txt"}' data`,
		`awk '{print}' --`, `awk '{print}' - data .env`,
		`awk '{print}' -- OFS=x`, `awk -f data`, `awk '{print}' -f data`,
		`sed -n 1p --`, `sed -n -- 1p data .env`, `sed -i 1p data`, `sed -f data`)
	for _, name := range []string{"-", "--"} {
		path := filepath.Join(cwd, name)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(".env", path); err != nil {
			t.Fatal(err)
		}
	}
	check(false, `sed -n 1p -`, `sed -n -- 1p --`, `sed -n 1p -- data`, `sed -n -e 1p data --`, `awk -- '{print}' --`, `awk '{print}' -- -`, `awk '{print}' -- data`)
	check(true, `awk '{print}' -`, `sed -n -e 1p -- data`)
}

func TestAwkSedWorkspaceRapid(t *testing.T) {
	cwd := t.TempDir()
	rapid.Check(t, func(t *rapid.T) {
		prefix := rapid.SampledFrom([][]string{
			{"awk", "--", "1"}, {"awk", "-F:", "1", "--"},
			{"sed", "-n", "--", "1p"}, {"sed", "-e", "1p", "--"},
		}).Draw(t, "prefix")
		files := rapid.SliceOfN(rapid.SampledFrom([]string{"data", "-", "--", "-report.txt", ".env"}), 1, 5).Draw(t, "files")
		words := slices.Concat(prefix, files)
		want := true
		for _, f := range files {
			if f == ".env" {
				want = false
			}
		}
		if (scope{rootHint: cwd}).safeReadonlyFilterWithFiles(words, cwd) != want {
			t.Fatalf("%q want allowed=%v", words, want)
		}
		if (scope{stdinOnly: true}).safeReadonlyFilterWithFiles(words, cwd) {
			t.Fatalf("stdin-only policy accepted %q", words)
		}
	})
}

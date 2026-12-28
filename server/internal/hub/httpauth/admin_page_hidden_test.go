package httpauth

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"pgregory.net/rapid"
)

func TestAdminPageBlocksFilesInsideHiddenDirectories(t *testing.T) {
	dir := t.TempDir()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.MkdirAll(filepath.Join(dir, "admin", "assets", ".hidden"), 0o755))
	must(os.MkdirAll(filepath.Join(dir, "admin", ".git"), 0o755))
	must(os.MkdirAll(filepath.Join(dir, ".hidden"), 0o755))
	must(os.WriteFile(filepath.Join(dir, "admin", "index.html"), []byte("<html>admin</html>"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "admin", "assets", "ok.js"), []byte("console.log(2)"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "admin", "assets", ".hidden", "secret.js"), []byte("secret-admin-asset"), 0o644))
	must(os.WriteFile(filepath.Join(dir, "admin", ".git", "config"), []byte("[core]\nsecret=1\n"), 0o644))
	must(os.WriteFile(filepath.Join(dir, ".hidden", "leak.txt"), []byte("secret-root-leak"), 0o644))

	h := AdminPage(dir, nil)
	get := func(p string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, p, nil))
		return w
	}

	if w := get("/admin/assets/ok.js"); w.Code != http.StatusOK || w.Body.String() != "console.log(2)" {
		t.Fatalf("normal admin asset: %d %q", w.Code, w.Body.String())
	}

	for _, p := range []string{"/admin/.git/config", "/.hidden/leak.txt"} {
		w := get(p)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<html>admin</html>") {
			t.Fatalf("%s: got %d %q, want admin index fallback", p, w.Code, w.Body.String())
		}
		if strings.Contains(w.Body.String(), "secret") {
			t.Fatalf("%s leaked hidden directory content: %q", p, w.Body.String())
		}
	}

	if w := get("/admin/assets/.hidden/secret.js"); w.Code != http.StatusNotFound {
		t.Fatalf("/admin/assets/.hidden/secret.js: got %d %q, want 404", w.Code, w.Body.String())
	}
}

func TestHasHiddenPathSegment(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"", false},
		{"index.html", false},
		{"assets/a-1.js", false},
		{"v1.2/assets/app.min.js", false},
		{".env", true},
		{".git/HEAD", true},
		{"assets/.hidden/a.js", true},
		{"admin/assets/sub/.secret/x.js", true},
		{"admin/.git/config", true},
		{"..", true},
	}
	for _, tc := range cases {
		if got := HasHiddenPathSegment(tc.name); got != tc.want {
			t.Errorf("HasHiddenPathSegment(%q) = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestHasHiddenPathSegmentProperty(t *testing.T) {
	segGen := rapid.StringMatching(`[a-z0-9][a-z0-9._-]{0,6}`)
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 5).Draw(rt, "segments")
		segs := make([]string, n)
		hasDot := false
		for i := range segs {
			seg := segGen.Draw(rt, "seg")
			if rapid.Bool().Draw(rt, "hidden") {
				seg = "." + seg
				hasDot = true
			}
			segs[i] = seg
		}
		rel := strings.Join(segs, "/")
		if got := HasHiddenPathSegment(rel); got != hasDot {
			rt.Fatalf("HasHiddenPathSegment(%q) = %v, want %v", rel, got, hasDot)
		}

		const sentinel = "TOP_SECRET_VALUE"
		underAssets := rapid.Bool().Draw(rt, "underAssets")
		filePath := rel
		if underAssets {
			filePath = "admin/assets/" + rel
		}
		embedded := fstest.MapFS{
			"admin/index.html": {Data: []byte("<html>admin</html>")},
			filePath:           {Data: []byte(sentinel)},
		}
		w := httptest.NewRecorder()
		AdminPage(t.TempDir(), embedded).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/"+filePath, nil))
		if hasDot {
			if strings.Contains(w.Body.String(), sentinel) {
				rt.Fatalf("AdminPage leaked hidden path %q: %d %q", filePath, w.Code, w.Body.String())
			}
			if underAssets && w.Code != http.StatusNotFound {
				rt.Fatalf("hidden admin asset %q: got %d, want 404", filePath, w.Code)
			}
			if !underAssets && (w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "<html>admin</html>")) {
				rt.Fatalf("hidden admin route %q: got %d %q, want admin index", filePath, w.Code, w.Body.String())
			}
		} else if filePath != "admin/index.html" {
			if w.Code != http.StatusOK || w.Body.String() != sentinel {
				rt.Fatalf("visible file %q: got %d %q", filePath, w.Code, w.Body.String())
			}
		}
	})
}

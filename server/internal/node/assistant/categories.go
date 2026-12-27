package assistant

import (
	"crypto/rand"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/lazyre"
)

// CategoriesEnv is the environment variable carrying an assistant process's
// manager-attested information categories (#13246).
const CategoriesEnv = "PERSONA_CATEGORIES"

// categoryPattern is one information category name (lowercase ASCII letters, digits and underscores, starting with a
// letter: health, finance, relationships, emotion, legal_id, and future manager-versioned categories).
var categoryPattern = lazyre.New(`^[a-z][a-z0-9_]{0,31}$`)

// CategoriesValue normalizes cats into a sorted, deduplicated comma-separated value, or returns ok=false when any
// entry is not a valid category token (the caller then leaves PERSONA_CATEGORIES unset).
func CategoriesValue(cats []string) (string, bool) {
	if len(cats) == 0 {
		return "", true
	}
	out := make([]string, 0, len(cats))
	for _, c := range cats {
		if !categoryPattern.MatchString(c) {
			return "", false
		}
		if !slices.Contains(out, c) {
			out = append(out, c)
		}
	}
	slices.Sort(out)
	return strings.Join(out, ","), true
}

// CategoriesFromEnv extracts the PERSONA_CATEGORIES (value, known) state put into a spawned process's environment slice.
func CategoriesFromEnv(env []string) (string, bool) {
	for i := len(env) - 1; i >= 0; i-- {
		if v, ok := strings.CutPrefix(env[i], CategoriesEnv+"="); ok {
			return v, true
		}
	}
	return "", false
}

// CategoriesStricter reports whether want requires stricter category protection than have:
// either want is unknown while have was known, or want includes any category token absent from have.
// When have is already unknown (PERSONA_CATEGORIES absent), the process is already fail-closed.
func CategoriesStricter(haveValue string, haveKnown bool, wantValue string, wantKnown bool) bool {
	if !haveKnown {
		return false
	}
	if !wantKnown {
		return true
	}
	if wantValue == "" || wantValue == haveValue {
		return false
	}
	var haveList []string
	if haveValue != "" {
		haveList = strings.Split(haveValue, ",")
	}
	for c := range strings.SplitSeq(wantValue, ",") {
		if !slices.Contains(haveList, c) {
			return true
		}
	}
	return false
}

// categoriesFileMaxAge is when a file no process removed (a crash) is swept. Removing one still in use fails closed:
// its commands then take the categories as unknown.
const categoriesFileMaxAge = 30 * 24 * time.Hour

// NewCategoriesFile makes the private file one Claude process's Bash commands read PERSONA_CATEGORIES from
// (nodeclient.CategoriesFileEnv), under dataDir/run, and returns its path, or "" when it cannot be made.
func NewCategoriesFile(dataDir, value string, known bool) string {
	dir := filepath.Join(dataDir, "run", "assistant-categories")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return ""
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > categoriesFileMaxAge {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	path := filepath.Join(dir, rand.Text())
	if WriteCategoriesFile(path, value, known) != nil {
		return ""
	}
	return path
}

// WriteCategoriesFile replaces the categories in path as a whole. Unknown categories leave no file, so a command that
// starts from then on has no PERSONA_CATEGORIES and takes them as unknown.
func WriteCategoriesFile(path, value string, known bool) error {
	if !known {
		if err := os.Remove(path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	tmp := path + ".new"
	if err := os.WriteFile(tmp, []byte(value+"\n"), 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// RemoveCategoriesFile removes the file of a process that ended; "" is a process without one.
func RemoveCategoriesFile(path string) {
	if path != "" {
		_ = os.Remove(path)
	}
}

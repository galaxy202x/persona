package projecttodo

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/managerconf"
)

// NotesKeyEnv overrides the path of the notes HMAC key file. By default each manager keeps its own key beside its
// configuration: <runtime home>/managers/<manager id>/project-todo-notes.key (inside the declared managers/ tree,
// so the upgrade backup carries it). The key is never generated here and never leaves the file: the operator
// creates it once, e.g. `head -c 32 /dev/urandom > <path> && chmod 600 <path>`, and keeps a copy with the
// database backups (changing it changes every recorded notes digest).
const NotesKeyEnv = "PERSONA_PROJECT_TODO_NOTES_KEY_FILE"

const notesKeyFile = "project-todo-notes.key"

func notesKeyPath(managerID string) string {
	if p := os.Getenv(NotesKeyEnv); p != "" {
		return p
	}
	return filepath.Join(managerconf.DefaultManagerDir(managerID), notesKeyFile)
}

// readNotesKey reads the key file, or says why not: missing, symlink, not_file, permissions (any group or other
// bit, or another owner), length (32 to 4096 bytes), unreadable. It returns no key with any reason.
func readNotesKey(path string) ([]byte, string) {
	st, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, "missing"
	case err != nil:
		return nil, "unreadable"
	case st.Mode()&fs.ModeSymlink != 0:
		return nil, "symlink"
	case !st.Mode().IsRegular():
		return nil, "not_file"
	case st.Mode().Perm()&0o077 != 0 || !ownedByUs(st):
		return nil, "permissions"
	}
	f, err := os.Open(path)
	if err != nil {
		return nil, "unreadable"
	}
	defer f.Close()
	if fst, err := f.Stat(); err != nil || !os.SameFile(st, fst) {
		return nil, "unreadable" // replaced between the checks and the open
	}
	b, err := io.ReadAll(io.LimitReader(f, 4097))
	if err != nil {
		return nil, "unreadable"
	}
	if len(b) < 32 || len(b) > 4096 {
		return nil, "length"
	}
	return b, ""
}

// ensureNotesKey loads this manager's key file into d when no key is set yet; "" when a key is set.
func ensureNotesKey(d *db.DB, managerID string) string {
	if d.ProjectTodoNotesKeyLoaded() {
		return ""
	}
	k, why := readNotesKey(notesKeyPath(managerID))
	if k != nil {
		d.SetProjectTodoNotesKey(k)
	}
	return why
}

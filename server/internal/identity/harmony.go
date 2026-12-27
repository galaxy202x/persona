package identity

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"

	"github.com/nwverse/persona/server/internal/osproc"
)

// HarmonySocketDir moves sockets off hmdfs without relocating credentials or
// changing XDG_CONFIG_HOME. Pass the platform default for a config-backed
// socket, or nil for Persona's private socket directory.
func HarmonySocketDir(name, dir string, defaultConfig func() string) string {
	if !osproc.IsHarmonyOS() || dir == "" {
		return dir
	}
	return localSocketDir(name, dir, defaultConfig, "/data/storage/el2/base/files", "/tmp")
}

func localSocketDir(name, dir string, defaultConfig func() string, files, temp string) string {
	scope := ""
	if defaultConfig != nil {
		if usableConfigDir(dir) && supportsSocket(dir) {
			return dir
		}
		// Two XDG roots must never share a relocated server. Keep the original
		// short address for the default profile and leave room for named sessions.
		if root := canonicalConfigDir(dir); root != canonicalConfigDir(defaultConfig()) {
			sum := sha256.Sum256([]byte(root))
			scope = hex.EncodeToString(sum[:8])
		}
	}
	for _, base := range []string{filepath.Join(files, name), filepath.Join(temp, name+"-"+strconv.Itoa(os.Geteuid()))} {
		if !privateSocketDir(base) {
			continue
		}
		candidate := base
		if scope != "" {
			candidate = filepath.Join(base, scope)
			if !privateSocketDir(candidate) {
				continue
			}
		}
		if supportsSocket(candidate) {
			return candidate
		}
	}
	return dir
}

func canonicalConfigDir(dir string) string {
	if dir == "" {
		return ""
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	if resolved, err := filepath.EvalSymlinks(dir); err == nil {
		return resolved
	}
	return filepath.Clean(dir)
}

// Existing config directories may be readable by others. Never put a
// control socket in a directory another account can replace entries in.
func usableConfigDir(dir string) bool {
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false
	}
	st, err := os.Stat(dir)
	return err == nil && st.IsDir() && osproc.OwnedByMe(st) && st.Mode().Perm()&0022 == 0
}

func privateSocketDir(dir string) bool {
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return false
	}
	st, err := os.Lstat(dir)
	return err == nil && st.IsDir() && osproc.OwnedByMe(st) && st.Mode().Perm()&0077 == 0
}

// Writable directories on hmdfs still reject AF_UNIX. Use a unique probe
// so concurrent clients never unlink a live socket.
func supportsSocket(dir string) bool {
	probe, err := os.MkdirTemp(dir, ".s-")
	if err != nil {
		return false
	}
	defer os.Remove(probe)
	l, err := osproc.Listen("unix", filepath.Join(probe, "s"))
	if err != nil {
		return false
	}
	l.Close()
	return true
}

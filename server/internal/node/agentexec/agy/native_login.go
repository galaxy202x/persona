package agy

import (
	"encoding/binary"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// IsNativeDarwinExecutable resolves bin (via PATH when it contains no path separator, then through symlinks)
// and reports true only when the resolved target is a regular Mach-O binary. Any wrapper/shim script,
// non-Mach-O file, missing path, broken symlink, or unreadable state returns false so callers fail open.
func IsNativeDarwinExecutable(bin string) bool {
	bin = strings.TrimSpace(bin)
	if bin == "" {
		return false
	}
	path := bin
	if !strings.ContainsRune(bin, os.PathSeparator) && (os.PathSeparator == '/' || !strings.ContainsRune(bin, '/')) {
		resolved, err := exec.LookPath(bin)
		if err != nil {
			return false
		}
		path = resolved
	}
	realPath, err := filepath.EvalSymlinks(path)
	if err != nil {
		return false
	}
	f, err := os.Open(realPath)
	if err != nil {
		return false
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	var head [4]byte
	if _, err := io.ReadFull(f, head[:]); err != nil {
		return false
	}
	switch binary.BigEndian.Uint32(head[:]) {
	case 0xfeedface, 0xcefaedfe, 0xfeedfacf, 0xcffaedfe, 0xcafebabe, 0xbebafeca, 0xcafebabf, 0xbfbafeca:
		return true
	}
	return false
}

func darwinBinaryIsNative(home, cachedBin string, snapshotVerified bool) bool {
	if !snapshotVerified || ShellRCOverridesAgyAccount(home) {
		return false
	}
	cachedBin = strings.TrimSpace(cachedBin)
	lookPath, _ := exec.LookPath("agy")
	if cachedBin == "" && lookPath == "" {
		return false
	}
	if cachedBin != "" && !IsNativeDarwinExecutable(cachedBin) {
		return false
	}
	if lookPath != "" && lookPath != cachedBin && !IsNativeDarwinExecutable(lookPath) {
		return false
	}
	return true
}

// NativeNotLoggedIn reports whether Antigravity's native local credentials (the active OAuth token file and,
// on macOS, the login-keychain item, matching integrations/antigravity/lib/sign-in.js) are confirmed absent.
// Unknown or ambiguous states fail open (return false) so the real probe decides:
//   - On Linux and Windows, agy usually keeps sign-in in the system keyring with no file (#19638).
//   - On macOS, a wrapper/shim script, a shell function/alias override, an RC account override, or an
//     unresolved/unreadable executable may authenticate via an external gateway/proxy with no local OAuth file
//     or login-keychain entry (#45626), so only a verified native Mach-O agy binary short-circuits on keychain:none.
func NativeNotLoggedIn(home, cachedBin string, snapshotVerified bool, goos string, keychainStamp func() string) bool {
	if os.Getenv("GEMINI_API_KEY") != "" || os.Getenv("GOOGLE_API_KEY") != "" {
		return false
	}
	agyDir := strings.TrimSpace(os.Getenv("ANTIGRAVITY_CLI_CONFIG_DIR"))
	if agyDir == "" {
		if home == "" {
			return false
		}
		agyDir = filepath.Join(home, ".gemini", "antigravity-cli")
	}
	info, err := os.Stat(ActiveTokenPath(agyDir))
	if err == nil && info.Size() > 0 {
		return false
	}
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false
	}
	if goos == "darwin" {
		if !darwinBinaryIsNative(home, cachedBin, snapshotVerified) || keychainStamp == nil {
			return false
		}
		return keychainStamp() == "keychain:none"
	}
	return false
}

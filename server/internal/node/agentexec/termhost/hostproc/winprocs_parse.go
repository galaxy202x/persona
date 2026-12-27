package hostproc

import (
	"encoding/binary"
	"errors"
	"strings"
	"time"
	"unicode/utf16"
)

// ErrIncompleteWinProcRead marks a Windows process whose PEB or command line could not be read
// whole.
var ErrIncompleteWinProcRead = errors.New("incomplete Windows process read")

// WinProc is one process as Windows reports it from its PEB (RTL_USER_PROCESS_PARAMETERS).
type WinProc struct {
	pid         int
	ppid        int
	name        string
	argv        []string
	cwd         string
	start       time.Time
	env         map[string]string
	envComplete bool
}

// PID is the process id.
func (p WinProc) PID() int { return p.pid }

// PPID is the parent process id.
func (p WinProc) PPID() int { return p.ppid }

// Name is the lower-case image name without ".exe".
func (p WinProc) Name() string { return p.name }

// Argv is the decomposed command line.
func (p WinProc) Argv() []string { return p.argv }

// Cwd is the process working directory.
func (p WinProc) Cwd() string { return p.cwd }

// Start is the process creation time.
func (p WinProc) Start() time.Time { return p.start }

// Env holds only the requested environment variables.
func (p WinProc) Env() map[string]string { return p.env }

// EnvComplete reports whether the whole environment block was read without truncation.
func (p WinProc) EnvComplete() bool { return p.envComplete }

// ImageName is an executable's name as scans compare it: base name, lower case, without ".exe".
func ImageName(path string) string {
	if i := strings.LastIndexAny(path, `\/`); i >= 0 {
		path = path[i+1:]
	}
	return strings.TrimSuffix(strings.ToLower(path), ".exe")
}

// utf16Bytes decodes little-endian UTF-16 bytes.
func utf16Bytes(b []byte) string {
	u := make([]uint16, len(b)/2)
	for i := range u {
		u[i] = binary.LittleEndian.Uint16(b[2*i:])
	}
	return string(utf16.Decode(u))
}

// readProcEnv reads up to maxSize bytes of a Windows UTF-16 environment block via read.
// It reports complete=false whenever envSize is 0, exceeds maxSize (truncated), or the read fails.
// When truncated, any trailing unterminated entry is discarded before extracting keys.
func readProcEnv(read func(uintptr, uintptr) ([]byte, error), addr, envSize, maxSize uintptr, keys []string) (map[string]string, bool) {
	if envSize == 0 || maxSize == 0 {
		return nil, false
	}
	truncated := false
	readSize := envSize
	if readSize > maxSize {
		truncated = true
		readSize = maxSize
	}
	block, err := read(addr, readSize)
	if err != nil || uintptr(len(block)) != readSize {
		return nil, false
	}
	decoded := utf16Bytes(block)
	if truncated {
		if lastNul := strings.LastIndexByte(decoded, 0); lastNul < 0 {
			decoded = ""
		} else {
			decoded = decoded[:lastNul+1]
		}
	}
	return PickEnv(decoded, keys), !truncated
}

// PickEnv takes the variables named in keys (compared without case, as Windows does) out of an
// environment block (NAME=value strings separated by NULs and ended by an empty entry / double NUL).
func PickEnv(block string, keys []string) map[string]string {
	out := map[string]string{}
	for kv := range strings.SplitSeq(block, "\x00") {
		if kv == "" {
			break
		}
		name, value, ok := strings.Cut(kv, "=")
		if !ok || name == "" { // "=C:=C:\…": the per-drive directories start with "="
			continue
		}
		for _, k := range keys {
			if strings.EqualFold(name, k) {
				out[k] = value
			}
		}
	}
	return out
}

// TrimDirSep drops the separator Windows keeps at the end of a working directory
// ("C:\work\" → "C:\work"), not a root's ("C:\").
func TrimDirSep(dir string) string {
	if len(dir) > 3 && strings.HasSuffix(dir, `\`) {
		return dir[:len(dir)-1]
	}
	return dir
}

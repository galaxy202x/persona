//go:build windows

package hostproc

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// maxProcEnv caps the environment block read from one process.
const maxProcEnv = 1 << 20

// ListWinProcsChecked lists the processes whose image name (lower case, without ".exe") want
// accepts, and whether every wanted process this user can still see was read completely.
func ListWinProcsChecked(want func(name string) bool, unreadableHere func(pid int) bool, keys ...string) (procs []WinProc, parents map[int]int, complete bool, err error) {
	snap, err := windows.CreateToolhelp32Snapshot(windows.TH32CS_SNAPPROCESS, 0)
	if err != nil {
		return nil, nil, false, err
	}
	defer windows.CloseHandle(snap)
	complete = true
	parents = map[int]int{}
	e := windows.ProcessEntry32{Size: uint32(unsafe.Sizeof(windows.ProcessEntry32{}))}
	for err = windows.Process32First(snap, &e); err == nil; err = windows.Process32Next(snap, &e) {
		parents[int(e.ProcessID)] = int(e.ParentProcessID)
		name := ImageName(windows.UTF16ToString(e.ExeFile[:]))
		if !want(name) {
			continue
		}
		p, err := ReadWinProc(e.ProcessID, keys)
		if err != nil {
			if errors.Is(err, ErrIncompleteWinProcRead) || (unreadableHere != nil && unreadableHere(int(e.ProcessID))) {
				complete = false
			}
			continue
		}
		if len(keys) > 0 && !p.envComplete {
			complete = false
		}
		p.pid, p.ppid, p.name = int(e.ProcessID), int(e.ParentProcessID), name
		procs = append(procs, p)
	}
	if !errors.Is(err, windows.ERROR_NO_MORE_FILES) {
		return nil, nil, false, err
	}
	return procs, parents, complete, nil
}

// ReadWinProc reads one process's command line, working directory, start time and the variables in keys.
func ReadWinProc(pid uint32, keys []string) (WinProc, error) {
	h, err := windows.OpenProcess(windows.PROCESS_QUERY_LIMITED_INFORMATION|windows.PROCESS_VM_READ, false, pid)
	if err != nil {
		return WinProc{}, err
	}
	defer windows.CloseHandle(h)
	var p WinProc
	var created, exited, kernel, user windows.Filetime
	if windows.GetProcessTimes(h, &created, &exited, &kernel, &user) == nil {
		p.start = time.Unix(0, created.Nanoseconds())
	}
	var pbi windows.PROCESS_BASIC_INFORMATION
	if err := windows.NtQueryInformationProcess(h, windows.ProcessBasicInformation, unsafe.Pointer(&pbi),
		uint32(unsafe.Sizeof(pbi)), nil); err != nil {
		return WinProc{}, err
	}
	// The PEB and the parameters hold addresses in the other process: they are read as bytes and
	// the fields taken at x/sys's offsets, never as Go structs.
	var peb windows.PEB
	pebBuf, err := readMem(h, uintptr(unsafe.Pointer(pbi.PebBaseAddress)), unsafe.Sizeof(peb))
	if err != nil {
		return WinProc{}, err
	}
	paramsAt := WinWord(pebBuf, unsafe.Offsetof(peb.ProcessParameters))
	var rp windows.RTL_USER_PROCESS_PARAMETERS
	params, err := readMem(h, paramsAt, unsafe.Sizeof(rp))
	if err != nil {
		return WinProc{}, err
	}
	cmdline, err := readUnicodeString(h, params, unsafe.Offsetof(rp.CommandLine))
	if err != nil {
		return WinProc{}, err
	}
	if p.argv, err = ParseWinCommandLine(cmdline); err != nil {
		return WinProc{}, err
	}
	cwd, err := readUnicodeString(h, params, unsafe.Offsetof(rp.CurrentDirectory)+unsafe.Offsetof(rp.CurrentDirectory.DosPath))
	if err != nil {
		return WinProc{}, err
	}
	p.cwd = TrimDirSep(cwd)
	if len(keys) > 0 {
		p.env, p.envComplete = readProcEnv(
			func(addr, n uintptr) ([]byte, error) { return readMem(h, addr, n) },
			WinWord(params, unsafe.Offsetof(rp.Environment)),
			WinWord(params, unsafe.Offsetof(rp.EnvironmentSize)),
			maxProcEnv,
			keys,
		)
	}
	return p, nil
}

// ParseWinCommandLine splits a Windows command line into argv, failing closed on empty or invalid input.
func ParseWinCommandLine(commandLine string) ([]string, error) {
	if commandLine == "" {
		return nil, fmt.Errorf("%w: empty command line", ErrIncompleteWinProcRead)
	}
	argv, err := windows.DecomposeCommandLine(commandLine)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIncompleteWinProcRead, err)
	}
	if len(argv) == 0 {
		return nil, fmt.Errorf("%w: empty command line", ErrIncompleteWinProcRead)
	}
	return argv, nil
}

func readMem(h windows.Handle, addr, n uintptr) ([]byte, error) {
	return ReadMemWith(windows.ReadProcessMemory, h, addr, n)
}

// ReadMemWith reads n bytes at addr in process h via read, failing closed on partial reads.
func ReadMemWith(read func(windows.Handle, uintptr, *byte, uintptr, *uintptr) error,
	h windows.Handle, addr, n uintptr) ([]byte, error) {
	if addr == 0 || n == 0 {
		return nil, fmt.Errorf("%w: nothing to read", ErrIncompleteWinProcRead)
	}
	buf := make([]byte, n)
	var got uintptr
	if err := read(h, addr, &buf[0], n, &got); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrIncompleteWinProcRead, err)
	}
	if got != n {
		return nil, fmt.Errorf("%w: read %d of %d bytes", ErrIncompleteWinProcRead, got, n)
	}
	return buf[:got], nil
}

// WinWord reads a pointer-sized little-endian value at off in b (0 when b is short).
func WinWord(b []byte, off uintptr) uintptr {
	size := unsafe.Sizeof(uintptr(0))
	if uintptr(len(b)) < off+size {
		return 0
	}
	if size == 8 {
		return uintptr(binary.LittleEndian.Uint64(b[off:]))
	}
	return uintptr(binary.LittleEndian.Uint32(b[off:]))
}

func readUnicodeString(h windows.Handle, b []byte, off uintptr) (string, error) {
	return ReadUnicodeStringWith(func(addr, n uintptr) ([]byte, error) {
		return readMem(h, addr, n)
	}, b, off)
}

// ReadUnicodeStringWith reads the UNICODE_STRING at off in b using read.
func ReadUnicodeStringWith(read func(uintptr, uintptr) ([]byte, error), b []byte, off uintptr) (string, error) {
	var us windows.NTUnicodeString
	if uintptr(len(b)) < off+unsafe.Sizeof(us) {
		return "", fmt.Errorf("%w: short UNICODE_STRING", ErrIncompleteWinProcRead)
	}
	n := uintptr(binary.LittleEndian.Uint16(b[off:]))
	if n == 0 {
		return "", nil
	}
	text, err := read(WinWord(b, off+unsafe.Offsetof(us.Buffer)), n)
	if err != nil {
		return "", err
	}
	if uintptr(len(text)) != n || n%2 != 0 {
		return "", fmt.Errorf("%w: read %d of %d Unicode bytes", ErrIncompleteWinProcRead, len(text), n)
	}
	return utf16Bytes(text), nil
}

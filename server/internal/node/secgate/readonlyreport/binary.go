package readonlyreport

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// binaryIdentity records the executable injected into a reporting channel at
// issue time. info is the file's identity (device and inode); it is all that
// the running-image check (Linux) compares. paths serve only the path check
// (macOS): they keep both the invocation spelling and the symlink-resolved
// target, because the kernel may report either and an upgrade may replace the
// symlink target while an older helper is still running.
//
// For grants restored across a resident node restart, sha256 plus (dev, ino)
// bind the grant cryptographically to the exact binary that issued it without
// relaxing PeerTrusted.
type binaryIdentity struct {
	paths     []string
	info      os.FileInfo
	sha256    string
	dev       uint64
	ino       uint64
	hasFileID bool
	restored  bool
}

type binaryHashKey struct {
	dev     uint64
	ino     uint64
	size    int64
	modNano int64
	path    string
}

func hashKeyFor(path string, info os.FileInfo) binaryHashKey {
	dev, ino, ok := fileIDOf(info)
	if ok {
		return binaryHashKey{dev: dev, ino: ino, size: info.Size(), modNano: info.ModTime().UnixNano()}
	}
	return binaryHashKey{path: cleanAbs(path), size: info.Size(), modNano: info.ModTime().UnixNano()}
}

func hashFileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func isSHA256Hex(s string) bool {
	return isHexToken(s)
}

func identifyBinary(path string) binaryIdentity {
	if path == "" {
		return binaryIdentity{}
	}
	id := binaryIdentity{}
	add := func(p string) {
		if p == "" {
			return
		}
		if abs, err := filepath.Abs(p); err == nil {
			p = abs
		}
		p = filepath.Clean(p)
		for _, have := range id.paths {
			if have == p {
				return
			}
		}
		id.paths = append(id.paths, p)
	}
	add(path)
	if target, err := os.Readlink(path); err == nil {
		if !filepath.IsAbs(target) {
			target = filepath.Join(filepath.Dir(path), target)
		}
		add(target)
	}
	if resolved, err := filepath.EvalSymlinks(path); err == nil {
		add(resolved)
	}
	if fi, err := os.Stat(path); err == nil {
		id.info = fi
		id.dev, id.ino, id.hasFileID = fileIDOf(fi)
	}
	return id
}

func (b binaryIdentity) sameFileID(image os.FileInfo) bool {
	if !b.hasFileID || image == nil {
		return false
	}
	dev, ino, ok := fileIDOf(image)
	return ok && dev == b.dev && ino == b.ino
}

// sameImage reports whether image, the file a process is running, is this
// binary by file identity. No path is consulted.
func (b binaryIdentity) sameImage(image os.FileInfo) bool {
	return b.info != nil && image != nil && os.SameFile(b.info, image)
}

// matches is the path check (macOS): path, as the kernel recorded it at exec,
// must now hold this binary by file identity. It looks at the file at that path
// today, not at the image the process is running.
func (b binaryIdentity) matches(path string) bool {
	if path == "" || (b.info == nil && !b.restored) {
		return false
	}
	raw, stripped := path, strings.TrimSuffix(path, " (deleted)")
	exists := false
	for _, candidate := range []string{raw, stripped} {
		fi, err := os.Stat(candidate)
		if err == nil {
			exists = true
			if b.info != nil && os.SameFile(b.info, fi) {
				return true
			}
			if b.info == nil && b.restored && b.sha256 != "" {
				if digest, derr := hashFileSHA256(candidate); derr == nil && digest == b.sha256 {
					return true
				}
			}
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return false
		}
	}
	if exists {
		return false // a different image now occupies the path
	}
	// macOS may still report the original spelling of a deleted executable.
	// Keep an already running helper from the deleted old image valid, but only
	// when that path is one recorded at issuance and no file currently exists
	// there.
	return b.recorded(cleanAbs(stripped))
}

func (b binaryIdentity) recorded(path string) bool {
	for _, stored := range b.paths {
		if path == stored {
			return true
		}
	}
	return false
}

func cleanAbs(path string) string {
	if abs, err := filepath.Abs(path); err == nil {
		path = abs
	}
	return filepath.Clean(path)
}

// heldImage is an issued binary the Registry keeps open (see holdImage).
type heldImage struct {
	file *os.File
	info os.FileInfo
}

// keepLocked returns the issued binary's identity for a new grant. Where
// holdImage opened the file, the Registry keeps one open handle per distinct
// image until RevokeAll, so the recorded device and inode stay this file's for
// as long as a grant may name them.
func (r *Registry) keepLocked(file *os.File, info os.FileInfo) os.FileInfo {
	if file == nil {
		return info
	}
	for _, held := range r.held {
		if os.SameFile(held.info, info) {
			_ = file.Close()
			return held.info
		}
	}
	r.held = append(r.held, heldImage{file: file, info: info})
	return info
}

func (r *Registry) releaseHeldLocked() {
	for _, held := range r.held {
		_ = held.file.Close()
	}
	r.held = nil
}

func (r *Registry) cachedBinarySHA256(path string, info os.FileInfo) string {
	if path == "" || info == nil || !info.Mode().IsRegular() {
		return ""
	}
	key := hashKeyFor(path, info)
	r.mu.Lock()
	if digest, ok := r.hashCache[key]; ok {
		r.mu.Unlock()
		return digest
	}
	r.mu.Unlock()
	digest, err := hashFileSHA256(path)
	if err != nil {
		return ""
	}
	r.mu.Lock()
	if r.hashCache == nil {
		r.hashCache = map[binaryHashKey]string{}
	}
	if len(r.hashCache) >= 32 {
		clear(r.hashCache)
	}
	r.hashCache[key] = digest
	r.mu.Unlock()
	return digest
}

func randomTempSuffix() (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

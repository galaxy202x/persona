package main

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/user"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// maxBookBytes: larger files are listed but not opened.
const maxBookBytes = 200 << 20

// maxBooks: a folder with more books lists only this many.
const maxBooks = 2000

// Entry is one book file on the shelf.
type Entry struct {
	ID      string // stable: from the path relative to the folder
	Path    string
	Rel     string
	Format  string
	Title   string
	Author  string
	Size    int64
	ModTime time.Time
}

// Library reads the books under Dir, read-only, and keeps what it parsed while the files stay the same.
type Library struct {
	Dir string

	mu    sync.Mutex
	metas map[string]metaCache
	books map[string]bookCache
}

type metaCache struct {
	size          int64
	mod           time.Time
	title, author string
}

type bookCache struct {
	size int64
	mod  time.Time
	book *Book
}

// ExpandDir turns "~" and "~/x" into the hub user's home directory, and makes the path absolute.
func ExpandDir(dir string) string {
	dir = strings.TrimSpace(dir)
	if dir == "" {
		dir = "~/Books"
	}
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		home := ""
		if u, err := user.Current(); err == nil {
			home = u.HomeDir
		}
		if home == "" {
			home, _ = os.UserHomeDir()
		}
		dir = filepath.Join(home, strings.TrimPrefix(dir, "~"))
	}
	if abs, err := filepath.Abs(dir); err == nil {
		dir = abs
	}
	return dir
}

// ErrNoDir: the folder is not there (or cannot be seen from where the extension runs).
var ErrNoDir = errors.New("the books folder does not exist")

// bookID is a book's id: from its path relative to the folder, so it stays the same while the file stays put.
func bookID(rel string) string {
	h := sha1.Sum([]byte(filepath.ToSlash(rel)))
	return hex.EncodeToString(h[:6])
}

func formatOf(name string) string {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".epub":
		return "epub"
	case ".txt":
		return "txt"
	}
	return ""
}

// List is the books under the folder (and its subfolders), by title.
func (l *Library) List() ([]Entry, error) {
	st, err := os.Stat(l.Dir)
	if err != nil || !st.IsDir() {
		return nil, ErrNoDir
	}
	var out []Entry
	err = filepath.WalkDir(l.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == l.Dir {
				return err
			}
			return nil // an unreadable subfolder: skip it
		}
		name := d.Name()
		if d.IsDir() {
			if p != l.Dir && strings.HasPrefix(name, ".") {
				return filepath.SkipDir
			}
			return nil
		}
		// Never follow a symbolic link: a link inside the books folder can
		// point at any file the hub user can read outside it.
		if d.Type()&fs.ModeSymlink != 0 {
			return nil
		}
		if strings.HasPrefix(name, ".") || formatOf(name) == "" || len(out) >= maxBooks {
			return nil
		}
		info, err := os.Lstat(p) // re-check the entry after the walk, closing the swap race
		if err != nil || info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(l.Dir, p)
		e := Entry{ID: bookID(rel), Path: p, Rel: rel, Format: formatOf(name), Size: info.Size(), ModTime: info.ModTime()}
		e.Title, e.Author = l.meta(e)
		out = append(out, e)
		return nil
	})
	if err != nil {
		return nil, err
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Title < out[j].Title })
	return out, nil
}

// Find is the book with id, or false.
func (l *Library) Find(id string) (Entry, bool, error) {
	list, err := l.List()
	if err != nil {
		return Entry{}, false, err
	}
	for _, e := range list {
		if e.ID == id {
			return e, true, nil
		}
	}
	return Entry{}, false, nil
}

func fileTitle(e Entry) string {
	return strings.TrimSuffix(filepath.Base(e.Path), filepath.Ext(e.Path))
}

// errBookOutside reports a book entry whose relative path escapes the library.
var errBookOutside = errors.New("book path is outside the books folder")

// errBookChanged reports that a book path was replaced by a different file
// between Lstat and Open, or became a symlink.
var errBookChanged = errors.New("book file changed while opening")

// bookRel returns the cleaned relative path for an entry, deriving it from Path
// when Rel is empty, and rejects absolute or traversing paths that leave Dir.
func bookRel(l *Library, e Entry) (string, error) {
	rel := e.Rel
	if rel == "" {
		r, err := filepath.Rel(l.Dir, e.Path)
		if err != nil {
			return "", err
		}
		rel = r
	}
	rel = filepath.Clean(filepath.FromSlash(rel))
	if rel == "." || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", errBookOutside
	}
	return rel, nil
}

// openBookFile opens a book through the library root so every path component
// (including intermediate directories) is confined to Dir. It Lstats the
// relative path inside the root, opens it through the root, and requires the
// opened descriptor to be the same regular, non-symlink inode, closing both
// the middle-directory symlink escape and the Lstat-to-Open swap window.
func openBookFile(l *Library, e Entry) (*os.File, os.FileInfo, error) {
	rel, err := bookRel(l, e)
	if err != nil {
		return nil, nil, err
	}
	root, err := os.OpenRoot(l.Dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	linfo, err := root.Lstat(rel)
	if err != nil {
		return nil, nil, err
	}
	if linfo.Mode()&os.ModeSymlink != 0 || !linfo.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("not a regular book file")
	}
	f, err := root.Open(rel)
	if err != nil {
		return nil, nil, err
	}
	finfo, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, nil, err
	}
	if !finfo.Mode().IsRegular() || !os.SameFile(linfo, finfo) {
		_ = f.Close()
		return nil, nil, errBookChanged
	}
	return f, finfo, nil
}

// meta is a book's title and author, cheap: an epub's from its OPF, a txt's from its name (and an author line, 作者：…).
func (l *Library) meta(e Entry) (string, string) {
	l.mu.Lock()
	c, ok := l.metas[e.Path]
	l.mu.Unlock()
	if ok && c.size == e.Size && c.mod.Equal(e.ModTime) {
		return c.title, c.author
	}
	title, author := fileTitle(e), ""
	switch e.Format {
	case "epub":
		if e.Size <= maxBookBytes {
			if f, info, err := openBookFile(l, e); err == nil {
				if info.Size() <= maxBookBytes {
					if t, a, err := EpubMeta(f, info.Size()); err == nil {
						if t != "" {
							title = t
						}
						author = a
					}
				}
				_ = f.Close()
			}
		}
	case "txt":
		if f, _, err := openBookFile(l, e); err == nil {
			head, readErr := io.ReadAll(io.LimitReader(f, 4096))
			_ = f.Close()
			if readErr == nil {
				if b, err := ParseTXT(e.Path, trimPartial(head)); err == nil {
					author = b.Author
				}
			}
		}
	}
	title = cleanTitle(title)
	author = cleanTitle(author)
	l.mu.Lock()
	if l.metas == nil {
		l.metas = map[string]metaCache{}
	}
	l.metas[e.Path] = metaCache{e.Size, e.ModTime, title, author}
	l.mu.Unlock()
	return title, author
}

// trimPartial drops an incomplete trailing character from a prefix read of a
// text file so UTF-8 and UTF-16 encoding detection stays accurate.
func trimPartial(b []byte) []byte {
	if len(b) == 0 {
		return b
	}
	if bytes.HasPrefix(b, []byte{0xFF, 0xFE}) || bytes.HasPrefix(b, []byte{0xFE, 0xFF}) {
		if len(b)%2 != 0 {
			b = b[:len(b)-1]
		}
		if len(b) >= 4 {
			var last uint16
			if b[0] == 0xFF {
				last = uint16(b[len(b)-2]) | uint16(b[len(b)-1])<<8
			} else {
				last = uint16(b[len(b)-2])<<8 | uint16(b[len(b)-1])
			}
			if last >= 0xD800 && last <= 0xDBFF {
				b = b[:len(b)-2]
			}
		}
		return b
	}
	if utf8.Valid(b) {
		return b
	}
	for cut := 1; cut <= 3 && cut <= len(b); cut++ {
		prefix := b[:len(b)-cut]
		tail := b[len(b)-cut:]
		if !utf8.FullRune(tail) && utf8.Valid(prefix) {
			return prefix
		}
	}
	return b
}

// Open parses the book (cached while the file is unchanged). It only ever reads the file.
func (l *Library) Open(e Entry) (*Book, error) {
	l.mu.Lock()
	c, ok := l.books[e.Path]
	l.mu.Unlock()
	if ok && c.size == e.Size && c.mod.Equal(e.ModTime) {
		return c.book, nil
	}
	if e.Size > maxBookBytes {
		return nil, fmt.Errorf("file too large (%d MB); books up to %d MB open", e.Size>>20, maxBookBytes>>20)
	}
	f, info, err := openBookFile(l, e)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	if info.Size() > maxBookBytes {
		return nil, fmt.Errorf("file too large (%d MB); books up to %d MB open", info.Size()>>20, maxBookBytes>>20)
	}
	var b *Book
	switch e.Format {
	case "epub":
		b, err = ParseEPUB(f, info.Size())
	case "txt":
		var raw []byte
		raw, err = io.ReadAll(io.LimitReader(f, maxBookBytes+1))
		if err == nil && int64(len(raw)) > maxBookBytes {
			err = fmt.Errorf("file too large (%d MB); books up to %d MB open", len(raw)>>20, maxBookBytes>>20)
		}
		if err == nil {
			b, err = ParseTXT(e.Path, raw)
		}
	default:
		err = fmt.Errorf("unsupported format %s", e.Format)
	}
	if err != nil {
		return nil, err
	}
	if b.Title == "" {
		b.Title = cleanTitle(fileTitle(e))
	}
	l.mu.Lock()
	if l.books == nil {
		l.books = map[string]bookCache{}
	}
	// keep a few books parsed; drop the rest
	if len(l.books) >= 4 {
		for k := range l.books {
			delete(l.books, k)
			break
		}
	}
	l.books[e.Path] = bookCache{e.Size, e.ModTime, b}
	l.mu.Unlock()
	return b, nil
}

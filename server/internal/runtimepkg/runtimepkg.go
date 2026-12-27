// Package runtimepkg is the code of the runtimes personad keeps up to date itself (docs/integrations/runtimes.md "Auto-update"): a
// runtime's plugin loaded into another program (DSH's), which that program would otherwise only reload by hand. The
// files are packed from integrations/ at build time (go generate) and embedded, so a node carries the plugin of its
// own build; a runtime that says it runs a package with another hash is offered this one (runtime.hello's update) and
// fetches it (runtime.package), and its loader switches to it.
//
// The embedded copy is compressed (Generate): one zstd tar of every package's files. A directory of integrations/ that
// several packages take (runtime-sdk) is in it once, and what the packages have in common is stored once too, which
// an archive for each cannot do. dist/index.json names each package's directories. A package is unpacked the first time
// it is loaded and kept; the others stay compressed.
package runtimepkg

//go:generate go run ./gen

import (
	"archive/tar"
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/klauspost/compress/zstd"
	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/lazyre"
	"io"
	"io/fs"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

//go:embed all:dist
var embedded embed.FS

// embeddedDist is the packages this build carries: dist/ as Generate wrote it.
var embeddedDist = &dist{fsys: embedded, root: "dist"}

const (
	// indexFile names the archive and each package's directories in it: {"<archive>": {"<package>": ["<directory>", ...]}}.
	indexFile = "index.json"
	// The archive's file name is packages-<16 hex digits of its files' Hash>.tar.gz. The name says gzip and the content is
	// zstd, on purpose. Every released program looks for <name>-<16 hex digits>.tar.gz inside a new program before it
	// installs it (update.CheckRuntimePackages) and refuses one that has none, so another form would end updates from all
	// of them. The release's privacy scan finds the archive by this name and fails when it did not read these files
	// (scripts/release/check_bundle_privacy.py).
	archivePrefix = "packages-"
	archiveSuffix = ".tar.gz"
	// archiveWindow is how far back the compression can refer: the whole archive.
	archiveWindow = MaxSize
)

// Packages are the packages and the files of integrations/ each is made of (path patterns, `*` only in the last
// segment). The generator packs exactly these; a runtime's loader hashes its own copy by the same list
// (integrations/runtime-sdk/lib/package.js PACKAGES). Keep the two in step: a file one side counts and the other does
// not makes every hello look like another version.
var Packages = map[string][]string{
	"persona-dsh-runtime":         {"dsh/package.json", "dsh/lib/*.js", "runtime-sdk/package.json", "runtime-sdk/index.js", "runtime-sdk/lib/*.js"},
	"persona-pi-runtime":          {"pi/package.json", "pi/index.js", "pi/companion.mjs", "pi/lib/*.js", "runtime-sdk/package.json", "runtime-sdk/index.js", "runtime-sdk/lib/*.js"},
	"persona-antigravity-runtime": {"antigravity/package.json", "antigravity/companion.mjs", "antigravity/desktop.mjs", "antigravity/mcp-proxy.mjs", "antigravity/media-guard.mjs", "antigravity/lib/*.js", "runtime-sdk/package.json", "runtime-sdk/index.js", "runtime-sdk/lib/*.js"},
	"persona-opencode-runtime":    {"opencode/package.json", "opencode/index.js", "opencode/companion.mjs", "opencode/lib/*.js", "runtime-sdk/package.json", "runtime-sdk/index.js", "runtime-sdk/lib/*.js"},
	// The node writes the Kiro companion out and supervises it when kiro-cli is installed (node/kirobridge.go).
	"persona-kiro-runtime": {"kiro/package.json", "kiro/companion.mjs", "kiro/lib/*.js", "runtime-sdk/package.json", "runtime-sdk/index.js", "runtime-sdk/lib/*.js"},
	// The Paseo bridge is not loaded by another program: the node writes it out and runs it (node/paseobridge.go).
	"persona-paseo-runtime": {"paseo/package.json", "paseo/bridge.mjs", "paseo/lib/*.js", "runtime-sdk/package.json", "runtime-sdk/index.js", "runtime-sdk/lib/*.js"},
}

// ClaudeCodePlugin is the Persona plugin for Claude Code (integrations/claude-code-plugin): no runtime loads it, the
// node writes it out and has Claude Code install it (internal/claudeplugin, docs/operations/link.md "Claude Code
// plugin").
const ClaudeCodePlugin = "persona-claude-code-plugin"

// Assets are packages that are not a runtime's: carried and loaded like Packages, but no runtime loader hashes them, so
// they are not in the loader's list (package.js PACKAGES). A pattern ending in "/**" takes every file under that
// directory (assetSkipped leaves out its README, tests and dependencies).
var Assets = map[string][]string{
	ClaudeCodePlugin: {"claude-code-plugin/**"},
}

// OverrideEnv names a directory whose <package>/ trees replace the embedded ones: end-to-end runs offer a package
// that differs from the runtime's without building another personad.
const OverrideEnv = "PERSONA_RUNTIME_PACKAGES"

// NameRe: a package name.
var NameRe = lazyre.New(`^[a-z0-9][a-z0-9._-]{0,63}$`)

// MaxSize bounds a package, and the archive of all of them (the size of the files): far above what a runtime's JS is, far
// below a message the peers refuse.
const MaxSize = 8 << 20

// File is one file of a package, at a slash-separated path relative to the package root.
type File struct {
	Path string
	Data []byte
}

// Package is a package's files and their hash.
type Package struct {
	Name  string
	Hash  string
	Files []File
}

// Hash is a package's identity: sha256 over its files sorted by path, each as "<path>\x00<hex sha256 of the
// content>\n", in hex. The same function as the loader's (package.js packageHash).
func Hash(files []File) string {
	sorted := append([]File(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	h := sha256.New()
	for _, f := range sorted {
		sum := sha256.Sum256(f.Data)
		fmt.Fprintf(h, "%s\x00%s\n", f.Path, hex.EncodeToString(sum[:]))
	}
	return hex.EncodeToString(h.Sum(nil))
}

// ValidPath: a package file's path is relative, slash-separated, without empty, "." or ".." segments.
func ValidPath(p string) bool {
	if p == "" || strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || len(p) > 256 {
		return false
	}
	for _, seg := range strings.Split(p, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return false
		}
	}
	return true
}

// Load is the package this personad offers under name: the override directory's when OverrideEnv is set, else the
// embedded one. nil without an error: this build carries no such package (built without go generate).
func Load(name string) (*Package, error) {
	requested := name
	name = compat.RuntimePackage(name)
	if !NameRe.MatchString(name) {
		return nil, fmt.Errorf("bad package name %q", name)
	}
	if dir := identity.Getenv(OverrideEnv); dir != "" {
		root := filepath.Join(dir, name)
		if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
			root = filepath.Join(dir, compat.LegacyRuntimePackage(name))
			if _, err := os.Stat(root); errors.Is(err, fs.ErrNotExist) {
				return nil, nil
			}
		}
		return read(os.DirFS(root), requested)
	}
	pkg, err := embeddedDist.load(name)
	if pkg == nil || err != nil {
		return nil, err
	}
	copy := *pkg
	copy.Name = requested
	return &copy, nil
}

// Embedded returns the sorted names of the runtime packages and assets embedded in this build's dist/
// (from dist/index.json, without unpacking any archive). It returns nil when this build carries none
// (built without go generate ./internal/runtimepkg).
func Embedded() []string {
	return embeddedDist.embeddedNames()
}

// dist is a directory Generate wrote. Its index is read on the first load. Each package is unpacked on its own first load
// and only its files are kept, so a node that serves one runtime does not hold another's code.
type dist struct {
	fsys fs.FS
	root string

	once sync.Once
	err  error
	pkgs map[string]*distPackage
}

type distPackage struct {
	once    sync.Once
	archive string
	dirs    []string
	pkg     *Package
	err     error
}

// embeddedNames returns the sorted package names listed in d's index (only entries with at least one directory).
func (d *dist) embeddedNames() []string {
	d.once.Do(d.readIndex)
	if d.err != nil || len(d.pkgs) == 0 {
		return nil
	}
	var names []string
	for name, pkg := range d.pkgs {
		if len(pkg.dirs) > 0 {
			names = append(names, name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	sort.Strings(names)
	return names
}

// load is the package name (nil when the index has none), unpacked once.
func (d *dist) load(name string) (*Package, error) {
	d.once.Do(d.readIndex)
	if d.err != nil {
		return nil, d.err
	}
	p := d.pkgs[name]
	if p == nil {
		return nil, nil
	}
	p.once.Do(func() { p.pkg, p.err = d.unpack(name, p.archive, p.dirs) })
	return p.pkg, p.err
}

// readIndex reads index.json. Without one (built without go generate) the directory carries no package.
func (d *dist) readIndex() {
	d.pkgs = map[string]*distPackage{}
	data, err := fs.ReadFile(d.fsys, path.Join(d.root, indexFile))
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		d.err = err
		return
	}
	var index map[string]map[string][]string
	if err := json.Unmarshal(data, &index); err != nil {
		d.err = fmt.Errorf("runtime package index (run go generate ./internal/runtimepkg): %w", err)
		return
	}
	for archive, pkgs := range index {
		if strings.Contains(archive, "/") || !strings.HasSuffix(archive, archiveSuffix) || !ValidPath(archive) {
			d.err = fmt.Errorf("runtime package index: bad archive %q", archive)
			return
		}
		for name, dirs := range pkgs {
			if !NameRe.MatchString(name) || d.pkgs[name] != nil {
				d.err = fmt.Errorf("runtime package index: bad package name %q", name)
				return
			}
			d.pkgs[name] = &distPackage{archive: archive, dirs: dirs}
		}
	}
}

// unpack is the archive's files under a package's directories: the same files, sorted by path, and the same hash as read
// gives the tree they came from.
func (d *dist) unpack(name, archive string, dirs []string) (*Package, error) {
	if len(dirs) == 0 {
		return nil, nil
	}
	files, err := readArchive(d.fsys, path.Join(d.root, archive))
	if err != nil {
		return nil, fmt.Errorf("package %s: %w", name, err)
	}
	p := &Package{Name: name}
	missing := map[string]bool{}
	for _, dir := range dirs {
		missing[dir] = true
	}
	for _, f := range files {
		if dir := topDirectory(f.Path); slices.Contains(dirs, dir) {
			delete(missing, dir)
			p.Files = append(p.Files, f)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("package %s: %s has no file under %v", name, archive, slices.Sorted(maps.Keys(missing)))
	}
	sort.Slice(p.Files, func(i, j int) bool { return p.Files[i].Path < p.Files[j].Path })
	p.Hash = Hash(p.Files)
	return p, nil
}

// topDirectory is the first segment of a package file's path: a directory of integrations/.
func topDirectory(p string) string {
	dir, _, _ := strings.Cut(p, "/")
	return dir
}

// readArchive unpacks an archive pack wrote: a zstd tar of regular files at valid paths, each once, at most MaxSize bytes
// in all.
func readArchive(fsys fs.FS, name string) ([]File, error) {
	f, err := fsys.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	base := path.Base(name)
	zr, err := zstd.NewReader(f, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxWindow(archiveWindow))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", base, err)
	}
	defer zr.Close()
	tr := tar.NewReader(zr)
	var files []File
	seen := map[string]bool{}
	size := 0
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", base, err)
		}
		if h.Typeflag != tar.TypeReg || !ValidPath(h.Name) || seen[h.Name] {
			return nil, fmt.Errorf("%s: bad entry %q", base, h.Name)
		}
		seen[h.Name] = true
		if h.Size < 0 || h.Size > int64(MaxSize-size) {
			return nil, fmt.Errorf("%s is over %d bytes", base, MaxSize)
		}
		data := make([]byte, h.Size)
		if _, err := io.ReadFull(tr, data); err != nil {
			return nil, fmt.Errorf("%s: %s: %w", base, h.Name, err)
		}
		size += len(data)
		files = append(files, File{Path: h.Name, Data: data})
	}
	// Read the zstd stream to its end, where its checksum is checked.
	if _, err := io.Copy(io.Discard, zr); err != nil {
		return nil, fmt.Errorf("%s: %w", base, err)
	}
	if len(files) == 0 { // an empty file reads as an empty stream
		return nil, fmt.Errorf("%s holds no file", base)
	}
	return files, nil
}

// read takes every regular file under fsys as the package's.
func read(fsys fs.FS, name string) (*Package, error) {
	p := &Package{Name: name}
	size := 0
	err := fs.WalkDir(fsys, ".", func(pth string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !d.Type().IsRegular() {
			return nil
		}
		if !ValidPath(pth) {
			return fmt.Errorf("package %s: bad path %q", name, pth)
		}
		data, err := fs.ReadFile(fsys, pth)
		if err != nil {
			return err
		}
		if size += len(data); size > MaxSize {
			return fmt.Errorf("package %s is over %d bytes", name, MaxSize)
		}
		p.Files = append(p.Files, File{Path: pth, Data: data})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(p.Files) == 0 {
		return nil, nil
	}
	sort.Slice(p.Files, func(i, j int) bool { return p.Files[i].Path < p.Files[j].Path })
	p.Hash = Hash(p.Files)
	return p, nil
}

// Generate packs each package's files (Packages and Assets) from src (the integrations directory) into out, replacing what an
// earlier run wrote there, and returns them in pattern order. They go into one archive, each file once however many
// packages take it; index.json names each package's directories of integrations/. A package gets every file under its
// directories back, so two packages that take different files under one directory fail. The same files give the same
// bytes (no times, owners or names in the archive), so builds stay reproducible. A pattern that matches no file fails: a
// renamed file must not leave a package short.
func Generate(src, out string) (map[string][]File, error) {
	if err := clean(out); err != nil {
		return nil, err
	}
	res, err := PackedFiles(src)
	if err != nil {
		return nil, err
	}
	files, dirs, err := combine(res)
	if err != nil {
		return nil, err
	}
	data, err := pack(files)
	if err != nil {
		return nil, err
	}
	archive := archivePrefix + Hash(files)[:16] + archiveSuffix
	if err := os.WriteFile(filepath.Join(out, archive), data, 0o644); err != nil {
		return nil, err
	}
	data, err = json.Marshal(map[string]map[string][]string{archive: dirs}) // keys sorted: the same bytes every run
	if err != nil {
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(out, indexFile), append(data, '\n'), 0o644); err != nil {
		return nil, err
	}
	return res, nil
}

// PackedFiles is each package's files as Generate packs them from src, in pattern order.
func PackedFiles(src string) (map[string][]File, error) {
	all := allPackages()
	names := make([]string, 0, len(all))
	for name := range all {
		names = append(names, name)
	}
	sort.Strings(names)
	res := map[string][]File{}
	for _, name := range names {
		var files []File
		for _, pattern := range all[name] {
			matches, err := matchPattern(src, pattern)
			if err != nil {
				return nil, err
			}
			sort.Strings(matches)
			n := 0
			for _, m := range matches {
				st, err := os.Stat(m)
				if err != nil || !st.Mode().IsRegular() {
					continue
				}
				rel, err := filepath.Rel(src, m)
				if err != nil {
					return nil, err
				}
				rel = filepath.ToSlash(rel)
				if !ValidPath(rel) {
					return nil, fmt.Errorf("package %s: bad path %q", name, rel)
				}
				data, err := os.ReadFile(m)
				if err != nil {
					return nil, err
				}
				if _, runtime := Packages[name]; runtime {
					data = packedJS(rel, data) // without comments (jscomments.go)
				} else {
					data = packedTS(rel, data) // too (tscomments.go)
				}
				files = append(files, File{Path: rel, Data: data})
				n++
			}
			if n == 0 {
				return nil, fmt.Errorf("package %s: %s matches no file under %s", name, pattern, src)
			}
		}
		res[name] = files
	}
	return res, nil
}

// allPackages is Packages and Assets together.
func allPackages() map[string][]string {
	all := make(map[string][]string, len(Packages)+len(Assets))
	for name, patterns := range Packages {
		all[name] = patterns
	}
	for name, patterns := range Assets {
		all[name] = patterns
	}
	return all
}

// matchPattern is the files under src a package pattern names: a glob (`*` only in the last segment), or with "/**"
// at its end every regular file under that directory but those assetSkipped leaves out, sorted.
func matchPattern(src, pattern string) ([]string, error) {
	dir, recursive := strings.CutSuffix(pattern, "/**")
	if !recursive {
		return filepath.Glob(filepath.Join(src, filepath.FromSlash(pattern)))
	}
	root := filepath.Join(src, filepath.FromSlash(dir))
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && p == root {
				return nil // no such directory: matches no file, which Generate refuses
			}
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		if rel != "." && assetSkipped(filepath.ToSlash(rel), d.IsDir()) {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.IsDir() {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}

// assetSkipped: what a "/**" pattern leaves out of a package, at rel (slash-separated, under the pattern's directory):
// dependencies (node_modules), hidden files and directories other than .claude-plugin (a Claude Code plugin's
// manifest), tests (*.test.*, test/, tests/, evals/), and the directory's own README.md, which is for developers.
func assetSkipped(rel string, dir bool) bool {
	base := path.Base(rel)
	switch {
	case base == "node_modules" || base == "test" || base == "tests" || base == "evals":
		return dir
	case strings.HasPrefix(base, "."):
		return base != ".claude-plugin"
	case !dir && (strings.Contains(base, ".test.") || rel == "README.md"):
		return true
	}
	return false
}

// clean removes what an earlier Generate wrote in out (index.json, the archive, and what it wrote before that: an archive
// for each directory, or a tree for each package), so nothing stale is embedded; anything else (dist/README.md) stays.
func clean(out string) error {
	entries, err := os.ReadDir(out)
	if errors.Is(err, fs.ErrNotExist) {
		return os.MkdirAll(out, 0o755)
	}
	if err != nil {
		return err
	}
	for _, e := range entries {
		n := e.Name()
		_, tree := allPackages()[compat.RuntimePackage(n)]
		if n == indexFile || strings.HasSuffix(n, archiveSuffix) || (tree && e.IsDir()) {
			if err := os.RemoveAll(filepath.Join(out, n)); err != nil {
				return err
			}
		}
	}
	return nil
}

// combine is every package's files, each once, and the directories each package takes. A package gets all of a directory
// back, so a directory must hold the same files for every package that takes it.
func combine(pkgs map[string][]File) (files []File, dirs map[string][]string, err error) {
	dirs = map[string][]string{}
	taken := map[string]string{} // a directory's Hash, as the first package takes it
	for _, name := range slices.Sorted(maps.Keys(pkgs)) {
		byDir := map[string][]File{}
		for _, f := range pkgs[name] {
			dir := topDirectory(f.Path)
			if byDir[dir] == nil {
				dirs[name] = append(dirs[name], dir)
			} else if slices.ContainsFunc(byDir[dir], func(had File) bool { return had.Path == f.Path }) {
				continue // two patterns match it
			}
			byDir[dir] = append(byDir[dir], f)
		}
		for _, dir := range dirs[name] {
			hash := Hash(byDir[dir])
			switch had, ok := taken[dir]; {
			case !ok:
				taken[dir] = hash
				files = append(files, byDir[dir]...)
			case had != hash:
				return nil, nil, fmt.Errorf("package %s: another package takes other files under %s/", name, dir)
			}
		}
	}
	return files, dirs, nil
}

// pack is files as a zstd tar, sorted by path. Every header field that could vary between machines or runs is fixed: the
// tar entries carry mode 0644, time 0 and no owner. One goroutine at one level gives the
// same bytes on every run.
func pack(files []File) ([]byte, error) {
	sorted := append([]File(nil), files...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Path < sorted[j].Path })
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, f := range sorted {
		h := &tar.Header{Typeflag: tar.TypeReg, Name: f.Path, Mode: 0o644, Size: int64(len(f.Data)), ModTime: time.Unix(0, 0)}
		if err := tw.WriteHeader(h); err != nil {
			return nil, err
		}
		if _, err := tw.Write(f.Data); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	zw, err := zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedBestCompression), zstd.WithEncoderConcurrency(1), zstd.WithWindowSize(archiveWindow))
	if err != nil {
		return nil, err
	}
	return zw.EncodeAll(buf.Bytes(), nil), nil
}

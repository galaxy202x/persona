package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/runtimepkg"
)

// commitsLooked is how many commits that touched integrations/ find goes back.
const commitsLooked = 300

var frame = lazyre.New(`([^\s(]+):(\d+):(\d+)\)?$`)

// find writes where in integrations/ the places in a runtime package are that a stack trace names, each
// <file>:<line>:<column>. The package is the one with this hash (or these first digits of it): of the sources in src, or
// of the last commit that packs to it.
func find(w io.Writer, src, hash string, places []string) error {
	files, err := packageOf(src, hash)
	if err != nil {
		return err
	}
	commit := ""
	if files == nil {
		fmt.Fprintf(w, "not the sources here; looking at the %d commits before, which takes a few minutes\n", commitsLooked)
		if commit, src, files, err = earlierPackage(src, hash); err != nil {
			return err
		}
		defer os.RemoveAll(src)
		fmt.Fprintln(w, "at commit", commit)
	}
	for _, place := range places {
		m := frame.FindStringSubmatch(strings.TrimSpace(place))
		if m == nil {
			return fmt.Errorf("%q is not <file>:<line>:<column>", place)
		}
		line, _ := strconv.Atoi(m[2])
		column, _ := strconv.Atoi(m[3])
		found := false
		for _, f := range files {
			if !strings.HasSuffix("/"+m[1], "/"+f.Path) {
				continue
			}
			source, err := os.ReadFile(filepath.Join(src, filepath.FromSlash(f.Path)))
			if err != nil {
				return err
			}
			var around string
			if line, column, around, found = runtimepkg.SourcePosition(source, f.Data, line, column); found {
				fmt.Fprintf(w, "integrations/%s:%d:%d\t%s\n", f.Path, line, column, around)
			}
		}
		if !found {
			return fmt.Errorf("the package has nothing at %q", place)
		}
	}
	return nil
}

// packageOf is the files of src's package with this hash, nil when it has none.
func packageOf(src, hash string) ([]runtimepkg.File, error) {
	if len(hash) < 6 {
		return nil, errors.New("give six digits of the package's hash or more")
	}
	pkgs, err := runtimepkg.PackedFiles(src)
	if err != nil {
		return nil, err
	}
	for _, files := range pkgs {
		if strings.HasPrefix(runtimepkg.Hash(files), hash) {
			return files, nil
		}
	}
	return nil, nil
}

// earlierPackage looks for the package in the commits before, the newest first. dir has the commit's integrations/.
func earlierPackage(src, hash string) (commit, dir string, files []runtimepkg.File, err error) {
	out, err := exec.Command("git", "-C", src, "log", "--format=%H", "-n", strconv.Itoa(commitsLooked), "--", ".").Output()
	if err != nil {
		return "", "", nil, fmt.Errorf("git log: %w", err)
	}
	for _, commit := range strings.Fields(string(out)) {
		data, err := exec.Command("git", "-C", src, "archive", "--format=tar", commit, ".").Output()
		if err != nil {
			return "", "", nil, fmt.Errorf("git archive %s: %w", commit, err)
		}
		dir, err := os.MkdirTemp("", "runtimepkg-find-")
		if err != nil {
			return "", "", nil, err
		}
		if err := unpackTar(data, dir); err != nil {
			os.RemoveAll(dir)
			return "", "", nil, err
		}
		// A commit from before a package was added has not all the files that this program packs.
		if files, err := packageOf(dir, hash); err == nil && files != nil {
			return commit, dir, files, nil
		}
		os.RemoveAll(dir)
	}
	return "", "", nil, fmt.Errorf("no package %s in %d commits: check out the commit the program was built from (`personad version`) and run this there; a package from before this command has the lines of its sources", hash, len(strings.Fields(string(out))))
}

func unpackTar(data []byte, dir string) error {
	for r := tar.NewReader(bytes.NewReader(data)); ; {
		h, err := r.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if h.Typeflag != tar.TypeReg || !filepath.IsLocal(h.Name) {
			continue
		}
		path := filepath.Join(dir, filepath.FromSlash(h.Name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			return err
		}
		content, err := io.ReadAll(r)
		if err != nil {
			return err
		}
		if err := os.WriteFile(path, content, 0o644); err != nil {
			return err
		}
	}
}

package main

import (
	"os"
)

// lockConfigDir tightens the aliyunpan config directory and every token-bearing
// file inside it to owner-only permissions. The CLI creates the config with
// 0755/0644 by default; tokens must not be group/world readable. All checks and
// chmods run through the verified directory handle and opened descriptors, and
// symlinked or non-regular entries are skipped so tightening the config tree
// never chmods external targets.
func lockConfigDir(dir string) error {
	root, err := openVerifiedRoot(dir, false, true)
	if err != nil {
		return err
	}
	defer root.Close()
	df, err := root.Open(".")
	if err != nil {
		return err
	}
	entries, rerr := df.ReadDir(-1)
	_ = df.Close()
	if rerr != nil {
		return rerr
	}
	for _, e := range entries {
		name := e.Name()
		st, lerr := root.Lstat(name)
		if lerr != nil || st.Mode()&os.ModeSymlink != 0 {
			continue
		}
		if st.IsDir() {
			f, oerr := root.OpenFile(name, os.O_RDONLY|safeioOpenFlags, 0)
			if oerr != nil {
				continue
			}
			if finfo, serr := f.Stat(); serr == nil && finfo.IsDir() && os.SameFile(st, finfo) {
				_ = f.Chmod(0o700)
			}
			_ = f.Close()
			continue
		}
		if !st.Mode().IsRegular() {
			continue
		}
		// Config JSON, history and any token/cache files get 0600.
		f, oerr := root.OpenFile(name, os.O_RDONLY|safeioOpenFlags, 0)
		if oerr != nil {
			continue
		}
		if finfo, serr := f.Stat(); serr == nil && finfo.Mode().IsRegular() && os.SameFile(st, finfo) {
			_ = f.Chmod(0o600)
		}
		_ = f.Close()
	}
	return nil
}

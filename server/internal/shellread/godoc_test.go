package shellread

import "testing"

func TestSplitGoDocArgs(t *testing.T) {
	localDirs := map[string]bool{
		"./sub":         true,
		"sub":           true,
		"./secret.key":  true,
		"secret.key":    true,
		"./secret_link": true,
		"secret_link":   true,
		"./.claude":     true,
		"foo/bar":       true,
		"./pkg.v2":      true,
	}
	exists := func(rel string) bool { return localDirs[rel] }

	cases := []struct {
		name      string
		pos       []string
		exists    func(string) bool
		wantPkg   string
		wantLocal bool
		wantOK    bool
	}{
		{"empty", nil, exists, "", false, true},
		{"dot", []string{"."}, exists, ".", true, true},
		{"dot symbol key", []string{".Key"}, exists, "", false, true},
		{"dot symbol type.env", []string{".Type.Env"}, exists, "", false, true},
		{"dot symbol bad 3-part", []string{".A.B.C"}, exists, "", false, false},
		{"stdlib pkg.Key", []string{"crypto/hkdf.Key"}, exists, "crypto/hkdf", false, true},
		{"stdlib pkg.Type.Env", []string{"crypto/hkdf.Type.Env"}, exists, "crypto/hkdf", false, true},
		{"stdlib two-arg", []string{"crypto/hkdf", "Key"}, exists, "crypto/hkdf", false, true},
		{"relative pkg.Key", []string{"./sub.Key"}, exists, "./sub", true, true},
		{"relative pkg.Type.Env", []string{"./sub.Type.Env"}, exists, "./sub", true, true},
		{"relative two-arg", []string{"./sub", "Config.Key"}, exists, "./sub", true, true},
		{"relative dotted dir", []string{"./pkg.v2.Key"}, exists, "./pkg.v2", true, true},
		{"relative existing secret.key", []string{"./secret.key"}, exists, "./secret.key", true, true},
		{"relative existing secret.key.Val", []string{"./secret.key.Val"}, exists, "./secret.key", true, true},
		{"bare existing secret.key", []string{"secret.key"}, exists, "./secret.key", true, true},
		{"bare existing secret.key.Val", []string{"secret.key.Val"}, exists, "./secret.key", true, true},
		{"bare existing symlink.Key", []string{"secret_link.Key"}, exists, "./secret_link", true, true},
		{"existing multi-seg without dot-slash", []string{"foo/bar.Val"}, exists, "foo/bar", true, true},
		{"hidden dir + symbol", []string{"./.claude.Secret"}, exists, "./.claude", true, true},
		{"hidden nested + symbol", []string{"./.claude/worktrees/other/pkg.Key"}, exists, "./.claude/worktrees/other/pkg", true, true},
		{"non-local fallback relative pkg.Key", []string{"./sub.Key"}, nil, "./sub", true, true},
		{"non-local fallback stdlib.Key", []string{"crypto/hkdf.Key"}, nil, "crypto/hkdf", false, true},
		{"non-local fallback dot symbol", []string{".Key"}, nil, "", false, true},
		{"reject traversal", []string{"../secret"}, exists, "", false, false},
		{"reject abs", []string{"/etc/passwd"}, exists, "", false, false},
		{"reject tilde", []string{"~/.ssh"}, exists, "", false, false},
		{"reject bad two-arg sym", []string{"./sub", "../x"}, exists, "", false, false},
		{"reject bad two-arg dot sym", []string{"./sub", ".Key"}, exists, "", false, false},
		{"reject bad two-arg pkg", []string{".env", "Key"}, exists, "", false, false},
		{"reject three args", []string{"fmt", "Printf", "extra"}, exists, "", false, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			pkg, local, ok := SplitGoDocArgs(tc.pos, tc.exists)
			if pkg != tc.wantPkg || local != tc.wantLocal || ok != tc.wantOK {
				t.Errorf("SplitGoDocArgs(%q) = (%q, %v, %v), want (%q, %v, %v)",
					tc.pos, pkg, local, ok, tc.wantPkg, tc.wantLocal, tc.wantOK)
			}
		})
	}
}

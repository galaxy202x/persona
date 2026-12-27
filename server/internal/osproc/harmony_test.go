//go:build unix

package osproc

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestHarmonySigningTools(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("PATH", t.TempDir())
	file := filepath.Join(dir, "node with spaces")
	run := func() error { return signHarmonyBinary(t.Context(), file, []string{dir}) }
	if err := run(); err == nil || !strings.Contains(err.Error(), "Run brew install ohos-selfsign or install binary-sign-tool from the HarmonyOS SDK") {
		t.Fatalf("missing signer: %v", err)
	}
	for _, tc := range []struct{ name, script string }{
		{"binary-sign-tool", `[ "$#" = 7 ] && [ "$1 $2 $3 $4" = "sign -selfSign 1 -inFile" ] && [ "$5" = "$7" ] && [ "$6" = -outFile ] && echo sdk > "$5"`},
		{"selfsign", `[ "$#" = 1 ] && echo local > "$1"`},
	} {
		if err := os.WriteFile(filepath.Join(dir, tc.name), []byte("#!/bin/sh\n"+tc.script+"\n"), 0700); err != nil {
			t.Fatal(err)
		}
		if err := run(); err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(file)
		if err != nil || strings.TrimSpace(string(got)) != map[string]string{"selfsign": "local", "binary-sign-tool": "sdk"}[tc.name] {
			t.Fatalf("signer %s: %q, %v", tc.name, got, err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "selfsign"), []byte("#!/bin/sh\nexit 1\n"), 0700); err != nil {
		t.Fatal(err)
	}
	if err := run(); err == nil || !strings.Contains(err.Error(), "selfsign could not sign the binary for HarmonyOS") {
		t.Fatalf("unexpected signing error: %v", err)
	}
}

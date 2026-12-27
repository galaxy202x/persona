package osproc

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"time"
)

// HarmonyToolDirs are the additional search paths for a HiShell login.
func HarmonyToolDirs(home string) []string {
	if !IsHarmonyOS() {
		return nil
	}
	dirs := []string{"/data/app/bin", "/data/service/hnp/bin"}
	if !filepath.IsAbs(home) {
		return dirs
	}
	return append([]string{filepath.Join(home, ".harmonybrew/bin"), filepath.Join(home, ".harmonybrew/sbin")}, dirs...)
}

// SignHarmonyBinary signs a verified, unpublished download before its first execution.
// Neither a missing tool nor a signing failure permits an unsigned fallback.
func SignHarmonyBinary(ctx context.Context, path string) error {
	if !IsHarmonyOS() {
		return nil
	}
	home, _ := os.UserHomeDir()
	return signHarmonyBinary(ctx, path, HarmonyToolDirs(home))
}

func signHarmonyBinary(ctx context.Context, path string, dirs []string) error {
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	for _, name := range []string{"selfsign", "binary-sign-tool"} {
		tool, err := exec.LookPath(name)
		if err != nil {
			for _, dir := range dirs {
				if tool, err = exec.LookPath(filepath.Join(dir, name)); err == nil {
					break
				}
			}
		}
		if err != nil {
			continue
		}
		args := []string{path}
		if name == "binary-sign-tool" {
			args = []string{"sign", "-selfSign", "1", "-inFile", path, "-outFile", path}
		}
		if err := exec.CommandContext(ctx, tool, args...).Run(); err != nil {
			return fmt.Errorf("%s could not sign the binary for HarmonyOS: %w", name, err)
		}
		return nil
	}
	return fmt.Errorf("HarmonyOS requires a local signature. Run brew install ohos-selfsign or install binary-sign-tool from the HarmonyOS SDK.")
}

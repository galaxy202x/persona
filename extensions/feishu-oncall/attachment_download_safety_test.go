package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWatcherImageDownloadRejectsSymlinkDirectoriesAndFiles(t *testing.T) {
	t.Run("symlink subdir", func(t *testing.T) {
		root := t.TempDir()
		outside := t.TempDir()
		const seg = "trigger_demo"
		if err := os.Symlink(outside, filepath.Join(root, seg)); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		bridge := &fakeFeishuBridge{downloadFn: func(_, fileKey, destDir string) (string, error) {
			out := filepath.Join(destDir, fileKey+".png")
			return out, os.WriteFile(out, []byte("png"), 0o600)
		}}
		saved, errs := downloadFeishuImages(context.Background(), bridge, root, seg, []feishuImageRef{
			{MessageID: "om_1", FileKey: "img_1"},
		})
		if len(saved) != 0 || len(errs) == 0 {
			t.Fatalf("symlink destination accepted: saved=%v errs=%v", saved, errs)
		}
		if _, err := os.Stat(filepath.Join(outside, "img_1.png")); !os.IsNotExist(err) {
			t.Fatalf("file written through symlink: %v", err)
		}
	})

	t.Run("symlink root", func(t *testing.T) {
		outside := t.TempDir()
		stale := filepath.Join(outside, "old.png")
		if err := os.WriteFile(stale, []byte("old"), 0o600); err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-8 * 24 * time.Hour)
		_ = os.Chtimes(stale, old, old)
		root := filepath.Join(t.TempDir(), "attachments-link")
		if err := os.Symlink(outside, root); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		bridge := &fakeFeishuBridge{downloadFn: func(_, fileKey, destDir string) (string, error) {
			out := filepath.Join(destDir, fileKey+".png")
			return out, os.WriteFile(out, []byte("png"), 0o600)
		}}
		saved, errs := downloadFeishuImages(context.Background(), bridge, root, "trigger_demo", []feishuImageRef{
			{MessageID: "om_1", FileKey: "img_1"},
		})
		if len(saved) != 0 || len(errs) == 0 {
			t.Fatalf("symlink root accepted: saved=%v errs=%v", saved, errs)
		}
		if _, err := os.Stat(stale); err != nil {
			t.Fatalf("prune walked symlink root: %v", err)
		}
	})

	t.Run("symlink downloaded file", func(t *testing.T) {
		root := t.TempDir()
		target := filepath.Join(t.TempDir(), "target.png")
		if err := os.WriteFile(target, []byte("png"), 0o600); err != nil {
			t.Fatal(err)
		}
		bridge := &fakeFeishuBridge{downloadFn: func(_, fileKey, destDir string) (string, error) {
			link := filepath.Join(destDir, fileKey+".png")
			if err := os.Symlink(target, link); err != nil {
				return "", err
			}
			return link, nil
		}}
		saved, errs := downloadFeishuImages(context.Background(), bridge, root, "trigger_demo", []feishuImageRef{
			{MessageID: "om_1", FileKey: "img_1"},
		})
		if len(saved) != 0 || len(errs) == 0 {
			t.Fatalf("symlink file accepted: saved=%v errs=%v", saved, errs)
		}
	})

	t.Run("symlinked ancestor allowed", func(t *testing.T) {
		base := t.TempDir()
		real := filepath.Join(base, "real")
		if err := os.MkdirAll(real, 0o700); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(base, "link")
		if err := os.Symlink(real, link); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		root := filepath.Join(link, "attachments")
		bridge := &fakeFeishuBridge{downloadFn: func(_, fileKey, destDir string) (string, error) {
			out := filepath.Join(destDir, fileKey+".png")
			return out, os.WriteFile(out, []byte("png"), 0o600)
		}}
		saved, errs := downloadFeishuImages(context.Background(), bridge, root, "trigger_demo", []feishuImageRef{
			{MessageID: "om_1", FileKey: "img_1"},
		})
		if len(saved) != 1 || len(errs) != 0 {
			t.Fatalf("symlinked ancestor rejected: saved=%v errs=%v", saved, errs)
		}
		if _, err := os.Stat(saved[0]); err != nil {
			t.Fatalf("downloaded file missing: %v", err)
		}
	})

	t.Run("preexisting symlink not overwritten", func(t *testing.T) {
		root := t.TempDir()
		const seg = "trigger_demo"
		destDir := filepath.Join(root, seg)
		if err := os.MkdirAll(destDir, 0o700); err != nil {
			t.Fatal(err)
		}
		target := filepath.Join(t.TempDir(), "target.txt")
		if err := os.WriteFile(target, []byte("original"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(destDir, "img_1.png")); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		bridge := &fakeFeishuBridge{downloadFn: func(_, fileKey, destDir string) (string, error) {
			out := filepath.Join(destDir, fileKey+".png")
			return out, os.WriteFile(out, []byte("png"), 0o600)
		}}
		saved, errs := downloadFeishuImages(context.Background(), bridge, root, seg, []feishuImageRef{
			{MessageID: "om_1", FileKey: "img_1"},
		})
		if len(saved) != 1 || len(errs) != 0 {
			t.Fatalf("fresh batch directory not used: saved=%v errs=%v", saved, errs)
		}
		got, err := os.ReadFile(target)
		if err != nil || string(got) != "original" {
			t.Fatalf("pre-existing symlink target was overwritten: %q err=%v", got, err)
		}
	})

	t.Run("resolveSavedImagePath symlink", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "target.png")
		if err := os.WriteFile(target, []byte("png"), 0o600); err != nil {
			t.Fatal(err)
		}
		link := filepath.Join(dir, "img_link.png")
		if err := os.Symlink(target, link); err != nil {
			t.Skipf("symlink unavailable: %v", err)
		}
		if got := resolveSavedImagePath(dir, "img_link", `{"saved_path":"img_link.png"}`); got != "" {
			t.Fatalf("resolveSavedImagePath accepted symlink: %q", got)
		}
	})
}

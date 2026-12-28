package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/sdk/go/wire"
)

func openPicker(t *testing.T, s *importer, h *testHub) string {
	t.Helper()
	r := s.pick(t.Context(), h, "devices")
	if r.View == nil {
		t.Fatal(r.Toast)
	}
	if err := wire.CheckView(r.View); err != nil {
		t.Fatal(err)
	}
	if raw := string(encode(r)); strings.Contains(raw, "test-device") || strings.Contains(raw, "credential-x") {
		t.Fatal("identifier exposed")
	}
	for _, c := range r.View.Sections[0].Items {
		if strings.HasPrefix(c.Title, "Synthetic wearable · ") && c.Action.Confirm != "" {
			return c.Action.ID
		}
	}
	t.Fatal("target missing")
	return ""
}

func TestDevicePickerPersistsOneHash(t *testing.T) {
	s, h := fixture(t, exampleRecord())
	s.cfg.Device = ""
	s.dir = t.TempDir()
	h.devices[1].Name = "Synthetic\nwearable"
	h.devices[1].CredentialID = "credential-x"
	if _, e := s.run(t.Context(), h, false); e == nil || len(h.trace) != 0 {
		t.Fatal("auto-selected a device")
	}
	token := openPicker(t, s, h)
	if s.selection() != "" || len(h.trace) != 1 {
		t.Fatal("discovery caused side effects")
	}
	if r := s.pick(t.Context(), h, token); r.View == nil || wire.CheckView(r.View) != nil || len(h.trace) != 2 {
		t.Fatal("selection did not refresh", r.Toast)
	}
	if key := s.selection(); key != deviceKey("test-device") {
		t.Fatal("wrong device")
	}
	path := filepath.Join(s.dir, preference)
	raw, err := os.ReadFile(path)
	info, statErr := os.Stat(path)
	if err != nil || statErr != nil || string(raw) != s.selection() || info.Mode().Perm() != 0600 {
		t.Fatal("unsafe prefs", err, statErr)
	}
	if r := s.pick(t.Context(), h, token); r.Toast == "" || len(h.trace) != 2 {
		t.Fatal("reused token")
	}
	after, _ := fixture(t)
	after.cfg.Device = "unselected"
	if err := after.loadSelection(s.dir); err != nil {
		t.Fatal(err)
	}
	if result, e := after.run(t.Context(), h, false); e != nil || result.count != 1 {
		t.Fatal(result, e)
	}
	if r := after.pick(t.Context(), h, "clear"); r.View == nil || after.selection() != "" {
		t.Fatal("could not clear")
	}
	restarted, _ := fixture(t)
	if err := restarted.loadSelection(s.dir); err != nil || restarted.selection() != "" {
		t.Fatal("reverted to old binding", err)
	}
}

func TestLoadSelectionConfinesBindingFile(t *testing.T) {
	valid := deviceKey("test-device")
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, preference), []byte(valid), 0600); err != nil {
		t.Fatal(err)
	}
	var good importer
	if err := good.loadSelection(dir); err != nil || good.selection() != valid {
		t.Fatalf("valid binding rejected: %v", err)
	}

	t.Run("symlink", func(t *testing.T) {
		outside := t.TempDir()
		target := filepath.Join(outside, "binding")
		if err := os.WriteFile(target, []byte(valid), 0600); err != nil {
			t.Fatal(err)
		}
		linked := t.TempDir()
		if err := os.Symlink(target, filepath.Join(linked, preference)); err != nil {
			t.Skipf("symlink unsupported: %v", err)
		}
		var s importer
		if err := s.loadSelection(linked); err == nil || s.selection() != "" {
			t.Fatal("followed symlinked binding")
		}
	})
	t.Run("non-regular", func(t *testing.T) {
		directory := t.TempDir()
		if err := os.Mkdir(filepath.Join(directory, preference), 0700); err != nil {
			t.Fatal(err)
		}
		var s2 importer
		if err := s2.loadSelection(directory); err == nil {
			t.Fatal("accepted non-regular binding")
		}
	})
	t.Run("oversized", func(t *testing.T) {
		oversized := t.TempDir()
		if err := os.WriteFile(filepath.Join(oversized, preference), []byte(valid+strings.Repeat("0", 1<<20)), 0600); err != nil {
			t.Fatal(err)
		}
		var s3 importer
		if err := s3.loadSelection(oversized); err == nil {
			t.Fatal("accepted oversized binding")
		}
	})
}

func TestDevicePickerFailsClosed(t *testing.T) {
	s, h := fixture(t)
	h.devices[1].Name = "Synthetic wearable"
	s.cfg.Device = ""
	s.cfg.Import = false
	if r := s.pick(t.Context(), h, "devices"); r.Toast == "" || len(h.trace) != 0 {
		t.Fatal("discovery despite disabled import")
	}
	s.cfg.Import = true
	if r := s.pick(t.Context(), h, "pick_test-device"); r.Toast == "" || len(h.trace) != 0 {
		t.Fatal("forged choice")
	}
	token := openPicker(t, s, h)
	h.devices[1].Online = false
	if r := s.pick(t.Context(), h, token); r.Toast == "" || s.selection() != "" {
		t.Fatal("stale choice")
	}
	h.devices[1].Online = true
	token = openPicker(t, s, h)
	if r := s.pick(t.Context(), h, token); r.Toast == "" || s.selection() != "" {
		t.Fatal("bound without persistence")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, preference), []byte("bad"), 0600); err != nil {
		t.Fatal(err)
	}
	if s.loadSelection(dir) == nil {
		t.Fatal("accepted corrupted preferences")
	}
	h.devices = append(h.devices, h.devices[1])
	h.devices[0].ProtocolVersion = 2
	if v := s.pick(t.Context(), h, "devices").View; v == nil || wire.CheckView(v) != nil || len(s.choices) != 0 {
		t.Fatal("ambiguous or unsupported device")
	}
}

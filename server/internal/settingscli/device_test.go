package settingscli

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/devicewire"
)

const testDeviceTarget = "0123456789abcdef01234567"

func TestDeviceSettingsCLI(t *testing.T) {
	state := map[devicewire.DevicePrefKey]devicewire.DevicePrefValue{
		devicewire.DevicePrefKeyDeviceLabsTerminalLocalOutput: devicewire.DevicePrefValueOff,
		devicewire.DevicePrefKeyDeviceTheme:                   devicewire.DevicePrefValueDark,
	}
	defaults := map[devicewire.DevicePrefKey]devicewire.DevicePrefValue{
		devicewire.DevicePrefKeyDeviceLabsTerminalLocalOutput: devicewire.DevicePrefValueOff,
		devicewire.DevicePrefKeyDeviceTheme:                   devicewire.DevicePrefValueSystem,
	}
	var posts []map[string]any
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.URL.Path == devicePrefsPath && r.Method == http.MethodGet {
			q := r.URL.Query().Get("query")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"settings": devicewire.FilterDevicePrefOptions(q),
				"targets":  []assistantwire.DevicePrefTarget{{ID: testDeviceTarget, Kind: devicewire.DevicePrefClientKindBrowser}},
			})
			return
		}
		if r.URL.Path == devicePrefsPath && r.Method == http.MethodPost {
			var body map[string]any
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			posts = append(posts, body)
			key := devicewire.DevicePrefKey(body["key"].(string))
			action := body["action"].(string)
			if action == "get" {
				_ = json.NewEncoder(w).Encode(assistantwire.DevicePrefReply{
					DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: state[key], Default: defaults[key]},
					Target:           assistantwire.DevicePrefTarget{ID: testDeviceTarget, Kind: devicewire.DevicePrefClientKindBrowser},
				})
				return
			}
			after := devicewire.DevicePrefValue(body["value"].(string))
			state[key] = after
			_ = json.NewEncoder(w).Encode(assistantwire.DevicePrefReply{
				DevicePrefResult: devicewire.DevicePrefResult{Status: devicewire.DevicePrefStatusOk, Value: after},
				Target:           assistantwire.DevicePrefTarget{ID: testDeviceTarget, Kind: devicewire.DevicePrefClientKindBrowser},
			})
			return
		}
		w.WriteHeader(http.StatusNotFound)
	}))
	defer h.Close()

	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_LISTEN", "")
	if err := os.WriteFile(filepath.Join(home, "hub.json"), []byte(`{"listen":"`+h.Listener.Addr().String()+`","token":"fixture"}`), 0600); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) (string, error) {
		t.Helper()
		var buf bytes.Buffer
		err := Settings(t.Context(), args, &buf)
		return buf.String(), err
	}

	// List targets and filter by query.
	out, err := run("device", "ls", "terminal_local_output", "--json")
	if err != nil || !strings.Contains(out, "device.labs.terminal_local_output") || !strings.Contains(out, testDeviceTarget) {
		t.Fatalf("device ls = %q (%v)", out, err)
	}

	// Get current value.
	out, err = run("device", "get", "device.labs.terminal_local_output", "--target", testDeviceTarget, "--json")
	if err != nil || !strings.Contains(out, `"value":"off"`) {
		t.Fatalf("device get = %q (%v)", out, err)
	}

	// Preview does not mutate.
	posts = nil
	out, err = run("device", "set", "device.labs.terminal_local_output", "on", "--target", testDeviceTarget, "--json")
	if err != nil || !strings.Contains(out, `"applied":false`) || state[devicewire.DevicePrefKeyDeviceLabsTerminalLocalOutput] != devicewire.DevicePrefValueOff || len(posts) != 1 {
		t.Fatalf("device preview = %q (%v) state=%s posts=%d", out, err, state[devicewire.DevicePrefKeyDeviceLabsTerminalLocalOutput], len(posts))
	}

	// Apply mutates with CAS and reads back.
	posts = nil
	out, err = run("device", "set", "device.labs.terminal_local_output", "on", "--target", testDeviceTarget, "--apply", "--json")
	if err != nil || !strings.Contains(out, `"applied":true`) || state[devicewire.DevicePrefKeyDeviceLabsTerminalLocalOutput] != devicewire.DevicePrefValueOn || len(posts) != 3 {
		t.Fatalf("device apply = %q (%v) state=%s posts=%d", out, err, state[devicewire.DevicePrefKeyDeviceLabsTerminalLocalOutput], len(posts))
	}

	// Reset restores default with read-back.
	posts = nil
	out, err = run("device", "reset", "device.theme", "--target", testDeviceTarget, "--apply", "--json")
	if err != nil || !strings.Contains(out, `"after":"system"`) || state[devicewire.DevicePrefKeyDeviceTheme] != devicewire.DevicePrefValueSystem {
		t.Fatalf("device reset = %q (%v) state=%s", out, err, state[devicewire.DevicePrefKeyDeviceTheme])
	}

	// Protected safety toggle refuses without contacting hub.
	posts = nil
	if _, err := run("device", "set", "device.confirm_outward_actions", "off", "--target", testDeviceTarget, "--apply"); !errors.Is(err, ErrProtected) || len(posts) != 0 {
		t.Fatalf("confirm_outward_actions write = %v posts=%d, want ErrProtected with 0 posts", err, len(posts))
	}

	// Gesture-only preference refuses with clear error without contacting hub.
	posts = nil
	if _, err := run("device", "set", "device.pwa_install", "on", "--target", testDeviceTarget, "--apply"); err == nil || !strings.Contains(err.Error(), "user_gesture_required") || len(posts) != 0 {
		t.Fatalf("gesture write = %v posts=%d", err, len(posts))
	}
}

func TestHubSettingsCLI(t *testing.T) {
	locale := "en"
	configured := false
	putAccountLang := 0
	manual := false
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case accountLanguagePath:
			if r.Method == http.MethodPut {
				putAccountLang++
				var body struct{ Locale string }
				_ = json.NewDecoder(r.Body).Decode(&body)
				locale = body.Locale
				configured = true
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"locale": locale, "configured": configured})
		case readSettingsPath:
			if r.Method == http.MethodPut {
				var body struct{ Manual bool }
				_ = json.NewDecoder(r.Body).Decode(&body)
				manual = body.Manual
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"manual": manual})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer h.Close()

	home := t.TempDir()
	t.Setenv("PERSONA_HOME", home)
	t.Setenv("PERSONA_LISTEN", "")
	if err := os.WriteFile(filepath.Join(home, "hub.json"), []byte(`{"listen":"`+h.Listener.Addr().String()+`","token":"fixture"}`), 0600); err != nil {
		t.Fatal(err)
	}

	run := func(args ...string) (string, error) {
		t.Helper()
		var buf bytes.Buffer
		err := Settings(t.Context(), args, &buf)
		return buf.String(), err
	}

	// Setting matching locale when configured=false must still issue PUT on --apply.
	out, err := run("set", "account.language", "en", "--apply", "--json")
	if err != nil || !strings.Contains(out, `"applied":true`) || !configured || putAccountLang != 1 {
		t.Fatalf("unconfigured matching locale apply = %q (%v) configured=%v puts=%d", out, err, configured, putAccountLang)
	}
	out, err = run("set", "account.language", "zh-Hans", "--json")
	if err != nil || !strings.Contains(out, `"applied":false`) || locale != "en" {
		t.Fatalf("account.language preview = %q (%v) locale=%s", out, err, locale)
	}
	out, err = run("set", "account.language", "zh-Hans", "--apply", "--json")
	if err != nil || !strings.Contains(out, `"applied":true`) || locale != "zh-Hans" {
		t.Fatalf("account.language apply = %q (%v) locale=%s", out, err, locale)
	}
	out, err = run("enable", "sessions.manual_read", "--apply", "--json")
	if err != nil || !strings.Contains(out, `"applied":true`) || !manual {
		t.Fatalf("sessions.manual_read apply = %q (%v) manual=%v", out, err, manual)
	}
}

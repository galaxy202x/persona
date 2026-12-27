package devicewire_test

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/devicewire"
)

func TestDevicePrefCatalogMatchesSchemaKeysAndValues(t *testing.T) {
	opts := devicewire.DevicePrefOptions()
	seen := make(map[devicewire.DevicePrefKey]bool, len(opts))
	for _, opt := range opts {
		if !opt.Key.Valid() {
			t.Errorf("catalog key %q is not valid in schema", opt.Key)
		}
		if seen[opt.Key] {
			t.Errorf("duplicate catalog key %q", opt.Key)
		}
		seen[opt.Key] = true
		if opt.Gesture {
			if len(opt.Values) != 0 {
				t.Errorf("gesture key %q should not declare writable values: %v", opt.Key, opt.Values)
			}
			continue
		}
		if len(opt.Values) == 0 {
			t.Errorf("non-gesture key %q declares no allowed values", opt.Key)
		}
		for _, v := range opt.Values {
			if !v.Valid() {
				t.Errorf("key %q allows invalid wire value %q", opt.Key, v)
			}
		}
	}
	retiredCount := 0
	for _, key := range devicewire.DevicePrefKeys {
		opt, ok := devicewire.LookupDevicePrefOption(key)
		if !ok {
			t.Errorf("schema key %q missing from lookup catalog", key)
			continue
		}
		if !seen[key] {
			retiredCount++
			if !opt.Gesture && len(opt.Values) == 0 {
				t.Errorf("retired key %q declares no allowed values", key)
			}
		}
	}
	if len(opts)+retiredCount != len(devicewire.DevicePrefKeys) {
		t.Fatalf("active (%d) + retired (%d) != schema keys (%d)", len(opts), retiredCount, len(devicewire.DevicePrefKeys))
	}
	confirm, ok := devicewire.LookupDevicePrefOption(devicewire.DevicePrefKeyDeviceConfirmOutwardActions)
	if !ok || !confirm.Protected {
		t.Fatalf("confirm_outward_actions must remain protected: %+v", confirm)
	}
	filtered := devicewire.FilterDevicePrefOptions("terminal_local_output")
	if len(filtered) != 1 || filtered[0].Key != devicewire.DevicePrefKeyDeviceLabsTerminalLocalOutput {
		t.Fatalf("filter terminal_local_output = %+v", filtered)
	}
	if !slices.Contains(filtered[0].Values, devicewire.DevicePrefValueOn) || !slices.Contains(filtered[0].Values, devicewire.DevicePrefValueOff) {
		t.Fatalf("terminal_local_output values = %v", filtered[0].Values)
	}
	// A6 rolling-upgrade compatibility (#40233, #41609): retired lab keys stay valid on the wire and addressable via
	// LookupDevicePrefOption, while remaining hidden from user-facing DevicePrefOptions / FilterDevicePrefOptions lists.
	for _, tc := range []struct {
		key   devicewire.DevicePrefKey
		query string
	}{
		{devicewire.DevicePrefKeyDeviceLabsStagedNewAgent, "staged_new_agent"},
		{devicewire.DevicePrefKeyDeviceLabsHealthWorkspace, "health_workspace"},
		{devicewire.DevicePrefKeyDeviceLabsHealthDashboard, "health_dashboard"},
	} {
		if !tc.key.Valid() {
			t.Fatalf("retired lab key %q must remain valid on the wire for rolling upgrades", tc.key)
		}
		if _, ok := devicewire.LookupDevicePrefOption(tc.key); !ok {
			t.Fatalf("retired lab key %q must remain addressable via LookupDevicePrefOption", tc.key)
		}
		if seen[tc.key] || len(devicewire.FilterDevicePrefOptions(tc.query)) != 0 {
			t.Fatalf("retired lab key %q must be hidden from user-facing option lists", tc.key)
		}
	}
}

package extmgr

// The stored settings of the computers' built-in device programs: cua, ego and iphone.

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/i18n"
)

// deviceSettings is the one way computer, browser and iPhone control read and change what is stored for their program
// (TestDeviceSettingsAreReadInOnePlace). What is stored is the program's extension row, the same one the extension
// routes and the extension.<id> setting show and save, so each of them sees the others' changes and an older manager
// reads the row as it always did.
type deviceSettings struct {
	reg     *extension.Registry // nil before the extensions are attached: nothing is stored yet
	program string
}

func (h *Manager) deviceSettings(program string) deviceSettings {
	if h.extensions == nil {
		return deviceSettings{program: program}
	}
	return deviceSettings{reg: h.extensions.reg, program: program}
}

// snapshot is a copy, not the registry's shared *Extension: SetEnabled and SetConfig write its record under the
// registry lock while tells and refreshes read it here.
func (s deviceSettings) snapshot() *extension.Extension {
	if s.reg == nil {
		return nil
	}
	return s.reg.Snapshot(s.program)
}

// read fills in out with the settings and says true while the program's own switch is on; off, out is left alone.
func (s deviceSettings) read(out any) bool {
	p := s.snapshot()
	if p == nil || !p.Record.Enabled {
		return false
	}
	_ = json.Unmarshal(s.reg.Config(p), out)
	return true
}

// stored fills in out with the settings whether the program is on or not.
func (s deviceSettings) stored(out any) {
	if p := s.snapshot(); p != nil {
		_ = json.Unmarshal(s.reg.Config(p), out)
	}
}

// put adds value to the setting list, or takes it out; every other setting stays.
func (s deviceSettings) put(ctx context.Context, list, value string, on bool) error {
	p := s.snapshot()
	if p == nil {
		return i18n.ErrEnglish("hub-computer.err_no_extension", i18n.Args{"extension": s.program})
	}
	cfg := map[string]any{}
	saved, revision := s.reg.ConfigSnapshot(p)
	_ = json.Unmarshal(p.Schema.Effective(saved), &cfg)
	var values []string
	if raw, err := json.Marshal(cfg[list]); err == nil {
		_ = json.Unmarshal(raw, &values)
	}
	values = slices.DeleteFunc(values, func(v string) bool { return v == value })
	if on {
		values = append(values, value)
	}
	cfg[list] = values
	raw, _ := json.Marshal(cfg)
	_, err := s.reg.SaveConfig(ctx, s.program, raw, "app", true, revision)
	return err
}

// keep puts fields of next, a whole new configuration written against the snapshot p, back to what p has stored.
func (s deviceSettings) keep(p *extension.Extension, next map[string]json.RawMessage, fields []string) {
	stored := map[string]json.RawMessage{}
	_ = json.Unmarshal(s.reg.Config(p), &stored)
	for _, f := range fields {
		if v, ok := stored[f]; ok {
			next[f] = v
		} else {
			delete(next, f)
		}
	}
}

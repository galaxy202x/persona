package moduleslot_test

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/moduleslot"
	"pgregory.net/rapid"
)

func TestRapidInstallRefusal(t *testing.T) {
	turnOn := errors.New("turn it on first")
	rapid.Check(t, func(rt *rapid.T) {
		f := moduleslot.InstallFacts{
			ModuleOn:    rapid.Bool().Draw(rt, "on"),
			Compiled:    rapid.Bool().Draw(rt, "compiled"),
			SwitchedOff: rapid.Bool().Draw(rt, "switchedOff"),
			Official:    rapid.Bool().Draw(rt, "official"),
		}
		err := moduleslot.InstallRefusal(f, turnOn)
		if allowed := f.ModuleOn || f.Official && !f.Compiled && !f.SwitchedOff; allowed != (err == nil) {
			rt.Fatalf("%+v: %v", f, err)
		}
		// Turning the module on helps only with a package that would then be installed.
		if err != nil && (err == turnOn) != f.Official || err != nil && errors.Is(err, extension.ErrIdentity) == f.Official {
			rt.Fatalf("%+v: the wrong reason: %v", f, err)
		}
	})
}

func TestItemID(t *testing.T) {
	c := moduleslot.Contract{ID: "notes", Prefix: "notes"}
	for path, want := range map[string]string{
		"/api/v1/notes/n1": "n1", "/api/v1/notes/": "", "/api/v1/notes": "", "/api/v1/notes/n1/text": "", "/api/v1/other/n1": "",
	} {
		if got := c.ItemID(path); got != want {
			t.Errorf("ItemID(%q) = %q, want %q", path, got, want)
		}
	}
}

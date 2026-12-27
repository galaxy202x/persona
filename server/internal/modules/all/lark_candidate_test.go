package all

import (
	"testing"

	larkext "github.com/nwverse/persona/server/extensions/lark"
	"github.com/nwverse/persona/server/internal/builtinext"
	"github.com/nwverse/persona/server/internal/extension"
)

// The candidate in server/extensions/lark stays out of the host until the takeover handles what registering it does
// (docs/extensions/lark-migration.md "What registering it does").
func TestLarkCandidateIsNotRegistered(t *testing.T) {
	if _, ok := builtinext.LookupProgram("lark"); ok {
		t.Fatal("this build registers the Lark extension candidate. In the same change: 1. keep it out of the " +
			"extension list until the owner agrees to the switch; 2. keep an extension the owner already installed as " +
			"\"lark\" running, which registration alone switches off. See docs/extensions/lark-migration.md, " +
			"\"What registering it does\"")
	}
}

func TestLarkCandidateManifestIsAccepted(t *testing.T) {
	m, err := extension.Parse(larkext.Manifest)
	if err != nil {
		t.Fatal(err)
	}
	if m.ID != "lark" || m.Version != larkext.Program().Version {
		t.Fatalf("the manifest is %s %s, the program %s %s", m.ID, m.Version, larkext.Program().ID, larkext.Program().Version)
	}
}

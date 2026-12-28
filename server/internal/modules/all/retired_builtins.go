package all

// retired_builtins.go is the data-only list of default-on built-ins whose
// compiled copy a later release removes, each frozen at its last manifest. It
// ships no program: the extension manager restores the row the built-in would
// have had on an older server that really ran it, and the ordinary orphan
// takeover (#45088) continues it. An entry is inert while the built-in is still
// compiled in this build (the registry finds it), so a full build behaves as
// before. Only default-on built-ins that left the
// migrations.default_on_builtin.<id> receipt are listed; a default-off
// built-in already has a row once the owner enables it, and a built-in that
// never wrote the receipt needs its own evidence when it retires (#45504).

import (
	_ "embed"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/extension"
)

//go:embed retired_manifests/briefing.json
var retiredBriefingManifest []byte

//go:embed retired_manifests/second-opinion.json
var retiredSecondOpinionManifest []byte

//go:embed retired_manifests/web-publishing.json
var retiredWebPublishingManifest []byte

//go:embed retired_manifests/knowledge-history.json
var retiredKnowledgeHistoryManifest []byte

func init() {
	extension.SetRetiredBuiltinManifests(map[string]json.RawMessage{
		"briefing":          retiredBriefingManifest,
		"second-opinion":    retiredSecondOpinionManifest,
		"web-publishing":    retiredWebPublishingManifest,
		"knowledge-history": retiredKnowledgeHistoryManifest,
	})
}

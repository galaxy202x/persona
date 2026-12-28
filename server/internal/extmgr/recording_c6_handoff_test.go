package extmgr

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/extension"
)

// TestRecordingCandidateProvenanceAcceptsSignedOfficialMarketHandoff verifies
// Wave C6 provenance gating: verifyRecordingCandidateRoutes accepts both the
// compiled SourceBuiltin predecessor and a signed official-market
// SourceInstalled package, whether or not it took the built-in over, while
// rejecting unsigned, private-market, remote, or route-tampered packages.
func TestRecordingCandidateProvenanceAcceptsSignedOfficialMarketHandoff(t *testing.T) {
	h, _, marketManifest, rec := realAutoHandoffHub(t, recordingExtensionID, true)
	marketStore := h.store.(*marketTestStore)
	if err := marketStore.PutExtensionMarket(t.Context(), rec); err != nil {
		t.Fatalf("PutExtensionMarket: %v", err)
	}
	ms := h.marketsState()
	ms.mu.Lock()
	ms.loaded = true
	if ms.byID == nil {
		ms.byID = map[string]*marketState{}
	}
	ms.byID[rec.ID] = &marketState{rec: rec}
	ms.mu.Unlock()

	builtinExt := h.extensions.reg.SnapshotExact(recordingExtensionID)
	if !h.verifyRecordingCandidateRoutes(builtinExt) {
		t.Fatal("compiled SourceBuiltin recording candidate was rejected")
	}

	officialSuccess := &extension.Extension{
		Manifest: marketManifest,
		Full:     marketManifest,
		Record: extension.Record{
			ID:                 recordingExtensionID,
			Version:            marketManifest.Version,
			Source:             extension.SourceInstalled,
			Origin:             extension.MarketOrigin(rec.ID, recordingExtensionID),
			MarketKey:          extension.Official.SigningKey,
			BuiltinPredecessor: true,
			Enabled:            true,
			Granted:            marketManifest.Permissions,
		},
	}
	if !h.verifyRecordingCandidateRoutes(officialSuccess) {
		t.Fatal("signed official-market handoff recording package was rejected")
	}

	// Accept a market install that took no built-in over: it may come from a build without one.
	noPredecessor := *officialSuccess
	noPredecessor.Record.BuiltinPredecessor = false
	if !h.verifyRecordingCandidateRoutes(&noPredecessor) {
		t.Fatal("signed official-market recording package without BuiltinPredecessor was rejected")
	}

	// Reject a forged/private-market signing key.
	wrongKey := *officialSuccess
	wrongKey.Record.MarketKey = "forged-key"
	if h.verifyRecordingCandidateRoutes(&wrongKey) {
		t.Fatal("recording install signed with a non-official key must be rejected")
	}

	// Reject a remote extension claiming the recording slot.
	remoteExt := *officialSuccess
	remoteExt.Record.Remote = &extension.Remote{HTTPSocket: "/tmp/remote-recording.sock"}
	if h.verifyRecordingCandidateRoutes(&remoteExt) {
		t.Fatal("remote recording extension must be rejected")
	}

	// Reject a local/dev package without official market provenance.
	devExt := *officialSuccess
	devExt.Record.Source = extension.SourceDev
	if h.verifyRecordingCandidateRoutes(&devExt) {
		t.Fatal("dev-source recording extension must be rejected")
	}

	// Reject a manifest that drops a required recording route.
	raw, err := os.ReadFile(filepath.Join("../../../extensions/recording/persona-extension.json"))
	if err != nil {
		t.Fatalf("read extensions/recording manifest: %v", err)
	}
	var rawMap map[string]any
	if err := json.Unmarshal(raw, &rawMap); err != nil {
		t.Fatalf("unmarshal recording manifest: %v", err)
	}
	contributes := rawMap["contributes"].(map[string]any)
	apis := contributes["api"].([]any)
	api0 := apis[0].(map[string]any)
	routes := api0["routes"].([]any)
	api0["routes"] = routes[:len(routes)-1]
	tamperedRaw, err := json.Marshal(rawMap)
	if err != nil {
		t.Fatalf("marshal tampered manifest: %v", err)
	}
	tampered, err := extension.Parse(tamperedRaw)
	if err != nil {
		t.Fatalf("parse tampered manifest: %v", err)
	}
	tamperedExt := *officialSuccess
	tamperedExt.Manifest = tampered
	if h.verifyRecordingCandidateRoutes(&tamperedExt) {
		t.Fatal("recording manifest missing a migratable route must be rejected")
	}

	// guardExtensionPlan must refuse non-market installs claiming the recording slot or prefix.
	if _, err := h.guardExtensionPlan(t.Context(), []*extension.Preview{{Manifest: marketManifest}}); err != extension.ErrIdentity {
		t.Fatalf("guardExtensionPlan(non-market recording) = %v, want ErrIdentity", err)
	}
}

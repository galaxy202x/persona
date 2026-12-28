package extmgr

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"github.com/nwverse/persona/server/internal/extmgr/moduleslot"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	recordingC5dRunEnv    = "PERSONA_RECORDING_C5D_RUN_ID"
	recordingC5dPausedEnv = "PERSONA_RECORDING_C5D_PAUSED_START"
)

// prepareRecordingCandidateTrial applies the selected candidate writer to the built-in. A rowless standard built-in
// follows EnabledByDefault and normally needs no write; this also upgrades a rowless registration created before the
// default flipped. A persisted disabled row is an explicit owner choice and is never overwritten: the candidate stays
// off and the runtime fails closed. Enabling here still goes through the normal registry permission/problem checks.
func (h *Manager) prepareRecordingCandidateTrial(ctx context.Context, reg *extension.Registry) {
	runtime := h.recordingRuntime()
	if runtime == nil || !h.recordingCandidateSelected() || reg == nil {
		return
	}
	p := reg.SnapshotExact(recordingExtensionID)
	if p == nil {
		runtime.FailSelection(errors.New("recording candidate is not registered"))
		return
	}
	if p.Record.Enabled {
		return
	}
	if !p.Record.MemoryOnlyBuiltin() {
		runtime.FailSelection(errors.New("recording candidate was explicitly disabled; enable it before a candidate trial"))
		return
	}
	if err := reg.SetEnabled(ctx, recordingExtensionID, true, "recording-writer-trial"); err != nil {
		runtime.FailSelection(fmt.Errorf("enable recording candidate for this trial: %w", err))
		return
	}
	h.logf("recording: explicit candidate trial enabled the rowless built-in for this Manager")
}

func (h *Manager) notifyRecordingRuntimeChanged() {
	if h == nil {
		return
	}
	h.sendReport()
	if h.opts.ModuleAliasesChanged != nil {
		h.opts.ModuleAliasesChanged()
	}
	if h.opts.TranscriptionChanged != nil {
		h.opts.TranscriptionChanged() // a meeting can be transcribed only while recording runs
	}
}

type recordingProxyRun struct {
	runID      string
	generation uint64
	token      string
}

type recordingProxyRunContext struct{}

func withRecordingProxyRun(r *http.Request, run recordingProxyRun) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), recordingProxyRunContext{}, run))
}

func recordingProxyRunFrom(r *http.Request) (recordingProxyRun, bool) {
	run, ok := r.Context().Value(recordingProxyRunContext{}).(recordingProxyRun)
	return run, ok
}

func (h *Manager) recordingRuntime() *meetingbook.RecordingRuntime {
	if h == nil {
		return nil
	}
	return h.opts.RecordingRuntime
}

// recordingRequestRun admits one public recording request to the exact verified process generation. The returned run
// carries the Capture token so ReverseProxy rewriting cannot look up a newer credential later.
func (h *Manager) recordingRequestRun(hp *hubExtension) (recordingProxyRun, bool) {
	runtime := h.recordingRuntime()
	if !h.recordingCandidateSelected() || hp == nil || hp.id != recordingExtensionID || hp.proc == nil {
		return recordingProxyRun{}, false
	}
	runIDPtr := hp.recordingRunID.Load()
	if runIDPtr == nil || *runIDPtr == "" {
		return recordingProxyRun{}, false
	}
	runID := *runIDPtr
	generation := hp.proc.Generation()
	if generation == 0 || h.extensions.get(recordingExtensionID) != hp || !runtime.Ready() {
		return recordingProxyRun{}, false
	}
	boundRun, boundGeneration := runtime.RunIdentity()
	if boundRun != runID || boundGeneration != generation {
		return recordingProxyRun{}, false
	}
	tokenPtr := hp.recordingCaptureToken.Load()
	if tokenPtr == nil || *tokenPtr == "" {
		return recordingProxyRun{}, false
	}
	return recordingProxyRun{runID: runID, generation: generation, token: *tokenPtr}, true
}

func (h *Manager) admitRecordingRequest(w http.ResponseWriter, r *http.Request, hp *hubExtension) (*http.Request, func(), bool) {
	run, ok := h.recordingRequestRun(hp)
	if !ok {
		writeErr(w, http.StatusServiceUnavailable, meetingbook.ErrRecordingWriterUnavailable)
		return r, func() {}, false
	}
	release, err := h.recordingRuntime().Enter(r.Context())
	if err != nil {
		writeErr(w, http.StatusServiceUnavailable, err)
		return r, func() {}, false
	}
	return r.WithContext(context.WithValue(r.Context(), recordingProxyRunContext{}, run)), release, true
}

// recordingSlot is what a package needs to supply recording.
var recordingSlot = moduleslot.Contract{ID: recordingExtensionID, Prefix: "recordings", Routes: assistantwire.MigratableRecordingRoutes,
	Hub: []string{extension.ScopeKBRead, extension.ScopeModels}}

// tellRecordingPackaged tells the shared runtime whether the slot holds the complete official package, switched on with
// what the module needs of it. marketSpec answers from the saved markets, so a start without a network knows it too.
func (h *Manager) tellRecordingPackaged(reg *extension.Registry) {
	p := reg.SnapshotExact(recordingExtensionID)
	h.recordingRuntime().SetPackaged(p != nil && recordingSlot.Complete(p.Full) && slices.ContainsFunc(modapi.ExtensionModules(), func(m modapi.ExtensionModule) bool {
		return approvedModuleProvider(m, p.Record, h.marketSpec) && h.moduleProviderOn(m, p)
	}))
}

// heldInstallRefusal is the registry's HeldInstall: only recording's package may go in while its module is off.
func (h *Manager) heldInstallRefusal(ctx context.Context, m *extension.Manifest, official bool) error {
	var saved db.ModuleSwitch
	if h.store == nil || h.opts.EnableModule == nil {
		return extension.ErrIdentity
	}
	if _, err := h.store.Setting(ctx, db.ModulesSettingKey, &saved); err != nil {
		return err
	}
	return moduleslot.InstallRefusal(moduleslot.InstallFacts{Compiled: h.recordingRuntime().Compiled(),
		SwitchedOff: slices.Contains(saved.Disabled, m.ID), Official: official && recordingSlot.Complete(m)}, i18n.Err("extension-identity.recording_off"))
}

// openHeldModules turns on the modules whose packages the owner confirmed while they were off. It runs before the
// install commits: a module left on without a package is harmless, a package its module holds back is not.
func (h *Manager) openHeldModules(ctx context.Context, previewID string, refs []bundleRef) error {
	reg := h.extensions.reg
	for _, ref := range append([]bundleRef{{PreviewID: previewID}}, refs...) {
		pv := reg.PreviewOf(ref.PreviewID)
		if pv == nil || !reg.ModuleHeld(pv.Manifest.ID) {
			continue
		}
		// A held id has a preview only from the official market; the owner may have switched the module off since.
		if err := h.heldInstallRefusal(ctx, pv.Manifest, true); err != nil {
			return err
		}
		if err := h.opts.EnableModule(ctx, pv.Manifest.ID); err != nil {
			return err
		}
		reg.HoldModule(pv.Manifest.ID, false)
	}
	return nil
}

func (h *Manager) trustedRecordingProvenance(p *extension.Extension) bool {
	if p == nil || p.Record.Remote != nil || p.Record.StorageKey() != recordingExtensionID {
		return false
	}
	switch p.Record.Source {
	case extension.SourceBuiltin:
		return true
	case extension.SourceInstalled:
		// Whether it took a built-in over does not matter: installed on a build without one, it did not.
		return h.signedOfficialPackage(p.Record)
	default:
		return false
	}
}

func (h *Manager) verifyRecordingCandidateRoutes(p *extension.Extension) bool {
	if p == nil || p.Problem != "" || p.PendingBuiltin != nil || p.Manifest == nil ||
		!h.trustedRecordingProvenance(p) ||
		!p.Record.Enabled || !p.Record.Granted.Covers(p.Manifest.Permissions) {
		return false
	}
	return recordingSlot.Complete(p.Manifest)
}

// activateRecordingRun performs the narrow host-side checks that are available before first resume and then uses the
// run-bound activation reason. Durable projection recovery and richer bridge probes are deliberately required before
// this point by the candidate's own initialization; any failure leaves runtime not ready and all public writes closed.
func (h *Manager) activateRecordingRun(hp *hubExtension, runID string) {
	if h == nil || hp == nil || hp.proc == nil || runID == "" || !h.recordingCandidateSelected() {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	generation := hp.proc.Generation()
	if generation == 0 || h.extensions == nil || h.extensions.get(recordingExtensionID) != hp {
		return
	}
	p := h.extensions.reg.SnapshotExact(recordingExtensionID)
	if !h.verifyRecordingCandidateRoutes(p) {
		h.logf("recording candidate activation: provenance, grants or route set did not verify")
		return
	}
	if h.sessionBridge == nil || h.audioBridge == nil || h.transcriptionBridge == nil {
		h.logf("recording candidate activation: required host bridges are unavailable")
		return
	}
	runtime := h.recordingRuntime()
	runtime.SetControl(&recordingCandidateControl{h: h})
	runtime.SetEnhancementTransport(&recordingEnhancementTransport{h: h})
	runtime.SetRoomToolTransport(&recordingRoomToolTransport{h: h})
	runtime.BindCandidateRun(runID, generation)
	tokenPtr := hp.recordingCaptureToken.Load()
	if tokenPtr == nil || *tokenPtr == "" {
		h.logf("recording candidate activation: run capture token is missing")
		return
	}
	capture, err := meetingbook.NewCaptureBridge(hp.socket, *tokenPtr,
		meetingbook.WithCaptureAskFromCaptions(), meetingbook.WithCaptureMarkOwnerAsked())
	if err != nil {
		h.logf("recording candidate activation: capture bridge: %v", err)
		return
	}
	if err := runtime.BindCandidateCapture(runID, generation, capture); err != nil {
		h.logf("recording candidate activation: %v", err)
		return
	}
	if err := runtime.RecoverCaptureProjection(ctx); err != nil {
		h.logf("recording candidate activation: durable capture projection recovery failed: %v", err)
		runtime.ClearCandidateCapture(runID, generation)
		return
	}
	result, supported, err := hp.proc.Drain(ctx, extension.DrainParams{
		Action: extension.DrainActionResume, Reason: "c5d-activate:" + runID,
	})
	if err != nil || !supported || !result.Resumed {
		h.logf("recording candidate activation: run %s generation %d resume failed: supported=%v err=%v", runID, generation, supported, err)
		runtime.ClearCandidateCapture(runID, generation)
		return
	}
	if hp.proc.Generation() != generation || h.extensions.get(recordingExtensionID) != hp {
		runtime.ClearCandidateCapture(runID, generation)
		return
	}
	runtime.SetCandidateReady(runID, generation, true)
	h.notifyRecordingRuntimeChanged()
	h.closeRecordingWithRun(hp.proc, runtime, runID, generation)
}

// closeRecordingWithRun closes recording again when proc's run ends, and at once when it ended since it was checked.
func (h *Manager) closeRecordingWithRun(proc *host.Proc, runtime *meetingbook.RecordingRuntime, runID string, generation uint64) {
	closed := func() {
		runtime.SetCandidateReady(runID, generation, false)
		runtime.ClearCandidateCapture(runID, generation)
		h.notifyRecordingRuntimeChanged()
	}
	runCtx, cancelRun, ok := proc.BindRun(context.Background())
	if !ok { // cancelRun is nil
		closed()
		return
	}
	go func() {
		defer cancelRun()
		<-runCtx.Done()
		closed()
	}()
}

type recordingCandidateControl struct{ h *Manager }

func (c *recordingCandidateControl) current() (*hubExtension, string, uint64, error) {
	if c == nil || c.h == nil || c.h.extensions == nil {
		return nil, "", 0, errors.New("candidate runtime is unavailable")
	}
	hp := c.h.extensions.get(recordingExtensionID)
	if hp == nil || hp.proc == nil {
		return nil, "", 0, errors.New("candidate process is offline")
	}
	runPtr := hp.recordingRunID.Load()
	if runPtr == nil || *runPtr == "" {
		return nil, "", 0, errors.New("candidate run identity is missing")
	}
	generation := hp.proc.Generation()
	if generation == 0 {
		return nil, "", 0, errors.New("candidate generation is unavailable")
	}
	return hp, *runPtr, generation, nil
}

func (c *recordingCandidateControl) readStatus(ctx context.Context, drain bool) (wire.DrainResult, c5dDrainDetail, error) {
	var out c5dDrainDetail
	hp, _, generation, err := c.current()
	if err != nil {
		return wire.DrainResult{}, out, err
	}
	action := extension.DrainActionStatus
	if drain {
		action = extension.DrainActionDrain
	}
	result, supported, err := hp.proc.Drain(ctx, extension.DrainParams{Action: action})
	if err != nil {
		return wire.DrainResult{}, out, err
	}
	if !supported || result.Detail == "" {
		return wire.DrainResult{}, out, errors.New("candidate did not provide an instance drain receipt")
	}
	if err := json.Unmarshal([]byte(result.Detail), &out); err != nil {
		return wire.DrainResult{}, out, errors.New("candidate drain receipt is malformed")
	}
	if hp.proc.Generation() != generation || c.h.extensions.get(recordingExtensionID) != hp {
		return wire.DrainResult{}, out, errors.New("candidate generation changed during status read")
	}
	return result, out, nil
}

func (c *recordingCandidateControl) status(ctx context.Context, drain bool) (meetingbook.DrainReceipt, error) {
	_, runID, generation, err := c.current()
	if err != nil {
		return meetingbook.DrainReceipt{}, err
	}
	result, detail, err := c.readStatus(ctx, drain)
	if err != nil {
		return meetingbook.DrainReceipt{}, err
	}
	active := detail.ActiveCaptures + detail.PhoneStreams
	return meetingbook.DrainReceipt{
		Mode: meetingbook.WriterCandidate, RunID: extwire.RecordingRunID(runID), Generation: generation,
		Supported: true, Drained: result.Drained, SafeToCutover: result.SafeToCutover,
		Committing: result.Committing, ActiveCaptures: active, OpenFeeds: detail.OpenFeeds,
		InFlight: detail.InFlight, Deliveries: detail.Deliveries,
	}, nil
}

// ConnectionIDs returns the candidate's real phone and Capture connection ids for the resident ?now=1 view.
func (c *recordingCandidateControl) ConnectionIDs(ctx context.Context) (map[string]bool, error) {
	_, detail, err := c.readStatus(ctx, false)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(detail.PhoneIDs)+len(detail.CaptureIDs))
	for _, id := range detail.PhoneIDs {
		out[id] = true
	}
	for _, id := range detail.CaptureIDs {
		out[id] = true
	}
	return out, nil
}

func (c *recordingCandidateControl) ActiveCount(ctx context.Context) (int, error) {
	receipt, err := c.status(ctx, false)
	if err != nil {
		return 0, err
	}
	return receipt.ActiveCaptures, nil
}

func (c *recordingCandidateControl) DrainWriter(ctx context.Context) (meetingbook.DrainReceipt, error) {
	return c.status(ctx, true)
}

func (c *recordingCandidateControl) StopWriter(_ context.Context, receipt meetingbook.DrainReceipt) error {
	hp, runID, generation, err := c.current()
	if err != nil {
		return err
	}
	if string(receipt.RunID) != runID || receipt.Generation != generation {
		return errors.New("candidate stop receipt does not match the current run")
	}
	if !hp.stopGeneration(generation) {
		return errors.New("candidate generation changed before stop")
	}
	return nil
}

func (c *recordingCandidateControl) RevokeWriter(context.Context) error {
	c.h.revokeSessionBridge(recordingExtensionID)
	c.h.revokeAudioBridge(recordingExtensionID)
	c.h.revokeTranscriptionBridge(recordingExtensionID)
	return nil
}

type recordingEnhancementTransport struct{ h *Manager }

func (t *recordingEnhancementTransport) post(ctx context.Context, op, id string, input, output any) error {
	raw, err := json.Marshal(input)
	if err != nil {
		return err
	}
	query := url.Values{"op": {op}, "id": {id}}
	return postRecordingCandidate(ctx, t.h, "/c5d/enhancement", query, raw, output)
}

func postRecordingCandidate(ctx context.Context, h *Manager, path string, query url.Values, raw []byte, output any) error {
	control := &recordingCandidateControl{h: h}
	hp, _, generation, err := control.current()
	if err != nil {
		return err
	}
	tokenPtr := hp.recordingCaptureToken.Load()
	if tokenPtr == nil || *tokenPtr == "" {
		return errors.New("candidate run credential is missing")
	}
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://plugin"+path+"?"+query.Encode(), bytes.NewReader(raw))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+*tokenPtr)
	req.Header.Set("Content-Type", "application/json")
	res, err := hp.client.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return fmt.Errorf("candidate %s returned HTTP %d", path, res.StatusCode)
	}
	if output != nil {
		if err := json.NewDecoder(io.LimitReader(res.Body, 4<<20)).Decode(output); err != nil {
			return err
		}
	}
	if hp.proc.Generation() != generation || h.extensions.get(recordingExtensionID) != hp {
		return errors.New("candidate generation changed during the private call")
	}
	return nil
}

type recordingRoomToolTransport struct{ h *Manager }

func (t *recordingRoomToolTransport) RoomToolCall(ctx context.Context, recording, name string, args json.RawMessage) (string, bool, json.RawMessage, error) {
	var out struct {
		Text    string          `json:"text"`
		Failed  bool            `json:"failed"`
		Sources json.RawMessage `json:"sources"`
	}
	query := url.Values{"id": {recording}, "name": {name}}
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	if err := postRecordingCandidate(ctx, t.h, "/c5d/room-tool", query, args, &out); err != nil {
		return "", false, nil, err
	}
	return out.Text, out.Failed, out.Sources, nil
}

func (t *recordingEnhancementTransport) ImportSpeakerTurns(rawID string, req any, _ time.Time) (bool, error) {
	var out struct {
		Changed bool `json:"changed"`
	}
	if err := t.post(context.Background(), "speakers", rawID, req, &out); err != nil {
		return false, err
	}
	return out.Changed, nil
}

func (t *recordingEnhancementTransport) ArmRegeneration(rawID string, silent bool) error {
	return t.post(context.Background(), "regenerate", rawID, map[string]any{"silent": silent}, nil)
}

type c5dDrainDetail struct {
	ActivationPending bool     `json:"activation_pending"`
	ActiveCaptures    int      `json:"active_captures"`
	PhoneStreams      int      `json:"phone_streams"`
	OpenFeeds         int      `json:"open_feeds"`
	InFlight          int      `json:"in_flight"`
	Deliveries        int      `json:"deliveries"`
	PhoneIDs          []string `json:"phone_ids,omitempty"`
	CaptureIDs        []string `json:"capture_ids,omitempty"`
}

func (h *Manager) switchRecordingWriter(ctx context.Context, req ExtensionDrainRequest) ExtensionDrainReport {
	report := ExtensionDrainReport{AllSafe: false, Drained: false, Extensions: []ExtensionDrainItem{}}
	fail := func(err error) ExtensionDrainReport {
		report.Extensions = append(report.Extensions, ExtensionDrainItem{ID: wireids.ExtensionID(recordingExtensionID), Error: err.Error()})
		return report
	}
	if len(req.ExtensionIDs) != 1 || string(req.ExtensionIDs[0]) != recordingExtensionID {
		return fail(errors.New("recording writer trial requires --id recording"))
	}
	target := meetingbook.WriterMode(req.RecordingWriter)
	if target != meetingbook.WriterLegacy && target != meetingbook.WriterCandidate {
		return fail(fmt.Errorf("unknown recording writer %q", req.RecordingWriter))
	}
	if h.opts.RestartManager == nil {
		return fail(errors.New("supervised Manager restart is unavailable; writer selection was not changed"))
	}
	store, ok := h.opts.Store.(meetingbook.WriterSettingStore)
	if !ok {
		return fail(errors.New("revisioned Manager settings are unavailable"))
	}
	result, err := h.recordingRuntime().SwitchWriter(ctx, target, store)
	if err != nil {
		return fail(err)
	}
	report.AllSafe, report.Drained = true, true
	report.RecordingTrial = &extwire.RecordingWriterTrial{
		Mode: string(result.Mode), Previous: string(result.Previous), Directory: string(result.DirectoryID),
		Receipt: result.Receipt, RestartRequired: result.RestartRequired, SavedRevision: result.SavedRevision,
	}
	restart := h.opts.RestartManager
	time.AfterFunc(500*time.Millisecond, restart)
	return report
}

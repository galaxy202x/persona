package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/modapi"
)

type fakeClaimMigrationService struct {
	report          db.HealthMigrationPreflightReport
	preflightErr    error
	lastInput       db.HealthMigrationPreflightInput
	lastMigrationID string
	resumeRun       *db.HealthMigrationRun
	resumeErr       error
	beginRun        *db.HealthMigrationRun
	beginErr        error
	importErr       error
	verifyReadback  *db.HealthMigrationVerificationReadback
	verifyErr       error
	claimAuthority  db.HealthAuthority
	claimErr        error
	recovery        db.HealthMigrationRecoveryManifest
	recoveryErr     error
	abortManifest   db.HealthMigrationRecoveryManifest
	abortErr        error
	currentRun      *db.HealthMigrationRun

	preflights   int
	begins       int
	imports      int
	verifies     int
	claims       int
	recoveries   int
	aborts       int
	lastAbortID  string
	confirmation db.HealthMigrationConfirmation
	migrationID  string
	policy       *testClaimedPolicy
	enabled      []string
	told         int
}

func (s *fakeClaimMigrationService) Preflight(_ context.Context, in db.HealthMigrationPreflightInput) (db.HealthMigrationPreflightReport, error) {
	s.preflights++
	s.lastInput = in
	return s.report, s.preflightErr
}

func (s *fakeClaimMigrationService) FreezeAndBegin(_ context.Context, _ db.HealthMigrationPreflightReport,
	confirmation db.HealthMigrationConfirmation, migrationID string) (*db.HealthMigrationRun, error) {
	s.begins++
	s.confirmation = confirmation
	s.migrationID = migrationID
	if s.beginErr != nil {
		return nil, s.beginErr
	}
	return s.beginRun, nil
}

func (s *fakeClaimMigrationService) Import(context.Context, string) error {
	s.imports++
	return s.importErr
}

func (s *fakeClaimMigrationService) Verify(context.Context, string) (*db.HealthMigrationVerificationReadback, error) {
	s.verifies++
	return s.verifyReadback, s.verifyErr
}

func (s *fakeClaimMigrationService) Claim(context.Context, string, [32]byte) (db.HealthAuthority, error) {
	s.claims++
	if s.claimErr == nil {
		s.policy.ownership.State = modapi.ModuleOwnershipClaimed
	}
	if s.currentRun != nil {
		s.currentRun.Phase = db.HealthMigrationClaimed
	}
	return s.claimAuthority, s.claimErr
}

func (s *fakeClaimMigrationService) Resume(_ context.Context, migrationID string) (*db.HealthMigrationRun, error) {
	s.lastMigrationID = migrationID
	if s.resumeErr != nil {
		return nil, s.resumeErr
	}
	if s.resumeRun != nil {
		return s.resumeRun, nil
	}
	return s.beginRun, nil
}

func (s *fakeClaimMigrationService) Recovery(context.Context, string) (db.HealthMigrationRecoveryManifest, error) {
	s.recoveries++
	return s.recovery, s.recoveryErr
}

func (s *fakeClaimMigrationService) Abort(_ context.Context, migrationID string) (db.HealthMigrationRecoveryManifest, error) {
	s.aborts++
	s.lastAbortID = migrationID
	return s.abortManifest, s.abortErr
}

func (s *fakeClaimMigrationService) CurrentRun(context.Context) (*db.HealthMigrationRun, error) {
	return s.currentRun, nil
}

type routeClaimStore struct {
	*claimedSpaceStore
	target db.HealthMigrationTarget
}

func (s *routeClaimStore) ReadMigrationTarget(_ context.Context, pluginID, storageKey, extensionID,
	installationID string, installedAt time.Time) (db.HealthMigrationTarget, error) {
	target := s.target
	target.PluginID = pluginID
	target.StorageKey = storageKey
	target.Extension = extensionID
	target.InstallationID = installationID
	target.InstalledAt = installedAt
	target.InstallationGeneration = installedAt.UnixMicro()
	return target, nil
}

func newHealthClaimRouteTest(t *testing.T, state string, recordMutations ...func(*extension.Record)) (
	*Manager, *testClaimedPolicy, *fakeClaimMigrationService, string) {
	t.Helper()
	opts := claimedUpgradeOptions{state: state}
	if len(recordMutations) > 0 {
		opts.record = func(row *extension.Record) {
			for _, mutate := range recordMutations {
				mutate(row)
			}
		}
	}
	base, policy, _, p := newClaimedUpgradeHarness(t, opts)
	h := newTestManager(t)
	h.opts.ClaimedModule = policy
	h.opts.ClaimMigration = nil
	h.opts.ManagerID = "manager-health-test"
	h.healthClaimFreeBytes = func() (int64, error) { return 1 << 40, nil }
	store := &routeClaimStore{
		claimedSpaceStore: base.store.(*claimedSpaceStore),
		target: db.HealthMigrationTarget{
			SpaceID:        string(policy.ownership.Target.SpaceID),
			PackageDigest:  p.Record.PackageDigest,
			PackageVersion: p.Record.Version,
		},
	}
	h.store = store
	h.opts.Store = store
	h.extensions = base.extensions

	svc := &fakeClaimMigrationService{
		report: db.HealthMigrationPreflightReport{
			OK:            true,
			FormatVersion: 1,
			ManagerID:     "manager-health-test",
			Epoch:         policy.ownership.Epoch,
			Target: db.HealthMigrationTarget{
				Extension:              healthhost.ProviderID,
				StorageKey:             p.Record.StorageKey(),
				SpaceID:                string(policy.ownership.Target.SpaceID),
				PluginID:               healthhost.ProviderID,
				InstallationGeneration: p.Record.InstalledAt.UnixMicro(),
				PackageVersion:         p.Record.Version,
				PackageDigest:          p.Record.PackageDigest,
			},
			GrantsDigest: "grants-digest",
			SourceDigest: "source-digest",
			SourceRows:   42,
			Digest:       "sha256:preflight-valid",
		},
		beginRun: &db.HealthMigrationRun{
			MigrationID: "hm4_test_run",
			ManagerID:   "manager-health-test",
			Epoch:       policy.ownership.Epoch,
			Phase:       "FROZEN",
		},
		verifyReadback: &db.HealthMigrationVerificationReadback{RecordCount: 42},
		claimAuthority: db.HealthAuthority{
			State: modapi.ModuleOwnershipClaimed,
			Epoch: policy.ownership.Epoch + 1,
		},
		recovery: db.HealthMigrationRecoveryManifest{
			MigrationID: "hm4_test_run", Phase: "VERIFIED", AllowedDirections: []string{"abort_or_claim"},
		},
		abortManifest: db.HealthMigrationRecoveryManifest{
			MigrationID: "hm4_test_run", Phase: "ABORTED", AllowedDirections: []string{"legacy_authority_restored"},
		},
	}
	svc.currentRun, svc.policy = svc.beginRun, policy
	h.opts.EnableModule = func(_ context.Context, id string) error { svc.enabled = append(svc.enabled, id); return nil }
	h.opts.ModuleAliasesChanged = func() { svc.told++ }
	h.opts.ClaimMigration = svc
	return h, policy, svc, h.cfg.Token
}

const healthClaimBody = `{"preflight_digest":"sha256:preflight-valid","confirmation_token":"owner-confirmation-token-0123456789abcdef",
	"owner_assurance":"I confirm this explicit takeover"}`

func healthClaimPath(id, suffix string) string {
	return "/api/v1/extensions/" + id + "/-/health-claim" + suffix
}

func callHealthClaimDirect(t *testing.T, h *Manager, method, path, body string, caller principal) (int, map[string]any) {
	t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req = req.WithContext(withPrincipal(req.Context(), caller))
	rec := httptest.NewRecorder()
	h.apiMux.ServeHTTP(rec, req)
	out := map[string]any{}
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func TestHealthClaimRoutesOwnerCredentialBoundary(t *testing.T) {
	h, _, _, ownerToken := newHealthClaimRouteTest(t, modapi.ModuleOwnershipLegacy)
	handler := h.routes()
	base := healthClaimPath(healthhost.ProviderID, "")

	if code, out := call(t, handler, http.MethodGet, base, ownerToken, ""); code != http.StatusOK {
		t.Fatalf("owner status code=%d body=%v", code, out)
	} else if out["state"] != modapi.ModuleOwnershipLegacy || out["epoch"] != float64(3) {
		t.Fatalf("status = %v", out)
	} else if out["claim_available"] != true {
		t.Fatalf("verified official installation should be available: %v", out)
	} else if tables, _ := out["migration_tables"].([]any); len(tables) == 0 {
		t.Fatalf("migration content summary missing tables: %v", out)
	} else if installation, ok := out["installation"].(map[string]any); !ok {
		t.Fatalf("installation diagnostics missing: %v", out)
	} else if target, ok := installation["target"].(map[string]any); !ok {
		t.Fatalf("installation target diagnostic missing: %v", installation)
	} else if generation, _ := target["installation_generation"].(float64); generation <= 0 {
		t.Fatalf("installation generation diagnostic missing: %v", target)
	}

	answer := deviceToken("watch", roleAnswer)
	if code, out := call(t, handler, http.MethodGet, base, answer, ""); code != http.StatusForbidden {
		t.Fatalf("answer credential code=%d body=%v", code, out)
	}

	guest := deviceToken("guest", "guest")
	if code, out := call(t, handler, http.MethodGet, base, guest, ""); code != http.StatusForbidden {
		t.Fatalf("guest credential code=%d body=%v", code, out)
	}

	h.apiMux = http.NewServeMux()
	h.registerRoutes(h.apiMux)
	extCode, extOut := callHealthClaimDirect(t, h, http.MethodGet, base, "", principal{
		ID: "ext-health", Role: roleExtension, Extension: healthhost.ProviderID,
	})
	if extCode != http.StatusForbidden {
		t.Fatalf("extension role code=%d body=%v", extCode, extOut)
	}
	fullExtCode, fullExtOut := callHealthClaimDirect(t, h, http.MethodGet, base, "", principal{
		ID: "ext-health", Role: roleFull, Extension: healthhost.ProviderID,
	})
	if fullExtCode != http.StatusForbidden || fullExtOut["code"] != "owner_credential_required" {
		t.Fatalf("full extension credential code=%d body=%v", fullExtCode, fullExtOut)
	}

	code, out := call(t, handler, http.MethodGet, healthClaimPath("does-not-exist", ""), ownerToken, "")
	if code != http.StatusNotFound {
		t.Fatalf("unknown extension code=%d body=%v", code, out)
	}
}

func TestHealthClaimRouteRejectsNonClaimModule(t *testing.T) {
	h, _, _, token := newHealthClaimRouteTest(t, modapi.ModuleOwnershipLegacy)
	other := &extension.Manifest{
		ManifestVersion: extension.ManifestVersion,
		ID:              "other-installed",
		Name:            "Other",
		Version:         "1.0.0",
	}
	if err := h.extensions.reg.AddHubJSON(other, nil, true); err != nil {
		t.Fatal(err)
	}
	handler := h.routes()
	code, out := call(t, handler, http.MethodGet, healthClaimPath("other-installed", ""), token, "")
	if code != http.StatusConflict || out["code"] != "not_claimed_module" {
		t.Fatalf("non-health extension code=%d body=%v", code, out)
	}
}

func TestHealthClaimRouteRejectsUnofficialInstallationAvailability(t *testing.T) {
	h, _, _, token := newHealthClaimRouteTest(t, modapi.ModuleOwnershipLegacy, func(row *extension.Record) {
		row.Origin = ""
		row.MarketKey = ""
	})
	handler := h.routes()

	code, out := call(t, handler, http.MethodGet, healthClaimPath(healthhost.ProviderID, ""), token, "")
	if code != http.StatusOK || out["claim_available"] != false {
		t.Fatalf("unofficial package code=%d body=%v", code, out)
	}
	blockers, _ := out["blockers"].([]any)
	found := false
	for _, blocker := range blockers {
		if blocker == "official_signed_local_package" {
			found = true
		}
	}
	if !found {
		t.Fatalf("blockers=%v", blockers)
	}
}

func TestHealthClaimOfficialPackageProvenance(t *testing.T) {
	retired, other := newMarketKey(t).text, newMarketKey(t).text
	for _, tc := range []struct {
		name          string
		installedKey  string
		catalogState  string
		wantOfficial  bool
		wantSignature string
	}{
		{"current_key", "", extension.SigSigned, true, extSigOfficial},
		{"retired_key", retired, extension.SigSigned, true, extSigMarketInvalid},
		{"retired_key_unverified_catalog", retired, "", true, extSigMarketInvalid},
		{"retired_key_failed_catalog", retired, extension.SigInvalid, true, extSigMarketInvalid},
		{"unrecognized_key", other, extension.SigSigned, false, extSigMarketInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, policy, _, token := newHealthClaimRouteTest(t, modapi.ModuleOwnershipLegacy, func(row *extension.Record) {
				if tc.installedKey != "" {
					row.MarketKey = tc.installedKey
				}
			})
			h.extensions.h = h
			extension.Official.PreviousSigningKeys = []string{retired}
			if tc.catalogState != extension.SigSigned {
				h.extensions.markets.byID["official"].rec.Signature = extension.MarketSignature{State: tc.catalogState}
			}
			handler := h.routes()

			path := healthClaimPath(healthhost.ProviderID, "")
			code, claim := call(t, handler, http.MethodGet, path+"/preflight", token, "")
			installation, _ := claim["installation"].(map[string]any)
			if code != http.StatusOK || installation["official"] != tc.wantOfficial ||
				installation["signed"] != tc.wantOfficial || claim["claim_available"] != tc.wantOfficial {
				t.Errorf("claim preflight code=%d body=%v, want official=%v", code, claim, tc.wantOfficial)
			}

			code, detail := call(t, handler, http.MethodGet, "/api/v1/extensions/"+healthhost.ProviderID+"/-/", token, "")
			signature, _ := detail["market_signature"].(map[string]any)
			if code != http.StatusOK || detail["official_package"] != tc.wantOfficial || signature["state"] != tc.wantSignature {
				t.Errorf("extension detail code=%d official_package=%v market_signature.state=%v, want %v and %q",
					code, detail["official_package"], signature["state"], tc.wantOfficial, tc.wantSignature)
			}

			// A successful takeover pins the existing package and uses it as the claimed provider.
			p := h.extensions.reg.SnapshotExact(healthhost.ProviderID)
			policy.ownership.State = modapi.ModuleOwnershipClaimed
			policy.ownership.Evidence = modapi.PackageEvidence{PackageVersion: p.Record.Version, PackageDigest: p.Record.PackageDigest}
			status, err := h.moduleProviderStatus(t.Context(), policy)
			if err != nil || status.Matched != tc.wantOfficial {
				t.Errorf("claimed provider status=%+v err=%v, want matched=%v", status, err, tc.wantOfficial)
			}

			policy.ownership.Evidence.PackageDigest = ""
			status, err = h.moduleProviderStatus(t.Context(), policy)
			wantLegacyMatch := tc.wantOfficial && tc.catalogState == extension.SigSigned
			if err != nil || status.Matched != wantLegacyMatch {
				t.Errorf("provider without pinned digest status=%+v err=%v, want matched=%v", status, err, wantLegacyMatch)
			}
		})
	}
}

func TestHealthClaimRouteRejectsUninstalledInstallation(t *testing.T) {
	h, _, svc, token := newHealthClaimRouteTest(t, modapi.ModuleOwnershipLegacy)
	emptyReg := extension.NewRegistry(t.TempDir(), newExtensionStore(), nil, 0)
	if err := emptyReg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.extensions.reg = emptyReg
	handler := h.routes()
	path := healthClaimPath(healthhost.ProviderID, "")

	code, out := call(t, handler, http.MethodGet, path, token, "")
	if code != http.StatusNotFound || out["code"] != "not_found" {
		t.Fatalf("uninstalled status code=%d body=%v", code, out)
	}

	code, out = call(t, handler, http.MethodPost, path, token, healthClaimBody)
	if code != http.StatusNotFound || out["code"] != "not_found" {
		t.Fatalf("uninstalled claim code=%d body=%v", code, out)
	}
	if svc.begins != 0 {
		t.Fatal("an uninstalled extension started migration")
	}
}

func TestHealthClaimDefaultDoesNotMigrateWithoutExplicitService(t *testing.T) {
	h, _, _, token := newHealthClaimRouteTest(t, modapi.ModuleOwnershipLegacy)
	h.opts.ClaimMigration = nil
	handler := h.routes()
	path := healthClaimPath(healthhost.ProviderID, "")

	code, out := call(t, handler, http.MethodGet, path, token, "")
	if code != http.StatusOK || out["claim_available"] != false {
		t.Fatalf("default status code=%d body=%v", code, out)
	}
	code, out = call(t, handler, http.MethodPost, path, token, healthClaimBody)
	if code != http.StatusServiceUnavailable || out["code"] != "migration_unavailable" {
		t.Fatalf("implicit migration code=%d body=%v", code, out)
	}
}

func TestHealthClaimPreflightAndExplicitConfirmation(t *testing.T) {
	h, _, svc, token := newHealthClaimRouteTest(t, modapi.ModuleOwnershipLegacy)
	handler := h.routes()
	path := healthClaimPath(healthhost.ProviderID, "")

	code, out := call(t, handler, http.MethodGet, path+"/preflight?available_bytes=1048576", token, "")
	if code != http.StatusOK || out["claim_available"] != true {
		t.Fatalf("preflight code=%d body=%v", code, out)
	}
	if svc.preflights != 1 {
		t.Fatalf("preflight calls=%d", svc.preflights)
	}

	body := `{"preflight_digest":"sha256:preflight-valid","confirmation_token":"owner-confirmation-token-0123456789abcdef",
		"owner_assurance":"I confirm this explicit takeover","available_bytes":1048576}`
	code, out = call(t, handler, http.MethodPost, path, token, body)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("claim code=%d body=%v", code, out)
	}
	if svc.begins != 1 || svc.imports != 1 || svc.verifies != 1 || svc.claims != 1 || !slices.Equal(svc.enabled, []string{healthhost.ModuleID}) || svc.told != 1 {
		t.Fatalf("M4 calls begin=%d import=%d verify=%d claim=%d enabled=%v told=%d", svc.begins, svc.imports, svc.verifies, svc.claims, svc.enabled, svc.told)
	}
	if svc.confirmation.PreflightDigest != "sha256:preflight-valid" ||
		svc.confirmation.Epoch != 3 || svc.confirmation.ManagerID != "manager-health-test" ||
		svc.confirmation.SpaceID != "space-1" {
		t.Fatalf("confirmation was not bound to preflight: %+v", svc.confirmation)
	}
	if svc.lastInput.AvailableBytes != 1<<40 {
		t.Fatalf("capacity was client-supplied: %d", svc.lastInput.AvailableBytes)
	}
	claim, ok := out["claim"].(map[string]any)
	if !ok || claim["claim_available"] != false {
		t.Fatalf("claimed view should recompute unavailable: %v", out)
	}
	run, ok := claim["run"].(map[string]any)
	if !ok || run["phase"] != db.HealthMigrationClaimed {
		t.Fatalf("claimed response run = %v", claim["run"])
	}
}

func TestHealthClaimRejectsMissingOrTamperedConfirmation(t *testing.T) {
	h, _, svc, token := newHealthClaimRouteTest(t, modapi.ModuleOwnershipLegacy)
	handler := h.routes()
	path := healthClaimPath(healthhost.ProviderID, "")

	for _, body := range []string{
		`{}`,
		`{"preflight_digest":"sha256:preflight-valid"}`,
		`{"preflight_digest":"sha256:preflight-valid","confirmation_token":"short","owner_assurance":"x"}`,
	} {
		code, out := call(t, handler, http.MethodPost, path, token, body)
		if code != http.StatusBadRequest || out["code"] != "owner_confirmation_required" {
			t.Fatalf("body=%s code=%d out=%v", body, code, out)
		}
	}

	tampered := strings.Replace(healthClaimBody, "preflight-valid", "tampered", 1)
	code, out := call(t, handler, http.MethodPost, path, token, tampered)
	if code != http.StatusConflict || out["code"] != "preflight_digest_mismatch" || svc.begins != 0 {
		t.Fatalf("tampered digest code=%d body=%v, migrations started=%d", code, out, svc.begins)
	}

	svc.report.OK = false
	svc.report.FailedChecks = []string{"capacity"}
	code, out = call(t, handler, http.MethodPost, path, token, healthClaimBody)
	if code != http.StatusConflict || out["code"] != "preflight_failed" {
		t.Fatalf("failed preflight code=%d body=%v", code, out)
	}
	if svc.begins != 0 {
		t.Fatal("a failed preflight started migration")
	}
}

func TestHealthClaimAuthorityChangeAfterPreflight(t *testing.T) {
	h, policy, svc, token := newHealthClaimRouteTest(t, modapi.ModuleOwnershipLegacy)
	handler := h.routes()
	path := healthClaimPath(healthhost.ProviderID, "")

	// The GET preflight is explicitly read-only and succeeds while LEGACY.
	if code, _ := call(t, handler, http.MethodGet, path+"/preflight", token, ""); code != http.StatusOK {
		t.Fatalf("preflight code=%d", code)
	}
	policy.ownership.State = modapi.ModuleOwnershipFrozen
	code, out := call(t, handler, http.MethodPost, path, token, healthClaimBody)
	if code != http.StatusConflict || out["code"] != "authority_changed" {
		t.Fatalf("code=%d body=%v", code, out)
	}
	if svc.begins != 0 {
		t.Fatal("authority change did not stop execution")
	}
}

func TestHealthClaimPreflightIgnoresClientCapacityAndRecomputesFailure(t *testing.T) {
	h, _, svc, token := newHealthClaimRouteTest(t, modapi.ModuleOwnershipLegacy)
	handler := h.routes()
	path := healthClaimPath(healthhost.ProviderID, "")

	code, out := call(t, handler, http.MethodGet, path+"/preflight?available_bytes=not-a-number", token, "")
	if code != http.StatusOK || out["claim_available"] != true {
		t.Fatalf("invalid client capacity should be ignored code=%d body=%v", code, out)
	}
	if svc.lastInput.AvailableBytes != 1<<40 {
		t.Fatalf("server capacity = %d", svc.lastInput.AvailableBytes)
	}

	svc.report.OK = false
	svc.report.FailedChecks = []string{"capacity"}
	svc.preflightErr = healthhost.ErrMigrationPreflight
	code, out = call(t, handler, http.MethodGet, path+"/preflight", token, "")
	if code != http.StatusOK || out["claim_available"] != false {
		t.Fatalf("failed preflight should return unavailable code=%d body=%v", code, out)
	}
	if blockers, _ := out["blockers"].([]any); len(blockers) == 0 || blockers[0] != "capacity" {
		t.Fatalf("failed checks missing from body: %v", out)
	}
}

func TestHealthClaimResumeRouteContinuesDurableRun(t *testing.T) {
	h, _, svc, token := newHealthClaimRouteTest(t, modapi.ModuleOwnershipFrozen)
	handler := h.routes()
	path := healthClaimPath(healthhost.ProviderID, "/resume")

	code, out := call(t, handler, http.MethodPost, path, token, `{"migration_id":"hm4_test_run"}`)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("resume code=%d body=%v", code, out)
	}
	if svc.lastMigrationID != "hm4_test_run" || svc.imports != 1 || svc.verifies != 1 || svc.claims != 1 || len(svc.enabled) != 1 || svc.told != 1 {
		t.Fatalf("resume did not continue Import->Verify->Claim: id=%q counts=%+v",
			svc.lastMigrationID, svc)
	}
	claim, ok := out["claim"].(map[string]any)
	if !ok || claim["claim_available"] != false {
		t.Fatalf("resume claim view = %v", out)
	}
	run, ok := claim["run"].(map[string]any)
	if !ok || run["phase"] != db.HealthMigrationClaimed {
		t.Fatalf("resume run snapshot = %v", claim["run"])
	}
}

func TestHealthClaimResumeRejectsServiceConflict(t *testing.T) {
	h, _, svc, token := newHealthClaimRouteTest(t, modapi.ModuleOwnershipFrozen)
	svc.resumeErr = errors.New("migration epoch changed")
	handler := h.routes()

	code, out := call(t, handler, http.MethodPost, healthClaimPath(healthhost.ProviderID, "/resume"), token, `{}`)
	if code != http.StatusConflict || out["code"] != "health_claim_unavailable" {
		t.Fatalf("conflict code=%d body=%v", code, out)
	}
	if svc.imports != 0 {
		t.Fatal("invalid resume continued import")
	}
}

func TestHealthClaimRecoveryAndAbort(t *testing.T) {
	h, _, svc, token := newHealthClaimRouteTest(t, modapi.ModuleOwnershipLegacy)
	handler := h.routes()
	path := healthClaimPath(healthhost.ProviderID, "")

	code, out := call(t, handler, http.MethodGet, path+"/recovery?migration_id=hm4_test_run", token, "")
	if code != http.StatusOK || out["migration_id"] != "hm4_test_run" {
		t.Fatalf("recovery code=%d body=%v", code, out)
	}
	if guidance, _ := out["guidance"].([]any); len(guidance) == 0 {
		t.Fatalf("recovery guidance missing: %v", out)
	}
	if svc.recoveries != 1 {
		t.Fatalf("recovery calls=%d", svc.recoveries)
	}

	code, out = call(t, handler, http.MethodPost, path+"/abort", token, `{"migration_id":"hm4_test_run"}`)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("abort code=%d body=%v", code, out)
	}
	if svc.aborts != 1 || len(svc.enabled) != 0 {
		t.Fatalf("abort calls=%d", svc.aborts)
	}

	svc.currentRun = nil
	code, out = call(t, handler, http.MethodPost, path+"/abort", token, `{}`)
	if code != http.StatusOK || out["ok"] != true {
		t.Fatalf("frozen-without-run abort code=%d body=%v", code, out)
	}
	if svc.lastAbortID != "" {
		t.Fatalf("abort id = %q, want empty authority-only rollback", svc.lastAbortID)
	}
}

func TestStartupReconciliationNeverInvokesClaimMigration(t *testing.T) {
	h, _, svc, _ := newHealthClaimRouteTest(t, modapi.ModuleOwnershipClaimed)

	h.reconcileClaimedModuleEvidenceAfterLoad(t.Context())

	if svc.begins != 0 || svc.imports != 0 || svc.verifies != 0 || svc.claims != 0 ||
		svc.aborts != 0 {
		t.Fatalf("startup reconciliation invoked migration: begin=%d import=%d verify=%d claim=%d abort=%d",
			svc.begins, svc.imports, svc.verifies, svc.claims, svc.aborts)
	}
}

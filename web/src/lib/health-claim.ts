// Owner-only explicit Health ownership claim API client and plain-language helpers.
// Strictly mirrors server/internal/extmgr/health_claim_routes.go and server/internal/db/health_migration*.go.
import { api, ApiError, enc } from "./api";
import { marketOf } from "./extension-market";
import type { HubExtensionDetail } from "./extensions";
import { uuid } from "./format";
import type { ScopedAssistantClient } from "./scoped-assistant-api";
import { hasKey, t } from "../i18n";

export const HEALTH_EXTENSION_ID = "health";

export type HealthClaimState = "LEGACY" | "FROZEN" | "CLAIMED";

export interface HealthClaimTargetView {
  extension: string;
  storage_key: string;
  space_id: string;
  installation_generation: number;
}

export interface HealthClaimEvidenceView {
  package_version: string;
  package_digest: string;
}

export interface HealthMigrationTarget {
  extension: string;
  storage_key: string;
  space_id: string;
  plugin_id?: string;
  public_id?: string;
  installation_id?: string;
  installation_generation: number;
  installed_at?: string;
  updated_at?: string;
  package_version?: string;
  package_digest: string;
  runtime?: string;
}

export interface HealthMigrationInstallation {
  target: HealthMigrationTarget;
  official: boolean;
  signed: boolean;
  remote: boolean;
  grants_complete: boolean;
  contributions_complete: boolean;
  converter_supported: boolean;
  supported_formats?: number[];
  problem?: string;
}

export interface HealthMigrationBackupEvidence {
  id: string;
  digest: string;
  verified: boolean;
  protected: boolean;
}

export interface HealthMigrationCheck {
  id: string;
  passed: boolean;
}

export interface HealthMigrationPreflightReport {
  ok: boolean;
  format_version: number;
  manager_id: string;
  epoch: number;
  target: HealthMigrationTarget;
  grants_digest: string;
  source_digest: string;
  source_rows: number;
  empty_source: boolean;
  source_relation_bytes: number;
  database_bytes: number;
  available_bytes: number;
  required_free_bytes: number;
  unknown_tells: number;
  held_archive_reconcile: number;
  active_target_spaces: number;
  backup?: HealthMigrationBackupEvidence;
  checks: HealthMigrationCheck[];
  failed_checks?: string[];
  digest: string;
}

export interface HealthClaimRunView {
  migration_id: string;
  phase: string;
  epoch: number;
  last_batch_index: number;
  record_count: number;
  tables?: string[];
  failure_stage?: string;
  error_class?: string;
  source_digest?: string;
  conversion_digest?: string;
  verification_digest?: string;
  target_digest?: string;
}

export interface HealthMigrationRecoveryManifest {
  migration_id: string;
  epoch: number;
  authority_state: string;
  phase: string;
  space_id: string;
  installation_generation: number;
  package_version: string;
  package_digest: string;
  grant_digest: string;
  backup_id?: string;
  backup_digest?: string;
  source_digest?: string;
  conversion_digest?: string;
  verification_digest?: string;
  target_digest?: string;
  last_batch_index: number;
  last_batch_id?: string;
  record_count: number;
  domain_rows?: Record<string, number>;
  failure_stage?: string;
  error_class?: string;
  cleaned: boolean;
  allowed_directions: string[];
}

export interface HealthClaimView {
  extension_id: string;
  state: string;
  epoch: number;
  manager_id: string;
  target?: HealthClaimTargetView;
  claim_evidence?: HealthClaimEvidenceView;
  installation?: HealthMigrationInstallation;
  claim_available: boolean;
  blockers?: string[];
  migration_tables?: string[];
  preflight?: HealthMigrationPreflightReport;
  run?: HealthClaimRunView;
  recovery?: HealthMigrationRecoveryManifest;
  recovery_guidance?: string[];
  guidance?: string[];
}

export interface HealthClaimRecoveryResponse {
  migration_id: string;
  recovery: HealthMigrationRecoveryManifest;
  guidance?: string[];
}

export interface HealthClaimExecuteRequest {
  preflight_digest: string;
  confirmation_token: string;
  owner_assurance: string;
  migration_id?: string;
  available_bytes?: number;
  backup?: HealthMigrationBackupEvidence;
}

export interface HealthClaimExecuteResponse {
  ok: boolean;
  claim?: HealthClaimView;
  state?: string;
  epoch?: number;
  migration_id?: string;
  warning?: string;
}

export interface HealthClaimAbortResponse {
  ok: boolean;
  recovery: HealthMigrationRecoveryManifest;
  guidance?: string[];
}

const claimBase = (id: string) => `/extensions/${enc(id)}/-/health-claim`;

/** True for an installed, local, official-market `health` extension (enabled or disabled). */
export function isOfficialHealthExtension(d: HubExtensionDetail | null | undefined): boolean {
  if (!d || d.id !== HEALTH_EXTENSION_ID) return false;
  if (d.source !== "installed" || d.attached || d.read_only) return false;
  if (d.official_package !== undefined) return d.official_package === true;
  if (d.market_signature?.state) return d.market_signature.state === "official";
  const market = marketOf(d.origin) || d.market || "";
  return market === "official";
}

export function normalizeClaimState(state?: string): HealthClaimState | "UNKNOWN" {
  const upper = state?.trim().toUpperCase();
  if (upper === "LEGACY" || upper === "FROZEN" || upper === "CLAIMED") return upper;
  return "UNKNOWN";
}

/** 403 (non-owner), 404 (uninstalled or older hub) and 409 not_claimed_module stay silent with zero visual noise. */
export function isHealthClaimSilentError(error: unknown): boolean {
  if (!(error instanceof ApiError)) return false;
  if (error.status === 403 || error.status === 404) return true;
  if (error.status === 409 && error.code === "not_claimed_module") return true;
  return false;
}

/** Extracts redacted recovery manifest and guidance embedded in a 409 health_claim_failed response. */
export function extractClaimFailureRecovery(
  error: unknown,
): { recovery?: HealthMigrationRecoveryManifest; guidance?: string[] } | null {
  if (!(error instanceof ApiError) || !error.body || typeof error.body !== "object") return null;
  const rawRecovery = error.body.recovery;
  const rawGuidance = error.body.guidance;
  const recovery = rawRecovery && typeof rawRecovery === "object" && !Array.isArray(rawRecovery)
    ? (rawRecovery as HealthMigrationRecoveryManifest)
    : undefined;
  const guidance = Array.isArray(rawGuidance)
    ? rawGuidance.filter((item): item is string => typeof item === "string" && item.trim() !== "")
    : undefined;
  if (!recovery && !guidance?.length) return null;
  return { recovery, guidance };
}

/** Collects deduplicated recovery guidance codes from status, recovery, or error payloads. */
export function guidanceOf(
  view?: Pick<HealthClaimView, "recovery_guidance" | "guidance" | "recovery"> | null,
): string[] {
  if (!view) return [];
  const raw = [
    ...(view.recovery_guidance ?? []),
    ...(view.guidance ?? []),
    ...(view.recovery?.allowed_directions ?? []),
  ];
  return [...new Set(raw.filter((item) => typeof item === "string" && item.trim() !== ""))];
}

/** Fresh cryptographic confirmation token (length 51, strictly within server's [32, 256] trimmed requirement). */
export function createConfirmationToken(): string {
  const a = uuid().replace(/-/g, "");
  const b = uuid().replace(/-/g, "").slice(0, 16);
  return `hc_${a}${b}`;
}

function readJson<T>(path: string, client?: ScopedAssistantClient, signal?: AbortSignal): Promise<T> {
  return client ? client.read<T>(path, { fresh: true, signal }) : api<T>(path, { signal, dedupe: false });
}

function postJson<T>(path: string, json: unknown, client?: ScopedAssistantClient): Promise<T> {
  return client ? client.request<T>(path, { method: "POST", json }) : api<T>(path, { method: "POST", json });
}

export function getHealthClaimStatus(
  id: string,
  client?: ScopedAssistantClient,
  signal?: AbortSignal,
): Promise<HealthClaimView> {
  return readJson<HealthClaimView>(claimBase(id), client, signal);
}

export function getHealthClaimPreflight(
  id: string,
  backup?: HealthMigrationBackupEvidence | null,
  client?: ScopedAssistantClient,
  signal?: AbortSignal,
): Promise<HealthClaimView> {
  const params = new URLSearchParams();
  if (backup && (backup.id.trim() || backup.digest.trim())) {
    if (backup.id.trim()) params.set("backup_id", backup.id.trim());
    if (backup.digest.trim()) params.set("backup_digest", backup.digest.trim());
    if (backup.verified) params.set("backup_verified", "1");
    if (backup.protected) params.set("backup_protected", "1");
  }
  const qs = params.toString();
  const path = `${claimBase(id)}/preflight${qs ? `?${qs}` : ""}`;
  return readJson<HealthClaimView>(path, client, signal);
}

export function getHealthClaimRecovery(
  id: string,
  migrationId?: string,
  client?: ScopedAssistantClient,
  signal?: AbortSignal,
): Promise<HealthClaimRecoveryResponse> {
  const qs = migrationId?.trim() ? `?migration_id=${encodeURIComponent(migrationId.trim())}` : "";
  return readJson<HealthClaimRecoveryResponse>(`${claimBase(id)}/recovery${qs}`, client, signal);
}

export function executeHealthClaim(
  id: string,
  payload: HealthClaimExecuteRequest,
  client?: ScopedAssistantClient,
): Promise<HealthClaimExecuteResponse> {
  return postJson<HealthClaimExecuteResponse>(claimBase(id), payload, client);
}

export function resumeHealthClaim(
  id: string,
  migrationId?: string,
  client?: ScopedAssistantClient,
): Promise<HealthClaimExecuteResponse> {
  return postJson<HealthClaimExecuteResponse>(
    `${claimBase(id)}/resume`,
    migrationId?.trim() ? { migration_id: migrationId.trim() } : {},
    client,
  );
}

export function abortHealthClaim(
  id: string,
  migrationId?: string,
  client?: ScopedAssistantClient,
): Promise<HealthClaimAbortResponse> {
  return postJson<HealthClaimAbortResponse>(
    `${claimBase(id)}/abort`,
    { migration_id: migrationId?.trim() ?? "" },
    client,
  );
}

function safeCodeKey(code: string): string {
  return code.trim().toLowerCase().replace(/[^a-z0-9_]/g, "_");
}

export function healthClaimCheckLabel(code: string): string {
  const key = `settings-extensions.health_claim_check_${safeCodeKey(code)}`;
  return hasKey(key) ? t(key) : t("settings-extensions.health_claim_check_unknown", { code });
}

export function healthClaimGuidanceLabel(code: string): string {
  const key = `settings-extensions.health_claim_guidance_${safeCodeKey(code)}`;
  return hasKey(key) ? t(key) : t("settings-extensions.health_claim_guidance_unknown", { code });
}

export function healthClaimPhaseLabel(phase?: string): string {
  if (!phase?.trim()) return t("settings-extensions.health_claim_phase_unknown");
  const key = `settings-extensions.health_claim_phase_${safeCodeKey(phase)}`;
  return hasKey(key) ? t(key) : phase;
}

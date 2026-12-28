// Typed client for the opt-in setup routes and scoped assistant readiness self-checks:
// A1 onboard presets, A5 capability readiness matrix, A6 cross-device resumable onboarding, and /assistant/readiness.
import { api, ApiError, credentialOwner, getToken, pastHub } from "../../lib/api";
import { deviceId } from "../../lib/device-id";
import { MANAGER_HEADER } from "../../lib/manager-choice";

export const PRESET_IDS = ["daily", "development", "multi_machine", "read_only"] as const;
export type OnboardPresetId = (typeof PRESET_IDS)[number];
export const PRESET_KEYS = [
  "assistant.readonly_mode",
  "assistant.task_workspace_preference",
  "assistant.auto_supervision_mode",
  "assistant.autopull_idle_directions",
] as const;
export type OnboardPresetKey = (typeof PRESET_KEYS)[number];
export type OnboardPresetValue = { kind: "text"; text: string; boolean?: false } | { kind: "boolean"; boolean?: boolean; text?: "" };
export interface OnboardPresetSetting { key: OnboardPresetKey; value: OnboardPresetValue }
export interface OnboardPreset { id: OnboardPresetId; settings: OnboardPresetSetting[] }
export interface OnboardPresetCatalog { presets: OnboardPreset[] }
export interface OnboardPresetRequest { preset: OnboardPresetId; changes?: OnboardPresetSetting[]; expected_revision?: string }
export interface OnboardPresetDiff { key: OnboardPresetKey; before?: OnboardPresetValue; after: OnboardPresetValue }
export interface OnboardPresetUnsupported { key: string; reason?: string }
export interface OnboardPresetPreview {
  preset: OnboardPreset;
  changes: OnboardPresetDiff[];
  unsupported?: OnboardPresetUnsupported[];
  can_apply?: boolean;
  conditional_apply?: boolean;
  undo_supported?: boolean;
  revision?: string;
}
export interface OnboardPresetApplyResponse { preview: OnboardPresetPreview; applied: boolean }

export type CapabilityMatrixState = "ok" | "degraded" | "blocked";
export type CapabilityMatrixId = "model" | "launcher" | "hub" | "push" | "channel";
export type CapabilityMatrixReason = "no_model" | "no_launcher" | "hub_offline" | "push_disabled" | "no_channel";
export type CapabilityMatrixAction = "configure_model" | "install_launcher" | "reconnect_hub" | "enable_push" | "connect_channel";
export interface CapabilityMatrixEntry {
  id: CapabilityMatrixId;
  state: CapabilityMatrixState;
  code?: string;
  next?: string;
  queued?: boolean;
}
export interface CapabilityMatrix { version: number; state: CapabilityMatrixState; capabilities: CapabilityMatrixEntry[] }

export const ONBOARDING_STEP_IDS = ["computer", "claude", "model", "first_message"] as const;
export type OnboardingStepId = (typeof ONBOARDING_STEP_IDS)[number];
export type OnboardingStepStatus = "pending" | "completed" | "skipped";
export type OnboardingStatus = "not_started" | "in_progress" | "complete";
export type OnboardingAction = "start" | "complete" | "skip";
export interface OnboardingStep { id: OnboardingStepId; status: OnboardingStepStatus; updated_at?: string }
export interface OnboardingReceipt { id: string; device_id: string; action: OnboardingAction; step_id?: OnboardingStepId; created_at: string }
export interface OnboardingState {
  version: number; enabled: boolean; owner_id: string; status: OnboardingStatus; next_step_id?: OnboardingStepId;
  steps: OnboardingStep[]; receipts: OnboardingReceipt[]; started_at?: string; updated_at?: string; completed_at?: string;
}
export interface OnboardingReply { state: OnboardingState; receipt?: OnboardingReceipt; duplicate: boolean }

export interface ReadinessActionRef { id: string }
export interface AssistantReadinessStep {
  id: string;
  state: string;
  code?: string;
  machine?: string;
  launcher?: string;
  version?: string;
  title?: string;
  detail?: string;
  action?: ReadinessActionRef;
  alt_actions?: ReadinessActionRef[];
}
export interface AssistantReadinessProbe {
  ok: boolean;
  agent?: string;
  model?: string;
  answer?: string;
  millis?: number;
  error?: string;
}
export interface AssistantReadiness {
  version: number;
  mode: string;
  ready: boolean;
  next: string | null;
  machine: { id: string; name: string } | null;
  launcher: string;
  steps: AssistantReadinessStep[];
  probe?: AssistantReadinessProbe;
  checked_at?: string;
}

export interface SetupScope { manager: string; owner: string; token: string }
export type SetupErrorKind = "forbidden" | "unsupported" | "unavailable" | "conflict" | "error";

// Match the hub's readiness probe bound (202 s = target wait + launcher health check + node doctor) without pulling
// lib/readiness onto extra lazy chunk boundaries.
const READINESS_PROBE_TIMEOUT_MS = 202_000;

// The hub answered a setup route with a body this client cannot use (a mixed-version/proxy reply). It is an internal
// protocol mismatch, never a message to show a beginner verbatim: the section maps it to a plain-language error.
export class SetupProtocolError extends Error {
  constructor(message: string) {
    super(message);
    this.name = "SetupProtocolError";
  }
}

const PRESET_ID_SET = new Set<string>(PRESET_IDS);
const PRESET_KEY_SET = new Set<string>(PRESET_KEYS);
const MATRIX_STATES = new Set<string>(["ok", "degraded", "blocked"]);
const MATRIX_IDS = new Set<string>(["model", "launcher", "hub", "push", "channel"]);
const MATRIX_REASONS = new Set<string>(["no_model", "no_launcher", "hub_offline", "push_disabled", "no_channel"]);
const MATRIX_NEXT_SET = new Set<string>(["configure_model", "install_launcher", "reconnect_hub", "enable_push", "connect_channel"]);
const STEP_IDS = new Set<string>(ONBOARDING_STEP_IDS);
const STEP_STATUSES = new Set<string>(["pending", "completed", "skipped"]);
const ONBOARDING_STATUSES = new Set<string>(["not_started", "in_progress", "complete"]);
let receiptSeq = 0;

export const captureSetupScope = (manager: string): SetupScope => ({ manager, owner: credentialOwner(), token: getToken() });
export const isSetupScopeCurrent = (scope: SetupScope, currentManager: string): boolean =>
  currentManager === scope.manager && credentialOwner() === scope.owner && getToken() === scope.token;
export const presetBooleanValue = (value: OnboardPresetValue): boolean => value.kind === "boolean" && value.boolean === true;
export const isKnownPresetKey = (key: string): key is OnboardPresetKey => PRESET_KEY_SET.has(key);
export const isKnownMatrixReason = (code: string | undefined): code is CapabilityMatrixReason => Boolean(code && MATRIX_REASONS.has(code));
export const isKnownMatrixAction = (action: string | undefined): action is CapabilityMatrixAction => Boolean(action && MATRIX_NEXT_SET.has(action));

export function makeOnboardingReceiptId(action: OnboardingAction, stepId?: OnboardingStepId): string {
  const rand = typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
    ? crypto.randomUUID() : `${Date.now().toString(36)}-${++receiptSeq}`;
  return (stepId ? `rcpt-${action}-${stepId}-${rand}` : `rcpt-${action}-${rand}`).slice(0, 128);
}

export function classifySetupError(err: unknown): SetupErrorKind {
  if (!(err instanceof ApiError)) return "error";
  if (err.status === 403) return "forbidden";
  if (err.status === 404 || err.status === 405 || err.status === 501) return "unsupported";
  if (err.status === 503) return "unavailable";
  return err.status === 409 ? "conflict" : "error";
}

export function isAssistantOfflineError(err: unknown): boolean {
  return err instanceof ApiError && err.status === 503 && err.code === "assistant_offline";
}

const isObj = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);
const isPresetValue = (v: unknown): v is OnboardPresetValue =>
  isObj(v) && ((v.kind === "text" && typeof v.text === "string" && v.text.length > 0) ||
    (v.kind === "boolean" && (v.boolean === undefined || typeof v.boolean === "boolean")));
const isPreset = (v: unknown): v is OnboardPreset =>
  isObj(v) && typeof v.id === "string" && PRESET_ID_SET.has(v.id) && Array.isArray(v.settings) &&
  v.settings.every((s) => isObj(s) && typeof s.key === "string" && PRESET_KEY_SET.has(s.key) && isPresetValue(s.value));
const isPresetCatalog = (v: unknown): v is OnboardPresetCatalog =>
  isObj(v) && Array.isArray(v.presets) && v.presets.length > 0 && v.presets.every(isPreset);

function parseUnsupportedList(raw: unknown): OnboardPresetUnsupported[] | null {
  if (raw === undefined) return [];
  if (!Array.isArray(raw)) return null;
  const out: OnboardPresetUnsupported[] = [];
  for (const item of raw) {
    if (typeof item === "string" && item.trim()) {
      out.push({ key: item.trim() });
    } else if (isObj(item) && typeof item.key === "string" && item.key.trim() && (item.reason === undefined || typeof item.reason === "string")) {
      out.push({ key: item.key.trim(), ...(item.reason ? { reason: item.reason } : {}) });
    } else {
      return null;
    }
  }
  return out;
}

function parsePresetPreview(v: unknown): OnboardPresetPreview | null {
  if (!isObj(v) || !isPreset(v.preset) || !Array.isArray(v.changes)) return null;
  const validChanges = v.changes.every((c) => isObj(c) && typeof c.key === "string" && PRESET_KEY_SET.has(c.key) &&
    (c.before === undefined || isPresetValue(c.before)) && isPresetValue(c.after));
  if (!validChanges) return null;
  const unsupported = parseUnsupportedList(v.unsupported);
  if (unsupported === null) return null;
  if (v.can_apply !== undefined && typeof v.can_apply !== "boolean") return null;
  if (v.conditional_apply !== undefined && typeof v.conditional_apply !== "boolean") return null;
  if (v.undo_supported !== undefined && typeof v.undo_supported !== "boolean") return null;
  if (v.revision !== undefined && typeof v.revision !== "string") return null;
  return {
    preset: v.preset,
    changes: v.changes as OnboardPresetDiff[],
    ...(unsupported.length > 0 ? { unsupported } : {}),
    ...(v.can_apply !== undefined ? { can_apply: v.can_apply } : {}),
    ...(v.conditional_apply !== undefined ? { conditional_apply: v.conditional_apply } : {}),
    ...(v.undo_supported !== undefined ? { undo_supported: v.undo_supported } : {}),
    ...(v.revision !== undefined ? { revision: v.revision } : {}),
  };
}

function parsePresetApplyResponse(v: unknown): OnboardPresetApplyResponse | null {
  if (!isObj(v) || typeof v.applied !== "boolean") return null;
  const preview = parsePresetPreview(v.preview);
  return preview ? { applied: v.applied, preview } : null;
}

const isCapabilityMatrix = (v: unknown): v is CapabilityMatrix =>
  isObj(v) && typeof v.version === "number" && typeof v.state === "string" && MATRIX_STATES.has(v.state) &&
  Array.isArray(v.capabilities) && v.capabilities.length > 0 &&
  v.capabilities.every((r) => isObj(r) && typeof r.id === "string" && MATRIX_IDS.has(r.id) &&
    typeof r.state === "string" && MATRIX_STATES.has(r.state) &&
    (r.code === undefined || typeof r.code === "string") &&
    (r.next === undefined || typeof r.next === "string") &&
    (r.queued === undefined || typeof r.queued === "boolean"));

const isOnboardingReply = (v: unknown): v is OnboardingReply =>
  isObj(v) && isObj(v.state) && typeof v.state.enabled === "boolean" &&
  typeof v.state.status === "string" && ONBOARDING_STATUSES.has(v.state.status) && Array.isArray(v.state.steps) &&
  v.state.steps.every((s) => isObj(s) && typeof s.id === "string" && STEP_IDS.has(s.id) &&
    typeof s.status === "string" && STEP_STATUSES.has(s.status));

const isActionRef = (v: unknown): v is ReadinessActionRef => isObj(v) && typeof v.id === "string" && v.id.length > 0;
const isReadinessStep = (v: unknown): v is AssistantReadinessStep =>
  isObj(v) && typeof v.id === "string" && v.id.length > 0 && typeof v.state === "string" && v.state.length > 0 &&
  (v.code === undefined || typeof v.code === "string") &&
  (v.machine === undefined || typeof v.machine === "string") &&
  (v.launcher === undefined || typeof v.launcher === "string") &&
  (v.title === undefined || typeof v.title === "string") &&
  (v.detail === undefined || typeof v.detail === "string") &&
  (v.action === undefined || v.action === null || isActionRef(v.action)) &&
  (v.alt_actions === undefined || v.alt_actions === null || (Array.isArray(v.alt_actions) && v.alt_actions.every(isActionRef)));
const isReadinessProbe = (v: unknown): v is AssistantReadinessProbe =>
  isObj(v) && typeof v.ok === "boolean" &&
  (v.answer === undefined || typeof v.answer === "string") &&
  (v.error === undefined || typeof v.error === "string") &&
  (v.millis === undefined || typeof v.millis === "number");
const isAssistantReadiness = (v: unknown): v is AssistantReadiness =>
  isObj(v) && typeof v.version === "number" && typeof v.mode === "string" && typeof v.ready === "boolean" &&
  Array.isArray(v.steps) && v.steps.every(isReadinessStep) &&
  (v.next === undefined || v.next === null || typeof v.next === "string") &&
  (v.machine === undefined || v.machine === null || (isObj(v.machine) && typeof v.machine.id === "string" && typeof v.machine.name === "string")) &&
  (v.launcher === undefined || typeof v.launcher === "string") &&
  (v.probe === undefined || v.probe === null || isReadinessProbe(v.probe));

function scopedCall<T>(scope: SetupScope, path: string, opts: { method?: "GET" | "POST"; json?: unknown; signal?: AbortSignal; timeout?: number } = {}): Promise<T> {
  return api<T>(path, {
    method: opts.method ?? "GET",
    json: opts.json,
    signal: opts.signal,
    timeout: opts.timeout,
    dedupe: false,
    headers: { [MANAGER_HEADER]: scope.manager },
    token: scope.token,
    tokenOwner: scope.owner,
    skipManagerSelection: true,
    isAuthContextCurrent: () => credentialOwner() === scope.owner && getToken() === scope.token,
  });
}

export async function fetchOnboardPresets(scope: SetupScope, signal?: AbortSignal): Promise<OnboardPresetCatalog | null> {
  const res = await scopedCall<unknown>(scope, "/assistant/onboard-presets", { signal });
  return isPresetCatalog(res) ? res : null;
}
// Only hubs advertising GET /api/v1/assistant/onboard-presets/conditional-apply -> 200 {version: 1} support
// conflict-checked apply/undo; older hubs fall back to preview-only plus manual settings guidance (never blind /apply).
export async function fetchOnboardPresetConditionalApply(scope: SetupScope, signal?: AbortSignal): Promise<boolean> {
  try {
    const res = await scopedCall<unknown>(scope, "/assistant/onboard-presets/conditional-apply", { signal });
    return isObj(res) && res.version === 1;
  } catch (err) {
    if (err instanceof DOMException && err.name === "AbortError") throw err;
    if (err instanceof Error && err.name === "AbortError") throw err;
    return false;
  }
}
export async function previewOnboardPreset(scope: SetupScope, req: OnboardPresetRequest, signal?: AbortSignal): Promise<OnboardPresetPreview> {
  const res = await scopedCall<unknown>(scope, "/assistant/onboard-presets/preview", { method: "POST", json: req, signal });
  const parsed = parsePresetPreview(res);
  if (!parsed || parsed.preset.id !== req.preset) throw new SetupProtocolError("invalid preset preview response");
  return parsed;
}
export async function applyOnboardPreset(scope: SetupScope, req: OnboardPresetRequest, signal?: AbortSignal): Promise<OnboardPresetApplyResponse> {
  const res = await scopedCall<unknown>(scope, "/assistant/onboard-presets/apply", { method: "POST", json: req, signal });
  const parsed = parsePresetApplyResponse(res);
  if (!parsed || parsed.preview.preset.id !== req.preset) throw new SetupProtocolError("invalid preset apply response");
  return parsed;
}
export async function fetchCapabilityMatrix(scope: SetupScope, signal?: AbortSignal): Promise<CapabilityMatrix | null> {
  const res = await scopedCall<unknown>(scope, "/assistant/capability-matrix", { signal });
  return isCapabilityMatrix(res) ? res : null;
}
export async function fetchOnboarding(scope: SetupScope, signal?: AbortSignal): Promise<OnboardingReply | null> {
  const res = await scopedCall<unknown>(scope, "/assistant/onboarding", { signal });
  return isOnboardingReply(res) ? res : null;
}
export async function fetchAssistantReadiness(scope: SetupScope, signal?: AbortSignal): Promise<AssistantReadiness | null> {
  const res = await scopedCall<unknown>(scope, "/assistant/readiness", { signal });
  return isAssistantReadiness(res) ? res : null;
}
export async function probeAssistantReadiness(scope: SetupScope, signal?: AbortSignal): Promise<AssistantReadiness> {
  const res = await scopedCall<unknown>(scope, "/assistant/readiness?probe=1", {
    signal,
    timeout: pastHub(READINESS_PROBE_TIMEOUT_MS),
  });
  if (!isAssistantReadiness(res)) throw new SetupProtocolError("invalid readiness probe response");
  return res;
}
export async function startOnboarding(scope: SetupScope, receiptId: string, signal?: AbortSignal): Promise<OnboardingReply> {
  const res = await scopedCall<unknown>(scope, "/assistant/onboarding/start", {
    method: "POST", json: { device_id: deviceId().id, receipt_id: receiptId }, signal,
  });
  if (!isOnboardingReply(res)) throw new SetupProtocolError("invalid onboarding reply");
  return res;
}
export async function settleOnboardingStep(
  scope: SetupScope, action: "complete" | "skip", stepId: OnboardingStepId, receiptId: string, signal?: AbortSignal,
): Promise<OnboardingReply> {
  const res = await scopedCall<unknown>(scope, `/assistant/onboarding/${action}`, {
    method: "POST", json: { device_id: deviceId().id, receipt_id: receiptId, step_id: stepId }, signal,
  });
  if (!isOnboardingReply(res)) throw new SetupProtocolError("invalid onboarding reply");
  return res;
}

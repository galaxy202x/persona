// Isolated unsaved draft protection for auto-compaction settings.
// Scoped strictly by Hub (origin + app subpath) + credential (one-way digest, never raw tokens) + assistant.
// Preserves valid and invalid edits across in-page navigation, trial toggles, and page refreshes,
// without auto-saving or leaking across assistants, credentials, or hubs.
import { useSyncExternalStore } from "react";
import { getToken, isTemporaryViewSession, onCredentialChange, subscribeCredentialOwner } from "../api";
import { BASE } from "../base";
import { canonicalStorageKey, storedCredentials } from "../compatibility";

// Match assistant/{profile,profile_write,idle_compact_settings,main_compact_window}.go.
const IDLE_MINUTES = { min: 1, max: 1_440 } as const;
const IDLE_TOKENS = { min: 10_000, max: 10_000_000 } as const;

export const COMPACT_NUMBERS = {
  main_compact_window: { defaultValue: 400_000, min: 100_000, max: 10_000_000, range: "range_main" },
  idle_auto_compact_minutes: { defaultValue: 30, ...IDLE_MINUTES, range: "range_minutes" },
  idle_auto_compact_tokens: { defaultValue: 300_000, ...IDLE_TOKENS, range: "range_tokens" },
  agy_idle_auto_compact_minutes: { defaultValue: 10, ...IDLE_MINUTES, range: "range_minutes" },
  agy_idle_auto_compact_tokens: { defaultValue: 200_000, ...IDLE_TOKENS, range: "range_tokens" },
  idle_release_minutes: { defaultValue: 20, min: 5, max: 55, range: "range_minutes" },
} as const;

export type CompactNumberField = keyof typeof COMPACT_NUMBERS;
export const COMPACT_NUMBER_FIELDS = Object.keys(COMPACT_NUMBERS) as CompactNumberField[];

export const COMPACT_IDLE_FIELDS = {
  idle_auto_compact: { minutes: "idle_auto_compact_minutes", tokens: "idle_auto_compact_tokens" },
  agy_idle_auto_compact: { minutes: "agy_idle_auto_compact_minutes", tokens: "agy_idle_auto_compact_tokens" },
} as const;

export type CompactToggleField = keyof typeof COMPACT_IDLE_FIELDS;
export const COMPACT_TOGGLE_FIELDS = Object.keys(COMPACT_IDLE_FIELDS) as CompactToggleField[];
export type CompactField = CompactNumberField | CompactToggleField;
export const COMPACT_ALL_FIELDS: readonly CompactField[] = [...COMPACT_TOGGLE_FIELDS, ...COMPACT_NUMBER_FIELDS];

export type CompactionProfileFields = Partial<Record<CompactNumberField, number> & Record<CompactToggleField, boolean>>;
export type CompactDraft = Partial<Record<CompactNumberField, string> & Record<CompactToggleField, boolean>>;
export type CompactFieldRevisions = Partial<Record<CompactField, number>>;
export type CompactionDraftSource = "automation" | "models";

export interface CompactionDraftRecord {
  draft: CompactDraft;
  source: CompactionDraftSource;
  updatedAt: number;
  version: number;
  fieldRevisions: CompactFieldRevisions;
}

export interface CompactionSaveLease {
  readonly token: number;
  readonly scope: string;
  readonly manager: string;
  readonly key: string;
  readonly submittedFields: readonly CompactField[];
  readonly submittedRevisions: CompactFieldRevisions;
  readonly submittedDraft: CompactDraft;
  readonly source: CompactionDraftSource;
}

export interface CompactionScopeOptions {
  origin?: string;
  base?: string;
}

const STORAGE_PREFIX = "persona.compaction-draft.v1:";
const WRITE_REFUSED_PREFIX = "persona.compaction-write-refused.v1:";
const DOMAIN_TAG = "persona:compaction-draft:v1";

// Standard FIPS 180-4 SHA-256 (synchronous, zero dependencies) so credentials never appear in storage keys or values.
const SHA256_K = new Uint32Array([
  0x428a2f98, 0x71374491, 0xb5c0fbcf, 0xe9b5dba5, 0x3956c25b, 0x59f111f1, 0x923f82a4, 0xab1c5ed5,
  0xd807aa98, 0x12835b01, 0x243185be, 0x550c7dc3, 0x72be5d74, 0x80deb1fe, 0x9bdc06a7, 0xc19bf174,
  0xe49b69c1, 0xefbe4786, 0x0fc19dc6, 0x240ca1cc, 0x2de92c6f, 0x4a7484aa, 0x5cb0a9dc, 0x76f988da,
  0x983e5152, 0xa831c66d, 0xb00327c8, 0xbf597fc7, 0xc6e00bf3, 0xd5a79147, 0x06ca6351, 0x14292967,
  0x27b70a85, 0x2e1b2138, 0x4d2c6dfc, 0x53380d13, 0x650a7354, 0x766a0abb, 0x81c2c92e, 0x92722c85,
  0xa2bfe8a1, 0xa81a664b, 0xc24b8b70, 0xc76c51a3, 0xd192e819, 0xd6990624, 0xf40e3585, 0x106aa070,
  0x19a4c116, 0x1e376c08, 0x2748774c, 0x34b0bcb5, 0x391c0cb3, 0x4ed8aa4a, 0x5b9cca4f, 0x682e6ff3,
  0x748f82ee, 0x78a5636f, 0x84c87814, 0x8cc70208, 0x90befffa, 0xa4506ceb, 0xbef9a3f7, 0xc67178f2,
]);

function sha256Hex(input: string): string {
  const bytes = new TextEncoder().encode(input);
  const bitLen = bytes.length * 8;
  const paddedLen = (((bytes.length + 9 + 63) >> 6) << 6);
  const padded = new Uint8Array(paddedLen);
  padded.set(bytes);
  padded[bytes.length] = 0x80;
  const view = new DataView(padded.buffer);
  view.setUint32(paddedLen - 8, Math.floor(bitLen / 0x100000000), false);
  view.setUint32(paddedLen - 4, bitLen >>> 0, false);

  let h0 = 0x6a09e667;
  let h1 = 0xbb67ae85;
  let h2 = 0x3c6ef372;
  let h3 = 0xa54ff53a;
  let h4 = 0x510e527f;
  let h5 = 0x9b05688c;
  let h6 = 0x1f83d9ab;
  let h7 = 0x5be0cd19;
  const w = new Uint32Array(64);

  for (let offset = 0; offset < paddedLen; offset += 64) {
    for (let i = 0; i < 16; i++) w[i] = view.getUint32(offset + i * 4, false);
    for (let i = 16; i < 64; i++) {
      const s0 = ((w[i - 15] >>> 7) | (w[i - 15] << 25)) ^ ((w[i - 15] >>> 18) | (w[i - 15] << 14)) ^ (w[i - 15] >>> 3);
      const s1 = ((w[i - 2] >>> 17) | (w[i - 2] << 15)) ^ ((w[i - 2] >>> 19) | (w[i - 2] << 13)) ^ (w[i - 2] >>> 10);
      w[i] = (w[i - 16] + s0 + w[i - 7] + s1) >>> 0;
    }
    let a = h0;
    let b = h1;
    let c = h2;
    let d = h3;
    let e = h4;
    let f = h5;
    let g = h6;
    let h = h7;
    for (let i = 0; i < 64; i++) {
      const S1 = ((e >>> 6) | (e << 26)) ^ ((e >>> 11) | (e << 21)) ^ ((e >>> 25) | (e << 7));
      const ch = (e & f) ^ (~e & g);
      const t1 = (h + S1 + ch + SHA256_K[i] + w[i]) >>> 0;
      const S0 = ((a >>> 2) | (a << 30)) ^ ((a >>> 13) | (a << 19)) ^ ((a >>> 22) | (a << 10));
      const maj = (a & b) ^ (a & c) ^ (b & c);
      const t2 = (S0 + maj) >>> 0;
      h = g;
      g = f;
      f = e;
      e = (d + t1) >>> 0;
      d = c;
      c = b;
      b = a;
      a = (t1 + t2) >>> 0;
    }
    h0 = (h0 + a) >>> 0;
    h1 = (h1 + b) >>> 0;
    h2 = (h2 + c) >>> 0;
    h3 = (h3 + d) >>> 0;
    h4 = (h4 + e) >>> 0;
    h5 = (h5 + f) >>> 0;
    h6 = (h6 + g) >>> 0;
    h7 = (h7 + h) >>> 0;
  }
  return [h0, h1, h2, h3, h4, h5, h6, h7].map((n) => n.toString(16).padStart(8, "0")).join("");
}

function sessionStore(): Storage | null {
  try {
    return typeof sessionStorage === "undefined" ? null : sessionStorage;
  } catch {
    return null;
  }
}

function readLocalStorageKey(key: string): string {
  try {
    return typeof localStorage === "undefined" ? "" : (localStorage.getItem(key) ?? "");
  } catch {
    return "";
  }
}

function scopeDigest(opts?: CompactionScopeOptions): string {
  const origin = opts?.origin ?? globalThis.location?.origin ?? "";
  const base = opts?.base ?? BASE;
  const token = getToken();
  const tokenId = storedCredentials().tokenId || readLocalStorageKey("persona.tokenId");
  const epoch = readLocalStorageKey("persona.credentialEpoch");
  const view = isTemporaryViewSession() ? "view" : "session";
  return sha256Hex([DOMAIN_TAG, origin, base, view, token, tokenId, epoch].join("\0"));
}

function scopedHash(scope: string, manager: string): string {
  return sha256Hex(`${scope}\0${manager}`).slice(0, 32);
}

function storageKeyFor(scope: string, manager: string): string {
  return `${STORAGE_PREFIX}${scopedHash(scope, manager)}`;
}

function refusedKeyFor(scope: string, manager: string): string {
  return `${WRITE_REFUSED_PREFIX}${scopedHash(scope, manager)}`;
}

function sanitizeDraft(raw: unknown): CompactDraft {
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return {};
  const src = raw as Record<string, unknown>;
  const out: CompactDraft = {};
  for (const field of COMPACT_NUMBER_FIELDS) {
    if (typeof src[field] === "string") out[field] = src[field];
  }
  for (const field of COMPACT_TOGGLE_FIELDS) {
    if (typeof src[field] === "boolean") out[field] = src[field];
  }
  return out;
}

let nextRevision = 1;
let nextSaveToken = 1;

function initialFieldRevisions(draft: CompactDraft, version: number): CompactFieldRevisions {
  const revs: CompactFieldRevisions = {};
  for (const field of COMPACT_ALL_FIELDS) {
    if (draft[field] !== undefined) revs[field] = version;
  }
  return revs;
}

function parseStoredRecord(
  raw: string,
  expectedScope: string,
  expectedManager?: string,
): { manager: string; record: CompactionDraftRecord } | null {
  let parsed: {
    v?: unknown;
    scope?: unknown;
    manager?: unknown;
    source?: unknown;
    draft?: unknown;
    updatedAt?: unknown;
  };
  try {
    parsed = JSON.parse(raw);
  } catch {
    return null;
  }
  if (
    !parsed
    || typeof parsed !== "object"
    || parsed.v !== 1
    || parsed.scope !== expectedScope
    || typeof parsed.manager !== "string"
    || !parsed.manager
    || (expectedManager !== undefined && parsed.manager !== expectedManager)
    || (parsed.source !== "automation" && parsed.source !== "models")
  ) {
    return null;
  }
  const draft = sanitizeDraft(parsed.draft);
  if (!hasDraftEntries(draft)) return null;
  const version = nextRevision++;
  return {
    manager: parsed.manager,
    record: {
      draft,
      source: parsed.source,
      updatedAt: typeof parsed.updatedAt === "number" ? parsed.updatedAt : 0,
      version,
      fieldRevisions: initialFieldRevisions(draft, version),
    },
  };
}

function parseStoredRefusal(raw: string, expectedScope: string, expectedManager: string): boolean {
  let parsed: { v?: unknown; scope?: unknown; manager?: unknown };
  try {
    parsed = JSON.parse(raw);
  } catch {
    return false;
  }
  return (
    !!parsed
    && typeof parsed === "object"
    && parsed.v === 1
    && parsed.scope === expectedScope
    && parsed.manager === expectedManager
  );
}

export function hasDraftEntries(draft: CompactDraft): boolean {
  return COMPACT_NUMBER_FIELDS.some((field) => draft[field] !== undefined)
    || COMPACT_TOGGLE_FIELDS.some((field) => draft[field] !== undefined);
}

export function equalCompactionDrafts(a: CompactDraft, b: CompactDraft): boolean {
  return COMPACT_ALL_FIELDS.every((field) => a[field] === b[field]);
}

/** Accepts only fields submitted in `patch` that `saved` explicitly echoed back with the matching value and type. */
export function extractConfirmedCompactionFields(
  patch: CompactionProfileFields,
  saved: CompactionProfileFields,
): Partial<CompactionProfileFields> {
  const confirmed: Partial<CompactionProfileFields> = {};
  for (const field of Object.keys(patch) as (keyof CompactionProfileFields)[]) {
    if (!Object.prototype.hasOwnProperty.call(saved, field)) continue;
    const expected = patch[field];
    const actual = saved[field];
    if (actual !== expected) continue;
    if ((COMPACT_TOGGLE_FIELDS as readonly string[]).includes(field)) {
      if (typeof actual === "boolean") confirmed[field as CompactToggleField] = actual;
    } else if (typeof actual === "number" && Number.isFinite(actual)) {
      confirmed[field as CompactNumberField] = actual;
    }
  }
  return confirmed;
}

/** Evaluates a compaction draft against a Hub profile, keeping currently submittable changes separate from
 *  unsaved user inputs (so temporarily toggling an idle switch off never discards valid or invalid child values). */
export function evaluateCompactionDraft(
  draft: CompactDraft,
  profile: CompactionProfileFields,
  opts: { readOnly?: boolean; mainUnsupported?: boolean } = {},
): {
  patch: CompactionProfileFields;
  invalid: Set<CompactNumberField>;
  fields: (keyof CompactionProfileFields)[];
  hasChangesOrErrors: boolean;
  hasUnsavedInputs: boolean;
} {
  const readOnly = opts.readOnly === true;
  const mainUnsupported = opts.mainUnsupported === true;
  const toggleOn = (field: CompactToggleField) => draft[field] ?? profile[field] ?? true;
  const hasToggle = (field: CompactToggleField) => typeof profile[field] === "boolean";
  const hasNumber = (field: CompactNumberField) =>
    field === "main_compact_window" ? !mainUnsupported : typeof profile[field] === "number";
  const canEditNumber = (field: CompactNumberField) => {
    const toggle = COMPACT_TOGGLE_FIELDS.find(
      (key) => field === COMPACT_IDLE_FIELDS[key].minutes || field === COMPACT_IDLE_FIELDS[key].tokens,
    );
    return !readOnly && hasNumber(field) && (!toggle || toggleOn(toggle));
  };
  const savedNumber = (field: CompactNumberField) => profile[field] ?? COMPACT_NUMBERS[field].defaultValue;

  const invalid = new Set<CompactNumberField>();
  const patch: CompactionProfileFields = {};
  let hasUnsavedInputs = false;

  for (const toggle of COMPACT_TOGGLE_FIELDS) {
    if (hasToggle(toggle) && draft[toggle] !== undefined && draft[toggle] !== profile[toggle]) {
      hasUnsavedInputs = true;
      if (!readOnly) patch[toggle] = draft[toggle];
    }
  }
  for (const field of COMPACT_NUMBER_FIELDS) {
    const value = draft[field];
    if (value === undefined || !hasNumber(field)) continue;
    const trimmed = value.trim();
    const parsed = Number(trimmed);
    const { min, max } = COMPACT_NUMBERS[field];
    const valid = trimmed !== "" && Number.isInteger(parsed)
      && ((parsed >= min && parsed <= max) || (field === "main_compact_window" && parsed === 0));
    if (!valid || parsed !== savedNumber(field)) hasUnsavedInputs = true;
    if (!canEditNumber(field)) continue;
    if (!valid) invalid.add(field);
    else if (parsed !== savedNumber(field)) patch[field] = parsed;
  }
  const fields = Object.keys(patch) as (keyof CompactionProfileFields)[];
  return {
    patch,
    invalid,
    fields,
    hasChangesOrErrors: fields.length > 0 || invalid.size > 0,
    hasUnsavedInputs,
  };
}

/** True when a draft holds any unsaved input (valid or invalid, even under a temporarily disabled idle switch). */
export function isCompactionDraftDirty(
  draft: CompactDraft,
  profile: CompactionProfileFields,
  mainUnsupported = false,
): boolean {
  return evaluateCompactionDraft(draft, profile, { readOnly: false, mainUnsupported }).hasUnsavedInputs;
}

// In-memory fallback + active-draft index for beforeunload protection (follows extensionDrafts.ts).
const memoryDrafts = new Map<string, { scope: string; manager: string; record: CompactionDraftRecord }>();
const writeRefusedMemory = new Map<string, string>();
const inFlightSaves = new Map<string, CompactionSaveLease>();
const listeners = new Set<() => void>();
const confirmedListeners = new Set<(event: { scope: string; manager: string; confirmed: CompactionProfileFields }) => void>();
let beforeUnloadAttached = false;

function warnBeforeUnload(event: BeforeUnloadEvent) {
  event.preventDefault();
  event.returnValue = true;
}

function syncBeforeUnload() {
  if (typeof window === "undefined") return;
  const activeScope = scopeDigest();
  let hasActive = false;
  for (const entry of memoryDrafts.values()) {
    if (entry.scope === activeScope) {
      hasActive = true;
      break;
    }
  }
  if (!hasActive) {
    const store = sessionStore();
    if (store) {
      let len = 0;
      try {
        len = store.length;
      } catch {
        len = 0;
      }
      for (let i = 0; i < len; i++) {
        try {
          const k = store.key(i);
          if (!k || !k.startsWith(STORAGE_PREFIX)) continue;
          const raw = store.getItem(k);
          if (!raw) continue;
          if (parseStoredRecord(raw, activeScope)) {
            hasActive = true;
            break;
          }
        } catch {
          // One corrupted or unreadable key must not hide other valid drafts.
        }
      }
    }
  }
  if (hasActive && !beforeUnloadAttached) {
    window.addEventListener("beforeunload", warnBeforeUnload);
    beforeUnloadAttached = true;
  } else if (!hasActive && beforeUnloadAttached) {
    window.removeEventListener("beforeunload", warnBeforeUnload);
    beforeUnloadAttached = false;
  }
}

function notify() {
  syncBeforeUnload();
  listeners.forEach((listener) => listener());
}

function purgeStoredState() {
  memoryDrafts.clear();
  writeRefusedMemory.clear();
  const store = sessionStore();
  if (store) {
    try {
      const keys: string[] = [];
      for (let i = 0; i < store.length; i++) {
        const k = store.key(i);
        if (k && (k.startsWith(STORAGE_PREFIX) || k.startsWith(WRITE_REFUSED_PREFIX))) keys.push(k);
      }
      for (const k of keys) store.removeItem(k);
    } catch {
      // Ignore blocked storage.
    }
  }
  notify();
}

// Track real credential transitions without wiping pre-reload drafts on the initial credentialOwner() publication.
let observedScope = scopeDigest();
let sawInitialPublication = false;

function handleCredentialPublication(owner?: string) {
  const nextScope = scopeDigest();
  const scopeChanged = nextScope !== observedScope;
  observedScope = nextScope;
  // First credentialOwner() call in a fresh JS realm initializes api.ts's ownerToken from undefined
  // (owner === "credential-1"): preserve persisted pre-reload drafts unless the credential actually changed.
  if (!sawInitialPublication && owner === "credential-1" && !scopeChanged) {
    sawInitialPublication = true;
    syncBeforeUnload();
    return;
  }
  sawInitialPublication = true;
  purgeStoredState();
}

onCredentialChange((owner) => {
  handleCredentialPublication(owner);
});

if (typeof window !== "undefined") {
  // Keep credential retirement and beforeunload cleanup active even when all settings pages are unmounted.
  subscribeCredentialOwner(() => {});
  window.addEventListener("storage", (event) => {
    const canonicalKey = event.key === null ? null : canonicalStorageKey(event.key);
    if (
      canonicalKey !== null
      && canonicalKey !== "persona.token"
      && canonicalKey !== "persona.tokenId"
      && canonicalKey !== "persona.credentialEpoch"
    ) {
      return;
    }
    const nextScope = scopeDigest();
    if (nextScope !== observedScope) {
      observedScope = nextScope;
      purgeStoredState();
    }
  });
}

// Arm beforeunload on startup if a draft from before a reload is waiting for the current hub & credential.
syncBeforeUnload();

function readRecordForScope(scope: string, manager: string): CompactionDraftRecord | null {
  const key = storageKeyFor(scope, manager);
  const cached = memoryDrafts.get(key);
  if (cached && cached.scope === scope && cached.manager === manager) {
    return cached.record;
  }
  const store = sessionStore();
  if (!store) return null;
  try {
    const raw = store.getItem(key);
    if (!raw) return null;
    const valid = parseStoredRecord(raw, scope, manager);
    if (!valid) return null;
    memoryDrafts.set(key, { scope, manager, record: valid.record });
    return valid.record;
  } catch {
    return null;
  }
}

function persistRecordForScope(
  scope: string,
  manager: string,
  record: CompactionDraftRecord | null,
): void {
  const key = storageKeyFor(scope, manager);
  const store = sessionStore();
  if (!record || !hasDraftEntries(record.draft)) {
    memoryDrafts.delete(key);
    if (store) {
      try {
        store.removeItem(key);
      } catch {
        // Ignore blocked storage.
      }
    }
    return;
  }
  memoryDrafts.set(key, { scope, manager, record });
  if (store) {
    try {
      store.setItem(key, JSON.stringify({
        v: 1,
        scope,
        manager,
        source: record.source,
        draft: record.draft,
        updatedAt: record.updatedAt,
      }));
    } catch {
      // Blocked or full sessionStorage falls back cleanly to in-memory retention.
    }
  }
}

export function readCompactionDraft(
  manager: string,
  opts?: CompactionScopeOptions,
): CompactionDraftRecord | null {
  if (!manager) return null;
  return readRecordForScope(scopeDigest(opts), manager);
}

export function writeCompactionDraft(
  manager: string,
  draft: CompactDraft,
  source: CompactionDraftSource,
  opts?: CompactionScopeOptions,
): void {
  if (!manager) return;
  const clean = sanitizeDraft(draft);
  if (!hasDraftEntries(clean)) {
    clearCompactionDraft(manager, opts);
    return;
  }
  const scope = scopeDigest(opts);
  observedScope = scopeDigest();
  const prev = readRecordForScope(scope, manager);
  const version = nextRevision++;
  const fieldRevisions: CompactFieldRevisions = {};
  for (const field of COMPACT_ALL_FIELDS) {
    if (clean[field] === undefined) continue;
    if (prev && prev.draft[field] === clean[field] && prev.fieldRevisions[field] !== undefined) {
      fieldRevisions[field] = prev.fieldRevisions[field];
    } else {
      fieldRevisions[field] = version;
    }
  }
  const record: CompactionDraftRecord = {
    draft: clean,
    source,
    updatedAt: Date.now(),
    version,
    fieldRevisions,
  };
  persistRecordForScope(scope, manager, record);
  notify();
}

export function clearCompactionDraft(manager: string, opts?: CompactionScopeOptions): void {
  if (!manager) return;
  const scope = scopeDigest(opts);
  const key = storageKeyFor(scope, manager);
  const hadMemory = memoryDrafts.delete(key);
  let hadStore = false;
  const store = sessionStore();
  if (store) {
    try {
      hadStore = store.getItem(key) !== null;
      store.removeItem(key);
    } catch {
      // Ignore blocked storage.
    }
  }
  if (hadMemory || hadStore) notify();
  else syncBeforeUnload();
}

export function isCompactionSaveInFlight(manager: string, opts?: CompactionScopeOptions): boolean {
  if (!manager) return false;
  return inFlightSaves.has(storageKeyFor(scopeDigest(opts), manager));
}

/** Acquires a cross-instance save lease for (Hub, credential, assistant). Returns null if a save is already in flight. */
export function beginCompactionSave(
  manager: string,
  submittedFields: readonly CompactField[],
  source: CompactionDraftSource,
  opts?: CompactionScopeOptions,
): CompactionSaveLease | null {
  if (!manager) return null;
  const scope = scopeDigest(opts);
  const key = storageKeyFor(scope, manager);
  if (inFlightSaves.has(key)) return null;
  const current = readRecordForScope(scope, manager);
  const submittedRevisions: CompactFieldRevisions = {};
  const submittedDraft: CompactDraft = {};
  for (const field of submittedFields) {
    if (current?.fieldRevisions[field] !== undefined) submittedRevisions[field] = current.fieldRevisions[field];
    if (current?.draft[field] !== undefined) {
      if ((COMPACT_TOGGLE_FIELDS as readonly string[]).includes(field)) {
        submittedDraft[field as CompactToggleField] = current.draft[field as CompactToggleField];
      } else {
        submittedDraft[field as CompactNumberField] = current.draft[field as CompactNumberField];
      }
    }
  }
  const lease: CompactionSaveLease = {
    token: nextSaveToken++,
    scope,
    manager,
    key,
    submittedFields: [...submittedFields],
    submittedRevisions,
    submittedDraft,
    source,
  };
  inFlightSaves.set(key, lease);
  notify();
  return lease;
}

/** Settles an in-flight save lease: clears ONLY fields explicitly confirmed by this request that were not
 *  edited again since submit, keeps unconfirmed and newer edits intact, and broadcasts confirmed server fields. */
export function finishCompactionSave(
  lease: CompactionSaveLease,
  outcome: {
    confirmed?: CompactionProfileFields;
    profile?: CompactionProfileFields;
    mainUnsupported?: boolean;
    writeRefused?: boolean;
  } = {},
): { remaining: CompactDraft; confirmed: CompactionProfileFields } {
  if (inFlightSaves.get(lease.key)?.token === lease.token) {
    inFlightSaves.delete(lease.key);
  }
  if (lease.scope !== scopeDigest()) {
    notify();
    return { remaining: {}, confirmed: {} };
  }
  if (outcome.writeRefused) {
    recordWriteRefusedForScope(lease.scope, lease.manager);
  }
  const confirmed = outcome.confirmed ?? {};
  const confirmedFields = Object.keys(confirmed) as CompactField[];
  const latest = readRecordForScope(lease.scope, lease.manager);

  if (confirmedFields.length === 0) {
    notify();
    return { remaining: latest ? { ...latest.draft } : {}, confirmed: {} };
  }

  // Server accepted at least one write for this credential + assistant: clear any remembered 403 refusal.
  clearWriteRefusedForScope(lease.scope, lease.manager);

  // Broadcast confirmed server fields so any remounted form for the same (scope, manager) updates its baseline.
  confirmedListeners.forEach((listener) => {
    listener({ scope: lease.scope, manager: lease.manager, confirmed });
  });

  if (!latest) {
    notify();
    return { remaining: {}, confirmed };
  }

  const remainingDraft: CompactDraft = { ...latest.draft };
  const remainingRevs: CompactFieldRevisions = { ...latest.fieldRevisions };
  for (const field of confirmedFields) {
    if (remainingDraft[field] === undefined) continue;
    const submittedRev = lease.submittedRevisions[field];
    const currentRev = remainingRevs[field];
    const untouchedSinceSubmit = submittedRev !== undefined
      ? currentRev === submittedRev
      : remainingDraft[field] === lease.submittedDraft[field];
    if (untouchedSinceSubmit) {
      delete remainingDraft[field];
      delete remainingRevs[field];
    }
  }

  const nextProfile = outcome.profile ? { ...outcome.profile, ...confirmed } : null;
  const keepRemaining = hasDraftEntries(remainingDraft)
    && (!nextProfile || isCompactionDraftDirty(remainingDraft, nextProfile, outcome.mainUnsupported === true));

  if (keepRemaining) {
    persistRecordForScope(lease.scope, lease.manager, {
      draft: remainingDraft,
      source: latest.source,
      updatedAt: latest.updatedAt,
      version: nextRevision++,
      fieldRevisions: remainingRevs,
    });
    notify();
    return { remaining: remainingDraft, confirmed };
  }

  persistRecordForScope(lease.scope, lease.manager, null);
  notify();
  return { remaining: {}, confirmed };
}

export function subscribeCompactionConfirmed(
  manager: string,
  listener: (confirmed: CompactionProfileFields) => void,
  opts?: CompactionScopeOptions,
): () => void {
  const handler = (event: { scope: string; manager: string; confirmed: CompactionProfileFields }) => {
    if (event.manager === manager && event.scope === scopeDigest(opts)) {
      listener(event.confirmed);
    }
  };
  confirmedListeners.add(handler);
  return () => {
    confirmedListeners.delete(handler);
  };
}

function clearWriteRefusedForScope(scope: string, manager: string): boolean {
  const key = refusedKeyFor(scope, manager);
  const hadMem = writeRefusedMemory.delete(key);
  let hadStore = false;
  const store = sessionStore();
  if (store) {
    try {
      hadStore = store.getItem(key) !== null;
      store.removeItem(key);
    } catch {
      // Ignore blocked storage.
    }
  }
  return hadMem || hadStore;
}

export function isCompactionWriteRefused(manager: string, opts?: CompactionScopeOptions): boolean {
  if (!manager) return false;
  const scope = scopeDigest(opts);
  const key = refusedKeyFor(scope, manager);
  if (writeRefusedMemory.get(key) === scope) return true;
  const store = sessionStore();
  if (!store) return false;
  try {
    const raw = store.getItem(key);
    if (!raw) return false;
    if (!parseStoredRefusal(raw, scope, manager)) return false;
    writeRefusedMemory.set(key, scope);
    return true;
  } catch {
    return false;
  }
}

function recordWriteRefusedForScope(scope: string, manager: string): void {
  observedScope = scopeDigest();
  const key = refusedKeyFor(scope, manager);
  writeRefusedMemory.set(key, scope);
  const store = sessionStore();
  if (store) {
    try {
      store.setItem(key, JSON.stringify({ v: 1, scope, manager }));
    } catch {
      // Fallback cleanly to in-memory retention.
    }
  }
}

export function markCompactionWriteRefused(manager: string, opts?: CompactionScopeOptions): void {
  if (!manager) return;
  recordWriteRefusedForScope(scopeDigest(opts), manager);
  notify();
}

export function clearCompactionWriteRefused(manager: string, opts?: CompactionScopeOptions): void {
  if (!manager) return;
  if (clearWriteRefusedForScope(scopeDigest(opts), manager)) notify();
}

export function subscribeCompactionDrafts(listener: () => void): () => void {
  listeners.add(listener);
  syncBeforeUnload();
  return () => {
    listeners.delete(listener);
  };
}

export function useCompactionDraft(manager: string): CompactionDraftRecord | null {
  return useSyncExternalStore(
    subscribeCompactionDrafts,
    () => readCompactionDraft(manager),
    () => null,
  );
}

/** Clears in-memory cache only (for simulating a browser page reload in tests while keeping sessionStorage). */
export function resetCompactionDraftMemoryForTest(): void {
  memoryDrafts.clear();
  writeRefusedMemory.clear();
  syncBeforeUnload();
}

/** Clears all compaction drafts, 403 refusal markers, in-flight leases, and beforeunload listeners (for test teardown). */
export function resetCompactionDraftsForTest(): void {
  observedScope = scopeDigest();
  inFlightSaves.clear();
  purgeStoredState();
}

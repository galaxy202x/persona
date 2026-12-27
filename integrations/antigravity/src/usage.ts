import { createHash } from "node:crypto";

export interface QuotaBucketInput {
  id?: unknown;
  bucketId?: unknown;
  window?: unknown;
  remaining_fraction?: unknown;
  remainingFraction?: unknown;
  reset_time?: unknown;
  resetTime?: unknown;
  model_id?: unknown;
  modelId?: unknown;
  disabled?: unknown;
}

export interface QuotaGroupInput {
  name?: unknown;
  displayName?: unknown;
  buckets?: unknown;
}

export interface QuotaResponseEnvelope {
  response?: {
    buckets?: unknown;
    groups?: unknown;
  } | null;
}

export interface UsageWindow {
  label: string;
  window_minutes: number;
  used_percent: number;
  resets_at?: string;
  model?: string;
}

export interface UsageAccountSnapshot {
  provider: "agy";
  name: string;
  plan?: string;
  account_label?: string;
  account_key?: string;
  sampled_at: string;
  windows: UsageWindow[];
}

export interface UsageCliRunResult {
  code?: number | null;
  stdout?: string;
  stderr?: string;
}

interface AccountMetadata {
  name: string;
  plan?: string;
  account_label?: string;
  account_key?: string;
}

const WINDOW_SECONDS = {
  s: 1n,
  m: 60n,
  h: 3600n,
  d: 86400n,
  w: 604800n,
} as const;

const MAX_SAFE_MINUTES = BigInt(Number.MAX_SAFE_INTEGER);

type WindowUnit = keyof typeof WINDOW_SECONDS;

const UNSUPPORTED_CMD_RE =
  /unexpected argument|unknown (?:sub)?command|unrecognized (?:sub)?command|no such (?:sub)?command/i;

function isRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function formatWindowLabel(minutes: number): string {
  if (minutes % 1440 === 0) return `${minutes / 1440}d`;
  if (minutes % 60 === 0) return `${minutes / 60}h`;
  return `${minutes}m`;
}

function parseWindowString(raw: unknown): number {
  const match = /^(\d+)(?:\.(\d+))?([smhdw])$/.exec(
    String(raw).trim().toLowerCase().replace(/^daily$/, "1d").replace(/^weekly$/, "7d"),
  );
  if (!match?.[1] || !match[3]) return 0;
  const frac = (match[2] ?? "").replace(/0+$/, "");
  if (frac.length > 5) return 0;
  const denom = 60n * 10n ** BigInt(frac.length);
  const seconds = BigInt(match[1] + frac) * WINDOW_SECONDS[match[3] as WindowUnit];
  if (seconds <= 0n || seconds % denom !== 0n) return 0;
  const minutes = seconds / denom;
  return minutes <= MAX_SAFE_MINUTES ? Number(minutes) : 0;
}

function bucketWindowMinutes(bucket: QuotaBucketInput): number {
  const normalized = typeof bucket.bucketId === "string" ? bucket.bucketId.toLowerCase().replaceAll("_", "-") : "";
  const compact = normalized.replaceAll("-", "");
  const explicit = parseWindowString(bucket.window);
  if (explicit) return explicit;
  if (compact.includes("fivehour") || normalized.split("-").includes("5h")) return 300;
  if (compact.includes("weekly") || normalized.split("-").some((part) => part === "week" || part === "7d")) return 10080;
  return 0;
}

function parseResetTime(resetTime: unknown, sampleTime: Date): { resets_at?: string } | null {
  if (typeof resetTime !== "string" && typeof resetTime !== "number" && !(resetTime instanceof Date)) return {};
  const reset = resetTime instanceof Date ? resetTime : new Date(resetTime);
  const ms = reset.getTime();
  if (!Number.isFinite(ms) || ms <= 0) return {};
  return reset <= sampleTime ? null : { resets_at: reset.toISOString() };
}

function cleanLabel(value: unknown): string {
  if (typeof value !== "string") return "";
  const normalized = value.replace(/[\x00-\x1f\x7f\s]+/g, " ").trim();
  if (!normalized || Buffer.byteLength(normalized) <= 128) return normalized;
  let total = 0;
  let clipped = "";
  for (const ch of normalized) {
    const size = Buffer.byteLength(ch);
    if (total + size > 128) break;
    clipped += ch;
    total += size;
  }
  return clipped.trim();
}

function accountMetadata(status: unknown): AccountMetadata {
  if (!isRecord(status)) return { name: "Antigravity" };
  const user = isRecord(status.userStatus) ? status.userStatus : status;
  const rawEmail = typeof user.email === "string" ? user.email.replace(/[\x00-\x1f\x7f\s]+/g, " ").trim().toLowerCase() : "";
  const accountLabel = cleanLabel(user.email) || cleanLabel(user.name);
  const userTier = isRecord(user.userTier) ? user.userTier : undefined;
  const planStatus = isRecord(user.planStatus) && isRecord(user.planStatus.planInfo) ? user.planStatus.planInfo : undefined;
  const rootPlanInfo = isRecord(status.planInfo) ? status.planInfo : undefined;
  const plan =
    cleanLabel(userTier?.name) ||
    cleanLabel(planStatus?.planName) ||
    cleanLabel(rootPlanInfo?.planName) ||
    cleanLabel(userTier?.id);
  const accountKey = rawEmail ? createHash("sha256").update(`agy:${rawEmail}`).digest("hex") : "";
  return {
    name: plan || "Antigravity",
    ...(accountLabel ? { account_label: accountLabel } : {}),
    ...(plan ? { plan } : {}),
    ...(accountKey ? { account_key: accountKey } : {}),
  };
}

export function usageAccountFromQuota(
  quota: QuotaResponseEnvelope | null | undefined,
  sampleTime: Date,
  userStatus?: unknown,
): UsageAccountSnapshot {
  if (
    !quota ||
    !isRecord(quota.response) ||
    !(sampleTime instanceof Date) ||
    !Number.isFinite(sampleTime.getTime())
  ) {
    throw new TypeError("quota needs a native response and a valid sample time");
  }
  const response = quota.response;
  if (
    (response.buckets !== undefined && !Array.isArray(response.buckets)) ||
    (response.groups !== undefined && !Array.isArray(response.groups))
  ) {
    throw new TypeError("quota bucket collections must be arrays");
  }
  const flattened: Array<{ bucket: unknown; group: string }> = [];
  for (const bucket of (response.buckets as unknown[] | undefined) ?? []) {
    flattened.push({ bucket, group: "" });
  }
  for (const group of (response.groups as QuotaGroupInput[] | undefined) ?? []) {
    if (group?.buckets !== undefined && !Array.isArray(group.buckets)) {
      throw new TypeError("quota group buckets must be an array");
    }
    const groupName = typeof group?.displayName === "string" ? group.displayName : "";
    for (const bucket of (group?.buckets as unknown[] | undefined) ?? []) {
      flattened.push({ bucket, group: groupName });
    }
  }
  const windows = new Map<string, UsageWindow>();
  for (const { bucket, group } of flattened) {
    if (!isRecord(bucket)) continue;
    const typedBucket = bucket as QuotaBucketInput;
    if (
      typeof typedBucket.remainingFraction !== "number" ||
      !Number.isFinite(typedBucket.remainingFraction) ||
      typedBucket.disabled === true
    ) {
      continue;
    }
    const minutes = bucketWindowMinutes(typedBucket);
    if (!minutes) continue;
    const reset = parseResetTime(typedBucket.resetTime, sampleTime);
    if (reset === null) continue;
    const model = typeof typedBucket.modelId === "string" && typedBucket.modelId ? typedBucket.modelId : group;
    const key = `${minutes}|${model}`;
    if (!windows.has(key)) {
      windows.set(key, {
        label: formatWindowLabel(minutes),
        window_minutes: minutes,
        used_percent: Math.min(100, Math.max(0, (1 - typedBucket.remainingFraction) * 100)),
        ...reset,
        ...(model ? { model } : {}),
      });
    }
  }
  return {
    provider: "agy",
    ...accountMetadata(userStatus),
    sampled_at: sampleTime.toISOString(),
    windows: [...windows.values()].sort((a, b) => a.window_minutes - b.window_minutes),
  };
}

function jsonObjectEnd(text: string, start: number): number {
  let depth = 0;
  let inString = false;
  let escaped = false;
  for (let i = start; i < text.length; i++) {
    const ch = text[i];
    if (inString) {
      if (escaped) escaped = false;
      else if (ch === "\\") escaped = true;
      else if (ch === "\"") inString = false;
      continue;
    }
    if (ch === "\"") inString = true;
    else if (ch === "{") depth++;
    else if (ch === "}") {
      depth--;
      if (depth === 0) return i + 1;
    }
  }
  return -1;
}

// `agy usage --json` as the native envelope; agy <1.5.22 fails with .unsupported.
export function quotaFromUsageCli({ code, stdout = "", stderr = "" }: UsageCliRunResult): QuotaResponseEnvelope {
  const tryParse = (candidate: string): Record<string, unknown> | undefined => {
    try {
      const parsed: unknown = JSON.parse(candidate);
      if (isRecord(parsed) && isRecord(parsed.command) && parsed.command.name === "usage") {
        return parsed;
      }
    } catch {
      // Skip non-JSON diagnostic lines when scanning CLI stdout.
    }
    return undefined;
  };
  const trimmed = String(stdout).trim();
  let envelope = trimmed ? tryParse(trimmed) : undefined;
  if (!envelope && trimmed) {
    const lines = trimmed.split("\n");
    for (let i = lines.length - 1; i >= 0 && !envelope; i--) {
      const line = (lines[i] ?? "").trim();
      if (line.startsWith("{")) envelope = tryParse(line);
    }
    if (!envelope) {
      const starts: number[] = [];
      for (let off = 0, i = 0; i < lines.length; i++) {
        starts.push(off);
        off += (lines[i]?.length ?? 0) + 1;
      }
      for (let i = lines.length - 1; i >= 0 && !envelope; i--) {
        const rawLine = lines[i];
        const start = starts[i];
        if (!rawLine || start === undefined) continue;
        const leading = rawLine.search(/\S/);
        if (leading < 0 || rawLine[leading] !== "{") continue;
        const end = jsonObjectEnd(trimmed, start + leading);
        if (end < 0) continue;
        const rest = trimmed.slice(end).replace(/^[ \t\r]+/, "");
        if (!rest || rest[0] === "\n") envelope = tryParse(trimmed.slice(start + leading, end));
      }
    }
  }
  if (!envelope) {
    throw Object.assign(new Error("agy usage --json gave no usage answer"), {
      unsupported: (typeof code === "number" && code !== 0) || UNSUPPORTED_CMD_RE.test(stdout) || UNSUPPORTED_CMD_RE.test(stderr),
    });
  }
  const command = envelope.command as Record<string, unknown>;
  const data = command.data;
  if (
    code !== 0 ||
    !isRecord(data) ||
    (envelope.status !== undefined && String(envelope.status).toUpperCase() !== "SUCCESS")
  ) {
    throw new Error(`agy usage --json failed: ${String(envelope.status ?? code)}`);
  }
  const pickField = (primary: unknown, fallback: unknown): unknown =>
    primary !== undefined && primary !== null && (typeof primary !== "string" || primary.trim() !== "")
      ? primary
      : fallback ?? primary;
  const normalizeBucket = (entry: unknown): unknown => {
    if (!isRecord(entry)) return entry;
    const b = entry as QuotaBucketInput;
    return {
      bucketId: pickField(b.id, b.bucketId),
      window: b.window,
      remainingFraction: b.remaining_fraction ?? b.remainingFraction,
      resetTime: pickField(b.reset_time, b.resetTime),
      modelId: pickField(b.model_id, b.modelId),
      disabled: b.disabled,
    };
  };
  const normalizeBuckets = (list: unknown): unknown => (Array.isArray(list) ? list.map(normalizeBucket) : list);
  return {
    response: {
      buckets: normalizeBuckets(data.buckets),
      groups: Array.isArray(data.groups)
        ? data.groups.map((entry: unknown) => {
            const g = isRecord(entry) ? (entry as QuotaGroupInput) : undefined;
            return {
              displayName: pickField(g?.name, g?.displayName),
              buckets: normalizeBuckets(g?.buckets),
            };
          })
        : data.groups,
    },
  };
}

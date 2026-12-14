const GENERIC_AGENT_ERROR_RE = /^agent execution terminated due to error\.?$/i;
const INTERRUPTED_ERROR_RE = /^(?:api error:\s*)?the stream was interrupted\.?(?:\s+please continue\b.*)?$/is;
const STEP_DESYNC_RE =
  /^agent executor error: expected (?:pending )?tool step at index \d+, got (?:status CORTEX_STEP_STATUS_[A-Z_]+|CORTEX_STEP_TYPE_[A-Z_]+)$/;
const STREAMED_ERROR_RE = /^⚠ ([A-Z][A-Z_]* \(code (\d{3})\): [^\n]+)$/;
const STREAMED_VERIFICATION_REQUIRED_RE = /^⚠\uFE0F?\s+(Verification Required\b[^\n]*)$/i;
const VERIFICATION_REQUIRED_TEXT_RE = /^(?:⚠\uFE0F?\s*)?Verification Required\b/i;
const CANCELLED_STATUSES = ["CORTEX_STEP_STATUS_CANCELLED", "CORTEX_STEP_STATUS_CANCELED"] as const;
const AUTH_REQUIRED_RE = /\bauth(?:entication)?[ _-]required\b/i;
const CAPACITY_UNAVAILABLE_RE = /\b(?:no capacity(?:\s+available)?|at capacity|capacity\s+(?:is\s+)?(?:temporarily\s+)?unavailable)\b/i;
// The model service's bare HTTP 400: its whole generic message and nothing that names a cause (no ErrorInfo reason, no
// BadRequest field violation, no other words). Seen ending a turn that planned tool calls none of which ran; the same
// conversation usually goes on when asked again, so it is not the user's to fix like a 400 that names its cause.
const BARE_INVALID_ARGUMENT_RE = /^(?:INVALID_ARGUMENT \(code 400\): )?Request contains an invalid argument\.?$/;
const STREAM_IDLE_TIMEOUT_RE = /\bstream idle timeout\b/i;
const WEDGED_TIMEOUT_STREAK = 2;

export interface TurnErrorInfo {
  turn_error: string;
  turn_error_kind?: "usage_limit" | "transient" | "user" | "unrecoverable";
  turn_error_code?: "rate_limited" | "runtime_step_desync" | "capacity_unavailable" | "upstream_invalid_argument" | "stream_idle_wedged";
  turn_error_resets_at?: string;
}

export interface ErrorDetailEntry {
  reason?: unknown;
  fieldViolations?: unknown;
  metadata?: {
    quotaResetTimeStamp?: unknown;
  };
}

export interface NativeErrorPayload {
  shortError?: unknown;
  modelErrorMessage?: unknown;
  userErrorMessage?: unknown;
  details?: unknown;
  errorCode?: unknown;
}

export interface NativeErrorStepInput {
  type?: unknown;
  status?: unknown;
  errorMessage?: {
    error?: NativeErrorPayload;
  };
  metadata?: {
    createdAt?: unknown;
  };
}

export interface RecoverDesyncOptions {
  recover?: boolean;
  tools?: readonly string[];
}

export interface NativeErrorStepResult {
  step_index: number;
  type: "ERROR_MESSAGE";
  status: "DONE";
  created_at: unknown;
  content: string;
  turn_error: TurnErrorInfo;
}

export type AuthRecoveryReason =
  | "failed"
  | "timeout"
  | "cooldown"
  | "paused"
  | "retry_exhausted"
  | "prompt_started"
  | "connection_changed"
  | "cancelled";

export interface NativeAuthError extends Error {
  code: "auth_required";
  authRecovery: AuthRecoveryReason;
  noPromptReplay: true;
}

function isObjectRecord(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function isInterruptedErrorText(text: unknown): boolean {
  return typeof text === "string" && INTERRUPTED_ERROR_RE.test(text.trim());
}

function isInterruptedErrorStep(step: { type?: unknown; error?: unknown; content?: unknown } | null | undefined): boolean {
  return step?.type === "ERROR_MESSAGE" && isInterruptedErrorText(step.error || step.content);
}

function isStreamIdleTimeoutText(text: unknown): boolean {
  return typeof text === "string" && STREAM_IDLE_TIMEOUT_RE.test(text);
}

function wedgedTimeoutError(error: TurnErrorInfo | string): TurnErrorInfo {
  const base: TurnErrorInfo = typeof error === "string" ? { turn_error: error } : error;
  return {
    ...base,
    turn_error_kind: "unrecoverable",
    turn_error_code: "stream_idle_wedged",
  };
}

// bareInvalidArgument: the words are the service's generic 400 and nothing more. Any detail that names a cause (a
// reason, a field violation, an entry that is not an object), or a provider message other than the generic one, keeps
// the error the user's to fix.
function bareInvalidArgument(text: string, details: readonly ErrorDetailEntry[], providerMessage?: unknown): boolean {
  if (!BARE_INVALID_ARGUMENT_RE.test(text.trim())) return false;
  if (providerMessage !== undefined && !(typeof providerMessage === "string" && BARE_INVALID_ARGUMENT_RE.test(providerMessage.trim()))) {
    return false;
  }
  return details.every(
    (entry) =>
      isObjectRecord(entry) &&
      !(typeof entry.reason === "string" && entry.reason) &&
      (Array.isArray(entry.fieldViolations) ? entry.fieldViolations.length === 0 : entry.fieldViolations == null),
  );
}

function applyHttpErrorClassification(
  out: TurnErrorInfo,
  errorCode: number,
  details: readonly ErrorDetailEntry[] = [],
  providerMessage?: unknown,
): void {
  if (errorCode === 400 && !out.turn_error_kind && !out.turn_error_code && bareInvalidArgument(out.turn_error, details, providerMessage)) {
    out.turn_error_kind = "transient";
    out.turn_error_code = "upstream_invalid_argument";
    return;
  }
  if (errorCode === 429) {
    out.turn_error_code = "rate_limited";
  }
  if (errorCode >= 400 && errorCode < 500 && ![401, 408, 429].includes(errorCode) && !out.turn_error_kind) {
    out.turn_error_kind = "user";
    const reason = details.find((entry) => typeof entry?.reason === "string" && entry.reason)?.reason;
    if (typeof reason === "string" && !out.turn_error.includes(reason)) {
      out.turn_error += ` (${reason})`;
    }
  }
  if (
    !out.turn_error_kind &&
    !out.turn_error_code &&
    !(errorCode >= 400 && errorCode < 500) &&
    (errorCode === 503 || CAPACITY_UNAVAILABLE_RE.test(out.turn_error))
  ) {
    out.turn_error_kind = "transient";
    out.turn_error_code = "capacity_unavailable";
  }
}

function nativeErrorStep(
  step: NativeErrorStepInput | null | undefined,
  stepIndex: number,
  recoverOpts?: RecoverDesyncOptions,
): NativeErrorStepResult | null {
  if (
    step?.type !== "CORTEX_STEP_TYPE_ERROR_MESSAGE" ||
    (typeof step.status === "string" && (CANCELLED_STATUSES as readonly string[]).includes(step.status))
  ) {
    return null;
  }
  const err = step.errorMessage?.error;
  if (!err) return null;
  const specificFallback = [err.shortError, err.modelErrorMessage].find(
    (candidate): candidate is string => typeof candidate === "string" && Boolean(candidate.trim()),
  );
  let message = err.userErrorMessage || err.modelErrorMessage || err.shortError;
  if (typeof message === "string" && GENERIC_AGENT_ERROR_RE.test(message.trim()) && specificFallback) {
    message = specificFallback;
  }
  if (typeof message !== "string" || !message.trim() || isInterruptedErrorText(message)) {
    return null;
  }
  const turnError: TurnErrorInfo = { turn_error: message.trim() };
  let parsedDetails: unknown;
  try {
    parsedDetails = typeof err.details === "string" ? JSON.parse(err.details) : err.details;
  } catch {
    // Ignore malformed JSON details in provider error payloads.
  }
  const errorContainer = isObjectRecord(parsedDetails) && isObjectRecord(parsedDetails.error) ? parsedDetails.error : undefined;
  const detailEntries: ErrorDetailEntry[] = Array.isArray(errorContainer?.details)
    ? (errorContainer.details as ErrorDetailEntry[])
    : [];
  const quotaReset = detailEntries.find((entry) => entry?.reason === "QUOTA_EXHAUSTED")?.metadata?.quotaResetTimeStamp;
  if (typeof quotaReset === "string" && Number.isFinite(Date.parse(quotaReset))) {
    turnError.turn_error_kind = "usage_limit";
    turnError.turn_error_resets_at = new Date(quotaReset).toISOString();
  } else if (VERIFICATION_REQUIRED_TEXT_RE.test(turnError.turn_error)) {
    turnError.turn_error_kind = "user";
  }
  applyHttpErrorClassification(turnError, Number(err.errorCode), detailEntries, errorContainer?.message);
  // Name the planned tool steps the runtime cancelled after the refusal, only when the caller vouches for them as it
  // does for a desync (the turn's own steps, not a cancel by the user or the companion).
  if (recoverOpts?.recover && recoverOpts.tools?.length && turnError.turn_error_code === "upstream_invalid_argument") {
    turnError.turn_error += ` (not run: ${recoverOpts.tools.join(", ")})`;
  }
  if (recoverOpts?.recover && STEP_DESYNC_RE.test(turnError.turn_error)) {
    if (recoverOpts.tools?.length && /CANCELL?ED$/.test(turnError.turn_error)) {
      turnError.turn_error += ` (not run: ${recoverOpts.tools.join(", ")})`;
    }
    turnError.turn_error_kind = "transient";
    turnError.turn_error_code = "runtime_step_desync";
  }
  return {
    step_index: stepIndex,
    type: "ERROR_MESSAGE",
    status: "DONE",
    created_at: step.metadata?.createdAt,
    content: turnError.turn_error,
    turn_error: turnError,
  };
}

function streamedErrorInfo(text: unknown): TurnErrorInfo | null {
  const trimmed = typeof text === "string" ? text.trim() : "";
  const match = trimmed ? STREAMED_ERROR_RE.exec(trimmed) : null;
  if (match?.[1]) {
    const turnError: TurnErrorInfo = { turn_error: match[1] };
    applyHttpErrorClassification(turnError, Number(match[2]));
    return turnError;
  }
  const verifyMatch = trimmed ? STREAMED_VERIFICATION_REQUIRED_RE.exec(trimmed) : null;
  if (verifyMatch?.[1]) {
    return {
      turn_error: verifyMatch[1].trim(),
      turn_error_kind: "user",
    };
  }
  return null;
}

// Inspect only protocol error discriminators; never copy provider payloads into recovery errors.
function isAuthenticationRequired(error: unknown): boolean {
  if (!error || typeof error !== "object") return false;
  const errObj = error as {
    code?: unknown;
    message?: unknown;
    data?: {
      code?: unknown;
      reason?: unknown;
      error?: {
        code?: unknown;
      };
    };
  };
  return [errObj.code, errObj.message, errObj.data?.code, errObj.data?.reason, errObj.data?.error?.code].some(
    (value) => typeof value === "string" && AUTH_REQUIRED_RE.test(value),
  );
}

const AUTH_RECOVERY_MESSAGES: Record<AuthRecoveryReason, string> = {
  failed: "Native Antigravity authentication refresh failed. Sign in with the CLI before retrying.",
  timeout: "Native Antigravity authentication refresh timed out. Sign in with the CLI before retrying.",
  cooldown: "Native Antigravity authentication refresh is cooling down after a failed attempt. Try again later.",
  paused:
    "Native Antigravity automatic sign-in recovery is paused after a failed interactive attempt. Sign in with the CLI, or let the network recover; a completed conversation or a new CLI sign-in resumes it.",
  retry_exhausted: "Native Antigravity still requires authentication after refresh. Sign in with the CLI before retrying.",
  prompt_started: "Antigravity requires authentication after prompt activity. The prompt was not replayed.",
  connection_changed: "Antigravity connection changed during authentication refresh. The request was not replayed.",
  cancelled: "Antigravity prompt was cancelled during authentication refresh. The prompt was not replayed.",
};

function nativeAuthError(reason: AuthRecoveryReason): NativeAuthError {
  return Object.assign(new Error(AUTH_RECOVERY_MESSAGES[reason]), {
    code: "auth_required" as const,
    authRecovery: reason,
    noPromptReplay: true as const,
  });
}

export {
  STEP_DESYNC_RE as STEP_DESYNC,
  WEDGED_TIMEOUT_STREAK,
  isAuthenticationRequired,
  isInterruptedErrorStep,
  isInterruptedErrorText,
  isStreamIdleTimeoutText,
  nativeAuthError,
  nativeErrorStep,
  streamedErrorInfo,
  wedgedTimeoutError,
};

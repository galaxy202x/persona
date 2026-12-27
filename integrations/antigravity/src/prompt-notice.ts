import { createHash, randomBytes } from "node:crypto";
import {
  closeSync,
  constants,
  fstatSync,
  fsyncSync,
  lstatSync,
  openSync,
  readFileSync,
  renameSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { join } from "node:path";

// Turn failure notices live beside the conversation's history epoch and observed wakes:
// a bounded, atomic, user-private receipt file the companion reloads after a restart.
export const PROMPT_NOTICES = ".persona-prompt-notices";
// Both sidecars retain the last 64 records.
export const MAX_PROMPT_NOTICES = 64;
const MAX_PROMPT_NOTICE_BYTES = 64 * 1024;
const MAX_NOTICE_TEXT = 16 * 1024;
const MAX_ERROR_FIELD = 8 * 1024;
const MAX_ERROR_KEYS = 24;
const MAX_TS = 64;
const MAX_INPUT = 1_000_000;
const MAX_TIME = 8.64e15;

export interface PromptNoticeError {
  [key: string]: string | number | boolean | null;
}

export interface PromptNotice {
  text: string;
  ts: string;
  error?: PromptNoticeError;
}

export interface PromptNoticeReceipt {
  startedAt: number;
  textHash: string;
  notice: PromptNotice;
}

export type PromptNoticeReceipts = Map<number, PromptNoticeReceipt>;

// Automatic retry markers are persisted beside the prompt notices so the node's direct reader can apply the same
// withoutRetriedInputs projection as the companion, while deliberate user resends (no marker) are never hidden.
export const PROMPT_RETRIES = ".persona-prompt-retries";

export interface PromptRetryMarker {
  recovery?: "replay" | "continue" | "stop";
  base: number;
  inputCount: number;
  text: string;
  startedAt: number;
  retriedAt: number;
  endedAt: number;
}

export type PromptRetryMarkers = PromptRetryMarker[];

export function promptTextDigest(text: string): string {
  return createHash("sha256").update(text).digest("hex");
}

function isObject(value: unknown): value is Record<string, unknown> {
  return value !== null && typeof value === "object" && !Array.isArray(value);
}

function cleanError(value: unknown): PromptNoticeError | undefined {
  if (!isObject(value)) return undefined;
  const out: PromptNoticeError = {};
  let count = 0;
  for (const [key, raw] of Object.entries(value)) {
    if (count >= MAX_ERROR_KEYS) break;
    if (!/^[A-Za-z0-9_]{1,64}$/.test(key)) continue;
    if (typeof raw === "string") {
      out[key] = raw.slice(0, MAX_ERROR_FIELD);
    } else if (typeof raw === "boolean" || (typeof raw === "number" && Number.isFinite(raw)) || raw === null) {
      out[key] = raw;
    } else {
      continue;
    }
    count++;
  }
  return count ? out : undefined;
}

function cleanNotice(value: unknown): PromptNotice | undefined {
  if (!isObject(value)) return undefined;
  const text = typeof value.text === "string" ? value.text.slice(0, MAX_NOTICE_TEXT) : "";
  const ts = typeof value.ts === "string" && value.ts.length > 0 && value.ts.length <= MAX_TS &&
    Number.isFinite(Date.parse(value.ts)) ? value.ts : "";
  if (!text.trim() || !ts) return undefined;
  const error = cleanError(value.error);
  return { text, ts, ...(error ? { error } : {}) };
}

function cleanReceipt(input: unknown, value: unknown): { input: number; receipt: PromptNoticeReceipt } | undefined {
  if (!isObject(value) || typeof input !== "number" || !Number.isSafeInteger(input) || input <= 0 || input > MAX_INPUT) {
    return undefined;
  }
  const startedAt = value.startedAt;
  if (!validTime(startedAt)) return undefined;
  const textHash = typeof value.textHash === "string" && /^[0-9a-f]{64}$/.test(value.textHash) ? value.textHash : "";
  const notice = cleanNotice(value.notice);
  if (!textHash || !notice) return undefined;
  return { input, receipt: { startedAt, textHash, notice } };
}

type RecordKey = "notices" | "retries";

function parseEntries(raw: string, key: RecordKey): unknown[] {
  if (raw && raw.length <= MAX_PROMPT_NOTICE_BYTES) {
    try {
      const record: unknown = JSON.parse(raw);
      if (isObject(record) && record.version === 1) {
        const entries = record[key];
        if (Array.isArray(entries) && entries.length <= MAX_PROMPT_NOTICES) return entries;
      }
    } catch {
      // Ignore an unreadable sidecar.
    }
  }
  return [];
}

function encodeEntries(key: RecordKey, entries: unknown[]): string {
  entries = entries.slice(-MAX_PROMPT_NOTICES);
  for (;;) {
    const text = `${JSON.stringify({ version: 1, [key]: entries })}\n`;
    if (!entries.length || Buffer.byteLength(text) <= MAX_PROMPT_NOTICE_BYTES) return text;
    entries.shift();
  }
}

export function parsePromptNotices(raw: string): PromptNoticeReceipts {
  const out: PromptNoticeReceipts = new Map();
  for (const entry of parseEntries(raw, "notices")) {
    if (!isObject(entry)) continue;
    const cleaned = cleanReceipt(entry.input, entry);
    if (cleaned) out.set(cleaned.input, cleaned.receipt);
  }
  return out;
}

export function serializePromptNotices(receipts: PromptNoticeReceipts): string {
  const entries: { input: number; receipt: PromptNoticeReceipt }[] = [];
  for (const [input, receipt] of receipts) {
    const cleaned = cleanReceipt(input, receipt);
    if (cleaned) entries.push(cleaned);
  }
  entries.sort((a, b) => a.receipt.startedAt - b.receipt.startedAt || a.input - b.input);
  return encodeEntries("notices", entries.map(({ input, receipt }) => ({ input, ...receipt })));
}

function readPrivateText(dir: string, name: string): string | undefined {
  try {
    if (!lstatSync(dir).isDirectory()) return undefined;
    const path = join(dir, name);
    const entry = lstatSync(path, { throwIfNoEntry: false });
    if (!entry || !entry.isFile() || entry.size > MAX_PROMPT_NOTICE_BYTES) return undefined;
    const fd = openSync(path, constants.O_RDONLY | (constants.O_NOFOLLOW ?? 0) | (constants.O_NONBLOCK ?? 0));
    try {
      const info = fstatSync(fd);
      if (!info.isFile() || info.size > MAX_PROMPT_NOTICE_BYTES) return undefined;
      return readFileSync(fd, "utf8");
    } finally {
      closeSync(fd);
    }
  } catch {
    return undefined;
  }
}

function writePrivateText(dir: string, name: string, text: string): boolean {
  try {
    if (!lstatSync(dir).isDirectory()) return false;
    const path = join(dir, name);
    const existing = lstatSync(path, { throwIfNoEntry: false });
    if (existing && !existing.isFile()) return false;
    const temp = join(dir, `${name}.${process.pid}.${randomBytes(8).toString("hex")}`);
    const fd = openSync(
      temp,
      constants.O_WRONLY | constants.O_CREAT | constants.O_EXCL | (constants.O_NOFOLLOW ?? 0),
      0o600,
    );
    try {
      try {
        writeFileSync(fd, text);
        fsyncSync(fd);
      } finally {
        closeSync(fd);
      }
      renameSync(temp, path);
      return true;
    } catch (error) {
      try { rmSync(temp, { force: true }); } catch { /* Preserve the write failure. */ }
      throw error;
    }
  } catch {
    return false;
  }
}

export function readPromptNotices(dir: string): PromptNoticeReceipts {
  const raw = readPrivateText(dir, PROMPT_NOTICES);
  return raw ? parsePromptNotices(raw) : new Map();
}

export function writePromptNotices(dir: string, receipts: PromptNoticeReceipts): boolean {
  return writePrivateText(dir, PROMPT_NOTICES, serializePromptNotices(receipts));
}

function validTime(value: unknown): value is number {
  return typeof value === "number" && Number.isFinite(value) && value >= 0 && value <= MAX_TIME;
}

function cleanRetryMarker(value: unknown): PromptRetryMarker | undefined {
  if (!isObject(value)) return undefined;
  const { base, inputCount, text, startedAt, retriedAt, recovery } = value;
  if (typeof base !== "number" || !Number.isSafeInteger(base) || base < -1 || base > MAX_INPUT) return undefined;
  if (typeof inputCount !== "number" || !Number.isSafeInteger(inputCount) || inputCount <= 0 || inputCount > MAX_INPUT) return undefined;
  if (typeof text !== "string" || text.length > MAX_INPUT) return undefined;
  if (!validTime(startedAt) || !validTime(retriedAt)) return undefined;
  const endedAt = value.endedAt ?? Infinity;
  if (endedAt !== Infinity && !validTime(endedAt)) return undefined;
  if (recovery !== undefined && recovery !== "replay" && recovery !== "continue" && recovery !== "stop") return undefined;
  return { base, inputCount, text, startedAt, retriedAt, endedAt, ...(recovery && { recovery }) };
}

function cleanRetries(markers: readonly unknown[]) {
  return markers.map(cleanRetryMarker).filter(marker => marker !== undefined);
}

export function parsePromptRetries(raw: string): PromptRetryMarkers {
  return cleanRetries(parseEntries(raw, "retries"));
}

export function serializePromptRetries(markers: readonly PromptRetryMarker[]): string {
  const entries = cleanRetries(markers);
  entries.sort((a, b) => a.startedAt - b.startedAt || a.retriedAt - b.retriedAt || a.inputCount - b.inputCount);
  // JSON encodes an open end (Infinity) as null.
  return encodeEntries("retries", entries);
}

export function readPromptRetries(dir: string): PromptRetryMarkers {
  const raw = readPrivateText(dir, PROMPT_RETRIES);
  return raw ? parsePromptRetries(raw) : [];
}

export function writePromptRetries(dir: string, markers: readonly PromptRetryMarker[]): boolean {
  return writePrivateText(dir, PROMPT_RETRIES, serializePromptRetries(markers));
}

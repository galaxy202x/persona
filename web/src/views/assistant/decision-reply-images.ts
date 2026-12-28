import { t } from "../../i18n";
import { imageLimitsFor, MAX_PICTURE_SOURCE, pictureRoom } from "../../lib/image-limits";
import { fitPicture } from "../../lib/image-scale";
import type { TodoAskAnswerImage } from "../../lib/todo-view-wire";

export const ACCEPTED_REPLY_IMAGE_MIMES = new Set(["image/png", "image/jpeg", "image/webp", "image/gif"]);

export interface ReplyImageItem {
  id: string;
  name: string;
  url: string;
  preparing?: boolean;
  mime?: string;
  data?: string;
}

export interface StagedCandidate {
  file: File;
  id: string;
  url: string;
  name: string;
}

export function revokeReplyImageURL(url: string | undefined) {
  if (url && typeof URL.revokeObjectURL === "function") {
    try {
      URL.revokeObjectURL(url);
    } catch {
      // ignore invalid/already-revoked object URLs
    }
  }
}

export function replyFilesFromClipboard(data: DataTransfer | null): File[] {
  if (!data) return [];
  const files = Array.from(data.files ?? []);
  if (files.length > 0) return files;
  const fromItems: File[] = [];
  for (const item of Array.from(data.items ?? [])) {
    if (item.kind !== "file") continue;
    const file = item.getAsFile();
    if (file) fromItems.push(file);
  }
  return fromItems;
}

export function stageReplyImageFiles(
  picked: FileList | File[],
  existingCount: number,
  nextId: () => string,
): { candidates: StagedCandidate[]; error: string } {
  const limits = imageLimitsFor();
  const candidates: StagedCandidate[] = [];
  let heldCount = existingCount;
  let firstError = "";
  for (const file of Array.from(picked)) {
    if (!file.type.startsWith("image/")) {
      firstError ||= t("assistant-decisionrow.reply_images_invalid");
      continue;
    }
    if (file.size > MAX_PICTURE_SOURCE) {
      firstError ||= t("assistant-decisionrow.reply_images_too_large");
      continue;
    }
    if (heldCount >= limits.per_message) {
      firstError ||= t("assistant-decisionrow.reply_images_limit", { max: limits.per_message });
      break;
    }
    const id = nextId();
    const url = typeof URL.createObjectURL === "function" ? URL.createObjectURL(file) : "";
    candidates.push({ file, id, url, name: file.name || "image.png" });
    heldCount += 1;
  }
  return { candidates, error: firstError };
}

export async function fitReplyImageCandidate(
  cand: StagedCandidate,
  heldLengths: readonly number[],
): Promise<{ ok: true; mime: string; data: string } | { ok: false; error: string }> {
  const limits = imageLimitsFor();
  const fitted = await fitPicture(cand.file, limits);
  if (!fitted || !ACCEPTED_REPLY_IMAGE_MIMES.has(fitted.mime)) {
    return { ok: false, error: t("assistant-decisionrow.reply_images_invalid") };
  }
  const room = pictureRoom(heldLengths, fitted.data.length, limits);
  if (room !== "ok") {
    return {
      ok: false,
      error: room === "count"
        ? t("assistant-decisionrow.reply_images_limit", { max: limits.per_message })
        : t("assistant-decisionrow.reply_images_too_large"),
    };
  }
  return { ok: true, mime: fitted.mime, data: fitted.data };
}

export async function processReplyImageBatch(
  files: File[],
  hooks: {
    isCurrent: () => boolean;
    getImages: () => ReplyImageItem[];
    setImages: (updater: (prev: ReplyImageItem[]) => ReplyImageItem[]) => void;
    nextId: () => string;
    trackUrl: (url: string) => void;
    untrackUrl: (url: string) => void;
    setError: (msg: string) => void;
  },
): Promise<void> {
  const { candidates, error: stageErr } = stageReplyImageFiles(files, hooks.getImages().length, hooks.nextId);
  if (stageErr) hooks.setError(stageErr);
  if (!candidates.length) return;
  if (!stageErr) hooks.setError("");
  for (const c of candidates) if (c.url) hooks.trackUrl(c.url);
  const added: ReplyImageItem[] = candidates.map((c) => ({ id: c.id, name: c.name, url: c.url, preparing: true }));
  hooks.setImages((prev) => [...prev, ...added]);

  for (const cand of candidates) {
    if (!hooks.isCurrent()) return;
    const heldLengths = hooks.getImages()
      .filter((item) => item.id !== cand.id && !item.preparing && item.data)
      .map((item) => item.data!.length);
    let res: Awaited<ReturnType<typeof fitReplyImageCandidate>>;
    try {
      res = await fitReplyImageCandidate(cand, heldLengths);
    } catch {
      res = { ok: false, error: t("assistant-decisionrow.reply_images_invalid") };
    }
    if (!hooks.isCurrent()) return;
    if (!res.ok) {
      hooks.untrackUrl(cand.url);
      revokeReplyImageURL(cand.url);
      hooks.setImages((prev) => prev.filter((item) => item.id !== cand.id));
      hooks.setError(res.error);
      continue;
    }
    hooks.setImages((prev) => prev.map((item) => (
      item.id === cand.id ? { ...item, preparing: false, mime: res.mime, data: res.data } : item
    )));
  }
}

export function toWireReplyImages(items: readonly ReplyImageItem[]): TodoAskAnswerImage[] {
  const out: TodoAskAnswerImage[] = [];
  for (const item of items) {
    if (!item.preparing && item.mime && item.data) {
      out.push({ mime: item.mime, data: item.data, ...(item.name ? { name: item.name } : {}) });
    }
  }
  return out;
}

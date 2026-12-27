import { t } from "../i18n";
import type { Sheet } from "./sheets";
import { DocumentPreviewLimit } from "./document-preview-limits";

type SheetRequest = { name: string; text: string } | { bytes: ArrayBuffer };
export type SheetReply<T = Sheet> = { sheets: T[] } | { error: string } | { limited: true };

/** Parses a table file in a worker: workbook bytes or delimited text. */
export function workerSheets<T = Sheet>(w: Worker, req: SheetRequest, signal: AbortSignal): Promise<T[]> {
  return new Promise((resolve, reject) => {
    let settled = false;
    const done = (): boolean => {
      if (settled) return false;
      settled = true;
      w.onmessage = null;
      w.onerror = null;
      w.onmessageerror = null;
      signal.removeEventListener("abort", abort);
      w.terminate();
      return true;
    };
    const abort = () => {
      if (!done()) return;
      reject(new DOMException("aborted", "AbortError"));
    };
    if (signal.aborted) return abort();
    signal.addEventListener("abort", abort);
    w.onmessage = (e: MessageEvent<SheetReply<T>>) => {
      if (!done()) return;
      const data = e.data as unknown;
      if (!data || typeof data !== "object") {
        reject(new Error(t("session-files-fileview.sheet_parse_failed")));
      } else if ((data as { limited?: unknown }).limited === true) {
        reject(new DocumentPreviewLimit());
      } else if ("error" in data && typeof (data as { error: unknown }).error === "string") {
        reject(new Error((data as { error: string }).error || t("session-files-fileview.sheet_parse_failed")));
      } else if ("sheets" in data && Array.isArray((data as { sheets: unknown }).sheets)) {
        resolve((data as { sheets: T[] }).sheets);
      } else {
        reject(new Error(t("session-files-fileview.sheet_parse_failed")));
      }
    };
    w.onerror = (e) => {
      if (!done()) return;
      reject(new Error(e.message || t("session-files-fileview.sheet_parse_failed")));
    };
    w.onmessageerror = () => {
      if (!done()) return;
      reject(new Error(t("session-files-fileview.sheet_parse_failed")));
    };
    try {
      w.postMessage(req, "bytes" in req ? [req.bytes] : []);
    } catch (err) {
      if (done()) reject(err);
    }
  });
}

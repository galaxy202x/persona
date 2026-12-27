// Lines and kinds of files as the file panels read them, which load after the first screen.
import { PATH_LINE_END } from "./path-refs";

const DRIVE_PATH = /^[A-Za-z]:[\\/]/;

function parseDrive(s: string): string[] | null {
  if (!DRIVE_PATH.test(s)) return null;
  return [s.slice(0, 2), ...s.slice(2).split(/[\\/]+/).filter(Boolean)];
}

function parseUnc(s: string): string[] | null {
  if (!(s.startsWith("\\\\") || s.startsWith("//"))) return null;
  const raw = s.slice(2).replaceAll("\\", "/").split("/");
  if (raw.length < 2 || !raw[0] || !raw[1] || raw[0] === "." || raw[0] === ".." || raw[1] === "." || raw[1] === "..") {
    return null;
  }
  return [raw[0], raw[1], ...raw.slice(2).filter(Boolean)];
}

function belowWindows(rootParts: string[], pathParts: string[] | null): string[] | null {
  if (!pathParts || pathParts.length < rootParts.length) return null;
  for (let i = 0; i < rootParts.length; i++) {
    if (pathParts[i].toLowerCase() !== rootParts[i].toLowerCase()) return null;
  }
  return pathParts.slice(rootParts.length);
}

/** The folders of `path` below `root` (["a", "b"] for root/a/b), [] for root itself, null when it is not inside. */
export function below(root: string, path: string): string[] | null {
  const driveRoot = parseDrive(root);
  if (driveRoot) return belowWindows(driveRoot, parseDrive(path));
  const uncRoot = parseUnc(root);
  if (uncRoot) return belowWindows(uncRoot, parseUnc(path));
  const r = root.replace(/\/+$/, ""),
    p = path.replace(/\/+$/, "");
  if (p === r) return [];
  if (!p.startsWith(r + "/")) return null;
  return p.slice(r.length + 1).split("/").filter(Boolean);
}

/** First line from a source suffix (`:12[:5]`, `:12-20,30-40`) or Markdown fragment (`#L12[-L20]`). */
export function linkLine(ref: string): number | undefined {
  const r = ref.trim().replace(/^<|>$/g, "");
  const hash = r.indexOf("#");
  const m = hash < 0 ? null : /^#L(\d{1,7})(?:-L?\d{1,7})?$/i.exec(r.slice(hash));
  const n = Number((m ?? PATH_LINE_END.exec(r.split(/[?#]/)[0]))?.[1]);
  return n > 0 ? n : undefined;
}

/** Office documents drawn in the browser (docx-preview, lib/pptx.ts); the rest go through the machine's LibreOffice. */
export const OFFICE_RENDERED = ["docx", "docm", "dotx", "pptx", "pptm", "ppsx", "potx"];

export const OFFICE_CONVERTED = ["doc", "dot", "ppt", "pps", "rtf", "odt", "odp", "pages", "key", "wps", "wpd"];

/** Tables: delimited text, and workbooks SheetJS reads (lib/sheets.ts). */
export const DELIMITED_EXTS = ["csv", "tsv", "tab"];

export const WORKBOOK_EXTS = ["xlsx", "xlsm", "xlsb", "xls", "ods", "numbers"];

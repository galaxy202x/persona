// Which references in a Markdown text point into a computer (relative, absolute, ~/, a Windows drive or file URI) and the
// path each resolves to. Only the pages and cards that draw Markdown or file links use these; lib/files.ts keeps what the
// first screen reads.
import { BASE } from "./base";
import { joinPath, normalizePath, WINDOWS_PATH } from "./files";
import { PATH_LINE_END } from "./path-refs";
import { decodeURIComponentSafe } from "./uri";

/** Whether `ref` starts with a Windows drive letter and separator (`C:\…` or `C:/…`). */
export function isWindowsDrivePath(ref: string): boolean {
  return /^[A-Za-z]:[\\/]/.test(decodeURIComponentSafe(ref.trim()));
}

/** Whether `ref` is an internal hub API route (`/api/v1/…` or `${BASE}/api/v1/…`), not a local file path. */
function isHubRoutePath(ref: string): boolean {
  const lower = ref.toLowerCase();
  if (lower.startsWith("/api/v1/")) return true;
  if (BASE) {
    const prefix = `${BASE.toLowerCase()}/api/v1/`;
    if (lower.startsWith(prefix)) return true;
  }
  return false;
}

/** Windows file URIs name files on the target node, never on the browser's computer. */
export function windowsFilePath(ref: string): string {
  if (!/^file:\/\//i.test(ref)) return "";
  try {
    const url = new URL(ref);
    if (url.hostname) return "";
    const path = decodeURIComponent(url.pathname).replace(/^\/(?=[A-Za-z]:[\\/])/, "");
    return /^[A-Za-z]:[\\/]/.test(path) ? path : "";
  } catch {
    return "";
  }
}

/** A path a Markdown file refers to (an image, a link), resolved against the file's folder; "" for a web URL / anchor. */
export function resolveRef(baseDir: string, ref: string): string {
  const trimmed = ref.trim().replace(/^<|>$/g, "");
  const src = trimmed.split(/[?#]/)[0].replace(PATH_LINE_END, "");
  if (!src || !isMachineRef(trimmed)) return "";
  const path = windowsFilePath(src) || decodeURIComponentSafe(src);
  if (WINDOWS_PATH.test(path)) return windowsResolve(path.startsWith("\\\\") ? "\\\\" + path.slice(2).split(/[\\/]+/).slice(0, 2).join("\\") : path.slice(0, 2) + "\\", path.startsWith("\\\\") ? path.slice(2).split(/[\\/]+/).slice(2).join("\\") : path.slice(3));
  if (path.startsWith("~") || path.startsWith("/")) return normalizePath(path);
  if (WINDOWS_PATH.test(baseDir)) return windowsResolve(baseDir, path);
  return normalizePath(joinPath(baseDir, path));
}

/** `rel` inside a Windows computer's folder `dir`, either separator, in backslashes; ".." never goes above the drive or
 *  the UNC share. */
function windowsResolve(dir: string, rel: string): string {
  const unc = dir.startsWith("\\\\");
  const out = dir.split(/[\\/]+/).filter(Boolean);
  const root = unc ? 2 : 1; // the drive, or the server and its share
  for (const part of rel.split(/[\\/]+/)) {
    if (!part || part === ".") continue;
    if (part !== "..") out.push(part);
    else if (out.length > root) out.pop();
  }
  return (unc ? "\\\\" : "") + out.join("\\") + (out.length === root && !unc ? "\\" : "");
}

/** A reference that points into the machine (relative, absolute, ~/ or Windows drive), not a URL, hub route or in-page anchor. */
export function isMachineRef(ref: string): boolean {
  const r = ref.trim().replace(/^<|>$/g, "");
  if (!r || r.startsWith("#") || r.startsWith("//") || isHubRoutePath(r)) return false;
  if (isWindowsDrivePath(r) || windowsFilePath(r)) return true;
  return !/^[a-z][a-z0-9+.-]*:/i.test(r);
}

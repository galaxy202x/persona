import { plainMarkdown } from "../../lib/plain-markdown";

export type Material = { path: string; title: string; date: string; type: string };
export type MaterialGroup = { name: string; files: Material[] };

// Only recognize local snapshots from the generated FILES.md. Unknown formats stay accessible via the original index.
export function materialGroups(index: string): MaterialGroup[] {
  const groups: MaterialGroup[] = [];
  let group: MaterialGroup | undefined;
  for (const line of index.split(/\r?\n/)) {
    if (line.startsWith("## ")) {
      group = { name: line.slice(3).trim(), files: [] };
      groups.push(group);
      continue;
    }
    const link = /^- \[(.+?)\]\(\.\/(topics\/[\w-]+\/files\/[\p{L}\p{N}_-][\p{L}\p{N}_.-]*)\)\s*(.*)$/u.exec(line);
    if (!group || !link) continue;
    const [, title, path, meta] = link;
    const type = /\.([a-z0-9]{1,8})$/i.exec(path)?.[1]?.toUpperCase() ?? "";
    group.files.push({ title, path, type, date: /\b\d{4}-\d\d-\d\d\b/.exec(meta)?.[0] ?? "" });
  }
  return groups.filter((g) => g.files.length);
}

// Show excerpts in their original order. Avoid treating Markdown headings or navigation as decisions.
export function briefLines(text: string, decisions: boolean): string[] {
  const lines = text.split(/\r?\n/).map((s) => s.trim()).filter((s) => s && !/^(#|\||\[|---|```)/.test(s));
  const items = lines.filter((s) => /^[-*] /.test(s));
  const summary = lines.filter((s) => !/^[-*] /.test(s));
  const chosen = decisions && items.length ? items : summary.length ? summary : items;
  return chosen.slice(0, 2).map((s) => plainMarkdown(s.slice(0, 500))).filter(Boolean);
}

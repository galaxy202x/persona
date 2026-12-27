// Lazy Markdown document helpers used only by the file & archive viewers (kept off the first-screen bundle).

interface FenceState {
  run: string;
  baseCol: number;
}

/** Measure leading whitespace in CommonMark columns (tabs advance to 4-column stops). */
function scanIndent(s: string, startCol = 0): { idx: number; col: number } {
  let idx = 0;
  let col = startCol;
  while (idx < s.length) {
    if (s[idx] === " ") {
      col += 1;
      idx += 1;
    } else if (s[idx] === "\t") {
      col += 4 - (col % 4);
      idx += 1;
    } else break;
  }
  return { idx, col };
}

/** A fence line's run of backticks or tildes (three or more; backtick info strings forbid `` ` ``). */
function openingFence(rest: string): string | null {
  const m = /^(`{3,}|~{3,})(.*)$/.exec(rest);
  if (!m) return null;
  const run = m[1];
  if (run[0] === "`" && m[2].includes("`")) return null;
  return run;
}

/** Whether `rest` ends the block `fence` opened (CommonMark): same character, at least as many, nothing after. */
function closesFence(rest: string, fence: string): boolean {
  const m = /^(`+|~+)[ \t]*\r?$/.exec(rest);
  return !!m && m[1][0] === fence[0] && m[1].length >= fence.length;
}

/** Parse one CommonMark list item marker at `markerCol`, returning its content column and remaining text. */
function parseListMarker(rest: string, markerCol: number): { contentCol: number; col: number; rest: string } | null {
  if (/^([-*_])(?:[ \t]*\1){2,}[ \t]*\r?$/.test(rest)) return null;
  const m = /^([-+*]|\d{1,9}[.)])(?=[ \t]|\r?$)/.exec(rest);
  if (!m) return null;
  const afterMarkerCol = markerCol + m[1].length;
  const afterMarker = rest.slice(m[1].length);
  const ws = scanIndent(afterMarker, afterMarkerCol);
  const tail = afterMarker.slice(ws.idx);
  const padCols = ws.col - afterMarkerCol;
  if (!tail.trim() || padCols >= 5) return { contentCol: afterMarkerCol + 1, col: ws.col, rest: tail };
  return { contentCol: ws.col, col: ws.col, rest: tail };
}

/** Tracks open fenced code blocks and enclosing list content columns across lines (CommonMark). */
function createFenceTracker() {
  let fence: FenceState | null = null;
  const listCols: number[] = [];

  return {
    get active(): boolean {
      return fence !== null;
    },
    /** Advance by one line; returns true if the line belongs to a fenced code block (opener, body, or closer). */
    step(line: string): boolean {
      const { idx, col: lineCol } = scanIndent(line);
      let col = lineCol;
      let rest = line.slice(idx);
      const blank = !rest.trim();

      if (fence) {
        if (blank) return true;
        if (col < fence.baseCol) {
          // Non-blank line outdented past the enclosing list container closes the list item and its fence.
          fence = null;
        } else {
          if (col - fence.baseCol <= 3 && closesFence(rest, fence.run)) fence = null;
          return true;
        }
      }

      if (blank) return false;
      while (listCols.length && listCols[listCols.length - 1] > col) listCols.pop();
      let baseCol = listCols.length ? listCols[listCols.length - 1] : 0;
      while (col - baseCol <= 3) {
        const marker = parseListMarker(rest, col);
        if (!marker) break;
        listCols.push(marker.contentCol);
        baseCol = marker.contentCol;
        col = marker.col;
        rest = marker.rest;
        if (!rest.trim()) return false;
      }
      if (col - baseCol <= 3) {
        const opened = openingFence(rest);
        if (opened) {
          fence = { run: opened, baseCol };
          return true;
        }
      }
      return false;
    },
  };
}

/**
 * The HTML READMEs use (centered <p>, <img width=…>, image grids in <table>) as Markdown; other tags dropped, their
 * text kept. react-markdown shows raw HTML as text. Code fences are left alone. (iOS MarkdownHTML.simplify)
 */
export function simplifyHTML(md: string): string {
  if (!md.includes("<")) return md;
  const result: string[] = [];
  const fences = createFenceTracker();
  let table: string[] | null = null;
  for (const line of md.split("\n")) {
    const t = line.trim();
    if (table) {
      table.push(line);
      if (/<\/table>/i.test(t)) {
        result.push(...htmlTable(table.join("\n")));
        table = null;
      }
      continue;
    }
    if (fences.step(line)) {
      result.push(line);
      continue;
    }
    if (/^<table\b/i.test(t)) {
      if (/<\/table>/i.test(t)) result.push(...htmlTable(t));
      else table = [line];
      continue;
    }
    if (t.startsWith("<") && !t.startsWith("<http")) {
      const s = inlineHTML(t);
      if (s) result.push(s);
      continue;
    }
    result.push(line);
  }
  if (table) result.push(...table);
  return result.join("\n");
}

function htmlTable(html: string): string[] {
  const rows = captures(/<tr\b[^>]*>([\s\S]*?)<\/tr>/gi, html)
    .map((row) => captures(/<t[dh]\b[^>]*>([\s\S]*?)<\/t[dh]>/gi, row).map((c) => inlineHTML(c).replace(/\|/g, "\\|")))
    .filter((r) => r.length);
  if (!rows.length) return [];
  const width = Math.max(...rows.map((r) => r.length));
  const line = (cells: string[]) => "| " + [...cells, ...Array(width - cells.length).fill("")].join(" | ") + " |";
  return ["", line(rows[0]), line(Array(width).fill("---")), ...rows.slice(1).map(line), ""];
}

/** Images and links into Markdown, line breaks into spaces, other tags dropped, entities decoded. */
export function inlineHTML(html: string): string {
  let s = html.replace(/<img\b[^>]*>/gi, (tag) => {
    const src = attr("src", tag);
    return src ? `![${attr("alt", tag) ?? ""}](${src})` : "";
  });
  s = s.replace(/<a\b[^>]*>([\s\S]*?)<\/a>/gi, (tag, inner: string) => {
    const text = inner.replace(/<[^>]+>/g, "");
    const href = attr("href", tag);
    return href ? `[${text}](${href})` : text;
  });
  s = s.replace(/<br\s*\/?>/gi, " ").replace(/<[^>]+>/g, "");
  for (const [k, v] of [
    ["&nbsp;", " "],
    ["&lt;", "<"],
    ["&gt;", ">"],
    ["&quot;", '"'],
    ["&amp;", "&"],
  ])
    s = s.split(k).join(v);
  return s.split(/\s+/).filter(Boolean).join(" ");
}

function attr(name: string, tag: string): string | null {
  const m = new RegExp(`(?<![\\w-])${name}\\s*=\\s*(?:"([^"]*)"|'([^']*)')`, "i").exec(tag);
  return m ? (m[1] ?? m[2] ?? "") : null;
}

function captures(re: RegExp, s: string): string[] {
  return [...s.matchAll(re)].map((m) => m[1]);
}

/**
 * A long Markdown file cut between top-level blocks into pieces of about `target` lines, so the page lays out only
 * what is on screen. Never inside a code fence or display math, before an indented line (a list item's continuation,
 * indented code) or a table's rows; link definitions go with every piece so references still resolve. (iOS MarkdownChunks)
 */
export function markdownChunks(text: string, target = 40): string[] {
  const lines = text.split("\n");
  if (lines.length <= target) return [text];
  const defs: string[] = [];
  const chunks: string[] = [];
  let cur: string[] = [];
  const fences = createFenceTracker();
  // The delimiter that ends an open display formula ($$ … $$ or \[ … \]), which may hold blank lines.
  let math: string | null = null;
  lines.forEach((line, i) => {
    const t = line.trim();
    if (math) {
      if (t.includes(math)) math = null;
    } else if (!fences.step(line)) {
      if (/^ {0,3}\[[^\]]+\]:\s*\S/.test(line)) defs.push(line);
      else if ((t.match(/(?<!\\)\$\$/g) ?? []).length % 2) math = "$$";
      else if (/(?<!\\)\\\[/.test(t) && !t.slice(t.lastIndexOf("\\[")).includes("\\]")) math = "\\]";
    }
    cur.push(line);
    if (fences.active || math || cur.length < target || t || i + 1 >= lines.length) return;
    const next = lines[i + 1];
    if (next.startsWith(" ") || next.startsWith("\t") || !next.trim()) return;
    chunks.push(cur.join("\n"));
    cur = [];
  });
  if (cur.length) chunks.push(cur.join("\n"));
  if (!defs.length || chunks.length < 2) return chunks;
  const tail = "\n\n" + defs.join("\n");
  return chunks.map((c) => c + tail);
}

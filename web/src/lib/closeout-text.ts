// The Markdown heading, three required facts and final rule are the versioned terminal report.
const REPORT = /(?:^|\n)(### Persona (?:work report|工作报告|作業報告)\r?\n(?:\r?\n)?- Status: (?:done|not_done|blocked)\r?\n- Merged: (?:yes|no|n\/a)\r?\n- Deployed: (?:yes|no|n\/a)\r?\n(?:- (?:Did|Artifact|Delivery|Unblock|Verified|Missing|Waiting|Next): [^\r\n]+\r?\n)*(?:\r?\n)?---)(?=[\t \r\n]*(?:\n<oai-mem-citation>[\s\S]*?<\/oai-mem-citation>[\t \r\n]*)?$)/;
const REPORT_FENCE_LINE = /^ {0,3}(`{3,}|~{3,})(.*)$/;

// Matches server/internal/textfmt/work_report.go insideFence: 0-3 leading spaces, no backticks in a backtick
// opener's info string, and closing fences at least as long as the opener with only trailing spaces or tabs.
function insideReportFence(before: string): boolean {
  let open = "";
  for (const rawLine of before.split("\n")) {
    const line = rawLine.endsWith("\r") ? rawLine.slice(0, -1) : rawLine;
    const match = REPORT_FENCE_LINE.exec(line);
    if (!match) continue;
    const fence = match[1];
    const info = match[2];
    if (!open) {
      if (fence[0] !== "`" || !info.includes("`")) open = fence;
    } else if (fence.startsWith(open) && /^[ \t]*$/.test(info)) {
      open = "";
    }
  }
  return Boolean(open);
}

const BLOCK = /<closeout\b[^>]*>[\s\S]*?<\/closeout>/g;

/**
 * `text` without its last closeout block, the one the hub read (server/internal/closeout takes the last): the card
 * above the transcript says it, so the reply does not say it again as raw text. Only the block goes, with the blank
 * lines it leaves and a code fence that held nothing else; text without a block comes back as it is.
 */
export function stripCloseout(text: string, complete = true): string {
  const report = complete && text.includes("### Persona ") && REPORT.exec(text);
  if (report && !insideReportFence(text.slice(0, report.index))) {
    return [text.slice(0, report.index).trimEnd(), text.slice(report.index + report[0].length).trimStart()].filter(Boolean).join("\n\n");
  }
  let last: RegExpExecArray | undefined;
  BLOCK.lastIndex = 0;
  for (let m = BLOCK.exec(text); m; m = BLOCK.exec(text)) last = m;
  if (!last) return text;
  let before = text.slice(0, last.index);
  let after = text.slice(last.index + last[0].length);
  // a fence around the block alone goes with it: an empty code box says nothing
  const open = /(^|\r?\n) {0,3}(`{3,}|~{3,})([^\r\n]*)\r?\n[ \t]*$/.exec(before);
  const close = /^[ \t]*\r?\n {0,3}(`{3,}|~{3,})[ \t]*(?=\r?\n|$)/.exec(after);
  if (open && close && !(open[2][0] === "`" && open[3].includes("`")) && close[1].startsWith(open[2])) {
    before = before.slice(0, open.index);
    after = after.slice(close[0].length);
  }
  before = before.replace(/\s+$/, "");
  after = after.replace(/^\s+/, "");
  return before && after ? `${before}\n\n${after}` : before || after;
}

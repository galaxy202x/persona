import type { Processor } from "unified";
import { splitCode } from "../../ui/markdown-syntax";

export function mergeBoldRuns(markdown: string): string {
  if (!markdown.includes("****")) return markdown;
  const output: string[] = [];
  let start = 0;
  let offset = 0;
  let inBold = false;
  const pending: number[] = [];
  for (const [index, part] of splitCode(markdown).entries()) {
    if (index % 2) {
      if (part.includes("\n")) {
        inBold = false;
        pending.length = 0;
      }
    } else {
      for (const match of part.matchAll(/\\[\\*]|\*+|[\r\n]/g)) {
        const token = match[0];
        const pos = offset + match.index;
        const prev = markdown[pos - 1];
        const next = markdown[pos + token.length];
        if (token === "\n" || token === "\r") {
          inBold = false;
          pending.length = 0;
        } else if (token === "**") {
          if (inBold && prev && /\S/.test(prev)) {
            for (const boundary of pending) {
              output.push(markdown.slice(start, boundary));
              start = boundary + 4;
            }
            pending.length = 0;
            inBold = false;
          } else if (next && /\S/.test(next)) {
            pending.length = 0;
            inBold = true;
          }
        } else if (token === "****" && inBold && prev && next && prev !== "*") {
          if (/\S/.test(prev) && /\S/.test(next) && !/\d\d/.test(prev + next)) pending.push(pos);
        }
      }
    }
    offset += part.length;
  }
  return output.join("") + markdown.slice(start);
}

interface DocNode {
  type: string;
  value?: string;
  children?: DocNode[];
  data?: unknown;
}

const tag = /^<(\/?)(strong|b|em|i|u|s|del)\s*>$/i;

function wrap(name: string, children: DocNode[]): DocNode {
  if (name === "u") return { type: "emphasis", data: { hName: "u" }, children };
  if (name === "strong" || name === "b") return { type: "strong", children };
  if (name === "em" || name === "i") return { type: "emphasis", children };
  return { type: "delete", children };
}

export function remarkDocFormatting(this: Processor) {
  const walk = (node: DocNode) => {
    if (!node.children) return;
    const out: DocNode[] = [];
    const stack: { name: string; index: number }[] = [];
    for (const child of node.children) {
      const html = child.type === "html" ? child.value : undefined;
      const match = html && tag.exec(html);
      if (match) {
        const name = match[2].toLowerCase();
        if (!match[1]) stack.push({ name, index: out.length });
        else if (stack.at(-1)?.name === name) {
          const open = stack.pop()!;
          const children = out.splice(open.index + 1);
          out[open.index] = wrap(name, children);
          continue;
        } else stack.length = 0;
      } else if (html && tag.test(html.split("\n", 1)[0].trim())) {
        const parsed: DocNode = this.parse(`x${html}`);
        const paragraph = parsed.children?.[0];
        const first = paragraph?.children?.[0];
        if (parsed.children?.length === 1 && paragraph?.type === "paragraph" && first?.type === "text") {
          first.value = first.value?.slice(1);
          walk(paragraph);
          out.push(paragraph);
          continue;
        }
      }
      walk(child);
      out.push(child);
    }
    node.children = out;
  };
  return walk;
}

// What a first screen needs to know of terminal escapes (lib/ansi.ts): whether a text has any, and the text without them,
// for an output that is shown before the file that draws its colours is in.

// OSC, then DCS, SOS, PM and APC (a title, a link and other payloads), each to its end or the end of the line. One kind
// after the other as lib/ansi.ts takes them out, so that one inside another leaves the same text.
const PAYLOADS = ["\x1b\\]", "\x9d", "\x1b[PX^_]", "[\x90\x98\x9e\x9f]"].map((start) => new RegExp(`${start}[^\n]*?(\x07|\x1b\\\\|\x9c|(?![^\n]))`, "g"));
// CSI (colours, the cursor), also one that is cut off; any other sequence; and the control characters but LF and TAB.
// eslint-disable-next-line no-control-regex
const REST = /(\x1b\[|\x9b)[0-?]*[ -/]*[@-~]?|\x1b[ -/]*[0-~]|[\0-\x08\v-\x1f\x7f-\x9f]/g;

/** Whether `text` has a terminal escape byte. */
export function hasAnsi(text: string): boolean {
  // eslint-disable-next-line no-control-regex
  return /[\x1b\x90\x98\x9b-\x9f]/.test(text);
}

/** `text` as it reads once its colours are drawn (the text of `parseAnsi`'s runs), without them. */
export function plainAnsi(text: string): string {
  return [...PAYLOADS, REST].reduce((plain, codes) => plain.replace(codes, ""), text.replace(/\r\n?/g, "\n"));
}

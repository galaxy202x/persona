import { copyText } from "./atoms";
import { markdownClipboardHtml } from "./clipboardMarkdownHtml";
import { copyRichClipboard } from "./richClipboard";

/** Keep the source for plain-text destinations. HTTP needs the markup synchronously when the source is already ready. */
export async function copyMarkdown(text: string | Promise<string>, quiet = false): Promise<boolean> {
  const clean = (value: string) => value.replace(/(?:\r?\n[ \t]*)+$/, "");
  const render = (value: string) => {
    const cleaned = clean(value);
    return { text: cleaned, html: markdownClipboardHtml(cleaned) };
  };
  try {
    return await copyRichClipboard(typeof text === "string" ? render(text) : text.then(render), quiet);
  } catch {
    return copyText(clean(typeof text === "string" ? text : await text));
  }
}

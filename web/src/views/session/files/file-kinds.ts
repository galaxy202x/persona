// What a file's name says it is: the one table behind FileGlyph (file-glyph.tsx), so a file has the same icon and color
// in a message's link, the files panel, a file card and a search result. It loads after the first screen.
import { extOf, IMAGE_EXTS } from "../../../lib/files";
import { DELIMITED_EXTS, WORKBOOK_EXTS } from "../../../lib/file-links";
import type { IconName } from "../../../ui/icons";

/** `color` only for what people look for among other files; without one the icon takes the color of its place. */
export interface FileKind {
  icon: IconName;
  color?: string;
}

/** A named color (`--hue-*`: kinds of things, never a state), with a tenth of ink so that it reads at 3:1 as an icon on
 *  the page's own grounds (theme-contrast.test.ts). Where those colors do not hold, an extension's content theme or a
 *  light export from a dark page, `--file-icon` gives the icon the color of the words instead. */
const hue = (name: string) => `var(--file-icon, color-mix(in srgb, var(--hue-${name}) 90%, var(--ink)))`;

const FILE: FileKind = { icon: "file" };
const KINDS: [FileKind, string[]][] = [
  [{ icon: "book", color: hue("red") }, ["pdf"]],
  // indigo, not blue: blue is Needs you's
  [{ icon: "file-text", color: hue("indigo") }, ["md", "markdown", "mdx", "mkd", "txt", "rst", "log", "rtf", "doc", "docx", "docm", "dot", "dotx", "odt", "pages", "wps", "wpd"]],
  [{ icon: "gallery-vertical-end", color: hue("orange") }, ["ppt", "pptx", "pptm", "pps", "ppsx", "potx", "odp"]],
  [{ icon: "sheet", color: hue("green") }, [...DELIMITED_EXTS, ...WORKBOOK_EXTS]],
  [{ icon: "image", color: hue("teal") }, IMAGE_EXTS],
  [{ icon: "video", color: hue("purple") }, ["mp4", "mov", "m4v", "webm", "mkv", "avi", "ogv", "wmv", "mpg", "mpeg"]],
  [{ icon: "audio-lines", color: hue("pink") }, ["mp3", "wav", "flac", "m4a", "m4b", "aac", "ogg", "oga", "opus", "caf", "aiff", "aif", "amr"]],
  [{ icon: "archive" }, ["zip", "gz", "tgz", "tar", "bz2", "tbz2", "tbz", "xz", "txz", "zst", "tzst", "7z", "rar", "jar", "whl", "dmg", "pkg", "msi", "iso", "deb", "rpm", "apk", "ipa"]],
  [{ icon: "type" }, ["woff", "woff2", "ttf", "otf"]],
  [{ icon: "globe" }, ["html", "htm", "xhtml"]],
  [{ icon: "terminal" }, ["sh", "bash", "zsh", "fish", "ksh"]],
  [{ icon: "braces" }, ["json", "jsonl", "jsonc", "json5", "ndjson", "geojson", "webmanifest", "yml", "yaml", "toml", "plist", "xml", "ini", "cfg", "conf", "properties", "env", "lock"]],
  [{ icon: "database" }, ["sql", "sqlite", "sqlite3", "db"]],
  // the extensions of the code viewer's languages (lib/files-syntax.ts BY_EXT) that no row above has, and a few more
  [{ icon: "file-code" }, [
    ...["swift", "go", "js", "mjs", "cjs", "jsx", "ts", "tsx", "mts", "cts", "rs", "c", "h", "cc", "cpp", "cxx", "hpp", "hh", "hxx", "m", "mm"],
    ...["java", "kt", "kts", "scala", "sc", "groovy", "gradle", "cs", "dart", "php", "css", "scss", "less", "sass", "proto", "py", "pyi", "rb"],
    ...["dockerfile", "mk", "cmake", "tf", "tfvars", "hcl", "r", "pl", "pm", "ex", "exs", "lua", "hs", "graphql", "gql", "vue", "svelte"],
    ...["storyboard", "xib", "xcscheme", "diff", "patch", "ipynb", "astro", "zig", "nim", "clj", "erl", "fs", "vb", "jl", "asm", "bat", "cmd", "ps1"],
    ...["mod", "sol", "nix", "csproj", "sln", "xcconfig", "pbxproj"],
  ]],
];
/** Every extension the table knows; the test holds them to the list the iPhone reads too. */
export const BY_EXT = new Map(KINDS.flatMap(([kind, exts]) => exts.map((ext) => [ext, kind] as const)));

/** The kind of a file by its name. A plain file is never wrong, so it is what an unknown extension gets, and `.key`, which
 *  is a Keynote deck or a private key. */
export function fileKind(name: string): FileKind {
  return BY_EXT.get(extOf(name)) ?? FILE;
}

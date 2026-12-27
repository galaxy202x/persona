import { describe, expect, it } from "vitest";
import { AUDIO_EXTS, VIDEO_EXTS } from "../../../lib/file-panels";
import { OFFICE_CONVERTED, OFFICE_RENDERED } from "../../../lib/file-links";
import { BY_EXT } from "../../../lib/files-syntax";
import { BY_EXT as KNOWN, fileKind } from "./file-kinds";
import shared from "../../../../../spec/fixtures/file-kinds/kinds.json";

// Every extension the table names, with its icon and color ("": the color of its place).
const TABLE: [icon: string, color: string, exts: string][] = [
  ["book", "red", "pdf"],
  ["file-text", "indigo", "md markdown mdx mkd txt rst log rtf doc docx docm dot dotx odt pages wps wpd"],
  ["gallery-vertical-end", "orange", "ppt pptx pptm pps ppsx potx odp"],
  ["sheet", "green", "csv tsv tab xlsx xlsm xlsb xls ods numbers"],
  ["image", "teal", "png jpg jpeg gif webp heic heif avif svg bmp tif tiff ico"],
  ["video", "purple", "mp4 mov m4v webm mkv avi ogv wmv mpg mpeg"],
  ["audio-lines", "pink", "mp3 wav flac m4a m4b aac ogg oga opus caf aiff aif amr"],
  ["archive", "", "zip gz tgz tar bz2 tbz2 tbz xz txz zst tzst 7z rar jar whl dmg pkg msi iso deb rpm apk ipa"],
  ["type", "", "woff woff2 ttf otf"],
  ["globe", "", "html htm xhtml"],
  ["terminal", "", "sh bash zsh fish ksh"],
  ["braces", "", "json jsonl jsonc json5 ndjson geojson webmanifest yml yaml toml plist xml ini cfg conf properties env lock"],
  ["database", "", "sql sqlite sqlite3 db"],
  ["file", "", "exe bin dll so dylib a o class wasm dat"],
  ["file-code", "", "py go ts tsx js jsx swift rs kt java c cpp css ipynb diff vue dockerfile bat ps1 mod sol nix csproj xcconfig"],
];

describe("fileKind", () => {
  it.each(TABLE)("%s %s: %s", (icon, color, exts) => {
    for (const ext of exts.split(" ")) for (const name of [`a.${ext}`, `/work/复习 资料.${ext.toUpperCase()}`]) {
      const kind = fileKind(name);
      expect([name, kind.icon, /--hue-([a-z]+)/.exec(kind.color ?? "")?.[1] ?? ""]).toEqual([name, icon, color]);
    }
  });

  // spec/fixtures/file-kinds: the iPhone reads the same list (apple/PersonaTests/FileGlyphTests.swift)
  it("has the shared list's kinds, extensions and colors", () => {
    const icons = shared.kinds.map(({ kind, color, extensions }) => {
      const kinds = new Set(extensions.map((ext) => fileKind(`a.${ext}`)));
      expect(kinds.size, kind).toBe(1);
      const [only] = kinds;
      expect(/--hue-([a-z]+)/.exec(only!.color ?? "")?.[1] ?? null, kind).toBe(color);
      return only!.icon;
    });
    expect(new Set([...icons, "file"]).size).toBe(shared.kinds.length + 1);
    expect([...KNOWN.keys()].sort()).toEqual(shared.kinds.flatMap(({ extensions }) => extensions).sort());
    for (const name of shared.other) expect(fileKind(name), name).toEqual({ icon: "file" });
  });

  it("gives a name it does not know the plain file, never code", () => {
    const names = ["Makefile", "LICENSE", ".env", ".gitignore", "", "book.epub", "invite.ics", "Dr. Smith notes", "Report v1.2", "app.log.1"];
    for (const name of names) expect(fileKind(name), name).toEqual({ icon: "file" });
  });

  it("does not take a private key for a Keynote deck", () => {
    expect(fileKind("server.key")).toEqual({ icon: "file" });
  });

  it("tells every colored kind apart by its shape too", () => {
    const colored = [...new Set(TABLE.flatMap(([, , exts]) => exts.split(" ")).map((ext) => fileKind(`a.${ext}`)))].filter((kind) => kind.color);
    expect(colored).toHaveLength(7);
    expect(new Set(colored.map((kind) => kind.icon)).size).toBe(7);
  });

  it("knows the viewer's documents, videos, sounds and languages by their extensions", () => {
    const icon = (ext: string) => fileKind(`a.${ext}`).icon;
    // `key` has a test of its own above: it may be a private key
    for (const ext of [...OFFICE_RENDERED, ...OFFICE_CONVERTED].filter((ext) => ext !== "key")) expect(["file-text", "gallery-vertical-end"], ext).toContain(icon(ext));
    for (const ext of VIDEO_EXTS) expect(icon(ext), ext).toBe("video");
    for (const ext of AUDIO_EXTS) expect(icon(ext), ext).toBe("audio-lines");
    expect(Object.keys(BY_EXT).filter((ext) => icon(ext) === "file")).toEqual([]);
  });
});

// @vitest-environment jsdom
import JSZip from "jszip";
import { describe, expect, it, vi } from "vitest";
import { prepareDocumentArchive, prepareWorkbookBytes, readDocumentZip } from "./document-archive";
import { DocumentPreviewLimit } from "./document-preview-limits";

function buildDocx(files: Record<string, string | Uint8Array>) {
  const zip = new JSZip();
  for (const [name, content] of Object.entries(files)) zip.file(name, content, { createFolders: false });
  return zip.generateAsync({ type: "arraybuffer", compression: "STORE" });
}

describe("document-archive OOXML relationships and budget validation", () => {
  it("skips malformed relationship Targets and case-insensitive External links without crashing preview", async () => {
    const bytes = await buildDocx({
      "[Content_Types].xml": "<Types/>",
      "_rels/.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
        <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
      </Relationships>`,
      "word/document.xml": `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><w:body><a:blip r:embed="rIdGood"/></w:body></w:document>`,
      "word/_rels/document.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
        <Relationship Id="rIdBroken" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/hyperlink" Target="http://[::1"/>
        <Relationship Id="rIdExtLower" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/styles" Target="http://[::1" TargetMode="external"/>
        <Relationship Id="rIdBadPct" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/missing%ZZ.png"/>
        <Relationship Id="rIdGood" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/ok.png"/>
      </Relationships>`,
      "word/media/ok.png": new Uint8Array([1, 2, 3, 4]),
    });

    const prepared = await prepareDocumentArchive(bytes, new AbortController().signal);
    const out = await JSZip.loadAsync(prepared);
    expect(out.file("word/document.xml")).not.toBeNull();
    expect(out.file("word/media/ok.png")).not.toBeNull();
  });

  it("resolves embedded media whose filename contains both a literal % and spaces", async () => {
    const payload = new Uint8Array([0x89, 0x50, 0x4e, 0x47]);
    const bytes = await buildDocx({
      "[Content_Types].xml": "<Types/>",
      "_rels/.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
        <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document.xml"/>
      </Relationships>`,
      "word/document.xml": `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main" xmlns:r="http://schemas.openxmlformats.org/officeDocument/2006/relationships"><w:body><a:blip r:embed="rIdPct"/></w:body></w:document>`,
      "word/_rels/document.xml.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
        <Relationship Id="rIdPct" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/image" Target="media/100% chart.png"/>
      </Relationships>`,
      "word/media/100% chart.png": payload,
    });

    const prepared = await prepareDocumentArchive(bytes, new AbortController().signal);
    const out = await JSZip.loadAsync(prepared);
    expect(await out.file("word/media/100% chart.png")?.async("uint8array")).toEqual(payload);
  });

  it("does not deduct decompression budget when a part fails local-header validation", async () => {
    const zip = new JSZip();
    zip.file("bad.txt", "12345678", { createFolders: false });
    zip.file("good.txt", "abcdefgh", { createFolders: false });
    const bytes = await zip.generateAsync({ type: "arraybuffer", compression: "STORE" });
    // Set the local-header encrypted flag (bit 0 at offset + 6) on the first entry ("bad.txt").
    const view = new DataView(bytes);
    view.setUint16(6, view.getUint16(6, true) | 1, true);

    const archive = await readDocumentZip(bytes, new AbortController().signal, {
      entries: 10,
      partBytes: 8,
      totalBytes: 8,
    });
    const onRejected = vi.fn();
    await archive.file("bad.txt")!.async("string").catch(onRejected);
    expect(onRejected).toHaveBeenCalledTimes(1);

    // The rejected entry must not have consumed the 8-byte total budget needed for good.txt.
    await expect(archive.file("good.txt")!.async("string")).resolves.toBe("abcdefgh");
  });

  it("does not deduct decompression budget when a stored entry has mismatched compSize and size", async () => {
    const stored = new JSZip();
    stored.file("mismatch.txt", "12345678", { createFolders: false, compression: "STORE" });
    stored.file("good.txt", "abcdefgh", { createFolders: false, compression: "STORE" });
    const storedBytes = await stored.generateAsync({ type: "arraybuffer" });
    // Shrink the first central-directory entry's compSize so stored compSize !== size.
    const raw = new Uint8Array(storedBytes);
    const sView = new DataView(storedBytes);
    for (let i = raw.length - 22; i >= 0; i--) {
      if (sView.getUint32(i, true) === 0x06054b50) {
        const cdOffset = sView.getUint32(i + 16, true);
        sView.setUint32(cdOffset + 20, 4, true);
        break;
      }
    }

    const storedArchive = await readDocumentZip(storedBytes, new AbortController().signal, {
      entries: 10,
      partBytes: 8,
      totalBytes: 8,
    });
    await expect(storedArchive.file("mismatch.txt")!.async("string")).rejects.toThrow(DocumentPreviewLimit);
    await expect(storedArchive.file("good.txt")!.async("string")).resolves.toBe("abcdefgh");
  });

  it("throws instead of downgrading to partial when a non-default officeDocument target fails", async () => {
    const bytes = await buildDocx({
      "[Content_Types].xml": "<Types/>",
      "_rels/.rels": `<Relationships xmlns="http://schemas.openxmlformats.org/package/2006/relationships">
        <Relationship Id="rId1" Type="http://schemas.openxmlformats.org/officeDocument/2006/relationships/officeDocument" Target="word/document2.xml"/>
      </Relationships>`,
      "word/document2.xml": `<w:document xmlns:w="http://schemas.openxmlformats.org/wordprocessingml/2006/main"><w:body/></w:document>`,
    });
    // Mark "word/document2.xml" local header as encrypted so archive.read throws DocumentPreviewLimit.
    const archive = await readDocumentZip(bytes, new AbortController().signal);
    const docEntry = archive.entries.find((e) => e.name === "word/document2.xml")!;
    const view = new DataView(bytes);
    view.setUint16(docEntry.offset + 6, view.getUint16(docEntry.offset + 6, true) | 1, true);

    const onPartial = vi.fn();
    await expect(prepareDocumentArchive(bytes, new AbortController().signal, onPartial)).rejects.toThrow(DocumentPreviewLimit);
    expect(onPartial).not.toHaveBeenCalled();
  });

  it("applies prepareIwaPart to uppercase .IWA parts in prepareWorkbookBytes", async () => {
    const may = Array.from(new TextEncoder().encode("May "));
    const frame = [0, 8, 0, 0, 11, 12, ...may, 13, 4];
    const zip = new JSZip();
    zip.file("Index/Document.IWA", Uint8Array.from(frame), { createFolders: false });
    const bytes = await zip.generateAsync({ type: "arraybuffer", compression: "STORE" });

    const prepared = await prepareWorkbookBytes(bytes, "numbers", new AbortController().signal, {
      partBytes: 20,
      totalBytes: 20,
    });
    const out = await (await JSZip.loadAsync(prepared)).file("Index/Document.IWA")!.async("uint8array");
    expect(out).toEqual(Uint8Array.of(0, 13, 0, 0, 11, 40, ...new TextEncoder().encode("May May May")));
    await expect(prepareWorkbookBytes(bytes, "numbers", new AbortController().signal, {
      partBytes: 5,
      totalBytes: 20,
    })).rejects.toThrow(DocumentPreviewLimit);
  });
});

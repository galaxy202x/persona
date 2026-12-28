import { existsSync, readFileSync } from "node:fs";
import { dirname, resolve } from "node:path";
import ts from "typescript";
import { describe, expect, it } from "vitest";
import { catalogFiles } from "../../../i18n-catalogs";

const root = resolve(import.meta.dirname, "../..");
const source = (path: string) => resolve(root, path);

function staticSources(entry: string): Set<string> {
  const seen = new Set<string>();
  const visit = (path: string) => {
    if (seen.has(path)) return;
    seen.add(path);
    const parsed = ts.createSourceFile(path, readFileSync(path, "utf8"), ts.ScriptTarget.Latest);
    for (const node of parsed.statements) {
      if (!ts.isImportDeclaration(node) && !ts.isExportDeclaration(node)) continue;
      if (ts.isImportDeclaration(node) ? node.importClause?.isTypeOnly : node.isTypeOnly) continue;
      if (!node.moduleSpecifier || !ts.isStringLiteral(node.moduleSpecifier)) continue;
      const spec = node.moduleSpecifier.text;
      if (!spec.startsWith(".")) continue;
      const target = resolve(dirname(path), spec);
      const resolved = [`${target}.ts`, `${target}.tsx`, resolve(target, "index.ts"), resolve(target, "index.tsx")].find(existsSync);
      if (resolved) visit(resolved);
    }
  };
  visit(source(entry));
  return seen;
}

describe("direction-summary lazy boundary", () => {
  it("keeps DirectionSummary off startup static imports and off static DirectionDetail imports", () => {
    const target = source("pages/direction-summary/DirectionSummary.tsx");
    expect(existsSync(target)).toBe(true);
    for (const entry of ["main.tsx", "App.tsx", "views/TodosLinkPages.tsx", "features/external-sources/DirectionDetail.tsx"]) {
      expect(staticSources(entry).has(target), entry).toBe(false);
    }
  });

  it("loads DirectionSummary lazily with listed: false and without idle prefetch", () => {
    const detailSource = readFileSync(source("features/external-sources/DirectionDetail.tsx"), "utf8");
    expect(detailSource).toMatch(/lazyPage\([\s\S]*?direction-summary\/DirectionSummary[\s\S]*?listed:\s*false/);
    expect(detailSource).not.toMatch(/direction-summary\/DirectionSummary[\s\S]{0,160}idle:\s*true/);
  });

  it("keeps direction-summary.json out of startup and early catalogs across en, zh-Hans, and ja", () => {
    const startupNamespaces = JSON.parse(readFileSync(source("i18n/startup-namespaces.json"), "utf8")) as string[];
    const earlyNamespaces = JSON.parse(readFileSync(source("i18n/early-namespaces.json"), "utf8")) as string[];
    expect(startupNamespaces.some((entry) => entry.includes("direction-summary"))).toBe(false);
    expect(earlyNamespaces.some((entry) => entry.includes("direction-summary"))).toBe(false);

    for (const lang of ["en", "zh-Hans", "ja"]) {
      const meta = source(`i18n/locales/${lang}/_meta.json`);
      const file = source(`i18n/locales/${lang}/direction-summary.json`);
      expect(existsSync(file), `${lang}/direction-summary.json`).toBe(true);
      expect(catalogFiles(meta, "client-startup"), `${lang} startup`).not.toContain(file);
      expect(catalogFiles(meta, "client-early"), `${lang} early`).not.toContain(file);
      expect(catalogFiles(meta, "client-rest"), `${lang} rest`).toContain(file);
    }
  });

  it("keeps identical logical keys and plural rules across en, zh-Hans, and ja catalogs", () => {
    const plural = /_(zero|one|two|few|many|other)$/;
    const load = (lang: string) =>
      JSON.parse(readFileSync(source(`i18n/locales/${lang}/direction-summary.json`), "utf8")) as Record<string, string>;
    const logical = (cat: Record<string, string>) => [...new Set(Object.keys(cat).map((k) => k.replace(plural, "")))].sort();

    const en = load("en");
    const zh = load("zh-Hans");
    const ja = load("ja");

    expect(logical(zh)).toEqual(logical(en));
    expect(logical(ja)).toEqual(logical(en));
    expect(Object.keys(zh).every((k) => !plural.test(k))).toBe(true);
    expect(Object.keys(ja).every((k) => !plural.test(k))).toBe(true);

    // English count strings provide both _one and _other forms.
    for (const base of ["running_more", "decision_pending_in_list", "decision_more"]) {
      expect(en[`${base}_one`], `${base}_one`).toContain("{count}");
      expect(en[`${base}_other`], `${base}_other`).toContain("{count}");
    }
    // Natural Chinese wording when no primary question is shown above the list count.
    expect(zh.decision_pending_in_list.startsWith("\u6709 {count}")).toBe(true);
    expect(zh.decision_pending_in_list.includes("\u53e6\u6709")).toBe(false);
  });
});

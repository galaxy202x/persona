// The hub's extension routes live under /api/v1/extensions/… with the keys extensions, extension and
// extension_name (docs/extensions/extensions.md "Naming and compatibility").

/** The routes' root under /api/v1. */
export function extRoot(): "/extensions" {
  return "/extensions";
}

/** Whether the hub has a capability under either name: extension_<name> (#1844), or plugin_<name> before it. */
export function hubHasExt(features: string[], name: string): boolean {
  return features.includes(`extension_${name}`) || features.includes(`plugin_${name}`);
}

/** The list the hub sent under `extensions`. */
export function listOf<T>(r: { extensions?: T[] } | null | undefined): T[] {
  return r?.extensions ?? [];
}

/** The extension's id an event or a place names. */
export function extIdOf(r: { extension?: unknown }): string {
  return typeof r.extension === "string" ? r.extension : "";
}

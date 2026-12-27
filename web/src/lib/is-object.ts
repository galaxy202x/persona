// Whether a value from outside is an object to read fields from. On its own because the first screen reads this alone:
// what else the extension views read by is in extension-ui-read.ts, which loads with them.
export const isObject = (v: unknown): v is Record<string, unknown> => typeof v === "object" && v !== null && !Array.isArray(v);

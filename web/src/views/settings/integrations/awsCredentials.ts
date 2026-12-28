// AWS credentials for the Cloud Hosts extension, read in the browser before they are saved.
//
// The extension takes only the text of an AWS shared credentials file (extensions/cloud-hosts/internal/core/creds.go
// ParseINI, internal/aws/aws.go parseProfiles) and drops what it cannot read without a word. So nothing is sent that
// `checkAwsIni` has not read the way the extension will: every account written, with every value whole.
//
// No result carries any of the text read: a problem is a code, with an account's or a line's number at most.

export type AwsField = "id" | "secret";

export type AwsProblem =
  // the two fields, and what is pasted into them
  | { code: "none" | "missing_id" | "missing_secret" | "id_format" | "secret_format" | "multiple" | "session" | "extra" }
  | { code: "id_in_secret" | "secret_in_id" }
  // the text of a credentials file
  | { code: "ini_none" }
  | { code: "ini_line"; line: number }
  | {
      code:
        | "ini_missing_id" | "ini_missing_secret" | "ini_missing_both" | "ini_missing_token"
        | "ini_quotes" | "ini_id_format" | "ini_secret_format" | "ini_token_format" | "ini_name" | "ini_duplicate";
      account: number;
    };

export interface AwsPair {
  id: string;
  secret: string;
}

/** What the dialog holds: the two fields, and the text of a credentials file, one of them in use. */
export interface AwsDraft extends AwsPair {
  file: string;
  useFile: boolean;
}
export type AwsDraftField = AwsField | "file";
export const EMPTY_AWS_DRAFT: AwsDraft = { id: "", secret: "", file: "", useFile: false };
export const awsDraftEmpty = (d: AwsDraft) => !(d.useFile ? d.file : d.id + d.secret).trim();

/** A long-term access key's id (AKIA), or a temporary one's (ASIA, which works only with its session token). */
const LONG_TERM_ID = /^AKIA[A-Z0-9]{16}$/;
const ANY_ID = /^A[KS]IA[A-Z0-9]{16}$/;
const TEMPORARY_ID = /^ASIA[A-Z0-9]{16}$/;
const SECRET = /^[A-Za-z0-9/+=]{40}$/;
const TOKEN = /^[A-Za-z0-9/+=_-]+$/;

const INVISIBLE = /[​-‍⁠﻿]/g;
const QUOTES = "\"'`“”‘’";

/** The text with one kind of line break, and without byte order marks and zero-width characters. */
export const cleanAwsText = (raw: string) => raw.replace(INVISIBLE, "").replace(/\r\n?/g, "\n");

export const awsIni = ({ id, secret }: AwsPair) => `[default]\naws_access_key_id = ${id}\naws_secret_access_key = ${secret}`;

// ── the extension's reading ─────────────────────────────

// Go's unicode.IsSpace, which strings.TrimSpace trims by: not String.trim's set (U+0085 is in it, U+FEFF is not).
const GO_SPACE = "\\t\\n\\v\\f\\r \\u0085\\u00a0\\u1680\\u2000-\\u200a\\u2028\\u2029\\u202f\\u205f\\u3000";
const GO_TRIM = new RegExp(`^[${GO_SPACE}]+|[${GO_SPACE}]+$`, "g");
const goTrim = (s: string) => s.replace(GO_TRIM, "");

/** `[name]`, alone on its line or before a comment: its name as written, else null. */
function headerOf(line: string): string | null {
  const end = line.indexOf("]");
  if (line[0] !== "[" || end <= 0) return null;
  const rest = goTrim(line.slice(end + 1));
  return rest === "" || rest[0] === "#" || rest[0] === ";" ? goTrim(line.slice(1, end)) : null;
}

const sectionOf = (name: string) => goTrim(name.toLowerCase().replace(/^profile /, "")) || "default";

/** core.ParseINI, rule for rule. */
function parseIni(text: string): Map<string, Map<string, string>> {
  const out = new Map<string, Map<string, string>>();
  const spelled = new Map<string, string>();
  let section = "default";
  let skip = false;
  for (const raw of text.split(/[\n\r]+/)) {
    const line = goTrim(raw);
    if (!line || line[0] === "#" || line[0] === ";") continue;
    const name = headerOf(line);
    if (name !== null) {
      section = sectionOf(name);
      const first = spelled.get(section);
      skip = first !== undefined && first !== name && name !== "";
      if (first === undefined && name) spelled.set(section, name);
      continue;
    }
    const eq = line.indexOf("=");
    if (eq < 0 || skip) continue;
    if (!out.has(section)) out.set(section, new Map());
    out.get(section)!.set(goTrim(line.slice(0, eq)).toLowerCase(), goTrim(line.slice(eq + 1)));
  }
  return out;
}

export interface AwsProfile extends AwsPair {
  name: string;
  token: string;
}

/** aws.parseProfiles: the accounts the extension will have. One without both keys is dropped there, silently. */
export function awsProfiles(text: string): AwsProfile[] {
  const out: AwsProfile[] = [];
  for (const [name, keys] of parseIni(text)) {
    const id = keys.get("aws_access_key_id") ?? "";
    const secret = keys.get("aws_secret_access_key") ?? "";
    if (id && secret && /^[A-Za-z0-9._-]{1,40}$/.test(name)) out.push({ name, id, secret, token: keys.get("aws_session_token") ?? "" });
  }
  return out.sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
}

const quoted = (value: string) => !!value && (QUOTES.includes(value[0]) || QUOTES.includes(value[value.length - 1]));

/**
 * What keeps `text` (from `cleanAwsText`) from being saved, else null: the extension must read every account written in
 * it, each with both keys whole. Accounts and lines are numbered from 1, in the order written.
 */
export function checkAwsIni(text: string): AwsProblem | null {
  const accounts: { name: string; keys: Map<string, string> }[] = [];
  const seen = new Set<string>();
  let current: (typeof accounts)[number] | undefined;
  const lines = text.split("\n");
  for (let i = 0; i < lines.length; i++) {
    const line = goTrim(lines[i]);
    if (!line || line[0] === "#" || line[0] === ";") continue;
    const header = headerOf(line);
    if (header !== null) {
      const name = sectionOf(header);
      accounts.push((current = { name, keys: new Map() }));
      // the extension merges a repeated account or skips it, by its spelling: either way one of the two is lost
      if (seen.has(name)) return { code: "ini_duplicate", account: accounts.length };
      seen.add(name);
      continue;
    }
    // A key's name is short and plain: `export X=`, a flattened `[default]x =`, and the rest of a session token broken
    // over two lines (its padding is an '=') are not one.
    const assignment = /^([A-Za-z0-9_.-]{1,40})\s*=(.*)$/.exec(line);
    if (!assignment) return { code: "ini_line", line: i + 1 };
    if (!current) {
      accounts.push((current = { name: "default", keys: new Map() }));
      seen.add("default");
    }
    const key = assignment[1].toLowerCase();
    if (current.keys.has(key) && key.startsWith("aws_")) return { code: "ini_duplicate", account: accounts.length };
    current.keys.set(key, goTrim(assignment[2]));
  }
  if (!accounts.length) return { code: "ini_none" };
  for (const [i, { name, keys }] of accounts.entries()) {
    const account = i + 1;
    const id = keys.get("aws_access_key_id") ?? "";
    const secret = keys.get("aws_secret_access_key") ?? "";
    const token = keys.get("aws_session_token") ?? "";
    if (!id && !secret) return { code: "ini_missing_both", account };
    if (!id) return { code: "ini_missing_id", account };
    if (!secret) return { code: "ini_missing_secret", account };
    if ([id, secret, token].some(quoted)) return { code: "ini_quotes", account };
    if (!ANY_ID.test(id)) return { code: "ini_id_format", account };
    if (!SECRET.test(secret)) return { code: "ini_secret_format", account };
    if (TEMPORARY_ID.test(id) && !token) return { code: "ini_missing_token", account };
    if (token && !TOKEN.test(token)) return { code: "ini_token_format", account };
    if (!/^[a-z0-9._-]{1,40}$/.test(name)) return { code: "ini_name", account };
  }
  // The last word is the extension's own reading.
  const read = new Map(awsProfiles(text).map((p) => [p.name, p]));
  const lost = accounts.findIndex(({ name, keys }) => {
    const p = read.get(name);
    return !p || p.id !== keys.get("aws_access_key_id") || p.secret !== keys.get("aws_secret_access_key") || p.token !== (keys.get("aws_session_token") ?? "");
  });
  return lost < 0 ? null : { code: "ini_missing_both", account: lost + 1 };
}

// ── the two fields ──────────────────────────────────────

/** What the two fields hold, as the text to save, or what is wrong and in which field. */
export function awsFromFields(rawId: string, rawSecret: string): { ok: true; value: string } | { ok: false; field: AwsField; problem: AwsProblem } {
  const id = cleanAwsText(rawId).trim();
  const secret = cleanAwsText(rawSecret).trim();
  if (!id) return { ok: false, field: "id", problem: { code: "missing_id" } };
  if (TEMPORARY_ID.test(id)) return { ok: false, field: "id", problem: { code: "session" } };
  if (!LONG_TERM_ID.test(id)) return { ok: false, field: "id", problem: { code: "id_format" } };
  if (!secret) return { ok: false, field: "secret", problem: { code: "missing_secret" } };
  if (!SECRET.test(secret)) return { ok: false, field: "secret", problem: { code: "secret_format" } };
  const value = awsIni({ id, secret });
  const problem = checkAwsIni(value);
  return problem ? { ok: false, field: "id", problem } : { ok: true, value };
}

/** The draft as the text to save, or what is wrong and in which field. */
export function awsFromDraft(d: AwsDraft): { ok: true; value: string } | { ok: false; field: AwsDraftField; problem: AwsProblem } {
  if (!d.useFile) return awsFromFields(d.id, d.secret);
  const text = cleanAwsText(d.file);
  const problem = checkAwsIni(text);
  return problem ? { ok: false, field: "file", problem } : { ok: true, value: text.trim() };
}

/** Pasted whole: both keys, or what is wrong, with the one key that was there alone. */
export type AwsPaste = { ok: true; pair: AwsPair } | { ok: false; problem: AwsProblem; only?: Partial<AwsPair> };

const fail = (code: "none" | "missing_id" | "missing_secret" | "id_format" | "secret_format" | "multiple" | "session" | "extra", only?: Partial<AwsPair>): AwsPaste =>
  ({ ok: false, problem: { code }, only });

/** One key id and one secret, each whole, or why not. */
function pairOf(id: string, secret: string): AwsPaste {
  if (TEMPORARY_ID.test(id)) return fail("session");
  if (id && !LONG_TERM_ID.test(id)) return fail("id_format");
  if (secret && !SECRET.test(secret)) return fail("secret_format");
  if (!id && !secret) return fail("none");
  if (!id) return fail("missing_id", { secret });
  if (!secret) return fail("missing_secret", { id });
  return { ok: true, pair: { id, secret } };
}

const AWS_NAME = "aws_access_key_id|aws_secret_access_key|aws_session_token|aws_security_token";
const HAS_AWS_NAME = new RegExp(`(?:${AWS_NAME})\\s*=`, "i");
// Where an account's header or a setting starts, wherever in the line: a paste that lost its line breaks has them all in
// one, a value run into the next name.
const BOUNDARY = new RegExp(`\\[([^\\[\\]]*)\\]|(?:(?:export|set)\\s+|\\$env:)?(${AWS_NAME}|aws_default_region|aws_region|region|output)\\s*=`, "gi");

/** A value without what a shell line leaves after it, and without its quotes. */
function bare(value: string): string {
  const v = value.trim().replace(/[\s,;&\\]+$/, "");
  const inner = v.length > 1 && QUOTES.includes(v[0]) && QUOTES.includes(v[v.length - 1]) ? v.slice(1, -1).trim() : v;
  return inner;
}

/** `name = value` settings: INI, `export` lines or a .env file, with or without its line breaks. */
function readSettings(text: string): AwsPaste {
  const headers = new Set<string>();
  const ids: { value: string; section: string }[] = [];
  const secrets: { value: string; section: string }[] = [];
  let section = "default";
  let token = false;
  let extra = false;
  for (const raw of text.split("\n")) {
    const line = raw.trim();
    if (!line || line[0] === "#" || line[0] === ";") continue;
    // another setting of the account (role_arn = …), which is not one of the keys
    if (/^[\w.-]+\s*=/.test(line) && !HAS_AWS_NAME.test(line)) continue;
    const marks = [...line.matchAll(BOUNDARY)];
    if (line.slice(0, marks[0]?.index ?? line.length).trim()) extra = true;
    marks.forEach((mark, i) => {
      const value = bare(line.slice(mark.index + mark[0].length, marks[i + 1]?.index ?? line.length));
      const name = mark[2]?.toLowerCase();
      if (name === undefined) {
        section = sectionOf(goTrim(mark[1]));
        headers.add(section);
        if (value && !/^[#;]/.test(value)) extra = true;
      } else if (name === "aws_access_key_id") ids.push({ value, section });
      else if (name === "aws_secret_access_key") secrets.push({ value, section });
      else if (name === "aws_session_token" || name === "aws_security_token") token ||= !!value;
    });
  }
  if (headers.size > 1 || ids.length > 1 || secrets.length > 1) return fail("multiple");
  if (token) return fail("session");
  if (extra) return fail("extra");
  if (ids[0] && secrets[0] && ids[0].section !== secrets[0].section) return fail("multiple");
  return pairOf(ids[0]?.value ?? "", secrets[0]?.value ?? "");
}

const TITLES = /secret\s+access\s+key|access\s+key(?:\s+id)?|aws_secret_access_key|aws_access_key_id/gi;
const SEPARATORS = /[\s,;:|"'`“”‘’，：；]+/;
/** Two bare lines run together, in either order: a key id always has 20 characters and a secret 40. */
function runTogether(text: string): string[] | null {
  const idFirst = /^(A[KS]IA[A-Z0-9]{16})([A-Za-z0-9/+=]{40})$/.exec(text);
  const idLast = /^([A-Za-z0-9/+=]{40})(A[KS]IA[A-Z0-9]{16})$/.exec(text);
  return idFirst && idLast ? null : (idFirst ?? idLast)?.slice(1) ?? null;
}

/** The console's CSV (also from a spreadsheet, or without its line breaks), or two bare values. */
function readValues(text: string): AwsPaste {
  const parts = text.replace(TITLES, " ").split(SEPARATORS).filter(Boolean)
    .flatMap((part) => runTogether(part) ?? [part]);
  const ids = parts.filter((p) => ANY_ID.test(p));
  const secrets = parts.filter((p) => SECRET.test(p));
  const rest = parts.filter((p) => !ANY_ID.test(p) && !SECRET.test(p));
  if (ids.length > 1 || secrets.length > 1) return fail("multiple");
  if (ids[0] && TEMPORARY_ID.test(ids[0])) return fail("session");
  if (rest.length === 1 && !ids.length && /^A[KS]IA/i.test(rest[0])) return fail("id_format");
  if (rest.length === 1 && ids.length && !secrets.length) return fail("secret_format");
  if (rest.length) return fail(ids.length || secrets.length ? "extra" : "none");
  return pairOf(ids[0] ?? "", secrets[0] ?? "");
}

/** Both keys out of a whole text, when there is exactly one of each; never a guess. */
export function readAwsPaste(raw: string): AwsPaste {
  const text = cleanAwsText(raw);
  return HAS_AWS_NAME.test(text) ? readSettings(text) : readValues(text);
}

/**
 * What to do with `raw` put into `field` at once: null leaves it to the field (a plain value), else the fields to fill
 * or the problem to say. A key alone in its own field, still in quotes or after its name, fills that field.
 */
export function placeAwsPaste(field: AwsField, raw: string): { fill: Partial<AwsPair> } | { problem: AwsProblem } | null {
  const text = cleanAwsText(raw).trim();
  if (!text) return null;
  if (!HAS_AWS_NAME.test(text) && !SEPARATORS.test(text) && !/[[\]]/.test(text) && !runTogether(text)) {
    // The id's field shows what it holds: a secret stays out of it.
    if (field === "id" && SECRET.test(text)) return { problem: { code: "secret_in_id" } };
    if (field === "secret" && ANY_ID.test(text)) return { problem: { code: "id_in_secret" } };
    return null;
  }
  const read = readAwsPaste(raw);
  if (read.ok) return { fill: read.pair };
  return read.only?.[field] ? { fill: { [field]: read.only[field] } } : { problem: read.problem };
}

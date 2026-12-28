// @vitest-environment jsdom
// Cloud Hosts' AWS access key: two fields that take a whole CSV, credentials file or pair of values, and the text of a
// credentials file for several accounts. The extension drops what it cannot read without a word, so each form people
// paste is either sent as text it reads (the PUT's body is what these tests hold) or refused here, with no request.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { t } from "../../i18n";
import { setPairedToken } from "../../lib/api";
import type { ExtensionSecret } from "../../lib/extensions";
import { applyCompleteSessions } from "../../lib/store";
import {
  FILES, FILES_REFUSED, ID, ID_2, ONLY_ID, ONLY_SECRET, REFUSED, SAVED, SECRET, SECRET_2, SPLIT, TEMPORARY_ID, TOKEN,
} from "../../test/aws-credential-cases";
import { awsProfiles, cleanAwsText, type AwsField, type AwsProblem } from "./integrations/awsCredentials";
import { SecretDialog } from "./integrations/ExtensionConfiguration";

vi.mock("../../ui/atoms", async (original) => ({
  ...(await original<typeof import("../../ui/atoms")>()),
  toast: vi.fn(),
}));

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

const SEED_SESSION = { machine_id: "hub", session_id: "seed-1", status: "idle", updated_at: "2026-01-01T00:00:00Z" } as never;
const DESCRIPTION = "The text of an AWS credentials file.";
const aws = (more: Partial<ExtensionSecret> = {}): ExtensionSecret => ({ name: "aws_credentials", title: "AWS credentials", description: DESCRIPTION, set: false, ...more });
const key = (code: string) => `settings-extensions.aws_${code}` as Parameters<typeof t>[0];

let host: HTMLDivElement;
let root: Root;
let requests: { method: string; url: string; body: unknown }[];
let answer: { status: number; body: unknown };
const onClose = vi.fn();
const mutate = vi.fn(async (_kind: string, op: (client?: undefined) => Promise<unknown>) => op(undefined));

async function open(secret = aws(), extension = "cloud-hosts") {
  await act(async () => root.render(<SecretDialog key={Math.random()} extension={extension} secret={secret} onClose={onClose} mutate={mutate as never} />));
}
const dialog = () => document.body.querySelector<HTMLElement>('[role="dialog"]')!;
const field = (name: AwsField) => {
  const title = t(key(`${name}_label`));
  const label = [...dialog().querySelectorAll("label")].find((l) => l.textContent === title);
  return label?.control as HTMLInputElement;
};
const button = (label: string) => [...dialog().querySelectorAll("button")].find((b) => b.textContent?.trim() === label || b.getAttribute("aria-label") === label)!;
const alertText = () => dialog().querySelector('[role="alert"]')?.textContent ?? null;
const said = (p: AwsProblem) => t(key(p.code), {
  ...("line" in p ? { line: p.line } : {}), ...("account" in p ? { account: p.account } : {}), ini: t(key("use_ini")), fields: t(key("use_fields")),
} as never);
const notSaved = (p: AwsProblem) => t("settings-extensions.not_saved", { error: said(p) });

function type(target: HTMLInputElement | HTMLTextAreaElement, next: string) {
  const proto = target instanceof HTMLTextAreaElement ? HTMLTextAreaElement.prototype : HTMLInputElement.prototype;
  act(() => {
    Object.getOwnPropertyDescriptor(proto, "value")!.set!.call(target, next);
    target.dispatchEvent(new Event("input", { bubbles: true }));
  });
}
/** A paste as browsers do it: unless the page handles it, a one-line field gets the text without its line breaks. */
function paste(target: HTMLInputElement | HTMLTextAreaElement, text: string) {
  const event = new Event("paste", { bubbles: true, cancelable: true });
  Object.defineProperty(event, "clipboardData", { value: { types: ["text/plain"], getData: () => text } });
  let left = true;
  act(() => void (left = target.dispatchEvent(event)));
  if (left) type(target, target.value + (target instanceof HTMLTextAreaElement ? text.replace(/\r\n?/g, "\n") : text.replace(/[\r\n]+/g, "")));
}
async function save() {
  await act(async () => button(t("common.save")).click());
}
const useFile = () => act(() => button(t(key("use_ini"))).click());
const fileBox = () => dialog().querySelector<HTMLTextAreaElement>('textarea[aria-label="AWS credentials"]')!;
const plainInput = () => dialog().querySelector<HTMLInputElement>('input[aria-label="AWS credentials"]')!;

/** Nothing typed or pasted is on the page outside the fields, what is said about it included. */
function expectNoKeyInText() {
  const page = document.body.cloneNode(true) as HTMLElement;
  page.querySelectorAll("textarea").forEach((box) => box.remove());
  for (const part of [SECRET, SECRET_2, SECRET.slice(0, 30), TOKEN, ID, ID_2, TEMPORARY_ID]) expect(page.textContent).not.toContain(part);
}

beforeEach(() => {
  requests = [];
  answer = { status: 200, body: { id: "cloud-hosts" } };
  onClose.mockClear();
  mutate.mockClear();
  setPairedToken("");
  applyCompleteSessions([SEED_SESSION], [], { features: ["extensions"] });
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    requests.push({ method: init?.method ?? "GET", url: String(input), body: init?.body ? JSON.parse(String(init.body)) : undefined });
    return {
      ok: answer.status < 300, status: answer.status, text: async () => JSON.stringify(answer.body),
      headers: new Headers({ "Content-Type": "application/json" }),
    };
  }));
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
});

describe("the two fields of an AWS access key", () => {
  it("shows the key id, hides the secret, and sends both as the default account", async () => {
    await open();
    expect(field("id").type).toBe("text");
    expect(field("secret").type).toBe("password");
    expect(button(t("common.save")).disabled).toBe(true);
    expect(dialog().textContent).not.toContain(DESCRIPTION);

    type(field("id"), ` ${ID} `);
    type(field("secret"), `${SECRET}\ufeff`);
    act(() => button(t("settings-extensions.secret_show")).click());
    expect(field("secret").type).toBe("text");
    act(() => button(t("settings-extensions.secret_hide")).click());
    expect(field("secret").type).toBe("password");

    await save();
    expect(requests).toEqual([{ method: "PUT", url: expect.stringMatching(/\/(extensions|plugins)\/cloud-hosts\/-\/secrets\/aws_credentials\?/), body: { value: SAVED } }]);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  describe.each(["id", "secret"] as const)("pasted into the %s field", (into) => {
    it.each(Object.entries(SPLIT))("splits %s and sends the account", async (_name, text) => {
      await open();
      type(field("id"), "stale");
      type(field("secret"), "stale");
      paste(field(into), text);
      expect([field("id").value, field("secret").value]).toEqual([ID, SECRET]);
      expect(field("secret").type).toBe("password");
      expect(alertText()).toBeNull();
      expect(dialog().querySelector('[role="status"]')?.textContent).toBe(t(key("split")));
      await save();
      expect(requests.map((r) => r.body)).toEqual([{ value: SAVED }]);
    });

    it.each(Object.entries(SPLIT))("splits %s that a phone keyboard puts in without its line breaks", async (_name, text) => {
      await open();
      type(field(into), text.replace(/[\r\n]+/g, ""));
      await save();
      // a comment's line runs into the account without its line break: said, not guessed
      if (text.includes("#")) expect(requests).toEqual([]);
      else expect(requests.map((r) => r.body)).toEqual([{ value: SAVED }]);
    });

    it.each(Object.entries(REFUSED))("refuses %s and sends nothing", async (_name, { text, code }) => {
      await open();
      paste(field(into), text);
      expect([field("id").value, field("secret").value]).toEqual(["", ""]);
      expect(alertText()).toBe(said({ code } as AwsProblem));
      expect(field(into).getAttribute("aria-invalid")).toBe("true");
      expect(document.activeElement).toBe(field(into));
      expectNoKeyInText();
      expect(button(t("common.save")).disabled).toBe(true);
      await save();
      expect(requests).toEqual([]);
    });
  });

  it.each(Object.entries({ "alone": ID, ...ONLY_ID }))("names the missing secret when only a key id is there: %s", async (_name, text) => {
    await open();
    paste(field("id"), text);
    expect(field("id").value).toBe(ID);
    await save();
    expect(requests).toEqual([]);
    expect(alertText()).toBe(notSaved({ code: "missing_secret" }));
    expect(field("secret").getAttribute("aria-invalid")).toBe("true");
    expect(document.activeElement).toBe(field("secret"));

    await open();
    paste(field("secret"), text);
    expect(field("secret").value).toBe("");
    expect(alertText()).toBe(said({ code: text === ID ? "id_in_secret" : "missing_secret" }));
    expect(requests).toEqual([]);
  });

  it.each(Object.entries({ "alone": SECRET, ...ONLY_SECRET }))("names the missing key id when only a secret is there: %s", async (_name, text) => {
    await open();
    paste(field("secret"), text);
    expect(field("secret").value).toBe(SECRET);
    await save();
    expect(requests).toEqual([]);
    expect(alertText()).toBe(notSaved({ code: "missing_id" }));
    expect(document.activeElement).toBe(field("id"));

    // never into the field that shows what it holds
    await open();
    paste(field("id"), text);
    expect(field("id").value).toBe("");
    expect(alertText()).toBe(said({ code: text === SECRET ? "secret_in_id" : "missing_id" }));
    expect(requests).toEqual([]);
  });

  it.each([
    ["a key id cut short", ID.slice(0, 15), SECRET, "id_format"],
    ["a key id in small letters", ID.toLowerCase(), SECRET, "id_format"],
    ["a temporary key", TEMPORARY_ID, SECRET, "session"],
    ["a secret cut short", ID, SECRET.slice(0, 39), "secret_format"],
    ["a secret with a character too many", ID, `${SECRET}a`, "secret_format"],
    ["a secret with a symbol it cannot have", ID, `${SECRET.slice(0, 39)}-`, "secret_format"],
  ] as const)("refuses %s and sends nothing", async (_name, id, secret, code) => {
    await open();
    type(field("id"), id);
    type(field("secret"), secret);
    await save();
    expect(requests).toEqual([]);
    expect(alertText()).toBe(notSaved({ code }));
    expectNoKeyInText();
  });

  it("keeps what was typed when the server refuses it, and says why", async () => {
    await open();
    paste(field("id"), `${ID}\n${SECRET}`);
    answer = { status: 400, body: { code: "check_failed", error: "The account was refused" } };
    await save();
    expect(alertText()).toBe(t("settings-extensions.not_saved", { error: "The account was refused" }));
    expect([field("id").value, field("secret").value]).toEqual([ID, SECRET]);
    expect(onClose).not.toHaveBeenCalled();
    answer = { status: 200, body: { id: "cloud-hosts" } };
    await save();
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("writes no key to the console or to storage", async () => {
    const spies = (["log", "info", "warn", "error", "debug"] as const).map((m) => vi.spyOn(console, m));
    await open();
    paste(field("id"), REFUSED["a CSV with two rows"].text);
    paste(field("id"), SPLIT["a CSV"]);
    await save();
    const written = JSON.stringify([spies.map((s) => s.mock.calls), Object.entries(localStorage), Object.entries(sessionStorage)]);
    for (const part of [ID, SECRET, ID_2, SECRET_2]) expect(written).not.toContain(part);
    spies.forEach((s) => s.mockRestore());
  });
});

describe("the text of an AWS credentials file", () => {
  it.each(Object.entries(FILES))("sends %s as it is", async (_name, { text, accounts }) => {
    await open();
    useFile();
    expect(dialog().textContent).toContain(DESCRIPTION);
    paste(fileBox(), `\ufeff\r\n${text.replaceAll("\n", "\r\n")}\r\n`);
    await save();
    expect(requests.map((r) => r.body)).toEqual([{ value: text }]);
    expect(awsProfiles(text).map((p) => p.name)).toEqual(accounts);
  });

  it.each(Object.entries(FILES_REFUSED))("refuses %s and sends nothing", async (_name, { text, problem }) => {
    await open();
    useFile();
    paste(fileBox(), text);
    await save();
    expect(requests).toEqual([]);
    expect(alertText()).toBe(notSaved(problem));
    expect(document.activeElement).toBe(fileBox());
    expectNoKeyInText();
  });

  it("is hidden until shown, and leaves for the two fields without what was typed being sent", async () => {
    await open();
    type(field("id"), ID);
    useFile();
    expect(field("id")).toBeUndefined();
    expect(fileBox().className).toContain("[-webkit-text-security:disc]");
    act(() => button(t("settings-extensions.secret_show")).click());
    expect(fileBox().className).not.toContain("[-webkit-text-security:disc]");
    type(fileBox(), "[default]");
    await save();
    expect(alertText()).toBe(notSaved({ code: "ini_missing_both", account: 1 }));
    act(() => button(t(key("use_fields"))).click());
    expect(alertText()).toBeNull();
    expect(field("id").value).toBe(ID);
    expect(requests).toEqual([]);
  });
});

describe("what stays as it was", () => {
  it("clears the saved key", async () => {
    await open(aws({ set: true }));
    expect(field("secret").placeholder).toBe(t("settings-extensions.secret_replace_placeholder"));
    act(() => button(t("settings-extensions.clear")).click());
    await act(async () => button(t("settings-extensions.confirm_clear")).click());
    expect(requests.map((r) => r.method)).toEqual(["DELETE"]);
  });

  it("saves a reference as it is", async () => {
    applyCompleteSessions([SEED_SESSION], [], { features: ["extensions", "extension_secret_references"] });
    await open(aws({ set: true, reference: { provider: "onepassword", provider_name: "1Password", reference: "op://Infra/AWS/old", title: "AWS" } } as never));
    expect(field("id")).toBeUndefined();
    type(plainInput(), "op://Infra/AWS/new");
    await save();
    expect(requests.map((r) => r.body)).toEqual([{ reference: "op://Infra/AWS/new" }]);

    await open(aws({ set: true, reference: { provider: "onepassword", provider_name: "1Password", reference: "op://Infra/AWS/old", title: "AWS" } } as never));
    act(() => dialog().querySelector<HTMLElement>('[role="switch"]')!.click());
    expect([field("id").value, field("secret").value]).toEqual(["", ""]);
  });

  it.each([
    ["another secret of the extension", "cloud-hosts", aws({ name: "oci_config" })],
    ["another extension's secret of the same name", "other-cloud", aws()],
  ])("sends %s as it was typed", async (_name, extension, secret) => {
    await open(secret, extension);
    expect(field("id")).toBeUndefined();
    expect(button(t(key("use_ini")))).toBeUndefined();
    type(plainInput(), ` ${ID},${SECRET} `);
    await save();
    expect(requests.map((r) => r.body)).toEqual([{ value: `${ID},${SECRET}` }]);
  });
});

it("reads accounts as the extension does", () => {
  const read = (text: string) => awsProfiles(cleanAwsText(text)).map((p) => [p.name, p.id, p.secret]);
  expect(read(SAVED)).toEqual([["default", ID, SECRET]]);
  // what the page used to send: nothing the extension could read
  for (const text of [`${ID}\n${SECRET}`, `${ID} ${SECRET}`, ID, SECRET, SAVED.replaceAll("\n", ""), SAVED.replaceAll("\n", " "), `export AWS_ACCESS_KEY_ID=${ID}\nexport AWS_SECRET_ACCESS_KEY=${SECRET}`]) {
    expect(read(text)).toEqual([]);
  }
});

// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.hoisted(() => {
  globalThis.ResizeObserver ??= class { observe() {} unobserve() {} disconnect() {} } as unknown as typeof ResizeObserver;
  window.matchMedia ??= ((media: string) => ({ matches: false, media, addEventListener() {}, removeEventListener() {} })) as typeof window.matchMedia;
});

const toasts = vi.hoisted(() => [] as string[]);
vi.mock("../../../ui/atoms", async (orig) => ({
  ...(await orig<typeof import("../../../ui/atoms")>()),
  toast: (msg: string) => void toasts.push(msg),
}));

import { t } from "../../../i18n";
import type { GitHubAuth, GitHubInboxOptions, HubConnector, LarkCLIInboxOptions } from "../../../lib/connectors";
import type { ScopedAssistantClient } from "../../../lib/scoped-assistant-api";
import { GitHubInbox, GitHubSections, LarkCLIDocuments, LarkCLITriage } from "./ConnectorControls";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;

const flush = async () => {
  for (let i = 0; i < 12; i++) await act(async () => { await Promise.resolve(); });
};
const setter = Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!;
const areaSetter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;

const makeClient = (managerId: string, handler: (method: string, path: string, body?: unknown) => Promise<unknown>) =>
  ({
    managerId,
    key: `asst:${managerId}`,
    read: (path: string) => handler("GET", path),
    request: (path: string, mutation?: { method: string; json?: unknown }) => handler(mutation?.method ?? "GET", path, mutation?.json),
  }) as unknown as ScopedAssistantClient;

const ghConnector = (overrides: Partial<HubConnector> = {}): HubConnector => ({
  id: "github",
  name: "GitHub",
  kind: "github",
  status: "connected",
  enabled: true,
  ...overrides,
} as HubConnector);

const ghAuth = (machineId: string, machineName: string): GitHubAuth => ({
  source: "machine",
  machine: machineId,
  machines: [{ id: machineId, name: machineName, online: true, logged_in: true, scopes: ["repo"] }],
  missing: [],
} as unknown as GitHubAuth);

beforeEach(() => {
  toasts.length = 0;
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  document.body.innerHTML = "";
});

describe("ConnectorControls scope and mutation fencing", () => {
  it("drops stale GitHubSections loadAuth and choose settlements across assistant switches and blocks duplicate clicks", async () => {
    let resolveAuthA!: (v: unknown) => void;
    let resolveChooseA!: (v: unknown) => void;
    let chooseCallsA = 0;
    const reload = vi.fn(() => Promise.resolve());

    const clientA = makeClient("asst-a", (method, path) => {
      if (method === "GET" && path.includes("/github/auth")) {
        return new Promise((r) => { resolveAuthA = r; });
      }
      if (method === "PUT" && path.includes("/github/auth")) {
        chooseCallsA++;
        return new Promise((r) => { resolveChooseA = r; });
      }
      return Promise.resolve({});
    });
    const clientB = makeClient("asst-b", (method, path) => {
      if (method === "GET" && path.includes("/github/auth")) {
        return Promise.resolve(ghAuth("m-b", "Beta-Host"));
      }
      return Promise.resolve({});
    });

    await act(async () => root.render(<GitHubSections c={ghConnector()} reload={reload} client={clientA} />));
    await flush();

    // Switch to assistant B while assistant A's initial loadAuth is still in flight.
    await act(async () => root.render(<GitHubSections c={ghConnector()} reload={reload} client={clientB} />));
    await flush();
    expect(host.textContent).toContain("Beta-Host");

    // Late auth response from assistant A must NOT overwrite assistant B's machine list.
    await act(async () => resolveAuthA(ghAuth("m-a", "Alpha-Host")));
    await flush();
    expect(host.textContent).toContain("Beta-Host");
    expect(host.textContent).not.toContain("Alpha-Host");

    // Switch back to assistant A, load it, then double-click device flow radio synchronously.
    await act(async () => root.render(<GitHubSections c={ghConnector()} reload={reload} client={clientA} />));
    await flush();
    await act(async () => resolveAuthA(ghAuth("m-a", "Alpha-Host")));
    await flush();

    const radios = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')];
    const deviceRadio = radios.find((r) => r.textContent?.includes(t("settings-hubconnector.device_flow")))!;
    await act(async () => {
      deviceRadio.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
      deviceRadio.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    });
    expect(chooseCallsA).toBe(1);

    // Switch to assistant B while assistant A's choose is pending, then resolve A's choose late.
    await act(async () => root.render(<GitHubSections c={ghConnector()} reload={reload} client={clientB} />));
    await flush();
    const reloadsBefore = reload.mock.calls.length;
    await act(async () => resolveChooseA(ghAuth("m-a", "Alpha-Host")));
    await flush();
    expect(host.textContent).toContain("Beta-Host");
    expect(host.textContent).not.toContain("Alpha-Host");
    expect(reload.mock.calls.length).toBe(reloadsBefore);
  });

  it("syncs GitHubInbox, LarkCLIDocuments, and LarkCLITriage across assistant switches and drops stale rollbacks", async () => {
    let rejectSaveA!: (e: unknown) => void;
    let saveCallsA = 0;
    const onSaved = vi.fn();

    const clientA = makeClient("asst-a", (method) => {
      if (method === "PUT") {
        saveCallsA++;
        return new Promise((_, reject) => { rejectSaveA = reject; });
      }
      return Promise.resolve({});
    });
    const clientB = makeClient("asst-b", () => Promise.resolve({ id: "github", options: {} }));

    const optsA: GitHubInboxOptions = { ci: "all", ignore_branches: [], muted_repos: ["org/alpha-repo"] };
    const optsB: GitHubInboxOptions = { ci: "off", ignore_branches: [], muted_repos: ["org/beta-repo"] };

    await act(async () => root.render(<GitHubInbox client={clientA} options={optsA} onSaved={onSaved} />));
    await flush();
    expect(host.textContent).toContain("org/alpha-repo");

    // Start muting a repo on assistant A (synchronous double-submit must only fire 1 PUT).
    const input = host.querySelector<HTMLInputElement>("input")!;
    const form = input.closest("form")!;
    act(() => {
      setter.call(input, "org/extra");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
      form.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });
    expect(saveCallsA).toBe(1);

    // Switch to assistant B while assistant A's PUT is in flight.
    await act(async () => root.render(<GitHubInbox client={clientB} options={optsB} onSaved={onSaved} />));
    await flush();
    expect(host.textContent).toContain("org/beta-repo");
    expect(host.textContent).not.toContain("org/alpha-repo");

    // Assistant A's PUT fails late: rollback must NOT overwrite assistant B's muted_repos or show error on B.
    await act(async () => rejectSaveA(new Error("boom-a")));
    await flush();
    expect(host.textContent).toContain("org/beta-repo");
    expect(host.textContent).not.toContain("org/alpha-repo");
    expect(host.textContent).not.toContain("boom-a");

    // Also verify LarkCLIDocuments & LarkCLITriage sync across assistant switches.
    const larkA: LarkCLIInboxOptions = { inbox_all_chats: [], documents: ["https://doc.example/a"], wiki_spaces: [], owned_all_comments: false, triage_rules: "Rule A" };
    const larkB: LarkCLIInboxOptions = { inbox_all_chats: [], documents: ["https://doc.example/b"], wiki_spaces: [], owned_all_comments: false, triage_rules: "Rule B" };
    await act(async () =>
      root.render(
        <>
          <LarkCLIDocuments client={clientA} options={larkA} onSaved={onSaved} />
          <LarkCLITriage client={clientA} options={larkA} onSaved={onSaved} />
        </>,
      ),
    );
    await flush();
    expect(host.textContent).toContain("https://doc.example/a");
    expect(host.querySelector<HTMLTextAreaElement>("textarea")!.value).toBe("Rule A");

    await act(async () =>
      root.render(
        <>
          <LarkCLIDocuments client={clientB} options={larkB} onSaved={onSaved} />
          <LarkCLITriage client={clientB} options={larkB} onSaved={onSaved} />
        </>,
      ),
    );
    await flush();
    expect(host.textContent).toContain("https://doc.example/b");
    expect(host.textContent).not.toContain("https://doc.example/a");
    expect(host.querySelector<HTMLTextAreaElement>("textarea")!.value).toBe("Rule B");
  });

  it("delivers onSaved after local unmount for same-scope saves in GitHubInbox, LarkCLIDocuments, and LarkCLITriage", async () => {
    let resolveGh!: (v: unknown) => void;
    let resolveDocs!: (v: unknown) => void;
    let resolveTriage!: (v: unknown) => void;

    const ghSaved = vi.fn();
    const docsSaved = vi.fn();
    const triageSaved = vi.fn();

    const client = makeClient("asst-a", (method, path) => {
      if (method === "PUT" && path.includes("/github")) {
        return new Promise((r) => { resolveGh = r; });
      }
      if (method === "PUT" && path.includes("/larkcli")) {
        return new Promise((r) => {
          if (!resolveDocs) resolveDocs = r;
          else resolveTriage = r;
        });
      }
      return Promise.resolve({});
    });

    const ghOpts: GitHubInboxOptions = { ci: "all", ignore_branches: [], muted_repos: [] };
    const larkOpts: LarkCLIInboxOptions = { inbox_all_chats: [], documents: [], wiki_spaces: [], owned_all_comments: false, triage_rules: "Initial" };

    await act(async () =>
      root.render(
        <>
          <GitHubInbox client={client} options={ghOpts} onSaved={ghSaved} />
          <LarkCLIDocuments client={client} options={larkOpts} onSaved={docsSaved} />
          <LarkCLITriage client={client} options={larkOpts} onSaved={triageSaved} />
        </>,
      ),
    );
    await flush();

    // Start one save in each of the three components.
    const ciSelect = host.querySelector<HTMLSelectElement>("select")!;
    await act(async () => {
      ciSelect.value = "off";
      ciSelect.dispatchEvent(new Event("change", { bubbles: true }));
    });

    const inputs = [...host.querySelectorAll<HTMLInputElement>("input")];
    const docInput = inputs[1]!;
    const docForm = docInput.closest("form")!;
    act(() => {
      setter.call(docInput, "https://doc.example/new");
      docInput.dispatchEvent(new Event("input", { bubbles: true }));
    });
    await act(async () => {
      docForm.dispatchEvent(new Event("submit", { bubbles: true, cancelable: true }));
    });

    const area = host.querySelector<HTMLTextAreaElement>("textarea")!;
    act(() => {
      areaSetter.call(area, "Updated triage");
      area.dispatchEvent(new Event("input", { bubbles: true }));
    });
    const triageSaveBtn = [...host.querySelectorAll<HTMLButtonElement>("button")].find(
      (b) => b.textContent?.trim() === t("settings-hubconnector.lark_triage_save"),
    )!;
    await act(async () => {
      triageSaveBtn.click();
    });

    // Locally unmount (e.g., collapsing a disclosure or keyed options remount) without switching assistant scope.
    act(() => root.unmount());

    const ghReply: HubConnector = { id: "github", name: "GitHub", kind: "github", manager: "asst-a", status: "connected", enabled: true, options: { ci: "off" } } as HubConnector;
    const docsReply: HubConnector = { id: "larkcli", name: "Feishu", kind: "larkcli", manager: "asst-a", status: "connected", enabled: true, options: { documents: ["https://doc.example/new"] } } as HubConnector;
    const triageReply: HubConnector = { id: "larkcli", name: "Feishu", kind: "larkcli", manager: "asst-a", status: "connected", enabled: true, options: { triage_rules: "Updated triage" } } as HubConnector;

    await act(async () => {
      resolveGh(ghReply);
      resolveDocs(docsReply);
      resolveTriage(triageReply);
    });
    await flush();

    expect(ghSaved).toHaveBeenCalledTimes(1);
    expect(ghSaved).toHaveBeenCalledWith(ghReply);
    expect(docsSaved).toHaveBeenCalledTimes(1);
    expect(docsSaved).toHaveBeenCalledWith(docsReply);
    expect(triageSaved).toHaveBeenCalledTimes(1);
    expect(triageSaved).toHaveBeenCalledWith(triageReply);
  });

  it("preserves cross-assistant isolation and duplicate-submit guards across seeded interleavings", async () => {
    const mulberry32 = (seed: number) => {
      let state = seed >>> 0;
      return () => {
        state = (state + 0x6d2b79f5) >>> 0;
        let value = state;
        value = Math.imul(value ^ (value >>> 15), value | 1);
        value ^= value + Math.imul(value ^ (value >>> 7), value | 61);
        return ((value ^ (value >>> 14)) >>> 0) / 4294967296;
      };
    };

    const hits = {
      assistantSwitchWhilePending: 0,
      abaSwitch: 0,
      staleAuthDropped: 0,
      staleMutationDropped: 0,
      duplicateSubmitBlocked: 0,
    };

    const assistants = ["asst-a", "asst-b", "asst-c"] as const;

    for (let seed = 1; seed <= 16; seed++) {
      const rng = mulberry32(seed * 7919);
      toasts.length = 0;

      type Kind = "gh-auth" | "gh-choose" | "triage-save";
      interface PendingOp {
        kind: Kind;
        asst: string;
        epoch: number;
        text?: string;
        resolve: (v: unknown) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingOp[] = [];
      let currentAsst: string = assistants[seed % assistants.length]!;
      let prevAsst = "";
      let epoch = 1;
      let chooseCountInEpoch = 0;
      let triageSaveCountInEpoch = 0;
      const reload = vi.fn(() => Promise.resolve());
      const onSaved = vi.fn();
      const larkOpts = new Map<string, LarkCLIInboxOptions>(
        assistants.map((a) => [a, { inbox_all_chats: [], documents: [], wiki_spaces: [], owned_all_comments: false, triage_rules: `Triage-${a}` }]),
      );

      const clients = new Map<string, ScopedAssistantClient>(
        assistants.map((a) => [
          a,
          makeClient(a, (method, path, body) =>
            new Promise((resolve, reject) => {
              if (method === "GET" && path.includes("/github/auth")) {
                pending.push({ kind: "gh-auth", asst: a, epoch, resolve, reject });
              } else if (method === "PUT" && path.includes("/github/auth")) {
                if (a === currentAsst) chooseCountInEpoch++;
                pending.push({ kind: "gh-choose", asst: a, epoch, resolve, reject });
              } else {
                if (a === currentAsst) triageSaveCountInEpoch++;
                const text = String((body as { options?: { triage_rules?: string } })?.options?.triage_rules ?? "");
                pending.push({ kind: "triage-save", asst: a, epoch, text, resolve, reject });
              }
            }),
          ),
        ]),
      );

      const renderCurrent = async () => {
        const c = clients.get(currentAsst)!;
        const lo = larkOpts.get(currentAsst)!;
        await act(async () =>
          root.render(
            <>
              <GitHubSections c={ghConnector()} reload={reload} client={c} />
              <LarkCLITriage client={c} options={lo} onSaved={onSaved} />
            </>,
          ),
        );
        await flush();
      };

      const assertClean = (label: string) => {
        const txt = host.textContent ?? "";
        for (const other of assistants) {
          if (other !== currentAsst) {
            expect(txt, `seed=${seed} ${label}: foreign host Host-${other} leaked onto ${currentAsst}`).not.toContain(`Host-${other}`);
          }
        }
      };

      const settle = async (idx: number, fail: boolean) => {
        const [op] = pending.splice(idx, 1);
        if (!op) return;
        const stale = op.epoch !== epoch;
        const toastsBefore = toasts.length;
        const savedBefore = onSaved.mock.calls.length;
        if (stale && op.kind === "gh-auth") hits.staleAuthDropped++;
        if (stale && (op.kind === "gh-choose" || op.kind === "triage-save")) hits.staleMutationDropped++;

        await act(async () => {
          if (fail) {
            op.reject(new Error(`fail-${op.asst}`));
          } else if (op.kind === "gh-auth" || op.kind === "gh-choose") {
            op.resolve(ghAuth(`m-${op.asst}`, `Host-${op.asst}`));
          } else {
            op.resolve({ id: "larkcli", options: { ...larkOpts.get(op.asst)!, triage_rules: op.text ?? "" } });
          }
        });
        await flush();

        if (stale) {
          expect(toasts.length).toBe(toastsBefore);
          expect(onSaved.mock.calls.length).toBe(savedBefore);
        }
        assertClean(`after-${op.kind}`);
      };

      await renderCurrent();

      for (let step = 0; step < 10; step++) {
        const roll = rng();
        if (roll < 0.25) {
          const authIdx = pending.findIndex((p) => p.epoch === epoch && p.kind === "gh-auth");
          if (authIdx >= 0) await settle(authIdx, false);
          const radios = [...host.querySelectorAll<HTMLButtonElement>('[role="radio"]')];
          const dev = radios.find((r) => r.textContent?.includes(t("settings-hubconnector.device_flow")));
          if (dev && !dev.disabled && !pending.some((p) => p.epoch === epoch && p.kind === "gh-choose")) {
            const before = chooseCountInEpoch;
            await act(async () => {
              dev.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
              dev.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
            });
            expect(chooseCountInEpoch).toBe(before + 1);
            hits.duplicateSubmitBlocked++;
          }
        } else if (roll < 0.5) {
          const area = host.querySelector<HTMLTextAreaElement>("textarea");
          if (area && !area.disabled && !pending.some((p) => p.epoch === epoch && p.kind === "triage-save")) {
            act(() => {
              areaSetter.call(area, `Triage-${currentAsst}-edit-${step}`);
              area.dispatchEvent(new Event("input", { bubbles: true }));
            });
            const saveBtn = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === t("settings-hubconnector.lark_triage_save")) as HTMLButtonElement | undefined;
            if (saveBtn && !saveBtn.disabled) {
              const before = triageSaveCountInEpoch;
              await act(async () => {
                saveBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
                saveBtn.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
              });
              expect(triageSaveCountInEpoch).toBe(before + 1);
              hits.duplicateSubmitBlocked++;
            }
          }
        } else if (roll < 0.78) {
          if (pending.some((p) => p.epoch === epoch)) hits.assistantSwitchWhilePending++;
          const others = assistants.filter((a) => a !== currentAsst);
          const next = prevAsst && prevAsst !== currentAsst && rng() < 0.5 ? prevAsst : others[Math.floor(rng() * others.length)]!;
          if (next === prevAsst) hits.abaSwitch++;
          prevAsst = currentAsst;
          currentAsst = next;
          epoch++;
          chooseCountInEpoch = 0;
          triageSaveCountInEpoch = 0;
          await renderCurrent();
          assertClean(`switch-${currentAsst}`);
        } else if (pending.length > 0) {
          const staleIdx = pending.findIndex((p) => p.epoch !== epoch);
          const idx = staleIdx >= 0 && rng() < 0.65 ? staleIdx : Math.floor(rng() * pending.length);
          await settle(idx, rng() < 0.3);
        }
      }

      while (pending.length > 0) {
        await settle(Math.floor(rng() * pending.length), rng() < 0.25);
      }

      act(() => root.unmount());
      root = createRoot(host);
    }

    expect(hits.assistantSwitchWhilePending).toBeGreaterThanOrEqual(5);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.staleAuthDropped).toBeGreaterThanOrEqual(4);
    expect(hits.staleMutationDropped).toBeGreaterThanOrEqual(3);
    expect(hits.duplicateSubmitBlocked).toBeGreaterThanOrEqual(5);
  });
});

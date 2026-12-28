// @vitest-environment jsdom
import { act, StrictMode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { setToken } from "../../../lib/api";
import { t } from "../../../i18n";
import { modeChangeWords, PermissionsDialog } from "./Permissions";

// Changing permissions on the web (#5831): the switches, the confirmation that says what changes, the bits sent.
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root, sent: Record<string, unknown>[], changed: number[];
const flush = async () => { for (let i = 0; i < 10; i++) await act(async () => { await Promise.resolve(); }); };
const button = (label: string) => [...document.querySelectorAll("button")].find((b) => b.textContent?.trim() === label);

beforeEach(async () => {
  setToken("synthetic-A"); sent = []; changed = [];
  vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const u = new URL(String(input), "http://local.invalid");
    if (u.pathname.endsWith("/stat")) return Response.json({ stats: [{ path: "~/run.sh", kind: "file", mode: 0o644, owner: "me", group: "staff" }] });
    const body = JSON.parse(String(init?.body ?? "{}"));
    sent.push(body);
    return Response.json({ path: body.path, mode: body.mode });
  }));
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
  await act(async () => root.render(<PermissionsDialog mid="m1" cwd="/w" path="~/run.sh" onClose={() => {}} onChanged={(m) => changed.push(m)} />)); await flush();
});
afterEach(() => { act(() => root.unmount()); host.remove(); document.body.innerHTML = ""; setToken(""); vi.unstubAllGlobals(); });

describe("PermissionsDialog", () => {
  it("says what changes, asks, then sends the bits", async () => {
    expect(document.body.textContent).toContain("rw-r--r-- · 644");
    expect(document.body.textContent).toContain("staff");
    for (const who of [t("files-info.owner"), t("files-perm.group"), t("files-perm.others")]) {
      const box = document.querySelector<HTMLInputElement>(`input[aria-label="${who}: ${t("files-perm.run")}"]`)!;
      await act(async () => box.click()); await flush();
    }
    expect(document.body.textContent).toContain("rwxr-xr-x · 755");
    await act(async () => button(t("files-perm.change"))!.click()); await flush();
    expect(document.body.textContent).toContain(t("files-perm.confirm_title", { name: "run.sh" }));
    expect(document.body.textContent).toContain("rw-r--r-- (644) → rwxr-xr-x (755)");
    expect(sent).toEqual([]);
    const confirm = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].filter((b) => b.textContent?.trim() === t("files-perm.change")).at(-1)!;
    await act(async () => confirm.click()); await flush();
    expect(sent).toEqual([{ path: "~/run.sh", cwd: "/w", mode: 0o755 }]);
    expect(changed).toEqual([0o755]);
  });

  it("shows no error when its first read is cancelled (React mounting it twice in development)", async () => {
    act(() => root.unmount());
    vi.stubGlobal("fetch", vi.fn((_input: RequestInfo | URL, init?: RequestInit) => new Promise<Response>((resolve, reject) => {
      init?.signal?.addEventListener("abort", () => reject(new DOMException("signal is aborted without reason", "AbortError")));
      setTimeout(() => resolve(Response.json({ stats: [{ path: "~/run.sh", kind: "file", mode: 0o644, owner: "me", group: "staff" }] })), 0);
    })));
    root = createRoot(host);
    await act(async () => root.render(<StrictMode><PermissionsDialog mid="m1" cwd="/w" path="~/run.sh" onClose={() => {}} onChanged={() => {}} /></StrictMode>));
    await act(async () => { await new Promise((r) => setTimeout(r, 10)); }); await flush();
    expect(document.body.textContent).toContain("rw-r--r-- · 644");
    expect(document.body.textContent).not.toContain("aborted");
    expect(document.querySelector('[role="alert"]')).toBeNull();
  });

  it("words a change for whom it is", () => {
    expect(modeChangeWords(0o644, 0o744)).toBe(`${t("files-info.owner")}: ${t("files-info.access_6")} → ${t("files-info.access_7")}`);
    expect(modeChangeWords(0o600, 0o600)).toBe("");
  });

  it("prevents rapid double-clicks on confirm from sending duplicate chmod requests", async () => {
    let resolveChmod!: (res: Response) => void;
    const chmodCalls: Record<string, unknown>[] = [];
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
      const u = new URL(String(input), "http://local.invalid");
      if (u.pathname.endsWith("/stat")) return Promise.resolve(Response.json({ stats: [{ path: "~/run.sh", kind: "file", mode: 0o644, owner: "me", group: "staff" }] }));
      chmodCalls.push(JSON.parse(String(init?.body ?? "{}")));
      return new Promise<Response>((r) => { resolveChmod = r; });
    }));
    act(() => root.unmount());
    root = createRoot(host);
    const onClose = vi.fn();
    const onChanged = vi.fn();
    await act(async () => root.render(<PermissionsDialog mid="m1" cwd="/w" path="~/run.sh" onClose={onClose} onChanged={onChanged} />));
    await flush();

    const ownerRun = document.querySelector<HTMLInputElement>(`input[aria-label="${t("files-info.owner")}: ${t("files-perm.run")}"]`)!;
    await act(async () => ownerRun.click());
    await flush();
    await act(async () => button(t("files-perm.change"))!.click());
    await flush();

    const confirm = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].filter((b) => b.textContent?.trim() === t("files-perm.change")).at(-1)!;
    await act(async () => {
      confirm.click();
      confirm.click();
    });
    expect(chmodCalls).toHaveLength(1);

    resolveChmod(Response.json({ path: "~/run.sh", mode: 0o744 }));
    await flush();
    expect(onChanged).toHaveBeenCalledTimes(1);
    expect(onClose).toHaveBeenCalledTimes(1);
  });

  it("resets permissions, owner metadata, and confirm state when target file changes", async () => {
    vi.stubGlobal("fetch", vi.fn(async (input: RequestInfo | URL) => {
      const u = new URL(String(input), "http://local.invalid");
      const target = u.searchParams.get("path");
      if (target === "~/other.sh") {
        return Response.json({ stats: [{ path: "~/other.sh", kind: "file", mode: 0o600, owner: "root", group: "wheel" }] });
      }
      return Response.json({ stats: [{ path: "~/run.sh", kind: "file", mode: 0o644, owner: "me", group: "staff" }] });
    }));
    act(() => root.unmount());
    root = createRoot(host);
    await act(async () => root.render(<PermissionsDialog mid="m1" cwd="/w" path="~/run.sh" onClose={() => {}} onChanged={() => {}} />));
    await flush();
    expect(document.body.textContent).toContain("rw-r--r-- · 644");
    expect(document.body.textContent).toContain("staff");

    // Open confirm dialog on file A, then switch target to file B.
    const ownerRun = document.querySelector<HTMLInputElement>(`input[aria-label="${t("files-info.owner")}: ${t("files-perm.run")}"]`)!;
    await act(async () => ownerRun.click());
    await flush();
    await act(async () => button(t("files-perm.change"))!.click());
    await flush();
    expect(document.body.textContent).toContain(t("files-perm.confirm_title", { name: "run.sh" }));

    await act(async () => root.render(<PermissionsDialog mid="m1" cwd="/w" path="~/other.sh" onClose={() => {}} onChanged={() => {}} />));
    await flush();
    expect(document.body.textContent).not.toContain(t("files-perm.confirm_title", { name: "run.sh" }));
    expect(document.body.textContent).toContain("rw------- · 600");
    expect(document.body.textContent).toContain("wheel");
  });

  it("suppresses onChanged and onClose when chmod settles after unmount", async () => {
    let resolveChmod!: (res: Response) => void;
    vi.stubGlobal("fetch", vi.fn((input: RequestInfo | URL) => {
      const u = new URL(String(input), "http://local.invalid");
      if (u.pathname.endsWith("/stat")) return Promise.resolve(Response.json({ stats: [{ path: "~/run.sh", kind: "file", mode: 0o644, owner: "me", group: "staff" }] }));
      return new Promise<Response>((r) => { resolveChmod = r; });
    }));
    act(() => root.unmount());
    root = createRoot(host);
    const onClose = vi.fn();
    const onChanged = vi.fn();
    await act(async () => root.render(<PermissionsDialog mid="m1" cwd="/w" path="~/run.sh" onClose={onClose} onChanged={onChanged} />));
    await flush();

    const ownerRun = document.querySelector<HTMLInputElement>(`input[aria-label="${t("files-info.owner")}: ${t("files-perm.run")}"]`)!;
    await act(async () => ownerRun.click());
    await flush();
    await act(async () => button(t("files-perm.change"))!.click());
    await flush();
    const confirm = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')].filter((b) => b.textContent?.trim() === t("files-perm.change")).at(-1)!;
    await act(async () => confirm.click());

    act(() => root.unmount());
    resolveChmod(Response.json({ path: "~/run.sh", mode: 0o744 }));
    await flush();
    expect(onChanged).not.toHaveBeenCalled();
    expect(onClose).not.toHaveBeenCalled();
  });

  it("preserves busy, target-epoch, and unmount invariants across seeded double submits, A->B target switches during pending chmod, and late settlements", async () => {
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

    const tick = async (n = 4) => {
      for (let i = 0; i < n; i++) {
        await act(async () => {
          await Promise.resolve();
        });
      }
    };

    const files = [
      { path: "~/alpha.sh", mode: 0o644, owner: "alice", group: "alpha-grp" },
      { path: "~/beta.sh", mode: 0o600, owner: "bob", group: "beta-grp" },
      { path: "~/gamma.sh", mode: 0o640, owner: "carol", group: "gamma-grp" },
    ] as const;
    const fileByPath = new Map<string, (typeof files)[number]>(files.map((f) => [f.path, f]));

    const hits = {
      doubleSubmitBlocked: 0,
      targetSwitchDuringPendingChmod: 0,
      abaTargetSwitch: 0,
      staleChmodSuccessIgnored: 0,
      staleChmodFailureIgnored: 0,
      staleFinallyWhileNewTargetBusy: 0,
      staleStatIgnored: 0,
      unmountSettlementIgnored: 0,
      currentChmodSucceeded: 0,
    };

    for (let seed = 1; seed <= 20; seed++) {
      const rng = mulberry32(seed * 2654435761);

      type ReqKind = "stat" | "chmod";
      interface PendingReq {
        id: number;
        kind: ReqKind;
        path: string;
        epoch: number;
        mode?: number;
        resolve: (res: Response) => void;
        reject: (err: unknown) => void;
      }

      const pending: PendingReq[] = [];
      let nextId = 1;
      let mounted = true;
      let currentPath: string = files[seed % files.length]!.path;
      let prevPath = "";
      let epoch = 1;
      let chmodCountInEpoch = 0;
      let activeChmod: PendingReq | null = null;
      const onChanged = vi.fn();
      const onClose = vi.fn();

      vi.stubGlobal(
        "fetch",
        vi.fn((input: RequestInfo | URL, init?: RequestInit) => {
          const u = new URL(String(input), "http://local.invalid");
          if (u.pathname.endsWith("/stat")) {
            const p = u.searchParams.get("path") ?? "";
            return new Promise<Response>((resolve, reject) => {
              pending.push({ id: nextId++, kind: "stat", path: p, epoch, resolve, reject });
            });
          }
          const body = JSON.parse(String(init?.body ?? "{}")) as { path: string; mode: number };
          if (body.path === currentPath) chmodCountInEpoch++;
          return new Promise<Response>((resolve, reject) => {
            pending.push({ id: nextId++, kind: "chmod", path: body.path, epoch, mode: body.mode, resolve, reject });
          });
        }),
      );

      act(() => root.unmount());
      root = createRoot(host);

      const renderCurrent = async () => {
        await act(async () => {
          root.render(<PermissionsDialog mid="m1" cwd="/w" path={currentPath} onClose={onClose} onChanged={onChanged} />);
        });
        await tick(3);
      };

      const assertNoForeignMetadata = (label: string) => {
        if (!mounted) return;
        const text = document.body.textContent ?? "";
        for (const f of files) {
          if (f.path !== currentPath) {
            expect(text, `seed=${seed} ${label}: foreign group ${f.group} leaked onto ${currentPath}`).not.toContain(f.group);
          }
        }
      };

      const settleReq = async (idx: number, fail: boolean) => {
        const [req] = pending.splice(idx, 1);
        if (!req) return;
        const stale = !mounted || req.epoch !== epoch;
        const changedBefore = onChanged.mock.calls.length;
        const closedBefore = onClose.mock.calls.length;

        await act(async () => {
          if (req.kind === "stat") {
            const meta = fileByPath.get(req.path)!;
            if (fail) req.resolve(Response.json({ error: `stat-fail-${req.path}` }, { status: 500 }));
            else req.resolve(Response.json({ stats: [{ path: meta.path, kind: "file", mode: meta.mode, owner: meta.owner, group: meta.group }] }));
          } else {
            if (fail) req.resolve(Response.json({ error: `chmod-fail-${req.path}` }, { status: 500 }));
            else req.resolve(Response.json({ path: req.path, mode: req.mode ?? 0o744 }));
          }
        });
        await tick(4);

        if (req === activeChmod) activeChmod = null;

        if (!mounted && req.kind === "chmod") {
          expect(onChanged.mock.calls.length, `seed=${seed}: chmod called onChanged after unmount`).toBe(changedBefore);
          expect(onClose.mock.calls.length, `seed=${seed}: chmod called onClose after unmount`).toBe(closedBefore);
          hits.unmountSettlementIgnored++;
          return;
        }

        if (stale && req.kind === "stat") {
          hits.staleStatIgnored++;
        } else if (stale && req.kind === "chmod") {
          expect(onChanged.mock.calls.length, `seed=${seed}: stale chmod fired onChanged`).toBe(changedBefore);
          expect(onClose.mock.calls.length, `seed=${seed}: stale chmod fired onClose`).toBe(closedBefore);
          expect(document.body.textContent ?? "", `seed=${seed}: stale chmod error leaked`).not.toContain(`chmod-fail-${req.path}`);
          if (fail) hits.staleChmodFailureIgnored++;
          else hits.staleChmodSuccessIgnored++;

          // If the current target ALSO has a pending chmod, verify stale finally did NOT clear busyRef.
          if (activeChmod) {
            const confirm = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')]
              .filter((b) => b.textContent?.trim() === t("files-perm.change"))
              .at(-1);
            if (confirm) {
              const before = chmodCountInEpoch;
              await act(async () => {
                confirm.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
              });
              expect(chmodCountInEpoch).toBe(before);
              hits.staleFinallyWhileNewTargetBusy++;
            }
          }
        } else if (!stale && req.kind === "chmod" && !fail) {
          expect(onChanged.mock.calls.length).toBe(changedBefore + 1);
          expect(onChanged).toHaveBeenLastCalledWith(req.mode);
          expect(onClose.mock.calls.length).toBe(closedBefore + 1);
          hits.currentChmodSucceeded++;
        }

        assertNoForeignMetadata(`settle-${req.kind}-${req.id}`);
      };

      const ensureStatLoaded = async () => {
        const idx = pending.findIndex((p) => p.epoch === epoch && p.kind === "stat");
        if (idx >= 0) await settleReq(idx, false);
      };

      const startChmodWithDoubleSubmit = async () => {
        if (!mounted || activeChmod) return;
        await ensureStatLoaded();
        const ownerRun = document.querySelector<HTMLInputElement>(`input[aria-label="${t("files-info.owner")}: ${t("files-perm.run")}"]`);
        if (!ownerRun) return;
        await act(async () => ownerRun.click());
        await tick(2);
        const openConfirm = button(t("files-perm.change"));
        if (!openConfirm || openConfirm.disabled) return;
        await act(async () => openConfirm.click());
        await tick(2);
        const confirm = [...document.querySelectorAll<HTMLButtonElement>('[role="dialog"] button')]
          .filter((b) => b.textContent?.trim() === t("files-perm.change"))
          .at(-1);
        if (!confirm) return;
        const before = chmodCountInEpoch;
        await act(async () => {
          confirm.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
          confirm.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
        });
        await tick(2);
        expect(chmodCountInEpoch).toBe(before + 1);
        hits.doubleSubmitBlocked++;
        activeChmod = [...pending].reverse().find((r) => r.epoch === epoch && r.kind === "chmod") ?? null;
      };

      await renderCurrent();

      for (let step = 0; step < 8; step++) {
        if (!mounted) break;
        const roll = rng();
        if (roll < 0.38) {
          await startChmodWithDoubleSubmit();
        } else if (roll < 0.72) {
          // Switch target file (often while chmod or stat is still pending, biased toward ABA)
          if (activeChmod) hits.targetSwitchDuringPendingChmod++;
          const others = files.map((f) => f.path).filter((p) => p !== currentPath);
          const nextPath = prevPath && prevPath !== currentPath && rng() < 0.5 ? prevPath : others[Math.floor(rng() * others.length)]!;
          if (nextPath === prevPath) hits.abaTargetSwitch++;
          prevPath = currentPath;
          currentPath = nextPath;
          epoch++;
          chmodCountInEpoch = 0;
          activeChmod = null;
          await renderCurrent();
          assertNoForeignMetadata(`switch-${currentPath}`);
        } else if (roll < 0.82 && pending.some((p) => p.kind === "chmod")) {
          // Unmount mid-flight while at least one chmod is pending
          mounted = false;
          act(() => root.unmount());
          break;
        } else if (pending.length > 0) {
          const staleIdx = pending.findIndex((p) => p.epoch !== epoch);
          const pickIdx = staleIdx >= 0 && rng() < 0.65 ? staleIdx : Math.floor(rng() * pending.length);
          await settleReq(pickIdx, rng() < 0.45);
        }
      }

      // Drain remaining pending requests in random order
      while (pending.length > 0) {
        const idx = Math.floor(rng() * pending.length);
        await settleReq(idx, rng() < 0.4);
      }

      if (mounted) act(() => root.unmount());
      root = createRoot(host);
    }

    expect(hits.doubleSubmitBlocked).toBeGreaterThanOrEqual(8);
    expect(hits.targetSwitchDuringPendingChmod).toBeGreaterThanOrEqual(6);
    expect(hits.abaTargetSwitch).toBeGreaterThanOrEqual(4);
    expect(hits.staleChmodSuccessIgnored).toBeGreaterThanOrEqual(3);
    expect(hits.staleChmodFailureIgnored).toBeGreaterThanOrEqual(3);
    expect(hits.staleFinallyWhileNewTargetBusy).toBeGreaterThanOrEqual(2);
    expect(hits.unmountSettlementIgnored).toBeGreaterThanOrEqual(2);
    expect(hits.currentChmodSucceeded).toBeGreaterThanOrEqual(2);
  });
});

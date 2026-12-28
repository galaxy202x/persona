// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { beforeEach, afterEach, expect, it, vi } from "vitest";
import { initI18n } from "../../i18n";
import { setToken } from "../../lib/api";
import { MANAGER_HEADER } from "../../lib/manager-choice";
import { createPrng } from "../../test/mbt-engine";
import { OutboundMessages } from "./OutboundMessages";

let host: HTMLDivElement, root: Root;
let grants: { id: string; messages: object }[], identity: string, requests: { body: Record<string, unknown>; headers: HeadersInit | undefined }[];
let approve: boolean, release: (() => void) | undefined;
let status: 'pending' | 'approved' | 'declined' | undefined;
let agentCommunication: boolean | undefined;
const changed = vi.fn();
beforeEach(async () => {
  (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
  await initI18n("en");
  setToken("synthetic-token");
  agentCommunication = undefined; identity = "bot"; grants = []; requests = []; approve = true; release = undefined; status = undefined; changed.mockReset();
  vi.useFakeTimers();
  vi.stubGlobal("fetch", vi.fn(async (url: string, init: RequestInit = {}) => {
    let body: object;
    if (init.method === "POST") {
      const request = JSON.parse(String(init.body));
      requests.push({ body: request, headers: init.headers });
      status = "pending";
      release = () => {
        if (approve) {
          if (request.scope) grants.push({ id: "sa_example", messages: request.scope });
          else if ("agent_communication" in request) agentCommunication = request.agent_communication;
          else identity = request.identity;
        }
        status = approve ? "approved" : "declined";
      };
      return Response.json({ approval_id: "ix_example", status }, { status: 202 });
    } else if (url.includes("approval=ix_example")) {
      body = { status };
    } else {
      body = url.includes("standing-authorizations") ? { revision: grants.length, authorizations: grants } :
        { identity, agent_communication: agentCommunication, approval_id: status === "pending" ? "ix_example" : undefined };
    }
    return new Response(JSON.stringify(body), { headers: { "Content-Type": "application/json" } });
  }));
  host = document.createElement("div"); document.body.append(host); root = createRoot(host);
  await act(async () => root.render(<OutboundMessages manager="example-manager" changed={changed} />));
});
afterEach(async () => { await act(async () => root.unmount()); host.remove(); vi.useRealTimers(); vi.unstubAllGlobals(); await initI18n("zh-Hans"); });
const button = (text: string) => [...host.querySelectorAll("button")].find(b => b.textContent?.trim() === text)!;
const target = () => host.querySelector<HTMLInputElement>("input:not([type=checkbox])")!;
const input = async (value: string) => act(async () => {
  Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(target(), value);
  target().dispatchEvent(new Event("input", { bubbles: true }));
});

it("keeps automatic sending off and requires an exact chat or explicit all-chats choice", async () => {
  expect(requests).toHaveLength(0);
  expect(button("Request one-time approval").disabled).toBe(true);
  await input("oc_example_group");
  expect(button("Request one-time approval").disabled).toBe(false);
  await act(async () => button("Request one-time approval").click());
  expect(requests[0].body).toEqual({ revision: 0, scope: { channel: "larkcli", target: "oc_example_group", scenario: "inbox_reply", identity: "bot" } });
  expect(new Headers(requests[0].headers).get(MANAGER_HEADER)).toBe("example-manager");
  expect(host.textContent).toContain("Waiting for your permission card");
  expect(changed).not.toHaveBeenCalled();
  await act(async () => {
    release!();
    await vi.advanceTimersByTimeAsync(2000);
  });
  expect(changed).toHaveBeenCalledOnce();
  expect(host.textContent).toContain("Approved setting read back");
});

it("does not claim an activation when the owner declines the permission card", async () => {
  approve = false;
  await act(async () => host.querySelector<HTMLInputElement>("input[type=checkbox]:not([role=switch])")!.click());
  await act(async () => button("Request one-time approval").click());
  expect((requests[0].body.scope as { target: string }).target).toBe("");
  await act(async () => {
    release!();
    await vi.advanceTimersByTimeAsync(2000);
  });
  expect(changed).not.toHaveBeenCalled();
  expect(host.textContent).toContain("Not approved. Nothing changed.");
});

it("requests an identity change and verifies the effective value instead of optimistically applying it", async () => {
  await act(async () => {
    const select = host.querySelector("select")!;
    select.value = "user"; select.dispatchEvent(new Event("change", { bubbles: true }));
  });
  await act(async () => button("Request sender change").click());
  expect(requests[0].body).toEqual({ identity: "user" });
  expect(identity).toBe("bot");
  await act(async () => {
    release!();
    await vi.advanceTimersByTimeAsync(2000);
  });
  expect(identity).toBe("user");
  expect(changed).toHaveBeenCalledOnce();
});


it("recovers a pending approval on reload and reads the completed grant", async () => {
  await input("oc_example_group");
  await act(async () => button("Request one-time approval").click());
  await act(async () => root.unmount());
  root = createRoot(host);
  await act(async () => root.render(<OutboundMessages manager="example-manager" changed={changed} />));
  expect(host.textContent).toContain("Waiting for your permission card");
  expect(requests).toHaveLength(1);
  expect(grants).toHaveLength(0);
  await act(async () => {
    release!();
    await vi.advanceTimersByTimeAsync(2000);
  });
  expect(grants).toHaveLength(1);
  expect(host.textContent).toContain("Approved setting read back");
  expect(changed).toHaveBeenCalledOnce();
});

it("defaults Agent communication off, submits once and waits for authoritative approval", async () => {
  const toggle = () => host.querySelector<HTMLButtonElement>('[role="switch"]')!;
  expect(toggle().getAttribute("aria-checked")).toBe("false");
  await act(async () => toggle().click());
  expect(requests).toHaveLength(1);
  expect(requests[0].body).toEqual({ agent_communication: true });
  expect(toggle().getAttribute("aria-checked")).toBe("false");
  expect(toggle().disabled).toBe(true);
  await act(async () => { release!(); await vi.advanceTimersByTimeAsync(2000); });
  expect(toggle().getAttribute("aria-checked")).toBe("true");
  expect(changed).toHaveBeenCalledOnce();
  await act(async () => toggle().click());
  expect(requests[1].body).toEqual({ agent_communication: false });
});

it("keeps Agent communication off when phone confirmation is declined", async () => {
  approve = false;
  await act(async () => host.querySelector<HTMLButtonElement>('[role="switch"]')!.click());
  await act(async () => { release!(); await vi.advanceTimersByTimeAsync(2000); });
  expect(host.querySelector<HTMLButtonElement>('[role="switch"]')!.getAttribute("aria-checked")).toBe("false");
  expect(changed).not.toHaveBeenCalled();
});

it("blocks duplicate approval requests, fences manager switches without cross-manager polling, and drops post-unmount settlements", async () => {
  const deferred = <T,>() => {
    let resolve!: (value: T) => void;
    let reject!: (reason: unknown) => void;
    const promise = new Promise<T>((res, rej) => {
      resolve = res;
      reject = rej;
    });
    return { promise, resolve, reject };
  };
  const clickSync = (el: HTMLElement) => {
    el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  };

  const postGateA = deferred<Response>();
  const postGateB = deferred<Response>();
  const postCalls: { manager: string; body: Record<string, unknown> }[] = [];
  const pollCalls: { manager: string; url: string }[] = [];

  vi.stubGlobal("fetch", vi.fn(async (url: string, init: RequestInit = {}) => {
    const mgr = new Headers(init.headers).get(MANAGER_HEADER) ?? "";
    if (init.method === "POST") {
      const body = JSON.parse(String(init.body));
      postCalls.push({ manager: mgr, body });
      return mgr === "mgr-a" ? postGateA.promise : postGateB.promise;
    }
    if (url.includes("approval=")) {
      pollCalls.push({ manager: mgr, url });
      return Response.json({ status: "pending" });
    }
    if (url.includes("standing-authorizations")) {
      return Response.json({ revision: 1, authorizations: [] });
    }
    return Response.json({ identity: "bot", agent_communication: false });
  }));

  await act(async () => root.render(<OutboundMessages manager="mgr-a" changed={changed} />));
  const toggleA = host.querySelector<HTMLButtonElement>('[role="switch"]')!;

  // 1. Synchronous double-click on mgr-a must issue only ONE POST.
  await act(async () => {
    clickSync(toggleA);
    clickSync(toggleA);
  });
  expect(postCalls).toHaveLength(1);
  expect(postCalls[0]?.manager).toBe("mgr-a");

  // 2. Switch to mgr-b while mgr-a POST is in flight; settle mgr-a POST with approval_id ix_from_a.
  await act(async () => root.render(<OutboundMessages manager="mgr-b" changed={changed} />));
  await act(async () => postGateA.resolve(Response.json({ approval_id: "ix_from_a", status: "pending" }, { status: 202 })));
  await act(async () => { await vi.advanceTimersByTimeAsync(2500); });

  // mgr-b MUST NOT poll ix_from_a and MUST remain interactive.
  expect(pollCalls.filter((p) => p.manager === "mgr-b" && p.url.includes("ix_from_a"))).toHaveLength(0);
  const toggleB = host.querySelector<HTMLButtonElement>('[role="switch"]')!;
  expect(toggleB.disabled).toBe(false);

  // 3. Start approval on mgr-b, let it enter polling (ix_from_b), then switch to mgr-c:
  //    mgr-c must NEVER poll ix_from_b.
  await act(async () => clickSync(toggleB));
  expect(postCalls).toHaveLength(2);
  await act(async () => postGateB.resolve(Response.json({ approval_id: "ix_from_b", status: "pending" }, { status: 202 })));
  expect(pollCalls.some((p) => p.manager === "mgr-b" && p.url.includes("ix_from_b"))).toBe(true);

  await act(async () => root.render(<OutboundMessages manager="mgr-c" changed={changed} />));
  await act(async () => { await vi.advanceTimersByTimeAsync(2500); });
  expect(pollCalls.filter((p) => p.manager === "mgr-c" && p.url.includes("ix_from_b"))).toHaveLength(0);
});

it("maintains manager isolation and single-flight request fencing across seeded interleavings", async () => {
  const clickSync = (el: HTMLElement) => {
    el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
  };
  const managers = ["mgr-a", "mgr-b", "mgr-c"] as const;

  const hits = {
    duplicatePostBlocked: 0,
    switchDuringPost: 0,
    switchDuringPoll: 0,
    abaSwitch: 0,
    stalePostBlocked: 0,
    pollCompleted: 0,
    unmountSettledSafely: 0,
  };

  for (let seed = 1; seed <= 16; seed++) {
    const rng = createPrng(seed * 7331);
    const localChanged = vi.fn();

    interface PendingPost {
      manager: string;
      epoch: number;
      approvalId: string;
      resolve: (r: Response) => void;
      reject: (e: unknown) => void;
    }

    const pendingPosts: PendingPost[] = [];
    const approvalOwner = new Map<string, string>();
    const approvalState = new Map<string, "pending" | "approved" | "declined">();
    let mounted = true;
    let activeMgr: string = "mgr-a";
    let prevMgr = "";
    let epoch = 0;
    let postSeq = 0;
    let postsInEpoch = 0;

    vi.stubGlobal("fetch", vi.fn(async (url: string, init: RequestInit = {}) => {
      const mgr = new Headers(init.headers).get(MANAGER_HEADER) ?? "";
      if (init.method === "POST") {
        postsInEpoch++;
        const id = `ix_${mgr}_${++postSeq}`;
        approvalOwner.set(id, mgr);
        approvalState.set(id, "pending");
        return new Promise<Response>((resolve, reject) => {
          pendingPosts.push({ manager: mgr, epoch, approvalId: id, resolve, reject });
        });
      }
      if (url.includes("approval=")) {
        const id = decodeURIComponent(url.split("approval=")[1] ?? "");
        expect(approvalOwner.get(id), `seed=${seed}: cross-manager poll ${id} sent to ${mgr}`).toBe(mgr);
        return Response.json({ status: approvalState.get(id) ?? "pending" });
      }
      if (url.includes("standing-authorizations")) {
        return Response.json({ revision: 1, authorizations: [] });
      }
      return Response.json({ identity: "bot", agent_communication: false });
    }));

    await act(async () => root.render(<OutboundMessages manager={activeMgr} changed={localChanged} />));

    const settlePost = async (idx: number) => {
      const [item] = pendingPosts.splice(idx, 1);
      if (!item) return;
      const stale = !mounted || item.epoch !== epoch || item.manager !== activeMgr;
      const outcome = rng.next();
      await act(async () => {
        if (outcome < 0.25) item.reject(new Error("post fail"));
        else if (outcome < 0.4) item.resolve(Response.json({ status: "unchanged" }, { status: 200 }));
        else item.resolve(Response.json({ approval_id: item.approvalId, status: "pending" }, { status: 202 }));
      });
      if (stale) {
        if (!mounted) hits.unmountSettledSafely++;
        else hits.stalePostBlocked++;
      }
    };

    for (let step = 0; step < 14; step++) {
      if (seed % 3 === 0 && step >= 6 && pendingPosts.length > 0) break;
      const roll = rng.next();
      const hasCurrentPost = pendingPosts.some((p) => p.epoch === epoch && p.manager === activeMgr);
      const toggle = host.querySelector<HTMLButtonElement>('[role="switch"]');
      const hasActivePoll = Boolean(toggle?.disabled && !hasCurrentPost);

      if (hasActivePoll && rng.bool(0.45)) {
        for (const [id, owner] of approvalOwner.entries()) {
          if (owner === activeMgr && approvalState.get(id) === "pending") {
            approvalState.set(id, rng.bool(0.6) ? "approved" : "declined");
          }
        }
        await act(async () => { await vi.advanceTimersByTimeAsync(2000); });
        hits.pollCompleted++;
      } else if (roll < 0.35 && toggle && !toggle.disabled && !hasCurrentPost) {
        const before = postsInEpoch;
        await act(async () => {
          clickSync(toggle);
          clickSync(toggle);
        });
        expect(postsInEpoch).toBe(before + 1);
        hits.duplicatePostBlocked++;
      } else if (roll < 0.58) {
        if (hasCurrentPost) hits.switchDuringPost++;
        if (hasActivePoll) hits.switchDuringPoll++;
        const others = managers.filter((m) => m !== activeMgr);
        const next = prevMgr && prevMgr !== activeMgr && rng.bool(0.5) ? prevMgr : rng.pick(others);
        if (next === prevMgr) hits.abaSwitch++;
        prevMgr = activeMgr;
        activeMgr = next;
        epoch++;
        postsInEpoch = 0;
        await act(async () => root.render(<OutboundMessages manager={activeMgr} changed={localChanged} />));
      } else if (pendingPosts.length > 0) {
        const staleIdx = pendingPosts.findIndex((p) => p.epoch !== epoch);
        await settlePost(staleIdx >= 0 && rng.bool(0.55) ? staleIdx : rng.int(pendingPosts.length));
      }
    }

    if (pendingPosts.length > 0) {
      mounted = false;
      await act(async () => root.unmount());
      while (pendingPosts.length > 0) await settlePost(0);
    } else {
      mounted = false;
      await act(async () => root.unmount());
    }
    root = createRoot(host);
  }

  expect(hits.duplicatePostBlocked).toBeGreaterThanOrEqual(8);
  expect(hits.switchDuringPost).toBeGreaterThanOrEqual(3);
  expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
  expect(hits.stalePostBlocked).toBeGreaterThanOrEqual(3);
  expect(hits.pollCompleted).toBeGreaterThanOrEqual(2);
  expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(2);
});

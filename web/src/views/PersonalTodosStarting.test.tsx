// @vitest-environment jsdom
// Personal To-dos' page while its module is not up (#24893): the step left in plain words, a spinner while the
// assistant restarts, why when it does not come up; never To-dos.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
vi.mock("../lib/settings/manager-modules", async (original) => ({
  ...(await original<typeof import("../lib/settings/manager-modules")>()),
  getAssistantModules: vi.fn(),
  setAssistantModuleState: vi.fn(),
  restartManager: vi.fn(),
}));
vi.mock("../lib/store", async (original) => ({
  ...(await original<typeof import("../lib/store")>()),
  isOpen: () => true,
  reconnectNow: vi.fn(),
  refreshAssistant: vi.fn(async () => {}),
}));
vi.mock("../lib/managers", async (original) => ({
  ...(await original<typeof import("../lib/managers")>()),
  loadRoster: vi.fn(async () => {}),
}));
import { t } from "../i18n";
import { forgetModuleSwitches, moduleSwitchedOff } from "../core/module-switch";
import { setModuleSwitchedOff } from "../core/module-switch-write";
import { ApiError } from "../lib/api";
import { loadRoster } from "../lib/managers";
import { reconnectNow } from "../lib/store";
import { createPrng } from "../test/mbt-engine";
import { PersonalTodosStarting } from "./PersonalTodosStarting";
import { getAssistantModules, restartManager, setAssistantModuleState, type AssistantModulesView } from "../lib/settings/manager-modules";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
let host: HTMLDivElement, root: Root;
const flush = async () => { for (let i = 0; i < 6; i++) await act(async () => { await Promise.resolve(); }); };
const view = (over: Partial<AssistantModulesView>): AssistantModulesView => ({ enabled: [], disabled: [], opt_in: ["personal-todos"], loaded: [], restart_required: false, ...over });
const modules = vi.mocked(getAssistantModules);
const phase = () => host.querySelector("[data-personal-todos-starting]")?.getAttribute("data-personal-todos-starting");
const click = (text: string) => act(() => [...host.querySelectorAll("button")].find((b) => b.textContent === text)!.click());

beforeEach(() => {
  localStorage.clear();
  forgetModuleSwitches();
  vi.useFakeTimers();
  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  forgetModuleSwitches();
  localStorage.clear();
  vi.useRealTimers();
  vi.resetAllMocks();
});

describe("PersonalTodosStarting", () => {
  it("opens Personal To-dos on the selected assistant even when another module needs a restart", async () => {
    modules.mockResolvedValueOnce(view({}));
    act(() => root.render(<PersonalTodosStarting targetManager="personal-manager" />));
    await flush();
    vi.mocked(setAssistantModuleState).mockResolvedValueOnce(view({
      enabled: ["personal-todos"], loaded: ["personal-todos"], disabled: ["cold-module"], restart_required: true,
    }));
    click(t("todos-split.turn_on"));
    await flush();
    expect(setAssistantModuleState).toHaveBeenCalledWith("personal-manager", "personal-todos", "enabled");
    expect(loadRoster).toHaveBeenCalledTimes(1);
    expect(host.textContent).toContain(t("todos-split.checking"));
    expect(restartManager).not.toHaveBeenCalled();
    expect(reconnectNow).not.toHaveBeenCalled();
  });

  it("restarts an older assistant when its receipt does not list Personal To-dos as loaded", async () => {
    modules.mockResolvedValueOnce(view({}));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();
    expect(phase()).toBe("off");
    expect(host.textContent).toContain(t("todos-split.off_title"));
    vi.mocked(setAssistantModuleState).mockResolvedValueOnce(view({
      enabled: ["personal-todos"], loaded: ["another-module"], restart_required: true,
    }));
    vi.mocked(restartManager).mockResolvedValueOnce({ ok: true, manager: "assistant" });
    // offline while it restarts, then up with the module
    modules.mockRejectedValueOnce(new ApiError(503, "offline", { code: "assistant_offline" })).mockResolvedValueOnce(view({ enabled: ["personal-todos"], loaded: ["personal-todos"] }));
    click(t("todos-split.turn_on"));
    await flush();
    expect(setAssistantModuleState).toHaveBeenCalledWith(expect.any(String), "personal-todos", "enabled");
    expect(restartManager).toHaveBeenCalled();
    expect(phase()).toBe("starting");
    expect(host.textContent).toContain(t("todos-split.starting"));
    await act(() => vi.advanceTimersByTimeAsync(4_000));
    await flush();
    expect(reconnectNow).toHaveBeenCalled();
  });

  it("says plainly when the restarted assistant still has no Personal To-dos, with Try again", async () => {
    modules.mockResolvedValue(view({ enabled: ["personal-todos"], restart_required: true }));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();
    expect(phase()).toBe("restart");
    vi.mocked(restartManager).mockResolvedValueOnce({ ok: true, manager: "assistant" });
    click(t("todos-split.restart"));
    await flush();
    await act(() => vi.advanceTimersByTimeAsync(92_000));
    await flush();
    expect(phase()).toBe("failed");
    expect(host.textContent).toContain(t("todos-split.start_timeout"));
    expect(host.textContent).toContain(t("todos-split.retry"));
  });

  it("says why a refused restart did not happen", async () => {
    modules.mockResolvedValueOnce(view({ enabled: ["personal-todos"], restart_required: true }));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();
    vi.mocked(restartManager).mockRejectedValueOnce(new ApiError(409, "quiesced", { code: "manager_quiesced" }));
    click(t("todos-split.restart"));
    await flush();
    expect(phase()).toBe("failed");
    expect(host.textContent).toContain(t("settings-labs.manager_restart_err_quiesced"));
  });

  it("offers a retry if the assistant loads the module but discovery never shows it", async () => {
    modules.mockResolvedValueOnce(view({ enabled: ["personal-todos"], loaded: ["personal-todos"] }));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();
    expect(phase()).toBe("starting");
    await act(() => vi.advanceTimersByTimeAsync(90_000));
    expect(phase()).toBe("failed");
    expect(host.textContent).toContain(t("todos-split.retry"));
  });

  it("tells an assistant too old for it to update", async () => {
    modules.mockRejectedValueOnce(new ApiError(404, "not found", {}));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();
    expect(phase()).toBe("unsupported");
    expect(host.textContent).toContain(t("todos-split.unsupported"));
  });

  it("shows a recoverable browser-hidden notice instead of spinning/reconnecting when loaded on server but hidden here", async () => {
    setModuleSwitchedOff("personal-todos", true);
    modules.mockResolvedValueOnce(view({ enabled: ["personal-todos"], loaded: ["personal-todos"] }));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();

    expect(phase()).toBe("hidden");
    expect(host.textContent).toContain(t("todos-split.hidden_title"));
    expect(host.textContent).toContain(t("todos-split.hidden_detail"));
    expect(reconnectNow).not.toHaveBeenCalled();

    click(t("todos-split.show_here"));
    await flush();
    expect(moduleSwitchedOff("personal-todos")).toBe(false);
    expect(reconnectNow).not.toHaveBeenCalled();
    expect(restartManager).not.toHaveBeenCalled();
  });

  it("offers Turn On for an explicitly disabled module and clears the browser hide on enable", async () => {
    setModuleSwitchedOff("personal-todos", true);
    modules.mockResolvedValueOnce(view({ disabled: ["personal-todos"], loaded: [] }));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();

    expect(phase()).toBe("off");

    vi.mocked(setAssistantModuleState).mockResolvedValueOnce(view({ enabled: ["personal-todos"], restart_required: true }));
    vi.mocked(restartManager).mockResolvedValueOnce({ ok: true, manager: "assistant" });
    modules.mockResolvedValueOnce(view({ enabled: ["personal-todos"], loaded: ["personal-todos"] }));

    click(t("todos-split.turn_on"));
    await flush();
    expect(moduleSwitchedOff("personal-todos")).toBe(false);
    expect(restartManager).toHaveBeenCalled();
  });

  it("clears browser-local hide on restart when module is saved on but not yet loaded", async () => {
    setModuleSwitchedOff("personal-todos", true);
    modules.mockResolvedValueOnce(view({ enabled: ["personal-todos"], restart_required: true }));
    act(() => root.render(<PersonalTodosStarting />));
    await flush();

    expect(phase()).toBe("restart");
    vi.mocked(restartManager).mockResolvedValueOnce({ ok: true, manager: "assistant" });
    modules.mockResolvedValueOnce(view({ enabled: ["personal-todos"], loaded: ["personal-todos"] }));

    click(t("todos-split.restart"));
    await flush();
    expect(moduleSwitchedOff("personal-todos")).toBe(false);
    expect(restartManager).toHaveBeenCalled();
  });

  it("drops stale waitForStart errors after manager switch or timeout and blocks duplicate turnOn/restart/retry clicks", async () => {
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

    // 1. Stale waitForStart poll rejection from mgr-a must NOT overwrite mgr-b's phase.
    const pollGateA = deferred<AssistantModulesView>();
    modules.mockImplementation((mgr: string) => {
      if (mgr === "mgr-a") {
        // First call returns 503 (offline -> enters waitForStart), second call is the poll inside waitForStart.
        return modules.mock.calls.filter((c) => c[0] === "mgr-a").length === 1
          ? Promise.reject(new ApiError(503, "offline", { code: "assistant_offline" }))
          : pollGateA.promise;
      }
      return Promise.resolve(view({ enabled: ["personal-todos"], restart_required: true }));
    });

    act(() => root.render(<PersonalTodosStarting targetManager="mgr-a" />));
    await flush();
    expect(phase()).toBe("starting");
    // Advance 2s so waitForStart issues getAssistantModules("mgr-a") which hangs on pollGateA.
    await act(async () => { await vi.advanceTimersByTimeAsync(2_000); });
    expect(modules.mock.calls.filter((c) => c[0] === "mgr-a")).toHaveLength(2);

    // Switch to mgr-b: mgr-b resolves cleanly to "restart".
    act(() => root.render(<PersonalTodosStarting targetManager="mgr-b" />));
    await flush();
    expect(phase()).toBe("restart");

    // Reject mgr-a's stale waitForStart poll with 500: mgr-b MUST remain in "restart", NOT flip to "failed"!
    await act(async () => pollGateA.reject(new ApiError(500, "mgr-a crashed", {})));
    await flush();
    expect(phase()).toBe("restart");
    expect(host.textContent).not.toContain("mgr-a crashed");

    // 2. Synchronous double-click on Restart must issue only ONE restartManager call.
    const restartGate = deferred<{ ok: boolean; manager: string }>();
    vi.mocked(restartManager).mockImplementation(() => restartGate.promise);
    const restartBtn = [...host.querySelectorAll("button")].find((b) => b.textContent === t("todos-split.restart"))!;
    await act(async () => {
      clickSync(restartBtn);
      clickSync(restartBtn);
    });
    expect(restartManager).toHaveBeenCalledTimes(1);

    // 3. Switch to mgr-c ("off"): synchronous double-click on Turn On must issue only ONE setAssistantModuleState call.
    const turnOnGate = deferred<AssistantModulesView>();
    modules.mockResolvedValueOnce(view({}));
    vi.mocked(setAssistantModuleState).mockImplementation(() => turnOnGate.promise);
    act(() => root.render(<PersonalTodosStarting targetManager="mgr-c" />));
    await flush();
    expect(phase()).toBe("off");
    const turnOnBtn = [...host.querySelectorAll("button")].find((b) => b.textContent === t("todos-split.turn_on"))!;
    await act(async () => {
      clickSync(turnOnBtn);
      clickSync(turnOnBtn);
    });
    expect(setAssistantModuleState).toHaveBeenCalledTimes(1);
  });

  it("maintains single-flight actions and manager/run fencing across seeded interleavings", async () => {
    const clickSync = (el: HTMLElement) => {
      el.dispatchEvent(new MouseEvent("click", { bubbles: true, cancelable: true }));
    };
    const mgrs = ["mgr-1", "mgr-2", "mgr-3"] as const;

    const hits = {
      duplicateTurnOnBlocked: 0,
      duplicateRestartBlocked: 0,
      duplicateRetryBlocked: 0,
      stalePollErrorDropped: 0,
      staleMutationDropped: 0,
      abaSwitch: 0,
      unmountSettledSafely: 0,
    };

    for (let seed = 1; seed <= 16; seed++) {
      const rng = createPrng(seed * 8761);

      interface PendingReq {
        kind: "get" | "enable" | "restart";
        manager: string;
        epoch: number;
        resolve: (v: unknown) => void;
        reject: (e: unknown) => void;
      }

      const pending: PendingReq[] = [];
      let mounted = true;
      let activeMgr: string = "mgr-1";
      let prevMgr = "";
      let epoch = 0;
      let enableCalls = 0;
      let restartCalls = 0;
      let getCalls = 0;

      modules.mockImplementation((mgr: string) => {
        getCalls++;
        return new Promise<AssistantModulesView>((resolve, reject) => {
          pending.push({ kind: "get", manager: mgr, epoch, resolve: resolve as (v: unknown) => void, reject });
        });
      });
      vi.mocked(setAssistantModuleState).mockImplementation((mgr: string) => {
        enableCalls++;
        return new Promise<AssistantModulesView>((resolve, reject) => {
          pending.push({ kind: "enable", manager: mgr, epoch, resolve: resolve as (v: unknown) => void, reject });
        });
      });
      vi.mocked(restartManager).mockImplementation((mgr: string) => {
        restartCalls++;
        return new Promise<{ ok: boolean; manager: string }>((resolve, reject) => {
          pending.push({ kind: "restart", manager: mgr, epoch, resolve: resolve as (v: unknown) => void, reject });
        });
      });

      act(() => root.render(<PersonalTodosStarting targetManager={activeMgr} />));
      await flush();

      const settle = async (idx: number) => {
        const [item] = pending.splice(idx, 1);
        if (!item) return;
        const stale = !mounted || item.epoch !== epoch || item.manager !== activeMgr;
        const beforePhase = mounted ? phase() : null;
        const roll = rng.next();

        await act(async () => {
          if (item.kind === "get") {
            if (roll < 0.25) item.reject(new ApiError(500, `stale-err-${item.manager}`, {}));
            else if (roll < 0.5) item.reject(new ApiError(503, "offline", { code: "assistant_offline" }));
            else if (roll < 0.75) item.resolve(view({}));
            else item.resolve(view({ enabled: ["personal-todos"], restart_required: true }));
          } else if (item.kind === "enable") {
            if (roll < 0.35) item.reject(new ApiError(500, `enable-err-${item.manager}`, {}));
            else item.resolve(view({ enabled: ["personal-todos"], restart_required: true }));
          } else {
            if (roll < 0.35) item.reject(new ApiError(409, "quiesced", { code: "manager_quiesced" }));
            else item.resolve({ ok: true, manager: item.manager });
          }
        });
        await flush();

        if (!mounted) {
          hits.unmountSettledSafely++;
        } else if (stale) {
          expect(phase(), `seed=${seed}: stale ${item.kind} from ${item.manager} mutated ${activeMgr}'s phase`).toBe(beforePhase);
          if (item.kind === "get") hits.stalePollErrorDropped++;
          else hits.staleMutationDropped++;
        }
      };

      for (let step = 0; step < 16; step++) {
        if (seed % 2 === 0 && step >= 8 && pending.length > 0) break;
        const curPhase = phase();
        const roll = rng.next();

        if (curPhase === "off" && roll < 0.65) {
          const btn = [...host.querySelectorAll("button")].find((b) => b.textContent === t("todos-split.turn_on"))!;
          const before = enableCalls;
          await act(async () => {
            clickSync(btn);
            clickSync(btn);
          });
          expect(enableCalls).toBe(before + 1);
          hits.duplicateTurnOnBlocked++;
        } else if (curPhase === "restart" && roll < 0.65) {
          const btn = [...host.querySelectorAll("button")].find((b) => b.textContent === t("todos-split.restart"))!;
          const before = restartCalls;
          await act(async () => {
            clickSync(btn);
            clickSync(btn);
          });
          expect(restartCalls).toBe(before + 1);
          hits.duplicateRestartBlocked++;
        } else if (curPhase === "failed" && roll < 0.65) {
          const btn = [...host.querySelectorAll("button")].find((b) => b.textContent === t("todos-split.retry"))!;
          const before = getCalls;
          await act(async () => {
            clickSync(btn);
            clickSync(btn);
          });
          expect(getCalls).toBe(before + 1);
          hits.duplicateRetryBlocked++;
        } else if (roll < 0.3) {
          const others = mgrs.filter((m) => m !== activeMgr);
          const next = prevMgr && prevMgr !== activeMgr && rng.bool(0.5) ? prevMgr : rng.pick(others);
          if (next === prevMgr) hits.abaSwitch++;
          prevMgr = activeMgr;
          activeMgr = next;
          epoch++;
          act(() => root.render(<PersonalTodosStarting targetManager={activeMgr} />));
          await flush();
        } else if (curPhase === "starting" && pending.every((p) => p.epoch !== epoch)) {
          await act(async () => { await vi.advanceTimersByTimeAsync(2_000); });
          await flush();
        } else if (pending.length > 0) {
          const staleIdx = pending.findIndex((p) => p.epoch !== epoch);
          await settle(staleIdx >= 0 && rng.bool(0.55) ? staleIdx : rng.int(pending.length));
        }
      }

      if (pending.length > 0) {
        mounted = false;
        act(() => root.unmount());
        while (pending.length > 0) await settle(0);
      } else {
        mounted = false;
        act(() => root.unmount());
      }
      root = createRoot(host);
    }

    expect(hits.duplicateTurnOnBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateRestartBlocked).toBeGreaterThanOrEqual(4);
    expect(hits.duplicateRetryBlocked).toBeGreaterThanOrEqual(3);
    expect(hits.stalePollErrorDropped).toBeGreaterThanOrEqual(4);
    expect(hits.abaSwitch).toBeGreaterThanOrEqual(3);
    expect(hits.unmountSettledSafely).toBeGreaterThanOrEqual(3);
  });
});

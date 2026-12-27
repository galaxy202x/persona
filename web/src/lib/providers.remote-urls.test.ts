import { describe, expect, it } from "vitest";
import {
  connectProblems,
  formFromView,
  formModel,
  formProblems,
  isLoopbackBaseUrl,
  machineBaseUrlProblems,
  newForm,
  probeBody,
  providerBody,
  remoteBaseUrlProblem,
  type ProviderForm,
  type ProviderView,
} from "./providers";

const ready = (over: Partial<ProviderForm> = {}): ProviderForm => ({
  ...newForm(),
  name: "gate",
  base_url: "http://127.0.0.1:8088",
  api_key: "sk-test",
  models: [formModel({ id: "m1" })],
  model: "m1",
  ...over,
});

const stored: ProviderView = {
  name: "gate",
  kind: "launcher",
  agent: "claude",
  api: "messages",
  base_url: "http://127.0.0.1:8088",
  model: "m1",
  models: [{ id: "m1" }],
  has_key: true,
  auth: "bearer",
  remote_base_url: "https://gw.example.com",
  machine_base_urls: {
    work: "https://gw-work.example.com",
    "ghost-offline": "http://198.51.100.20:8088",
  },
};

describe("isLoopbackBaseUrl", () => {
  it("matches server loopbackBase rules across IPv4 loopback, localhost, subdomains and IPv6 ::1", () => {
    const cases: [string, boolean][] = [
      ["http://127.0.0.1:8088", true],
      ["http://127.1.2.3", true],
      ["http://localhost:8088/", true],
      ["http://gw.localhost", true],
      ["http://[::1]:8088", true],
      ["http://[0:0:0:0:0:0:0:1]:8088", true],
      ["https://LOCALHOST.:443/api", true],
      ["https://gw.example.com", false],
      ["http://198.51.100.10:8088", false],
      ["http://203.0.113.1", false],
      ["", false],
      ["not a url", false],
      ["https://127.0.0.1.example.com", false],
      ["ftp://127.0.0.1:8088", false],
    ];
    for (const [url, want] of cases) {
      expect(isLoopbackBaseUrl(url), url).toBe(want);
    }
  });
});

describe("remote_base_url and machine_base_urls form state & payload", () => {
  it("hydrates remote_base_url and machine_base_urls (including unknown machine IDs) from ProviderView", () => {
    const form = formFromView(stored);
    expect(form.remote_base_url).toBe("https://gw.example.com");
    expect(form.machine_base_urls).toEqual([
      { machine_id: "ghost-offline", url: "http://198.51.100.20:8088" },
      { machine_id: "work", url: "https://gw-work.example.com" },
    ]);
  });

  it("omits empty remote_base_url and machine_base_urls on POST, and trims values when present", () => {
    const plain = providerBody(ready(), null);
    expect(plain).not.toHaveProperty("remote_base_url");
    expect(plain).not.toHaveProperty("machine_base_urls");

    const withRemote = providerBody(
      ready({
        remote_base_url: "  https://gw.example.com  ",
        machine_base_urls: [{ machine_id: " mac ", url: "  http://198.51.100.5:8088  " }],
      }),
      null,
    );
    expect(withRemote.remote_base_url).toBe("https://gw.example.com");
    expect(withRemote.machine_base_urls).toEqual({ mac: "http://198.51.100.5:8088" });
  });

  it("omits unchanged remote URLs on PUT so unknown/offline machine_base_urls are preserved", () => {
    const opened = formFromView(stored);
    const body = providerBody(opened, stored);
    expect(body).not.toHaveProperty("remote_base_url");
    expect(body).not.toHaveProperty("machine_base_urls");
  });

  it("sends minimal patch map on PUT for added, edited, and removed machine_base_urls while preserving untouched ones", () => {
    const opened = formFromView(stored);
    const edited: ProviderForm = {
      ...opened,
      remote_base_url: "  https://gw-new.example.com  ",
      machine_base_urls: [
        // untouched unknown machine stays in form, should NOT be sent in patch
        { machine_id: "ghost-offline", url: "http://198.51.100.20:8088" },
        // work removed, mac added
        { machine_id: "mac", url: "  https://mac-tunnel.example.com  " },
      ],
    };
    const body = providerBody(edited, stored);
    expect(body.remote_base_url).toBe("https://gw-new.example.com");
    expect(body.machine_base_urls).toEqual({
      mac: "https://mac-tunnel.example.com",
      work: "",
    });
  });

  it("sends explicit empty strings when clearing remote_base_url and all machine_base_urls on PUT", () => {
    const opened = formFromView(stored);
    const cleared: ProviderForm = {
      ...opened,
      remote_base_url: "   ",
      machine_base_urls: [],
    };
    const body = providerBody(cleared, stored);
    expect(body.remote_base_url).toBe("");
    expect(body.machine_base_urls).toEqual({
      "ghost-offline": "",
      work: "",
    });
  });

  it("treats emptying the URL of an already-saved machine override row as a clear on PUT", () => {
    const opened = formFromView(stored);
    const emptiedWork: ProviderForm = {
      ...opened,
      machine_base_urls: opened.machine_base_urls.map((r) => (r.machine_id === "work" ? { ...r, url: "" } : r)),
    };
    const savedIds = new Set(Object.keys(stored.machine_base_urls ?? {}));
    expect(formProblems(emptiedWork, false, true, false, false, savedIds).connect).toBe("");
    expect(providerBody(emptiedWork, stored).machine_base_urls).toEqual({ work: "" });
  });

  it("never alters probeBody when remote_base_url or machine_base_urls are set", () => {
    const f = ready({
      remote_base_url: "https://gw.example.com",
      machine_base_urls: [{ machine_id: "mac", url: "https://mac.example.com" }],
    });
    expect(probeBody(f, null, "m1")).not.toHaveProperty("remote_base_url");
    expect(probeBody(f, null, "m1")).not.toHaveProperty("machine_base_urls");
  });
});

describe("remote_base_url and machine_base_urls validation", () => {
  it("validates remote_base_url scheme, host, and forbidden URL parts", () => {
    expect(remoteBaseUrlProblem("")).toBe("");
    expect(remoteBaseUrlProblem("   ")).toBe("");
    expect(remoteBaseUrlProblem("https://gw.example.com")).toBe("");
    expect(remoteBaseUrlProblem("  http://198.51.100.10:8088  ")).toBe("");
    expect(remoteBaseUrlProblem("ftp://gw.example.com")).not.toBe("");
    expect(remoteBaseUrlProblem("not-a-url")).not.toBe("");
    expect(remoteBaseUrlProblem("https://user:pw@gw.example.com")).not.toBe("");
    expect(remoteBaseUrlProblem("https://gw.example.com?token=1")).not.toBe("");
    expect(remoteBaseUrlProblem("https://gw.example.com#frag")).not.toBe("");
  });

  it("validates machine_base_urls for empty machine key, duplicate computer, and invalid or missing URL", () => {
    const rows = [
      { machine_id: "", url: "https://a.example.com" },
      { machine_id: "mac", url: "ftp://bad.example.com" },
      { machine_id: "work", url: "https://work1.example.com" },
      { machine_id: " work ", url: "https://work2.example.com" },
      { machine_id: "dev", url: "" },
    ];
    const problems = machineBaseUrlProblems(rows);
    expect(problems[0].machine).toBeTruthy();
    expect(problems[0].url).toBeFalsy();
    expect(problems[1].machine).toBeFalsy();
    expect(problems[1].url).toBeTruthy();
    expect(problems[2].machine).toBeTruthy();
    expect(problems[3].machine).toBeTruthy();
    expect(problems[4].machine).toBeFalsy();
    expect(problems[4].url).toBeTruthy();
  });

  it("blocks Connect/Save on invalid remote URLs without blocking hub reachability probes", () => {
    const badRemote = ready({ remote_base_url: "ftp://bad.example.com" });
    const p1 = formProblems(badRemote, true);
    expect(p1.connect).not.toBe("");
    expect(p1.reach).toBe("");
    expect(connectProblems(badRemote, true).remote_base_url).not.toBe("");

    const badMachine = ready({ machine_base_urls: [{ machine_id: "mac", url: "nope" }] });
    const p2 = formProblems(badMachine, true);
    expect(p2.connect).not.toBe("");
    expect(p2.reach).toBe("");
    expect(connectProblems(badMachine, true).machine_base_urls).not.toBe("");
  });
});

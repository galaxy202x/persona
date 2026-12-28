// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import { IntegrationDetail } from "../../test/legacy-integration-detail";
import { setPairedToken } from "../../lib/api";
import type { HubExtensionDetail } from "../../lib/extensions";
import type { HealthClaimView, HealthMigrationPreflightReport } from "../../lib/health-claim";
import { resetManagerChoice } from "../../lib/manager-choice";
import { setRoster } from "../../lib/managers";

vi.mock("../../ui/atoms", async (original) => ({ ...(await original<typeof import("../../ui/atoms")>()), toast: vi.fn() }));
(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

let host: HTMLDivElement;
let root: Root;
let requests: { url: string; method: string; body: unknown; manager: string | null }[];
let detail: HubExtensionDetail;
let statusResponse: { status: number; body: unknown };
let preflightResponse: { status: number; body: unknown };
let recoveryResponse: { status: number; body: unknown };
let executeResponse: { status: number; body: unknown };
let resumeResponse: { status: number; body: unknown };
let abortResponse: { status: number; body: unknown };

const ROSTER = { default: "assistant", managers: [{ id: "assistant", name: "Example assistant", builtin: true, online: true }] };

const OFFICIAL_HEALTH: HubExtensionDetail = {
  id: "health",
  name: "Health",
  kind: "process",
  source: "installed",
  status: "running",
  version: "1.2.0",
  enabled: true,
  origin: "market:official/health",
  auto_upgrade: true,
};

const HASHED_OFFICIAL_HEALTH: HubExtensionDetail = {
  ...OFFICIAL_HEALTH,
  market: "a1b2c3d4e5",
  origin: "market:a1b2c3d4e5/health",
  market_signature: { state: "official", key_id: "0123456789abcdef" },
};

const RETIRED_KEY_HEALTH: HubExtensionDetail = {
  ...HASHED_OFFICIAL_HEALTH,
  official_package: true,
  market_signature: { state: "market_invalid", key_id: "fedcba9876543210" },
};

const BASE_TARGET = {
  extension: "health",
  storage_key: "official/health",
  space_id: "space-health-1",
  plugin_id: "health",
  public_id: "health",
  installation_id: "inst-1",
  installation_generation: 1735123456789000,
  package_version: "1.2.0",
  package_digest: "sha256:pkg-digest-1234567890abcdef",
};

const BASE_LEGACY_VIEW: HealthClaimView = {
  extension_id: "health",
  state: "LEGACY",
  epoch: 3,
  manager_id: "assistant",
  installation: {
    target: BASE_TARGET,
    official: true,
    signed: true,
    remote: false,
    grants_complete: true,
    contributions_complete: true,
    converter_supported: true,
    supported_formats: [1],
  },
  claim_available: true,
  migration_tables: ["entries", "strength_sets", "archive_samples", "goals"],
};

function makePreflight(overrides: Partial<HealthMigrationPreflightReport> = {}): HealthMigrationPreflightReport {
  return {
    ok: true,
    format_version: 1,
    manager_id: "assistant",
    epoch: 3,
    target: BASE_TARGET,
    grants_digest: "sha256:grants-digest",
    source_digest: "sha256:source-digest-001",
    source_rows: 0,
    empty_source: true,
    source_relation_bytes: 0,
    database_bytes: 4 << 20,
    available_bytes: 10 << 30,
    required_free_bytes: 64 << 20,
    unknown_tells: 0,
    held_archive_reconcile: 0,
    active_target_spaces: 0,
    checks: [
      { id: "authority_legacy", passed: true },
      { id: "official_signed_local_package", passed: true },
      { id: "recoverable_protected_backup", passed: true },
      { id: "capacity", passed: true },
    ],
    digest: "sha256:preflight-valid-digest",
    ...overrides,
  };
}

const CLAIMED_VIEW: HealthClaimView = {
  ...BASE_LEGACY_VIEW,
  state: "CLAIMED",
  epoch: 4,
  claim_available: false,
  target: {
    extension: "health",
    storage_key: "official/health",
    space_id: "space-health-1",
    installation_generation: 1735123456789000,
  },
  claim_evidence: {
    package_version: "1.2.0",
    package_digest: "sha256:pkg-digest-1234567890abcdef",
  },
  run: {
    migration_id: "hm4_completed_run_01",
    phase: "CLAIMED",
    epoch: 3,
    last_batch_index: 4,
    record_count: 128,
    tables: ["entries", "strength_sets", "archive_samples"],
    source_digest: "sha256:source-digest-001",
    verification_digest: "sha256:verify-digest-002",
    target_digest: "sha256:target-digest-003",
  },
};

const FROZEN_VIEW: HealthClaimView = {
  ...BASE_LEGACY_VIEW,
  state: "FROZEN",
  epoch: 4,
  claim_available: false,
  run: {
    migration_id: "hm4_paused_run_99",
    phase: "VERIFIED",
    epoch: 4,
    last_batch_index: 2,
    record_count: 42,
    tables: ["entries", "strength_sets"],
    failure_stage: "claim",
    error_class: "transient_conflict",
    source_digest: "sha256:source-frozen-01",
    verification_digest: "sha256:verify-frozen-02",
  },
  recovery: {
    migration_id: "hm4_paused_run_99",
    epoch: 4,
    authority_state: "FROZEN",
    phase: "VERIFIED",
    space_id: "space-health-1",
    installation_generation: 1735123456789000,
    package_version: "1.2.0",
    package_digest: "sha256:pkg-digest-1234567890abcdef",
    grant_digest: "sha256:grants-digest",
    last_batch_index: 2,
    record_count: 42,
    failure_stage: "claim",
    error_class: "transient_conflict",
    cleaned: false,
    allowed_directions: ["claim_after_head_recheck", "explicit_abort_if_isolation_proof_matches"],
  },
  recovery_guidance: ["claim_after_head_recheck", "explicit_abort_if_isolation_proof_matches"],
};

const reply = (status: number, body: unknown) => ({
  ok: status >= 200 && status < 300,
  status,
  text: async () => JSON.stringify(body),
  headers: new Headers({ "Content-Type": "application/json" }),
});

const flush = async () => {
  for (let i = 0; i < 14; i++) {
    await act(async () => {
      await Promise.resolve();
    });
  }
};

function renderDetail(next: HubExtensionDetail = OFFICIAL_HEALTH, { offline = false } = {}) {
  detail = next;
  setRoster({
    ...ROSTER,
    managers: [{ ...ROSTER.managers[0], online: !offline }],
  });
  act(() => root.render(<IntegrationDetail target={{ kind: "extension", id: next.id, manager: "assistant" }} />));
}

function claimDisclosureButton() {
  return host.querySelector<HTMLButtonElement>('[data-testid="health-claim-disclosure"] > button');
}

function claimRequests() {
  return requests.filter((r) => r.url.includes("/-/health-claim"));
}

beforeEach(() => {
  setPairedToken("synthetic-health-claim-token");
  detail = OFFICIAL_HEALTH;
  requests = [];
  statusResponse = { status: 200, body: BASE_LEGACY_VIEW };
  preflightResponse = { status: 200, body: { ...BASE_LEGACY_VIEW, preflight: makePreflight() } };
  recoveryResponse = {
    status: 200,
    body: {
      migration_id: "hm4_paused_run_99",
      recovery: FROZEN_VIEW.recovery,
      guidance: ["claim_after_head_recheck", "explicit_abort_if_isolation_proof_matches"],
    },
  };
  executeResponse = { status: 200, body: { ok: true, claim: CLAIMED_VIEW } };
  resumeResponse = { status: 200, body: { ok: true, claim: CLAIMED_VIEW } };
  abortResponse = {
    status: 200,
    body: {
      ok: true,
      recovery: { ...FROZEN_VIEW.recovery, authority_state: "LEGACY", phase: "ABORTED", cleaned: true },
      guidance: ["legacy_authority_restored", "retry_from_new_preflight"],
    },
  };
  resetManagerChoice();
  setRoster(ROSTER);

  vi.stubGlobal("fetch", vi.fn(async (url: string, init?: RequestInit) => {
    const method = (init?.method || "GET").toUpperCase();
    let parsedBody: unknown = undefined;
    if (typeof init?.body === "string" && init.body) {
      try {
        parsedBody = JSON.parse(init.body);
      } catch {
        parsedBody = init.body;
      }
    }
    requests.push({
      url,
      method,
      body: parsedBody,
      manager: new Headers(init?.headers).get("X-Persona-Manager"),
    });
    if (url.endsWith("/-/upgrades")) return reply(200, { auto: true });
    if (url.includes("/-/health-claim/preflight")) return reply(preflightResponse.status, preflightResponse.body);
    if (url.includes("/-/health-claim/recovery")) return reply(recoveryResponse.status, recoveryResponse.body);
    if (url.includes("/-/health-claim/resume") && method === "POST") return reply(resumeResponse.status, resumeResponse.body);
    if (url.includes("/-/health-claim/abort") && method === "POST") return reply(abortResponse.status, abortResponse.body);
    if (url.includes("/-/health-claim") && method === "POST") return reply(executeResponse.status, executeResponse.body);
    if (url.includes("/-/health-claim") && method === "GET") return reply(statusResponse.status, statusResponse.body);
    return reply(200, detail);
  }));

  host = document.createElement("div");
  document.body.append(host);
  root = createRoot(host);
});

afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.unstubAllGlobals();
  setRoster(null);
  resetManagerChoice();
});

describe("HealthClaimSection", () => {
  it.each([
    { label: "non-health extension", ext: { ...OFFICIAL_HEALTH, id: "example-extension", name: "Example", origin: "market:official/example-extension" } },
    { label: "built-in health", ext: { ...OFFICIAL_HEALTH, source: "builtin", origin: undefined } },
    { label: "third-party market health", ext: { ...OFFICIAL_HEALTH, origin: "market:thirdparty/health" } },
    { label: "signed third-party health", ext: { ...OFFICIAL_HEALTH, origin: "market:thirdparty/health", market: "thirdparty", market_signature: { state: "signed", key_id: "abcdef1234567890" } } },
    { label: "spoofed official market id with non-official signature", ext: { ...OFFICIAL_HEALTH, origin: "market:official/health", market: "official", market_signature: { state: "market_invalid" } } },
    { label: "manager-rejected health with an official market signature", ext: { ...HASHED_OFFICIAL_HEALTH, official_package: false } },
    { label: "manager-rejected health with the legacy official market id", ext: { ...OFFICIAL_HEALTH, origin: undefined, market: "official", official_package: false } },
    { label: "local file health", ext: { ...OFFICIAL_HEALTH, origin: "file:/tmp/health.tar.gz" } },
    { label: "attached health", ext: { ...RETIRED_KEY_HEALTH, attached: { online: true } } },
  ])("renders nothing and makes zero claim requests for $label", async ({ ext }) => {
    renderDetail(ext);
    await flush();
    expect(claimDisclosureButton()).toBeNull();
    expect(claimRequests()).toEqual([]);
  });

  it("hides takeover UI for disabled official health in LEGACY state without issuing POST", async () => {
    statusResponse = { status: 200, body: BASE_LEGACY_VIEW };
    renderDetail({ ...OFFICIAL_HEALTH, enabled: false });
    await flush();
    expect(claimDisclosureButton()).toBeNull();
    expect(claimRequests()).toHaveLength(1);
    expect(claimRequests()[0].method).toBe("GET");
  });

  it("surfaces FROZEN recovery for a disabled retired-key installation with an invalid catalog signature", async () => {
    statusResponse = { status: 200, body: FROZEN_VIEW };
    renderDetail({ ...RETIRED_KEY_HEALTH, enabled: false });
    await flush();

    expect(claimDisclosureButton()!.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-health-claim-frozen]")).not.toBeNull();
    expect(host.querySelector("[data-health-claim-guidance]")?.textContent).toContain("数据校验已通过");
    expect(host.querySelector<HTMLButtonElement>('[data-testid="health-claim-resume-btn"]')!.disabled).toBe(false);
    expect(host.querySelector<HTMLButtonElement>('[data-testid="health-claim-abort-open-btn"]')!.disabled).toBe(false);

    // Owner can safely abort back to LEGACY from disabled FROZEN state, after which the section hides again.
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="health-claim-abort-open-btn"]')!.click());
    await flush();
    statusResponse = { status: 200, body: { ...BASE_LEGACY_VIEW, epoch: 5 } };
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-claim-abort-confirm-btn"]')!.click());
    await flush();

    expect(claimRequests().some((r) => r.method === "POST" && r.url.includes("/abort"))).toBe(true);
    expect(claimDisclosureButton()).toBeNull();
  });

  it("allows resuming a FROZEN migration while official health is disabled", async () => {
    statusResponse = { status: 200, body: FROZEN_VIEW };
    renderDetail({ ...OFFICIAL_HEALTH, enabled: false });
    await flush();

    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="health-claim-resume-btn"]')!.click());
    await flush();
    const resumeReq = claimRequests().find((r) => r.method === "POST" && r.url.includes("/resume"))!;
    expect(resumeReq.body).toEqual({ migration_id: "hm4_paused_run_99" });
    expect(claimDisclosureButton()).toBeNull();
  });

  it.each([
    { name: "403 owner_credential_required", status: 403, body: { code: "owner_credential_required", error: "forbidden" } },
    { name: "404 not_found", status: 404, body: { code: "not_found", error: "not found" } },
    { name: "409 not_claimed_module", status: 409, body: { code: "not_claimed_module", error: "not claimed" } },
  ])("stays silent without error noise when status endpoint returns $name", async ({ status, body }) => {
    statusResponse = { status, body };
    renderDetail(OFFICIAL_HEALTH);
    await flush();
    expect(claimDisclosureButton()).toBeNull();
    expect(host.querySelector('[role="alert"]')).toBeNull();
    expect(claimRequests().every((r) => r.method === "GET")).toBe(true);
  });

  it("never triggers POST on open, shows empty-space preflight without backup, and requires two-step confirmation", async () => {
    renderDetail(OFFICIAL_HEALTH);
    await flush();

    // Default zero-change: only read-only GET on mount, collapsed in LEGACY.
    expect(claimRequests()).toHaveLength(1);
    expect(claimRequests()[0].method).toBe("GET");
    const disclosureBtn = claimDisclosureButton()!;
    expect(disclosureBtn).not.toBeNull();
    expect(disclosureBtn.getAttribute("aria-expanded")).toBe("false");
    expect(disclosureBtn.textContent).toContain("Health 数据接管");
    expect(disclosureBtn.textContent).toContain("健康功能停用中，接管后恢复");

    // Expand section: takeover button is disabled before preflight.
    act(() => disclosureBtn.click());
    await flush();
    const startBtn = host.querySelector<HTMLButtonElement>('[data-testid="health-claim-open-confirm-btn"]')!;
    expect(startBtn.disabled).toBe(true);

    // Run read-only preflight check.
    const preflightBtn = host.querySelector<HTMLButtonElement>('[data-testid="health-claim-preflight-btn"]')!;
    await act(async () => preflightBtn.click());
    await flush();
    expect(claimRequests().every((r) => r.method === "GET")).toBe(true);
    expect(host.querySelector("[data-health-claim-empty-source]")?.textContent).toContain("无需提前备份");
    expect(host.querySelector("[data-health-claim-backup-form]")).toBeNull();
    expect(startBtn.disabled).toBe(false);

    // Clicking takeover opens secondary confirmation dialog (still no POST).
    act(() => startBtn.click());
    await flush();
    expect(claimRequests().some((r) => r.method === "POST")).toBe(false);
    const dialog = document.querySelector('[role="dialog"]')!;
    expect(dialog).not.toBeNull();
    expect(dialog.textContent).toContain("无法回退");
    const submitBtn = dialog.querySelector<HTMLButtonElement>('[data-testid="health-claim-confirm-submit-btn"]')!;
    const ackBox = dialog.querySelector<HTMLInputElement>('[data-testid="health-claim-confirm-checkbox"]')!;
    expect(submitBtn.disabled).toBe(true);

    // Check acknowledgment box and confirm.
    act(() => ackBox.click());
    expect(submitBtn.disabled).toBe(false);
    await act(async () => submitBtn.click());
    await flush();

    const post = claimRequests().find((r) => r.method === "POST")!;
    expect(post).toBeDefined();
    expect(post.url).toContain("/extensions/health/-/health-claim");
    const body = post.body as Record<string, unknown>;
    expect(body.preflight_digest).toBe("sha256:preflight-valid-digest");
    expect(typeof body.confirmation_token).toBe("string");
    expect((body.confirmation_token as string).length).toBeGreaterThanOrEqual(32);
    expect((body.confirmation_token as string).trim()).toBe(body.confirmation_token);
    expect(typeof body.owner_assurance).toBe("string");
    expect((body.owner_assurance as string).length).toBeGreaterThanOrEqual(8);

    // UI transitions to CLAIMED.
    expect(host.querySelector('[data-health-claim-state="CLAIMED"]')).not.toBeNull();
    expect(host.textContent).toContain("已由官方 Health 扩展接管");
  });

  it("uses settings-and-related-data copy instead of 0 records when empty_source is false and source_rows is 0", async () => {
    preflightResponse = {
      status: 200,
      body: {
        ...BASE_LEGACY_VIEW,
        claim_available: true,
        preflight: makePreflight({
          ok: true,
          empty_source: false,
          source_rows: 0,
          source_relation_bytes: 16384,
        }),
      },
    };

    renderDetail(OFFICIAL_HEALTH);
    await flush();
    act(() => claimDisclosureButton()!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="health-claim-preflight-btn"]')!.click());
    await flush();

    const inventory = host.querySelector("[data-health-claim-inventory]")!;
    expect(inventory.textContent).toContain("设置与关联数据");
    expect(inventory.textContent).not.toContain("0 条记录");

    act(() => host.querySelector<HTMLButtonElement>('[data-testid="health-claim-open-confirm-btn"]')!.click());
    await flush();
    const dialog = document.querySelector('[role="dialog"]')!;
    expect(dialog.textContent).toContain("已有的 Health 设置与关联数据");
    expect(dialog.textContent).not.toContain("0 条");
  });

  it("shows inventory, blockers, and backup inputs when preflight fails on non-empty legacy data", async () => {
    preflightResponse = {
      status: 200,
      body: {
        ...BASE_LEGACY_VIEW,
        claim_available: false,
        blockers: ["recoverable_protected_backup", "capacity"],
        preflight: makePreflight({
          ok: false,
          empty_source: false,
          source_rows: 1280,
          source_relation_bytes: 5 << 20,
          available_bytes: 32 << 20,
          required_free_bytes: 80 << 20,
          checks: [
            { id: "authority_legacy", passed: true },
            { id: "recoverable_protected_backup", passed: false },
            { id: "capacity", passed: false },
          ],
          failed_checks: ["recoverable_protected_backup", "capacity"],
        }),
      },
    };

    renderDetail(OFFICIAL_HEALTH);
    await flush();
    act(() => claimDisclosureButton()!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="health-claim-preflight-btn"]')!.click());
    await flush();

    expect(host.querySelector("[data-health-claim-inventory]")?.textContent).toContain("1,280 条记录");
    expect(host.querySelector('[data-health-claim-check="capacity"]')?.getAttribute("data-passed")).toBe("false");
    expect(host.querySelector('[data-health-claim-check="recoverable_protected_backup"]')?.getAttribute("data-passed")).toBe("false");
    expect(host.querySelector<HTMLButtonElement>('[data-testid="health-claim-open-confirm-btn"]')!.disabled).toBe(true);

    // Fill backup evidence and re-check with backup query parameters.
    const backupForm = host.querySelector("[data-health-claim-backup-form]")!;
    expect(backupForm).not.toBeNull();
    const inputs = backupForm.querySelectorAll<HTMLInputElement>('input[type="text"]');
    const checks = backupForm.querySelectorAll<HTMLInputElement>('input[type="checkbox"]');
    act(() => {
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(inputs[0], "bkp-2026-01");
      inputs[0].dispatchEvent(new Event("input", { bubbles: true }));
      Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, "value")!.set!.call(inputs[1], "sha256:backup-digest-ok");
      inputs[1].dispatchEvent(new Event("input", { bubbles: true }));
      checks[0].click();
      checks[1].click();
    });
    await flush();

    preflightResponse = {
      status: 200,
      body: {
        ...BASE_LEGACY_VIEW,
        claim_available: true,
        preflight: makePreflight({
          ok: true,
          empty_source: false,
          source_rows: 1280,
          source_relation_bytes: 5 << 20,
          available_bytes: 512 << 20,
          required_free_bytes: 80 << 20,
        }),
      },
    };

    const recheckBtn = host.querySelector<HTMLButtonElement>('[data-testid="health-claim-recheck-backup-btn"]')!;
    await act(async () => recheckBtn.click());
    await flush();

    const lastPreflight = claimRequests().filter((r) => r.url.includes("/preflight")).at(-1)!;
    expect(lastPreflight.url).toContain("backup_id=bkp-2026-01");
    expect(lastPreflight.url).toContain("backup_digest=sha256%3Abackup-digest-ok");
    expect(lastPreflight.url).toContain("backup_verified=1");
    expect(lastPreflight.url).toContain("backup_protected=1");
    const openConfirm = host.querySelector<HTMLButtonElement>('[data-testid="health-claim-open-confirm-btn"]')!;
    expect(openConfirm.disabled).toBe(false);

    // Confirming takeover sends the verified backup evidence along with preflight digest.
    act(() => openConfirm.click());
    await flush();
    act(() => document.querySelector<HTMLInputElement>('[data-testid="health-claim-confirm-checkbox"]')!.click());
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-claim-confirm-submit-btn"]')!.click());
    await flush();
    const post = claimRequests().find((r) => r.method === "POST")!;
    expect((post.body as Record<string, unknown>).backup).toEqual({
      id: "bkp-2026-01",
      digest: "sha256:backup-digest-ok",
      verified: true,
      protected: true,
    });
  });

  it("auto-expands FROZEN state, displays recovery guidance, and supports resuming to CLAIMED", async () => {
    statusResponse = { status: 200, body: FROZEN_VIEW };
    renderDetail(OFFICIAL_HEALTH);
    await flush();

    expect(claimDisclosureButton()!.getAttribute("aria-expanded")).toBe("true");
    expect(host.querySelector("[data-health-claim-frozen]")).not.toBeNull();
    expect(host.querySelector("[data-health-claim-guidance]")?.textContent).toContain("数据校验已通过");

    // Refresh recovery checklist via GET /recovery
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="health-claim-refresh-recovery-btn"]')!.click());
    await flush();
    expect(claimRequests().some((r) => r.method === "GET" && r.url.includes("/recovery?migration_id=hm4_paused_run_99"))).toBe(true);

    // Resume via POST /resume
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="health-claim-resume-btn"]')!.click());
    await flush();
    const resumeReq = claimRequests().find((r) => r.method === "POST" && r.url.includes("/resume"))!;
    expect(resumeReq.body).toEqual({ migration_id: "hm4_paused_run_99" });
    expect(host.querySelector('[data-health-claim-state="CLAIMED"]')).not.toBeNull();
  });

  it("confirms and executes abort from FROZEN back to LEGACY", async () => {
    statusResponse = { status: 200, body: FROZEN_VIEW };
    renderDetail(OFFICIAL_HEALTH);
    await flush();

    // Open abort dialog (no POST yet).
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="health-claim-abort-open-btn"]')!.click());
    await flush();
    expect(claimRequests().some((r) => r.method === "POST")).toBe(false);

    // After abort succeeds, subsequent GET /health-claim returns LEGACY.
    statusResponse = { status: 200, body: { ...BASE_LEGACY_VIEW, epoch: 5 } };
    const confirmAbortBtn = document.querySelector<HTMLButtonElement>('[data-testid="health-claim-abort-confirm-btn"]')!;
    await act(async () => confirmAbortBtn.click());
    await flush();

    const abortReq = claimRequests().find((r) => r.method === "POST" && r.url.includes("/abort"))!;
    expect(abortReq.body).toEqual({ migration_id: "hm4_paused_run_99" });
    expect(host.querySelector('[data-health-claim-state="LEGACY"]')).not.toBeNull();
    expect(host.textContent).toContain("在此扩展接管之前健康功能仍然停用");
  });

  it("surfaces recovery guidance when execute fails with 409 health_claim_failed", async () => {
    executeResponse = {
      status: 409,
      body: {
        code: "health_claim_failed",
        error: "verification mismatch",
        recovery: FROZEN_VIEW.recovery,
        guidance: ["inspect_failure_diagnostics", "retry_resume_or_abort_after_proof"],
      },
    };
    renderDetail(OFFICIAL_HEALTH);
    await flush();
    act(() => claimDisclosureButton()!.click());
    await flush();
    await act(async () => host.querySelector<HTMLButtonElement>('[data-testid="health-claim-preflight-btn"]')!.click());
    await flush();
    act(() => host.querySelector<HTMLButtonElement>('[data-testid="health-claim-open-confirm-btn"]')!.click());
    await flush();
    act(() => document.querySelector<HTMLInputElement>('[data-testid="health-claim-confirm-checkbox"]')!.click());
    statusResponse = { status: 200, body: FROZEN_VIEW };
    await act(async () => document.querySelector<HTMLButtonElement>('[data-testid="health-claim-confirm-submit-btn"]')!.click());
    await flush();

    expect(host.querySelector('[role="alert"]')?.textContent).toContain("verification mismatch");
    expect(host.querySelector('[data-health-claim-state="FROZEN"]')).not.toBeNull();
    expect(host.querySelector("[data-health-claim-guidance]")?.textContent).toContain("高级诊断");
  });

  it("keeps technical diagnostics collapsed by default and reveals digests, generation, batch, and tables on expand", async () => {
    statusResponse = { status: 200, body: CLAIMED_VIEW };
    renderDetail(OFFICIAL_HEALTH);
    await flush();
    act(() => claimDisclosureButton()!.click());
    await flush();

    const diagBox = host.querySelector("[data-health-claim-diagnostics]")!;
    const diagToggle = diagBox.querySelector<HTMLButtonElement>("button")!;
    expect(diagToggle.getAttribute("aria-expanded")).toBe("false");
    // Lazy Collapse keeps technical digests out of DOM while folded.
    expect(diagBox.textContent).not.toContain("sha256:verify-digest-002");
    expect(diagBox.textContent).not.toContain("1735123456789000");

    act(() => diagToggle.click());
    await flush();
    expect(diagToggle.getAttribute("aria-expanded")).toBe("true");
    expect(diagBox.textContent).toContain("hm4_completed_run_01");
    expect(diagBox.textContent).toContain("1735123456789000");
    expect(diagBox.textContent).toContain("sha256:pkg-digest-1234567890abcdef");
    expect(diagBox.textContent).toContain("sha256:source-digest-001");
    expect(diagBox.textContent).toContain("sha256:verify-digest-002");
    expect(diagBox.textContent).toContain("archive_samples");
  });

  it("disables claim actions when the assistant is offline", async () => {
    statusResponse = { status: 200, body: FROZEN_VIEW };
    renderDetail(OFFICIAL_HEALTH, { offline: true });
    await flush();
    expect(host.querySelector<HTMLButtonElement>('[data-testid="health-claim-resume-btn"]')!.disabled).toBe(true);
    expect(host.querySelector<HTMLButtonElement>('[data-testid="health-claim-abort-open-btn"]')!.disabled).toBe(true);
  });

  it.each([
    { label: "a current-key official package", ext: { ...HASHED_OFFICIAL_HEALTH, official_package: true } },
    { label: "a retired-key official package with an invalid catalog signature", ext: RETIRED_KEY_HEALTH },
    { label: "an older manager's official market signature", ext: HASHED_OFFICIAL_HEALTH },
    { label: "the legacy official market id", ext: { ...OFFICIAL_HEALTH, origin: undefined, market: "official" } },
  ])("renders takeover UI for $label", async ({ ext }) => {
    renderDetail(ext);
    await flush();

    expect(claimDisclosureButton()).not.toBeNull();
    expect(claimRequests()).toHaveLength(1);
    expect(claimRequests()[0].method).toBe("GET");
    act(() => claimDisclosureButton()!.click());
    await flush();
    expect(host.querySelector('[data-health-claim-state="LEGACY"]')).not.toBeNull();
    expect(host.querySelector<HTMLButtonElement>('[data-testid="health-claim-preflight-btn"]')).not.toBeNull();
  });
});

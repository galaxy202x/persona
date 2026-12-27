// @vitest-environment node
// Unit tests for admission-api.ts: unit conversion, overnight wrap, overlap detection, and validation (#26889).
import { describe, expect, it } from "vitest";
import {
  BYTES_PER_GIB,
  MAX_WINDOWS_PER_LEVEL,
  buildValidatedSettings,
  bytesToGiBString,
  createWindowDraft,
  formatBytesAsGiB,
  isOvernightWindow,
  isValidClockTime,
  isValidIanaTimezone,
  settingsToDraft,
  windowsOverlap,
  type AdmissionSettings,
} from "./admission-api";

describe("admission-api helpers", () => {
  it("converts bytes to GiB strings cleanly and rejects non-positive bytes", () => {
    expect(bytesToGiBString(8 * BYTES_PER_GIB)).toBe("8");
    expect(bytesToGiBString(Math.round(1.5 * BYTES_PER_GIB))).toBe("1.5");
    expect(formatBytesAsGiB(4 * BYTES_PER_GIB)).toBe("4 GiB");
    expect(bytesToGiBString(0)).toBe("");
    expect(bytesToGiBString(-1024)).toBe("");
    expect(bytesToGiBString(undefined)).toBe("");
  });

  it("validates 24-hour HH:MM clock times and detects overnight windows", () => {
    expect(isValidClockTime("00:00")).toBe(true);
    expect(isValidClockTime("09:00")).toBe(true);
    expect(isValidClockTime("23:59")).toBe(true);
    expect(isValidClockTime("24:00")).toBe(false);
    expect(isValidClockTime("9:00")).toBe(false);
    expect(isValidClockTime("12:60")).toBe(false);
    expect(isValidClockTime("noon")).toBe(false);

    expect(isOvernightWindow("22:00", "08:00")).toBe(true);
    expect(isOvernightWindow("18:00", "09:00")).toBe(true);
    expect(isOvernightWindow("09:00", "18:00")).toBe(false);
    expect(isOvernightWindow("09:00", "09:00")).toBe(false);
    expect(isOvernightWindow("bad", "08:00")).toBe(false);
  });

  it("validates IANA time zones", () => {
    expect(isValidIanaTimezone("")).toBe(true);
    expect(isValidIanaTimezone("UTC")).toBe(true);
    expect(isValidIanaTimezone("Asia/Shanghai")).toBe(true);
    expect(isValidIanaTimezone("America/Los_Angeles")).toBe(true);
    expect(isValidIanaTimezone("Local")).toBe(false);
    expect(isValidIanaTimezone("local")).toBe(false);
    expect(isValidIanaTimezone("Mars/Olympus_Mons")).toBe(false);
  });
});

describe("windowsOverlap", () => {
  it("accepts adjacent daytime and overnight windows", () => {
    expect(
      windowsOverlap(
        { start: "09:00", end: "18:00" },
        { start: "18:00", end: "09:00" },
      ),
    ).toBe(false);
  });

  it("rejects overlapping same-day windows", () => {
    expect(
      windowsOverlap(
        { start: "09:00", end: "18:00" },
        { start: "17:30", end: "21:00" },
      ),
    ).toBe(true);
  });

  it("handles overnight wrap across weekday boundaries and Sunday-to-Monday wrap", () => {
    // Monday 22:00 -> Tuesday 08:00 overlaps Tuesday 07:00 -> 09:00
    expect(
      windowsOverlap(
        { start: "22:00", end: "08:00", days: [1] },
        { start: "07:00", end: "09:00", days: [2] },
      ),
    ).toBe(true);
    // Monday 22:00 -> Tuesday 08:00 is adjacent to Tuesday 08:00 -> 18:00
    expect(
      windowsOverlap(
        { start: "22:00", end: "08:00", days: [1] },
        { start: "08:00", end: "18:00", days: [2] },
      ),
    ).toBe(false);
    // Sunday 22:00 -> Monday 08:00 overlaps Monday 06:00 -> 09:00
    expect(
      windowsOverlap(
        { start: "22:00", end: "08:00", days: [7] },
        { start: "06:00", end: "09:00", days: [1] },
      ),
    ).toBe(true);
  });

  it("keeps non-overlapping weekday sets separate", () => {
    expect(
      windowsOverlap(
        { start: "09:00", end: "18:00", days: [1, 2, 3, 4, 5] },
        { start: "09:00", end: "18:00", days: [6, 7] },
      ),
    ).toBe(false);
  });

  it("detects cross-timezone overlap", () => {
    // 09:00-11:00 UTC equals 17:00-19:00 Asia/Shanghai
    expect(
      windowsOverlap(
        { start: "09:00", end: "11:00", timezone: "UTC" },
        { start: "17:00", end: "19:00", timezone: "Asia/Shanghai" },
      ),
    ).toBe(true);
    expect(
      windowsOverlap(
        { start: "09:00", end: "11:00", timezone: "UTC" },
        { start: "09:00", end: "11:00", timezone: "Asia/Shanghai" },
      ),
    ).toBe(false);
  });

  it("detects cross-timezone DST-gap overlaps missed by January/July probes (matching Go admissionline.WindowsOverlap)", () => {
    // London and New York are 5h apart in Jan & Jul (disjoint for 09:00-14:00),
    // but only 4h apart during March/October DST gaps (overlapping 13:00-14:00 UTC on 2026-03-16).
    expect(
      windowsOverlap(
        { start: "09:00", end: "14:00", timezone: "Europe/London" },
        { start: "09:00", end: "14:00", timezone: "America/New_York" },
      ),
    ).toBe(true);

    // Same DST-gap overlap restricted to weekdays only.
    expect(
      windowsOverlap(
        { start: "09:00", end: "14:00", days: [1, 2, 3, 4, 5], timezone: "Europe/London" },
        { start: "09:00", end: "14:00", days: [1, 2, 3, 4, 5], timezone: "America/New_York" },
      ),
    ).toBe(true);

    // Southern Hemisphere: Sydney (UTC+10) and Auckland (UTC+12) are 2h apart in Jan & Jul
    // (disjoint for 09:00-11:00 vs 13:00-15:00), but 3h apart during late-September DST gap
    // (overlapping 00:00-01:00 UTC on 2026-09-28).
    expect(
      windowsOverlap(
        { start: "09:00", end: "11:00", timezone: "Australia/Sydney" },
        { start: "13:00", end: "15:00", timezone: "Pacific/Auckland" },
      ),
    ).toBe(true);

    // Truly disjoint year-round across London and New York (4h gap never bridges 09:00-12:00 vs 09:00-12:00).
    expect(
      windowsOverlap(
        { start: "09:00", end: "12:00", timezone: "Europe/London" },
        { start: "09:00", end: "12:00", timezone: "America/New_York" },
      ),
    ).toBe(false);

    // Short (< 7 days) transition gap: on 2026-03-08 between 07:00-10:00 UTC, New York (EDT, UTC-4)
    // and Los Angeles (PST, UTC-8) are 4h apart for 3 hours on Sunday morning.
    expect(
      windowsOverlap(
        { start: "03:00", end: "04:00", days: [7], timezone: "America/New_York" },
        { start: "23:00", end: "23:59", days: [6], timezone: "America/Los_Angeles" },
      ),
    ).toBe(true);
    // The same 4h-gap window on Monday/Tuesday never occurs during Sunday's 3-hour transition gap.
    expect(
      windowsOverlap(
        { start: "03:00", end: "04:00", days: [2], timezone: "America/New_York" },
        { start: "23:00", end: "23:59", days: [1], timezone: "America/Los_Angeles" },
      ),
    ).toBe(false);

    // buildValidatedSettings surfaces the overlap issue so Save is blocked before PUT.
    const draft = settingsToDraft(null);
    draft.global.windows = [
      createWindowDraft({ name: "uk", start: "09:00", end: "14:00", timezone: "Europe/London" }),
      createWindowDraft({ name: "us", start: "09:00", end: "14:00", timezone: "America/New_York" }),
    ];
    const { issues } = buildValidatedSettings(null, draft);
    expect(issues.some((i) => i.code === "overlap")).toBe(true);
  });
});

describe("buildValidatedSettings", () => {
  it("preserves unrelated server fields and serializes GiB thresholds accurately", () => {
    const base: AdmissionSettings = {
      revision: 3,
      enabled: true,
      direction_cap: 5,
      hub_min_memory_bytes: 2 * BYTES_PER_GIB,
      launcher_groups: [{ name: "pool", launchers: ["claude"], cap: 4 }],
      runtime_busy_max_wait_minutes: 45,
      min_memory_bytes: 8 * BYTES_PER_GIB,
      max_claude_procs: 4,
    };
    const draft = settingsToDraft(base);
    draft.global.minMemoryGiB = "12";
    draft.global.windows = [
      createWindowDraft({
        name: "workday",
        start: "09:00",
        end: "18:00",
        days: [1, 2, 3, 4, 5],
        minMemoryGiB: "12",
        maxProcs: "2",
      }),
      createWindowDraft({
        name: "night",
        start: "18:00",
        end: "09:00",
        minMemoryGiB: "4",
        maxProcs: "6",
      }),
    ];

    const { settings, issues } = buildValidatedSettings(base, draft);
    expect(issues).toEqual([]);
    expect(settings.revision).toBeUndefined();
    expect(settings.enabled).toBe(true);
    expect(settings.direction_cap).toBe(5);
    expect(settings.hub_min_memory_bytes).toBe(2 * BYTES_PER_GIB);
    expect(settings.launcher_groups).toEqual([{ name: "pool", launchers: ["claude"], cap: 4 }]);
    expect(settings.runtime_busy_max_wait_minutes).toBe(45);
    expect(settings.min_memory_bytes).toBe(12 * BYTES_PER_GIB);
    expect(settings.max_claude_procs).toBe(4);
    expect(settings.windows).toEqual([
      {
        name: "workday",
        start: "09:00",
        end: "18:00",
        days: [1, 2, 3, 4, 5],
        min_memory_bytes: 12 * BYTES_PER_GIB,
        max_claude_procs: 2,
      },
      {
        name: "night",
        start: "18:00",
        end: "09:00",
        min_memory_bytes: 4 * BYTES_PER_GIB,
        max_claude_procs: 6,
      },
    ]);
  });

  it("rejects zero, negative, non-integer procs, out-of-range swap, bad times, bad tz, duplicate names, >16 windows, and overlaps", () => {
    const draft = settingsToDraft(null);
    draft.global.minMemoryGiB = "0";
    draft.global.maxProcs = "2.5";
    draft.global.loadPerCore = "-1";
    draft.global.maxSwapPercent = "101";
    draft.global.minFreeDiskGiB = "-5";
    draft.global.timezone = "Invalid/Zone";
    draft.global.windows = [
      createWindowDraft({ name: "dup", start: "09:00", end: "09:00", minMemoryGiB: "0" }),
      createWindowDraft({ name: "dup", start: "25:00", end: "18:00", maxSwapPercent: "0" }),
      createWindowDraft({ name: "a", start: "10:00", end: "14:00" }),
      createWindowDraft({ name: "b", start: "13:00", end: "16:00" }),
    ];

    const { issues } = buildValidatedSettings(null, draft);
    const codes = issues.map((i) => i.code);
    expect(codes).toContain("positive");
    expect(codes).toContain("positive_int");
    expect(codes).toContain("swap_range");
    expect(codes).toContain("timezone");
    expect(codes).toContain("same_time");
    expect(codes).toContain("clock_time");
    expect(codes).toContain("dup_window_name");
    expect(codes).toContain("overlap");

    // Max windows per level
    const tooMany = settingsToDraft(null);
    for (let i = 0; i < MAX_WINDOWS_PER_LEVEL + 1; i++) {
      const hour = String(i).padStart(2, "0");
      const nextHour = String(i + 1).padStart(2, "0");
      tooMany.global.windows.push(createWindowDraft({ name: `w${i}`, start: `${hour}:00`, end: `${nextHour}:00` }));
    }
    const maxCheck = buildValidatedSettings(null, tooMany);
    expect(maxCheck.issues.some((i) => i.code === "max_windows")).toBe(true);
  });

  it("supports per-machine min_free_disk_bytes=0 opt-out, keeps window 0 rejected, and preserves dedicated_capabilities", () => {
    const base: AdmissionSettings = {
      revision: 4,
      min_free_disk_bytes: 50 * BYTES_PER_GIB,
      machines: {
        "small-box": { min_free_disk_bytes: 0 },
        "gpu-box": { dedicated_capabilities: ["gpu", "release-signing"] },
      },
    };
    const draft = settingsToDraft(base);
    expect(draft.machines["small-box"]?.minFreeDiskGiB).toBe("0");

    // Round-trip keeps per-machine 0 opt-out and untouched dedicated_capabilities.
    const { settings, issues } = buildValidatedSettings(base, draft);
    expect(issues).toEqual([]);
    expect(settings.min_free_disk_bytes).toBe(50 * BYTES_PER_GIB);
    expect(settings.machines?.["small-box"]?.min_free_disk_bytes).toBe(0);
    expect(settings.machines?.["gpu-box"]?.dedicated_capabilities).toEqual(["gpu", "release-signing"]);

    // Negative per-machine disk floor and 0 inside a window are still rejected.
    draft.machines["small-box"].minFreeDiskGiB = "-1";
    draft.machines["small-box"].windows = [
      createWindowDraft({ name: "day", start: "09:00", end: "18:00", minFreeDiskGiB: "0" }),
    ];
    const invalid = buildValidatedSettings(base, draft);
    expect(
      invalid.issues.filter((i) => i.code === "positive" && i.field === "min_free_disk_bytes"),
    ).toHaveLength(2);
  });
});

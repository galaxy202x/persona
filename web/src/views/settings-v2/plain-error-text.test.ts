// @vitest-environment jsdom
import { describe, expect, it } from "vitest";
import { ApiError } from "../../lib/api";
import { plainErrorText } from "./plain-error-text";

describe("plainErrorText", () => {
  it.each([
    [
      "The service ran into a problem. Try again later. (HTTP 500)",
      "The service ran into a problem. Try again later.",
    ],
    [
      "The service ran into a problem. Try again later. (HTTP 500, req-1)",
      "The service ran into a problem. Try again later.",
    ],
    [
      "服务出现异常，请稍后重试。（HTTP 500）",
      "服务出现异常，请稍后重试。",
    ],
    [
      "服务未能完成此次请求，请稍后重试。（HTTP 500，req-1）",
      "服务未能完成此次请求，请稍后重试。",
    ],
    [
      "サービスで問題が発生しました。（HTTP 502, req-1）",
      "サービスで問題が発生しました。",
    ],
    // Mixed bracket forms are still a trailing diagnostic tail.
    ["Hub sentence (HTTP 500）", "Hub sentence"],
    ["Hub sentence（HTTP 500)", "Hub sentence"],
  ])("keeps the Hub sentence and strips the trailing status tail for %s", (raw, expected) => {
    expect(plainErrorText(new Error(raw))).toBe(expected);
  });

  it("falls back to the original text when the whole message is only the status tail", () => {
    expect(plainErrorText(new Error("(HTTP 500)"))).toBe("(HTTP 500)");
    expect(plainErrorText(new Error("（HTTP 500）"))).toBe("（HTTP 500）");
  });

  it("keeps a real Hub refusal reason after the status code while dropping the HTTP tail", () => {
    expect(plainErrorText(new Error("The service couldn't complete this request. (HTTP 503: Synthetic write failure)"))).toBe(
      "The service couldn't complete this request. (Synthetic write failure)",
    );
    expect(plainErrorText(new Error("服务未能完成此次请求，请稍后重试。（HTTP 503: Synthetic read failure）"))).toBe(
      "服务未能完成此次请求，请稍后重试。（Synthetic read failure）",
    );
  });

  it("drops a plain-text gateway error tail instead of treating it as a Hub business reason", () => {
    const gateway = new ApiError(503, "upstream timeout", { error: "upstream timeout" }, false);
    const text = plainErrorText(gateway);
    expect(text.length).toBeGreaterThan(0);
    expect(text).not.toContain("upstream timeout");
    expect(text).not.toContain("HTTP 503");
  });

  it("keeps a Hub business reason that itself contains closing parentheses", () => {
    const hub = new ApiError(503, "save failed (disk full)", { error: "save failed (disk full)" }, true);
    const text = plainErrorText(hub);
    expect(text).toContain("save failed (disk full)");
    expect(text).not.toContain("HTTP 503");
  });

  it("drops the status tail for a Hub internal error without leaking its raw message", () => {
    const internal = new ApiError(500, "panic: nil pointer", { code: "internal", error: "panic: nil pointer" }, true);
    const text = plainErrorText(internal);
    expect(text.length).toBeGreaterThan(0);
    expect(text).not.toContain("panic");
    expect(text).not.toContain("HTTP 500");
  });

  it("leaves unrelated parenthetical text untouched", () => {
    expect(plainErrorText(new Error("Couldn't save: offline (retrying)"))).toBe(
      "Couldn't save: offline (retrying)",
    );
  });
});

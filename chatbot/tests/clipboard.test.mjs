import { afterEach, expect, test, vi } from "vitest";
import { copyPlainText } from "../src/clipboard.js";

afterEach(() => vi.unstubAllGlobals());

test("HTTP copy uses the fallback and restores focus", async () => {
  vi.stubGlobal("isSecureContext", false);
  const secure = vi.fn();
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: secure } });
  const anchor = document.createElement("button");
  document.body.append(anchor);
  anchor.focus();
  document.execCommand = vi.fn(() => document.activeElement.value === "run-complete-id");
  await copyPlainText("run-complete-id");
  expect(secure).not.toHaveBeenCalled();
  expect(document.activeElement).toBe(anchor);
  expect(document.querySelector("textarea")).toBeNull();
  anchor.remove();
});

test("denied clipboard attempts the fallback and reports its failure", async () => {
  vi.stubGlobal("isSecureContext", true);
  Object.defineProperty(navigator, "clipboard", { configurable: true, value: { writeText: vi.fn().mockRejectedValue(new Error("denied")) } });
  document.execCommand = vi.fn(() => false);
  await expect(copyPlainText("session-id")).rejects.toThrow("copy failed");
  expect(document.querySelector("textarea")).toBeNull();
});

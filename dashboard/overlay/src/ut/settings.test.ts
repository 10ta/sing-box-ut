import { describe, expect, it } from "vitest";

import { BLUR, CARD_OPACITY, TEST_URL_HEADER, isValidBackground, isValidTestUrl, parseRange, testUrlHeadersOf } from "./settings";

describe("test URL", () => {
  it("is left to the kernel's configuration when unset or invalid", () => {
    expect(testUrlHeadersOf(null)).toEqual({});
    expect(testUrlHeadersOf("")).toEqual({});
    expect(testUrlHeadersOf("cp.cloudflare.com")).toEqual({});
    expect(testUrlHeadersOf("ftp://example.com")).toEqual({});
  });

  it("keeps a valid http(s) URL", () => {
    expect(testUrlHeadersOf(" https://example.com/generate_204 ")).toEqual({
      [TEST_URL_HEADER]: "https://example.com/generate_204",
    });
    expect(isValidTestUrl("http://example.com:8080/x")).toBe(true);
    expect(isValidTestUrl("https://")).toBe(false);
  });
});

describe("background", () => {
  it("accepts URLs, data URLs and a local image", () => {
    expect(isValidBackground("https://example.com/a.jpg")).toBe(true);
    expect(isValidBackground("data:image/png;base64,AAAA")).toBe(true);
    expect(isValidBackground("local-image")).toBe(true);
    expect(isValidBackground("javascript:alert(1)")).toBe(false);
    expect(isValidBackground("a.jpg")).toBe(false);
  });
});

describe("ranges", () => {
  it("falls back and clamps", () => {
    expect(parseRange("", CARD_OPACITY)).toBe(75);
    expect(parseRange("abc", CARD_OPACITY)).toBe(75);
    expect(parseRange("150", CARD_OPACITY)).toBe(100);
    expect(parseRange("-3", BLUR)).toBe(0);
    expect(parseRange("12", BLUR)).toBe(12);
  });
});

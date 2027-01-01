// ut: settings of the sing-box-ut additions (test URL, background), in
// localStorage under the dashboard's own prefix. Not through src/lib/storage.ts:
// in the desktop client that goes to the host's store, which accepts only the
// preference names it knows ("unknown renderer preference").
import { useSyncExternalStore } from "react";

// Sent with a URL test when a test URL is set here; the kernel reads it in
// daemon/urltest_ut.go. Without it the kernel uses experimental.ut_urltest_url,
// as for every other client.
export const TEST_URL_HEADER = "X-UT-URLTest-URL";
// Sent with a quality test: requests per node (daemon/quality_ut.go).
export const SAMPLES_HEADER = "X-UT-URLTest-Samples";
export const LOCAL_IMAGE = "local-image";

export const KEYS = {
  testUrl: "ut.testUrl",
  bgUrl: "ut.bg.url",
  bgLocalVersion: "ut.bg.localVersion",
  cardOpacity: "ut.bg.cardOpacity",
  blur: "ut.bg.blur",
  mask: "ut.bg.mask",
  qualitySamples: "ut.quality.samples",
} as const;

export interface RangeSetting {
  key: string;
  min: number;
  max: number;
  step: number;
  fallback: number;
}

export const CARD_OPACITY: RangeSetting = { key: KEYS.cardOpacity, min: 0, max: 100, step: 5, fallback: 75 };
export const BLUR: RangeSetting = { key: KEYS.blur, min: 0, max: 40, step: 1, fallback: 0 };
export const MASK: RangeSetting = { key: KEYS.mask, min: 0, max: 90, step: 5, fallback: 0 };
// The kernel accepts 1 to 50; fewer than 3 says little about loss.
export const QUALITY_SAMPLES: RangeSetting = { key: KEYS.qualitySamples, min: 3, max: 30, step: 1, fallback: 10 };

const STORAGE_PREFIX = "sing-box-dashboard.";

function loadStoredString(key: string): string | null {
  try {
    return localStorage.getItem(STORAGE_PREFIX + key);
  } catch {
    return null;
  }
}

// The "storage" event only reports changes made in another tab; writes from
// this page notify through here.
const listeners = new Set<() => void>();

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  window.addEventListener("storage", listener);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", listener);
  };
}

function notify() {
  for (const listener of listeners) {
    listener();
  }
}

export function saveSetting(key: string, value: string | null) {
  try {
    if (value === null || value === "") {
      localStorage.removeItem(STORAGE_PREFIX + key);
    } else {
      localStorage.setItem(STORAGE_PREFIX + key, value);
    }
  } finally {
    notify();
  }
}

export function useSetting(key: string): string {
  return useSyncExternalStore(subscribe, () => loadStoredString(key) ?? "");
}

export function parseRange(raw: string, range: RangeSetting): number {
  const value = Number(raw);
  if (raw === "" || !Number.isFinite(value)) {
    return range.fallback;
  }
  return Math.min(range.max, Math.max(range.min, value));
}

export function useRangeSetting(range: RangeSetting): number {
  return parseRange(useSetting(range.key), range);
}

export function isValidTestUrl(value: string): boolean {
  try {
    const url = new URL(value.trim());
    return (url.protocol === "http:" || url.protocol === "https:") && url.hostname !== "";
  } catch {
    return false;
  }
}

export function testUrlHeadersOf(stored: string | null): Record<string, string> {
  return stored !== null && isValidTestUrl(stored) ? { [TEST_URL_HEADER]: stored.trim() } : {};
}

export function testUrlHeaders(): Record<string, string> {
  return testUrlHeadersOf(loadStoredString(KEYS.testUrl));
}

export function loadQualitySamples(): number {
  return parseRange(loadStoredString(KEYS.qualitySamples) ?? "", QUALITY_SAMPLES);
}

// A background is an http(s) or data URL, or LOCAL_IMAGE for a picked file.
export function isValidBackground(value: string): boolean {
  const trimmed = value.trim();
  if (trimmed === LOCAL_IMAGE || trimmed.startsWith("data:image/")) {
    return true;
  }
  return isValidTestUrl(trimmed);
}

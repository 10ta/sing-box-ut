// ut: settings of the sing-box-ut additions (test URL, background), kept with
// the dashboard's own preferences (src/lib/storage.ts: localStorage in a
// browser, the host's store in the desktop client).
import { useSyncExternalStore } from "react";

import { loadStoredString, removeStoredValue, saveStoredString, watchStoredValues } from "../lib/storage";

export const DEFAULT_TEST_URL = "https://cp.cloudflare.com";
// Sent with every URL test; the kernel reads it in daemon/urltest_ut.go.
export const TEST_URL_HEADER = "X-UT-URLTest-URL";
export const LOCAL_IMAGE = "local-image";

export const KEYS = {
  testUrl: "ut.testUrl",
  bgUrl: "ut.bg.url",
  bgLocalVersion: "ut.bg.localVersion",
  cardOpacity: "ut.bg.cardOpacity",
  blur: "ut.bg.blur",
  mask: "ut.bg.mask",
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

// watchStoredValues only reports changes made elsewhere (another tab, the
// desktop host); writes from this page notify through here.
const listeners = new Set<() => void>();

function subscribe(listener: () => void): () => void {
  listeners.add(listener);
  const unwatch = watchStoredValues(listener);
  return () => {
    listeners.delete(listener);
    unwatch();
  };
}

function notify() {
  for (const listener of listeners) {
    listener();
  }
}

export function saveSetting(key: string, value: string | null) {
  if (value === null || value === "") {
    removeStoredValue(key);
  } else {
    saveStoredString(key, value);
  }
  notify();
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

export function testUrlOf(stored: string | null): string {
  return stored !== null && isValidTestUrl(stored) ? stored.trim() : DEFAULT_TEST_URL;
}

export function loadTestUrl(): string {
  return testUrlOf(loadStoredString(KEYS.testUrl));
}

// A background is an http(s) or data URL, or LOCAL_IMAGE for a picked file.
export function isValidBackground(value: string): boolean {
  const trimmed = value.trim();
  if (trimmed === LOCAL_IMAGE || trimmed.startsWith("data:image/")) {
    return true;
  }
  return isValidTestUrl(trimmed);
}

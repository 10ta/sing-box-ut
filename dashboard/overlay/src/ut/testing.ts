// ut: URL test state of the groups page. URLTest returns at once; results
// arrive later through the groups stream, node by node (the kernel stores each
// result as it is known, protocol/group/urltest_ut.go).
import { useEffect, useState } from "react";

import { showError } from "../app/errorStore";

// The kernel gives each node C.TCPTimeout (15 s).
export const ITEM_TEST_TIMEOUT = 16000;

interface TestedItem {
  tag: string;
  urlTestTime: bigint | number;
}

const NOTHING = new Set<string>();

// A node's own test: pending from start() until its test time changes, or
// timeout. A failed test of a node without an earlier result changes nothing,
// so that one ends by the timeout.
export function usePendingUntilChange(marker: string, timeoutMs: number): [boolean, () => void] {
  const [pending, setPending] = useState<string | null>(null);
  if (pending !== null && pending !== marker) {
    setPending(null);
  }
  useEffect(() => {
    if (pending === null) {
      return;
    }
    const timer = window.setTimeout(() => setPending(null), timeoutMs);
    return () => window.clearTimeout(timer);
  }, [pending, timeoutMs]);
  return [pending !== null, () => setPending(marker)];
}

// A group's test: every node of the group is pending from start() until its
// own test time changes. The test ends when none is left, or when no result
// has arrived for ITEM_TEST_TIMEOUT (nodes that failed without an earlier
// result).
export function useGroupTest(items: readonly TestedItem[]) {
  const [baseline, setBaseline] = useState<ReadonlyMap<string, string> | null>(null);
  const waiting =
    baseline === null
      ? NOTHING
      : new Set(items.filter((item) => baseline.get(item.tag) === String(item.urlTestTime)).map((item) => item.tag));
  if (baseline !== null && waiting.size === 0) {
    setBaseline(null);
  }
  const progress = baseline === null ? "" : items.map((item) => String(item.urlTestTime)).join();
  useEffect(() => {
    if (baseline === null) {
      return;
    }
    const timer = window.setTimeout(() => setBaseline(null), ITEM_TEST_TIMEOUT);
    return () => window.clearTimeout(timer);
  }, [baseline, progress]);
  return {
    testing: baseline !== null,
    isTesting: (tag: string) => waiting.has(tag),
    start: () => setBaseline(new Map(items.map((item) => [item.tag, String(item.urlTestTime)]))),
  };
}

// Reloading or leaving the page aborts URLTest requests still in flight; the
// browser's "NetworkError" for those is not worth an error dialog.
let leaving = false;
if (typeof window !== "undefined") {
  window.addEventListener("beforeunload", () => {
    leaving = true;
    // Navigation called off after all: report errors again.
    window.setTimeout(() => {
      leaving = false;
    }, 3000);
  });
  window.addEventListener("pagehide", () => {
    leaving = true;
  });
  window.addEventListener("pageshow", () => {
    leaving = false;
  });
}

export function showTestError(error: unknown) {
  if (!leaving) {
    showError(error);
  }
}

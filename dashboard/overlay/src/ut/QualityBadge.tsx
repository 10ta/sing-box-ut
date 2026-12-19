// ut: a node's delay on the groups page, with its loss after a quality test.
// A click on it runs a quality test of that node (it does not select the
// node); right click and long press on the node stay the plain URL test.
import type { KeyboardEvent, MouseEvent } from "react";

import { urlTestDelayTone } from "../api/format";
import { cx } from "../lib/cx";
import styles from "../views/GroupsView.module.css";
import { useStrings } from "./i18n";
import {
  currentQualityOf,
  lossPercent,
  qualityTone,
  routeCheckOf,
  routeLossPercent,
  type Quality,
  type QualityProps,
  type RouteCheck,
  type RouteResult,
} from "./quality";

function describe(quality: Quality, s: ReturnType<typeof useStrings>): string {
  const lines = [
    `${s("Failed")} ${quality.failures}/${quality.samples}`,
    `${s("Median")} ${quality.median} ms · P90 ${quality.p90} ms · ${s("Jitter")} ${Math.max(0, quality.p90 - quality.median)} ms`,
    new Date(quality.time).toLocaleTimeString(),
  ];
  if (quality.degraded) {
    lines.unshift(s("Degraded"));
  }
  return lines.join("\n");
}

function routeText(result: RouteResult): string {
  return result.failures >= result.samples ? "✕" : `${result.median}ms · ${routeLossPercent(result)}%`;
}

function describeRoutes(check: RouteCheck, s: ReturnType<typeof useStrings>): string {
  return [
    `${s("Route check")} ${new Date(check.time).toLocaleTimeString()}`,
    `${check.current.samples} ${s("Probes per route")}`,
    `${s("Route in use")} ${routeText(check.current)}`,
    `${s("Fresh routes")} ${check.candidates.map(routeText).join(" / ") || "—"}`,
    check.chosen >= 0 ? s("Moved to a fresh route") : s("Kept the route in use"),
    `${s("Moves")} ${check.switches}`,
  ].join("\n");
}

export function QualityBadge(props: { delay: number; ut: QualityProps; onQualityTest: () => void }) {
  const s = useStrings();
  const quality = currentQualityOf(props.ut);
  const run = (event: MouseEvent<HTMLSpanElement> | KeyboardEvent<HTMLSpanElement>) => {
    event.preventDefault();
    event.stopPropagation();
    props.onQualityTest();
  };

  let text: string;
  let tone: string;
  let title = s("Click for a quality test");
  if (quality !== undefined) {
    const loss = `${lossPercent(quality)}%`;
    text = quality.failures >= quality.samples ? `✕ ${loss}` : `${quality.median}ms · ${loss}`;
    if (quality.degraded) {
      text = `⚠ ${text}`;
    }
    tone = qualityTone(quality);
    title = `${describe(quality, s)}\n${title}`;
  } else if (props.delay > 0) {
    text = `${props.delay}ms`;
    tone = urlTestDelayTone(props.delay);
  } else {
    text = "—";
    tone = "neutral";
  }
  const routes = routeCheckOf(props.ut);
  if (routes !== undefined) {
    // Visible on the badge: the route was checked, and how often it moved.
    text = `${text} ⇄${routes.switches}`;
    title = `${describeRoutes(routes, s)}\n${title}`;
  }

  return (
    <span
      role="button"
      tabIndex={0}
      title={title}
      aria-label={title}
      className={cx(styles.delayText, styles[tone])}
      style={{ cursor: "pointer" }}
      onClick={run}
      onKeyDown={(event) => {
        if (event.key === "Enter" || event.key === " ") {
          run(event);
        }
      }}
    >
      {text}
    </span>
  );
}

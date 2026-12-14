// ut: a node's delay on the groups page, with its loss after a quality test.
// A click on it runs a quality test of that node (it does not select the
// node); right click and long press on the node stay the plain URL test.
import type { KeyboardEvent, MouseEvent } from "react";

import { urlTestDelayTone } from "../api/format";
import { cx } from "../lib/cx";
import styles from "../views/GroupsView.module.css";
import { useStrings } from "./i18n";
import { currentQuality, lossPercent, qualityTone, type Quality } from "./quality";

interface BadgeItem {
  urlTestTime: bigint | number;
  urlTestDelay: number;
  $unknown?: { no: number; data: Uint8Array }[];
}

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

export function QualityBadge(props: { item: BadgeItem; onQualityTest: () => void }) {
  const s = useStrings();
  const quality = currentQuality(props.item);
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
  } else if (props.item.urlTestDelay > 0) {
    text = `${props.item.urlTestDelay}ms`;
    tone = urlTestDelayTone(props.item.urlTestDelay);
  } else {
    text = "—";
    tone = "neutral";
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

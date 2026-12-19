// ut: quality tests of the groups page: several requests per node, so that
// loss shows (a single URL test cannot see it: QUIC and TCP turn a lost packet
// into a retransmission). The kernel reports a node's last result as an extra
// field of its GroupItem, outside the proto (daemon/quality_ut.go); protobuf-es
// keeps such a field in $unknown.
import { BinaryReader } from "@bufbuild/protobuf/wire";

import { urlTestDelayTone, type DelayTone } from "../api/format";
import { SAMPLES_HEADER, TEST_URL_HEADER, loadQualitySamples, loadTestUrl } from "./settings";

export const QUALITY_FIELD = 9001;
// A node with ut_reroute: its last route check (common/reroute in the
// kernel), the same way.
export const ROUTE_FIELD = 9002;
// Added to the score for a node whose every sample failed, as the kernel's
// default loss_penalty: the score is p90 + failure rate × this.
export const LOSS_PENALTY = 1000;
// The kernel gives each sample 5 s and tests a node's samples one by one.
const SAMPLE_TIMEOUT = 5000;

export interface Quality {
  time: number; // unix ms
  samples: number;
  failures: number;
  median: number; // ms, 0 when every sample failed
  p90: number; // ms
  degraded: boolean; // more than 20 % failed in each of the last two tests, or all in the last
}

interface UnknownField {
  no: number;
  data: Uint8Array;
}

interface WithUnknown {
  $unknown?: UnknownField[];
}

function count(value: unknown): number | null {
  return typeof value === "number" && Number.isFinite(value) && value >= 0 ? value : null;
}

export function parseQuality(json: string): Quality | undefined {
  let raw: unknown;
  try {
    raw = JSON.parse(json);
  } catch {
    return undefined;
  }
  if (typeof raw !== "object" || raw === null) {
    return undefined;
  }
  const fields = raw as Record<string, unknown>;
  const time = count(fields.t);
  const samples = count(fields.n);
  const failures = count(fields.f);
  const median = count(fields.m);
  const p90 = count(fields.p);
  if (time === null || samples === null || samples === 0 || failures === null || median === null || p90 === null) {
    return undefined;
  }
  return { time, samples, failures, median, p90, degraded: fields.d === true };
}

// The newest value of a string field outside the proto.
function readUnknownString(item: WithUnknown, no: number): string | undefined {
  const fields = item.$unknown ?? [];
  for (let i = fields.length - 1; i >= 0; i--) {
    if (fields[i].no !== no) {
      continue;
    }
    try {
      // The data of a length-delimited unknown field starts with its length.
      return new BinaryReader(fields[i].data).string();
    } catch {
      return undefined;
    }
  }
  return undefined;
}

export function readQuality(item: WithUnknown): Quality | undefined {
  const json = readUnknownString(item, QUALITY_FIELD);
  return json === undefined ? undefined : parseQuality(json);
}

// One route's measurement in a route check.
export interface RouteResult {
  samples: number;
  failures: number;
  median: number; // ms, 0 when every sample failed
  p90: number; // ms
}

export interface RouteCheck {
  time: number; // unix ms
  current: RouteResult; // the route new connections took before the check
  candidates: RouteResult[]; // fresh routes, each on a new socket
  chosen: number; // index into candidates; -1: the route in use was kept
  switches: number; // moves since the kernel started
}

function parseRouteResult(value: unknown): RouteResult | undefined {
  if (typeof value !== "object" || value === null) {
    return undefined;
  }
  const fields = value as Record<string, unknown>;
  const samples = count(fields.n);
  const failures = count(fields.f);
  const median = count(fields.m);
  const p90 = count(fields.p);
  if (samples === null || samples === 0 || failures === null || median === null || p90 === null) {
    return undefined;
  }
  return { samples, failures, median, p90 };
}

export function parseRouteCheck(json: string): RouteCheck | undefined {
  let raw: unknown;
  try {
    raw = JSON.parse(json);
  } catch {
    return undefined;
  }
  if (typeof raw !== "object" || raw === null) {
    return undefined;
  }
  const fields = raw as Record<string, unknown>;
  const time = count(fields.t);
  const current = parseRouteResult(fields.c);
  const switches = count(fields.k);
  const chosen = typeof fields.x === "number" && Number.isInteger(fields.x) ? fields.x : null;
  if (time === null || current === undefined || switches === null || chosen === null || !Array.isArray(fields.a)) {
    return undefined;
  }
  const candidates: RouteResult[] = [];
  for (const value of fields.a) {
    const candidate = parseRouteResult(value);
    if (candidate === undefined) {
      return undefined;
    }
    candidates.push(candidate);
  }
  if (chosen >= candidates.length || chosen < -1) {
    return undefined;
  }
  return { time, current, candidates, chosen, switches };
}

export function readRouteCheck(item: WithUnknown): RouteCheck | undefined {
  const json = readUnknownString(item, ROUTE_FIELD);
  return json === undefined ? undefined : parseRouteCheck(json);
}

export function routeLossPercent(result: RouteResult): number {
  return Math.round((result.failures / result.samples) * 100);
}

// A node's ut fields as plain strings ("" when absent). Upstream's node card
// is memoized and compares its props one by one: passed like this, a card
// re-renders only when its own result changes.
export interface QualityProps {
  utTime: string; // urlTestTime
  utQuality: string; // JSON of the quality field
  utRoute: string; // JSON of the route field
}

export function qualityProps(item: WithUnknown & { urlTestTime: bigint | number }): QualityProps {
  return {
    utTime: String(item.urlTestTime),
    utQuality: readUnknownString(item, QUALITY_FIELD) ?? "",
    utRoute: readUnknownString(item, ROUTE_FIELD) ?? "",
  };
}

// A plain URL test after the quality test makes the quality result stale:
// the delay shown is then the plain one.
export function currentQualityOf(props: QualityProps): Quality | undefined {
  const quality = props.utQuality === "" ? undefined : parseQuality(props.utQuality);
  if (quality === undefined) {
    return undefined;
  }
  const tested = Number(props.utTime);
  return tested === 0 || tested <= Math.floor(quality.time / 1000) ? quality : undefined;
}

export function currentQuality(item: WithUnknown & { urlTestTime: bigint | number }): Quality | undefined {
  return currentQualityOf(qualityProps(item));
}

export function routeCheckOf(props: QualityProps): RouteCheck | undefined {
  return props.utRoute === "" ? undefined : parseRouteCheck(props.utRoute);
}

export function failureRate(quality: Quality): number {
  return quality.failures / quality.samples;
}

export function lossPercent(quality: Quality): number {
  return Math.round(failureRate(quality) * 100);
}

export function qualityScore(quality: Quality): number {
  if (quality.failures >= quality.samples) {
    return Infinity;
  }
  return quality.p90 + Math.round(failureRate(quality) * LOSS_PENALTY);
}

export function qualityTone(quality: Quality): DelayTone {
  if (quality.degraded || quality.failures >= quality.samples) {
    return "bad";
  }
  return urlTestDelayTone(qualityScore(quality));
}

// Marks a node's results: changes when a plain or a quality test ends.
export function testMarkerOf(props: QualityProps): string {
  const quality = props.utQuality === "" ? undefined : parseQuality(props.utQuality);
  return `${props.utTime}/${quality?.time ?? 0}`;
}

export function testMarker(item: WithUnknown & { urlTestTime: bigint | number }): string {
  return testMarkerOf(qualityProps(item));
}

// How long a node's quality test may take before the page stops waiting.
export function qualityTimeout(samples: number): number {
  return samples * SAMPLE_TIMEOUT + 2000;
}

export function qualityTestHeaders(): Record<string, string> {
  return { [TEST_URL_HEADER]: loadTestUrl(), [SAMPLES_HEADER]: String(loadQualitySamples()) };
}

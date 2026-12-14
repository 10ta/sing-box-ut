import { fromBinary } from "@bufbuild/protobuf";
import { BinaryWriter, WireType } from "@bufbuild/protobuf/wire";
import { describe, expect, it } from "vitest";

import { GroupItemSchema } from "../gen/daemon/started_service_pb";
import {
  QUALITY_FIELD,
  currentQuality,
  lossPercent,
  parseQuality,
  qualityScore,
  qualityTone,
  readQuality,
  testMarker,
  type Quality,
} from "./quality";

// A GroupItem as the kernel sends it: known fields, then the quality field
// that is not in the proto (daemon/quality_ut.go).
function wireItem(urlTestTime: number, payload: string | null) {
  const writer = new BinaryWriter();
  writer.tag(1, WireType.LengthDelimited).string("node");
  writer.tag(2, WireType.LengthDelimited).string("hysteria2");
  writer.tag(3, WireType.Varint).int64(urlTestTime);
  writer.tag(4, WireType.Varint).int32(120);
  if (payload !== null) {
    writer.tag(QUALITY_FIELD, WireType.LengthDelimited).string(payload);
  }
  return fromBinary(GroupItemSchema, writer.finish());
}

const payload = JSON.stringify({ t: 1_700_000_000_500, n: 10, f: 2, m: 120, p: 300 });

describe("quality field", () => {
  it("survives decoding next to the known fields", () => {
    const item = wireItem(1_700_000_000, payload);
    expect(item.tag).toBe("node");
    expect(item.urlTestDelay).toBe(120);
    expect(readQuality(item)).toEqual({
      time: 1_700_000_000_500,
      samples: 10,
      failures: 2,
      median: 120,
      p90: 300,
      degraded: false,
    });
  });

  it("is absent on items without it", () => {
    expect(readQuality(wireItem(1_700_000_000, null))).toBeUndefined();
  });

  it("is stale once a plain URL test is newer", () => {
    expect(currentQuality(wireItem(1_700_000_000, payload))).toBeDefined();
    expect(currentQuality(wireItem(0, payload))).toBeDefined(); // every sample failed: no history
    expect(currentQuality(wireItem(1_700_000_005, payload))).toBeUndefined();
  });

  it("changes the test marker", () => {
    const later = JSON.stringify({ t: 1_700_000_009_000, n: 10, f: 0, m: 100, p: 150 });
    expect(testMarker(wireItem(1_700_000_000, payload))).not.toBe(testMarker(wireItem(1_700_000_000, later)));
  });

  it("rejects malformed payloads", () => {
    expect(parseQuality("not json")).toBeUndefined();
    expect(parseQuality("[]")).toBeUndefined();
    expect(parseQuality(JSON.stringify({ t: 1, n: 0, f: 0, m: 0, p: 0 }))).toBeUndefined();
    expect(parseQuality(JSON.stringify({ t: 1, n: 10, f: -1, m: 0, p: 0 }))).toBeUndefined();
  });
});

describe("score", () => {
  const base: Quality = { time: 0, samples: 10, failures: 0, median: 100, p90: 300, degraded: false };

  it("adds a penalty for failures to the 90th percentile", () => {
    expect(qualityScore(base)).toBe(300);
    expect(qualityScore({ ...base, failures: 2 })).toBe(500);
    expect(lossPercent({ ...base, failures: 2 })).toBe(20);
    expect(qualityTone({ ...base, failures: 2 })).toBe("good");
    expect(qualityTone({ ...base, failures: 7 })).toBe("medium");
  });

  it("marks degraded and dead nodes bad", () => {
    expect(qualityTone({ ...base, degraded: true })).toBe("bad");
    expect(qualityScore({ ...base, failures: 10 })).toBe(Infinity);
    expect(qualityTone({ ...base, failures: 10 })).toBe("bad");
  });
});

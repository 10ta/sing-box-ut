import { create, toBinary } from "@bufbuild/protobuf";
import { StringValueSchema } from "@bufbuild/protobuf/wkt";
import { Code, ConnectError } from "@connectrpc/connect";
import { describe, expect, it } from "vitest";

import { ServerStream, dataFrame } from "./transport";

class FakeSocket {
  readyState = 1;
  closed = false;
  onmessage: ((event: { data: ArrayBuffer }) => void) | null = null;
  onerror: (() => void) | null = null;
  onclose: ((event: { reason: string }) => void) | null = null;
  close() {
    this.closed = true;
    this.readyState = 3;
  }
  push(bytes: Uint8Array) {
    this.onmessage?.({ data: bytes.slice().buffer });
  }
}

function frame(flag: number, body: Uint8Array): Uint8Array {
  const out = new Uint8Array(5 + body.length);
  out[0] = flag;
  new DataView(out.buffer).setUint32(1, body.length);
  out.set(body, 5);
  return out;
}

const text = (value: string) => new TextEncoder().encode(value);
const message = (value: string) => frame(0, toBinary(StringValueSchema, create(StringValueSchema, { value })));

function open(socket: FakeSocket, signal?: AbortSignal) {
  return new ServerStream(socket as unknown as WebSocket, StringValueSchema, signal);
}

async function collect(stream: ServerStream<typeof StringValueSchema>) {
  const values: string[] = [];
  for await (const item of stream.messages()) {
    values.push(item.value);
  }
  return values;
}

describe("WebSocket server stream", () => {
  it("yields messages split across WebSocket messages, then ends on status 0", async () => {
    const socket = new FakeSocket();
    const stream = open(socket);
    const result = collect(stream);
    const all = new Uint8Array([...frame(0x80, text("content-type: application/grpc\r\n")), ...message("a"), ...message("b")]);
    socket.push(all.slice(0, 7));
    socket.push(all.slice(7));
    socket.push(frame(0x80, text("grpc-status: 0\r\ngrpc-message: \r\n")));
    expect(await result).toEqual(["a", "b"]);
    expect(stream.header.get("content-type")).toBe("application/grpc");
    expect(socket.closed).toBe(true);
  });

  it("fails with the trailer's status", async () => {
    const socket = new FakeSocket();
    const stream = open(socket);
    const result = collect(stream);
    socket.push(frame(0x80, text("grpc-status: 16\r\ngrpc-message: bad%20secret\r\n")));
    const error = await result.catch((caught: unknown) => caught);
    expect(error).toBeInstanceOf(ConnectError);
    expect((error as ConnectError).code).toBe(Code.Unauthenticated);
    expect((error as ConnectError).rawMessage).toBe("bad secret");
  });

  it("fails when the socket closes without a status", async () => {
    const socket = new FakeSocket();
    const result = collect(open(socket));
    socket.push(message("a"));
    socket.onclose?.({ reason: "" });
    const error = await result.catch((caught: unknown) => caught);
    expect((error as ConnectError).code).toBe(Code.Unavailable);
  });

  it("ends and closes the socket on abort", async () => {
    const socket = new FakeSocket();
    const controller = new AbortController();
    const result = collect(open(socket, controller.signal));
    controller.abort();
    const error = await result.catch((caught: unknown) => caught);
    expect((error as ConnectError).code).toBe(Code.Canceled);
    expect(socket.closed).toBe(true);
  });
});

describe("client data frame", () => {
  it("is a 0 byte, an uncompressed flag, the length and the message", () => {
    expect(Array.from(dataFrame(new Uint8Array([7, 8])))).toEqual([0, 0, 0, 0, 0, 2, 7, 8]);
  });
});

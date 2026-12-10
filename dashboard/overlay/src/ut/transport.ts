// ut: the dashboard's subscriptions (server streams) over the API service's
// WebSocket endpoint, the one upstream already uses for bidirectional calls.
// As gRPC-web fetches over HTTP/1.1, each open subscription holds one of the
// browser's six connections per host, shared by all tabs (and briefly by the
// streams of a page just reloaded); unary calls such as URLTest then waited
// seconds for a free one. WebSockets do not count against that limit.
// Unary calls stay on the given transport. If a WebSocket cannot be opened
// (a proxy that does not pass upgrades), that call falls back to it as well.
import type {
  DescMessage,
  DescMethodStreaming,
  DescMethodUnary,
  MessageInitShape,
  MessageShape,
} from "@bufbuild/protobuf";
import { create, fromBinary, toBinary } from "@bufbuild/protobuf";
import { Code, ConnectError } from "@connectrpc/connect";
import type { ContextValues, StreamResponse, Transport, UnaryResponse } from "@connectrpc/connect";
import { createAsyncIterable } from "@connectrpc/connect/protocol";

import { serverConnectUrl, type Server } from "../api/config";

const SUBPROTOCOL = "grpc-websockets";
const OPEN_TIMEOUT = 5000;
const HALF_CLOSE = new Uint8Array([1]);
const SOCKET_OPEN = 1; // WebSocket.OPEN; CONNECTING is 0

export function withWebSocketStreams(transport: Transport, config: Server, language: string): Transport {
  if (typeof WebSocket === "undefined") {
    return transport;
  }
  return new WebSocketStreamTransport(transport, config, language);
}

class WebSocketStreamTransport implements Transport {
  constructor(
    private readonly base: Transport,
    private readonly config: Server,
    private readonly language: string,
  ) {}

  unary<I extends DescMessage, O extends DescMessage>(
    method: DescMethodUnary<I, O>,
    signal: AbortSignal | undefined,
    timeoutMs: number | undefined,
    header: HeadersInit | undefined,
    input: MessageInitShape<I>,
    contextValues?: ContextValues,
  ): Promise<UnaryResponse<I, O>> {
    return this.base.unary(method, signal, timeoutMs, header, input, contextValues);
  }

  async stream<I extends DescMessage, O extends DescMessage>(
    method: DescMethodStreaming<I, O>,
    signal: AbortSignal | undefined,
    timeoutMs: number | undefined,
    header: HeadersInit | undefined,
    input: AsyncIterable<MessageInitShape<I>>,
    contextValues?: ContextValues,
  ): Promise<StreamResponse<I, O>> {
    if (method.methodKind !== "server_streaming") {
      return this.base.stream(method, signal, timeoutMs, header, input, contextValues);
    }
    let request: MessageInitShape<I> | undefined;
    for await (const message of input) {
      request = message;
      break;
    }
    if (request === undefined) {
      throw new ConnectError("missing request message", Code.Internal);
    }
    let socket: WebSocket;
    try {
      socket = await openSocket(webSocketUrl(this.config, method), signal);
    } catch {
      if (signal?.aborted) {
        throw new ConnectError("operation was aborted", Code.Canceled);
      }
      return this.base.stream(method, signal, timeoutMs, header, createAsyncIterable([request]), contextValues);
    }
    const requestHeaders = new Headers(header);
    requestHeaders.set("content-type", "application/grpc-web+proto");
    requestHeaders.set("x-grpc-web", "1");
    requestHeaders.set("accept-language", this.language);
    if (this.config.secret) {
      requestHeaders.set("authorization", `Bearer ${this.config.secret}`);
    }
    if (timeoutMs !== undefined && timeoutMs > 0) {
      requestHeaders.set("grpc-timeout", `${Math.ceil(timeoutMs)}m`);
    }
    let headerText = "";
    requestHeaders.forEach((value, key) => {
      headerText += `${key}: ${value}\r\n`;
    });
    const response = new ServerStream<O>(socket, method.output, signal);
    socket.send(new TextEncoder().encode(headerText));
    socket.send(dataFrame(toBinary(method.input, create(method.input, request))));
    socket.send(HALF_CLOSE);
    return {
      stream: true,
      service: method.parent,
      method,
      header: response.header,
      trailer: response.trailer,
      message: response.messages(),
    };
  }
}

function webSocketUrl(config: Server, method: { parent: { typeName: string }; name: string }): string {
  const url = new URL(
    `${serverConnectUrl(config.url)}/${method.parent.typeName}/${method.name}`,
    window.location.href,
  );
  url.protocol = url.protocol === "https:" ? "wss:" : "ws:";
  return url.toString();
}

function openSocket(url: string, signal: AbortSignal | undefined): Promise<WebSocket> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(new Error("aborted"));
      return;
    }
    const socket = new WebSocket(url, [SUBPROTOCOL]);
    socket.binaryType = "arraybuffer";
    const finish = (error: Error | null) => {
      window.clearTimeout(timer);
      signal?.removeEventListener("abort", onAbort);
      socket.onopen = null;
      socket.onerror = null;
      socket.onclose = null;
      if (error === null) {
        resolve(socket);
      } else {
        socket.close();
        reject(error);
      }
    };
    const onAbort = () => finish(new Error("aborted"));
    const timer = window.setTimeout(() => finish(new Error("websocket open timed out")), OPEN_TIMEOUT);
    signal?.addEventListener("abort", onAbort, { once: true });
    socket.onopen = () => finish(null);
    socket.onerror = () => finish(new Error("websocket failed"));
    socket.onclose = () => finish(new Error("websocket closed"));
  });
}

// A client message: 0 (data, as opposed to the half-close byte 1), then a
// gRPC frame (uncompressed flag, big-endian length, message).
export function dataFrame(data: Uint8Array): Uint8Array<ArrayBuffer> {
  const frame = new Uint8Array(6 + data.length);
  frame[2] = (data.length >>> 24) & 0xff;
  frame[3] = (data.length >>> 16) & 0xff;
  frame[4] = (data.length >>> 8) & 0xff;
  frame[5] = data.length & 0xff;
  frame.set(data, 6);
  return frame;
}

export class ServerStream<O extends DescMessage> {
  readonly header = new Headers();
  readonly trailer = new Headers();
  private buffer = new Uint8Array(0);
  private queue: MessageShape<O>[] = [];
  private done = false;
  private error: ConnectError | null = null;
  private headersSeen = false;
  private wake: (() => void) | null = null;

  constructor(
    private readonly socket: WebSocket,
    private readonly schema: O,
    private readonly signal: AbortSignal | undefined,
  ) {
    socket.onmessage = (event) => this.receive(new Uint8Array(event.data as ArrayBuffer));
    socket.onerror = () => this.finish(new ConnectError("websocket failed", Code.Unavailable));
    socket.onclose = (event) =>
      this.finish(new ConnectError(event.reason || "websocket closed unexpectedly", Code.Unavailable));
    signal?.addEventListener("abort", this.onAbort, { once: true });
  }

  async *messages(): AsyncGenerator<MessageShape<O>> {
    try {
      for (;;) {
        const message = this.queue.shift();
        if (message !== undefined) {
          yield message;
          continue;
        }
        if (this.done) {
          if (this.error !== null) {
            throw this.error;
          }
          return;
        }
        await new Promise<void>((resolve) => {
          this.wake = resolve;
        });
      }
    } finally {
      this.finish(null);
    }
  }

  private onAbort = () => {
    this.finish(new ConnectError("operation was aborted", Code.Canceled));
  };

  private finish(error: ConnectError | null) {
    if (this.done) {
      return;
    }
    this.done = true;
    this.error = error;
    this.signal?.removeEventListener("abort", this.onAbort);
    this.socket.onmessage = null;
    this.socket.onerror = null;
    this.socket.onclose = null;
    if (this.socket.readyState <= SOCKET_OPEN) {
      this.socket.close();
    }
    this.notify();
  }

  private notify() {
    const wake = this.wake;
    this.wake = null;
    wake?.();
  }

  // The server sends gRPC-Web frames: flag 0x80 marks headers / trailers as
  // text, anything else a message.
  private receive(chunk: Uint8Array) {
    if (this.done) {
      return;
    }
    const merged = new Uint8Array(this.buffer.length + chunk.length);
    merged.set(this.buffer);
    merged.set(chunk, this.buffer.length);
    this.buffer = merged;
    while (this.buffer.length >= 5) {
      const flag = this.buffer[0];
      const length =
        ((this.buffer[1] << 24) | (this.buffer[2] << 16) | (this.buffer[3] << 8) | this.buffer[4]) >>> 0;
      if (this.buffer.length < 5 + length) {
        break;
      }
      const body = this.buffer.slice(5, 5 + length);
      this.buffer = this.buffer.slice(5 + length);
      if ((flag & 0x80) !== 0) {
        this.receiveMetadata(body);
        if (this.done) {
          return;
        }
        continue;
      }
      try {
        this.queue.push(fromBinary(this.schema, body));
      } catch (error) {
        this.finish(new ConnectError(`decode response: ${String(error)}`, Code.Internal));
        return;
      }
    }
    this.notify();
  }

  private receiveMetadata(body: Uint8Array) {
    const fields = new Headers();
    for (const line of new TextDecoder().decode(body).split("\r\n")) {
      const separator = line.indexOf(":");
      if (separator > 0) {
        fields.append(line.slice(0, separator).trim(), line.slice(separator + 1).trim());
      }
    }
    if (!this.headersSeen && !fields.has("grpc-status")) {
      this.headersSeen = true;
      fields.forEach((value, key) => this.header.append(key, value));
      return;
    }
    fields.forEach((value, key) => this.trailer.append(key, value));
    const code = Number(fields.get("grpc-status") ?? Code.Unknown);
    if (code === 0) {
      this.finish(null);
      return;
    }
    let message = fields.get("grpc-message") ?? "";
    try {
      message = decodeURIComponent(message);
    } catch {
      // keep it as sent
    }
    this.finish(new ConnectError(message, code as Code, this.trailer));
  }
}

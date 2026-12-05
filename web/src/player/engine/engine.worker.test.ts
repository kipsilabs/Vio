import { afterEach, describe, expect, it, vi } from "vitest";
import type { PageToWorkerMessage, WorkerToPageMessage } from "./protocol";
import type { EngineSourceSpec } from "./source";

/** A file whose packets start at 10 s, one key packet per second. */
const FIRST_TIMESTAMP = 10;
const packets = Array.from({ length: 12 }, (_, second) => ({
  timestamp: FIRST_TIMESTAMP + second,
  duration: 1,
  type: "key" as const,
  data: new Uint8Array(1),
}));
<<<<<<< HEAD
const keyLookups = vi.hoisted(() => [] as number[]);
=======
const file = vi.hoisted(() => ({
  packets: [] as Packet[],
  description: undefined as Uint8Array | undefined,
  keyLookups: [] as number[],
  /** Holds the next key lookup until the range reader's seek rejects it. */
  holdNextLookup: false,
  held: null as ((error: unknown) => void) | null,
  lookupErrors: [] as unknown[],
  /** The options of the latest `CustomSource` the worker built. */
  customSourceOptions: null as Record<string, unknown> | null,
}));
/** The range reader's cancellation error, shared by the fake reader and the assertions. */
const READ_CANCELLED = vi.hoisted(() => new Error("The read was cancelled by a seek"));

/** One length-prefixed (4-byte) access unit from NAL units. */
function accessUnit(...nals: number[][]): Uint8Array {
  const bytes: number[] = [];
  for (const nal of nals) bytes.push(0, 0, 0, nal.length, ...nal);
  return new Uint8Array(bytes);
}
const IDR_SLICE = [0x65, 0x88];
const NON_IDR_SLICE = [0x41, 0x9a];
/** SEI recovery point: recovery_frame_cnt 0, exact match, no broken link. */
const RECOVERY_POINT_SEI = [0x06, 0x06, 0x01, 0xc4, 0x80];
/** avcC record with 4-byte NAL lengths. */
const AVCC = new Uint8Array([1, 0x64, 0, 0x28, 0xff, 0xe0, 0]);

/**
 * A Blu-ray-style open-GOP stream: an IDR only at the start, then I-frames
 * with a recovery point that the container marks as keys. A picture after
 * each I-frame in decode order, behind one that shows after it, shows before
 * the I-frame and references the GOP before it.
 */
const openGop: Packet[] = (() => {
  const out: Packet[] = [];
  const add = (seconds: number, type: Packet["type"], data: Uint8Array, idr = false) =>
    out.push({ timestamp: FIRST_TIMESTAMP + seconds, duration: 0.5, type, data, idr });
  add(0, "key", accessUnit(IDR_SLICE), true);
  for (let t = 0.5; t < 3; t += 0.5) add(t, "delta", accessUnit(NON_IDR_SLICE));
  for (const gop of [3, 6]) {
    add(gop, "key", accessUnit(RECOVERY_POINT_SEI, NON_IDR_SLICE));
    add(gop + 0.5, "delta", accessUnit(NON_IDR_SLICE));
    add(gop - 0.5, "delta", accessUnit(NON_IDR_SLICE));
    for (let t = gop + 1; t < gop + 3; t += 0.5) add(t, "delta", accessUnit(NON_IDR_SLICE));
  }
  return out;
})();
>>>>>>> upstream/main

vi.mock("mediabunny", () => {
  class Input {
    async getPrimaryVideoTrack() {
      return {
        getDecoderConfig: async () => ({ codec: "avc1.640028" }),
        getCodec: async () => "avc",
        getCodedWidth: async () => 320,
        getCodedHeight: async () => 180,
        getDisplayWidth: async () => 320,
        getDisplayHeight: async () => 180,
        getRotation: async () => 0,
        getFlip: async () => false,
      };
    }
    async getFirstTimestamp() {
      return FIRST_TIMESTAMP;
    }
    async computeDuration() {
      return FIRST_TIMESTAMP + packets.length;
    }
  }
  class EncodedPacketSink {
<<<<<<< HEAD
    async getKeyPacket(timestamp: number) {
      keyLookups.push(timestamp);
      return [...packets].reverse().find((packet) => packet.timestamp <= timestamp) ?? null;
=======
    async getKeyPacket(timestamp: number, options?: { verifyKeyPackets?: boolean }) {
      file.keyLookups.push(timestamp);
      if (file.holdNextLookup) {
        file.holdNextLookup = false;
        try {
          await new Promise((_, reject) => (file.held = reject));
        } catch (error) {
          file.lookupErrors.push(error);
          throw error;
        }
      }
      // On Chromium, Mediabunny verifies only IDR slices as H.264 keys.
      const verified = options?.verifyKeyPackets === true && file.description !== undefined;
      return (
        [...file.packets]
          .reverse()
          .find(
            (packet) =>
              packet.type === "key" &&
              packet.timestamp <= timestamp &&
              (!verified || packet.idr === true),
          ) ?? null
      );
>>>>>>> upstream/main
    }
    async getFirstKeyPacket() {
      return packets[0];
    }
    async *packets(start: (typeof packets)[number]) {
      yield* packets.slice(packets.indexOf(start));
    }
  }
  return {
    ALL_FORMATS: [],
    Input,
    EncodedPacketSink,
    UrlSource: class {},
    CustomSource: class {
      constructor(options: Record<string, unknown>) {
        file.customSourceOptions = options;
      }
    },
  };
});
/**
 * A reader that opens ranged and, as the real one errors its streams, rejects the held read at
 * `seek()` with its cancellation error, then resolves one macrotask later.
 */
vi.mock("./rangeReader", () => ({
  READ_CANCELLED,
  RangeReader: class {
    async open() {
      return { mode: "ranged", size: 1 };
    }
    seek() {
      file.held?.(READ_CANCELLED);
      file.held = null;
      return new Promise<void>((resolve) => setTimeout(resolve, 0));
    }
    dispose() {}
  },
}));
vi.mock("./wasm/silo-audio-decoders.wasm?url", () => ({ default: "" }));

describe("engine worker", () => {
<<<<<<< HEAD
=======
  beforeEach(() => {
    file.packets = closedGop;
    file.description = undefined;
    file.keyLookups = [];
    file.holdNextLookup = false;
    file.held = null;
    file.lookupErrors = [];
    file.customSourceOptions = null;
  });

>>>>>>> upstream/main
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  it("plays a file that starts after zero from its first packet at position 0", async () => {
    const decoded: number[] = [];
    vi.stubGlobal(
      "VideoDecoder",
      class {
        static isConfigSupported = async () => ({ supported: true });
        state = "configured";
        decodeQueueSize = 0;
        configure() {}
        addEventListener() {}
        decode(chunk: { timestamp: number }) {
          decoded.push(chunk.timestamp / 1e6);
        }
        flush = async () => {};
        close() {}
      },
    );
    vi.stubGlobal(
      "EncodedVideoChunk",
      class {
        timestamp: number;
        constructor(init: { timestamp: number }) {
          this.timestamp = init.timestamp;
        }
      },
    );
<<<<<<< HEAD
=======
    return decoded;
  }

  async function openWorker(spec: Partial<EngineSourceSpec> = {}) {
>>>>>>> upstream/main
    const posted: WorkerToPageMessage[] = [];
    vi.spyOn(self, "postMessage").mockImplementation((message) =>
      posted.push(message as WorkerToPageMessage),
    );
    await import("./engine.worker");
    const send = (data: PageToWorkerMessage) =>
      (self.onmessage as (event: MessageEvent) => void)({ data } as MessageEvent);

    send({
      type: "open",
      source: {
        url: "/stream",
        headers: {},
        container: "mkv",
        durationSeconds: null,
        startSeconds: 0,
        video: { codec: "h264", width: 320, height: 180, transfer: "sdr", stripDolbyVision: false },
        audio: null,
        ...spec,
      },
    });
    await vi.waitFor(() => expect(posted.some((m) => m.type === "ready")).toBe(true));
    // The container's end time is 22 s; the file itself lasts 12.
    expect(posted.find((m) => m.type === "ready")).toMatchObject({
      info: { durationSeconds: 12 },
    });

    send({ type: "start", generation: 0, position: 5 });
    await vi.waitFor(() => expect(posted.some((m) => m.type === "video-ended")).toBe(true));
    // Position 5 is 5 s into the file, and decoded pictures carry player time.
    expect(keyLookups).toEqual([15]);
    expect(decoded).toEqual([5, 6, 7, 8, 9, 10, 11]);
  });

  it("drops the read a seek on the range reader cancels and starts the new run", async () => {
    // A fresh worker, so that this open's first start is its first.
    vi.resetModules();
    stubDecoder();
    const { posted, send } = await openWorker({ parallelRangeUrl: "/stripe" });
    // Mediabunny's cache off and no prefetch, so every read reaches the reader.
    expect(file.customSourceOptions).toMatchObject({ prefetchProfile: "none", maxCacheSize: 0 });

    file.holdNextLookup = true;
    send({ type: "start", generation: 20, position: 1 });
    await vi.waitFor(() => expect(file.held).not.toBeNull());
    send({ type: "start", generation: 21, position: 1 });
    await vi.waitFor(() =>
      expect(posted.some((m) => m.type === "video-ended" && m.generation === 21)).toBe(true),
    );
    expect(file.lookupErrors).toEqual([READ_CANCELLED]);
    expect(posted.filter((m) => m.type === "error")).toEqual([]);
  });

  it("starts only the newer of two seeks on the range reader in one task", async () => {
    vi.resetModules();
    stubDecoder();
    const { posted, send } = await openWorker({ parallelRangeUrl: "/stripe" });

    send({ type: "start", generation: 20, position: 1 });
    await vi.waitFor(() =>
      expect(posted.some((m) => m.type === "video-ended" && m.generation === 20)).toBe(true),
    );
    const lookups = file.keyLookups.length;
    send({ type: "start", generation: 21, position: 1 });
    send({ type: "start", generation: 22, position: 1 });
    await vi.waitFor(() =>
      expect(posted.some((m) => m.type === "video-ended" && m.generation === 22)).toBe(true),
    );
    expect(posted.some((m) => m.type === "video-ended" && m.generation === 21)).toBe(false);
    expect(file.keyLookups.length - lookups).toBe(1);
  });

  // In a real worker, a throw out of the message handler reaches the page's `worker.onerror`.
  it.each([
    ["the stock source", {}],
    ["the range reader", { parallelRangeUrl: "/stripe" }],
  ])("throws a failed start out of the message handler on %s", async (_, spec) => {
    vi.resetModules();
    stubDecoder();
    const { posted, send } = await openWorker(spec);

    send({ type: "start", generation: 30, position: 1 });
    await vi.waitFor(() =>
      expect(posted.some((m) => m.type === "video-ended" && m.generation === 30)).toBe(true),
    );
    vi.spyOn(VideoDecoder.prototype, "close").mockImplementation(() => {
      throw new Error("close boom");
    });
    expect(() => send({ type: "start", generation: 31, position: 1 })).toThrow("close boom");
  });
});

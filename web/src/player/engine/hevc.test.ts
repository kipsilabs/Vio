import { describe, expect, it } from "vitest";
import { hevcLengthSize, stripDolbyVisionNalUnits } from "./hevc";
// @vitest-environment node
import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import {
  ALL_FORMATS,
  BufferSource,
  BufferTarget,
  EncodedPacket,
  EncodedVideoPacketSource,
  Input,
  Mp4OutputFormat,
  Output,
} from "mediabunny";
import { describe, expect, it } from "vitest";
import { serverVideoCodec } from "./decoderAdapters";
import { prepareHevcAccessUnit, retagHevcDecoderConfig, retagHevcSps } from "./hevc";

/** One 4-byte length-prefixed NAL unit with the given type and layer id. */
function nal(type: number, layer = 0, payload = [0xaa, 0xbb]): number[] {
  const header = [(type << 1) | (layer >> 5), ((layer & 0x1f) << 3) | 1];
  const body = [...header, ...payload];
  return [0, 0, 0, body.length, ...body];
}

describe("stripDolbyVisionNalUnits", () => {
  it("removes RPU, wrapped enhancement-layer and layer>0 units", () => {
    const vps = nal(32);
    const slice = nal(1);
    const input = new Uint8Array([...vps, ...nal(62), ...slice, ...nal(63), ...nal(1, 1)]);
    expect(Array.from(stripDolbyVisionNalUnits(input, 4))).toEqual([...vps, ...slice]);
  });

  it("returns the same buffer when there is nothing to remove", () => {
    const input = new Uint8Array([...nal(19), ...nal(1)]);
    expect(stripDolbyVisionNalUnits(input, 4)).toBe(input);
  });

  it("leaves data that does not parse as length-prefixed units untouched", () => {
    const input = new Uint8Array([0, 0, 1, 0x40, 0x01]);
    expect(stripDolbyVisionNalUnits(input, 4)).toBe(input);
  });
});

describe("hevcLengthSize", () => {
  it("reads lengthSizeMinusOne from an hvcC record", () => {
    const record = new Uint8Array(23);
    record[21] = 0xf3;
    expect(hevcLengthSize(record)).toBe(4);
    expect(hevcLengthSize(new Uint8Array(4))).toBeNull();
describe("retagHevcSps", () => {
  // Each fixture's expected unit is what ffmpeg's hevc_metadata filter writes,
  // so the SPS walk is checked against an independent parser.
  it.each(fixtures)("rewrites the colour description like ffmpeg ($name)", (entry) => {
    const result = retagHevcSps(bytes(entry.sps));
    expect(result === null ? null : hex(result)).toBe(entry.retagged);
  });

  it("gives up on a truncated SPS", () => {
    expect(retagHevcSps(bytes(fixture("x265").sps).subarray(0, 20))).toBeNull();
  });
});

describe("prepareHevcAccessUnit", () => {
  const sps = bytes(fixture("x265").sps);
  const retagged = bytes(fixture("x265").retagged!);

  it("strips Dolby Vision units and retags the SPS in one pass", () => {
    const vps = nal(32);
    const slice = nal(19);
    const input = new Uint8Array([
      ...prefixed(vps),
      ...prefixed(sps),
      ...prefixed(nal(62)),
      ...prefixed(slice),
      ...prefixed(nal(63)),
      ...prefixed(nal(1, 1)),
    ]);
    const output = prepareHevcAccessUnit(input, 4, { stripDolbyVision: true, retagColor: true });
    expect(Array.from(output)).toEqual([
      ...prefixed(vps),
      ...prefixed(retagged),
      ...prefixed(slice),
    ]);
  });
});

describe("retagHevcDecoderConfig", () => {
  /** An hvcC record holding one array per unit, with `trailer` after the arrays. */
  function record(units: Array<number[] | Uint8Array>, trailer: number[] = []): Uint8Array {
    const header = new Array<number>(23).fill(0);
    header[0] = 1;
    header[21] = 0xf3;
    header[22] = units.length;
    const arrays = units.flatMap((unit) => {
      const body = Array.from(unit);
      return [0x80 | ((body[0]! >> 1) & 0x3f), 0, 1, body.length >> 8, body.length & 0xff, ...body];
    });
    return new Uint8Array([...header, ...arrays, ...trailer]);
  }

  it.each(["dvh1", "dvhe"])(
    "exposes %s HEVC configuration only for a proven base",
    async (entry) => {
      const target = new BufferTarget();
      const output = new Output({ format: new Mp4OutputFormat(), target });
      const video = new EncodedVideoPacketSource("hevc");
      output.addVideoTrack(video);
      await output.start();
      const description = record([bytes(fixture("x265").sps)]);
      await video.add(new EncodedPacket(new Uint8Array(prefixed(nal(19))), "key", 0, 1), {
        decoderConfig: { codec: "hvc1.2.4.L120.B0", codedWidth: 64, codedHeight: 64, description },
      });
      await output.finalize();
      // The muxer only writes hvc1. Change the sample entry in this one-track fixture.
      const file = Buffer.from(target.buffer!);
      const offset = file.indexOf("hvc1", file.indexOf("stsd"));
      expect(offset).toBeGreaterThan(0);
      file.write(entry, offset);
      const input = new Input({ formats: ALL_FORMATS, source: new BufferSource(file) });
      try {
        const [track] = await input.getVideoTracks();
        expect(await serverVideoCodec(track!, false)).toBeNull();
        expect(await serverVideoCodec(track!, true)).toBe("hevc");
        expect((await track!.getDecoderConfig())?.description).toEqual(description);
      } finally {
        input.dispose();
      }
    },
  );

  it("retags the SPS and keeps the rest of the record", () => {
    const vps = nal(32);
    const pps = nal(34);
    const entry = fixture("x265sl");
    const output = retagHevcDecoderConfig(record([vps, bytes(entry.sps), pps], [0xde, 0xad]));
    expect(hex(output)).toBe(hex(record([vps, bytes(entry.retagged!), pps], [0xde, 0xad])));
  });
});

/**
 * HEVC helpers for presenting a Dolby Vision stream through its base layer.
 *
 * A Dolby Vision HEVC track interleaves base-layer NAL units with the RPU
 * (NAL type 62) and, for Profile 7 in one track, the enhancement layer wrapped
 * in NAL type 63 or carried with `nuh_layer_id > 0`. An ordinary decoder is
 * only guaranteed to ignore none of these, so they are removed before decode.
 */

const NAL_UNSPEC62_RPU = 62;
const NAL_UNSPEC63_ENHANCEMENT = 63;

/**
 * NAL length-field size from an `hvcC` record (byte 21, low two bits plus
 * one), or null when the record is too short to hold it.
 */
function hevcLengthSize(hvcC: Uint8Array | null | undefined): number | null {
  if (!hvcC || hvcC.byteLength < 23) return null;
  return (hvcC[21]! & 0x03) + 1;
}

/**
 * Removes Dolby Vision RPU and enhancement-layer NAL units from one
 * length-prefixed access unit. Returns the input unchanged when it holds none,
 * and the input as-is when it does not parse as length-prefixed NAL units.
 */
export function stripDolbyVisionNalUnits(data: Uint8Array, lengthSize: number): Uint8Array {
  const keep: Array<[number, number]> = [];
  let kept = 0;
  let removed = false;
  let offset = 0;
  while (offset < data.byteLength) {
    if (offset + lengthSize > data.byteLength) return data;
    let length = 0;
    for (let i = 0; i < lengthSize; i++) length = length * 256 + data[offset + i]!;
    const start = offset + lengthSize;
    const end = start + length;
    if (length < 2 || end > data.byteLength) return data;
    const type = (data[start]! >> 1) & 0x3f;
    const layer = ((data[start]! & 0x01) << 5) | (data[start + 1]! >> 3);
    if (type === NAL_UNSPEC62_RPU || type === NAL_UNSPEC63_ENHANCEMENT || layer > 0) {
      removed = true;
    } else {
      keep.push([offset, end]);
      kept += end - offset;
    }
    offset = end;
  }
  if (!removed) return data;
  const out = new Uint8Array(kept);
  let cursor = 0;
  for (const [start, end] of keep) {
    out.set(data.subarray(start, end), cursor);
    cursor += end - start;
  }
  return out;
}

/**
 * NAL length-field size from an `hvcC` record (byte 21, low two bits plus
 * one), or null when the record is too short to hold it.
 */
export function hevcLengthSize(hvcC: Uint8Array | null | undefined): number | null {
  if (!hvcC || hvcC.byteLength < 23) return null;
  return (hvcC[21]! & 0x03) + 1;
}

export interface HevcAccessUnitOptions {
  /** Remove Dolby Vision RPU and enhancement-layer NAL units. */
  stripDolbyVision: boolean;
  /** Rewrite in-band SPS colour descriptions to the import tag. */
  retagColor: boolean;
}

/** How each access unit of an HEVC track is prepared before decode. */
export interface HevcPreparation {
  lengthSize: number;
  options: HevcAccessUnitOptions;
}

/**
 * Prepares an HEVC track for decode as `options` say: its `hvcC` record, with
 * the SPS retagged when asked, and how each access unit is prepared, or null
 * when access units need no change.
 */
export function prepareHevcTrack(
  hvcC: Uint8Array,
  options: HevcAccessUnitOptions,
): { description: Uint8Array; units: HevcPreparation | null } {
  const description = options.retagColor ? retagHevcDecoderConfig(hvcC) : hvcC;
  const lengthSize = hevcLengthSize(hvcC);
  const needed = options.stripDolbyVision || options.retagColor;
  return { description, units: needed && lengthSize ? { lengthSize, options } : null };
}

/**
 * Prepares one length-prefixed access unit for decode as `options` say.
 * Returns the input itself when nothing changes, including when it does not
 * parse as length-prefixed NAL units.
 */
export function prepareHevcAccessUnit(
  data: Uint8Array,
  lengthSize: number,
  options: HevcAccessUnitOptions,
): Uint8Array {
  const units = nalUnitRanges(data, lengthSize, 2);
  if (!units) return data;
  // Most access units hold nothing to change: leave them without copying.
  const touched = units.some(([start]) => {
    const type = nalType(data, start);
    const layer = nalLayer(data, start);
    if (options.retagColor && type === NAL_SPS && layer === 0) return true;
    return (
      options.stripDolbyVision &&
      (type === NAL_UNSPEC62_RPU || type === NAL_UNSPEC63_ENHANCEMENT || layer > 0)
    );
  });
  if (!touched) return data;
  const kept: Uint8Array[] = [];
  let changed = false;
  for (const [start, end] of units) {
    const type = nalType(data, start);
    const layer = nalLayer(data, start);
    if (
      options.stripDolbyVision &&
      (type === NAL_UNSPEC62_RPU || type === NAL_UNSPEC63_ENHANCEMENT || layer > 0)
    ) {
      changed = true;
      continue;
    }
    const unit = data.subarray(start, end);
    const retagged =
      options.retagColor && type === NAL_SPS && layer === 0 ? retagHevcSps(unit) : null;
    if (retagged && retagged.byteLength < 2 ** (8 * lengthSize)) {
      kept.push(retagged);
      changed = true;
    } else {
      kept.push(unit);
    }
  }
  if (!changed) return data;
  const out = new Uint8Array(kept.reduce((sum, unit) => sum + lengthSize + unit.byteLength, 0));
  let cursor = 0;
  for (const unit of kept) {
    for (let i = lengthSize - 1; i >= 0; i--) {
      out[cursor + i] = Math.floor(unit.byteLength / 2 ** (8 * (lengthSize - 1 - i))) & 0xff;
    }
    out.set(unit, cursor + lengthSize);
    cursor += lengthSize + unit.byteLength;
  }
  return out;
}

/**
 * The `hvcC` record with every base-layer SPS's colour description rewritten
 * to the import tag. Returns the input itself when nothing changes or the
 * record does not parse.
 */
export function retagHevcDecoderConfig(hvcC: Uint8Array): Uint8Array {
  if (hvcC.byteLength < 23) return hvcC;
  const parts: Uint8Array[] = [hvcC.subarray(0, 23)];
  let pos = 23;
  let changed = false;
  const arrays = hvcC[22]!;
  for (let a = 0; a < arrays; a++) {
    if (pos + 3 > hvcC.byteLength) return hvcC;
    const type = hvcC[pos]! & 0x3f;
    const count = (hvcC[pos + 1]! << 8) | hvcC[pos + 2]!;
    parts.push(hvcC.subarray(pos, pos + 3));
    pos += 3;
    for (let n = 0; n < count; n++) {
      if (pos + 2 > hvcC.byteLength) return hvcC;
      const length = (hvcC[pos]! << 8) | hvcC[pos + 1]!;
      const end = pos + 2 + length;
      if (length < 2 || end > hvcC.byteLength) return hvcC;
      const unit = hvcC.subarray(pos + 2, end);
      pos = end;
      const retagged = type === NAL_SPS && nalLayer(unit, 0) === 0 ? retagHevcSps(unit) : null;
      if (retagged && retagged.byteLength <= 0xffff) {
        changed = true;
        parts.push(Uint8Array.of(retagged.byteLength >> 8, retagged.byteLength & 0xff), retagged);
      } else {
        parts.push(hvcC.subarray(end - length - 2, end));
      }
    }
  }
  if (!changed) return hvcC;
  parts.push(hvcC.subarray(pos));
  const out = new Uint8Array(parts.reduce((sum, part) => sum + part.byteLength, 0));
  let cursor = 0;
  for (const part of parts) {
    out.set(part, cursor);
    cursor += part.byteLength;
  }
  return out;
}

/**
 * One SPS NAL unit (with its two-byte header) with its colour primaries and
 * transfer rewritten to the import tag, or null when there is nothing to
 * rewrite: the SPS has no colour description, already carries the tag, or
 * does not parse.
 */
export function retagHevcSps(unit: Uint8Array): Uint8Array | null {
  if (unit.byteLength < 3) return null;
  const rbsp = unescapeRbsp(unit.subarray(2));
  let offset: number | null;
  try {
    offset = colourDescriptionOffset(rbsp);
  } catch {
    return null;
  }
  if (offset === null) return null;
  const reader = new BitReader(rbsp);
  reader.position = offset;
  const { primaries, transfer } = IMPORT_COLOR_CODE_POINTS;
  if (reader.bits(8) === primaries && reader.bits(8) === transfer) return null;
  const patched = rbsp.slice();
  writeBits(patched, offset, 8, primaries);
  writeBits(patched, offset + 8, 8, transfer);
  const escaped = escapeRbsp(patched);
  const out = new Uint8Array(2 + escaped.byteLength);
  out.set(unit.subarray(0, 2));
  out.set(escaped, 2);
  return out;
}

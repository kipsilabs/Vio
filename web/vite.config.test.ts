// @vitest-environment node

// TODO: this file loads vite.config.ts, whose @tailwindcss/vite import calls
// node:module register at load time, which Vitest does not allow in VM
// contexts, so it runs on the threads pool (THREADS_TESTS in vite.config.ts).
// Make it VM-safe and drop it from that list.

import { randomBytes } from "node:crypto";
import {
  existsSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import path from "node:path";
import { brotliDecompressSync, gunzipSync } from "node:zlib";
import type { ResolvedConfig, Rollup } from "vite";
import { afterEach, beforeEach, describe, expect, it } from "vitest";
import { precompressStaticAssets } from "./vite.config";

/**
 * The Go frontend handler (internal/server/frontend.go) serves a file's .br or
 * .gz sidecar when the client accepts it, so any file type this plugin skips
 * ships uncompressed.
 */
describe("precompressStaticAssets", () => {
  let dir: string;

  beforeEach(() => {
    dir = mkdtempSync(path.join(tmpdir(), "silo-precompress-"));
  });

  afterEach(() => {
    rmSync(dir, { recursive: true, force: true });
  });

  async function build(files: Record<string, Buffer>) {
    for (const [fileName, bytes] of Object.entries(files)) {
      mkdirSync(path.dirname(path.join(dir, fileName)), { recursive: true });
      writeFileSync(path.join(dir, fileName), bytes);
    }
    const plugin = precompressStaticAssets();
    const { configResolved, closeBundle } = plugin;
    if (typeof configResolved !== "function" || typeof closeBundle !== "function") {
      throw new Error("precompressStaticAssets hooks are not plain functions");
    }
    await configResolved.call(
      {} as never,
      { root: dir, build: { outDir: "." } } as unknown as ResolvedConfig,
    );
    await closeBundle.call({} as Rollup.PluginContext);
  }

  const compressible = Buffer.from("(module (func $render))\n".repeat(200));

  it("writes brotli and gzip sidecars for bundled and public files", async () => {
    const names = [
      "assets/app.js",
      "assets/app.css",
      "assets/jassub-worker-modern.wasm",
      // Copied from public/: stable URLs outside /assets/.
      "sw.js",
      "favicon.ico",
      "vendor/pdfjs/pdf.worker.min.mjs",
      "vendor/pdfjs/standard_fonts/LiberationSans-Regular.ttf",
    ];
    await build(Object.fromEntries(names.map((name) => [name, compressible])));

    for (const name of names) {
      const file = path.join(dir, name);
      expect(brotliDecompressSync(readFileSync(`${file}.br`)), `${name}.br`).toEqual(compressible);
      expect(gunzipSync(readFileSync(`${file}.gz`)), `${name}.gz`).toEqual(compressible);
    }
  });

  it("skips compressed formats, the shell, small files, and sidecars that would not be smaller", async () => {
    const files = {
      "assets/font.woff": compressible,
      "assets/font.woff2": compressible,
      "vendor/pdfjs/cmaps/UniJIS-UTF8-H.bcmap": compressible,
      // The server renders the shell from index.html and never serves it as a file.
      "index.html": compressible,
      "assets/tiny.wasm": compressible.subarray(0, 512),
      "vendor/random.mjs": randomBytes(4096),
    };
    await build(files);

    for (const name of Object.keys(files)) {
      expect(existsSync(path.join(dir, `${name}.br`)), `${name}.br`).toBe(false);
      expect(existsSync(path.join(dir, `${name}.gz`)), `${name}.gz`).toBe(false);
    }
  });

});

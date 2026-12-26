package playback

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func writeExecutable(t *testing.T, path string, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

// Fansub releases attach far more fonts than the bundle holds, often in
// alphabetical order, so the fonts a script names can come after the limit.
// The bundle must hold the attachments whose family the script names first,
// found by the names inside each font rather than its file name, then fill
// the rest in container order.
func TestExtractSubtitleFontBundleKeepsScriptFontsFirst(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script test helper is unix-only")
	}
	const packBytes = 40 << 20
	if maxSubtitleFontBytes <= 32<<20 || maxSubtitleFontBytes < packBytes {
		t.Fatalf("font bundle cap = %d, want a bound above the old 32 MiB ceiling and at least %d", maxSubtitleFontBytes, packBytes)
	}

	dir := t.TempDir()
	ffmpeg := filepath.Join(dir, "ffmpeg")
	writeExecutable(t, filepath.Join(dir, "ffprobe"), `#!/bin/sh
printf '%s' '{"streams":[{"index":2,"extradata_size":41943040,"codec_name":"ttf","codec_type":"attachment","tags":{"filename":"Pack.ttf"}}]}'
`)
	writeExecutable(t, ffmpeg, `#!/bin/sh
for a in "$@"; do
  case "$a" in
    -dump_attachment:2) head -c 41943040 /dev/zero; exit 0 ;;
  esac
done
`)

	fonts, err := ExtractAttachedSubtitleFonts(context.Background(), "input.mkv", ffmpeg)
	if err != nil {
		t.Fatalf("40 MiB pack failed under the current cap: %v", err)
	}
	if len(fonts) != 1 || len(fonts[0].Data) != packBytes {
		t.Fatalf("extracted %d fonts, first %d bytes, want one %d-byte font", len(fonts), len(fonts[0].Data), packBytes)
	}

	if _, err := dumpFontAttachments(context.Background(), "input.mkv", ffmpeg,
		[]attachmentProbeStream{{Index: 2, ExtraDataSize: maxSubtitleFontBytes + 1}}, 0, maxSubtitleFontBytes); err == nil {
		t.Fatal("a pack past the hard ceiling must fail closed instead of buffering")
	}
}

// A crafted collection gives each directory its own header over one shared
// name table, each seeing a slightly different slice of it so no two look
// alike, and fills the table with records that repeat one name. Without a
// budget on the records examined it decodes the table 256 times, about 11 s
// of CPU per attachment, past the extraction deadline.
func TestFontNamesBoundsCraftedCollection(t *testing.T) {
	const records = 65535
	table := binary.BigEndian.AppendUint16(nil, 0)
	table = binary.BigEndian.AppendUint16(table, records)
	// Storage at 0: every record names the same 256 bytes.
	table = binary.BigEndian.AppendUint16(table, 0)
	for range records {
		for _, v := range []uint16{1, 0, 0, fontNameIDFamily, maxFontNameBytes, 0} {
			table = binary.BigEndian.AppendUint16(table, v)
		}
	}
	if len(embeddedFontNames(font[:20])) != 0 {
		t.Fatal("a truncated name table must yield no names")
	}
}

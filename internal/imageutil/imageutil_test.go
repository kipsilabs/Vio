//go:build !silo_node

package imageutil

import (
	"bytes"
	"compress/gzip"
	"compress/zlib"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"github.com/h2non/bimg"
	_ "golang.org/x/image/webp"
)

// largeTestJPEG encodes a width×height gradient so the bytes are a real,
// decodable JPEG of meaningful dimensions rather than a fixture file.
func largeTestJPEG(t testing.TB, width, height int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.SetNRGBA(x, y, color.NRGBA{
				R: uint8(x * 255 / width),
				G: uint8(y * 255 / height),
				B: uint8((x + y) * 255 / (width + height)),
				A: 255,
			})
		}
	}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85}); err != nil {
		t.Fatalf("encode test jpeg: %v", err)
	}
	return buf.Bytes()
}

func BenchmarkThumbhashLargeJPEG(b *testing.B) {
	data := largeTestJPEG(b, 6000, 4000)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		if _, err := Thumbhash(data); err != nil {
			b.Fatalf("Thumbhash: %v", err)
		}
	}
}

func testPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, width, height))
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			img.Set(x, y, color.RGBA{R: uint8(x), G: uint8(y), B: 99, A: 255})
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

// withPNGDimensions rewrites the IHDR width and height of a PNG, keeping the
// chunk CRC valid, so a small file declares an arbitrarily large raster.
func withPNGDimensions(t *testing.T, data []byte, width, height uint32) []byte {
	t.Helper()
	out := bytes.Clone(data)
	// Signature (8) + length (4) + "IHDR" (4), then width, height.
	const ihdr = 8 + 4
	if string(out[ihdr:ihdr+4]) != "IHDR" {
		t.Fatal("IHDR is not the first chunk")
	}
	binary.BigEndian.PutUint32(out[ihdr+4:], width)
	binary.BigEndian.PutUint32(out[ihdr+8:], height)
	binary.BigEndian.PutUint32(out[ihdr+4+13:], crc32.ChecksumIEEE(out[ihdr:ihdr+4+13]))
	return out
}

// TMDB serves logos as SVGs whose canvas is a few dozen units wide. Drawn at
// that canvas, every rung of a logo was a 54px image. The size asked for is
// small enough for any node's decode budget, so the result does not depend on
// the test machine's memory.
func TestRasterizeWithinDrawsSVGAtTheRequestedSize(t *testing.T) {
	const maxDim = 1000
	cases := map[string]struct {
		svg                 string
		wantWidth, wantHigh int
	}{
		"viewBox only": {
			svg:       `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 53.921 24"><rect width="53.921" height="24" fill="#f64312"/></svg>`,
			wantWidth: maxDim, wantHigh: 445,
		},
		// The declared size rounds to 1x1; the raster must still be maxDim.
		"fractional canvas": {
			svg:       `<svg xmlns="http://www.w3.org/2000/svg" width="1.49" height="1.49"><rect width="1.49" height="1.49"/></svg>`,
			wantWidth: maxDim, wantHigh: maxDim,
		},
		// Self-contained vector features real SVG exports use stay accepted:
		// plain SVG 1.1 DOCTYPE, Latin-1 declaration, internal #fragment hrefs
		// and CSS url(#...), <feImage href="#...">, and non-CSS apostrophes.
		"vector features": {
			svg: `<?xml version="1.0" encoding="ISO-8859-1"?>` +
				`<!DOCTYPE svg PUBLIC "-//W3C//DTD SVG 1.1//EN" "http://www.w3.org/Graphics/SVG/1.1/DTD/svg11.dtd">` +
				`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xlink="http://www.w3.org/1999/xlink" viewBox="0 0 100 50">` +
				`<metadata><xmpGImg:image xmlns:xmpGImg="http://ns.adobe.com/xap/1.0/g/img/">/9j/4AAQ</xmpGImg:image></metadata>` +
				`<style>.cls { fill: url(#grad); }</style>` +
				`<defs>` +
				`<linearGradient id="grad"><stop offset="0" stop-color="#f64312"/></linearGradient>` +
				`<rect id="box" width="100" height="50" class="cls"/>` +
				`<filter id="f"><feImage href="#box"/></filter>` +
				`</defs>` +
				`<a href="https://example.org"><g data-name="Director's Cut"><use xlink:href="#box" filter="url('#f')"/></g></a>` +
				`</svg>`,
			wantWidth: maxDim, wantHigh: 500,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			rasterized, err := RasterizeWithin([]byte(tc.svg), maxDim)
			if err != nil {
				t.Fatalf("RasterizeWithin: %v", err)
			}
			size, err := bimg.NewImage(rasterized).Size()
			if err != nil {
				t.Fatalf("Size: %v", err)
			}
			// libvips rounds each edge, so allow a pixel either way.
			if abs(size.Width-tc.wantWidth) > 1 || abs(size.Height-tc.wantHigh) > 1 {
				t.Fatalf("rasterized to %dx%d, want %dx%d", size.Width, size.Height, tc.wantWidth, tc.wantHigh)
			}
		})
	}
}

// solid1BitPNG builds a valid, tightly compressed width×height 1-bit grayscale
// PNG without allocating a full RGBA raster, so a >maxSourcePixels bomb is
// only a few kilobytes on the wire.
func solid1BitPNG(t *testing.T, width, height int) []byte {
	t.Helper()
	var out bytes.Buffer
	out.Write([]byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'})
	writeChunk := func(typ string, payload []byte) {
		var hdr [4]byte
		binary.BigEndian.PutUint32(hdr[:], uint32(len(payload)))
		out.Write(hdr[:])
		out.WriteString(typ)
		out.Write(payload)
		sum := crc32.NewIEEE()
		sum.Write([]byte(typ))
		sum.Write(payload)
		binary.BigEndian.PutUint32(hdr[:], sum.Sum32())
		out.Write(hdr[:])
	}
	ihdr := make([]byte, 13)
	binary.BigEndian.PutUint32(ihdr[0:4], uint32(width))
	binary.BigEndian.PutUint32(ihdr[4:8], uint32(height))
	ihdr[8] = 1 // 1-bit grayscale
	writeChunk("IHDR", ihdr)

	row := make([]byte, 1+(width+7)/8)
	var idat bytes.Buffer
	zw, err := zlib.NewWriterLevel(&idat, zlib.BestCompression)
	if err != nil {
		t.Fatal(err)
	}
	for range height {
		if _, err := zw.Write(row); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	writeChunk("IDAT", idat.Bytes())
	writeChunk("IEND", nil)
	return out.Bytes()
}

// A 1x1 SVG embedding a raster or nested SVG via data: URI, CSS url(),
// XInclude, xml-stylesheet, DTD entity, or gzip compression would bypass the
// decode budget if handed straight to libvips/librsvg. Every vector must be
// refused with ErrInvalidImage before libvips decodes it.
func TestRasterizeWithinRejectsSVGDecodeBombs(t *testing.T) {
	// 10001x10000 exceeds maxSourcePixels (100M) while compressing to ~12 KiB.
	bombB64 := base64.StdEncoding.EncodeToString(solid1BitPNG(t, 10_001, 10_000))
	tinyB64 := base64.StdEncoding.EncodeToString(solid1BitPNG(t, 4, 4))

	nestedImageSVG := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><image width="1" height="1" href="data:image/png;base64,%s"/></svg>`, tinyB64)))
	nestedPatternSVG := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg"><pattern id="p" width="1" height="1"><image width="1" height="1" href="data:image/png;base64,%s"/></pattern></svg>`, tinyB64)))
	nestedGroupSVG := base64.StdEncoding.EncodeToString([]byte(fmt.Sprintf(
		`<svg xmlns="http://www.w3.org/2000/svg"><g id="g"><image width="1" height="1" href="data:image/png;base64,%s"/></g></svg>`, tinyB64)))

	cases := map[string]string{
		"image href oversized PNG": fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><image width="1" height="1" href="data:image/png;base64,%s"/></svg>`, bombB64),
		"image xlink:href oversized PNG": fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xl="http://www.w3.org/1999/xlink" width="1" height="1"><image width="1" height="1" xl:href="data:image/png;base64,%s"/></svg>`, bombB64),
		"feImage href oversized PNG": fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><defs><filter id="f"><feImage href="data:image/png;base64,%s"/></filter></defs><rect width="1" height="1" filter="url(#f)"/></svg>`, bombB64),
		"nested data:image/svg+xml in image": fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><image width="1" height="1" href="data:image/svg+xml;base64,%s"/></svg>`, nestedImageSVG),
		"nested data:image/svg+xml in use": fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><use href="data:image/svg+xml;base64,%s#g"/></svg>`, nestedGroupSVG),
		"nested data:image/svg+xml in fill url()": fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><rect width="1" height="1" fill="url(data:image/svg+xml;base64,%s#p)"/></svg>`, nestedPatternSVG),
		"css escaped url() in style element": fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><style>rect { fill: u\72\6c ("\64 ata:image/svg+xml;base64,%s#p"); }</style><rect width="1" height="1"/></svg>`, nestedPatternSVG),
		"css line-continuation url() in style": fmt.Sprintf(
			"<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"1\" height=\"1\"><style>rect { fill: url(\"da\\\nta:image/svg+xml;base64,%s#p\"); }</style><rect width=\"1\" height=\"1\"/></svg>", nestedPatternSVG),
		"css unclosed string before url()": fmt.Sprintf(
			"<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"1\" height=\"1\"><style>a{font-family:\"x\n}rect{fill:url(\"data:image/svg+xml;base64,%s#p\");}</style><rect width=\"1\" height=\"1\"/></svg>", nestedPatternSVG),
		"eof-closed url() in presentation attribute": fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><rect width="1" height="1" fill='url("data:image/svg+xml;base64,%s#p'/></svg>`, nestedPatternSVG),
		"css @import split by XML comment": `<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><style>@im<!--x-->port "data:text/css,rect{fill:red}";</style><rect width="1" height="1"/></svg>`,
		"xml-stylesheet processing instruction": fmt.Sprintf(
			`<?xml-stylesheet type="text/css" href="data:text/css,rect{fill:url(data:image/svg+xml;base64,%s#p)}"?><svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><rect width="1" height="1"/></svg>`, nestedPatternSVG),
		"XInclude data URI": fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" xmlns:xi="http://www.w3.org/2001/XInclude" width="1" height="1"><xi:include href="data:image/svg+xml;base64,%s"/></svg>`, nestedImageSVG),
		"style attribute literal LF in CSS string": fmt.Sprintf(
			"<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"1\" height=\"1\"><rect width=\"1\" height=\"1\" style=\"x:'A\n' ; fill: url(data:image/svg+xml;base64,%s#p) ; y:'\"/></svg>", nestedPatternSVG),
		"style attribute literal CR in CSS string": fmt.Sprintf(
			"<svg xmlns=\"http://www.w3.org/2000/svg\" width=\"1\" height=\"1\"><rect width=\"1\" height=\"1\" style=\"x:'A\r' ; fill: url(data:image/svg+xml;base64,%s#p) ; y:'\"/></svg>", nestedPatternSVG),
		"style attribute entity newline in CSS string": fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><rect width="1" height="1" style="x:'A&#10; ; fill: url(data:image/svg+xml;base64,%s#p) ; y:'"/></svg>`, nestedPatternSVG),
		"style attribute comment opener in CSS string": fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><rect width="1" height="1" style="x:'/*' ; fill: url(data:image/svg+xml;base64,%s#p) ; y:'*/'"/></svg>`, nestedPatternSVG),
		"style attribute fake quoted url spanning fill": fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><rect width="1" height="1" style='x:"url(&#39;#a" ; fill: url(data:image/svg+xml;base64,%s#p) ; y:"&#39;)"'/></svg>`, nestedPatternSVG),
		"style element child breaking url()": fmt.Sprintf(
			`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><style>rect{fill:<g>x</g>url(data:image/svg+xml;base64,%s#p)}</style><rect width="1" height="1"/></svg>`, nestedPatternSVG),
		"style element child breaking @import":        `<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><style>@<g>x</g>import "data:text/css,rect{fill:red}";</style><rect width="1" height="1"/></svg>`,
		"nested style element":                        `<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><style><style>rect{fill:red}</style></style><rect width="1" height="1"/></svg>`,
		"processing instruction inside style element": `<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><style><?pi x?>rect{fill:red}</style><rect width="1" height="1"/></svg>`,
	}
	for name, svg := range cases {
		t.Run(name, func(t *testing.T) {
			if _, err := RasterizeWithin([]byte(svg), 16); !errors.Is(err, ErrInvalidImage) {
				t.Fatalf("RasterizeWithin: err = %v, want ErrInvalidImage", err)
			}
		})
	}

	// Direct rasterizeSVG defenses for inputs bimg's type sniffer currently
	// rejects on its own: gzip-compressed .svgz and DTD internal subsets.
	t.Run("gzipped svgz", func(t *testing.T) {
		var svgz bytes.Buffer
		gw := gzip.NewWriter(&svgz)
		if _, err := gw.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" width="1" height="1"><rect width="1" height="1"/></svg>`)); err != nil {
			t.Fatal(err)
		}
		if err := gw.Close(); err != nil {
			t.Fatal(err)
		}
		if NeedsRasterizing(svgz.Bytes()) {
			t.Fatal("NeedsRasterizing(svgz) = true, want false")
		}
		if _, err := rasterizeSVG(svgz.Bytes(), 16); !errors.Is(err, ErrInvalidImage) {
			t.Fatalf("rasterizeSVG(svgz): err = %v, want ErrInvalidImage", err)
		}
	})
	t.Run("DTD internal subset entity smuggling", func(t *testing.T) {
		dtd := fmt.Sprintf(`<!DOCTYPE svg [<!ENTITY x '<image width="1" height="1" href="data:image/png;base64,%s"/>'>]><svg xmlns="http://www.w3.org/2000/svg" width="1" height="1">&x;</svg>`, tinyB64)
		if _, err := rasterizeSVG([]byte(dtd), 16); !errors.Is(err, ErrInvalidImage) {
			t.Fatalf("rasterizeSVG(dtd): err = %v, want ErrInvalidImage", err)
		}
	})
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

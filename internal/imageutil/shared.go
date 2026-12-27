// Package imageutil provides image resizing and thumbhash generation
// for collection poster and backdrop uploads.
package imageutil

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"sort"
)

// The declarations both builds share. The full build (imageutil.go and
// budget.go) and the transcode node build (imageutil_node.go) each define
// the functions.

// ErrBusy reports that a source waited maxDecodeWait for room in the decode
// budget and found none. The image may be fine; the caller can try again.
var ErrBusy = errors.New("imageutil: image processing is busy")

// ErrInvalidImage reports source bytes that libvips cannot read as an image.
// Failures after the header was read, such as encoding a variant, do not wrap
// it; see PixelDataUndecodable for damaged pixel data.
var ErrInvalidImage = errors.New("imageutil: invalid image")

// MaxCachedOriginalDimension caps the longest edge of a cached "original"
// variant at 4K. Provider artwork is rarely larger (TMDB backdrops top out at
// 3840 wide, posters at 2000x3000), so the original keeps the provider's full
// resolution; the cap bounds an outlier upload rather than everyday art.
const MaxCachedOriginalDimension = 3840

// Variant holds a named image variant (e.g. "original", "w500").
type Variant struct {
	Key  string
	Data []byte
}

// VariantResult contains generated variants and their output format.
type VariantResult struct {
	Variants []Variant
	Ext      string // file extension including dot: ".webp"
}

// Revision is a content revision shared by a set of generated variants: a
// hash over the extension and each variant's key, length and bytes, in key
// order. Object names carry it, so equal bytes give equal names on every
// process.
func (r *VariantResult) Revision() string {
	h := sha256.New()
	_, _ = io.WriteString(h, "silo-artwork-v1\x00")
	_, _ = io.WriteString(h, r.Ext)
	_, _ = h.Write([]byte{0})
	variants := append([]Variant(nil), r.Variants...)
	sort.Slice(variants, func(i, j int) bool { return variants[i].Key < variants[j].Key })
	var size [8]byte
	for _, variant := range variants {
		_, _ = io.WriteString(h, variant.Key)
		_, _ = h.Write([]byte{0})
		binary.BigEndian.PutUint64(size[:], uint64(len(variant.Data)))
		_, _ = h.Write(size[:])
		_, _ = h.Write(variant.Data)
	}
	return hex.EncodeToString(h.Sum(nil))
}

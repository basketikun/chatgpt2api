// Package imagemeta removes image metadata without re-encoding image data.
package imagemeta

import (
	"bytes"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"
)

var (
	ErrUnknownFormat      = errors.New("unknown image format")
	ErrInvalidStructure   = errors.New("invalid image structure")
	ErrInvalidCRC         = errors.New("invalid image CRC")
	ErrTruncated          = errors.New("truncated image")
	ErrUnsupportedFeature = errors.New("unsupported image feature")
	ErrUnsafeColorProfile = errors.New("cannot safely remove image color profile")
	ErrUnsafeOrientation  = errors.New("cannot safely remove image orientation")
	ErrImageTooLarge      = errors.New("image too large")
)

// MaxImageBytes bounds the input file size. Canvas dimensions are also limited
// to 100 million pixels.
const MaxImageBytes = 128 << 20

type Result struct {
	Data         []byte
	Format       string
	Extension    string
	ContentType  string
	Width        int
	Height       int
	Animated     bool
	Changed      bool
	RemovedBytes int64
	RemovedKinds []string
}

// Sanitize validates the image container and removes non-rendering metadata.
// Data may alias src when the image is already clean. Sanitize never mutates src.
func Sanitize(src []byte) (Result, error) {
	if len(src) > MaxImageBytes {
		return Result{}, ErrImageTooLarge
	}
	var result Result
	var err error
	switch {
	case bytes.HasPrefix(src, pngSignature):
		result, err = sanitizePNG(src)
	case bytes.HasPrefix(src, []byte{0xff, 0xd8}):
		result, err = sanitizeJPEG(src)
	case len(src) >= 12 && string(src[:4]) == "RIFF" && string(src[8:12]) == "WEBP":
		result, err = sanitizeWebP(src)
	case bytes.HasPrefix(src, []byte("GIF87a")), bytes.HasPrefix(src, []byte("GIF89a")):
		result, err = sanitizeGIF(src)
	case len(src) > 0 && (bytes.HasPrefix(pngSignature, src) ||
		bytes.HasPrefix([]byte{0xff, 0xd8}, src) || bytes.HasPrefix([]byte("GIF87a"), src) ||
		bytes.HasPrefix([]byte("GIF89a"), src) || (len(src) < 12 && bytes.HasPrefix(src, []byte("RIFF")))):
		return Result{}, ErrTruncated
	default:
		return Result{}, ErrUnknownFormat
	}
	if err != nil {
		return Result{}, err
	}
	return result, nil
}

func dimensions(width, height uint32) error {
	if width == 0 || height == 0 {
		return invalid("zero image dimension")
	}
	if uint64(width)*uint64(height) > 100_000_000 {
		return fmt.Errorf("%w: %dx%d", ErrImageTooLarge, width, height)
	}
	return nil
}

func invalid(detail string) error { return fmt.Errorf("%w: %s", ErrInvalidStructure, detail) }

type rewrite struct {
	src     []byte
	out     []byte
	removed map[string]struct{}
}

func (w *rewrite) remove(kind string) {
	if w.removed == nil {
		w.removed = make(map[string]struct{})
	}
	w.removed[kind] = struct{}{}
}

func (w *rewrite) finish(result Result, end int) Result {
	if end < len(w.src) {
		w.remove("trailing_data")
	}
	result.Changed = len(w.removed) != 0
	result.Data = w.src
	if result.Changed {
		result.Data = w.out
		result.RemovedBytes = int64(len(w.src) - len(w.out))
		for kind := range w.removed {
			result.RemovedKinds = append(result.RemovedKinds, kind)
		}
		slices.Sort(result.RemovedKinds)
	}
	return result
}

// EXIF stores the primary image's orientation in IFD0. Thumbnail IFDs
// describe images that are themselves removed.
func checkOrientation(tiff []byte) error {
	if len(tiff) < 8 {
		return invalid("short EXIF TIFF header")
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return invalid("EXIF byte order")
	}
	if order.Uint16(tiff[2:]) != 42 {
		return invalid("EXIF TIFF magic")
	}
	offset := uint64(order.Uint32(tiff[4:]))
	if offset < 8 || offset+2 > uint64(len(tiff)) {
		return invalid("EXIF IFD0 offset")
	}
	entries := tiff[offset:]
	count := int(order.Uint16(entries))
	if len(entries) < 2+12*count+4 {
		return invalid("short EXIF IFD0")
	}
	for i := range count {
		entry := entries[2+12*i:]
		if order.Uint16(entry) != 0x0112 {
			continue
		}
		if order.Uint16(entry[2:]) != 3 || order.Uint32(entry[4:]) != 1 {
			return invalid("EXIF orientation field")
		}
		if value := order.Uint16(entry[8:]); value != 1 {
			return fmt.Errorf("%w: EXIF orientation %d", ErrUnsafeOrientation, value)
		}
	}
	return nil
}

package imagemeta

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/image/webp"
)

func TestSanitizeWebPLossless(t *testing.T) {
	src, err := base64.StdEncoding.DecodeString("UklGRh4AAABXRUJQVlA4TBEAAAAvAkAAEAfQi060pYCBiOh/AAA=")
	if err != nil {
		t.Fatal(err)
	}
	got := assertClean(t, append(bytes.Clone(src), []byte("trailing")...), src, "trailing_data")
	if got.Width != 3 || got.Height != 2 {
		t.Fatalf("wrong VP8L dimensions: %dx%d", got.Width, got.Height)
	}
	if _, err := webp.Decode(bytes.NewReader(got.Data)); err != nil {
		t.Fatal(err)
	}
}

func webpFixture(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "upstream", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func webpTestChunk(kind string, data []byte) []byte {
	chunk := append([]byte(kind), binary.LittleEndian.AppendUint32(nil, uint32(len(data)))...)
	chunk = append(chunk, data...)
	if len(data)%2 != 0 {
		chunk = append(chunk, 0)
	}
	return chunk
}

func webpTestRIFF(chunks ...[]byte) []byte {
	data := concatenate(chunks...)
	header := binary.LittleEndian.AppendUint32([]byte("RIFF"), uint32(len(data)+4))
	return concatenate(header, []byte("WEBP"), data)
}

func TestSanitizeWebPFixtures(t *testing.T) {
	alpha := webpFixture(t, "vp8x_alpha.webp")
	assertClean(t, alpha, alpha)
	src := webpFixture(t, "vp8x_no_alpha.webp")
	if len(src) != 166 {
		t.Fatalf("no-alpha WebP input = %d bytes", len(src))
	}
	vp8x := bytes.Clone(src[12:30])
	vp8x[8] = 0
	want := webpTestRIFF(vp8x, src[86:])
	result := assertClean(t, src, want, "XMP ", "VP8X_metadata_flags")
	if len(result.Data) != 110 || result.Width != 64 || result.Height != 48 ||
		result.Format != "webp" || result.Extension != ".webp" || result.ContentType != "image/webp" || result.Animated {
		t.Fatalf("unexpected WebP result: %+v", result)
	}
	for _, data := range [][]byte{want, alpha} {
		if _, err := webp.Decode(bytes.NewReader(data)); err != nil {
			t.Fatal(err)
		}
	}
}

func TestSanitizeWebPAnimationAndOddPadding(t *testing.T) {
	base := webpFixture(t, "vp8x_alpha.webp")
	flags := bytes.Clone(base[12:30])
	flags[8] = webpAlpha | webpAnimation
	anim := webpTestChunk("ANIM", make([]byte, 6))
	frame := make([]byte, 16)
	frame[6], frame[9], frame[12] = 63, 47, 100
	frameWithJumb := webpTestChunk("ANMF", concatenate(frame, base[30:], webpTestChunk("JUMB", []byte("odd"))))
	dirtyFlags := bytes.Clone(flags)
	dirtyFlags[8] |= webpICC | webpEXIF | webpXMP
	src := webpTestRIFF(dirtyFlags, webpTestChunk("ICCP", []byte("profile")), anim, frameWithJumb,
		webpTestChunk("EXIF", exifTIFF(binary.LittleEndian, 1)), webpTestChunk("XMP ", []byte("xmp")),
		webpTestChunk("C2PA", []byte("manifest")))
	src = append(src, []byte("trailing RIFF data")...)
	want := webpTestRIFF(flags, anim, webpTestChunk("ANMF", concatenate(frame, base[30:])))
	got := assertClean(t, src, want, "C2PA", "EXIF", "ICCP", "JUMB", "VP8X_metadata_flags", "XMP ", "trailing_data")
	if !got.Animated || got.Width != 64 || got.Height != 48 {
		t.Fatalf("unexpected animated WebP: %+v", got)
	}
	assertRejected(t, webpTestRIFF(flags, frameWithJumb), ErrInvalidStructure)
	assertRejected(t, webpTestRIFF(flags, anim, webpTestChunk("ANMF", frame)), ErrInvalidStructure)
}

func TestSanitizeWebPRejectsInvalidStructure(t *testing.T) {
	src := webpFixture(t, "vp8x_alpha.webp")
	assertRejected(t, src[:len(src)-1], ErrTruncated)
	bad := bytes.Clone(src)
	bad[20] = 1
	assertRejected(t, bad, ErrInvalidStructure)
	bad = bytes.Clone(src)
	bad[24]++
	assertRejected(t, bad, ErrInvalidStructure)
	padded := webpTestChunk("XMP ", []byte("x"))
	padded[len(padded)-1] = 0xff
	assertRejected(t, webpTestRIFF(src[12:], padded), ErrInvalidStructure)
	exif := webpTestChunk("EXIF", exifTIFF(binary.BigEndian, 2))
	assertRejected(t, webpTestRIFF(src[12:], exif), ErrUnsafeOrientation)
}

package imagemeta

import (
	"bytes"
	"image"
	"image/color"
	"image/gif"
	"testing"
)

func testGIF(t *testing.T, frames int) []byte {
	t.Helper()
	palette := color.Palette{color.Black, color.White}
	im := &gif.GIF{LoopCount: 2, Config: image.Config{ColorModel: palette, Width: 2, Height: 3}}
	for i := range frames {
		frame := image.NewPaletted(image.Rect(0, 0, 2, 3), palette)
		frame.SetColorIndex(1, i, 1)
		im.Image = append(im.Image, frame)
		im.Delay = append(im.Delay, 5)
	}
	var output bytes.Buffer
	if err := gif.EncodeAll(&output, im); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func TestSanitizeGIFKeepsFramesAndLoop(t *testing.T) {
	want := testGIF(t, 2)
	for _, loop := range []string{"NETSCAPE2.0", "ANIMEXTS1.0"} {
		clean := bytes.Replace(want, []byte("NETSCAPE2.0"), []byte(loop), 1)
		src := concatenate(clean[:len(clean)-1], []byte("\x21\xfe\x03abc\x00"),
			[]byte("\x21\xff\x0bXMP DataXMP\x03xmp\x00"),
			[]byte("\x21\xff\x0bC2PA DATA01\x03c2p\x00"),
			[]byte("\x21\xf0\x01z\x00"), clean[len(clean)-1:], []byte("trailing GIF data"))
		got := assertClean(t, src, clean, "Comment", "XMP DataXMP", "C2PA DATA01", "Extension_F0", "trailing_data")
		if got.Format != "gif" || got.Extension != ".gif" || got.ContentType != "image/gif" ||
			got.Width != 2 || got.Height != 3 || !got.Animated {
			t.Fatalf("unexpected GIF result: %+v", got)
		}
		decoded, err := gif.DecodeAll(bytes.NewReader(got.Data))
		if err != nil || len(decoded.Image) != 2 || decoded.Delay[0] != 5 || decoded.Delay[1] != 5 {
			t.Fatalf("animation no longer decodes: %v", err)
		}
	}
}

func TestSanitizeGIF87aAndMalformedBlocks(t *testing.T) {
	palette := color.Palette{color.Black, color.White}
	var output bytes.Buffer
	if err := gif.Encode(&output, image.NewPaletted(image.Rect(0, 0, 2, 2), palette), nil); err != nil {
		t.Fatal(err)
	}
	base := output.Bytes()
	copy(base, "GIF87a")
	got := assertClean(t, base, base)
	if got.Animated {
		t.Fatal("single-frame GIF marked animated")
	}
	assertRejected(t, base[:len(base)-1], ErrTruncated)
	assertRejected(t, concatenate(base[:len(base)-1], []byte("\x21\xfe\x05xy")), ErrTruncated)
	assertRejected(t, concatenate(base[:len(base)-1], []byte("\x21\x01\x0c")), ErrUnsupportedFeature)
	assertRejected(t, concatenate(base[:len(base)-1], []byte("\x21\xf9\x04\x00\x00\x00\x00\x00\x3b")), ErrInvalidStructure)
}

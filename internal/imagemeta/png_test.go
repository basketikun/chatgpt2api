package imagemeta

import (
	"bytes"
	"encoding/binary"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"testing"
)

func testPNG(t *testing.T) []byte {
	t.Helper()
	im := image.NewPaletted(image.Rect(0, 0, 2, 3), color.Palette{color.Black, color.Transparent})
	im.SetColorIndex(1, 2, 1)
	var data bytes.Buffer
	if err := png.Encode(&data, im); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}

func pngTestChunk(kind string, data []byte) []byte {
	chunk := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	chunk = append(chunk, kind...)
	chunk = append(chunk, data...)
	return binary.BigEndian.AppendUint32(chunk, crc32.ChecksumIEEE(chunk[4:]))
}

func concatenate(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

func testIDAT(t *testing.T, src []byte) (int, []byte) {
	t.Helper()
	for pos := len(pngSignature); pos < len(src); {
		chunk, err := readPNGChunk(src, pos)
		if err != nil {
			t.Fatal(err)
		}
		if chunk.kind == "IDAT" {
			return pos, src[pos:chunk.end]
		}
		pos = chunk.end
	}
	t.Fatal("missing IDAT in PNG fixture")
	return 0, nil
}

func TestSanitizePNGPreservesCompressedData(t *testing.T) {
	original := testPNG(t)
	idatPos, idat := testIDAT(t, original)
	payload := idat[8 : len(idat)-4]
	idat1, idat2 := pngTestChunk("IDAT", payload[:2]), pngTestChunk("IDAT", payload[2:])
	colors := concatenate(pngTestChunk("sRGB", []byte{0}),
		pngTestChunk("gAMA", binary.BigEndian.AppendUint32(nil, 45455)), pngTestChunk("cHRM", make([]byte, 32)))
	image := concatenate(original[:33], colors, original[33:idatPos], idat1, idat2, original[idatPos+len(idat):])
	metadata := concatenate(pngTestChunk("caBX", []byte("JUMBF")), pngTestChunk("eXIf", exifTIFF(binary.LittleEndian, 1)),
		pngTestChunk("tEXt", []byte("key\x00value")), pngTestChunk("zTXt", []byte("compressed")),
		pngTestChunk("iTXt", []byte("international")), pngTestChunk("tIME", make([]byte, 7)),
		pngTestChunk("pHYs", make([]byte, 9)), pngTestChunk("vpAg", []byte("private")))
	src := concatenate(image[:33], metadata, image[33:], []byte("data after IEND"))
	result := assertClean(t, src, image, "caBX", "eXIf", "tEXt", "zTXt", "iTXt", "tIME", "pHYs", "vpAg", "trailing_data")
	if result.Format != "png" || result.Extension != ".png" || result.ContentType != "image/png" ||
		result.Width != 2 || result.Height != 3 || result.Animated {
		t.Fatalf("unexpected PNG result: %+v", result)
	}
	if !bytes.Contains(result.Data, concatenate(idat1, idat2)) {
		t.Fatal("compressed IDAT chunks changed")
	}
	if _, err := png.Decode(bytes.NewReader(result.Data)); err != nil {
		t.Fatal(err)
	}
}

func TestSanitizeAPNG(t *testing.T) {
	pngData := testPNG(t)
	idatPos, idat := testIDAT(t, pngData)
	frame := make([]byte, 26)
	frame[7], frame[11], frame[21], frame[23] = 2, 3, 1, 10
	control := func(seq uint32) []byte {
		binary.BigEndian.PutUint32(frame, seq)
		return pngTestChunk("fcTL", frame)
	}
	imageData := func(seq uint32) []byte {
		return pngTestChunk("fdAT", append(binary.BigEndian.AppendUint32(nil, seq), idat[8:len(idat)-4]...))
	}
	before, iend := pngData[:idatPos], pngData[len(pngData)-12:]
	for _, defaultAnimated := range []bool{false, true} {
		count := byte(1)
		var firstControl []byte
		if defaultAnimated {
			count = 2
			firstControl = control(0)
		}
		actl := pngTestChunk("acTL", []byte{0, 0, 0, count, 0, 0, 0, 0})
		head := concatenate(before, actl, firstControl, idat, control(uint32(count-1)))
		data := imageData(uint32(count))
		clean := concatenate(head, data, iend)
		src := concatenate(head, pngTestChunk("caBX", []byte("metadata")), data, iend)
		got := assertClean(t, src, clean, "caBX")
		if !got.Animated || got.Width != 2 || got.Height != 3 {
			t.Fatalf("incorrect APNG result: %+v", got)
		}
		assertRejected(t, concatenate(head, imageData(9), iend), ErrInvalidStructure)
		assertRejected(t, concatenate(head, iend), ErrInvalidStructure)
	}
}

func TestSanitizePNGRejectsInvalidChunks(t *testing.T) {
	src := testPNG(t)
	insert := func(kind string, data []byte) []byte {
		return concatenate(src[:33], pngTestChunk(kind, data), src[33:])
	}
	assertRejected(t, insert("ABCD", nil), ErrUnsupportedFeature)
	assertRejected(t, insert("abca", nil), ErrInvalidStructure)
	assertRejected(t, insert("tEX1", nil), ErrInvalidStructure)
	assertRejected(t, insert("iCCP", []byte("profile")), ErrUnsafeColorProfile)
	assertRejected(t, insert("eXIf", exifTIFF(binary.BigEndian, 8)), ErrUnsafeOrientation)
	assertRejected(t, insert("IHDR", src[16:29]), ErrInvalidStructure)
	assertRejected(t, src[:len(src)-1], ErrTruncated)
	src = insert("caBX", []byte("payload"))
	src[41] ^= 1
	assertRejected(t, src, ErrInvalidCRC)
	binary.BigEndian.PutUint32(src[33:], 0x80000000)
	assertRejected(t, src, ErrInvalidStructure)

	large := testPNG(t)
	header := bytes.Clone(large[16:29])
	binary.BigEndian.PutUint32(header, 100_000_000)
	assertRejected(t, concatenate(large[:8], pngTestChunk("IHDR", header), large[33:]), ErrImageTooLarge)
}

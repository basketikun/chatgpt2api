package imagemeta

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"image"
	"image/jpeg"
	"strconv"
	"testing"
)

func jpegSegment(marker byte, data []byte) []byte {
	segment := binary.BigEndian.AppendUint16([]byte{0xff, marker}, uint16(len(data)+2))
	return append(segment, data...)
}

func testJPEG(t *testing.T) []byte {
	t.Helper()
	var output bytes.Buffer
	if err := jpeg.Encode(&output, image.NewRGBA(image.Rect(0, 0, 4, 4)), nil); err != nil {
		t.Fatal(err)
	}
	return output.Bytes()
}

func TestSanitizeJPEGFiltersSegments(t *testing.T) {
	base := testJPEG(t)
	jfif := []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00")
	thumb := append(bytes.Clone(jfif[:12]), 1, 1, 0x11, 0x22, 0x33)
	adobe := []byte("Adobe\x00\x64\x00\x00\x00\x00\x01")
	metadata := concatenate(
		jpegSegment(0xe0, thumb),
		jpegSegment(0xe0, []byte("JFXX\x00embedded thumbnail")),
		jpegSegment(0xe1, append([]byte("Exif\x00\x00"), exifTIFF(binary.LittleEndian, 1)...)),
		jpegSegment(0xe1, []byte("http://ns.adobe.com/xap/1.0/\x00xmp")),
		jpegSegment(0xe2, []byte("non-ICC APP2")),
		jpegSegment(0xee, append(bytes.Clone(adobe), []byte("private data")...)),
		jpegSegment(0xfe, []byte("comment")),
	)
	kinds := []string{"APP0", "APP0_thumbnail", "APP1", "APP2", "APP14_extra", "COM", "trailing_data"}
	for _, i := range []byte{3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15} {
		metadata = append(metadata, jpegSegment(0xe0+i, []byte("metadata"))...)
		kinds = append(kinds, "APP"+strconv.Itoa(int(i)))
	}
	want := concatenate(base[:2], jpegSegment(0xe0, jfif), jpegSegment(0xee, adobe), base[2:])
	src := concatenate(base[:2], metadata, base[2:], []byte("trailing JPEG data"))
	result := assertClean(t, src, want, kinds...)
	if result.Format != "jpeg" || result.Extension != ".jpg" || result.ContentType != "image/jpeg" ||
		result.Width != 4 || result.Height != 4 || result.Animated {
		t.Fatalf("unexpected JPEG result: %+v", result)
	}
	if _, err := jpeg.Decode(bytes.NewReader(result.Data)); err != nil {
		t.Fatal(err)
	}
}

func TestSanitizeJPEGProgressive(t *testing.T) {
	// A generated 16x16 progressive JPEG with ten scans.
	const encoded = "/9j/4AAQSkZJRgABAQAAAQABAAD/2wBDAAgGBgcGBQgHBwcJCQgKDBQNDAsLDBkSEw8UHRofHh0aHBwgJC4nICIsIxwcKDcp" +
		"LDAxNDQ0Hyc5PTgyPC4zNDL/2wBDAQkJCQwLDBgNDRgyIRwhMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIyMjIy" +
		"MjIyMjIyMjIyMjIyMjL/wgARCAAQABADASIAAhEBAxEB/8QAFQABAQAAAAAAAAAAAAAAAAAAAQP/xAAUAQEAAAAAAAAAAAAA" +
		"AAAAAAAA/9oADAMBAAIQAxAAAAFlRP/EABcQAQEBAQAAAAAAAAAAAAAAAAECEQP/2gAIAQEAAQUCIkpdhV55vT//xAAaEQEA" +
		"AQUAAAAAAAAAAAAAAAABIQARQdHw/9oACAEDAQE/AQtD2GN1/8QAFREBAQAAAAAAAAAAAAAAAAAAAHL/2gAIAQIBAT8Bp//E" +
		"AB0QAAICAwADAAAAAAAAAAAAAAECAAMRITEyUfD/2gAIAQEABj8CeqtNMMrnkrsZuaIAldhbGNEASytV89gt97n/xAAeEAAB" +
		"BAIDAQAAAAAAAAAAAAABABFBUSExcbHR4f/aAAgBAQABPyHccTgEjUP0t6B0aH+2gtn6UblvUMxwL7J4T//aAAwDAQACAAMA" +
		"AAAQU//EABoRAQACAwEAAAAAAAAAAAAAAAERMSFBcbH/2gAIAQMBAT8QoXTmhciMrzH/xAAbEQACAQUAAAAAAAAAAAAAAAAB" +
		"ITEAEXGBwf/aAAgBAgEBPxAG0o4i8NDdf//EABoQAQEBAQEBAQAAAAAAAAAAAAERITEAUUH/2gAIAQEAAT8QMKXTY6BsBcyA" +
		"t8TK7NN7hgCZxe/GWg0DyY4JI0uQ988Vj2H9gB7WHPv/2Q=="
	base, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	firstSOS := bytes.Index(base, []byte{0xff, 0xda})
	nextMarker := firstSOS + 2 + int(binary.BigEndian.Uint16(base[firstSOS+2:]))
	nextMarker, err = jpegScanEnd(base, nextMarker, 0)
	if err != nil {
		t.Fatal(err)
	}
	src := concatenate(base[:2], jpegSegment(0xeb, []byte("JP\x00\x01JUMBF part 1")),
		base[2:nextMarker], jpegSegment(0xeb, []byte("JP\x00\x01JUMBF part 2")), base[nextMarker:])
	got := assertClean(t, src, base, "APP11")
	if got.Width != 16 || got.Height != 16 {
		t.Fatalf("progressive JPEG dimensions: %dx%d", got.Width, got.Height)
	}
	if _, err := jpeg.Decode(bytes.NewReader(got.Data)); err != nil {
		t.Fatal(err)
	}
}

func TestSanitizeJPEGRestartMarkersAndStuffing(t *testing.T) {
	// A generated baseline JPEG containing RST0 through RST2 and FF00 stuffing.
	const encoded = "/9j/4AAQSkZJRgABAQAAAQABAAD/2wBDABcQERQRDhcUEhQaGBcbIjklIh8fIkYyNSk5UkhXVVFIUE5bZoNvW2F8Yk5Qcptz" +
		"fIeLkpSSWG2grJ+OqoOPko3/wAALCAAQABABAREA/8QAHwAAAQUBAQEBAQEAAAAAAAAAAAECAwQFBgcICQoL/8QAtRAAAgED" +
		"AwIEAwUFBAQAAAF9AQIDAAQRBRIhMUEGE1FhByJxFDKBkaEII0KxwRVS0fAkM2JyggkKFhcYGRolJicoKSo0NTY3ODk6Q0RF" +
		"RkdISUpTVFVWV1hZWmNkZWZnaGlqc3R1dnd4eXqDhIWGh4iJipKTlJWWl5iZmqKjpKWmp6ipqrKztLW2t7i5usLDxMXGx8jJ" +
		"ytLT1NXW19jZ2uHi4+Tl5ufo6erx8vP09fb3+Pn6/90ABAAB/9oACAEBAAA/AIXZBgS8I4T9w7Y5yFyTk9jnOPT0Ir//0HI0" +
		"ZC7hGscwSJXXg4/ycf8AAW6Yr//RQSSwYcl1ySoCyF3DA5wee+eccZx05Ff/0pDIYY44mCQ3aruVPMxGDkHBAPy/dz6cHmv/" +
		"2Q=="
	base, err := base64.StdEncoding.DecodeString(encoded)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Contains(base, []byte{0xff, 0}) || !bytes.Contains(base, []byte{0xff, 0xd2}) {
		t.Fatal("baseline JPEG fixture is missing restart markers or byte stuffing")
	}
	want := concatenate(base[:len(base)-2], []byte{0xff, 0xff, 0xd9})
	got := assertClean(t, concatenate(want, []byte("tail")), want, "trailing_data")
	if _, err := jpeg.Decode(bytes.NewReader(got.Data)); err != nil {
		t.Fatal(err)
	}
}

func TestSanitizeJPEGRejectsUnsafeAndBrokenSegments(t *testing.T) {
	base := testJPEG(t)
	insert := func(marker byte, payload []byte) []byte {
		return concatenate(base[:2], jpegSegment(marker, payload), base[2:])
	}
	for _, order := range []binary.ByteOrder{binary.LittleEndian, binary.BigEndian} {
		assertRejected(t, insert(0xe1, append([]byte("Exif\x00\x00"), exifTIFF(order, 6)...)), ErrUnsafeOrientation)
	}
	assertRejected(t, insert(0xe1, []byte("Exif\x00\x00bad")), ErrInvalidStructure)
	assertRejected(t, insert(0xe2, []byte("ICC_PROFILE\x00\x01\x01icc")), ErrUnsafeColorProfile)
	assertRejected(t, insert(0xc3, nil), ErrUnsupportedFeature)
	assertRejected(t, concatenate(base[:2], []byte{0xff, 0xe1, 0, 1}, base[2:]), ErrInvalidStructure)
	assertRejected(t, concatenate(base[:2], []byte{0xff, 0xe1, 0, 10}), ErrTruncated)
	assertRejected(t, base[:len(base)-1], ErrTruncated)
	assertRejected(t, concatenate(base[:len(base)-2], []byte{0xff, 0xd0, 0xff, 0xd9}), ErrInvalidStructure)
}

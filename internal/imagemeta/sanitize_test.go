package imagemeta

import (
	"bytes"
	"encoding/binary"
	"errors"
	"slices"
	"testing"
)

func assertClean(t *testing.T, src, want []byte, kinds ...string) Result {
	t.Helper()
	original := bytes.Clone(src)
	got, err := Sanitize(src)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(src, original) || !bytes.Equal(got.Data, want) {
		t.Fatalf("input was mutated or output differs (input=%d output=%d want=%d)", len(src), len(got.Data), len(want))
	}
	slices.Sort(kinds)
	if got.Changed != !bytes.Equal(src, want) || got.RemovedBytes != int64(len(src)-len(want)) ||
		!slices.Equal(got.RemovedKinds, kinds) {
		t.Fatalf("unexpected removal report: changed=%t bytes=%d kinds=%v", got.Changed, got.RemovedBytes, got.RemovedKinds)
	}
	again, err := Sanitize(got.Data)
	if err != nil || again.Changed || again.RemovedBytes != 0 || len(again.RemovedKinds) != 0 || !bytes.Equal(got.Data, again.Data) {
		t.Fatalf("non-idempotent output: changed=%t err=%v", again.Changed, err)
	}
	return got
}

func assertRejected(t *testing.T, src []byte, want error) {
	t.Helper()
	got, err := Sanitize(src)
	if !errors.Is(err, want) || got.Data != nil {
		t.Fatalf("got err=%v, %d bytes, want %v and no data", err, len(got.Data), want)
	}
}

func exifTIFF(order binary.ByteOrder, orientation uint16) []byte {
	data := make([]byte, 26)
	copy(data, "II")
	if order == binary.BigEndian {
		copy(data, "MM")
	}
	order.PutUint16(data[2:], 42)
	order.PutUint32(data[4:], 8)
	order.PutUint16(data[8:], 1)
	order.PutUint16(data[10:], 0x0112)
	order.PutUint16(data[12:], 3)
	order.PutUint32(data[14:], 1)
	order.PutUint16(data[18:], orientation)
	return data
}

func TestSanitizeFormatErrors(t *testing.T) {
	for _, src := range [][]byte{nil, []byte("foo"), []byte("GIF90a"), []byte("RIFF\x04\x00\x00\x00WAVE")} {
		assertRejected(t, src, ErrUnknownFormat)
	}
	for _, src := range [][]byte{[]byte("\x89PNG"), []byte{0xff, 0xd8}, []byte("GIF89"), []byte("RIFF\x04\x00\x00\x00WEB")} {
		assertRejected(t, src, ErrTruncated)
	}
	assertRejected(t, make([]byte, MaxImageBytes+1), ErrImageTooLarge)
}

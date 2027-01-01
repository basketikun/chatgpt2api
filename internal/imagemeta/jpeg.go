package imagemeta

import (
	"bytes"
	"encoding/binary"
	"fmt"
)

type jpegComponent struct {
	id, quant byte
	// -1 means the coefficient has not yet been transmitted.
	bits [64]int8
}

type jpegFrame struct {
	width, height uint32
	progressive   bool
	components    []jpegComponent
	quantTables   [4]bool
	huffmanTables [2][4]bool
	restart       uint16
}

type jpegState uint8

const (
	jpegMarkerState jpegState = iota
	jpegScanState
)

func sanitizeJPEG(src []byte) (Result, error) {
	w := rewrite{src: src, out: append(make([]byte, 0, len(src)), src[:2]...)}
	state := jpegMarkerState
	var frame jpegFrame
	var jfif, adobe bool
	for pos := 2; ; {
		if state == jpegScanState {
			end, err := jpegScanEnd(src, pos, frame.restart)
			if err != nil {
				return Result{}, err
			}
			w.out = append(w.out, src[pos:end]...)
			pos, state = end, jpegMarkerState
		}
		if pos == len(src) {
			return Result{}, ErrTruncated
		}
		start := pos
		marker, next, err := jpegMarker(src, pos)
		if err != nil {
			return Result{}, err
		}
		pos = next
		switch {
		case marker == 0xd9: // EOI
			if len(frame.components) == 0 {
				return Result{}, invalid("missing JPEG frame")
			}
			for _, component := range frame.components {
				if component.bits[0] < 0 {
					return Result{}, invalid("missing JPEG component scan")
				}
			}
			w.out = append(w.out, src[start:pos]...)
			return w.finish(Result{Format: "jpeg", Extension: ".jpg", ContentType: "image/jpeg",
				Width: int(frame.width), Height: int(frame.height)}, pos), nil
		case marker == 0 || marker == 0xd8 || marker >= 0xd0 && marker <= 0xd7:
			return Result{}, invalid("unexpected JPEG marker")
		case marker == 1 || marker < 0xc0:
			return Result{}, fmt.Errorf("%w: JPEG marker FF%02X", ErrUnsupportedFeature, marker)
		}
		if len(src)-pos < 2 {
			return Result{}, ErrTruncated
		}
		length := int(binary.BigEndian.Uint16(src[pos:]))
		if length < 2 {
			return Result{}, invalid("JPEG segment length")
		}
		if length > len(src)-pos {
			return Result{}, ErrTruncated
		}
		data := src[pos+2 : pos+length]
		pos += length
		keep := true
		switch marker {
		case 0xc0, 0xc1, 0xc2: // SOF0, SOF1, SOF2
			err = frame.readHeader(data, marker == 0xc2)
		case 0xc4: // DHT
			err = frame.readHuffman(data)
		case 0xdb: // DQT
			err = frame.readQuant(data)
		case 0xdd: // DRI
			if len(data) != 2 {
				return Result{}, invalid("JPEG restart interval")
			}
			frame.restart = binary.BigEndian.Uint16(data)
		case 0xda: // SOS
			err = frame.readScan(data)
			state = jpegScanState
		case 0xe0: // APP0
			keep = false
			if bytes.HasPrefix(data, []byte("JFIF\x00")) {
				if jfif || len(data) < 14 || data[7] > 2 ||
					len(data) != 14+3*int(data[12])*int(data[13]) {
					return Result{}, invalid("JPEG JFIF header")
				}
				jfif = true
				if data[12] == 0 && data[13] == 0 {
					keep = true
				} else {
					w.out = append(w.out, 0xff, 0xe0, 0, 16)
					w.out = append(w.out, data[:12]...)
					w.out = append(w.out, 0, 0)
					w.remove("APP0_thumbnail")
					continue
				}
			}
		case 0xe1: // APP1
			keep = false
			if tiff, ok := bytes.CutPrefix(data, []byte("Exif\x00\x00")); ok {
				err = checkOrientation(tiff)
			}
		case 0xe2: // APP2
			if bytes.HasPrefix(data, []byte("ICC_PROFILE\x00")) {
				return Result{}, fmt.Errorf("%w: JPEG APP2 ICC", ErrUnsafeColorProfile)
			}
			keep = false
		case 0xee: // APP14
			keep = bytes.HasPrefix(data, []byte("Adobe"))
			if keep {
				if adobe || len(data) < 12 || data[11] > 2 {
					return Result{}, invalid("JPEG Adobe color transform")
				}
				adobe = true
				if len(data) > 12 {
					w.out = append(w.out, 0xff, 0xee, 0, 14)
					w.out = append(w.out, data[:12]...)
					w.remove("APP14_extra")
					continue
				}
			}
		case 0xfe: // COM
			w.remove("COM")
			continue
		default:
			if marker < 0xe0 || marker > 0xef {
				return Result{}, fmt.Errorf("%w: JPEG marker FF%02X", ErrUnsupportedFeature, marker)
			}
			keep = false
		}
		if err != nil {
			return Result{}, err
		}
		if keep {
			w.out = append(w.out, src[start:pos]...)
		} else {
			w.remove(fmt.Sprintf("APP%d", marker-0xe0))
		}
	}
}

func jpegMarker(src []byte, pos int) (byte, int, error) {
	if src[pos] != 0xff {
		return 0, pos, invalid("expected JPEG marker")
	}
	for pos < len(src) && src[pos] == 0xff {
		pos++
	}
	if pos == len(src) {
		return 0, pos, ErrTruncated
	}
	return src[pos], pos + 1, nil
}

func jpegScanEnd(src []byte, pos int, interval uint16) (int, error) {
	restart := byte(0xd0)
	hasData := false
	for pos < len(src) {
		if src[pos] != 0xff {
			hasData = true
			pos++
			continue
		}
		marker, next, err := jpegMarker(src, pos)
		if err != nil {
			return 0, err
		}
		switch {
		case marker == 0:
			if next != pos+2 {
				return 0, invalid("JPEG scan byte stuffing")
			}
			hasData = true
		case marker >= 0xd0 && marker <= 0xd7:
			if interval == 0 || marker != restart || !hasData {
				return 0, invalid("JPEG restart marker sequence")
			}
			restart = 0xd0 + (restart-0xd0+1)%8
			hasData = false
		default:
			if !hasData {
				return 0, invalid("empty JPEG scan")
			}
			return pos, nil
		}
		pos = next
	}
	return 0, ErrTruncated
}

func (f *jpegFrame) readHeader(data []byte, progressive bool) error {
	if len(f.components) != 0 || len(data) < 6 || len(data) != 6+3*int(data[5]) || data[5] == 0 {
		return invalid("JPEG frame header")
	}
	if data[0] != 8 || data[5] > 4 {
		return fmt.Errorf("%w: JPEG sample precision or component count", ErrUnsupportedFeature)
	}
	f.width, f.height = uint32(binary.BigEndian.Uint16(data[3:])), uint32(binary.BigEndian.Uint16(data[1:]))
	if err := dimensions(f.width, f.height); err != nil {
		return err
	}
	f.progressive = progressive
	var seen [256]bool
	for i := 6; i < len(data); i += 3 {
		id, sampling, quant := data[i], data[i+1], data[i+2]
		if seen[id] || sampling>>4 == 0 || sampling>>4 > 4 || sampling&15 == 0 || sampling&15 > 4 || quant > 3 {
			return invalid("JPEG frame component")
		}
		seen[id] = true
		component := jpegComponent{id: id, quant: quant}
		for j := range component.bits {
			component.bits[j] = -1
		}
		f.components = append(f.components, component)
	}
	return nil
}

func (f *jpegFrame) readQuant(data []byte) error {
	if len(data) == 0 {
		return invalid("empty JPEG quantization segment")
	}
	for len(data) != 0 {
		precision, table := data[0]>>4, data[0]&15
		size := 1 + 64*(1+int(precision))
		if precision > 1 || table > 3 || len(data) < size {
			return invalid("JPEG quantization table")
		}
		for i := 1; i < size; i += 1 + int(precision) {
			if data[i] == 0 && (precision == 0 || data[i+1] == 0) {
				return invalid("zero JPEG quantizer")
			}
		}
		f.quantTables[table] = true
		data = data[size:]
	}
	return nil
}

func (f *jpegFrame) readHuffman(data []byte) error {
	if len(data) == 0 {
		return invalid("empty JPEG Huffman segment")
	}
	for len(data) != 0 {
		class, table := data[0]>>4, data[0]&15
		if class > 1 || table > 3 || len(data) < 17 {
			return invalid("JPEG Huffman table header")
		}
		symbols, available := 0, 1
		for _, count := range data[1:17] {
			available = 2*available - int(count)
			if available <= 0 {
				return invalid("JPEG Huffman code lengths")
			}
			symbols += int(count)
		}
		if symbols == 0 || symbols > 256 || len(data) < 17+symbols {
			return invalid("JPEG Huffman table symbols")
		}
		f.huffmanTables[class][table] = true
		data = data[17+symbols:]
	}
	return nil
}

func (f *jpegFrame) readScan(data []byte) error {
	if len(data) < 6 || data[0] == 0 || int(data[0]) > len(f.components) || len(data) != 4+2*int(data[0]) {
		return invalid("JPEG scan header")
	}
	tail := data[len(data)-3:]
	first, last := tail[0], tail[1]
	high, low := int8(tail[2]>>4), int8(tail[2]&15)
	if f.progressive {
		if first > last || last > 63 || (first == 0 && last != 0) ||
			(first != 0 && data[0] != 1) || low > 13 || (high != 0 && high != low+1) {
			return invalid("JPEG progressive scan parameters")
		}
	} else if first != 0 || last != 63 || high != 0 || low != 0 {
		return invalid("JPEG sequential scan parameters")
	}
	var seen [256]bool
	for i := 1; i < len(data)-3; i += 2 {
		id, dc, ac := data[i], data[i+1]>>4, data[i+1]&15
		if seen[id] || dc > 3 || ac > 3 || (first == 0 && high == 0 && !f.huffmanTables[0][dc]) ||
			(last > 0 && !f.huffmanTables[1][ac]) {
			return invalid("JPEG scan component or Huffman table")
		}
		seen[id] = true
		found := false
		for j := range f.components {
			component := &f.components[j]
			if component.id != id {
				continue
			}
			found = true
			if !f.quantTables[component.quant] || (first != 0 && component.bits[0] < 0) {
				return invalid("JPEG scan order or missing quantization table")
			}
			for k := int(first); k <= int(last); k++ {
				if (high == 0 && component.bits[k] != -1) || (high != 0 && component.bits[k] != high) {
					return invalid("JPEG coefficient scan order")
				}
				component.bits[k] = low
			}
			break
		}
		if !found {
			return invalid("undefined JPEG component")
		}
	}
	return nil
}

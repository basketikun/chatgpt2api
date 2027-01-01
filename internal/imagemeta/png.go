package imagemeta

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"hash/crc32"
)

var pngSignature = []byte("\x89PNG\r\n\x1a\n")

type pngChunk struct {
	kind string
	data []byte
	end  int
}

func readPNGChunk(src []byte, pos int) (pngChunk, error) {
	if len(src)-pos < 12 {
		return pngChunk{}, ErrTruncated
	}
	length := binary.BigEndian.Uint32(src[pos:])
	if length > 0x7fffffff {
		return pngChunk{}, invalid("PNG chunk length")
	}
	if uint64(length) > uint64(len(src)-pos-12) {
		return pngChunk{}, ErrTruncated
	}
	code := src[pos+4 : pos+8]
	for _, c := range code {
		if !(c >= 'A' && c <= 'Z' || c >= 'a' && c <= 'z') {
			return pngChunk{}, invalid("PNG chunk type")
		}
	}
	if code[2]&0x20 != 0 {
		return pngChunk{}, invalid("PNG reserved chunk bit")
	}
	dataEnd := pos + 8 + int(length)
	if crc32.ChecksumIEEE(src[pos+4:dataEnd]) != binary.BigEndian.Uint32(src[dataEnd:]) {
		return pngChunk{}, fmt.Errorf("%w: %s", ErrInvalidCRC, code)
	}
	return pngChunk{kind: string(code), data: src[pos+8 : dataEnd], end: dataEnd + 4}, nil
}

type pngAnimation struct {
	declared, frames, sequence uint32
	defaultFrame, frameData    bool
}

func (a *pngAnimation) control(data []byte, seenIDAT bool, width, height uint32) error {
	if a.declared == 0 || len(data) != 26 || a.frames == a.declared || (a.frames > 0 && !a.frameData) {
		return invalid("APNG frame control")
	}
	if binary.BigEndian.Uint32(data) != a.sequence {
		return invalid("APNG frame sequence")
	}
	w, h := binary.BigEndian.Uint32(data[4:]), binary.BigEndian.Uint32(data[8:])
	x, y := binary.BigEndian.Uint32(data[12:]), binary.BigEndian.Uint32(data[16:])
	if w == 0 || h == 0 || w > width || h > height || x > width-w || y > height-h || data[24] > 2 || data[25] > 1 {
		return invalid("APNG frame rectangle or operation")
	}
	if !seenIDAT && (w != width || h != height) {
		return invalid("APNG default frame rectangle")
	}
	a.sequence++
	a.frames++
	a.defaultFrame, a.frameData = !seenIDAT, false
	return nil
}

func sanitizePNG(src []byte) (Result, error) {
	w := rewrite{src: src, out: append(make([]byte, 0, len(src)), pngSignature...)}
	var width, height uint32
	var depth, color byte
	var palette int
	var seenIDAT, endedIDAT, hasIDATData bool
	seen := make(map[string]bool)
	var animation pngAnimation
	for pos := len(pngSignature); ; {
		chunk, err := readPNGChunk(src, pos)
		if err != nil {
			return Result{}, err
		}
		kind, data := chunk.kind, chunk.data
		if pos == len(pngSignature) && kind != "IHDR" {
			return Result{}, invalid("PNG must start with IHDR")
		}
		if seenIDAT && kind != "IDAT" {
			endedIDAT = true
		}
		keep := true
		switch kind {
		case "IHDR":
			if seen[kind] || len(data) != 13 {
				return Result{}, invalid("PNG IHDR")
			}
			width, height = binary.BigEndian.Uint32(data), binary.BigEndian.Uint32(data[4:])
			if width > 0x7fffffff || height > 0x7fffffff {
				return Result{}, invalid("PNG IHDR dimensions")
			}
			if err := dimensions(width, height); err != nil {
				return Result{}, err
			}
			depth, color = data[8], data[9]
			if !validPNGDepth(depth, color) || data[10] != 0 || data[11] != 0 || data[12] > 1 {
				return Result{}, invalid("PNG IHDR encoding")
			}
		case "PLTE":
			palette = len(data) / 3
			if seen[kind] || seenIDAT || seen["tRNS"] || palette == 0 || palette > 256 ||
				len(data)%3 != 0 || color == 0 || color == 4 || (color == 3 && palette > 1<<depth) {
				return Result{}, invalid("PNG PLTE")
			}
		case "tRNS":
			if seen[kind] || seenIDAT || !validPNGTransparency(data, depth, color, palette) {
				return Result{}, invalid("PNG tRNS")
			}
		case "sRGB", "gAMA", "cHRM":
			if seen[kind] || seen["PLTE"] || seenIDAT || !validPNGColor(kind, data) {
				return Result{}, invalid("PNG " + kind)
			}
		case "iCCP":
			return Result{}, fmt.Errorf("%w: PNG iCCP", ErrUnsafeColorProfile)
		case "IDAT":
			if endedIDAT || (color == 3 && palette == 0) {
				return Result{}, invalid("PNG IDAT order")
			}
			seenIDAT = true
			hasIDATData = hasIDATData || len(data) != 0
			if animation.defaultFrame {
				animation.frameData = hasIDATData
			}
		case "acTL":
			if seen[kind] || seenIDAT || len(data) != 8 || binary.BigEndian.Uint32(data) == 0 {
				return Result{}, invalid("APNG animation control")
			}
			animation.declared = binary.BigEndian.Uint32(data)
		case "fcTL":
			if err := animation.control(data, seenIDAT, width, height); err != nil {
				return Result{}, err
			}
		case "fdAT":
			if !seenIDAT || animation.frames == 0 || animation.defaultFrame ||
				len(data) < 4 || binary.BigEndian.Uint32(data) != animation.sequence {
				return Result{}, invalid("APNG frame data")
			}
			animation.sequence++
			animation.frameData = animation.frameData || len(data) > 4
		case "IEND":
			if len(data) != 0 || !hasIDATData || (animation.declared != 0 &&
				(animation.declared != animation.frames || !animation.frameData)) {
				return Result{}, invalid("PNG IEND or missing image data")
			}
			w.out = append(w.out, src[pos:chunk.end]...)
			return w.finish(Result{Format: "png", Extension: ".png", ContentType: "image/png",
				Width: int(width), Height: int(height), Animated: animation.declared != 0}, chunk.end), nil
		default:
			if kind[0]&0x20 == 0 {
				return Result{}, fmt.Errorf("%w: critical PNG chunk %s", ErrUnsupportedFeature, kind)
			}
			if kind == "eXIf" && (bytes.HasPrefix(data, []byte("II")) || bytes.HasPrefix(data, []byte("MM"))) {
				if err := checkOrientation(data); err != nil {
					return Result{}, err
				}
			}
			keep = false
		}
		if keep {
			w.out = append(w.out, src[pos:chunk.end]...)
		} else {
			w.remove(kind)
		}
		// Only chunks with singleton or relative-order constraints need tracking.
		switch kind {
		case "IHDR", "PLTE", "tRNS", "sRGB", "gAMA", "cHRM", "acTL":
			seen[kind] = true
		}
		pos = chunk.end
	}
}

func validPNGDepth(depth, color byte) bool {
	switch color {
	case 0:
		return depth == 1 || depth == 2 || depth == 4 || depth == 8 || depth == 16
	case 3:
		return depth == 1 || depth == 2 || depth == 4 || depth == 8
	case 2, 4, 6:
		return depth == 8 || depth == 16
	}
	return false
}

func validPNGTransparency(data []byte, depth, color byte, palette int) bool {
	switch color {
	case 3:
		return len(data) > 0 && len(data) <= palette
	case 0, 2:
		samples := 1
		if color == 2 {
			samples = 3
		}
		if len(data) != 2*samples {
			return false
		}
		for i := range samples {
			if uint32(binary.BigEndian.Uint16(data[2*i:])) >= uint32(1)<<depth {
				return false
			}
		}
		return true
	}
	return false
}

func validPNGColor(kind string, data []byte) bool {
	switch kind {
	case "sRGB":
		return len(data) == 1 && data[0] <= 3
	case "gAMA":
		return len(data) == 4 && binary.BigEndian.Uint32(data) != 0
	case "cHRM":
		return len(data) == 32
	}
	return false
}

package imagemeta

import (
	"bytes"
	"encoding/binary"
)

const (
	webpAnimation = 0x02
	webpXMP       = 0x04
	webpEXIF      = 0x08
	webpAlpha     = 0x10
	webpICC       = 0x20
)

type webpChunk struct {
	kind string
	data []byte
	end  int
}

func readWebPChunk(src []byte, pos int) (webpChunk, error) {
	if len(src)-pos < 8 {
		return webpChunk{}, ErrTruncated
	}
	size := uint64(binary.LittleEndian.Uint32(src[pos+4:]))
	padded := size + size%2
	if padded > uint64(len(src)-pos-8) {
		return webpChunk{}, ErrTruncated
	}
	end := pos + 8 + int(padded)
	if size%2 != 0 && src[end-1] != 0 {
		return webpChunk{}, invalid("WebP chunk padding")
	}
	return webpChunk{kind: string(src[pos : pos+4]), data: src[pos+8 : pos+8+int(size)], end: end}, nil
}

func uint24(data []byte) uint32 {
	return uint32(data[0]) | uint32(data[1])<<8 | uint32(data[2])<<16
}

func sanitizeWebP(src []byte) (Result, error) {
	size := uint64(binary.LittleEndian.Uint32(src[4:]))
	if size < 4 || size%2 != 0 {
		return Result{}, invalid("WebP RIFF size")
	}
	if size+8 > uint64(len(src)) {
		return Result{}, ErrTruncated
	}
	end := int(size + 8)
	w := rewrite{src: src, out: append(make([]byte, 0, end), src[:12]...)}
	var image webpImage
	var extended, anim, frames, frameAlpha bool
	var flags byte
	for pos := 12; pos < end; {
		chunk, err := readWebPChunk(src[:end], pos)
		if err != nil {
			return Result{}, err
		}
		data := chunk.data
		switch chunk.kind {
		case "VP8X":
			if pos != 12 || len(data) != 10 || data[0]&0xc1 != 0 || uint24(data[1:]) != 0 {
				return Result{}, invalid("WebP VP8X header")
			}
			extended, flags = true, data[0]
			image.width, image.height = uint24(data[4:])+1, uint24(data[7:])+1
			if err := dimensions(image.width, image.height); err != nil {
				return Result{}, err
			}
			w.out = append(w.out, src[pos:chunk.end]...)
			if flags&(webpEXIF|webpXMP|webpICC) != 0 {
				w.out[20] &^= webpEXIF | webpXMP | webpICC
				w.remove("VP8X_metadata_flags")
			}
		case "ANIM":
			if flags&webpAnimation == 0 || anim || len(data) != 6 {
				return Result{}, invalid("WebP ANIM header")
			}
			anim = true
			w.out = append(w.out, src[pos:chunk.end]...)
		case "ANMF":
			if !anim {
				return Result{}, invalid("WebP ANMF requires ANIM")
			}
			alpha, err := writeWebPFrame(&w, src[pos:pos+8], data, image.width, image.height)
			if err != nil {
				return Result{}, err
			}
			frames, frameAlpha = true, frameAlpha || alpha
		case "ALPH", "VP8 ", "VP8L":
			if flags&webpAnimation != 0 || chunk.kind == "ALPH" && !extended {
				return Result{}, invalid("unexpected WebP still-image chunk")
			}
			if err := image.add(chunk.kind, data); err != nil {
				return Result{}, err
			}
			w.out = append(w.out, src[pos:chunk.end]...)
		default:
			if chunk.kind == "EXIF" {
				if err := checkWebPOrientation(data); err != nil {
					return Result{}, err
				}
			}
			w.remove(chunk.kind)
		}
		pos = chunk.end
	}
	if (flags&webpAnimation != 0 && !frames) || (flags&webpAnimation == 0 && !image.coded) {
		return Result{}, invalid("missing WebP image data")
	}
	if extended && (image.alpha || frameAlpha) && flags&webpAlpha == 0 {
		return Result{}, invalid("missing WebP alpha flag")
	}
	binary.LittleEndian.PutUint32(w.out[4:], uint32(len(w.out)-8))
	return w.finish(Result{Format: "webp", Extension: ".webp", ContentType: "image/webp",
		Width: int(image.width), Height: int(image.height), Animated: frames}, end), nil
}

func checkWebPOrientation(data []byte) error {
	if tiff, ok := bytes.CutPrefix(data, []byte("Exif\x00\x00")); ok {
		return checkOrientation(tiff)
	}
	if bytes.HasPrefix(data, []byte("II")) || bytes.HasPrefix(data, []byte("MM")) {
		return checkOrientation(data)
	}
	return nil
}

type webpImage struct {
	width, height uint32
	coded, alpha  bool
}

func (im *webpImage) add(kind string, data []byte) error {
	if im.coded {
		return invalid("duplicate or misplaced WebP image chunk")
	}
	if kind == "ALPH" {
		if im.alpha || len(data) < 2 || data[0]&0xc0 != 0 || (data[0]>>4)&3 > 1 || data[0]&3 > 1 {
			return invalid("WebP ALPH header")
		}
		if data[0]&3 == 0 && uint64(len(data)-1) != uint64(im.width)*uint64(im.height) {
			return invalid("WebP raw alpha size")
		}
		im.alpha = true
		return nil
	}
	var width, height uint32
	if kind == "VP8 " {
		if len(data) < 10 {
			return ErrTruncated
		}
		tag := uint24(data)
		if tag&1 != 0 || tag&0x0e > 6 || string(data[3:6]) != "\x9d\x01\x2a" {
			return invalid("WebP VP8 keyframe header")
		}
		if tag>>5 == 0 || tag>>5 > uint32(len(data)-10) {
			return invalid("WebP VP8 first partition size")
		}
		width = uint32(binary.LittleEndian.Uint16(data[6:]) & 0x3fff)
		height = uint32(binary.LittleEndian.Uint16(data[8:]) & 0x3fff)
	} else {
		if len(data) < 6 {
			return ErrTruncated
		}
		bits := binary.LittleEndian.Uint32(data[1:])
		if data[0] != 0x2f || bits>>29 != 0 || im.alpha {
			return invalid("WebP VP8L header")
		}
		width = bits&0x3fff + 1
		height = (bits>>14)&0x3fff + 1
		im.alpha = bits&(1<<28) != 0
	}
	if err := dimensions(width, height); err != nil {
		return err
	}
	if im.width != 0 && (im.width != width || im.height != height) {
		return invalid("WebP coded dimensions differ from the container")
	}
	im.width, im.height, im.coded = width, height, true
	return nil
}

func writeWebPFrame(w *rewrite, header, data []byte, width, height uint32) (bool, error) {
	if len(data) < 16 || data[15]&0xfc != 0 {
		return false, invalid("WebP ANMF header")
	}
	im := webpImage{width: uint24(data[6:]) + 1, height: uint24(data[9:]) + 1}
	x, y := 2*uint24(data), 2*uint24(data[3:])
	if im.width > width || im.height > height || x > width-im.width || y > height-im.height {
		return false, invalid("WebP ANMF frame rectangle")
	}
	start := len(w.out)
	w.out = append(w.out, header...)
	w.out = append(w.out, data[:16]...)
	for pos := 16; pos < len(data); {
		chunk, err := readWebPChunk(data, pos)
		if err != nil {
			return false, err
		}
		switch chunk.kind {
		case "ALPH", "VP8 ", "VP8L":
			if err := im.add(chunk.kind, chunk.data); err != nil {
				return false, err
			}
			w.out = append(w.out, data[pos:chunk.end]...)
		case "VP8X", "ANIM", "ANMF":
			return false, invalid("nested WebP container chunk")
		default:
			if chunk.kind == "EXIF" {
				if err := checkWebPOrientation(chunk.data); err != nil {
					return false, err
				}
			}
			w.remove(chunk.kind)
		}
		pos = chunk.end
	}
	if !im.coded {
		return false, invalid("missing WebP frame image")
	}
	binary.LittleEndian.PutUint32(w.out[start+4:], uint32(len(w.out)-start-8))
	return im.alpha, nil
}

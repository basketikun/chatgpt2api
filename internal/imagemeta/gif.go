package imagemeta

import (
	"encoding/binary"
	"fmt"
)

func sanitizeGIF(src []byte) (Result, error) {
	if len(src) < 13 {
		return Result{}, ErrTruncated
	}
	width, height := binary.LittleEndian.Uint16(src[6:]), binary.LittleEndian.Uint16(src[8:])
	if err := dimensions(uint32(width), uint32(height)); err != nil {
		return Result{}, err
	}
	global := gifPaletteSize(src[10])
	if len(src) < 13+3*global {
		return Result{}, ErrTruncated
	}
	if global != 0 && int(src[11]) >= global {
		return Result{}, invalid("GIF background index")
	}
	pos := 13 + 3*global
	w := rewrite{src: src, out: append(make([]byte, 0, len(src)), src[:pos]...)}
	frames, transparent := 0, -1
	var pendingControl, loop bool
	for pos < len(src) {
		start := pos
		switch src[pos] {
		case 0x3b:
			if frames == 0 || pendingControl {
				return Result{}, invalid("GIF trailer or missing image frame")
			}
			w.out = append(w.out, 0x3b)
			return w.finish(Result{Format: "gif", Extension: ".gif", ContentType: "image/gif",
				Width: int(width), Height: int(height), Animated: frames > 1}, pos+1), nil
		case 0x2c:
			if len(src)-pos < 10 {
				return Result{}, ErrTruncated
			}
			data := src[pos+1 : pos+10]
			x, y := binary.LittleEndian.Uint16(data), binary.LittleEndian.Uint16(data[2:])
			fw, fh := binary.LittleEndian.Uint16(data[4:]), binary.LittleEndian.Uint16(data[6:])
			if fw == 0 || fh == 0 || fw > width || fh > height || x > width-fw || y > height-fh || data[8]&0x18 != 0 {
				return Result{}, invalid("GIF image descriptor")
			}
			local := gifPaletteSize(data[8])
			palette := global
			if local != 0 {
				palette = local
			}
			if palette == 0 || transparent >= palette {
				return Result{}, invalid("GIF color table or transparency index")
			}
			pos += 10 + 3*local
			if pos+1 >= len(src) {
				return Result{}, ErrTruncated
			}
			if src[pos] < 2 || src[pos] > 8 || src[pos+1] == 0 {
				return Result{}, invalid("GIF LZW image data")
			}
			end, err := gifSubBlocks(src, pos+1)
			if err != nil {
				return Result{}, err
			}
			pos = end
			w.out = append(w.out, src[start:pos]...)
			frames++
			pendingControl, transparent = false, -1
		case 0x21:
			if pos+2 >= len(src) {
				return Result{}, ErrTruncated
			}
			label := src[pos+1]
			pos += 2
			if label == 0xf9 {
				if len(src)-pos < 6 {
					return Result{}, ErrTruncated
				}
				if pendingControl || src[pos] != 4 || src[pos+5] != 0 ||
					src[pos+1]&0xe0 != 0 || (src[pos+1]>>2)&7 > 3 {
					return Result{}, invalid("GIF graphic control extension")
				}
				if src[pos+1]&1 != 0 {
					transparent = int(src[pos+4])
				}
				pendingControl = true
				pos += 6
				w.out = append(w.out, src[start:pos]...)
				continue
			}
			if label == 0x01 {
				return Result{}, fmt.Errorf("%w: GIF plain text rendering", ErrUnsupportedFeature)
			}
			kind, keep := "Comment", false
			if label == 0xff {
				if src[pos] != 11 {
					return Result{}, invalid("GIF application identifier size")
				}
				if len(src)-pos < 12 {
					return Result{}, ErrTruncated
				}
				kind = string(src[pos+1 : pos+12])
				keep = kind == "NETSCAPE2.0" || kind == "ANIMEXTS1.0"
				pos += 12
			} else if label != 0xfe {
				kind = fmt.Sprintf("Extension_%02X", label)
			}
			end, err := gifSubBlocks(src, pos)
			if err != nil {
				return Result{}, err
			}
			if keep {
				if loop || end-pos != 5 || src[pos] != 3 || src[pos+1] != 1 {
					return Result{}, invalid("GIF loop control")
				}
				loop = true
				w.out = append(w.out, src[start:end]...)
			} else {
				w.remove(kind)
			}
			pos = end
		default:
			return Result{}, invalid("GIF block introducer")
		}
	}
	return Result{}, ErrTruncated
}

func gifPaletteSize(flags byte) int {
	if flags&0x80 == 0 {
		return 0
	}
	return 2 << (flags & 7)
}

func gifSubBlocks(src []byte, pos int) (int, error) {
	for pos < len(src) {
		length := int(src[pos])
		pos++
		if length == 0 {
			return pos, nil
		}
		if length > len(src)-pos {
			return 0, ErrTruncated
		}
		pos += length
	}
	return 0, ErrTruncated
}

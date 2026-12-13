package sds1000xe

import (
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math/bits"
	"os"
)

// Screenshot captures the screen (SCREEN_DUMP) and returns it decoded.
func (d *Device) Screenshot() (image.Image, error) {
	raw, err := d.ScreenshotBMP()
	if err != nil {
		return nil, err
	}
	return DecodeBMP(raw)
}

// ScreenshotBMP captures the screen and returns the BMP file the scope
// sends, undecoded.
func (d *Device) ScreenshotBMP() ([]byte, error) { return d.QueryBinary("SCDP") }

// SavePNG writes img to path as a PNG.
func SavePNG(path string, img image.Image) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	if err := png.Encode(f, img); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// DecodeBMP decodes the uncompressed BMPs the scope produces: 16-bit with
// BI_BITFIELDS masks (what siglent-sds-mcp found on an SDS1104X-E), 16-bit
// BI_RGB (5-5-5), and 24- or 32-bit BI_RGB. Bottom-up and top-down row
// orders are both handled.
func DecodeBMP(b []byte) (image.Image, error) {
	if len(b) < 54 || b[0] != 'B' || b[1] != 'M' {
		return nil, fmt.Errorf("sds1000xe: not a BMP")
	}
	le := binary.LittleEndian
	pixOff := int(le.Uint32(b[10:]))
	hdrSize := int(le.Uint32(b[14:]))
	w := int(int32(le.Uint32(b[18:])))
	rawH := int(int32(le.Uint32(b[22:])))
	bpp := int(le.Uint16(b[28:]))
	comp := le.Uint32(b[30:])
	h, topDown := rawH, false
	if h < 0 {
		h, topDown = -h, true
	}
	if w <= 0 || h <= 0 || w > 10000 || h > 10000 {
		return nil, fmt.Errorf("sds1000xe: BMP size %d×%d", w, h)
	}
	rowBytes := (w*bpp + 31) / 32 * 4
	if pixOff+rowBytes*h > len(b) {
		return nil, fmt.Errorf("sds1000xe: BMP truncated")
	}

	var rM, gM, bM uint32
	switch {
	case bpp == 16 && comp == 3: // BI_BITFIELDS
		// The masks follow a 40-byte BITMAPINFOHEADER, and sit at the same
		// offset inside a V2-V5 header, so they are at byte 54 either way.
		mo := 14 + 40
		if hdrSize < 40 || mo+12 > len(b) {
			return nil, fmt.Errorf("sds1000xe: BMP masks missing")
		}
		rM, gM, bM = le.Uint32(b[mo:]), le.Uint32(b[mo+4:]), le.Uint32(b[mo+8:])
	case bpp == 16 && comp == 0:
		rM, gM, bM = 0x7C00, 0x03E0, 0x001F
	case (bpp == 24 || bpp == 32) && comp == 0:
	default:
		return nil, fmt.Errorf("sds1000xe: unsupported BMP (%d bpp, compression %d)", bpp, comp)
	}

	img := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		src := y
		if !topDown {
			src = h - 1 - y
		}
		row := b[pixOff+src*rowBytes:]
		for x := 0; x < w; x++ {
			var c color.RGBA
			switch bpp {
			case 16:
				p := uint32(le.Uint16(row[2*x:]))
				c = color.RGBA{field(p, rM), field(p, gM), field(p, bM), 255}
			case 24, 32:
				o := x * bpp / 8
				c = color.RGBA{row[o+2], row[o+1], row[o], 255}
			}
			img.SetRGBA(x, y, c)
		}
	}
	return img, nil
}

// field extracts a masked colour field and scales it to 0..255.
func field(p, mask uint32) uint8 {
	if mask == 0 {
		return 0
	}
	shift := bits.TrailingZeros32(mask)
	max := mask >> shift
	return uint8((p & mask) >> shift * 255 / max)
}

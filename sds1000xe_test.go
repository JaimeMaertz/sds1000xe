package sds1000xe

import (
	"bufio"
	"bytes"
	"encoding/binary"
	"errors"
	"math"
	"strings"
	"testing"
)

func near(a, b float64) bool { return math.Abs(a-b) <= 1e-12*math.Max(1, math.Abs(b)) }

// The replies here are the forms the Programming Guide shows, with and
// without headers, plus the GSa/s form siglent-sds-mcp handles.
func TestParseNumber(t *testing.T) {
	cases := []struct {
		in   string
		want float64
	}{
		{"C1:VDIV 5.00E-01V", 0.5},
		{"5.00E-01V", 0.5},
		{"5.00E-01", 0.5},
		{"C2:OFST -3.00E+00V", -3},
		{"SARA 1.00E+09Sa/s", 1e9},
		{"1.00GSa/s", 1e9},
		{"500MSa/s", 500e6},
		{"TDIV 5.00E-09S", 5e-9},
		{"C1:PAVA FREQ,1.000000E+03Hz", 1000},
		{"FREQ,1.000000E+03Hz", 1000},
		{"7.00E+05pts", 7e5},
		{"SANU 7.00E+05pts", 7e5},
		{"50mV", 0.05},
		{"14M", 14e6},
		{"INR 8193", 8193},
	}
	for _, c := range cases {
		got, err := parseNumber(c.in)
		if err != nil || !near(got, c.want) {
			t.Errorf("parseNumber(%q) = %v, %v; want %v", c.in, got, err, c.want)
		}
	}
	if _, err := parseNumber("C1:PAVA FREQ,****"); !errors.Is(err, ErrNoMeasurement) {
		t.Errorf("**** gave %v, want ErrNoMeasurement", err)
	}
}

// Programming Guide, WAVEFORM example step 2: vdiv 0.5 V, offset -0.5 V,
// first data byte 0x02 → 0.54 V.
func TestScaleCodesGuideExample(t *testing.T) {
	v := ScaleCodes([]int8{2}, 0.5, -0.5)
	if !near(v[0], 0.54) {
		t.Fatalf("got %v, want 0.54", v[0])
	}
	// 0xFC as two's complement is -4 (the guide's text says -3; see
	// ScaleCodes). -4 × 0.02 + 0.5 = 0.42.
	if v := ScaleCodes([]int8{int8(-4)}, 0.5, -0.5); !near(v[0], 0.42) {
		t.Fatalf("0xFC: got %v, want 0.42", v[0])
	}
}

// Programming Guide, WAVEFORM example step 3: 5 ns/div, 14 divisions,
// 1 GSa/s → first point -35 ns, second -34 ns.
func TestFirstSampleTimeGuideExample(t *testing.T) {
	w := Waveform{T0: FirstSampleTime(5e-9, 0), Dt: 1 / 1e9}
	if !near(w.Time(0), -35e-9) || !near(w.Time(1), -34e-9) {
		t.Fatalf("got %v, %v; want -35 ns, -34 ns", w.Time(0), w.Time(1))
	}
}

func TestReadBlockIEEE(t *testing.T) {
	payload := []byte{0x02, 0xFC, 0x7F, 0x80, '#', '\n'}
	// The guide's form: a header, then #9 and nine length digits.
	msg := "DAT2,#9" + "000000006" + string(payload) + "\n\n"
	r := bufio.NewReader(strings.NewReader(msg + "NEXT\n"))
	got, err := readBlock(r)
	if err != nil || !bytes.Equal(got, payload) {
		t.Fatalf("got %v %v", got, err)
	}
	rest, _ := r.ReadString(0)
	if rest != "\n\nNEXT\n" {
		t.Fatalf("block consumed past its length: rest %q", rest)
	}
}

func TestReadBlockShortLengthField(t *testing.T) {
	// siglent-sds-mcp notes "#7..." blocks as well as "#9...".
	r := bufio.NewReader(strings.NewReader("#70000003abc\n"))
	got, err := readBlock(r)
	if err != nil || string(got) != "abc" {
		t.Fatalf("got %q %v", got, err)
	}
}

// bmp16 builds a 16-bit BI_BITFIELDS BMP (RGB565) per the BMP format:
// 14-byte file header, 40-byte info header, three 4-byte masks, rows
// bottom-up padded to 4 bytes.
func bmp16(w, h int, px func(x, y int) uint16) []byte {
	rowBytes := (w*16 + 31) / 32 * 4
	pixOff := 14 + 40 + 12
	total := pixOff + rowBytes*h
	b := make([]byte, total)
	le := binary.LittleEndian
	copy(b, "BM")
	le.PutUint32(b[2:], uint32(total))
	le.PutUint32(b[10:], uint32(pixOff))
	le.PutUint32(b[14:], 40)
	le.PutUint32(b[18:], uint32(w))
	le.PutUint32(b[22:], uint32(h))
	le.PutUint16(b[26:], 1)
	le.PutUint16(b[28:], 16)
	le.PutUint32(b[30:], 3)
	le.PutUint32(b[54:], 0xF800)
	le.PutUint32(b[58:], 0x07E0)
	le.PutUint32(b[62:], 0x001F)
	for y := 0; y < h; y++ {
		row := b[pixOff+(h-1-y)*rowBytes:]
		for x := 0; x < w; x++ {
			le.PutUint16(row[2*x:], px(x, y))
		}
	}
	return b
}

func TestDecodeBMP16Bitfields(t *testing.T) {
	// 3×2: top row red, green, blue; bottom row white, black, white.
	colors := [2][3]uint16{{0xF800, 0x07E0, 0x001F}, {0xFFFF, 0x0000, 0xFFFF}}
	raw := bmp16(3, 2, func(x, y int) uint16 { return colors[y][x] })
	img, err := DecodeBMP(raw)
	if err != nil {
		t.Fatal(err)
	}
	want := [2][3][3]uint32{{{255, 0, 0}, {0, 255, 0}, {0, 0, 255}}, {{255, 255, 255}, {0, 0, 0}, {255, 255, 255}}}
	for y := 0; y < 2; y++ {
		for x := 0; x < 3; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			got := [3]uint32{r >> 8, g >> 8, b >> 8}
			if got != want[y][x] {
				t.Errorf("pixel (%d,%d) = %v, want %v", x, y, got, want[y][x])
			}
		}
	}
	// And the framing reader takes a bare BMP (SCDP's reply) whole.
	r := bufio.NewReader(bytes.NewReader(append(append([]byte{}, raw...), '\n')))
	got, err := readBlock(r)
	if err != nil || !bytes.Equal(got, raw) {
		t.Fatalf("readBlock on BMP: %d bytes, %v", len(got), err)
	}
}

func TestTrimHeader(t *testing.T) {
	for in, want := range map[string]string{"TRMD AUTO": "AUTO", "AUTO": "AUTO", "C1:CPL D1M": "D1M", "SAST Trig'd": "Trig'd", "EDGE,SR,C1,HT,OFF": "EDGE,SR,C1,HT,OFF"} {
		if got := trimHeader(in); got != want {
			t.Errorf("trimHeader(%q) = %q, want %q", in, got, want)
		}
	}
}

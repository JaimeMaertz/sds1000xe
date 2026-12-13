package sds1000xe

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"strconv"
	"strings"
)

// The SDS1000X-E has no SCPI command for Bode Plot II data, and its Data →
// Save writes only to a USB stick. What it does have is Data → List: a table
// of every point on screen. BodeList pages through that table with the
// front-panel keys and reads it off the screenshots. The table's font is a
// bitmap font with no anti-aliasing, so each character is matched exactly.
//
// Precision is the table's: 4 significant figures for frequency, 3 for gain
// and phase.

// BodePoint is one row of the Bode Plot II data list.
type BodePoint struct {
	Index    int     // the row number the scope shows, from 1
	Freq     float64 // Hz
	GainDB   float64 // dB, as the list shows it (Vout/Vin mode)
	PhaseDeg float64 // degrees
}

// ErrNoBodeList means the screen isn't showing the Bode data list.
var ErrNoBodeList = errors.New("sds1000xe: the Bode data list isn't on screen (Utility → Bode Plot II → Data → List On)")

// Layout of the list on the 800×480 screen (firmware 8.3.6.1.37R8).
const (
	listRows     = 15
	listRowTop   = 80 // first text row's top, just under the header's line
	listRowPitch = 20
	glyphTop     = 5 // text rows within a row: 5 … 13 (row 5 only for ascenders such as k)
	glyphRows    = 9
)

var listCols = [4][2]int{{21, 49}, {51, 139}, {141, 205}, {207, 271}} // index, freq, gain, phase

// glyphs are the list font's characters, 9 rows each, '#' = lit. Taken from
// the screenshots in testdata/bodelist. A character missing here (n, M, …)
// fails the read with its bitmap, ready to add.
var glyphs = map[string]byte{
	".....|.###.|#...#|#...#|#...#|#...#|#...#|#...#|.###.":          '0',
	".....|..#..|###..|..#..|..#..|..#..|..#..|..#..|#####":          '1',
	".....|.###.|#...#|....#|...#.|..#..|.#...|#....|#####":          '2',
	".....|.###.|#...#|....#|..##.|....#|....#|#...#|.###.":          '3',
	"......|....#.|...##.|..#.#.|.#..#.|#...#.|######|....#.|....#.": '4',
	".....|#####|#....|#....|####.|....#|....#|#...#|.###.":          '5',
	".....|..##.|.#...|#....|####.|#...#|#...#|#...#|.###.":          '6',
	".....|#####|....#|...#.|...#.|..#..|..#..|.#...|.#...":          '7',
	".....|.###.|#...#|#...#|.###.|#...#|#...#|#...#|.###.":          '8',
	".....|.###.|#...#|#...#|#...#|.####|....#|...#.|.##..":          '9',
	".|.|.|.|.|.|.|#|#":                   '.',
	"...|...|...|...|...|###|...|...|...": '-',
	".........|.........|.........|####.###.|#...#...#|#...#...#|#...#...#|#...#...#|#...#...#": 'm',
	".....|.....|.....|#...#|#...#|#...#|#...#|#...#|.####":                                     'u',
	"#....|#....|#....|#...#|#..#.|#.#..|###..|#..#.|#...#":                                     'k',
}

func lit(c color.Color) bool {
	r, g, b, _ := c.RGBA()
	return r > 0x9000 && g > 0x9000 && b > 0x9000 // text is (205,206,205); grid blue and row grey are not
}

func gridLine(c color.Color) bool {
	r, g, b, _ := c.RGBA()
	return r < 0x4000 && g > 0x8000 && b > 0xC000 // (0,170,222)
}

// listVisible checks the table's grid lines are where the list puts them.
func listVisible(img image.Image) bool {
	b := img.Bounds()
	if b.Dx() != 800 || b.Dy() != 480 {
		return false
	}
	at := func(x, y int) bool { return gridLine(img.At(b.Min.X+x, b.Min.Y+y)) }
	for _, y := range []int{listRowTop - 1, listRowTop + listRows*listRowPitch - 1} {
		if !at(100, y) || !at(240, y) {
			return false
		}
	}
	for _, x := range []int{50, 140, 206} {
		if !at(x, 200) || !at(x, 300) {
			return false
		}
	}
	return true
}

// readCell returns the text in one cell, or an error naming a glyph it
// doesn't know (with its bitmap, so it can be added to glyphs).
func readCell(img image.Image, x0, x1, y0 int) (string, error) {
	b := img.Bounds()
	on := func(x, y int) bool { return lit(img.At(b.Min.X+x, b.Min.Y+y)) }
	var text []byte
	x := x0
	for x < x1 {
		colLit := func(x int) bool {
			for y := y0; y < y0+listRowPitch-1; y++ {
				if on(x, y) {
					return true
				}
			}
			return false
		}
		if !colLit(x) {
			x++
			continue
		}
		s := x
		for x < x1 && colLit(x) {
			x++
		}
		for y := y0; y < y0+listRowPitch-1; y++ {
			if y >= y0+glyphTop && y < y0+glyphTop+glyphRows {
				continue
			}
			for xx := s; xx < x; xx++ {
				if on(xx, y) {
					return "", fmt.Errorf("sds1000xe: unknown character at (%d,%d): lit outside the text rows", s, y0)
				}
			}
		}
		rows := make([]string, glyphRows)
		for r := range rows {
			var sb strings.Builder
			for xx := s; xx < x; xx++ {
				if on(xx, y0+glyphTop+r) {
					sb.WriteByte('#')
				} else {
					sb.WriteByte('.')
				}
			}
			rows[r] = sb.String()
		}
		key := strings.Join(rows, "|")
		c, ok := glyphs[key]
		if !ok {
			return "", fmt.Errorf("sds1000xe: unknown character at (%d,%d) after %q: %s", s, y0, text, key)
		}
		text = append(text, c)
	}
	return string(text), nil
}

// parseSI reads a number with an optional SI suffix, as the list writes them
// ("-646u", "1.259k", "100.0").
func parseSI(s string) (float64, error) {
	mult := 1.0
	if n := len(s); n > 0 {
		switch s[n-1] {
		case 'k':
			mult = 1e3
		case 'M':
			mult = 1e6
		case 'm':
			mult = 1e-3
		case 'u':
			mult = 1e-6
		case 'n':
			mult = 1e-9
		}
		if mult != 1 {
			s = s[:n-1]
		}
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	return v * mult, nil
}

// ParseBodeListPage reads the rows of the Bode data list visible in a
// screenshot. Empty rows (after the last point) are skipped.
func ParseBodeListPage(img image.Image) ([]BodePoint, error) {
	if !listVisible(img) {
		return nil, ErrNoBodeList
	}
	var pts []BodePoint
	for r := 0; r < listRows; r++ {
		y0 := listRowTop + r*listRowPitch
		var cells [4]string
		for c, xr := range listCols {
			t, err := readCell(img, xr[0], xr[1], y0)
			if err != nil {
				return nil, fmt.Errorf("row %d: %w", r+1, err)
			}
			cells[c] = t
		}
		if cells == [4]string{} {
			continue
		}
		idx, err := strconv.Atoi(cells[0])
		if err != nil || len(cells[0]) != 3 {
			return nil, fmt.Errorf("sds1000xe: row %d: index %q", r+1, cells[0])
		}
		var v [3]float64
		for i := 0; i < 3; i++ {
			if v[i], err = parseSI(cells[i+1]); err != nil {
				return nil, fmt.Errorf("sds1000xe: point %d: %q: %w", idx, cells[i+1], err)
			}
		}
		pts = append(pts, BodePoint{Index: idx, Freq: v[0], GainDB: v[1], PhaseDeg: v[2]})
	}
	return pts, nil
}

// selectedPoint returns the point number of the highlighted (cursor) row.
func selectedPoint(img image.Image) (int, error) {
	b := img.Bounds()
	for r := 0; r < listRows; r++ {
		y0 := listRowTop + r*listRowPitch
		cr, cg, cb, _ := img.At(b.Min.X+23, b.Min.Y+y0+1).RGBA()
		if cr>>8 > 60 && cr>>8 < 110 && cg>>8 > 60 && cg>>8 < 110 && cb>>8 > 60 && cb>>8 < 110 { // (82,85,82)
			t, err := readCell(img, listCols[0][0], listCols[0][1], y0)
			if err != nil {
				return 0, err
			}
			n, err := strconv.Atoi(t)
			if err != nil {
				return 0, fmt.Errorf("sds1000xe: highlighted row %d: index %q", r+1, t)
			}
			return n, nil
		}
	}
	return 0, errors.New("sds1000xe: no highlighted row in the Bode data list")
}

// listEnd decides, after reading a page, whether it was the list's last.
// pts are the page's rows, cursor the highlighted point now, prev the
// highlighted point before the last turn (0 before the first turn). Blank
// rows below the last point end the list. A full page ends it only when the
// turn didn't move the cursor and the cursor sits on the last point shown;
// a cursor stuck anywhere else is an error rather than a short read.
func listEnd(pts []BodePoint, cursor, prev int) (bool, error) {
	if len(pts) < listRows {
		return true, nil
	}
	if cursor != prev {
		return false, nil
	}
	if last := pts[len(pts)-1].Index; cursor == last {
		return true, nil
	}
	return false, fmt.Errorf("sds1000xe: the Bode list stopped scrolling at point %d before its end", cursor)
}

// BodeList reads every point of the Bode Plot II data list. The scope must
// already show Bode Plot II with its Data menu open and List On; Scroll (the
// second softkey) is selected and the knob turned to page through. Leaves
// the cursor on the last point.
func (d *Device) BodeList() ([]BodePoint, error) {
	img, err := d.Screenshot()
	if err != nil {
		return nil, err
	}
	if !listVisible(img) {
		return nil, ErrNoBodeList
	}
	if err := d.PressKey(KeyF2, 1); err != nil { // Scroll takes the knob
		return nil, err
	}
	// Back to point 1. The list can be long and a turn isn't always taken
	// whole, so keep turning until the cursor reads 1.
	for i := 0; ; i++ {
		img, err := d.Screenshot()
		if err != nil {
			return nil, err
		}
		c, err := selectedPoint(img)
		if err != nil {
			return nil, err
		}
		if c == 1 {
			break
		}
		if i == 50 {
			return nil, fmt.Errorf("sds1000xe: couldn't scroll the Bode list to point 1 (stuck at %d)", c)
		}
		if err := d.PressKey(KeyAdjust, -(c - 1)); err != nil {
			return nil, err
		}
	}
	// The cursor moves 14 rows per page. The scope scrolls so the cursor
	// stays on screen (on firmware 8.3.6.1.37R8, as the 7th row), so pages
	// overlap and every point is seen. The end shows as blank rows below the
	// last point, or, on a page with no blank rows, as a turn that leaves
	// the cursor on the last point shown.
	byIndex := map[int]BodePoint{}
	cursor := 0
	for page := 0; ; page++ {
		if page == 1000 {
			return nil, errors.New("sds1000xe: the Bode list didn't end after 1000 pages")
		}
		img, err := d.Screenshot()
		if err != nil {
			return nil, err
		}
		pts, err := ParseBodeListPage(img)
		if err != nil {
			return nil, err
		}
		if len(pts) == 0 {
			return nil, errors.New("sds1000xe: the Bode data list is empty")
		}
		if page == 0 && pts[0].Index != 1 {
			return nil, fmt.Errorf("sds1000xe: list starts at point %d after scrolling to the top", pts[0].Index)
		}
		for i, p := range pts {
			if i > 0 && p.Index != pts[i-1].Index+1 {
				return nil, fmt.Errorf("sds1000xe: list rows out of order (%d after %d)", p.Index, pts[i-1].Index)
			}
			if q, seen := byIndex[p.Index]; seen && q != p {
				return nil, fmt.Errorf("sds1000xe: point %d read two ways: %+v and %+v", p.Index, q, p)
			}
			byIndex[p.Index] = p
		}
		c, err := selectedPoint(img)
		if err != nil {
			return nil, err
		}
		done, err := listEnd(pts, c, cursor)
		if err != nil {
			return nil, err
		}
		if done {
			break
		}
		cursor = c
		if err := d.PressKey(KeyAdjust, listRows-1); err != nil {
			return nil, err
		}
	}
	last := 0
	for i := range byIndex {
		last = max(last, i)
	}
	out := make([]BodePoint, 0, len(byIndex))
	for i := 1; i <= last; i++ {
		p, ok := byIndex[i]
		if !ok {
			return nil, fmt.Errorf("sds1000xe: point %d missing from the pages read", i)
		}
		out = append(out, p)
	}
	return out, nil
}

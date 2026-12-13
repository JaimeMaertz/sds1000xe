package sds1000xe

import (
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/draw"
	"image/png"
	"math"
	"os"
	"strings"
	"testing"
)

// The testdata pages are real screenshots (2026-12-13): a 10 Hz–100 kHz,
// 20 points/decade sweep paged through 14 rows at a time.

func loadPNG(t *testing.T, name string) image.Image {
	t.Helper()
	f, err := os.Open("testdata/bodelist/" + name)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	img, err := png.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func allPages(t *testing.T) map[int]BodePoint {
	t.Helper()
	got := map[int]BodePoint{}
	for i := 0; i <= 6; i++ {
		pts, err := ParseBodeListPage(loadPNG(t, fmt.Sprintf("p%d.png", i)))
		if err != nil {
			t.Fatalf("p%d: %v", i, err)
		}
		for _, p := range pts {
			if q, ok := got[p.Index]; ok && q != p {
				t.Fatalf("point %d read differently on two pages: %+v, %+v", p.Index, q, p)
			}
			got[p.Index] = p
		}
	}
	return got
}

// Values read by eye off the screenshots.
func TestBodeListKnownValues(t *testing.T) {
	got := allPages(t)
	want := []BodePoint{
		{1, 10.00, -135e-3, 0},
		{14, 44.67, -646e-6, 187e-3},
		{43, 1.259e3, 48.0e-3, 6.59e-3},
		{48, 2.239e3, 45.6e-3, 23.6e-3},
		{76, 56.23e3, 57.6e-3, 572e-3},
		{81, 100.0e3, 75.6e-3, 924e-3},
	}
	for _, w := range want {
		g := got[w.Index]
		if !near(g.Freq, w.Freq) || !near(g.GainDB, w.GainDB) || !near(g.PhaseDeg, w.PhaseDeg) {
			t.Errorf("point %d = %+v, want %+v", w.Index, g, w)
		}
	}
}

// Every frequency, checked against the sweep the scope was told to do:
// 10 Hz × 10^(n/20), shown to 4 significant figures.
func TestBodeListAllFrequencies(t *testing.T) {
	got := allPages(t)
	if len(got) != 81 {
		t.Fatalf("read %d points, want 81", len(got))
	}
	for n := 0; n < 81; n++ {
		p, ok := got[n+1]
		if !ok {
			t.Fatalf("point %d missing", n+1)
		}
		want := 10 * math.Pow(10, float64(n)/20)
		if math.Abs(p.Freq-want)/want > 6e-4 {
			t.Errorf("point %d: %g Hz, want about %.4g", n+1, p.Freq, want)
		}
	}
}

func TestBodeListCursor(t *testing.T) {
	for i, want := range []int{1, 15, 29, 43, 57, 71, 81} {
		got, err := selectedPoint(loadPNG(t, fmt.Sprintf("p%d.png", i)))
		if err != nil || got != want {
			t.Errorf("p%d: cursor %d, %v; want %d", i, got, err, want)
		}
	}
}

// The end of the list: blank rows, or a full page whose cursor stays on its
// last row (a list of exactly 15 points has no blank rows anywhere).
func TestBodeListEnd(t *testing.T) {
	page := func(first, n int) []BodePoint {
		var p []BodePoint
		for i := 0; i < n; i++ {
			p = append(p, BodePoint{Index: first + i})
		}
		return p
	}
	for _, c := range []struct {
		name          string
		pts           []BodePoint
		cursor, prev  int
		done, wantErr bool
	}{
		{"blank rows", page(67, 15-1), 81, 71, true, false},
		{"first page, full", page(1, 15), 1, 0, false, false},
		{"cursor moved", page(1, 15), 15, 1, false, false},
		{"full last page, cursor stuck on its last row", page(1, 15), 15, 15, true, false},
		{"cursor stuck mid-list", page(9, 15), 15, 15, false, true},
	} {
		done, err := listEnd(c.pts, c.cursor, c.prev)
		if done != c.done || (err != nil) != c.wantErr {
			t.Errorf("%s: done %v, err %v", c.name, done, err)
		}
	}
	// The real 81-point list's pages end exactly at the last one.
	for i, cur := range []int{1, 15, 29, 43, 57, 71, 81} {
		pts, err := ParseBodeListPage(loadPNG(t, fmt.Sprintf("p%d.png", i)))
		if err != nil {
			t.Fatal(err)
		}
		prev := 0
		if i > 0 {
			prev = []int{1, 15, 29, 43, 57, 71}[i-1]
		}
		done, err := listEnd(pts, cur, prev)
		if err != nil || done != (i == 6) {
			t.Errorf("p%d: done %v, err %v", i, done, err)
		}
	}
}

func TestBodeListNotOnScreen(t *testing.T) {
	if _, err := ParseBodeListPage(loadPNG(t, "not-list.png")); !errors.Is(err, ErrNoBodeList) {
		t.Fatalf("err = %v, want ErrNoBodeList", err)
	}
}

// A character the table doesn't know must stop the read, not be guessed.
func TestBodeListUnknownCharacter(t *testing.T) {
	src := loadPNG(t, "p3.png")
	img := image.NewRGBA(src.Bounds())
	draw.Draw(img, img.Bounds(), src, image.Point{}, draw.Src)
	img.Set(120, listRowTop+glyphTop+3, color.RGBA{205, 206, 205, 255}) // a stray lit pixel after row 1's frequency
	_, err := ParseBodeListPage(img)
	if err == nil || !strings.Contains(err.Error(), "unknown character") {
		t.Fatalf("err = %v, want an unknown-character error", err)
	}
}

func TestParseSI(t *testing.T) {
	for in, want := range map[string]float64{"-646u": -646e-6, "1.259k": 1259, "100.0": 100, "-3.01": -3.01, "26.1u": 26.1e-6} {
		got, err := parseSI(in)
		if err != nil || !near(got, want) {
			t.Errorf("parseSI(%q) = %g, %v; want %g", in, got, err, want)
		}
	}
}

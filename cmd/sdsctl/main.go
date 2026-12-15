// Command sdsctl is a small bench tool for a Siglent SDS1000X-E scope,
// built on github.com/JaimeMaertz/sds1000xe.
//
//	sdsctl [-addr IP] idn
//	sdsctl [-addr IP] shot screen.png
//	sdsctl [-addr IP] wave C1 out.csv [single] [points N]
//	sdsctl [-addr IP] measure C1 FREQ
//	sdsctl [-addr IP] query "C1:VDIV?"
//	sdsctl [-addr IP] cmd "TDIV 1MS"
//	sdsctl [-addr IP] keys "utility f6 f4" screen.png
//	sdsctl [-addr IP] bodelist bode.csv
//	sdsctl [-addr IP] relay [127.0.0.1:5025[,172.24.80.1:5025]]
//
// The address defaults to $SIGLENT_IP. relay holds one connection to the
// scope and serves local programs from it, one at a time: point them at
// the relay's address instead of the scope's (see relay.go for why).
// Several listen addresses, comma-separated, share the one connection
// (e.g. 127.0.0.1 for Windows programs and the host address WSL reaches).
package main

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/JaimeMaertz/sds1000xe"
)

func main() {
	addr := flag.String("addr", os.Getenv("SIGLENT_IP"), "scope IP or host:port (default $SIGLENT_IP)")
	flag.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: sdsctl [-addr IP] idn | shot FILE.png | wave CH FILE.csv [single] [points N] | measure CH PARAM | query SCPI | cmd SCPI | keys SEQ FILE.png | bodelist FILE.csv | relay [LISTEN[,LISTEN]]")
		flag.PrintDefaults()
	}
	flag.Parse()
	args := flag.Args()
	if *addr == "" || len(args) == 0 {
		flag.Usage()
		os.Exit(2)
	}
	if args[0] == "relay" {
		listen := "127.0.0.1:5025"
		if len(args) > 1 {
			listen = args[1]
		}
		check(runRelay(*addr, listen))
		return
	}
	switch args[0] { // check the command before taking the scope's only connection
	case "idn", "shot", "wave", "measure", "keys", "bodelist", "query", "cmd":
	default:
		fmt.Fprintf(os.Stderr, "sdsctl: unknown command %q\n", args[0])
		flag.Usage()
		os.Exit(2)
	}
	d, err := sds1000xe.Open(*addr)
	check(err)
	defer d.Close()

	switch args[0] {
	case "idn":
		fmt.Println(d.Identity())
	case "shot":
		need(args, 2)
		img, err := d.Screenshot()
		check(err)
		check(sds1000xe.SavePNG(args[1], img))
		fmt.Printf("wrote %s (%dx%d)\n", args[1], img.Bounds().Dx(), img.Bounds().Dy())
	case "wave":
		need(args, 3)
		ch := sds1000xe.Channel(strings.ToUpper(args[1]))
		points := 0
		for i := 3; i < len(args); i++ {
			switch args[i] {
			case "single":
				check(d.Capture(10 * time.Second))
			case "points":
				if i+1 >= len(args) {
					check(fmt.Errorf("points needs a whole number"))
				}
				p, err := strconv.Atoi(args[i+1])
				if err != nil || p < 1 {
					check(fmt.Errorf("points %q: want a whole number above 0", args[i+1]))
				}
				points = p
				i++
			default:
				check(fmt.Errorf("unknown option %q (want single, points N)", args[i]))
			}
		}
		w, err := d.WaveformPoints(ch, 0, points)
		check(err)
		f, err := os.Create(args[2])
		check(err)
		check(w.WriteCSV(f))
		check(f.Close())
		fmt.Printf("wrote %s: %d points, %.4g V/div, offset %.4g V, %.4g Sa/s, t0 %.6g s\n",
			args[2], len(w.Volts), w.VoltsPerDiv, w.Offset, w.SampleRate, w.T0)
	case "measure":
		need(args, 3)
		v, err := d.Measure(sds1000xe.Channel(strings.ToUpper(args[1])), args[2])
		check(err)
		fmt.Println(v)
	case "keys":
		// sdsctl keys "utility f6 f4" screen.png: press, then screenshot.
		need(args, 3)
		check(d.PressKeys(args[1]))
		img, err := d.Screenshot()
		check(err)
		check(sds1000xe.SavePNG(args[2], img))
		fmt.Println("pressed; screen saved to", args[2])
	case "bodelist":
		// sdsctl bodelist out.csv: read Bode Plot II's Data → List off the screen.
		need(args, 2)
		pts, err := d.BodeList()
		check(err)
		f, err := os.Create(args[1])
		check(err)
		fmt.Fprintln(f, "point,freq_hz,gain_db,phase_deg")
		for _, p := range pts {
			fmt.Fprintf(f, "%d,%.6g,%.4g,%.4g\n", p.Index, p.Freq, p.GainDB, p.PhaseDeg) // drops the float noise of scaling "53.7m"
		}
		check(f.Close())
		fmt.Printf("wrote %s: %d points, %g Hz to %g Hz\n", args[1], len(pts), pts[0].Freq, pts[len(pts)-1].Freq)
	case "query":
		need(args, 2)
		r, err := d.Query(args[1])
		check(err)
		fmt.Println(r)
	case "cmd":
		need(args, 2)
		check(d.Command(args[1]))
		fmt.Println("ok")
	default:
		flag.Usage()
		os.Exit(2)
	}
}

func need(args []string, n int) {
	if len(args) < n {
		flag.Usage()
		os.Exit(2)
	}
}

func check(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "sdsctl:", err)
		os.Exit(1)
	}
}

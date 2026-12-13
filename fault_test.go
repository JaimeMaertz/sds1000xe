package sds1000xe

import (
	"errors"
	"net"
	"strings"
	"sync"
	"testing"
	"time"
)

// faultScope is a fake scope that misbehaves the ways a real one does or
// might (from cold review A, 2026-12-12, and siglent-sds-mcp's hardware
// notes): a welcome banner on connect, a binary reply whose newline
// arrives late, a query it never answers, and INR bit 0 left set by
// free-running sweeps. It records every TCP read separately, so a command
// and its *OPC? coalesced into one packet are visible.
type faultScope struct {
	t        *testing.T
	l        net.Listener
	banner   string
	lateNL   time.Duration // delay before SCDP's trailing newline
	triggers bool          // a single acquisition completes after arming
	fastAcq  bool          // ...and finishes while the arm is still being handled
	// staleStop: *OPC? answers at once after the arm, and the status keeps
	// reading the old Stop for 100 ms before Arm. Never seen on hardware;
	// it is the failure Capture's shortest-shot guard exists for.
	staleStop bool

	mu     sync.Mutex
	chunks []string // each Read as received
	lines  []string
	inr    int // bit 0 = new acquisition
	sast   string
	tdiv   string
}

func newFaultScope(t *testing.T) *faultScope {
	l, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &faultScope{t: t, l: l, sast: "Auto", inr: 1, tdiv: "1.00E-03"}
	t.Cleanup(func() { l.Close() })
	go f.serve()
	return f
}

func (f *faultScope) addr() string { return f.l.Addr().String() }

func (f *faultScope) serve() {
	c, err := f.l.Accept()
	if err != nil {
		return
	}
	defer c.Close()
	if f.banner != "" {
		c.Write([]byte(f.banner))
	}
	buf := make([]byte, 4096)
	var pending string
	for {
		n, err := c.Read(buf)
		if err != nil {
			return
		}
		f.mu.Lock()
		f.chunks = append(f.chunks, string(buf[:n]))
		f.mu.Unlock()
		pending += string(buf[:n])
		for {
			i := strings.IndexByte(pending, '\n')
			if i < 0 {
				break
			}
			line := strings.TrimSpace(pending[:i])
			pending = pending[i+1:]
			f.handle(c, line)
		}
	}
}

func (f *faultScope) handle(c net.Conn, line string) {
	f.mu.Lock()
	f.lines = append(f.lines, line)
	f.mu.Unlock()
	reply := func(s string) { c.Write([]byte(s + "\n")) }
	switch {
	case line == "*OPC?":
		reply("1")
	case line == "*IDN?":
		reply("Siglent Technologies,SDS1204X-E,FAKE0001,8.2.6.1.37R8")
	case line == "SLOW?":
		// never answered
	case line == "TDIV?":
		f.mu.Lock()
		reply(f.tdiv)
		f.mu.Unlock()
	case strings.HasPrefix(line, "TDIV "):
		// The scope only understands the guide's tokens.
		v := map[string]string{"50US": "5.00E-05", "1MS": "1.00E-03", "2NS": "2.00E-09"}[line[5:]]
		if v != "" {
			f.mu.Lock()
			f.tdiv = v
			f.mu.Unlock()
		}
	case line == "INR?":
		f.mu.Lock()
		reply(map[int]string{0: "0", 1: "1"}[f.inr&1])
		f.inr = 0
		f.mu.Unlock()
	case line == "STOP":
		f.mu.Lock()
		f.sast = "Stop"
		f.mu.Unlock()
	case line == "TRMD SINGLE" && f.staleStop:
		go func() {
			time.Sleep(100 * time.Millisecond)
			f.mu.Lock()
			f.sast = "Arm"
			f.mu.Unlock()
			time.Sleep(20 * time.Millisecond)
			f.mu.Lock()
			f.sast = "Ready"
			f.mu.Unlock()
			time.Sleep(300 * time.Millisecond)
			f.mu.Lock()
			f.sast = "Stop"
			f.mu.Unlock()
		}()
	case line == "TRMD SINGLE":
		// As a real SDS1104X-E did on the bench (2026-12-12/13): the arm
		// sets INR bit 0; the scope takes ~30 ms over the arm before it
		// reads the next command (so *OPC? answers after it, and no status
		// query sees the old Stop), then reads Arm, then Ready while
		// waiting for the trigger; the completed acquisition goes back to
		// Stop and does NOT set bit 0.
		f.mu.Lock()
		f.inr |= 1
		f.mu.Unlock()
		time.Sleep(30 * time.Millisecond)
		f.mu.Lock()
		f.sast = "Arm"
		if f.fastAcq {
			f.sast = "Stop" // finished while the scope was busy with the arm
		}
		fast := f.fastAcq
		f.mu.Unlock()
		if fast {
			break
		}
		go func() {
			time.Sleep(20 * time.Millisecond)
			f.mu.Lock()
			f.sast = "Ready"
			f.mu.Unlock()
			if f.triggers {
				time.Sleep(60 * time.Millisecond)
				f.mu.Lock()
				f.sast = "Stop"
				f.mu.Unlock()
			}
		}()
	case line == "SAST?":
		f.mu.Lock()
		reply(f.sast)
		f.mu.Unlock()
	case line == "C1:VDIV?", line == "SARA?":
		reply("1.00E+00")
	case line == "C1:OFST?", line == "TRDL?":
		reply("0.00E+00")
	case line == "C1:WF? DAT2":
		c.Write([]byte("DAT2,#9000000004\x01\x02\x03\x04\n"))
	case line == "SCDP":
		c.Write(bmp16(2, 2, func(x, y int) uint16 { return 0 }))
		time.Sleep(f.lateNL)
		c.Write([]byte("\n"))
	}
}

func (f *faultScope) snapshot() (chunks, lines []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string{}, f.chunks...), append([]string{}, f.lines...)
}

// The scope sends a banner on connect; Open must discard it.
func TestBannerDiscarded(t *testing.T) {
	f := newFaultScope(t)
	f.banner = "Welcome to the SCPI instrument 'Siglent SDS1204X-E'\n"
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if d.Identity().Model != "SDS1204X-E" || d.Channels() != 4 {
		t.Fatalf("identity %+v", d.Identity())
	}
}

// A command and its *OPC? must reach the scope as separate reads: in one
// packet the real scope mis-parses the argument.
func TestCommandAndOPCSeparate(t *testing.T) {
	f := newFaultScope(t)
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.SetTimebase(50e-6); err != nil {
		t.Fatal(err)
	}
	chunks, _ := f.snapshot()
	for _, c := range chunks {
		if strings.Count(c, "\n") > 1 {
			t.Errorf("one TCP read held several lines: %q", c)
		}
	}
}

// SetTimebase sends the guide's token, and a value that didn't take is an
// error, not silence.
func TestSetTimebaseTokenAndReadBack(t *testing.T) {
	f := newFaultScope(t)
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.SetTimebase(47e-6); err != nil { // snaps to 50 µs
		t.Fatal(err)
	}
	_, lines := f.snapshot()
	found := false
	for _, l := range lines {
		found = found || l == "TDIV 50US"
	}
	if !found {
		t.Fatalf("no TDIV 50US sent: %q", lines)
	}
	if err := d.SetTimebase(200e-9); err == nil { // the fake ignores 200NS
		t.Fatal("unchanged timebase not reported")
	}
}

// The waveform setup is sent once, not before every transfer (each costs a
// *OPC? round trip, ~20 ms), and again after anyone sends their own.
func TestWaveformSetupSentOnce(t *testing.T) {
	f := newFaultScope(t)
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	count := func() int {
		_, lines := f.snapshot()
		n := 0
		for _, l := range lines {
			if l == "WFSU SP,1,NP,0,FP,0" {
				n++
			}
		}
		return n
	}
	for i := 0; i < 3; i++ {
		w, err := d.Waveform("C1")
		if err != nil {
			t.Fatal(err)
		}
		if len(w.Codes) != 4 {
			t.Fatalf("got %d codes, want 4", len(w.Codes))
		}
	}
	if n := count(); n != 1 {
		t.Fatalf("WFSU sent %d times for three transfers, want 1", n)
	}
	if err := d.Command("WFSU SP,4,NP,0,FP,0"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Waveform("C1"); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 2 {
		t.Fatalf("after a hand-sent WFSU, Waveform sent its own %d more times, want 1", n-1)
	}
}

// A binary block's newline arriving late must not become the next reply.
func TestLateNewlineAfterBinary(t *testing.T) {
	f := newFaultScope(t)
	f.lateNL = 150 * time.Millisecond
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if _, err := d.ScreenshotBMP(); err != nil {
		t.Fatal(err)
	}
	if v, err := d.Timebase(); err != nil || !near(v, 1e-3) {
		t.Fatalf("query after late newline: %v %v", v, err)
	}
}

// After a timeout the connection is dropped: a late reply must never be
// read as the answer to a later query.
func TestTimeoutDropsConnection(t *testing.T) {
	f := newFaultScope(t)
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	d.Timeout = 200 * time.Millisecond
	if _, err := d.Query("SLOW?"); !errors.Is(err, ErrTimeout) {
		t.Fatalf("slow query: %v", err)
	}
	var oos *OutOfStepError
	if _, err := d.Timebase(); !errors.As(err, &oos) {
		t.Fatalf("call after timeout: %v (want OutOfStepError)", err)
	}
}

// Capture must wait for the real end of the single shot, not the INR bit
// the arm sets at once (seen on a real SDS1104X-E, 2026-12-12).
func TestCaptureWaitsForTheRealStop(t *testing.T) {
	f := newFaultScope(t)
	f.triggers = true
	f.sast = "Stop" // as after the STOP Capture sends first
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	start := time.Now()
	if err := d.Capture(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < 100*time.Millisecond {
		t.Fatalf("Capture returned after %v, before the acquisition finished (~110 ms): it took the arm's INR bit or the stale Stop for completion", took)
	}
	_, lines := f.snapshot()
	order := strings.Join(lines, "|")
	if !strings.Contains(order, "STOP|*OPC?|TRMD SINGLE|*OPC?|SAST?") {
		t.Fatalf("capture sequence: %s", order)
	}
}

// At fast timebases the acquisition can finish while the scope is still
// busy with the arm, so no status query ever reads Arm (bench 2026-12-13:
// a query blocked 70 ms and read Stop). Once *OPC? has confirmed the arm,
// that Stop is the finished acquisition; the old code waited 500 ms for an
// Arm that never showed.
func TestCaptureFastAcquisition(t *testing.T) {
	f := newFaultScope(t)
	f.triggers = true
	f.fastAcq = true
	f.sast = "Stop"
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	start := time.Now()
	if err := d.Capture(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 200*time.Millisecond {
		t.Fatalf("Capture took %v for an acquisition done during the arm (want well under 200 ms)", took)
	}
}

// With no trigger, Capture times out and leaves the scope stopped, not
// armed (a late trigger would otherwise replace the memory unseen). A zero
// timeout still looks once.
func TestCaptureTimesOutWithoutTrigger(t *testing.T) {
	f := newFaultScope(t) // triggers false, INR starts set
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Capture(300 * time.Millisecond); !errors.Is(err, ErrTriggerTimeout) {
		t.Fatalf("Capture with no trigger: %v", err)
	}
	_, lines := f.snapshot()
	if got := strings.Join(lines[len(lines)-2:], "|"); got != "STOP|*OPC?" {
		t.Fatalf("after the timeout, last sent %q; want STOP|*OPC?", got)
	}
	if err := d.Capture(0); !errors.Is(err, ErrTriggerTimeout) {
		t.Fatalf("Capture(0): %v", err)
	}
	_, lines2 := f.snapshot()
	if !strings.Contains(strings.Join(lines2[len(lines):], "|"), "SAST?") {
		t.Fatal("Capture(0) never asked for the status")
	}
}

// A status still reading the old Stop after the arm must not pass for the
// finished shot: at 50 ms/div the record after the trigger is 350 ms, and
// no Stop before ~280 ms can be real.
func TestCaptureIgnoresStaleStop(t *testing.T) {
	f := newFaultScope(t)
	f.staleStop = true
	f.tdiv = "5.00E-02"
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	start := time.Now()
	if err := d.Capture(2 * time.Second); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took < 400*time.Millisecond {
		t.Fatalf("Capture returned after %v on the stale Stop; the shot ends at ~420 ms", took)
	}
}

// A binary reply must not wait for trailing newlines that never come:
// waiting cost 50 ms on every waveform and screenshot.
func TestBinaryReplyDoesNotWait(t *testing.T) {
	f := newFaultScope(t)
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	start := time.Now()
	b, err := d.QueryBinary("C1:WF? DAT2")
	if err != nil || len(b) != 4 {
		t.Fatalf("%v %v", b, err)
	}
	if took := time.Since(start); took > 25*time.Millisecond {
		t.Fatalf("QueryBinary took %v for 4 bytes from a scope that answers at once", took)
	}
	if v, err := d.Timebase(); err != nil || v != 1e-3 {
		t.Fatalf("next query after the block: %v %v", v, err)
	}
}

// Command must refuse a query: a reply of "1" would be taken for *OPC?'s
// and leave the stream out of step with no error (cold review 2026-12-13).
func TestCommandRefusesQuery(t *testing.T) {
	f := newFaultScope(t)
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if err := d.Command("INR?"); err == nil {
		t.Fatal("Command(INR?) accepted")
	}
	if v, err := d.Timebase(); err != nil || v != 1e-3 {
		t.Fatalf("next query: %v %v (want 1e-3)", v, err)
	}
}

// Close after the connection was dropped is not an error.
func TestCloseAfterDrop(t *testing.T) {
	f := newFaultScope(t)
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	d.Timeout = 100 * time.Millisecond
	if _, err := d.Query("SLOW?"); !errors.Is(err, ErrTimeout) {
		t.Fatalf("slow query: %v", err)
	}
	if err := d.Close(); err != nil {
		t.Fatalf("Close after drop: %v", err)
	}
}

func TestSetTimebaseRefusesNonsense(t *testing.T) {
	f := newFaultScope(t)
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, v := range []float64{0, -1e-3} {
		if err := d.SetTimebase(v); err == nil {
			t.Errorf("SetTimebase(%g) accepted", v)
		}
	}
}

func TestMeasureRefusesMultiValue(t *testing.T) {
	f := newFaultScope(t)
	d, err := Open(f.addr())
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	for _, p := range []string{"ALL", "CUST1", "STAT1", "bogus"} {
		if _, err := d.Measure(C1, p); err == nil {
			t.Errorf("Measure %s accepted", p)
		}
	}
}

func TestTimebaseToken(t *testing.T) {
	for v, want := range map[float64]string{1e-9: "1NS", 50e-6: "50US", 500e-6: "500US", 1e-3: "1MS", 0.2: "200MS", 1: "1S", 100: "100S"} {
		if got := timebaseToken(v); got != want {
			t.Errorf("timebaseToken(%g) = %q, want %q", v, got, want)
		}
	}
	if n := len(timebaseSteps); n != 34 {
		t.Errorf("%d timebase steps, the guide lists 34", n)
	}
}

// Package sds1000xe drives a Siglent SDS1000X-E series oscilloscope
// (SDS1104X-E, SDS1204X-E, SDS1202X-E, ...) over its raw SCPI socket on
// TCP port 5025. It needs no VISA library and builds on every platform.
//
// Command mnemonics, response formats and the waveform scaling formulas
// follow Siglent's Digital Oscilloscopes Programming Guide (PG01-E02C).
// The pacing and framing rules that the guide doesn't state come from the
// hardware findings recorded in siglent-sds-mcp (MagnusJohansson): each
// command and its *OPC? go out as separate writes, the welcome banner the
// scope sends on connect is discarded, and a connection that has fallen
// out of step is dropped rather than trusted.
//
// The scope serves one client at a time on port 5025: a second client can
// connect but gets no replies. Close the Device (or the other program)
// before opening another.
//
// Concurrent calls are serialized. Capture, Waveform, WaveformPoints,
// SetTimebase and SetEdgeTrigger hold the connection for their whole
// sequence. PressKey, PressKeys and BodeList are made of many calls and
// are not atomic: don't drive the scope from another goroutine while they
// run.
package sds1000xe

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultPort is the scope's raw SCPI socket.
const DefaultPort = 5025

// Default timeouts. A full-depth waveform (14 Mpts) over 100 Mbit LAN takes
// a few seconds, so binary transfers get a much longer allowance.
const (
	DefaultTimeout       = 5 * time.Second
	DefaultBinaryTimeout = 60 * time.Second
)

// opcGap separates a command from its *OPC? so they reach the scope as
// separate reads. siglent-sds-mcp found on an SDS1202X-E that when both
// arrive in one packet the scope mis-parses the command's numeric argument
// ("TDIV 50US" became 1 ns) and still answers *OPC? with 1.
const opcGap = 20 * time.Millisecond

var (
	// ErrNoReply is returned by Open when the scope accepts the connection
	// but never answers: almost always another program holds the socket.
	ErrNoReply = errors.New("sds1000xe: scope did not reply (is another program connected? the scope serves one client at a time)")

	// ErrTimeout is returned when a reply doesn't arrive in time on a
	// connection that was working.
	ErrTimeout = errors.New("sds1000xe: timed out waiting for the scope")

	// ErrClosed is returned after Close.
	ErrClosed = errors.New("sds1000xe: device is closed")
)

// OutOfStepError is returned once the reply stream can no longer be
// trusted (a timeout, a malformed binary block, an unexpected *OPC?
// reply): a late reply would otherwise be read as the answer to the next
// query. The connection is closed, and every later call returns this
// error until the Device is reopened.
type OutOfStepError struct{ Cause error }

func (e *OutOfStepError) Error() string {
	return "sds1000xe: connection dropped after it fell out of step (reopen to continue): " + e.Cause.Error()
}

func (e *OutOfStepError) Unwrap() error { return e.Cause }

// Identity is the parsed *IDN? reply.
type Identity struct {
	Maker    string // "Siglent Technologies"
	Model    string // "SDS1104X-E"; an SDS1104X-E unlocked to 200 MHz reports "SDS1204X-E"
	Serial   string
	Firmware string // e.g. "8.2.6.1.37R8"
}

func (id Identity) String() string {
	return fmt.Sprintf("%s %s (serial %s, firmware %s)", id.Maker, id.Model, id.Serial, id.Firmware)
}

// Device is an open connection to one scope. The zero value is not usable;
// call Open.
type Device struct {
	// Timeout bounds each ordinary command or query; BinaryTimeout bounds
	// waveform and screenshot transfers. Set them before sharing the
	// Device between goroutines.
	Timeout       time.Duration
	BinaryTimeout time.Duration

	mu     sync.Mutex
	conn   net.Conn
	r      *bufio.Reader
	broken error // non-nil once the stream can't be trusted
	id     Identity
	wfsu   string // the WFSU last sent by WaveformPoints, so it isn't resent (each costs ~20 ms)
}

// Open connects to the scope at addr ("192.168.1.50" or "host:port";
// the port defaults to 5025), discards the welcome banner, turns response
// headers off (CHDR OFF) so replies are bare values, and reads *IDN?.
func Open(addr string) (*Device, error) {
	if _, _, err := net.SplitHostPort(addr); err != nil {
		addr = net.JoinHostPort(addr, strconv.Itoa(DefaultPort))
	}
	conn, err := net.DialTimeout("tcp", addr, 5*time.Second)
	if err != nil {
		return nil, fmt.Errorf("sds1000xe: connecting to %s: %w", addr, err)
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
	}
	d := &Device{
		Timeout:       DefaultTimeout,
		BinaryTimeout: DefaultBinaryTimeout,
		conn:          conn,
		r:             bufio.NewReaderSize(conn, 1<<16),
	}
	// The scope sends a welcome banner on connect (siglent-sds-mcp drains
	// it; Siglent's own socket example reads once before sending). Wait for
	// it, then throw away everything that arrived.
	time.Sleep(200 * time.Millisecond)
	d.discardPending()

	if err := d.Command("CHDR OFF"); err != nil {
		conn.Close()
		return nil, openErr(err)
	}
	idn, err := d.Query("*IDN?")
	if err != nil {
		conn.Close()
		return nil, openErr(err)
	}
	d.id = parseIdentity(idn)
	return d, nil
}

// openErr reports a timeout during Open as the scope being busy.
func openErr(err error) error {
	if errors.Is(err, ErrTimeout) {
		return ErrNoReply
	}
	return err
}

// Close closes the connection, freeing the scope for another client.
func (d *Device) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.conn == nil {
		return nil
	}
	if d.broken != nil { // already closed when it fell out of step
		d.conn = nil
		return nil
	}
	err := d.conn.Close()
	d.conn = nil
	d.broken = ErrClosed
	return err
}

// Identity returns the *IDN? reply read by Open.
func (d *Device) Identity() Identity { return d.id }

var modelRE = regexp.MustCompile(`SDS\d{3}(\d)`)

// Channels returns the number of analog channels, from the model name
// (SDS1104X-E → 4, SDS1202X-E → 2). It returns 4 if the model is unknown.
func (d *Device) Channels() int {
	if m := modelRE.FindStringSubmatch(d.id.Model); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	return 4
}

// Command sends a command that produces no reply, then waits for *OPC? so
// the next call starts after this one has taken effect. A "1" from *OPC?
// confirms only that the stream is in step: the scope accepts unknown or
// malformed commands silently. Read a setting back to confirm it took.
//
// A query (anything containing '?') is refused: its reply would be read as
// the *OPC? answer, and a reply of "1" would leave the stream silently out
// of step. Use Query.
func (d *Device) Command(cmd string) error {
	if strings.Contains(cmd, "?") {
		return fmt.Errorf("sds1000xe: Command(%q) is a query; use Query", cmd)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if resetsWaveformSetup(cmd) {
		d.wfsu = "" // WaveformPoints must send its own again
	}
	return d.command(cmd)
}

// resetsWaveformSetup reports whether a command may change the waveform
// setup behind WaveformPoints' back: one sent by hand, or a reset or recall
// (the guide doesn't say whether those restore WFSU, so assume they do).
func resetsWaveformSetup(cmd string) bool {
	u := strings.ToUpper(strings.TrimSpace(cmd))
	for _, p := range []string{"WFSU", "WAVEFORM_SETUP", "*RST", "*RCL"} {
		if strings.HasPrefix(u, p) {
			return true
		}
	}
	return false
}

// Query sends a query and returns its reply with the trailing newline
// removed.
func (d *Device) Query(cmd string) (string, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.query(cmd)
}

// QueryFloat sends a query and parses its reply as a number, tolerating a
// header, a unit suffix and an SI prefix ("C1:VDIV 5.00E-01V", "1.00GSa/s").
func (d *Device) QueryFloat(cmd string) (float64, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.queryFloat(cmd)
}

// QueryBinary sends a query whose reply is a binary block and returns the
// block's payload. It understands both framings the scope uses: an IEEE
// 488.2 definite-length block ("#9000001234" + data, possibly after a
// header such as "DAT2,") and a bare BMP file (SCDP), whose length is read
// from the BMP header.
func (d *Device) QueryBinary(cmd string) ([]byte, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.queryBinary(cmd)
}

// --- Unlocked internals: callers hold d.mu. ---

func (d *Device) command(cmd string) error {
	if err := d.write(cmd); err != nil {
		return err
	}
	time.Sleep(opcGap)
	if err := d.write("*OPC?"); err != nil {
		return err
	}
	reply, err := d.readLine(d.Timeout)
	if err != nil {
		return fmt.Errorf("sds1000xe: %q: %w", cmd, err)
	}
	if r := strings.TrimSpace(reply); r != "1" && r != "*OPC 1" {
		return fmt.Errorf("sds1000xe: %q: %w", cmd, d.fail(fmt.Errorf("expected *OPC? reply 1, got %q (a command that replies? use Query)", r)))
	}
	return nil
}

func (d *Device) query(cmd string) (string, error) {
	if err := d.write(cmd); err != nil {
		return "", err
	}
	reply, err := d.readLine(d.Timeout)
	if err != nil {
		return "", fmt.Errorf("sds1000xe: %q: %w", cmd, err)
	}
	return strings.TrimRight(reply, "\r\n"), nil
}

func (d *Device) queryFloat(cmd string) (float64, error) {
	reply, err := d.query(cmd)
	if err != nil {
		return 0, err
	}
	v, err := parseNumber(reply)
	if err != nil {
		return 0, fmt.Errorf("sds1000xe: %q: %w", cmd, err)
	}
	return v, nil
}

func (d *Device) queryBinary(cmd string) ([]byte, error) {
	if err := d.write(cmd); err != nil {
		return nil, err
	}
	d.conn.SetReadDeadline(time.Now().Add(d.BinaryTimeout))
	data, err := readBlock(d.r)
	if err != nil {
		return nil, fmt.Errorf("sds1000xe: %q: %w", cmd, d.fail(err))
	}
	d.drainNewlines()
	return data, nil
}

func (d *Device) write(s string) error {
	if d.broken != nil {
		return d.broken
	}
	d.conn.SetWriteDeadline(time.Now().Add(d.Timeout))
	if _, err := io.WriteString(d.conn, s+"\n"); err != nil {
		return fmt.Errorf("sds1000xe: writing %q: %w", s, d.fail(err))
	}
	return nil
}

// readLine returns the next non-empty line. A real reply is never empty,
// so a newline left over from a binary block's terminator is skipped
// rather than read as the answer.
func (d *Device) readLine(timeout time.Duration) (string, error) {
	d.conn.SetReadDeadline(time.Now().Add(timeout))
	for {
		line, err := d.r.ReadString('\n')
		if err != nil {
			return "", d.fail(err)
		}
		if strings.TrimSpace(line) != "" {
			return line, nil
		}
	}
}

// fail marks the connection out of step and closes it. Any error while
// reading or writing means a reply may still be in flight, so nothing on
// this connection can be trusted afterwards.
func (d *Device) fail(err error) error {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		err = ErrTimeout
	}
	if d.broken == nil {
		d.broken = &OutOfStepError{Cause: err}
		d.conn.Close()
	}
	return d.broken
}

// discardPending reads and drops whatever has arrived, until 50 ms pass
// with nothing new.
func (d *Device) discardPending() {
	buf := make([]byte, 4096)
	for {
		d.conn.SetReadDeadline(time.Now().Add(50 * time.Millisecond))
		if n, _ := d.r.Read(buf); n == 0 {
			return
		}
	}
}

// drainNewlines consumes the newline(s) that end a binary reply (one after
// a BMP, two after an IEEE block), but only those already received: it
// never waits. It is tidying only, since readLine skips empty lines and
// readBlock skips to the block's start, so a newline that arrives late does
// no harm. (Waiting for them cost a 50 ms timeout on every transfer.)
func (d *Device) drainNewlines() {
	for d.r.Buffered() > 0 {
		b, _ := d.r.Peek(1)
		if b[0] != '\n' && b[0] != '\r' {
			return
		}
		d.r.ReadByte()
	}
}

// readBlock reads one binary reply from r: skips any header up to '#' (or
// up to a "BM" BMP signature), then reads exactly the stated length.
func readBlock(r *bufio.Reader) ([]byte, error) {
	var prev byte
	for {
		b, err := r.ReadByte()
		if err != nil {
			return nil, err
		}
		if b == '#' {
			return readIEEEBlock(r)
		}
		if prev == 'B' && b == 'M' {
			return readBMP(r)
		}
		prev = b
	}
}

func readIEEEBlock(r *bufio.Reader) ([]byte, error) {
	nd, err := r.ReadByte()
	if err != nil {
		return nil, err
	}
	if nd < '1' || nd > '9' {
		return nil, fmt.Errorf("binary block: bad length-digit count %q", nd)
	}
	digits := make([]byte, nd-'0')
	if _, err := io.ReadFull(r, digits); err != nil {
		return nil, err
	}
	n, err := strconv.Atoi(string(digits))
	if err != nil {
		return nil, fmt.Errorf("binary block: bad length %q", digits)
	}
	data := make([]byte, n)
	if _, err := io.ReadFull(r, data); err != nil {
		return nil, fmt.Errorf("binary block: read %d bytes: %w", n, err)
	}
	return data, nil
}

// readBMP is entered after "BM" has been consumed.
func readBMP(r *bufio.Reader) ([]byte, error) {
	var sz [4]byte
	if _, err := io.ReadFull(r, sz[:]); err != nil {
		return nil, err
	}
	total := binary.LittleEndian.Uint32(sz[:])
	if total < 54 || total > 64<<20 {
		return nil, fmt.Errorf("BMP: implausible file size %d", total)
	}
	data := make([]byte, total)
	copy(data, "BM")
	copy(data[2:], sz[:])
	if _, err := io.ReadFull(r, data[6:]); err != nil {
		return nil, fmt.Errorf("BMP: read %d bytes: %w", total, err)
	}
	return data, nil
}

func parseIdentity(idn string) Identity {
	f := strings.Split(strings.TrimSpace(idn), ",")
	for len(f) < 4 {
		f = append(f, "")
	}
	return Identity{
		Maker:    strings.TrimSpace(f[0]),
		Model:    strings.TrimSpace(f[1]),
		Serial:   strings.TrimSpace(f[2]),
		Firmware: strings.TrimSpace(f[3]),
	}
}

// numberRE finds a decimal number, optionally followed by an SI prefix and
// a unit: "5.00E-01V", "1.00E+09Sa/s", "1.00GSa/s", "-3.2mV".
var numberRE = regexp.MustCompile(`([-+]?(?:\d+\.?\d*|\.\d+)(?:[eE][-+]?\d+)?)\s*([GMkmunp]?)([A-Za-z/%]*)`)

var siPrefix = map[string]float64{"G": 1e9, "M": 1e6, "k": 1e3, "m": 1e-3, "u": 1e-6, "n": 1e-9, "p": 1e-12, "": 1}

// parseNumber pulls the value out of a single-value scope reply. It takes
// the last number in the reply, so a header ("C1:VDIV 5.00E-01V") or a
// leading parameter name ("FREQ,1.000E+03Hz") is skipped; replies holding
// several values (PAVA? ALL) are not single-value and are refused by the
// callers. An SI prefix is applied whenever one of G M k m u n p follows
// the number ("14M" is 14e6); "S", "V" and "Hz" are not prefixes, so
// "5.00E-03S" is 5 ms.
func parseNumber(s string) (float64, error) {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "****") {
		return 0, ErrNoMeasurement
	}
	ms := numberRE.FindAllStringSubmatch(s, -1)
	if len(ms) == 0 {
		return 0, fmt.Errorf("no number in %q", s)
	}
	m := ms[len(ms)-1]
	v, err := strconv.ParseFloat(m[1], 64)
	if err != nil {
		return 0, fmt.Errorf("parsing %q: %w", s, err)
	}
	prefix, unit := m[2], m[3]
	if (prefix == "m" && strings.HasPrefix(unit, "in")) || (prefix == "p" && strings.HasPrefix(unit, "ts")) {
		// "min" is not milli-"in", and "pts" (SANU?'s point count) is not
		// pico-"ts".
		prefix = ""
	}
	return v * siPrefix[prefix], nil
}

// ErrNoMeasurement is returned when the scope reports "****": the
// parameter can't be measured on the current signal.
var ErrNoMeasurement = errors.New("sds1000xe: no valid measurement (scope returned ****)")

// trimHeader strips a reply's header if CHDR was not OFF ("TRMD AUTO" →
// "AUTO", "C1:CPL D1M" → "D1M").
func trimHeader(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, ' '); i >= 0 {
		head := s[:i]
		if head == strings.ToUpper(head) && !strings.ContainsRune(head, ',') {
			return s[i+1:]
		}
	}
	return s
}

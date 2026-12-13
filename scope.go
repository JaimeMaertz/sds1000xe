package sds1000xe

import (
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"
)

// chFloat and chQuery run a per-channel query after checking the channel
// exists on this model.
func (d *Device) chFloat(ch Channel, q string) (float64, error) {
	if err := d.checkChannel(ch); err != nil {
		return 0, err
	}
	return d.QueryFloat(string(ch) + q)
}

func (d *Device) chQuery(ch Channel, q string) (string, error) {
	if err := d.checkChannel(ch); err != nil {
		return "", err
	}
	r, err := d.Query(string(ch) + q)
	return trimHeader(r), err
}

// Channel names an analog channel: "C1".."C4".
type Channel string

const (
	C1 Channel = "C1"
	C2 Channel = "C2"
	C3 Channel = "C3"
	C4 Channel = "C4"
)

func (d *Device) checkChannel(ch Channel) error {
	n := 0
	if len(ch) == 2 && ch[0] == 'C' {
		n = int(ch[1] - '0')
	}
	if n < 1 || n > d.Channels() {
		return fmt.Errorf("sds1000xe: channel %q does not exist on the %s", ch, d.id.Model)
	}
	return nil
}

// num renders a value the way the scope accepts it: plain E-notation, no
// unit (the guide's examples use units, but bare numbers are SI base units).
func num(v float64) string { return strconv.FormatFloat(v, 'E', 6, 64) }

// --- Vertical ---

// Coupling is a channel's input coupling and impedance (COUPLING).
type Coupling string

const (
	AC1M Coupling = "A1M" // AC, 1 MΩ
	AC50 Coupling = "A50" // AC, 50 Ω
	DC1M Coupling = "D1M" // DC, 1 MΩ
	DC50 Coupling = "D50" // DC, 50 Ω
	GND  Coupling = "GND"
)

// SetVoltsPerDiv sets the vertical scale (VOLT_DIV), in volts per division.
func (d *Device) SetVoltsPerDiv(ch Channel, v float64) error {
	if err := d.checkChannel(ch); err != nil {
		return err
	}
	return d.Command(fmt.Sprintf("%s:VDIV %s", ch, num(v)))
}

// VoltsPerDiv returns the vertical scale, in volts per division.
func (d *Device) VoltsPerDiv(ch Channel) (float64, error) { return d.chFloat(ch, ":VDIV?") }

// SetOffset sets the vertical offset (OFFSET), in volts.
func (d *Device) SetOffset(ch Channel, v float64) error {
	if err := d.checkChannel(ch); err != nil {
		return err
	}
	return d.Command(fmt.Sprintf("%s:OFST %s", ch, num(v)))
}

// Offset returns the vertical offset, in volts.
func (d *Device) Offset(ch Channel) (float64, error) { return d.chFloat(ch, ":OFST?") }

// SetCoupling sets input coupling and impedance (COUPLING).
func (d *Device) SetCoupling(ch Channel, c Coupling) error {
	if err := d.checkChannel(ch); err != nil {
		return err
	}
	return d.Command(fmt.Sprintf("%s:CPL %s", ch, c))
}

// Coupling returns the input coupling.
func (d *Device) Coupling(ch Channel) (Coupling, error) {
	r, err := d.chQuery(ch, ":CPL?")
	return Coupling(r), err
}

// SetAttenuation sets the probe attenuation factor (ATTENUATION): 1, 10,
// 100, ... (the guide lists 0.1 to 10000).
func (d *Device) SetAttenuation(ch Channel, x float64) error {
	if err := d.checkChannel(ch); err != nil {
		return err
	}
	return d.Command(fmt.Sprintf("%s:ATTN %s", ch, strconv.FormatFloat(x, 'g', -1, 64)))
}

// Attenuation returns the probe attenuation factor.
func (d *Device) Attenuation(ch Channel) (float64, error) { return d.chFloat(ch, ":ATTN?") }

// SetBandwidthLimit turns the 20 MHz bandwidth limit on or off
// (BANDWIDTH_LIMIT).
func (d *Device) SetBandwidthLimit(ch Channel, on bool) error {
	if err := d.checkChannel(ch); err != nil {
		return err
	}
	return d.Command(fmt.Sprintf("BWL %s,%s", ch, onOff(on)))
}

// SetTrace shows or hides a channel (TRACE).
func (d *Device) SetTrace(ch Channel, on bool) error {
	if err := d.checkChannel(ch); err != nil {
		return err
	}
	return d.Command(fmt.Sprintf("%s:TRA %s", ch, onOff(on)))
}

// Trace reports whether a channel is displayed.
func (d *Device) Trace(ch Channel) (bool, error) {
	r, err := d.chQuery(ch, ":TRA?")
	return strings.EqualFold(r, "ON"), err
}

// --- Horizontal and acquisition ---

// timebaseSteps are the TIME_DIV values the guide lists, 1 ns to 100 s.
var timebaseSteps = func() []float64 {
	var s []float64
	for e := -9; e <= 2; e++ {
		for _, m := range []float64{1, 2, 5} {
			v := m * math.Pow10(e)
			if v <= 100.0000001 {
				s = append(s, v)
			}
		}
	}
	return s
}()

// timebaseToken renders a TIME_DIV value as the guide's token ("500US").
func timebaseToken(v float64) string {
	for _, u := range []struct {
		scale float64
		name  string
	}{{1, "S"}, {1e-3, "MS"}, {1e-6, "US"}, {1e-9, "NS"}} {
		if v >= u.scale*0.999 {
			return strconv.FormatFloat(math.Round(v/u.scale), 'f', 0, 64) + u.name
		}
	}
	return "1NS"
}

// SetTimebase sets the horizontal scale (TIME_DIV), in seconds per
// division. The value snaps to the nearest step of the guide's 1-2-5 list
// (1 ns to 100 s) and is sent as the guide's token ("500US"), the only form
// the guide documents. The scope's reply is read back: it accepts a bad
// value silently, so a mismatch is returned as an error.
func (d *Device) SetTimebase(s float64) error {
	if !(s > 0) || math.IsInf(s, 1) {
		return fmt.Errorf("sds1000xe: timebase %g s/div", s)
	}
	best := timebaseSteps[0]
	for _, v := range timebaseSteps {
		if math.Abs(math.Log(v/s)) < math.Abs(math.Log(best/s)) {
			best = v
		}
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if err := d.command("TDIV " + timebaseToken(best)); err != nil {
		return err
	}
	got, err := d.queryFloat("TDIV?")
	if err != nil {
		return err
	}
	if math.Abs(got/best-1) > 1e-3 {
		return fmt.Errorf("sds1000xe: TDIV %s did not take: scope reads %g s/div", timebaseToken(best), got)
	}
	return nil
}

// Timebase returns the horizontal scale, in seconds per division.
func (d *Device) Timebase() (float64, error) { return d.QueryFloat("TDIV?") }

// SetTriggerDelay sets the horizontal position (TRIG_DELAY), in seconds:
// the time from the trigger to the centre of the screen. The guide asks
// for a "time value with unit", so it is sent with "S".
func (d *Device) SetTriggerDelay(s float64) error {
	return d.Command("TRDL " + num(s) + "S")
}

// TriggerDelay returns the horizontal position, in seconds.
func (d *Device) TriggerDelay() (float64, error) { return d.QueryFloat("TRDL?") }

// SampleRate returns the current sample rate, in samples per second
// (SAMPLE_RATE?).
func (d *Device) SampleRate() (float64, error) { return d.QueryFloat("SARA?") }

// SampleCount returns the number of points the hardware acquires on a
// channel (SAMPLE_NUM?; the X-E answers "7.00E+05pts").
func (d *Device) SampleCount(ch Channel) (int, error) {
	if err := d.checkChannel(ch); err != nil {
		return 0, err
	}
	v, err := d.QueryFloat("SANU? " + string(ch))
	return int(v), err
}

// SetMemorySize sets the maximum memory depth (MEMORY_SIZE): "14K",
// "140K", "1.4M", "14M" with channels interleaved, "7K".."7M" otherwise.
func (d *Device) SetMemorySize(size string) error { return d.Command("MSIZ " + size) }

// MemorySize returns the memory-depth setting as the scope states it.
func (d *Device) MemorySize() (string, error) {
	r, err := d.Query("MSIZ?")
	return trimHeader(r), err
}

// TriggerMode is the sweep mode (TRIG_MODE).
type TriggerMode string

const (
	TrigAuto   TriggerMode = "AUTO"
	TrigNormal TriggerMode = "NORM"
	TrigSingle TriggerMode = "SINGLE"
	TrigStop   TriggerMode = "STOP"
)

// SetTriggerMode sets the sweep mode.
func (d *Device) SetTriggerMode(m TriggerMode) error { return d.Command("TRMD " + string(m)) }

// TriggerMode returns the sweep mode.
func (d *Device) TriggerMode() (TriggerMode, error) {
	r, err := d.Query("TRMD?")
	return TriggerMode(trimHeader(r)), err
}

// Slope is an edge trigger's slope (TRIG_SLOPE).
type Slope string

const (
	Rising  Slope = "POS"
	Falling Slope = "NEG"
	Either  Slope = "WINDOW"
)

// SetEdgeTrigger selects an edge trigger on source ("C1".."C4", "EX",
// "EX5") with the given slope and level in volts (TRIG_SELECT,
// TRIG_SLOPE, TRIG_LEVEL). It also turns trigger holdoff off (HT,OFF).
// LINE is a valid edge source on the scope but takes no slope or level,
// so it is not accepted here; use Command("TRSE EDGE,SR,LINE,HT,OFF").
func (d *Device) SetEdgeTrigger(source string, slope Slope, level float64) error {
	switch source {
	case "C1", "C2", "C3", "C4":
		if err := d.checkChannel(Channel(source)); err != nil {
			return err
		}
	case "EX", "EX5":
	default:
		return fmt.Errorf("sds1000xe: edge trigger source %q (want C1-C4, EX or EX5)", source)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, c := range []string{
		fmt.Sprintf("TRSE EDGE,SR,%s,HT,OFF", source),
		fmt.Sprintf("%s:TRSL %s", source, slope),
		fmt.Sprintf("%s:TRLV %s", source, num(level)),
	} {
		if err := d.command(c); err != nil {
			return err
		}
	}
	return nil
}

// Run starts continuous acquisition in AUTO mode.
func (d *Device) Run() error { return d.SetTriggerMode(TrigAuto) }

// Stop stops acquisition (STOP).
func (d *Device) Stop() error { return d.Command("STOP") }

// Arm arms a single acquisition (ARM_ACQUISITION).
func (d *Device) Arm() error { return d.Command("ARM") }

// Status returns the acquisition status as the scope states it
// (SAMPLE_STATUS?): "Arm", "Ready", "Auto", "Trig'd", "Stop", "Roll".
func (d *Device) Status() (string, error) {
	r, err := d.Query("SAST?")
	return trimHeader(r), err
}

// ErrTriggerTimeout is returned by Capture when no trigger arrives in time.
var ErrTriggerTimeout = errors.New("sds1000xe: no trigger before the timeout")

// Capture takes one triggered acquisition and waits for it, following the
// acquisition status (SAMPLE_STATUS?): after STOP and the arm, the scope
// leaves Stop (Arm, then Ready while it waits for the trigger) and comes
// back to Stop once the acquisition is done. The scope is left stopped,
// holding the captured waveform. It holds the connection for the whole
// sequence. With no trigger before the timeout it sends STOP and returns
// ErrTriggerTimeout; the scope then holds an earlier acquisition, not a
// new one.
//
// INR bit 0 ("new signal acquired") is not used: on an SDS1104X-E
// (firmware 8.3.6.1.37R8, bench 2026-12-12) it is set by the switch into
// Single itself, about 28 ms after arming while the status still reads
// Arm, and the real completion doesn't set it again.
//
// The arm is confirmed with *OPC?, which answers only once the scope has
// processed it (23–63 ms on the bench, 2026-12-13). After that, the first
// Stop is the end of the acquisition, whether or not Arm or Ready was
// seen on the way: a fast acquisition can finish while a status query
// waits for its answer (one blocked 70 ms and then read Stop). An earlier
// version polled without confirming the arm, couldn't tell that Stop from
// the old one, and waited out a 500 ms window instead: it cost half a
// second at every timebase change in a Bode sweep. No probe has seen a
// stale Stop after the arm (about a dozen arms, first read 20–100 ms in).
//
// In case one does, a Stop that comes sooner than a shot could take (the
// part of the record after the trigger, 7 divisions less the trigger delay,
// less a margin) is taken as stale and polling goes on. At fast timebases
// that bound is shorter than the arm itself, so it changes nothing there;
// at slow ones it stops a stale Stop from passing off the previous
// acquisition as this one.
func (d *Device) Capture(timeout time.Duration) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	tdiv, err := d.queryFloat("TDIV?")
	if err != nil {
		return err
	}
	delay, err := d.queryFloat("TRDL?")
	if err != nil {
		return err
	}
	shortest := time.Duration(0.8 * math.Max(0, HorizontalDivisions/2*tdiv-delay) * float64(time.Second))
	if err := d.command("STOP"); err != nil {
		return err
	}
	armed := time.Now()
	if err := d.command("TRMD SINGLE"); err != nil {
		return err
	}
	deadline := armed.Add(timeout)
	for {
		st, err := d.query("SAST?")
		if err != nil {
			return err
		}
		if strings.EqualFold(trimHeader(st), "Stop") && time.Since(armed) >= shortest {
			return nil
		}
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(capturePoll) // Arm, Ready or Trig'd: the single shot is under way
	}
	if err := d.command("STOP"); err != nil {
		return err
	}
	return ErrTriggerTimeout
}

// capturePoll is how often Capture asks for the status. Shorter means less
// time wasted after the acquisition ends; a query takes ~1.4 ms on the
// bench, so 5 ms keeps the scope mostly idle.
const capturePoll = 5 * time.Millisecond

// --- Measurement ---

// Measure returns one automatic measurement on a channel
// (PARAMETER_VALUE?): "PKPK", "MAX", "MIN", "AMPL", "TOP", "BASE",
// "CMEAN", "MEAN", "RMS", "CRMS", "OVSN", "FPRE", "OVSP", "RPRE", "PER",
// "FREQ", "PWID", "NWID", "RISE", "FALL", "WID", "DUTY", "NDUTY".
// It returns ErrNoMeasurement when the scope reports "****". ALL, CUSTn
// and STATn return several values and are refused; use Query for them.
func (d *Device) Measure(ch Channel, parameter string) (float64, error) {
	if err := d.checkChannel(ch); err != nil {
		return 0, err
	}
	p := strings.ToUpper(parameter)
	if !measureParams[p] {
		return 0, fmt.Errorf("sds1000xe: %q is not a single-value measurement", parameter)
	}
	return d.QueryFloat(fmt.Sprintf("%s:PAVA? %s", ch, p))
}

var measureParams = map[string]bool{
	"PKPK": true, "MAX": true, "MIN": true, "AMPL": true, "TOP": true, "BASE": true,
	"CMEAN": true, "MEAN": true, "RMS": true, "CRMS": true, "OVSN": true, "FPRE": true,
	"OVSP": true, "RPRE": true, "PER": true, "FREQ": true, "PWID": true, "NWID": true,
	"RISE": true, "FALL": true, "WID": true, "DUTY": true, "NDUTY": true,
}

func onOff(b bool) string {
	if b {
		return "ON"
	}
	return "OFF"
}

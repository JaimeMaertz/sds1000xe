package sds1000xe

import (
	"bufio"
	"fmt"
	"io"
	"strconv"
)

// HorizontalDivisions is the number of horizontal grid divisions on the
// SDS1000X-E screen, used to place the first sample in time.
const HorizontalDivisions = 14

// CodesPerDiv is the number of ADC codes per vertical division.
const CodesPerDiv = 25

// Waveform is one channel's captured data with the settings that scale it.
type Waveform struct {
	Channel      Channel
	Codes        []int8    // raw ADC codes, as the scope sent them
	Volts        []float64 // Codes scaled to volts
	T0           float64   // time of the first sample relative to the trigger, s
	Dt           float64   // sample interval, s
	VoltsPerDiv  float64
	Offset       float64
	Timebase     float64
	TriggerDelay float64
	SampleRate   float64
}

// Time returns the time of sample i relative to the trigger point.
func (w *Waveform) Time(i int) float64 { return w.T0 + float64(i)*w.Dt }

// WriteCSV writes "time,volts" rows with a header line.
func (w *Waveform) WriteCSV(out io.Writer) error {
	bw := bufio.NewWriter(out)
	fmt.Fprintf(bw, "time_s,%s_V\n", w.Channel)
	for i, v := range w.Volts {
		bw.WriteString(strconv.FormatFloat(w.Time(i), 'g', 9, 64))
		bw.WriteByte(',')
		bw.WriteString(strconv.FormatFloat(v, 'g', 6, 64))
		bw.WriteByte('\n')
	}
	return bw.Flush()
}

// Waveform downloads a channel's whole acquisition memory (C1:WF? DAT2
// after WFSU SP,0,NP,0,FP,0) and scales it. Stop the scope first (Capture
// or Stop) so the data and the settings read alongside it agree.
func (d *Device) Waveform(ch Channel) (*Waveform, error) {
	return d.WaveformPoints(ch, 0, 0)
}

// WaveformPoints downloads part of a channel's acquisition: every
// sparse-th point (0 or 1 for all), at most n points (0 for all). The
// sample interval is scaled by sparse so Time stays correct.
func (d *Device) WaveformPoints(ch Channel, sparse, n int) (*Waveform, error) {
	if err := d.checkChannel(ch); err != nil {
		return nil, err
	}
	// Hold the connection for the whole sequence, so the settings read
	// here are the ones that scale the data transferred below.
	d.mu.Lock()
	defer d.mu.Unlock()
	w := &Waveform{Channel: ch}
	var err error
	for _, q := range []struct {
		dst *float64
		cmd string
	}{
		{&w.VoltsPerDiv, string(ch) + ":VDIV?"},
		{&w.Offset, string(ch) + ":OFST?"},
		{&w.Timebase, "TDIV?"},
		{&w.TriggerDelay, "TRDL?"},
		{&w.SampleRate, "SARA?"},
	} {
		if *q.dst, err = d.queryFloat(q.cmd); err != nil {
			return nil, err
		}
	}
	if sparse < 1 {
		sparse = 1
	}
	if setup := fmt.Sprintf("WFSU SP,%d,NP,%d,FP,0", sparse, n); setup != d.wfsu {
		if err := d.command(setup); err != nil {
			return nil, err
		}
		d.wfsu = setup
	}
	raw, err := d.queryBinary(string(ch) + ":WF? DAT2")
	if err != nil {
		return nil, err
	}
	w.Codes = make([]int8, len(raw))
	for i, b := range raw {
		w.Codes[i] = int8(b)
	}
	w.Volts = ScaleCodes(w.Codes, w.VoltsPerDiv, w.Offset)
	w.Dt = float64(sparse) / w.SampleRate
	w.T0 = FirstSampleTime(w.Timebase, w.TriggerDelay)
	return w, nil
}

// ScaleCodes converts ADC codes to volts: code × (vdiv / 25) − offset
// (Programming Guide, WAVEFORM example, step 2).
//
// Codes are read as two's complement (0xFC is −4). The guide says "minus
// 255" twice (0xFC is −3; in the MATH example 0xFF is 0), but that maps
// both 0x00 and 0xFF to zero and 0x80 to −127, which no ADC does; a noisy
// trace at 0 V would show a doubled bin at zero. siglent-sds-mcp also
// reads int8. A known DC level on the bench confirms it.
func ScaleCodes(codes []int8, vdiv, offset float64) []float64 {
	v := make([]float64, len(codes))
	k := vdiv / CodesPerDiv
	for i, c := range codes {
		v[i] = float64(c)*k - offset
	}
	return v
}

// FirstSampleTime is the time of the first sample relative to the trigger:
// −(timebase × 14 / 2) − delay. The guide's example (step 3) has no delay
// term because its delay is 0. siglent-sds-mcp subtracts TRDL, a fix its
// changelog records as tested on an SDS1202X-E, and an SDS1104X-E agrees:
// with a 300 µs delay the triggering edge landed at t = 5 µs.
func FirstSampleTime(timebase, delay float64) float64 {
	return -timebase*HorizontalDivisions/2 - delay
}

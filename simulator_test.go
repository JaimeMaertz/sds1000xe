package sds1000xe

import (
	"os"
	"testing"
)

// TestAgainstMCPSimulator runs the library against siglent-sds-mcp's scope
// simulator, which another author wrote from the same Programming Guide.
// It checks what that simulator models: *OPC? pacing, set/query round
// trips, measurement replies, and the raw-BMP SCDP framing leaving the
// stream in step. It does not model WF? DAT2. Skipped unless SDS_SIM_ADDR
// is set; how to start the simulator: testdata/sim-launch.mjs.
func TestAgainstMCPSimulator(t *testing.T) {
	addr := os.Getenv("SDS_SIM_ADDR")
	if addr == "" {
		t.Skip("SDS_SIM_ADDR not set")
	}
	d, err := Open(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()

	if id := d.Identity(); id.Model != "SDS1104X-E" || id.Firmware == "" {
		t.Fatalf("identity %+v", id)
	}
	if n := d.Channels(); n != 4 {
		t.Fatalf("channels %d", n)
	}
	if err := d.checkChannel("C5"); err == nil {
		t.Fatal("C5 accepted on a 4-channel scope")
	}

	if err := d.SetVoltsPerDiv(C1, 0.05); err != nil {
		t.Fatal(err)
	}
	if v, err := d.VoltsPerDiv(C1); err != nil || !near(v, 0.05) {
		t.Fatalf("VDIV round trip: %v %v", v, err)
	}
	if err := d.SetCoupling(C1, AC1M); err != nil {
		t.Fatal(err)
	}
	if c, err := d.Coupling(C1); err != nil || c != AC1M {
		t.Fatalf("coupling round trip: %q %v", c, err)
	}
	if err := d.SetTriggerMode(TrigNormal); err != nil {
		t.Fatal(err)
	}
	if m, err := d.TriggerMode(); err != nil || m != TrigNormal {
		t.Fatalf("trigger mode round trip: %q %v", m, err)
	}
	if err := d.SetEdgeTrigger("C1", Falling, 1.5); err != nil {
		t.Fatal(err)
	}
	if v, err := d.Measure(C1, "freq"); err != nil || !near(v, 1000) {
		t.Fatalf("measure: %v %v", v, err)
	}

	raw, err := d.ScreenshotBMP()
	if err != nil || len(raw) != 64 || string(raw[:2]) != "BM" {
		t.Fatalf("SCDP: %d bytes, %v", len(raw), err)
	}
	// After a binary reply, the next query must get its own answer, not a
	// leftover newline.
	if v, err := d.Timebase(); err != nil || !near(v, 1e-3) {
		t.Fatalf("query after SCDP: %v %v", v, err)
	}
}

package sds1000xe

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Key is a front-panel key or knob, as the scope's own web page (the
// virtual panel beside its noVNC view) presses them: it sends the
// undocumented command "$$SY_FP <key>,<value>". Found 2026-12-12 in
// /Instrument/novnc/vnc_auto.php on an SDS1104X-E (firmware 8.3.6.1.37R8);
// it isn't in the Programming Guide, so other firmware may differ.
type Key int

// Keys. For a knob, PressKey's value is the turn: -1/+1 is one detent
// either way (the page's coarse buttons send ±10 or ±100) and 0 presses it.
const (
	KeyMenuOnOff  Key = 0
	KeyF1         Key = 1 // the six softkeys beside the menu, top to bottom
	KeyF2         Key = 2
	KeyF3         Key = 3
	KeyF4         Key = 4
	KeyF5         Key = 5
	KeyF6         Key = 6
	KeyHorizontal Key = 7 // horizontal scale knob
	KeyHPosition  Key = 10
	KeyAutoSetup  Key = 11
	KeyRunStop    Key = 12
	KeyDefault    Key = 13
	KeyAdjust     Key = 15 // the universal "adjust" knob
	KeyLevel      Key = 16 // trigger level knob
	KeyTrigAuto   Key = 17
	KeyTrigSetup  Key = 18
	KeyTrigNormal Key = 19
	KeyTrigSingle Key = 20
	KeyCursors    Key = 22
	KeyDisplay    Key = 23
	KeyUtility    Key = 24
	KeyPrint      Key = 25
	KeyMeasure    Key = 26
	KeyAcquire    Key = 27
	KeySaveRecall Key = 28
	KeyDecode     Key = 29
	KeyDigital    Key = 30
	KeyMath       Key = 31
	KeyRef        Key = 32
	KeyVertical   Key = 35 // vertical scale knob
	KeyCH1        Key = 39
	KeyCH2        Key = 40
	KeyCH3        Key = 41
	KeyCH4        Key = 42
	KeyVPosition  Key = 43
	KeyClear      Key = 47 // Clear Sweeps
	KeyHistory    Key = 48
	KeyRoll       Key = 49
	KeySearch     Key = 50
	KeyNavigate   Key = 51
	KeyNavLeft    Key = 52
	KeyNavStop    Key = 53
	KeyNavRight   Key = 54
)

// keyNames maps the names PressKeys accepts.
var keyNames = map[string]Key{
	"menu": KeyMenuOnOff, "f1": KeyF1, "f2": KeyF2, "f3": KeyF3, "f4": KeyF4, "f5": KeyF5, "f6": KeyF6,
	"horizontal": KeyHorizontal, "hpos": KeyHPosition, "autosetup": KeyAutoSetup, "runstop": KeyRunStop,
	"default": KeyDefault, "adjust": KeyAdjust, "level": KeyLevel, "auto": KeyTrigAuto, "trigsetup": KeyTrigSetup,
	"normal": KeyTrigNormal, "single": KeyTrigSingle, "cursors": KeyCursors, "display": KeyDisplay,
	"utility": KeyUtility, "print": KeyPrint, "measure": KeyMeasure, "acquire": KeyAcquire,
	"saverecall": KeySaveRecall, "decode": KeyDecode, "digital": KeyDigital, "math": KeyMath, "ref": KeyRef,
	"vertical": KeyVertical, "ch1": KeyCH1, "ch2": KeyCH2, "ch3": KeyCH3, "ch4": KeyCH4, "vpos": KeyVPosition,
	"clear": KeyClear, "history": KeyHistory, "roll": KeyRoll, "search": KeySearch,
	"navigate": KeyNavigate, "navleft": KeyNavLeft, "navstop": KeyNavStop, "navright": KeyNavRight,
}

// PressKey presses a front-panel key (value 1), or turns (±n) or presses
// (0) a knob, then waits for the screen to follow.
//
// Turns larger than maxTurn are sent in pieces: the scope took only 16 of a
// 10000-step turn (2026-12-13), while turns of 100–500 were taken whole.
func (d *Device) PressKey(k Key, value int) error {
	if k == KeyDefault { // like *RST: the waveform setup may be reset
		d.mu.Lock()
		d.wfsu = ""
		d.mu.Unlock()
	}
	for {
		step := max(-maxTurn, min(maxTurn, value))
		if err := d.Command(fmt.Sprintf("$$SY_FP %d,%d", k, step)); err != nil {
			return err
		}
		time.Sleep(300 * time.Millisecond)
		value -= step
		if value == 0 { // presses (1, 0, -1) and turns up to maxTurn go in one command
			return nil
		}
	}
}

const maxTurn = 100

// PressKeys presses a sequence written as names: "utility f6 f4" presses
// Utility, then the sixth and fourth softkeys. A knob name takes a turn
// or press after a colon: "adjust:+1", "adjust:-3", "adjust:0" (press); a
// knob name alone turns it one step clockwise.
func (d *Device) PressKeys(seq string) error {
	for _, tok := range strings.Fields(seq) {
		name, arg, hasArg := strings.Cut(strings.ToLower(tok), ":")
		k, ok := keyNames[name]
		if !ok {
			return fmt.Errorf("sds1000xe: unknown key %q", name)
		}
		v := 1
		if k >= KeyTrigAuto && k <= KeyTrigSingle {
			v = -1 // the scope's own page presses the trigger-mode keys with -1
		}
		if hasArg {
			n, err := strconv.Atoi(arg)
			if err != nil {
				return fmt.Errorf("sds1000xe: key %q: bad value %q", name, arg)
			}
			v = n
		}
		if err := d.PressKey(k, v); err != nil {
			return err
		}
	}
	return nil
}

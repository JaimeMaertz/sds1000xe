# sds1000xe

A Go library for **Siglent SDS1000X-E** oscilloscopes (SDS1104X-E, SDS1204X-E, SDS1202X-E, ...) over the scope's raw SCPI socket, TCP port 5025. Pure Go, no VISA, any platform.

Command mnemonics, reply formats and the waveform scaling formulas follow Siglent's *Digital Oscilloscopes Programming Guide* (PG01-E02C).

## Install

```
go get github.com/JaimeMaertz/sds1000xe                  # the library
go install github.com/JaimeMaertz/sds1000xe/cmd/sdsctl@latest   # the bench CLI
```

Go 1.22 or later. No cgo and no dependencies outside the standard library.

## Usage

```go
d, err := sds1000xe.Open("192.168.1.50")   // port 5025 by default
if err != nil { log.Fatal(err) }
defer d.Close()

fmt.Println(d.Identity())                  // Siglent Technologies SDS1104X-E (serial ..., firmware ...)

d.SetVoltsPerDiv(sds1000xe.C1, 0.5)
d.SetCoupling(sds1000xe.C1, sds1000xe.DC1M)
d.SetTimebase(1e-3)
d.SetEdgeTrigger("C1", sds1000xe.Rising, 0.2)

if err := d.Capture(5 * time.Second); err != nil { log.Fatal(err) } // one triggered acquisition
w, _ := d.Waveform(sds1000xe.C1)           // volts and times
f, _ := d.Measure(sds1000xe.C1, "FREQ")

img, _ := d.Screenshot()
sds1000xe.SavePNG("screen.png", img)
```

Anything not wrapped: `d.Command("...")` (paced by `*OPC?`), `d.Query("...")`, `d.QueryFloat("...")`, `d.QueryBinary("...")`.

## sdsctl

A small bench CLI in `cmd/sdsctl`:

```
sdsctl -addr 192.168.1.50 idn
sdsctl shot screen.png                 # address from $SIGLENT_IP
sdsctl wave C1 c1.csv single           # trigger once, then save time,volts
sdsctl wave C1 c1.csv points 100000
sdsctl measure C1 FREQ
sdsctl query "C1:VDIV?"
sdsctl cmd "TDIV 1MS"
sdsctl keys "utility f6 f4" screen.png # press front-panel keys, then save the screen
sdsctl bodelist bode.csv               # Bode Plot II's data list, as point,freq_hz,gain_db,phase_deg
sdsctl relay                           # hold one connection; serve local programs from 127.0.0.1:5025
sdsctl relay 127.0.0.1,172.24.80.1     # also serve WSL (its host address); all share the one connection
```

Key names for `keys`: `menu`, `f1`–`f6` (the softkeys, top to bottom), `utility`, `display`, `measure`, `acquire`, `cursors`, `saverecall`, `math`, `ref`, `decode`, `digital`, `ch1`–`ch4`, `auto`, `normal`, `single`, `trigsetup`, `runstop`, `autosetup`, `default`, `clear`, `history`, `roll`, `search`, `navigate`, `navleft`, `navstop`, `navright`, `print`, and the knobs `adjust`, `level`, `horizontal`, `hpos`, `vertical`, `vpos`. A knob takes a turn or a press after a colon: `adjust:+3`, `adjust:-1`, `adjust:0` (press).

## Front-panel keys and the Bode data list

The scope's web page has a virtual front panel. It works by sending an undocumented command, `$$SY_FP <key>,<value>`, and that works over the SCPI connection too. `PressKey`/`PressKeys` use it, which reaches menus no SCPI command does, such as Bode Plot II. A knob turn of ±n is sent in pieces of at most 100, because the scope took only 16 steps of one 10000-step turn.

Bode Plot II has no SCPI either, and Data → Save writes only to a USB stick. `BodeList` reads Data → List instead: it pages through the table with the knob and reads each screenshot. The table's font is a bitmap font with no anti-aliasing, so each character is matched pixel for pixel, and an unknown one stops the read with its bitmap rather than being guessed. Open Bode Plot II → Data → List On first. Precision is the table's: 4 significant figures for frequency, 3 for gain and phase. Reading 81 points takes about 5 s. The layout was taken from firmware 8.3.6.1.37R8 at 800×480; tested on 81 points (10 Hz–100 kHz) against the sweep's own frequencies. Characters not seen yet (an `n` or `M` suffix) will need adding to the table the first time they appear.

## Notes

- **One client at a time.** The scope serves a single client on port 5025; a second can connect but gets no replies (`Open` returns `ErrNoReply`). Close the other program first.
- **The scope runs out of connections.** On an SDS1104X-E (firmware 8.3.6.1.37R8) every connection it has served stays open on its side, however the client closes it (a normal close or a TCP reset), and after roughly 60 since power-on port 5025 stops answering until the scope is power-cycled. A program that opens one `Device` and keeps it is fine; many short runs (a script calling `sdsctl` per measurement) use the budget up. For those, run `sdsctl relay` once: it holds one connection to the scope and serves programs on `127.0.0.1:5025` one at a time (later ones wait their turn), clearing anything the previous program left unread. Point the programs at `127.0.0.1` instead of the scope. Give several comma-separated listen addresses to serve more than one network (for example 127.0.0.1 for Windows programs and the host address WSL reaches); every client still takes its turn on the same scope connection.
- **Pacing.** Every command is followed by `*OPC?`, sent as a separate write 20 ms later. In one packet, the scope mis-parses the command's number (siglent-sds-mcp found `TDIV 50US` becoming 1 ns). `*OPC?` answering `1` means the stream is in step, not that the setting took, because the scope accepts bad commands silently. `SetTimebase` reads its value back and reports a mismatch.
- **Out of step means dropped.** After a timeout, a malformed binary block or an unexpected `*OPC?` reply, the connection is closed and every later call returns an `*OutOfStepError`. Reopen to continue. A late reply is never read as the answer to the next query.
- **Replies.** `Open` discards the welcome banner, then sends `CHDR OFF`, so replies are bare values. The parser still tolerates headers, units and SI prefixes (`C1:VDIV 5.00E-01V`, `1.00GSa/s`, `7.00E+05pts`). `Measure` takes single-value parameters only; use `Query` for `PAVA? ALL`.
- **Binary replies** come in two framings: an IEEE block (`#9000001234...`, used by `WF?`) and a bare BMP (`SCDP`). Empty lines are skipped when reading replies, so a terminator newline that arrives late does no harm.
- **Capture** stops the scope, arms Single and confirms the arm with `*OPC?`, then polls the acquisition status every 5 ms until it reads Stop. A fast acquisition can be over before any status query sees Arm, so the first Stop after the confirmed arm counts as done, unless it comes sooner than a shot could take (the record after the trigger), which would be a stale status. With no trigger before the timeout it stops the scope and returns `ErrTriggerTimeout`. It doesn't use INR bit 0. On an SDS1104X-E that bit is set by the arm itself, before any acquisition, and the real completion doesn't set it again.
- **Waveform setup** (`WFSU`) is sent only when it changes, which saves ~20 ms per transfer. If you send your own with `Command`, the next `Waveform` sends its setup again.
- **Concurrency.** Calls are serialized. `Capture`, `Waveform`, `WaveformPoints`, `SetTimebase` and `SetEdgeTrigger` hold the connection for their whole sequence. `PressKey`, `PressKeys` and `BodeList` are many calls in a row and aren't atomic: don't drive the scope from another goroutine while they run. Set `Timeout` and `BinaryTimeout` before sharing a Device between goroutines.
- **`Command` refuses queries** (anything with a `?`): a query's reply would be read as the `*OPC?` answer. Use `Query`.
- **An unlocked SDS1104X-E** reports itself as an SDS1204X-E. That's fine; `Channels()` reads 4 either way.

## Tested on hardware

Run on an SDS1104X-E (reports SDS1204X-E, firmware 8.3.6.1.37R8) on 2026-12-12, with an HP 33120A as the signal source:

- **Connection and pacing:** the banner is discarded, and `TDIV 50US` sets and reads back exactly.
- **Screenshots** decode (800×480) and match the screen.
- **Code scaling is two's complement**, not the guide's "minus 255". With every sample a negative code, the int8 decode matched the scope's own MEAN to 0.1 mV; "minus 255" was one code (20 mV) off.
- **The trigger-delay sign is right:** with a 300 µs delay the triggering edge is at t = 5 µs on the waveform's time axis.
- **`Capture`** waits for the real completion. The INR behaviour described above was found here.
- **Other answers:** `*OPC?` after arming answers once the arm is processed (23–63 ms), and bare `PAVA?` measurements work without installing them first.
- **`sdsctl relay`** (2026-12-14): directly, the scope stopped answering after ~58 connections since power-on, with normal and reset closes alike; through the relay, 100 connections, a frequency-response sweep, a screenshot and queries all ran over one connection to the scope. The siglent-sds MCP server, running in WSL, works through it too.

## Known limitations

- **`SetEdgeTrigger`** turns holdoff off.
- Tested on one scope and firmware. Other SDS1000X-E firmware may differ, the INR behaviour especially.
- **`PressKey` and `BodeList` rest on undocumented behaviour**: the `$$SY_FP` command and the list's on-screen layout (800×480, firmware 8.3.6.1.37R8). A different firmware may move the table or change the font; `BodeList` then stops with an error rather than misreading.
- The API may still change before v1.

## Tests

`go test ./...` needs no scope. It covers:

- the parsers, against the guide's worked examples;
- the library against a fault-injecting fake scope (`fault_test.go`). The fake sends a banner, delays a binary block's newline, never answers one query, leaves INR bit 0 set as the real scope does, and records each TCP read so a coalesced `*OPC?` shows;
- `BodeList`'s reader, on real screenshots of an 81-point list (`testdata/bodelist/`).

`TestAgainstMCPSimulator` runs the library against [siglent-sds-mcp](https://github.com/MagnusJohansson/siglent-sds-mcp)'s scope simulator, an independent implementation. It is skipped unless `SDS_SIM_ADDR` is set; `testdata/sim-launch.mjs` says how to start the simulator.

## License

MIT

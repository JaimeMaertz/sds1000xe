package main

import (
	"bufio"
	"fmt"
	"net"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/JaimeMaertz/sds1000xe"
)

// fakeScope answers like the scope: a banner on connect, "1" to *OPC?,
// *IDN? with a serial that counts replies (so a stale reply shows), and
// BIG? with 2 MB sent in slices. It counts the connections it accepts.
type fakeScope struct {
	ln      net.Listener
	accepts atomic.Int32
	idns    atomic.Int32
	mu      sync.Mutex
	conns   []net.Conn
}

func newFakeScope(t *testing.T) *fakeScope {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	f := &fakeScope{ln: ln}
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			f.accepts.Add(1)
			f.mu.Lock()
			f.conns = append(f.conns, c)
			f.mu.Unlock()
			go f.serve(c)
		}
	}()
	t.Cleanup(func() { ln.Close(); f.dropAll() })
	return f
}

func (f *fakeScope) serve(c net.Conn) {
	defer c.Close()
	fmt.Fprint(c, "Welcome to the fake scope\n")
	r := bufio.NewReader(c)
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		switch strings.TrimSpace(line) {
		case "*OPC?":
			fmt.Fprint(c, "1\n")
		case "*IDN?":
			n := f.idns.Add(1)
			fmt.Fprintf(c, "Siglent Technologies,SDS1204X-E,SER%d,8.3.6.1.37R8\n", n)
		case "SLOW?": // a reply that comes after the relay's quiet gap
			time.Sleep(time.Second)
			fmt.Fprint(c, "late\n")
		case "BIG?":
			chunk := make([]byte, 64<<10)
			for i := 0; i < 32; i++ {
				if _, err := c.Write(chunk); err != nil {
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
			fmt.Fprint(c, "\n")
		}
	}
}

func (f *fakeScope) dropAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.conns {
		c.Close()
	}
	f.conns = nil
}

func startRelay(t *testing.T, scope string) string {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	r := newRelay(scope)
	r.logf = t.Logf
	stopped := make(chan struct{})
	go func() { r.serve(ln); close(stopped) }()
	t.Cleanup(func() { ln.Close(); <-stopped }) // no logging after the test
	return ln.Addr().String()
}

func openID(t *testing.T, addr string) string {
	t.Helper()
	d, err := sds1000xe.Open(addr)
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	return d.Identity().Serial
}

func TestRelayUsesOneScopeConnection(t *testing.T) {
	f := newFakeScope(t)
	addr := startRelay(t, f.ln.Addr().String())
	for i := 1; i <= 10; i++ {
		if got, want := openID(t, addr), fmt.Sprintf("SER%d", i); got != want {
			t.Fatalf("client %d: serial %q, want %q", i, got, want)
		}
	}
	if n := f.accepts.Load(); n != 1 {
		t.Fatalf("the scope saw %d connections, want 1", n)
	}
}

// A client that asks and leaves without reading must not hand its reply
// to the next client.
func TestRelayDrainsUnreadReplies(t *testing.T) {
	f := newFakeScope(t)
	addr := startRelay(t, f.ln.Addr().String())
	openID(t, addr) // SER1
	for _, q := range []string{"*IDN?\n", "BIG?\n"} {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprint(c, q)
		time.Sleep(50 * time.Millisecond) // let it reach the scope
		c.Close()
	}
	// SER2 went to the client that left; Open must get SER3, not SER2 or
	// a slice of BIG?'s 2 MB.
	if got := openID(t, addr); got != "SER3" {
		t.Fatalf("serial %q after unread replies, want SER3", got)
	}
	if n := f.accepts.Load(); n != 1 {
		t.Fatalf("the scope saw %d connections, want 1", n)
	}
}

// If the scope connection drops, the next client gets a fresh one.
func TestRelayReconnectsAfterScopeDrop(t *testing.T) {
	f := newFakeScope(t)
	addr := startRelay(t, f.ln.Addr().String())
	openID(t, addr)
	time.Sleep(2 * quietGap) // the relay is idle, its drain long done
	f.dropAll()
	time.Sleep(50 * time.Millisecond)
	// The relay finds out on this client's drain and must still serve it
	// (the scope was power-cycled under an idle relay on the bench, 2026-12-14).
	if got := openID(t, addr); !strings.HasPrefix(got, "SER") {
		t.Fatalf("no identity after reconnect: %q", got)
	}
	if n := f.accepts.Load(); n != 2 {
		t.Fatalf("the scope saw %d connections, want 2", n)
	}
}

// A second client waits for the first instead of opening a second
// connection to the scope.
func TestRelayQueuesClients(t *testing.T) {
	f := newFakeScope(t)
	addr := startRelay(t, f.ln.Addr().String())
	first, err := sds1000xe.Open(addr)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	go func() { got <- openID(t, addr) }()
	time.Sleep(300 * time.Millisecond)
	select {
	case s := <-got:
		t.Fatalf("second client was served while the first held the scope: %q", s)
	default:
	}
	first.Close()
	select {
	case s := <-got:
		if s != "SER2" {
			t.Fatalf("second client: %q, want SER2", s)
		}
	case <-time.After(4 * time.Second):
		t.Fatal("second client never served")
	}
	if n := f.accepts.Load(); n != 1 {
		t.Fatalf("the scope saw %d connections, want 1", n)
	}
}

// A reply that arrives after the last client's drain (the scope was busy
// longer than the quiet gap) must not reach a raw client that doesn't
// drain for itself, as sds1000xe.Open does.
func TestRelayDrainsLateReplies(t *testing.T) {
	f := newFakeScope(t)
	addr := startRelay(t, f.ln.Addr().String())
	openID(t, addr) // SER1
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Fprint(c, "SLOW?\n")
	time.Sleep(50 * time.Millisecond)
	c.Close()
	time.Sleep(1500 * time.Millisecond) // "late" is now waiting at the relay

	raw, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	fmt.Fprint(raw, "*IDN?\n")
	raw.SetReadDeadline(time.Now().Add(3 * time.Second))
	line, err := bufio.NewReader(raw).ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(line, "SER2") {
		t.Fatalf("raw client read %q, want the SER2 identity", line)
	}
}

// Two listeners (Windows programs and WSL, say) share the one scope
// connection and still take turns.
func TestRelayTwoListenersShareOneConnection(t *testing.T) {
	f := newFakeScope(t)
	var lns []net.Listener
	for i := 0; i < 2; i++ {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		lns = append(lns, ln)
	}
	r := newRelay(f.ln.Addr().String())
	r.logf = t.Logf
	stopped := make(chan struct{})
	go func() { r.serve(lns...); close(stopped) }()
	t.Cleanup(func() { lns[0].Close(); lns[1].Close(); <-stopped })

	held, err := sds1000xe.Open(lns[0].Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 1)
	go func() { got <- openID(t, lns[1].Addr().String()) }()
	time.Sleep(300 * time.Millisecond)
	select {
	case s := <-got:
		t.Fatalf("the second listener's client was served while the first held the scope: %q", s)
	default:
	}
	held.Close()
	if s := <-got; s != "SER2" {
		t.Fatalf("second client: %q, want SER2", s)
	}
	if n := f.accepts.Load(); n != 1 {
		t.Fatalf("the scope saw %d connections, want 1", n)
	}
}

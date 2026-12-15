package main

import (
	"errors"
	"log"
	"net"
	"os"
	"strings"
	"time"
)

// The scope keeps every TCP connection it has served: it never closes its
// side, a reset doesn't free it either, and after roughly 60 connections
// since power-on port 5025 stops answering until a power cycle (measured
// 2026-12-14). The relay holds one connection to the scope and lets local
// programs take turns on it, so a bench session costs the scope one slot
// however many sdsctl or bodesweep runs it takes.

const (
	quietGap  = 300 * time.Millisecond // drain until the scope is this quiet
	drainMax  = 90 * time.Second       // longer than any waveform or screenshot
	bannerGap = 200 * time.Millisecond // as Open waits for the banner
)

type relay struct {
	scopeAddr string
	dial      func(addr string) (net.Conn, error)
	logf      func(format string, args ...any)

	up net.Conn // the one connection to the scope, nil until needed
}

func newRelay(scopeAddr string) *relay {
	return &relay{
		scopeAddr: scopeAddr,
		dial: func(a string) (net.Conn, error) {
			c, err := net.DialTimeout("tcp", a, 5*time.Second)
			if tc, ok := c.(*net.TCPConn); ok {
				tc.SetNoDelay(true)
				tc.SetKeepAlive(true) // notice a scope that went away while idle
			}
			return c, err
		},
		logf: log.New(os.Stderr, "relay: ", log.LstdFlags).Printf,
	}
}

// serve takes clients from every listener one at a time, roughly in the
// order they connect (one listener for Windows programs on 127.0.0.1 and
// one on the address WSL reaches, say). Later clients wait; their own
// timeouts still run. It returns when every listener is closed.
func (r *relay) serve(lns ...net.Listener) error {
	defer r.closeUp()
	conns := make(chan net.Conn)
	errs := make(chan error, len(lns))
	for _, ln := range lns {
		go func(ln net.Listener) {
			for {
				c, err := ln.Accept()
				if err != nil {
					if errors.Is(err, net.ErrClosed) {
						err = nil
					}
					errs <- err
					return
				}
				conns <- c
			}
		}(ln)
	}
	open := len(lns)
	var first error
	for open > 0 {
		select {
		case c := <-conns:
			r.handle(c)
		case err := <-errs:
			open--
			if err != nil && first == nil {
				first = err
				for _, ln := range lns { // one listener failing stops the relay
					ln.Close()
				}
			}
		}
	}
	return first
}

func (r *relay) handle(c net.Conn) {
	defer c.Close()
	if tc, ok := c.(*net.TCPConn); ok {
		tc.SetNoDelay(true)
	}
	// The scope may have been power-cycled since the last client (on the
	// bench, 2026-12-14, the first packet then drew a reset); the drain
	// finds that out, so reconnect once and still serve this client.
	for attempt := 0; ; attempt++ {
		if r.up == nil {
			up, err := r.dial(r.scopeAddr)
			if err != nil {
				r.logf("connecting to the scope at %s: %v", r.scopeAddr, err)
				return // the client sees its connection close
			}
			r.up = up
			r.logf("connected to the scope at %s (the one connection this relay will use)", r.scopeAddr)
			time.Sleep(bannerGap)
		}
		// Whatever the last client left unread (or the banner) must not
		// reach this one: Open would take it as a reply.
		err := r.drain()
		if err == nil {
			break
		}
		r.lost(err)
		if attempt == 1 {
			return
		}
	}
	r.logf("client %s", c.RemoteAddr())

	// Scope → client until the client is done; client → scope here.
	// done carries the scope-side read error; a failed write to the client
	// (it left mid-reply) just stops forwarding, and the drain below eats
	// the rest.
	done := make(chan error, 1)
	go func() {
		buf := make([]byte, 64<<10)
		forward := true
		for {
			n, err := r.up.Read(buf)
			if n > 0 && forward {
				if _, werr := c.Write(buf[:n]); werr != nil {
					forward = false
				}
			}
			if err != nil {
				done <- err
				return
			}
		}
	}()
	// Client → scope until the client closes (any read error: it's gone).
	buf := make([]byte, 4096)
	for {
		n, rerr := c.Read(buf)
		if n > 0 {
			if _, werr := r.up.Write(buf[:n]); werr != nil {
				r.up.SetReadDeadline(time.Now()) // end the other copy
				<-done
				r.lost(werr)
				return
			}
		}
		if rerr != nil {
			break
		}
	}
	// Stop the scope → client copy without closing the scope connection.
	// It ends on a read timeout (ours), a write error (the client is
	// gone: fine), or EOF/a read error from the scope (the scope is gone).
	r.up.SetReadDeadline(time.Now())
	uerr := <-done
	r.up.SetReadDeadline(time.Time{})
	if !isTimeout(uerr) { // EOF or a read error: the scope side is gone
		r.lost(uerr)
		return
	}
	// Leave the scope's output empty for the next client (a transfer the
	// client walked away from may still be arriving).
	if err := r.drain(); err != nil {
		r.lost(err)
	}
	r.logf("client %s done", c.RemoteAddr())
}

// drain reads and drops what the scope sends until it has been quiet for
// quietGap. An error means the scope connection is no longer usable.
func (r *relay) drain() error {
	buf := make([]byte, 64<<10)
	end := time.Now().Add(drainMax)
	for time.Now().Before(end) {
		r.up.SetReadDeadline(time.Now().Add(quietGap))
		_, err := r.up.Read(buf)
		if err != nil {
			r.up.SetReadDeadline(time.Time{})
			if isTimeout(err) {
				return nil
			}
			return err
		}
	}
	r.up.SetReadDeadline(time.Time{})
	return errors.New("the scope kept sending for 90 s")
}

// lost drops a scope connection that failed; the next client reconnects.
func (r *relay) lost(err error) {
	r.logf("lost the scope connection: %v (the next client reconnects)", err)
	r.closeUp()
}

func (r *relay) closeUp() {
	if r.up != nil {
		r.up.Close()
		r.up = nil
	}
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.As(err, &ne) && ne.Timeout()
}

// runRelay serves the scope on each comma-separated listen address.
func runRelay(scope, listen string) error {
	if _, _, err := net.SplitHostPort(scope); err != nil {
		scope = net.JoinHostPort(scope, "5025")
	}
	var lns []net.Listener
	var names []string
	for _, a := range strings.Split(listen, ",") {
		a = strings.TrimSpace(a)
		if a == "" {
			continue
		}
		if _, _, err := net.SplitHostPort(a); err != nil {
			a = net.JoinHostPort(a, "5025")
		}
		ln, err := net.Listen("tcp", a)
		if err != nil {
			for _, l := range lns {
				l.Close()
			}
			return err
		}
		lns = append(lns, ln)
		names = append(names, ln.Addr().String())
	}
	if len(lns) == 0 {
		return errors.New("relay: no address to listen on")
	}
	r := newRelay(scope)
	r.logf("listening on %s for the scope at %s; point programs there instead of the scope (Ctrl+C stops)", strings.Join(names, " and "), scope)
	return r.serve(lns...)
}

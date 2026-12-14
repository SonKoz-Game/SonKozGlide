// Package relay holds the connection handling that needs no TUN device, so it
// can be tested on any platform.
package relay

import (
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

const (
	// TCPIdle is long because push channels stay silent for up to 28 minutes.
	TCPIdle = time.Hour
	// UDPIdle ends a datagram flow that neither side uses.
	UDPIdle = 2 * time.Minute

	halfCloseIdle = 2 * time.Minute
	bufferSize    = 64 * 1024
	maxRecord     = 16*1024 + 256
)

// Pipe copies both ways until both sides finish, one fails, or neither side
// has sent anything for idle. It closes a and b.
func Pipe(a, b net.Conn, idle time.Duration) {
	var last, limit atomic.Int64
	last.Store(time.Now().UnixNano())
	limit.Store(int64(idle))

	var wg sync.WaitGroup
	closeBoth := func() { a.Close(); b.Close() }
	copyOne := func(dst, src net.Conn) {
		defer wg.Done()
		buf := make([]byte, bufferSize)
		for {
			src.SetReadDeadline(time.Unix(0, last.Load()+limit.Load()))
			n, err := src.Read(buf)
			if n > 0 {
				last.Store(time.Now().UnixNano())
				dst.SetWriteDeadline(time.Now().Add(idle))
				if _, werr := dst.Write(buf[:n]); werr != nil {
					closeBoth()
					return
				}
			}
			if err == nil {
				continue
			}
			var netErr net.Error
			if errors.As(err, &netErr) && netErr.Timeout() &&
				time.Now().UnixNano()-last.Load() < limit.Load() {
				continue // the other direction was active meanwhile
			}
			if half, ok := dst.(interface{ CloseWrite() error }); ok && errors.Is(err, io.EOF) {
				half.CloseWrite()
				if int64(halfCloseIdle) < limit.Load() {
					limit.Store(int64(halfCloseIdle))
					dst.SetReadDeadline(time.Now().Add(halfCloseIdle))
				}
				return
			}
			closeBoth()
			return
		}
	}
	wg.Add(2)
	go copyOne(b, a)
	go copyOne(a, b)
	wg.Wait()
	closeBoth()
}

// ReadHello returns the first TLS record from conn. A modern ClientHello is
// larger than one TCP segment, so a single read can miss the server name.
// Whatever was read is returned, complete or not.
func ReadHello(conn net.Conn, wait time.Duration) []byte {
	conn.SetReadDeadline(time.Now().Add(wait))
	defer conn.SetReadDeadline(time.Time{})

	buf := make([]byte, maxRecord)
	have := 0
	for have < len(buf) {
		n, err := conn.Read(buf[have:])
		have += n
		if err != nil || have == 0 || buf[0] != 0x16 {
			break
		}
		if have >= 5 && have >= 5+int(binary.BigEndian.Uint16(buf[3:5])) {
			break
		}
	}
	return buf[:have]
}

// Conns tracks open connections so they can be dropped when the network
// changes. The zero value is ready to use.
type Conns struct {
	mu   sync.Mutex
	next uint64
	open map[uint64]io.Closer
}

// Track registers c and returns the function that forgets it.
func (c *Conns) Track(conn io.Closer) func() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.open == nil {
		c.open = make(map[uint64]io.Closer)
	}
	c.next++
	id := c.next
	c.open[id] = conn
	return func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		delete(c.open, id)
	}
}

// Reset closes every tracked connection and returns how many there were.
func (c *Conns) Reset() int {
	c.mu.Lock()
	open := c.open
	c.open = nil
	c.mu.Unlock()
	for _, conn := range open {
		conn.Close()
	}
	return len(open)
}

const maxAddrs = 4096

// AddrSet is a bounded set of addresses. The zero value is ready to use.
type AddrSet struct {
	mu    sync.Mutex
	addrs map[netip.Addr]struct{}
}

// Add stores ip; anything that is not an IPv4 or IPv6 address is ignored.
// A full set starts over, as the addresses are learned again from DNS.
func (s *AddrSet) Add(ip net.IP) {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.addrs == nil || len(s.addrs) >= maxAddrs {
		s.addrs = make(map[netip.Addr]struct{})
	}
	s.addrs[addr.Unmap()] = struct{}{}
}

// Has reports whether addr was added.
func (s *AddrSet) Has(addr netip.Addr) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.addrs[addr]
	return ok
}

// AfterDoomed sends first[:pos] through doomed, which puts it in a segment
// that expires on the way, and writes only what follows to w. The kernel
// retransmits the head later, so the server sees it last. It returns an error
// without writing anything if doomed sent nothing.
func AfterDoomed(w io.Writer, first []byte, pos int, doomed func([]byte) (int, error)) error {
	sent, err := doomed(first[:pos])
	if sent == 0 && err != nil {
		return err
	}
	_, err = w.Write(first[sent:])
	return err
}

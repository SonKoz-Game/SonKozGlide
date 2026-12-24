package relay

import (
	"errors"
	"net"
	"net/netip"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/publicsuffix"
)

const (
	// silentAfter is how long a server may stay quiet before a second,
	// covered connection is tried next to the first.
	silentAfter = 3 * time.Second
	answerWait  = 10 * time.Second
	maxRetries  = 3
	maxSites    = 1024
)

// Opened is the outcome of Open.
type Opened struct {
	Conn   net.Conn // the connection to go on with
	Answer []byte   // what the server sent on it already
	// Blocked means the plain ClientHello failed where a covered one worked.
	Blocked bool
	// Refused means every attempt was cut.
	Refused bool
}

// Opener starts TLS connections for an app that has only sent its ClientHello
// so far. Filters cut some connections and miss others, so one that is cut is
// tried again, and the app notices nothing.
type Opener struct {
	// Plain sends the ClientHello as it is, Covered changes it first.
	Plain, Covered func(net.Conn)
	// Dial opens another connection to the same server, or returns nil.
	Dial func() net.Conn

	silent, wait time.Duration
}

// Open starts with conn. If plain is set the site is not known to be blocked,
// and the first attempt leaves the ClientHello alone.
func (o Opener) Open(conn net.Conn, plain bool) Opened {
	if o.silent == 0 {
		o.silent, o.wait = silentAfter, answerWait
	}
	if plain {
		o.Plain(conn)
	} else {
		o.Covered(conn)
	}
	answer, err := FirstAnswer(conn, o.silent)
	for try := 0; ; try++ {
		switch {
		case err == nil:
			return Opened{Conn: conn, Answer: answer, Blocked: plain && try > 0}
		case isTimeout(err) && plain && try == 0:
			return o.race(conn)
		case !wasCut(err):
			return Opened{Conn: conn} // slow, or closed here on a network change
		case try == maxRetries:
			return Opened{Conn: conn, Refused: true}
		}
		conn.Close()
		again := o.Dial()
		if again == nil {
			return Opened{Conn: conn}
		}
		conn = again
		o.Covered(conn)
		answer, err = FirstAnswer(conn, o.silent)
	}
}

// race tries a covered connection next to a silent one, which may be merely
// slow, and goes on with whichever is answered first.
func (o Opener) race(conn net.Conn) Opened {
	covered := o.Dial()
	if covered == nil {
		return Opened{Conn: conn}
	}
	o.Covered(covered)
	winner, answer := firstOf([]net.Conn{conn, covered}, o.wait)
	if winner == covered {
		conn.Close()
		return Opened{Conn: covered, Answer: answer, Blocked: true}
	}
	covered.Close()
	return Opened{Conn: conn, Answer: answer}
}

// FirstAnswer returns the first bytes that arrive on conn within wait.
func FirstAnswer(conn net.Conn, wait time.Duration) ([]byte, error) {
	conn.SetReadDeadline(time.Now().Add(wait))
	buf := make([]byte, 16*1024)
	n, err := conn.Read(buf)
	if n > 0 {
		conn.SetReadDeadline(time.Time{})
		return buf[:n], nil
	}
	if isTimeout(err) {
		conn.SetReadDeadline(time.Time{})
	}
	return nil, err
}

func firstOf(conns []net.Conn, wait time.Duration) (net.Conn, []byte) {
	type reply struct {
		conn net.Conn
		data []byte
	}
	replies := make(chan reply, len(conns))
	for _, conn := range conns {
		go func() {
			data, _ := FirstAnswer(conn, wait)
			replies <- reply{conn, data}
		}()
	}
	for range conns {
		if r := <-replies; r.data != nil {
			return r.conn, r.data
		}
	}
	return nil, nil
}

// wasCut reports whether err means that the other side ended the connection.
func wasCut(err error) bool {
	return err != nil && !isTimeout(err) && !errors.Is(err, net.ErrClosed)
}

func isTimeout(err error) bool {
	var netErr net.Error
	return errors.As(err, &netErr) && netErr.Timeout()
}

// Sites is a bounded set of sites found to be blocked, by registrable domain.
// It is only kept in memory: which sites somebody opens must not end up in a
// file or a log. The zero value is ready to use.
type Sites struct {
	mu    sync.Mutex
	names map[string]struct{}
}

func siteOf(host string) string {
	host = strings.Trim(strings.ToLower(host), ".")
	if _, err := netip.ParseAddr(host); err == nil || host == "" {
		return ""
	}
	name, err := publicsuffix.EffectiveTLDPlusOne(host)
	if err != nil {
		return ""
	}
	return name
}

func (s *Sites) Add(host string) {
	name := siteOf(host)
	if name == "" {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.names == nil || len(s.names) >= maxSites {
		s.names = make(map[string]struct{})
	}
	s.names[name] = struct{}{}
}

func (s *Sites) Has(host string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	_, ok := s.names[siteOf(host)]
	return ok
}

func (s *Sites) Remove(host string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.names, siteOf(host))
}

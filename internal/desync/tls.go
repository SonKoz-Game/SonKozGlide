package desync

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"encoding/binary"
	"net"
	"time"
)

const (
	recordHeader    = 5
	handshakeHeader = 4
	randomOffset    = 2
	randomLength    = 32
	maxHello        = 16 * 1024

	fakeHost = "www.google.com"
)

func randomBytes(n int) []byte {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return b
}

// helloRecordLength returns the length of the TLS record that starts with a
// ClientHello, or 0 if b does not start with one.
func helloRecordLength(b []byte) int {
	if len(b) < recordHeader+1 || b[0] != 0x16 || b[1] != 0x03 || b[5] != 0x01 {
		return 0
	}
	n := int(binary.BigEndian.Uint16(b[3:]))
	if n < handshakeHeader || n > maxHello {
		return 0
	}
	return recordHeader + n
}

// span is a byte range.
type span struct{ start, end int }

// findServerName locates the host name in a ClientHello handshake message. The
// message may be cut short; a name that lies in the part present is found.
func findServerName(msg []byte) (span, bool) {
	pos := handshakeHeader + randomOffset + randomLength
	if len(msg) <= pos || msg[0] != 0x01 {
		return span{}, false
	}
	pos += 1 + int(msg[pos])
	if pos+2 > len(msg) {
		return span{}, false
	}
	pos += 2 + int(binary.BigEndian.Uint16(msg[pos:]))
	if pos+1 > len(msg) {
		return span{}, false
	}
	pos += 1 + int(msg[pos])
	if pos+2 > len(msg) {
		return span{}, false
	}
	end := pos + 2 + int(binary.BigEndian.Uint16(msg[pos:]))
	pos += 2
	for pos+4 <= end && pos+4 <= len(msg) {
		kind := binary.BigEndian.Uint16(msg[pos:])
		size := int(binary.BigEndian.Uint16(msg[pos+2:]))
		pos += 4
		if kind != 0 {
			pos += size
			continue
		}
		if size < 5 || pos+5 > len(msg) || msg[pos+2] != 0 {
			return span{}, false
		}
		name := span{start: pos + 5}
		name.end = name.start + int(binary.BigEndian.Uint16(msg[pos+3:]))
		if name.end == name.start || name.end > pos+size || name.end > len(msg) {
			return span{}, false
		}
		return name, true
	}
	return span{}, false
}

type captureConn struct {
	net.Conn
	first []byte
}

func (c *captureConn) Write(b []byte) (int, error) {
	if c.first == nil {
		c.first = append([]byte(nil), b...)
	}
	return 0, net.ErrClosed
}
func (c *captureConn) Read([]byte) (int, error)         { return 0, net.ErrClosed }
func (c *captureConn) SetDeadline(time.Time) error      { return nil }
func (c *captureConn) SetReadDeadline(time.Time) error  { return nil }
func (c *captureConn) SetWriteDeadline(time.Time) error { return nil }
func (c *captureConn) Close() error                     { return nil }

// buildHello produces the ClientHello record a TLS client would send for host.
// The classic key share keeps it inside a single segment.
func buildHello(host string, protos ...string) []byte {
	conn := &captureConn{}
	client := tls.Client(conn, &tls.Config{
		ServerName:       host,
		NextProtos:       protos,
		CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256},
	})
	_ = client.HandshakeContext(context.Background())
	return conn.first
}

// freshHello returns a copy of hello with a new random and session id, so
// repeated fakes do not look like one replayed packet.
func freshHello(hello []byte) []byte {
	out := append([]byte(nil), hello...)
	at := recordHeader + handshakeHeader + randomOffset
	if len(out) <= at+randomLength {
		return out
	}
	copy(out[at:], randomBytes(randomLength))
	id := at + randomLength
	size := int(out[id])
	if id+1+size <= len(out) {
		copy(out[id+1:id+1+size], randomBytes(size))
	}
	return out
}

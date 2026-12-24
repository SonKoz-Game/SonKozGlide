package relay

import (
	"bytes"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"testing"
	"time"
)

// Go's own TLS server must accept the decoy as a complete, valid ClientHello.
func TestDecoyIsAValidHelloOfTheRequestedSize(t *testing.T) {
	for _, n := range []int{121, 130, 133, 200, 517, 1400, 1800} {
		decoy := Decoy(n)
		if len(decoy) != n {
			t.Fatalf("%d bytes, want %d", len(decoy), n)
		}
		if got := 5 + int(binary.BigEndian.Uint16(decoy[3:])); n >= 133 && got != n {
			t.Fatalf("record ends at %d, want %d", got, n)
		}
		name := ""
		client, server := net.Pipe()
		go func() { client.Write(decoy); io.Copy(io.Discard, client) }()
		server.SetDeadline(time.Now().Add(time.Second))
		_ = tls.Server(server, &tls.Config{GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			name = h.ServerName
			return nil, io.EOF
		}}).Handshake()
		client.Close()
		if name != decoyHost {
			t.Fatalf("n=%d: server name %q", n, name)
		}
	}
	if len(Decoy(1)) != 1 || len(Decoy(40)) != 40 {
		t.Fatal("a short decoy must be cut")
	}
}

type packetLog struct {
	net.Conn
	sent [][]byte
}

func (p *packetLog) Write(b []byte) (int, error) {
	p.sent = append(p.sent, bytes.Clone(b))
	return len(b), nil
}

func TestVoiceSetupIsCovered(t *testing.T) {
	discovery := make([]byte, 74)
	binary.BigEndian.PutUint32(discovery, 0x00010046)
	stun := make([]byte, 20)
	binary.BigEndian.PutUint32(stun[4:], 0x2112A442)
	media := append([]byte{0x90, 0x78}, make([]byte, 100)...)
	for _, c := range []struct {
		data []byte
		want int
	}{{discovery, 7}, {stun, 7}, {media, 1}, {[]byte{1}, 1}} {
		log := &packetLog{}
		VoiceConn{log}.Write(c.data)
		if len(log.sent) != c.want || !bytes.Equal(log.sent[len(log.sent)-1], c.data) {
			t.Errorf("%d bytes: sent %d packets, want %d", len(c.data), len(log.sent), c.want)
		}
	}
}

package glide

import (
	"context"
	"net"
	"net/netip"
	"strconv"
	"time"

	"github.com/SonKoz-Game/SonKozGlide/android/core/internal/relay"
)

const (
	dialTimeout   = 8 * time.Second
	firstReadWait = 2 * time.Second
)

func (t *Tunnel) pipeTCP(local, remote net.Conn, dst netip.Addr, port int) {
	defer t.conns.Track(remote)()
	if port == 443 {
		used := t.startHTTPS(local, remote, dst)
		if used != remote {
			defer t.conns.Track(used)()
			remote = used
		}
	}
	relay.Pipe(local, remote, relay.TCPIdle)
}

// startHTTPS passes the ClientHello on and returns the connection to go on
// with. Listed sites are always covered. Any other one is covered once it
// turned out to be blocked, which is found out while the app waits.
func (t *Tunnel) startHTTPS(local, remote net.Conn, dst netip.Addr) net.Conn {
	first := relay.ReadHello(local, firstReadWait)
	if len(first) == 0 {
		return remote
	}

	host, _ := sniHost(first)
	if host == "" {
		remote.Write(first)
		return remote
	}
	learned := t.blocked.Has(host)
	opened := relay.Opener{
		Plain:   func(conn net.Conn) { conn.Write(first) },
		Covered: func(conn net.Conn) { t.writeCovered(conn, first) },
		Dial:    func() net.Conn { return t.dialAddr(dst, 443) },
	}.Open(remote, !learned && !t.rules.match(host))
	if opened.Blocked {
		t.blocked.Add(host)
		t.quicBlocked.Add(dst.AsSlice())
		t.logf("listede olmayan engelli bir site acildi")
	}
	if learned && opened.Refused {
		t.blocked.Remove(host)
	}
	if len(opened.Answer) > 0 {
		local.Write(opened.Answer)
	}
	return opened.Conn
}

func (t *Tunnel) writeCovered(remote net.Conn, first []byte) {
	if s, ok := strategyByID(t.strategyID()); ok {
		if err := writeDesynced(remote, first, s); err == nil {
			return
		}
	}
	remote.Write(first)
}

func (t *Tunnel) dialAddr(dst netip.Addr, port int) net.Conn {
	dialer := &net.Dialer{Timeout: dialTimeout}
	addr := net.JoinHostPort(dst.String(), strconv.Itoa(port))
	conn, err := dialer.Dial("tcp", addr)
	if err != nil {
		return nil
	}
	if tcp, ok := conn.(*net.TCPConn); ok {
		tcp.SetNoDelay(true)
	}
	return conn
}

func (t *Tunnel) dial(ctx context.Context, ips []net.IP, port int) net.Conn {
	dialer := &net.Dialer{Timeout: dialTimeout}
	for _, ip := range ips {
		conn, err := dialer.DialContext(ctx, "tcp", net.JoinHostPort(ip.String(), strconv.Itoa(port)))
		if err == nil {
			return conn // Go sets TCP_NODELAY itself
		}
	}
	return nil
}

func (t *Tunnel) relayUDP(local net.Conn, dst netip.AddrPort) {
	socket, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(dst))
	if err != nil {
		local.Close()
		return
	}
	var remote net.Conn = socket
	if relay.IsVoicePort(dst.Port()) {
		remote = relay.VoiceConn{Conn: socket}
	}
	defer t.conns.Track(remote)()
	relay.Pipe(local, remote, relay.UDPIdle)
}

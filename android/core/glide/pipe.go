package glide

import (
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

func (t *Tunnel) pipeTCP(local, remote net.Conn, port int) {
	defer t.conns.Track(remote)()
	if port == 443 {
		t.startHTTPS(local, remote)
	}
	relay.Pipe(local, remote, relay.TCPIdle)
}

func (t *Tunnel) startHTTPS(local, remote net.Conn) {
	first := relay.ReadHello(local, firstReadWait)
	if len(first) == 0 {
		return
	}

	host, _ := sniHost(first)
	if host != "" && t.rules.match(host) {
		s, ok := strategyByID(t.strategyID())
		if ok {
			if werr := writeDesynced(remote, first, s); werr == nil {
				return
			}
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

func (t *Tunnel) dial(ips []net.IP, port int) net.Conn {
	dialer := &net.Dialer{Timeout: dialTimeout}
	for _, ip := range ips {
		conn, err := dialer.Dial("tcp", net.JoinHostPort(ip.String(), strconv.Itoa(port)))
		if err == nil {
			if tcp, ok := conn.(*net.TCPConn); ok {
				tcp.SetNoDelay(true)
			}
			return conn
		}
	}
	return nil
}

func (t *Tunnel) relayUDP(local net.Conn, dst netip.AddrPort) {
	remote, err := net.DialUDP("udp", nil, net.UDPAddrFromAddrPort(dst))
	if err != nil {
		local.Close()
		return
	}
	defer t.conns.Track(remote)()
	relay.Pipe(local, remote, relay.UDPIdle)
}

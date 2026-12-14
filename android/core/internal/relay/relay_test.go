package relay

import (
	"bytes"
	"encoding/binary"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"
)

func tcpPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	client, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server, err := l.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); server.Close() })
	return client, server
}

// bridge wires app <-> proxy <-> server and pipes the two proxy ends.
func bridge(t *testing.T, idle time.Duration) (app, server net.Conn) {
	app, local := tcpPair(t)
	remote, server := tcpPair(t)
	go Pipe(local, remote, idle)
	return app, server
}

func expect(t *testing.T, c net.Conn, want string) {
	t.Helper()
	c.SetReadDeadline(time.Now().Add(2 * time.Second))
	got := make([]byte, len(want))
	if _, err := io.ReadFull(c, got); err != nil || string(got) != want {
		t.Fatalf("got %q err %v, want %q", got, err, want)
	}
}

// A push channel is silent in one direction for a long time.
func TestPipeStaysOpenWhileOneSideIsActive(t *testing.T) {
	app, server := bridge(t, 300*time.Millisecond)
	for i := 0; i < 8; i++ {
		time.Sleep(100 * time.Millisecond)
		server.Write([]byte("push"))
		expect(t, app, "push")
	}
	app.Write([]byte("late"))
	expect(t, server, "late")
}

func TestPipeClosesWhenBothSidesAreIdle(t *testing.T) {
	app, _ := bridge(t, 100*time.Millisecond)
	app.SetReadDeadline(time.Now().Add(2 * time.Second))
	if _, err := app.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("want EOF, got %v", err)
	}
}

func TestPipeKeepsTheReplyAfterHalfClose(t *testing.T) {
	app, server := bridge(t, time.Second)
	app.Write([]byte("ask"))
	app.(*net.TCPConn).CloseWrite()
	expect(t, server, "ask")
	time.Sleep(50 * time.Millisecond)
	server.Write([]byte("answer"))
	expect(t, app, "answer")
}

func TestReadHelloCollectsAWholeRecord(t *testing.T) {
	record := []byte{0x16, 0x03, 0x01, 0, 0}
	body := bytes.Repeat([]byte{7}, 3000)
	binary.BigEndian.PutUint16(record[3:], uint16(len(body)))
	record = append(record, body...)

	app, proxy := tcpPair(t)
	go func() {
		app.Write(record[:1200])
		time.Sleep(50 * time.Millisecond)
		app.Write(record[1200:])
	}()
	if got := ReadHello(proxy, time.Second); !bytes.Equal(got, record) {
		t.Fatalf("got %d bytes, want %d", len(got), len(record))
	}
}

func TestReadHelloReturnsWhatArrivedFromBadInput(t *testing.T) {
	for name, input := range map[string][]byte{
		"not tls":          []byte("GET / HTTP/1.1\r\n"),
		"truncated":        {0x16, 0x03, 0x01, 0x10, 0x00, 1, 2},
		"oversized length": {0x16, 0x03, 0x01, 0xFF, 0xFF, 1},
		"short header":     {0x16, 0x03},
	} {
		app, proxy := tcpPair(t)
		app.Write(input)
		if got := ReadHello(proxy, 100*time.Millisecond); !bytes.Equal(got, input) {
			t.Errorf("%s: got %v", name, got)
		}
	}
}

func TestResetClosesTrackedConnections(t *testing.T) {
	var conns Conns
	app, proxy := tcpPair(t)
	_, other := tcpPair(t)
	conns.Track(proxy)
	conns.Track(other)()
	if n := conns.Reset(); n != 1 {
		t.Fatalf("reset %d, want 1", n)
	}
	app.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := app.Read(make([]byte, 1)); err == nil {
		t.Fatal("app still connected after reset")
	}
}

func TestAddrSetIsBounded(t *testing.T) {
	var set AddrSet
	addr := netip.MustParseAddr("162.159.128.233")
	set.Add(net.ParseIP("162.159.128.233"))
	set.Add(net.IP{1, 2})
	if !set.Has(addr) || set.Has(netip.MustParseAddr("1.1.1.1")) {
		t.Fatal("membership is wrong")
	}
	for i := range maxAddrs + 10 {
		set.Add(net.IPv4(10, byte(i>>16), byte(i>>8), byte(i)))
	}
	if len(set.addrs) > maxAddrs {
		t.Fatalf("set grew to %d", len(set.addrs))
	}
}

// What the doomed segment carried is retransmitted by the kernel, so the
// stream must continue after it; writing it again corrupts the handshake.
func TestAfterDoomedSendsEveryByteOnce(t *testing.T) {
	first := []byte("client hello")
	for name, taken := range map[string]int{"all of the head": 4, "part of it": 2} {
		var stream bytes.Buffer
		err := AfterDoomed(&stream, first, 4, func(head []byte) (int, error) {
			stream.Write(head[:taken])
			return taken, nil
		})
		if err != nil || stream.String() != string(first) {
			t.Errorf("%s: stream %q err %v", name, stream.String(), err)
		}
	}
}

func TestAfterDoomedWritesNothingWhenNothingWasSent(t *testing.T) {
	var stream bytes.Buffer
	err := AfterDoomed(&stream, []byte("hello"), 2, func([]byte) (int, error) { return 0, io.ErrClosedPipe })
	if err == nil || stream.Len() != 0 {
		t.Fatalf("stream %q err %v", stream.String(), err)
	}
}

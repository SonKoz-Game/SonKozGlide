package relay

import (
	"net"
	"testing"
	"time"
)

// peer connects to a local server that treats the connection as serve says.
func peer(t *testing.T, serve func(*net.TCPConn)) net.Conn {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := net.Dial("tcp4", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	server, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close(); server.Close() })
	go serve(server.(*net.TCPConn))
	return client
}

func cuts(c *net.TCPConn) {
	c.Read(make([]byte, 100))
	c.SetLinger(0)
	c.Close()
}

func ends(c *net.TCPConn) {
	c.Read(make([]byte, 100))
	c.Close()
}

func silent(*net.TCPConn) {}

func answers(text string, after time.Duration) func(*net.TCPConn) {
	return func(c *net.TCPConn) {
		c.Read(make([]byte, 100))
		time.Sleep(after)
		c.Write([]byte(text))
	}
}

func TestOpen(t *testing.T) {
	const wait = 80 * time.Millisecond
	plain, covered := answers("plain", 0), answers("covered", 0)
	type server = func(*net.TCPConn)
	for name, c := range map[string]struct {
		listed  bool
		servers []server // one per connection
		answer  string
		blocked bool
		refused bool
	}{
		"reachable":           {false, []server{plain}, "plain", false, false},
		"cut":                 {false, []server{cuts, covered}, "covered", true, false},
		"ended":               {false, []server{ends, covered}, "covered", true, false},
		"cut twice":           {false, []server{cuts, cuts, covered}, "covered", true, false},
		"dropped":             {false, []server{silent, covered}, "covered", true, false},
		"merely slow":         {false, []server{answers("plain", 2*wait), silent}, "plain", false, false},
		"silent anyway":       {false, []server{silent, silent}, "", false, false},
		"refused anyway":      {false, []server{cuts, cuts, cuts, cuts}, "", false, true},
		"no second route":     {false, []server{cuts, nil}, "", false, false},
		"listed":              {true, []server{covered}, "covered", false, false},
		"listed and cut":      {true, []server{cuts, covered}, "covered", false, false},
		"listed and slow":     {true, []server{silent}, "", false, false},
		"listed, all refused": {true, []server{ends, cuts, ends, cuts}, "", false, true},
	} {
		t.Run(name, func(t *testing.T) {
			next, sent := 0, ""
			dial := func() net.Conn {
				next++
				if c.servers[next-1] == nil {
					return nil
				}
				return peer(t, c.servers[next-1])
			}
			o := Opener{
				Plain:   func(conn net.Conn) { sent += "p"; conn.Write([]byte("hello")) },
				Covered: func(conn net.Conn) { sent += "c"; conn.Write([]byte("hello")) },
				Dial:    dial, silent: wait, wait: 5 * wait,
			}
			got := o.Open(dial(), !c.listed)
			if got.Conn == nil || string(got.Answer) != c.answer || got.Blocked != c.blocked || got.Refused != c.refused {
				t.Fatalf("%+v", got)
			}
			if next != len(c.servers) {
				t.Fatalf("%d connections, want %d", next, len(c.servers))
			}
			if (sent[0] == 'c') != c.listed {
				t.Fatalf("sent %s", sent)
			}
		})
	}
}

func TestOpenStopsWhenTheNetworkChanges(t *testing.T) {
	conn := peer(t, silent)
	time.AfterFunc(30*time.Millisecond, func() { conn.Close() })
	nothing := func(net.Conn) {}
	got := Opener{Plain: nothing, Covered: nothing, Dial: func() net.Conn {
		t.Error("must not connect again")
		return nil
	}}.Open(conn, true)
	if got.Blocked || got.Refused {
		t.Fatal("nothing was learned here")
	}
}

func TestSites(t *testing.T) {
	var s Sites
	s.Add("www.Blocked.com.tr.")
	s.Add("192.0.2.1")
	s.Add("com")
	if !s.Has("img.blocked.com.tr") || s.Has("other.com.tr") || s.Has("192.0.2.1") || s.Has("com") {
		t.Fatal("wrong names covered")
	}
	s.Remove("blocked.com.tr")
	if s.Has("www.blocked.com.tr") {
		t.Fatal("still there")
	}
}

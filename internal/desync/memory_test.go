package desync

import (
	"encoding/binary"
	"fmt"
	"net/netip"
	"testing"
	"time"
)

const blockedSite = "www.blocked.example.com.tr"

var onlyMD5, expiring = testStrategies[0], testStrategies[2]

func (w *wire) hello(port uint16, host string) {
	raw := makePacket(false, protoTCP, 443, 1000, nil, buildHello(host))
	w.handle(setSource(raw, port))
}

func setSource(raw []byte, port uint16) []byte {
	binary.BigEndian.PutUint16(raw[20:], port)
	return raw
}

// answer is the client's next handshake message, sent once the server replied.
func (w *wire) answer(port uint16, host string) {
	seq := 1000 + uint32(len(buildHello(host)))
	w.handle(setSource(makePacket(false, protoTCP, 443, seq, nil, []byte{0x14, 3, 3, 0, 1, 1}), port))
}

func (w *wire) reset(port uint16) {
	raw := makePacket(false, protoTCP, port, 1, nil, nil)
	setSource(raw, 443)
	var src [4]byte
	copy(src[:], raw[12:16])
	copy(raw[12:16], raw[16:20])
	copy(raw[16:20], src[:])
	raw[33] = flagRST
	w.handle(raw)
}

// covered opens a connection and reports whether it was changed.
func (w *wire) covered(port uint16, host string) bool {
	before := len(w.sent)
	w.hello(port, host)
	return len(w.sent) > before+1
}

func TestACutConnectionTeachesTheSite(t *testing.T) {
	w := newWire(t, onlyMD5)
	if w.covered(1, blockedSite) {
		t.Fatal("an unknown site must be left alone")
	}
	sent := len(w.sent)
	w.reset(1)
	if len(w.sent) != sent+1 || w.sent[sent].Built {
		t.Fatal("the reset must pass unchanged")
	}
	if !w.covered(2, blockedSite) || !w.covered(3, "img.example.com.tr") {
		t.Fatal("the site and its other names must be covered now")
	}
	if w.covered(4, "other.com.tr") || w.covered(5, "example.com") {
		t.Fatal("another site was covered too")
	}
}

func TestAUniversalStrategyCoversUnknownSites(t *testing.T) {
	w := newWire(t, expiring)
	if !w.covered(1, blockedSite) || !w.covered(2, "fine.com") {
		t.Fatal("every site must be covered from the first connection")
	}
	if w.proc.memory.Len() != 0 {
		t.Fatal("nothing was found out yet")
	}
}

func TestASiteThatDislikesCoverIsSparedAfterOneFailure(t *testing.T) {
	for name, fail := range map[string]func(w *wire){
		"reset": func(w *wire) { w.reset(1) },
		"errors": func(w *wire) {
			w.abandon(90, blockedSite)
			w.answerElsewhere()
			if !w.covered(91, blockedSite) {
				t.Fatal("one silent connection must not be enough")
			}
			w.proc.pending[blockedSite].born = time.Now().Add(-2 * answerWindow)
			w.answerElsewhere()
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWire(t, expiring)
			w.hello(1, blockedSite)
			if name == "errors" {
				clear(w.proc.pending)
			}
			fail(w)
			if w.covered(2, blockedSite) || w.proc.Stats().Spared != 1 {
				t.Fatal("still covered")
			}
			if !w.covered(3, "fine.com") {
				t.Fatal("another site was spared too")
			}
			w.reset(2)
			if !w.covered(4, blockedSite) {
				t.Fatal("it turned out to be blocked and needs covering")
			}
		})
	}
}

// abandon opens a connection that nobody waited for.
func (w *wire) abandon(port uint16, host string) {
	w.hello(port, host)
	if f := w.proc.pending[host]; f != nil {
		f.born = time.Now().Add(-2 * answerWindow)
	}
}

func (w *wire) answerElsewhere() {
	w.hello(500, "fine.com")
	w.answer(500, "fine.com")
}

func TestAbandonedConnectionsWhileTheLineIsDownDoNotCount(t *testing.T) {
	w := newWire(t, expiring)
	for port := range uint16(6) {
		if !w.covered(port+1, blockedSite) {
			t.Fatal("spared although nothing answers")
		}
		w.abandon(port+1, blockedSite)
	}
}

func TestSilenceDoesNotUncoverABlockedSite(t *testing.T) {
	w := newWire(t, expiring)
	w.proc.memory.Learn(blockedSite)
	for port := range uint16(8) {
		w.abandon(port+1, blockedSite)
		w.answerElsewhere()
		if !w.covered(port+20, blockedSite) {
			t.Fatal("a blocked site was uncovered by closed tabs")
		}
	}
}

func TestLocalServersAreLeftAlone(t *testing.T) {
	for address, want := range map[string]bool{
		"192.168.1.20": false, "10.8.0.5": false, "100.100.1.1": false, "93.184.216.34": true,
	} {
		w := newWire(t, expiring)
		for host, covered := range map[string]bool{"nas.example.org": want, "discord.com": true} {
			w.sent = nil
			raw := makePacket(false, protoTCP, 443, 1000, nil, buildHello(host))
			ip := netip.MustParseAddr(address).As4()
			copy(raw[16:20], ip[:])
			w.handle(setSource(raw, uint16(1000+len(host))))
			if (len(w.sent) > 1) != covered {
				t.Errorf("%s at %s: covered %v", host, address, len(w.sent) > 1)
			}
		}
	}
}

func TestAnotherStrategyForgetsUnansweredConnections(t *testing.T) {
	w := newWire(t, expiring)
	w.hello(1, blockedSite)
	other := testStrategies[4]
	w.proc.SetStrategy(&other)
	if len(w.proc.pending) != 0 {
		t.Fatal("still waiting")
	}
}

func TestParallelConnectionsDoNotCountAsFailures(t *testing.T) {
	w := newWire(t, expiring)
	for port := range uint16(6) {
		if !w.covered(port+1, blockedSite) {
			t.Fatal("spared without a failure")
		}
	}
	w.answer(1, blockedSite)
	if len(w.proc.pending) != 0 || !w.covered(9, blockedSite) {
		t.Fatal("an answer must settle the site")
	}
}

func TestUniversalStrategies(t *testing.T) {
	want := map[string]bool{"ttl-fake": true, "hostfake": true, "md5-split": true, "badseq": true}
	for _, s := range testStrategies {
		if s.Universal() != want[s.ID] {
			t.Errorf("%s: %v", s.ID, s.Universal())
		}
	}
	if !(Strategy{Split: []Position{AfterFirstByte}, Reverse: true}).Universal() {
		t.Error("a strategy without fakes cannot harm")
	}
}

func TestAResetAfterAnAnswerTeachesNothing(t *testing.T) {
	w := newWire(t, onlyMD5)
	w.hello(1, blockedSite)
	w.answer(1, blockedSite)
	w.reset(1)
	w.reset(99)
	if w.covered(2, blockedSite) {
		t.Fatal("the server was reachable")
	}
}

func TestASilentlyDroppedSiteIsLearnedOnlyWhileTheLineIsUp(t *testing.T) {
	w := newWire(t, onlyMD5)
	for range 4 {
		w.hello(1, blockedSite)
	}
	if w.covered(2, blockedSite) {
		t.Fatal("with nothing answering, the line is down")
	}

	w.hello(3, "fine.com")
	w.answer(3, "fine.com")
	w.hello(4, blockedSite)
	w.hello(4, blockedSite)
	if !w.covered(4, blockedSite) {
		t.Fatal("the second repetition must go out covered")
	}
	if !w.covered(5, blockedSite) {
		t.Fatal("the site was not learned")
	}
}

func TestASiteThatKeepsFailingIsLeftAlone(t *testing.T) {
	w := newWire(t, onlyMD5)
	w.hello(1, blockedSite)
	w.reset(1)
	for port := range uint16(maxStrikes) {
		if !w.covered(10+port, blockedSite) {
			t.Fatalf("given up after %d failures", port)
		}
		w.reset(10 + port)
	}
	if w.covered(20, blockedSite) {
		t.Fatal("still changed although it does not help")
	}
	w.reset(20)
	if w.covered(21, blockedSite) {
		t.Fatal("learned again at once")
	}

	other := testStrategies[1]
	w.proc.SetStrategy(&other)
	w.hello(22, blockedSite)
	w.reset(22)
	if !w.covered(23, blockedSite) {
		t.Fatal("another strategy deserves another try")
	}
}

func TestListedSitesDoNotDependOnMemory(t *testing.T) {
	w := newWire(t, onlyMD5)
	for port := range uint16(8) {
		if !w.covered(port+1, "discord.com") {
			t.Fatal("a listed site must always be covered")
		}
		w.reset(port + 1)
	}
	if w.proc.memory.Len() != 0 {
		t.Fatal("a listed site was stored")
	}
}

func TestMemoryIsBounded(t *testing.T) {
	m := NewMemory()
	for i := range maxSites * 2 {
		m.Learn(fmt.Sprintf("site%d.com", i))
	}
	if n := m.Len(); n == 0 || n > maxSites {
		t.Fatalf("%d sites", n)
	}
	if m.Learn("192.0.2.1") || m.Learn("com") || m.Learn("") {
		t.Fatal("not a site")
	}
}

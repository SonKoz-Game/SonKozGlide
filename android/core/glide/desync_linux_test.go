package glide

import (
	"bytes"
	"io"
	"net"
	"testing"
	"time"

	"github.com/SonKoz-Game/SonKozGlide/android/core/internal/relay"
)

func TestTheServerGetsTheRealHelloWithEveryStrategy(t *testing.T) {
	if !decoysWork() {
		t.Log("this kernel copies spliced pages; decoys are off")
	}
	first := relay.Decoy(700)
	copy(first[200:], "real data the decoy does not have")
	for _, s := range strategyOrder("", decoysWork()) {
		l, err := net.Listen("tcp4", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		client, err := net.Dial("tcp4", l.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		server, err := l.Accept()
		if err != nil {
			t.Fatal(err)
		}
		if err := writeDesynced(client, first, s); err != nil {
			t.Errorf("%s: %v", s.ID, err)
		}
		got := make([]byte, len(first))
		server.SetReadDeadline(time.Now().Add(2 * time.Second))
		if _, err := io.ReadFull(server, got); err != nil || !bytes.Equal(got, first) {
			t.Errorf("%s: the server got something else (%v)", s.ID, err)
		}
		client.Close()
		server.Close()
		l.Close()
	}
}

func TestStrategyOrderLeavesDecoysOutWhereTheyBreak(t *testing.T) {
	for _, s := range strategyOrder("ttl-split", false) {
		if s.usesDecoy() {
			t.Fatalf("%s needs a decoy", s.ID)
		}
	}
	if got := normalizeStrategy("ttl-split", false); got != "disorder" {
		t.Fatalf("got %s", got)
	}
	if got := normalizeStrategy("nonsense", true); got != defaultStrategyID {
		t.Fatalf("got %s", got)
	}
	if got := strategyOrder("split-sni", true); got[0].ID != "split-sni" || len(got) != len(strategyCatalog) {
		t.Fatalf("got %v", got)
	}
}

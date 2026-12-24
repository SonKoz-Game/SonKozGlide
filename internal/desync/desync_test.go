package desync

import (
	"bytes"
	"encoding/binary"
	"encoding/hex"
	"math/rand"
	"sort"
	"strings"
	"testing"
	"time"
)

type wire struct {
	proc *Processor
	sent []Out
	ch   chan struct{}
}

func newWire(t *testing.T, s Strategy) *wire {
	t.Helper()
	w := &wire{ch: make(chan struct{}, 100)}
	w.proc = NewProcessor(NewHosts([]string{"discord.com"}), NewMemory(), func(out []Out) {
		for _, o := range out {
			o.Data = append([]byte(nil), o.Data...)
			w.sent = append(w.sent, o)
		}
		w.ch <- struct{}{}
	})
	w.proc.SetStrategy(&s)
	return w
}

func (w *wire) handle(raw ...[]byte) {
	w.proc.Handle(raw, make([]Meta, len(raw)))
}

func makePacket(v6 bool, proto byte, dst uint16, seq uint32, options, data []byte) []byte {
	l4 := 20
	if v6 {
		l4 = 40
	}
	header := 8
	if proto == protoTCP {
		header = 20 + len(options)
	}
	b := make([]byte, l4+header+len(data))
	if v6 {
		b[0], b[6], b[7] = 0x60, proto, 128
		b[23], b[39] = 1, 2
	} else {
		b[0], b[8], b[9] = 0x45, 128, proto
		b[6] = 0x40
		copy(b[12:], []byte{10, 0, 0, 2, 162, 159, 128, 233})
	}
	binary.BigEndian.PutUint16(b[l4:], 50123)
	binary.BigEndian.PutUint16(b[l4+2:], dst)
	if proto == protoTCP {
		binary.BigEndian.PutUint32(b[l4+4:], seq)
		binary.BigEndian.PutUint32(b[l4+8:], 777)
		b[l4+12] = byte(header/4) << 4
		b[l4+13] = 0x18
		copy(b[l4+20:], options)
	} else {
		binary.BigEndian.PutUint16(b[l4+4:], uint16(8+len(data)))
	}
	copy(b[l4+header:], data)
	pkt := packet{raw: b, v6: v6, proto: proto, l4: l4, payload: l4 + header}
	pkt.finish(b, 0)
	return b
}

func checkChecksums(t *testing.T, b []byte) {
	t.Helper()
	pkt, ok := parsePacket(b)
	if !ok || len(pkt.raw) != len(b) {
		t.Fatalf("malformed packet % x", b)
	}
	if !pkt.v6 && fold(sum(b[:pkt.l4], 0)) != 0xFFFF {
		t.Fatal("IP checksum is wrong")
	}
	if transportChecksum(b, pkt.l4, pkt.v6, pkt.proto) != 0 {
		t.Fatal("transport checksum is wrong")
	}
}

// receive plays the server: it drops what a real one would and puts the rest
// together. It fails if a fake gets through.
func receive(t *testing.T, sent []Out, start uint32, size int) []byte {
	t.Helper()
	var got cryptoStream
	for _, o := range sent {
		if o.Built {
			checkChecksums(t, o.Data)
		}
		pkt, _ := parsePacket(o.Data)
		ttl := o.Data[8]
		if pkt.v6 {
			ttl = o.Data[7]
		}
		offset := int64(int32(pkt.seq() - start))
		if ttl < 10 || hasMD5(pkt.options()) || binary.BigEndian.Uint32(pkt.raw[pkt.l4+8:]) != 777 {
			continue
		}
		data := pkt.data()
		if offset < 0 {
			data = data[min(int64(len(data)), -offset):]
			offset = 0
		}
		got.add(uint64(offset), data)
	}
	if msg := got.message(); len(msg) == size {
		return msg
	}
	t.Fatalf("server got %d bytes, want %d", len(got.message()), size)
	return nil
}

func hasMD5(options []byte) bool {
	for i := 0; i < len(options); {
		switch options[i] {
		case tcpOptEnd:
			return false
		case tcpOptNop:
			i++
			continue
		case tcpOptMD5:
			return true
		}
		if i+1 >= len(options) || options[i+1] < 2 {
			return false
		}
		i += int(options[i+1])
	}
	return false
}

// largeHello puts the server name behind a big extension, as browsers that
// shuffle extensions and send a post-quantum key share do.
func largeHello(host string, padding int) []byte {
	hello := buildHello(host)
	msg := hello[recordHeader:]
	pos := handshakeHeader + randomOffset + randomLength
	pos += 1 + int(msg[pos])
	pos += 2 + int(binary.BigEndian.Uint16(msg[pos:]))
	pos += 1 + int(msg[pos])
	extension := binary.BigEndian.AppendUint16([]byte{0, 21}, uint16(padding))
	extension = append(extension, make([]byte, padding)...)
	out := append([]byte(nil), msg[:pos]...)
	out = binary.BigEndian.AppendUint16(out, binary.BigEndian.Uint16(msg[pos:])+uint16(len(extension)))
	out = append(out, extension...)
	out = append(out, msg[pos+2:]...)
	size := len(out) - handshakeHeader
	out[1], out[2], out[3] = byte(size>>16), byte(size>>8), byte(size)
	record := binary.BigEndian.AppendUint16([]byte{0x16, 3, 1}, uint16(len(out)))
	return append(record, out...)
}

var testStrategies = []Strategy{
	{ID: "md5-disorder", Fake: true, Split: []Position{AfterFirstByte, MiddleOfDomain}, Reverse: true, MD5: true},
	{ID: "md5-fake", Fake: true, MD5: true},
	{ID: "ttl-fake", Fake: true, TTL: 5},
	{ID: "hostfake", FakeName: true, TTL: 5},
	{ID: "md5-split", Fake: true, FakePieces: true, Split: []Position{AfterFirstByte}, MD5: true, TTL: 4},
	{ID: "badseq", Fake: true, Split: []Position{AfterFirstByte}, BadSeq: true, MD5: true, TTL: 6},
	{ID: "seqovl", Split: []Position{AfterFirstByte}, Overlap: 681},
}

func segments(v6 bool, hello []byte, start uint32, mss int, options []byte) [][]byte {
	var out [][]byte
	for at := 0; at < len(hello); at += mss {
		end := min(at+mss, len(hello))
		out = append(out, makePacket(v6, protoTCP, 443, start+uint32(at), options, hello[at:end]))
	}
	return out
}

func TestServerReceivesTheExactHello(t *testing.T) {
	timestamps := []byte{1, 1, 8, 10, 1, 2, 3, 4, 5, 6, 7, 8}
	for _, s := range testStrategies {
		for _, v6 := range []bool{false, true} {
			for _, options := range [][]byte{nil, timestamps} {
				for name, hello := range map[string][]byte{
					"small":    buildHello("cdn.discord.com"),
					"late sni": largeHello("cdn.discord.com", 1700),
				} {
					start := uint32(0xFFFFFF00)
					w := newWire(t, s)
					w.handle(segments(v6, hello, start, 1400, options)...)
					if got := receive(t, w.sent, start, len(hello)); !bytes.Equal(got, hello) {
						t.Fatalf("%s/%s: the server got another hello", s.ID, name)
					}
					if s.Fake {
						first, _ := parsePacket(w.sent[0].Data)
						if first.seq() == start && bytes.Contains(first.data(), []byte("discord")) || !bytes.Contains(first.data(), []byte(fakeHost)) {
							t.Fatalf("%s/%s: the fake must go first", s.ID, name)
						}
					}
					for _, o := range w.sent {
						if len(o.Data) > 1500 {
							t.Fatalf("%s/%s: %d byte packet does not fit the path", s.ID, name, len(o.Data))
						}
					}
				}
			}
		}
	}
}

func TestAnOversizedSegmentIsDivided(t *testing.T) {
	hello := largeHello("discord.com", 1700)
	for _, s := range testStrategies {
		if len(s.Split) == 0 {
			continue
		}
		w := newWire(t, s)
		w.handle(makePacket(false, protoTCP, 443, 5000, nil, hello))
		if got := receive(t, w.sent, 5000, len(hello)); !bytes.Equal(got, hello) {
			t.Fatalf("%s: the server got another hello", s.ID)
		}
		for _, o := range w.sent {
			if len(o.Data) > 1500 && !(s.Fake && !o.Built) && o.Data[8] > 10 {
				t.Fatalf("%s: %d byte packet", s.ID, len(o.Data))
			}
		}
	}
}

func TestReversedPiecesHideTheDomain(t *testing.T) {
	w := newWire(t, testStrategies[0])
	w.handle(makePacket(false, protoTCP, 443, 1000, nil, buildHello("discord.com")))
	for _, o := range w.sent {
		if strings.Contains(string(o.Data), "discord.com") {
			t.Fatal("one packet carries the whole name")
		}
	}
	last, _ := parsePacket(w.sent[len(w.sent)-1].Data)
	if last.seq() != 1000 || len(last.data()) != 1 {
		t.Fatalf("the first byte must go last, got seq %d with %d bytes", last.seq(), len(last.data()))
	}
}

func TestOtherTrafficIsNotTouched(t *testing.T) {
	inputs := map[string][]byte{
		"other site":  makePacket(false, protoTCP, 443, 1, nil, buildHello("example.com")),
		"lookalike":   makePacket(false, protoTCP, 443, 1, nil, buildHello("notdiscord.com")),
		"other data":  makePacket(false, protoTCP, 443, 1, nil, []byte("hello there")),
		"other port":  makePacket(false, protoTCP, 80, 1, nil, buildHello("discord.com")),
		"voice media": makePacket(false, protoUDP, 50001, 0, nil, append([]byte{0x90, 0x78}, make([]byte, 100)...)),
		"broken":      {0x45, 0, 0, 200, 1, 2, 3},
	}
	for name, raw := range inputs {
		w := newWire(t, testStrategies[0])
		w.handle(raw)
		if len(w.sent) != 1 || w.sent[0].Built || !bytes.Equal(w.sent[0].Data, raw) {
			t.Errorf("%s: was changed", name)
		}
	}
}

func TestNoStrategyPassesEverything(t *testing.T) {
	w := newWire(t, testStrategies[0])
	w.proc.SetStrategy(nil)
	raw := makePacket(false, protoTCP, 443, 1, nil, buildHello("discord.com"))
	w.handle(raw)
	if len(w.sent) != 1 || !bytes.Equal(w.sent[0].Data, raw) {
		t.Fatal("packet was changed")
	}
}

func TestAnIncompleteHelloIsReleased(t *testing.T) {
	w := newWire(t, testStrategies[0])
	first := segments(false, largeHello("discord.com", 1700), 1, 1400, nil)[0]
	w.handle(first)
	select {
	case <-w.ch:
	case <-time.After(2 * time.Second):
		t.Fatal("the packet got stuck")
	}
	w.proc.Close()
	if len(w.sent) != 1 || !bytes.Equal(w.sent[0].Data, first) {
		t.Fatalf("want the original packet, got %d packets", len(w.sent))
	}
}

func TestClosingReleasesHeldPackets(t *testing.T) {
	w := newWire(t, testStrategies[0])
	w.handle(segments(false, largeHello("discord.com", 1700), 1, 1400, nil)[0])
	w.proc.Close()
	if len(w.sent) != 1 {
		t.Fatalf("got %d packets", len(w.sent))
	}
}

func TestARetransmittedHelloIsCoveredAgain(t *testing.T) {
	w := newWire(t, testStrategies[1])
	raw := makePacket(false, protoTCP, 443, 1, nil, buildHello("discord.com"))
	w.handle(raw)
	before := len(w.sent)
	w.handle(raw)
	if before != 2 || len(w.sent) != 4 || !w.sent[2].Built {
		t.Fatalf("got %d then %d packets", before, len(w.sent))
	}
}

func TestAReusedPortStartsOver(t *testing.T) {
	w := newWire(t, testStrategies[1])
	w.handle(makePacket(false, protoTCP, 443, 1, nil, buildHello("example.com")))
	w.handle(makePacket(false, protoTCP, 443, 900000, nil, buildHello("discord.com")))
	if len(w.sent) != 3 {
		t.Fatalf("got %d packets", len(w.sent))
	}
}

func TestFlowTableIsBounded(t *testing.T) {
	w := newWire(t, testStrategies[1])
	hello := buildHello("example.com")
	for i := 0; i < maxFlows*2; i++ {
		raw := makePacket(false, protoTCP, 443, 1, nil, hello)
		binary.BigEndian.PutUint32(raw[12:], uint32(i))
		w.handle(raw)
		select {
		case <-w.ch:
		default:
		}
	}
	if len(w.proc.flows) > maxFlows+1 {
		t.Fatalf("%d flows", len(w.proc.flows))
	}
}

func TestQUICInitialKeysMatchRFC9001(t *testing.T) {
	dcid, _ := hex.DecodeString("8394c8f03e515708")
	keys, err := clientInitialKeys(quicV1, dcid)
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(keys.iv); got != "fa044b2f42a3fd3b46fb255c" {
		t.Fatalf("iv %s", got)
	}
	sample, _ := hex.DecodeString("d1b1c98dd7689fb8ec11d242b123dc9b")
	var mask [16]byte
	keys.header.Encrypt(mask[:], sample)
	if got := hex.EncodeToString(mask[:5]); got != "437b9aec36" {
		t.Fatalf("mask %s", got)
	}
}

func TestQUICIsMatchedByName(t *testing.T) {
	for _, version := range []uint32{quicV1, quicV2} {
		for host, want := range map[string]int{"cdn.discord.com": 1 + quicFakes, "example.com": 1} {
			datagram, err := sealInitial(version, buildHello(host, "h3")[recordHeader:])
			if err != nil {
				t.Fatal(err)
			}
			raw := makePacket(false, protoUDP, 443, 0, nil, datagram)
			w := newWire(t, Strategy{Fake: true, MD5: true, QUICTTL: 5})
			w.handle(raw)
			if len(w.sent) != want || !bytes.Equal(w.sent[len(w.sent)-1].Data, raw) {
				t.Fatalf("version %x %s: %d packets", version, host, len(w.sent))
			}
			for _, o := range w.sent[:want-1] {
				checkChecksums(t, o.Data)
				if o.Data[8] != 5 {
					t.Fatal("a QUIC fake would reach the server")
				}
			}
		}
	}
}

func TestCryptoFramesArriveInAnyOrder(t *testing.T) {
	hello := buildHello("discord.com", "h3")[recordHeader:]
	random := rand.New(rand.NewSource(1))
	cuts := []int{0, len(hello)}
	for i := 0; i < 9; i++ {
		cuts = append(cuts, 1+random.Intn(len(hello)-1))
	}
	sort.Ints(cuts)
	var frames [][]byte
	for i := 1; i < len(cuts); i++ {
		frame := []byte{0x01, 0x06}
		frame = binary.BigEndian.AppendUint16(frame, uint16(cuts[i-1])|0x4000)
		frame = binary.BigEndian.AppendUint16(frame, uint16(cuts[i]-cuts[i-1])|0x4000)
		frames = append(frames, append(frame, hello[cuts[i-1]:cuts[i]]...))
	}
	random.Shuffle(len(frames), func(i, j int) { frames[i], frames[j] = frames[j], frames[i] })
	var stream cryptoStream
	for i, frame := range frames {
		if stream.complete() {
			t.Fatalf("complete after %d of %d frames", i, len(frames))
		}
		stream.addFrames(frame)
	}
	if !stream.complete() || !bytes.Equal(stream.message(), hello) {
		t.Fatal("hello was not restored")
	}
}

func TestVoiceSetupIsCovered(t *testing.T) {
	discovery := make([]byte, discoveryLength)
	binary.BigEndian.PutUint32(discovery, discoveryHeader)
	stun := make([]byte, 20)
	stun[1] = 1
	binary.BigEndian.PutUint32(stun[4:], stunCookie)
	for name, data := range map[string][]byte{"discovery": discovery, "stun": stun} {
		for _, port := range []uint16{19294, 19344, 50000, 50100} {
			w := newWire(t, Strategy{})
			w.handle(makePacket(false, protoUDP, port, 0, nil, data))
			if len(w.sent) != voiceFakes+1 {
				t.Errorf("%s on %d: %d packets", name, port, len(w.sent))
			}
		}
	}
}

func TestHostsMatchSubdomains(t *testing.T) {
	hosts := NewHosts([]string{" Discord.com ", "rbxcdn.com.", ""})
	for name, want := range map[string]bool{
		"discord.com": true, "CDN.Discord.com": true, "a.b.rbxcdn.com.": true,
		"notdiscord.com": false, "com": false, "": false, "discord.com.evil.net": false,
	} {
		if hosts.Match(name) != want {
			t.Errorf("%q: want %v", name, want)
		}
	}
}

func FuzzHandle(f *testing.F) {
	f.Add(makePacket(false, protoTCP, 443, 1, nil, buildHello("discord.com")))
	datagram, _ := sealInitial(quicV1, buildHello("discord.com")[recordHeader:])
	f.Add(makePacket(true, protoUDP, 443, 1, nil, datagram))
	f.Fuzz(func(t *testing.T, raw []byte) {
		for _, s := range testStrategies {
			p := NewProcessor(NewHosts([]string{"discord.com"}), NewMemory(), func([]Out) {})
			p.SetStrategy(&s)
			p.Handle([][]byte{raw, raw}, make([]Meta, 2))
			p.Close()
		}
	})
}

func FuzzParsers(f *testing.F) {
	f.Add(buildHello("discord.com")[recordHeader:])
	f.Fuzz(func(t *testing.T, b []byte) {
		if name, ok := findServerName(b); ok && (name.start >= name.end || name.end > len(b)) {
			t.Fatalf("bad span %v", name)
		}
		var stream cryptoStream
		stream.addFrames(b)
		stream.message()
	})
}

func BenchmarkPassThrough(b *testing.B) {
	p := NewProcessor(NewHosts([]string{"discord.com"}), NewMemory(), func([]Out) {})
	p.SetStrategy(&testStrategies[0])
	raw := [][]byte{makePacket(false, protoTCP, 443, 1, nil, make([]byte, 1400))}
	metas := make([]Meta, 1)
	b.ReportAllocs()
	for b.Loop() {
		p.Handle(raw, metas)
	}
}

func BenchmarkHello(b *testing.B) {
	p := NewProcessor(NewHosts([]string{"discord.com"}), NewMemory(), func([]Out) {})
	p.SetStrategy(&testStrategies[0])
	raw := [][]byte{makePacket(false, protoTCP, 443, 1, nil, buildHello("discord.com"))}
	metas := make([]Meta, 1)
	src := uint32(0)
	b.ReportAllocs()
	for b.Loop() {
		src++
		binary.BigEndian.PutUint32(raw[0][12:], src)
		p.Handle(raw, metas)
	}
}

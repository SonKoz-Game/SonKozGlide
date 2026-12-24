package desync

import (
	"encoding/binary"
	"net/netip"
	"sync"
	"time"
)

const (
	holdTimeout  = 40 * time.Millisecond
	flowLifetime = 30 * time.Second
	sweepEvery   = 5 * time.Second
	maxFlows     = 4096

	// A filter that answers does so at once, one that drops leaves the client
	// repeating itself.
	resetWindow    = 5 * time.Second
	silentResends  = 2
	progressWindow = 5 * time.Second
	answerWindow   = 2 * time.Second

	quicFakes  = 2
	voiceFakes = 6

	stunCookie          = 0x2112A442
	discoveryHeader     = 0x00010046
	discoveryLength     = 74
	voiceFakeLength     = 64
	stunHeaderLength    = 20
	httpsPort           = 443
	voiceLow1, voiceUp1 = 19294, 19344
	voiceLow2, voiceUp2 = 50000, 50100
)

// Meta is what the driver needs to send a packet; it is opaque here.
type Meta [80]byte

// Out is one packet to send. Built packets carry checksums made here.
type Out struct {
	Data  []byte
	Meta  Meta
	Built bool
}

type held struct {
	raw  []byte
	meta Meta
}

type flow struct {
	born    time.Time
	stream  cryptoStream
	held    []held
	timer   *time.Timer
	decided bool

	start uint32
	total int
	sent  int
	apply bool
	host  span

	name    string
	listed  bool
	resends int
	// settled means nothing more can be learned from the flow: the server
	// answered, or its failure has been counted.
	settled bool
}

// Stats counts what the processor did since it was created.
type Stats struct {
	Packets, TCP, QUIC, Voice, TimedOut, Learned, Spared uint64
}

// Processor turns captured packets into the packets to send instead.
type Processor struct {
	send func([]Out)

	mu       sync.Mutex
	hosts    Hosts
	memory   *Memory
	progress time.Time // when a server last answered
	strategy *Strategy
	// strategyID outlives the strategy, which is nil between two sessions.
	strategyID string
	flows      map[flowKey]*flow
	pending    map[string]*flow // unanswered covered connections by host
	swept      time.Time
	out        []Out
	stats      Stats
	closed     bool

	fakeHello []byte
	fakeQUIC  []byte
}

// NewProcessor returns a processor that passes everything through until a
// strategy is set. Sites in hosts are always covered. Others are covered from
// the start if the strategy suits any server, except those memory knows to
// have trouble with it; otherwise only once they turn out to be blocked. send is never called concurrently.
func NewProcessor(hosts Hosts, memory *Memory, send func([]Out)) *Processor {
	hello := buildHello(fakeHost, "h2", "http/1.1")
	quicHello := buildHello(fakeHost, "h3")
	p := &Processor{
		send:      send,
		hosts:     hosts,
		memory:    memory,
		flows:     make(map[flowKey]*flow),
		pending:   make(map[string]*flow),
		fakeHello: hello,
	}
	if len(quicHello) > recordHeader {
		p.fakeQUIC, _ = sealInitial(quicV1, quicHello[recordHeader:])
	}
	return p
}

// SetStrategy replaces the strategy for connections that start from now on;
// nil passes everything through.
func (p *Processor) SetStrategy(s *Strategy) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if s != nil && p.strategyID != s.ID {
		p.strategyID = s.ID
		p.memory.Forgive()
		clear(p.pending)
	}
	p.strategy = s
}

func (p *Processor) Stats() Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stats
}

// Close sends whatever is still held back, unchanged.
func (p *Processor) Close() {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, f := range p.flows {
		p.release(f)
	}
	p.flush()
	p.closed = true
}

// Handle processes packets captured together, in order. raw is only read
// during the call.
func (p *Processor) Handle(raw [][]byte, metas []Meta) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return
	}
	now := time.Now()
	if now.Sub(p.swept) > sweepEvery || len(p.flows) > maxFlows {
		p.sweep(now)
	}
	for i, b := range raw {
		p.stats.Packets++
		pkt, ok := parsePacket(b)
		if !ok || p.strategy == nil {
			p.pass(b, metas[i])
			continue
		}
		switch {
		case pkt.proto == protoTCP && pkt.srcPort() == httpsPort && pkt.flags()&flagRST != 0:
			p.handleReset(pkt, metas[i], now)
		case pkt.proto == protoTCP && pkt.dstPort() == httpsPort:
			p.handleTCP(pkt, metas[i], now)
		case pkt.proto == protoUDP && pkt.dstPort() == httpsPort:
			p.handleQUIC(pkt, metas[i], now)
		case pkt.proto == protoUDP && isVoicePort(pkt.dstPort()):
			p.handleVoice(pkt, metas[i])
		default:
			p.pass(b, metas[i])
		}
	}
	p.flush()
}

func isVoicePort(port uint16) bool {
	return port >= voiceLow1 && port <= voiceUp1 || port >= voiceLow2 && port <= voiceUp2
}

func (p *Processor) pass(raw []byte, meta Meta) {
	p.out = append(p.out, Out{Data: raw, Meta: meta})
}

func (p *Processor) emit(data []byte, meta Meta) {
	p.out = append(p.out, Out{Data: data, Meta: meta, Built: true})
}

func (p *Processor) flush() {
	if len(p.out) > 0 {
		p.send(p.out)
		clear(p.out)
		p.out = p.out[:0]
	}
}

// sweep forgets old flows. When too many are open it forgets all that hold
// nothing back; such a connection merely continues untouched.
func (p *Processor) sweep(now time.Time) {
	p.swept = now
	full := len(p.flows) > maxFlows
	for key, f := range p.flows {
		if now.Sub(f.born) > flowLifetime || full && f.decided {
			p.release(f)
			delete(p.flows, key)
		}
	}
	for host, f := range p.pending {
		if now.Sub(f.born) > flowLifetime {
			delete(p.pending, host)
		}
	}
}

// release sends the held packets as they came.
func (p *Processor) release(f *flow) {
	f.decided = true
	if f.timer != nil {
		f.timer.Stop()
		f.timer = nil
	}
	for _, h := range f.held {
		p.pass(h.raw, h.meta)
	}
	f.held = nil
}

// hold keeps a packet until the rest of the ClientHello shows up. If it does
// not, the packets leave unchanged rather than getting stuck.
func (p *Processor) hold(f *flow, pkt packet, meta Meta) {
	f.held = append(f.held, held{raw: append([]byte(nil), pkt.raw...), meta: meta})
	if f.timer != nil {
		return
	}
	f.timer = time.AfterFunc(holdTimeout, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if f.decided || p.closed {
			return
		}
		p.stats.TimedOut++
		p.release(f)
		p.flush()
	})
}

func (p *Processor) handleTCP(pkt packet, meta Meta, now time.Time) {
	data := pkt.data()
	if len(data) == 0 || pkt.flags()&(flagSYN|flagRST) != 0 {
		p.pass(pkt.raw, meta)
		return
	}

	key := pkt.key()
	f := p.flows[key]
	offset := 0
	if f != nil {
		offset = int(int32(pkt.seq() - f.start))
	}
	if f == nil || offset < 0 || offset >= f.total {
		answered := f != nil && f.decided && offset >= f.total
		if answered {
			p.answered(f, now)
		}
		total := helloRecordLength(data)
		if total == 0 {
			p.pass(pkt.raw, meta)
			return
		}
		if f != nil {
			p.release(f)
		}
		f = &flow{born: now, start: pkt.seq(), total: total, settled: answered}
		p.flows[key] = f
		offset = 0
	}

	if f.decided {
		if offset == 0 {
			p.repeated(f, now)
		}
		if f.apply {
			p.sendSegment(f, pkt, meta, offset)
		} else {
			p.pass(pkt.raw, meta)
		}
		return
	}

	f.stream.add(uint64(offset), data)
	record := f.stream.message()
	if len(record) > recordHeader {
		if name, ok := findServerName(record[recordHeader:]); ok {
			f.host = span{name.start + recordHeader, name.end + recordHeader}
			f.name = string(record[f.host.start:f.host.end])
			f.listed = p.hosts.Match(f.name)
			p.reopened(f, now)
			f.apply = p.covers(f.name, pkt)
			p.watch(f)
			p.decideTCP(f, pkt, meta, offset)
			return
		}
	}
	if len(record) >= f.total || offset+len(data) >= f.total {
		p.decideTCP(f, pkt, meta, offset)
		return
	}
	p.hold(f, pkt, meta)
}

// covers reports whether the connection of pkt, which goes to host, gets
// changed. Unlisted hosts on the local network are left alone: no filter is in
// between, and they are near enough for a fake to reach them.
func (p *Processor) covers(host string, pkt packet) bool {
	if p.hosts.Match(host) {
		return true
	}
	_, dst := pkt.addresses()
	return host != "" && !isLocal(dst) && p.memory.Covers(host, p.strategy.Universal())
}

// sharedSpace is used behind carrier NAT and by some VPNs.
var sharedSpace = netip.MustParsePrefix("100.64.0.0/10")

func isLocal(addr netip.Addr) bool {
	return addr.IsPrivate() || addr.IsLinkLocalUnicast() || addr.IsLoopback() || sharedSpace.Contains(addr)
}

// answered notes that the server replied to the ClientHello of f.
func (p *Processor) answered(f *flow, now time.Time) {
	p.progress = now
	if f.settled {
		return
	}
	f.settled = true
	delete(p.pending, f.name)
	if f.apply && !f.listed {
		p.memory.Worked(f.name)
	}
}

// failed draws the conclusion from a ClientHello that got no answer; cut tells
// a reset from silence.
func (p *Processor) failed(f *flow, cut bool) {
	f.settled = true
	delete(p.pending, f.name)
	switch {
	case f.name == "" || f.listed:
	case f.apply:
		if p.memory.Failed(f.name, cut) {
			p.stats.Spared++
		}
	case p.memory.Learn(f.name):
		p.stats.Learned++
		f.apply = true
	}
}

// reopened looks at the previous covered connection to the site f goes to. If
// the server never answered it properly, for instance because it ended the
// connection with an error, covering may not suit the site. A closed tab looks
// the same, so this counts less than a reset, and only while the line is up.
func (p *Processor) reopened(f *flow, now time.Time) {
	if f.listed || f.name == "" {
		return
	}
	if last := p.pending[f.name]; last != nil && now.Sub(last.born) > answerWindow {
		if p.progress.After(last.born) {
			p.failed(last, false)
		}
		delete(p.pending, f.name)
	}
}

// watch remembers f until its server answers.
func (p *Processor) watch(f *flow) {
	if !f.apply || f.listed || p.pending[f.name] != nil {
		return
	}
	if len(p.pending) >= maxFlows {
		clear(p.pending)
	}
	p.pending[f.name] = f
}

// handleReset sees connections that were cut.
func (p *Processor) handleReset(pkt packet, meta Meta, now time.Time) {
	key := pkt.key()
	key.src, key.dst = key.dst, key.src
	if f := p.flows[key]; f != nil && f.decided && !f.settled && now.Sub(f.born) < resetWindow {
		p.failed(f, true)
	}
	p.pass(pkt.raw, meta)
}

// repeated sees a ClientHello sent again. If other servers answer meanwhile,
// the line is up and something drops this one.
func (p *Processor) repeated(f *flow, now time.Time) {
	f.resends++
	if f.settled || f.resends < silentResends || p.progress.Before(f.born.Add(-progressWindow)) {
		return
	}
	p.failed(f, false)
}

func (p *Processor) decideTCP(f *flow, pkt packet, meta Meta, offset int) {
	if !f.apply {
		p.release(f)
		p.pass(pkt.raw, meta)
		return
	}
	p.stats.TCP++
	waiting := f.held
	f.held = nil
	p.release(f)
	for _, h := range waiting {
		if early, ok := parsePacket(h.raw); ok {
			p.sendSegment(f, early, h.meta, int(int32(early.seq()-f.start)))
		}
	}
	p.sendSegment(f, pkt, meta, offset)
}

// sendSegment sends one segment of a ClientHello. The fake goes out before the
// first one, and again before a retransmission.
func (p *Processor) sendSegment(f *flow, pkt packet, meta Meta, offset int) {
	s := p.strategy
	data := pkt.data()
	end := offset + len(data)
	fresh := f.sent == 0
	again := offset < f.sent
	f.sent = max(f.sent, end)

	if s.Fake && (fresh || again) {
		fake := fit(pkt, freshHello(p.fakeHello), s.guard())
		p.emit(pkt.tcpSegment(f.start, fake, true, s.guard()), meta)
	}

	var cuts []int
	for _, at := range s.cuts(f.stream.data, f.host) {
		if at > offset && at < end {
			cuts = append(cuts, at)
		}
	}
	if len(cuts) == 0 {
		p.pass(pkt.raw, meta)
		return
	}

	pieces := make([]span, 0, len(cuts)+1)
	from := offset
	for _, at := range cuts {
		pieces = append(pieces, span{from, at})
		from = at
	}
	pieces = append(pieces, span{from, end})
	if len(pkt.raw) > usualMTU {
		pieces = shorten(pieces, safeSegment)
	}
	if s.Reverse {
		for i, j := 0, len(pieces)-1; i < j; i, j = i+1, j-1 {
			pieces[i], pieces[j] = pieces[j], pieces[i]
		}
	}

	for _, piece := range pieces {
		body := data[piece.start-offset : piece.end-offset]
		seq := f.start + uint32(piece.start)
		var cover []byte
		switch {
		case s.FakePieces:
			cover = fit(pkt, randomBytes(len(body)), s.guard())
		case s.FakeName && piece.start < f.host.end && piece.end > f.host.start:
			cover = fakeName(len(body))
		}
		if cover != nil {
			p.emit(pkt.tcpSegment(seq, cover, false, s.guard()), meta)
		}
		if s.Overlap > 0 && piece.start == 0 {
			body = append(make([]byte, s.Overlap), body...)
			seq -= uint32(s.Overlap)
			body = fitOverlap(pkt, body, &seq, s.Overlap)
		}
		p.emit(pkt.tcpSegment(seq, body, piece.end == end, guard{}), meta)
		if cover != nil {
			p.emit(pkt.tcpSegment(seq, cover, false, s.guard()), meta)
		}
	}
}

const (
	usualMTU    = 1500
	safeSegment = 1360
)

// shorten cuts pieces of a segment that the network card was meant to divide;
// what goes out through the driver is not divided any more.
func shorten(pieces []span, limit int) []span {
	var out []span
	for _, piece := range pieces {
		for piece.end-piece.start > limit {
			out = append(out, span{piece.start, piece.start + limit})
			piece.start += limit
		}
		out = append(out, piece)
	}
	return out
}

// room is how much data a segment built from pkt may carry.
func room(pkt packet, extra int) int {
	return max(len(pkt.raw), 1280) - pkt.payload - extra
}

// fit cuts fake data so the packet stays within what the path carries.
func fit(pkt packet, data []byte, g guard) []byte {
	extra := 0
	if g.md5 {
		extra = 20
	}
	return data[:min(len(data), room(pkt, extra))]
}

// fitOverlap drops garbage from the front until the segment fits.
func fitOverlap(pkt packet, body []byte, seq *uint32, garbage int) []byte {
	excess := min(len(body)-(usualMTU-pkt.payload), garbage)
	if excess <= 0 {
		return body
	}
	*seq += uint32(excess)
	return body[excess:]
}

// fakeName makes a host name of exactly n bytes.
func fakeName(n int) []byte {
	const tail = ".google.com"
	name := randomBytes(n)
	for i := range name {
		name[i] = 'a' + name[i]%26
	}
	if n > len(tail) {
		copy(name[n-len(tail):], tail)
	}
	return name
}

func (p *Processor) handleQUIC(pkt packet, meta Meta, now time.Time) {
	key := pkt.key()
	f := p.flows[key]
	if f != nil && f.decided {
		p.pass(pkt.raw, meta)
		return
	}
	if f == nil {
		f = &flow{born: now}
	}
	frames, err := openInitial(pkt.data())
	if err != nil {
		p.release(f)
		p.pass(pkt.raw, meta)
		return
	}
	p.flows[key] = f
	f.stream.addFrames(frames)

	msg := f.stream.message()
	name, found := findServerName(msg)
	if !found && !f.stream.complete() {
		p.hold(f, pkt, meta)
		return
	}
	if found && p.fakeQUIC != nil && p.covers(string(msg[name.start:name.end]), pkt) {
		p.stats.QUIC++
		for i := 0; i < quicFakes; i++ {
			p.emit(pkt.udpDatagram(p.fakeQUIC, p.strategy.QUICTTL), meta)
		}
	}
	p.release(f)
	p.pass(pkt.raw, meta)
}

// handleVoice covers the packets that open a Discord voice connection. The
// server is reached by address, so there is no name to match.
func (p *Processor) handleVoice(pkt packet, meta Meta) {
	data := pkt.data()
	discovery := len(data) == discoveryLength && binary.BigEndian.Uint32(data) == discoveryHeader
	stun := len(data) >= stunHeaderLength && data[0]&0xC0 == 0 && binary.BigEndian.Uint32(data[4:]) == stunCookie
	if discovery || stun {
		p.stats.Voice++
		fake := pkt.udpDatagram(make([]byte, voiceFakeLength), 0)
		for i := 0; i < voiceFakes; i++ {
			p.emit(fake, meta)
		}
	}
	p.pass(pkt.raw, meta)
}

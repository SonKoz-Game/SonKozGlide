// Package desync rewrites the first packets of a connection so that a DPI box
// on the path cannot read which site it goes to. It works on raw IP packets
// and knows nothing about the driver that delivers them.
package desync

import (
	"encoding/binary"
	"net/netip"
)

const (
	protoTCP = 6
	protoUDP = 17

	tcpOptEnd = 0
	tcpOptNop = 1
	tcpOptMD5 = 19
	md5OptLen = 18

	flagFIN = 0x01
	flagSYN = 0x02
	flagRST = 0x04
	flagPSH = 0x08
)

// packet is a parsed view into a raw IPv4 or IPv6 packet.
type packet struct {
	raw     []byte
	v6      bool
	proto   byte
	l4      int
	payload int
}

type flowKey struct {
	src, dst netip.AddrPort
	proto    byte
}

// PacketLength returns the total length the IP header announces, or 0.
func PacketLength(b []byte) int {
	if len(b) < 20 {
		return 0
	}
	n := 0
	switch b[0] >> 4 {
	case 4:
		n = int(binary.BigEndian.Uint16(b[2:]))
	case 6:
		n = 40 + int(binary.BigEndian.Uint16(b[4:]))
	}
	if n < 20 || n > len(b) {
		return 0
	}
	return n
}

func parsePacket(b []byte) (packet, bool) {
	n := PacketLength(b)
	if n == 0 {
		return packet{}, false
	}
	p := packet{raw: b[:n]}
	switch b[0] >> 4 {
	case 4:
		p.l4 = int(b[0]&0x0F) * 4
		p.proto = b[9]
		if p.l4 < 20 || binary.BigEndian.Uint16(b[6:])&0x3FFF != 0 {
			return packet{}, false
		}
	case 6:
		p.v6 = true
		p.l4 = 40
		p.proto = b[6]
	}
	switch p.proto {
	case protoTCP:
		if p.l4+20 > n {
			return packet{}, false
		}
		header := int(p.raw[p.l4+12]>>4) * 4
		p.payload = p.l4 + header
		if header < 20 || p.payload > n {
			return packet{}, false
		}
	case protoUDP:
		p.payload = p.l4 + 8
		if p.payload > n {
			return packet{}, false
		}
	default:
		return packet{}, false
	}
	return p, true
}

func (p packet) data() []byte    { return p.raw[p.payload:] }
func (p packet) seq() uint32     { return binary.BigEndian.Uint32(p.raw[p.l4+4:]) }
func (p packet) flags() byte     { return p.raw[p.l4+13] }
func (p packet) dstPort() uint16 { return binary.BigEndian.Uint16(p.raw[p.l4+2:]) }
func (p packet) options() []byte { return p.raw[p.l4+20 : p.payload] }
func (p packet) srcPort() uint16 { return binary.BigEndian.Uint16(p.raw[p.l4:]) }
func (p packet) addresses() (netip.Addr, netip.Addr) {
	if p.v6 {
		return netip.AddrFrom16([16]byte(p.raw[8:24])), netip.AddrFrom16([16]byte(p.raw[24:40]))
	}
	return netip.AddrFrom4([4]byte(p.raw[12:16])), netip.AddrFrom4([4]byte(p.raw[16:20]))
}

func (p packet) key() flowKey {
	src, dst := p.addresses()
	return flowKey{
		src:   netip.AddrPortFrom(src, p.srcPort()),
		dst:   netip.AddrPortFrom(dst, p.dstPort()),
		proto: p.proto,
	}
}

// guard is what keeps a fake segment from being accepted by the real server.
type guard struct {
	ttl    uint8
	md5    bool
	badSeq bool
}

const (
	badSeqOffset uint32 = 10000
	badAckOffset uint32 = 66000
)

// tcpSegment builds a copy of p that carries data at the given sequence.
func (p packet) tcpSegment(seq uint32, data []byte, push bool, g guard) []byte {
	options := p.options()
	if g.md5 {
		options = withMD5(options)
	}
	header := 20 + len(options)
	out := make([]byte, p.l4+header+len(data))
	copy(out, p.raw[:p.l4+20])
	copy(out[p.l4+20:], options)
	copy(out[p.l4+header:], data)

	tcp := out[p.l4:]
	tcp[12] = byte(header/4)<<4 | tcp[12]&0x0F
	tcp[13] &^= flagFIN | flagPSH
	if push {
		tcp[13] |= p.flags() & (flagFIN | flagPSH)
	}
	if g.badSeq {
		seq -= badSeqOffset
		ack := binary.BigEndian.Uint32(tcp[8:])
		binary.BigEndian.PutUint32(tcp[8:], ack-badAckOffset)
	}
	binary.BigEndian.PutUint32(tcp[4:], seq)
	p.finish(out, g.ttl)
	return out
}

func (p packet) udpDatagram(data []byte, ttl uint8) []byte {
	out := make([]byte, p.payload+len(data))
	copy(out, p.raw[:p.payload])
	copy(out[p.payload:], data)
	binary.BigEndian.PutUint16(out[p.l4+4:], uint16(8+len(data)))
	p.finish(out, ttl)
	return out
}

// finish sets lengths, hop limit and checksums. A ttl of 0 keeps the original.
func (p packet) finish(out []byte, ttl uint8) {
	if p.v6 {
		binary.BigEndian.PutUint16(out[4:], uint16(len(out)-40))
		if ttl != 0 {
			out[7] = ttl
		}
	} else {
		binary.BigEndian.PutUint16(out[2:], uint16(len(out)))
		if ttl != 0 {
			out[8] = ttl
		}
		out[10], out[11] = 0, 0
		binary.BigEndian.PutUint16(out[10:], ^fold(sum(out[:p.l4], 0)))
	}

	at := p.l4 + 16
	if p.proto == protoUDP {
		at = p.l4 + 6
	}
	out[at], out[at+1] = 0, 0
	check := transportChecksum(out, p.l4, p.v6, p.proto)
	if p.proto == protoUDP && check == 0 {
		check = 0xFFFF
	}
	binary.BigEndian.PutUint16(out[at:], check)
}

func transportChecksum(b []byte, l4 int, v6 bool, proto byte) uint16 {
	addresses := b[12:20]
	if v6 {
		addresses = b[8:40]
	}
	total := sum(addresses, uint32(proto)+uint32(len(b)-l4))
	return ^fold(sum(b[l4:], total))
}

func sum(b []byte, total uint32) uint32 {
	for ; len(b) >= 2; b = b[2:] {
		total += uint32(b[0])<<8 | uint32(b[1])
	}
	if len(b) == 1 {
		total += uint32(b[0]) << 8
	}
	return total
}

func fold(total uint32) uint16 {
	for total > 0xFFFF {
		total = total>>16 + total&0xFFFF
	}
	return uint16(total)
}

// withMD5 appends a TCP MD5 signature option. Servers that share no key drop
// such a segment, while a DPI box usually reads it like any other. Options
// that would not leave room for it are dropped, which a fake can afford.
func withMD5(options []byte) []byte {
	kept := options
	if len(kept)+20 > 40 {
		kept = nil
	}
	out := make([]byte, 0, 40)
	out = append(out, kept...)
	out = append(out, tcpOptMD5, md5OptLen)
	out = append(out, randomBytes(16)...)
	return append(out, tcpOptNop, tcpOptNop)
}

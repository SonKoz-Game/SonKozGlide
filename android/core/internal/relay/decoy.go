package relay

import (
	"crypto/rand"
	"encoding/binary"
	"net"
)

const decoyHost = "www.google.com"

// Decoy returns the first n bytes of a ClientHello for an unrelated site,
// padded so that it ends exactly there when n allows it.
func Decoy(n int) []byte {
	extension := func(kind int, body ...byte) []byte {
		out := binary.BigEndian.AppendUint16(nil, uint16(kind))
		out = binary.BigEndian.AppendUint16(out, uint16(len(body)))
		return append(out, body...)
	}

	name := []byte{0, byte(len(decoyHost) + 3), 0, 0, byte(len(decoyHost))}
	extensions := extension(0, append(name, decoyHost...)...)

	var secret [64]byte
	rand.Read(secret[:])
	body := []byte{3, 3}
	body = append(body, secret[:32]...)
	body = append(body, 32)
	body = append(body, secret[32:]...)
	body = append(body, 0, 6, 0x13, 1, 0x13, 2, 0xC0, 0x2F, 1, 0)

	const headers = 5 + 4
	if room := n - headers - len(body) - 2 - len(extensions); room >= 11 {
		extensions = append(extensions, extension(43, 4, 3, 4, 3, 3)...)
		room -= 9
		if room >= 4 {
			extensions = append(extensions, extension(21, make([]byte, room-4)...)...)
		}
	}
	body = binary.BigEndian.AppendUint16(body, uint16(len(extensions)))
	body = append(body, extensions...)

	out := binary.BigEndian.AppendUint16([]byte{0x16, 3, 1}, uint16(len(body)+4))
	out = append(out, 1, 0, byte(len(body)>>8), byte(len(body)))
	out = append(out, body...)
	if len(out) < n {
		out = append(out, make([]byte, n-len(out))...)
	}
	return out[:n]
}

const (
	voiceFakes      = 6
	voiceFakeLength = 64
	discoveryLength = 74
	discoveryHeader = 0x00010046
	stunCookie      = 0x2112A442
)

// IsVoicePort reports whether Discord voice servers listen on port.
func IsVoicePort(port uint16) bool {
	return port >= 19294 && port <= 19344 || port >= 50000 && port <= 50100
}

// VoiceConn sends meaningless datagrams ahead of those that open a Discord
// voice connection, which is what gets them past the filter.
type VoiceConn struct{ net.Conn }

func (c VoiceConn) Write(b []byte) (int, error) {
	if opensVoice(b) {
		fake := make([]byte, voiceFakeLength)
		for range voiceFakes {
			_, _ = c.Conn.Write(fake)
		}
	}
	return c.Conn.Write(b)
}

func opensVoice(b []byte) bool {
	if len(b) == discoveryLength && binary.BigEndian.Uint32(b) == discoveryHeader {
		return true
	}
	return len(b) >= 20 && b[0]&0xC0 == 0 && binary.BigEndian.Uint32(b[4:]) == stunCookie
}

package desync

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"errors"
)

const (
	quicV1 = 0x00000001
	quicV2 = 0x6b3343cf

	quicMinInitial = 1200
	quicSample     = 16
	quicTag        = 16
	maxCrypto      = 16 * 1024
)

var (
	quicSaltV1 = []byte{0x38, 0x76, 0x2c, 0xf7, 0xf5, 0x59, 0x34, 0xb3, 0x4d, 0x17, 0x9a, 0xe6, 0xa4, 0xc8, 0x0c, 0xad, 0xcc, 0xbb, 0x7f, 0x0a}
	quicSaltV2 = []byte{0x0d, 0xed, 0xe3, 0xde, 0xf7, 0x00, 0xa6, 0xdb, 0x81, 0x93, 0x81, 0xbe, 0x6e, 0x26, 0x9d, 0xcb, 0xf9, 0xbd, 0x2e, 0xd9}

	errNotInitial = errors.New("not a QUIC client Initial")
)

type quicKeys struct {
	aead   cipher.AEAD
	iv     []byte
	header cipher.Block
}

func clientInitialKeys(version uint32, dcid []byte) (quicKeys, error) {
	salt, prefix := quicSaltV1, "quic "
	if version == quicV2 {
		salt, prefix = quicSaltV2, "quicv2 "
	}
	initial, err := hkdf.Extract(sha256.New, dcid, salt)
	if err != nil {
		return quicKeys{}, err
	}
	expand := func(secret []byte, label string, size int) []byte {
		if err != nil {
			return nil
		}
		var out []byte
		out, err = hkdf.Expand(sha256.New, secret, hkdfLabel(label, size), size)
		return out
	}
	secret := expand(initial, "client in", 32)
	key := expand(secret, prefix+"key", 16)
	iv := expand(secret, prefix+"iv", 12)
	hp := expand(secret, prefix+"hp", 16)
	if err != nil {
		return quicKeys{}, err
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return quicKeys{}, err
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return quicKeys{}, err
	}
	header, err := aes.NewCipher(hp)
	return quicKeys{aead: aead, iv: iv, header: header}, err
}

func hkdfLabel(label string, size int) string {
	label = "tls13 " + label
	b := []byte{byte(size >> 8), byte(size), byte(len(label))}
	b = append(b, label...)
	return string(append(b, 0))
}

func (k quicKeys) nonce(number uint64) []byte {
	nonce := append([]byte(nil), k.iv...)
	for i := 0; i < 8; i++ {
		nonce[len(nonce)-1-i] ^= byte(number >> (8 * i))
	}
	return nonce
}

func readVarint(b []byte) (uint64, int) {
	if len(b) == 0 {
		return 0, 0
	}
	size := 1 << (b[0] >> 6)
	if len(b) < size {
		return 0, 0
	}
	value := uint64(b[0] & 0x3F)
	for _, c := range b[1:size] {
		value = value<<8 | uint64(c)
	}
	return value, size
}

// openInitial decrypts the client Initial at the start of a datagram and
// returns its frames.
func openInitial(datagram []byte) ([]byte, error) {
	if len(datagram) < 7 || datagram[0]&0xC0 != 0xC0 {
		return nil, errNotInitial
	}
	version := binary.BigEndian.Uint32(datagram[1:])
	kind := datagram[0] >> 4 & 3
	if !(version == quicV1 && kind == 0) && !(version == quicV2 && kind == 1) {
		return nil, errNotInitial
	}

	pos := 5
	next := func() []byte {
		if pos >= len(datagram) {
			pos = len(datagram) + 1
			return nil
		}
		size := int(datagram[pos])
		pos++
		if size > 20 || pos+size > len(datagram) {
			pos = len(datagram) + 1
			return nil
		}
		pos += size
		return datagram[pos-size : pos]
	}
	dcid := next()
	next()
	if pos >= len(datagram) {
		return nil, errNotInitial
	}
	token, n := readVarint(datagram[pos:])
	if n == 0 || token > uint64(len(datagram)) {
		return nil, errNotInitial
	}
	pos += n + int(token)
	if pos >= len(datagram) {
		return nil, errNotInitial
	}
	length, n := readVarint(datagram[pos:])
	pos += n
	if n == 0 || length < 4+quicSample || length > uint64(len(datagram)-pos) {
		return nil, errNotInitial
	}

	keys, err := clientInitialKeys(version, dcid)
	if err != nil {
		return nil, err
	}
	var mask [aes.BlockSize]byte
	keys.header.Encrypt(mask[:], datagram[pos+4:pos+4+quicSample])
	first := datagram[0] ^ mask[0]&0x0F
	numberSize := int(first&3) + 1

	header := append([]byte(nil), datagram[:pos+numberSize]...)
	header[0] = first
	number := uint64(0)
	for i := 0; i < numberSize; i++ {
		header[pos+i] ^= mask[1+i]
		number = number<<8 | uint64(header[pos+i])
	}
	return keys.aead.Open(nil, keys.nonce(number), datagram[pos+numberSize:pos+int(length)], header)
}

// cryptoStream puts CRYPTO frames back in order. Browsers scatter a
// ClientHello over many frames and more than one datagram.
type cryptoStream struct {
	data []byte
	have []span
}

func (c *cryptoStream) add(offset uint64, b []byte) {
	if len(b) == 0 || offset+uint64(len(b)) > maxCrypto {
		return
	}
	piece := span{int(offset), int(offset) + len(b)}
	if piece.end > len(c.data) {
		c.data = append(c.data, make([]byte, piece.end-len(c.data))...)
	}
	copy(c.data[piece.start:], b)

	merged := c.have[:0:0]
	for _, s := range c.have {
		if s.end < piece.start || s.start > piece.end {
			merged = append(merged, s)
			continue
		}
		piece.start = min(piece.start, s.start)
		piece.end = max(piece.end, s.end)
	}
	c.have = append(merged, piece)
}

// message returns the contiguous beginning of the stream.
func (c *cryptoStream) message() []byte {
	for _, s := range c.have {
		if s.start == 0 {
			return c.data[:s.end]
		}
	}
	return nil
}

func (c *cryptoStream) complete() bool {
	msg := c.message()
	if len(msg) < handshakeHeader {
		return false
	}
	return len(msg) >= handshakeHeader+int(msg[1])<<16+int(msg[2])<<8+int(msg[3])
}

func (c *cryptoStream) addFrames(frames []byte) {
	for len(frames) > 0 {
		kind := frames[0]
		frames = frames[1:]
		varint := func() uint64 {
			value, n := readVarint(frames)
			if n == 0 {
				frames = nil
				return 0
			}
			frames = frames[n:]
			return value
		}
		switch kind {
		case 0x00, 0x01:
		case 0x02, 0x03:
			varint()
			varint()
			ranges := varint()
			varint()
			for i := uint64(0); i < ranges && len(frames) > 0; i++ {
				varint()
				varint()
			}
			if kind == 0x03 {
				varint()
				varint()
				varint()
			}
		case 0x06:
			offset, size := varint(), varint()
			if size > uint64(len(frames)) {
				return
			}
			c.add(offset, frames[:size])
			frames = frames[size:]
		default:
			return
		}
	}
}

// sealInitial builds a client Initial datagram around a ClientHello message.
func sealInitial(version uint32, hello []byte) ([]byte, error) {
	dcid := randomBytes(8)
	keys, err := clientInitialKeys(version, dcid)
	if err != nil {
		return nil, err
	}
	const numberSize = 4
	first := byte(0xC0)
	if version == quicV2 {
		first = 0xD0
	}
	header := binary.BigEndian.AppendUint32([]byte{first | numberSize - 1}, version)
	header = append(header, byte(len(dcid)))
	header = append(header, dcid...)
	header = append(header, 0, 0)

	frames := []byte{0x06, 0x00}
	frames = binary.BigEndian.AppendUint16(frames, uint16(len(hello))|0x4000)
	frames = append(frames, hello...)
	overhead := len(header) + 2 + numberSize + quicTag
	if pad := quicMinInitial - overhead - len(frames); pad > 0 {
		frames = append(frames, make([]byte, pad)...)
	}
	header = binary.BigEndian.AppendUint16(header, uint16(numberSize+len(frames)+quicTag)|0x4000)
	pos := len(header)
	header = append(header, 0, 0, 0, 0)

	out := keys.aead.Seal(append([]byte(nil), header...), keys.nonce(0), frames, header)
	var mask [aes.BlockSize]byte
	keys.header.Encrypt(mask[:], out[pos+4:pos+4+quicSample])
	out[0] ^= mask[0] & 0x0F
	for i := 0; i < numberSize; i++ {
		out[pos+i] ^= mask[1+i]
	}
	return out, nil
}

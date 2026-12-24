package desync

// Position names a place in a ClientHello to cut at.
type Position int

const (
	// AfterFirstByte cuts behind the first byte of the record.
	AfterFirstByte Position = iota
	// MiddleOfDomain cuts the second-level domain of the host name in two.
	MiddleOfDomain
)

// Strategy says how a ClientHello and a QUIC Initial are sent.
type Strategy struct {
	ID string

	// Fake sends a harmless ClientHello ahead of the real one. It carries the
	// same sequence number, so whatever reads it takes it for the real thing.
	Fake bool
	// Split cuts the real ClientHello, Reverse sends the pieces last to first.
	Split   []Position
	Reverse bool
	// FakePieces surrounds every piece with garbage of the same size.
	FakePieces bool
	// FakeName does the same for the host name alone.
	FakeName bool
	// Overlap puts this many garbage bytes in front of the first piece, below
	// the sequence number the server expects.
	Overlap int

	// TTL, MD5 and BadSeq keep fakes away from the server.
	TTL    uint8
	MD5    bool
	BadSeq bool

	// QUICTTL limits how far fake QUIC packets travel.
	QUICTTL uint8
}

// SendsFakes reports whether TCP fakes are part of the strategy.
func (s Strategy) SendsFakes() bool { return s.Fake || s.FakePieces || s.FakeName }

// Guarded reports whether something stops the fakes from being accepted.
func (s Strategy) Guarded() bool { return s.TTL != 0 || s.MD5 || s.BadSeq }

// Universal reports whether the strategy can be used on any site. Fakes that
// expire on the way reach no server. Many servers ignore a segment with an MD5
// signature or a bad sequence number, but some large sites do not.
func (s Strategy) Universal() bool { return s.Overlap == 0 && (s.TTL != 0 || !s.SendsFakes()) }

func (s Strategy) guard() guard { return guard{ttl: s.TTL, md5: s.MD5, badSeq: s.BadSeq} }

// cuts returns the sorted cut offsets inside record, whose name is at host.
func (s Strategy) cuts(record []byte, host span) []int {
	if s.FakeName {
		return []int{host.start, host.end}
	}
	var out []int
	for _, position := range s.Split {
		at := 1
		if position == MiddleOfDomain {
			at = middleOfDomain(record, host)
		}
		if at > 0 && (len(out) == 0 || at > out[len(out)-1]) {
			out = append(out, at)
		}
	}
	return out
}

// middleOfDomain points into "discord" of "cdn.discord.com".
func middleOfDomain(record []byte, host span) int {
	end := host.end
	for end > host.start && record[end-1] != '.' {
		end--
	}
	if end == host.start {
		return (host.start + host.end) / 2
	}
	end--
	start := end
	for start > host.start && record[start-1] != '.' {
		start--
	}
	return start + (end-start)/2
}

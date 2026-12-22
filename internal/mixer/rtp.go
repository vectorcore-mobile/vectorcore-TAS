package mixer

import (
	"encoding/binary"
	"errors"
	"time"
)

var errPacket = errors.New("mixer: not a usable packet")

// packet is an RTP packet (RFC 3550 §5.1).
type packet struct {
	pt      uint8
	seq     uint16
	ts      uint32
	ssrc    uint32
	payload []byte
}

const rtpHeader = 12

// parseRTP reads a packet, with the checks of RFC 3550 §A.1.
func parseRTP(b []byte) (packet, error) {
	if len(b) < rtpHeader || b[0]>>6 != 2 {
		return packet{}, errPacket
	}
	p := packet{pt: b[1] & 0x7f, seq: binary.BigEndian.Uint16(b[2:]),
		ts: binary.BigEndian.Uint32(b[4:]), ssrc: binary.BigEndian.Uint32(b[8:])}
	rest := b[rtpHeader:]
	if n := 4 * int(b[0]&15); n <= len(rest) {
		rest = rest[n:]
	} else {
		return packet{}, errPacket
	}
	if b[0]&0x10 != 0 { // §5.3.1 — the length counts 32-bit words after the first
		if len(rest) < 4 {
			return packet{}, errPacket
		}
		n := 4 + 4*int(binary.BigEndian.Uint16(rest[2:]))
		if n > len(rest) {
			return packet{}, errPacket
		}
		rest = rest[n:]
	}
	if b[0]&0x20 != 0 {
		if len(rest) == 0 {
			return packet{}, errPacket
		}
		n := int(rest[len(rest)-1])
		if n == 0 || n > len(rest) {
			return packet{}, errPacket
		}
		rest = rest[:len(rest)-n]
	}
	p.payload = rest
	return p, nil
}

// appendRTP writes the header; the payload follows it.
func (p packet) appendRTP(b []byte) []byte {
	b = append(b, 2<<6, p.pt)
	b = binary.BigEndian.AppendUint16(b, p.seq)
	b = binary.BigEndian.AppendUint32(b, p.ts)
	b = binary.BigEndian.AppendUint32(b, p.ssrc)
	return append(b, p.payload...)
}

// reception is what RFC 3550 §6.4.1 reports about a source, computed as in
// §A.3 and §A.8.
type reception struct {
	ssrc                         uint32
	base, max                    uint16
	cycles                       uint32
	received                     uint32
	expectedPrior, receivedPrior uint32
	transit                      int32
	jitter                       float64
	lastSR                       uint32 // middle 32 bits of the NTP time in the last SR
	lastSRAt                     time.Time
}

func (r *reception) packet(p packet, now uint32) {
	if r.received == 0 || p.ssrc != r.ssrc {
		*r = reception{ssrc: p.ssrc, base: p.seq, max: p.seq, transit: int32(now - p.ts)}
	}
	if d := p.seq - r.max; d < 1<<15 { // ahead, or the same
		if p.seq < r.max {
			r.cycles += 1 << 16
		}
		r.max = p.seq
	}
	r.received++
	transit := int32(now - p.ts)
	d := float64(transit - r.transit)
	r.transit = transit
	r.jitter += (max(d, -d) - r.jitter) / 16
}

func (r *reception) expected() uint32 { return r.cycles + uint32(r.max) - uint32(r.base) + 1 }

// lost is the cumulative number of packets lost, which can be negative.
func (r *reception) lost() int32 { return int32(r.expected() - r.received) }

// report writes a report block (§6.4.1).
func (r *reception) report(b []byte, now time.Time) []byte {
	expected := r.expected()
	exp, rec := expected-r.expectedPrior, r.received-r.receivedPrior
	r.expectedPrior, r.receivedPrior = expected, r.received
	fraction := uint32(0)
	if lost := int32(exp - rec); exp != 0 && lost > 0 {
		fraction = min(uint32(lost)<<8/exp, 255)
	}
	b = binary.BigEndian.AppendUint32(b, r.ssrc)
	b = binary.BigEndian.AppendUint32(b, fraction<<24|uint32(min(max(r.lost(), -1<<23), 1<<23-1))&0xffffff)
	b = binary.BigEndian.AppendUint32(b, r.cycles+uint32(r.max))
	b = binary.BigEndian.AppendUint32(b, uint32(r.jitter))
	delay := uint32(0) // DLSR: 0 when there was no SR
	if r.lastSR != 0 {
		delay = uint32(now.Sub(r.lastSRAt) * 65536 / time.Second)
	}
	b = binary.BigEndian.AppendUint32(b, r.lastSR)
	return binary.BigEndian.AppendUint32(b, delay)
}

// RTCP packet types (RFC 3550 §12.1).
const (
	rtcpSR   = 200
	rtcpRR   = 201
	rtcpSDES = 202
	rtcpBYE  = 203
)

// ntp is RFC 3550 §4: seconds since 1900 and their fraction.
func ntp(t time.Time) uint64 {
	const from1900 = 2208988800
	return uint64(t.Unix()+from1900)<<32 | uint64(t.Nanosecond())<<32/1e9
}

// closeRTCP fills in the length of the packet that starts at from: 32-bit
// words minus one (§6.4.1).
func closeRTCP(b []byte, from int) []byte {
	binary.BigEndian.PutUint16(b[from+2:], uint16((len(b)-from)/4-1))
	return b
}

// sender is what an SR says about our own stream.
type sender struct {
	ssrc, ts        uint32 // ts goes with the time of the report
	packets, octets uint32
	cname           string
}

// compound makes an RTCP packet: SR or RR first, SDES with CNAME always
// (§6.1), then BYE when bye is set (§6.6).
func (s sender) compound(r *reception, bye bool, now time.Time) []byte {
	count := byte(0)
	if r != nil {
		count = 1
	}
	var b []byte
	if s.packets > 0 {
		b = append(b, 2<<6|count, rtcpSR, 0, 0)
		b = binary.BigEndian.AppendUint32(b, s.ssrc)
		b = binary.BigEndian.AppendUint64(b, ntp(now))
		b = binary.BigEndian.AppendUint32(b, s.ts)
		b = binary.BigEndian.AppendUint32(b, s.packets)
		b = binary.BigEndian.AppendUint32(b, s.octets)
	} else {
		b = append(b, 2<<6|count, rtcpRR, 0, 0)
		b = binary.BigEndian.AppendUint32(b, s.ssrc)
	}
	if r != nil {
		b = r.report(b, now)
	}
	b = closeRTCP(b, 0)

	at := len(b)
	b = append(b, 2<<6|1, rtcpSDES, 0, 0)
	b = binary.BigEndian.AppendUint32(b, s.ssrc)
	b = append(b, 1, byte(len(s.cname))) // §6.5.1
	b = append(b, s.cname...)
	b = append(b, 0) // §6.5 — ends the items, then padding to 32 bits
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	b = closeRTCP(b, at)
	if bye {
		at = len(b)
		b = append(b, 2<<6|1, rtcpBYE, 0, 0)
		b = closeRTCP(binary.BigEndian.AppendUint32(b, s.ssrc), at)
	}
	return b
}

// senderReport looks for an SR in a compound packet, with the checks of
// RFC 3550 §A.2. It returns the middle 32 bits of its NTP time.
func senderReport(b []byte) (ssrc, middle uint32, sr bool, err error) {
	if len(b) < 8 || b[0]>>6 != 2 || b[0]&0x20 != 0 || b[1] != rtcpSR && b[1] != rtcpRR {
		return 0, 0, false, errPacket
	}
	for rest := b; len(rest) > 0; {
		if len(rest) < 4 || rest[0]>>6 != 2 {
			return 0, 0, false, errPacket
		}
		n := 4 * (int(binary.BigEndian.Uint16(rest[2:])) + 1)
		if n > len(rest) {
			return 0, 0, false, errPacket
		}
		if rest[1] == rtcpSR && n >= 28 && !sr {
			ssrc, middle, sr = binary.BigEndian.Uint32(rest[4:]), uint32(binary.BigEndian.Uint64(rest[8:])>>16), true
		}
		rest = rest[n:]
	}
	return ssrc, middle, sr, nil
}

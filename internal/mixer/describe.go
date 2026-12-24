package mixer

import (
	"bytes"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"vectorcore-tas/internal/sdp"
)

// The descriptions (SDP) of our side: one audio stream, "b=" for each stream,
// the DTMF format last in the "m=" line (TS 24.147 §6.3.2, for conferences).

// bandwidth is b=AS (RFC 4566 §5.8, kbit/s with IP, UDP and RTP headers): 160
// octets of audio and 40 of headers (IPv4), or 60 (IPv6), 50 times a second.
func bandwidth(a netip.Addr) int {
	if a.Is4() {
		return 80
	}
	return 88
}

// dtmf is the payload type we offer telephone events with: a dynamic one
// (RFC 3551 §3).
const dtmf = 101

// Description is the state of our side of one call's descriptions.
type Description struct {
	id      uint64
	version uint64
	last    string
}

// describe finishes a description. RFC 3264 §8 — the version in "o=" goes up by
// one when anything has changed, and only then.
func (s *Description) describe(addr netip.Addr, media string) []byte {
	if s.version == 0 {
		s.id, s.version = uint64(time.Now().Unix()), 1
	} else if media != s.last {
		s.version++
	}
	s.last = media
	family := "IP4"
	if !addr.Is4() {
		family = "IP6"
	}
	return fmt.Appendf(nil, "v=0\r\no=- %d %d IN %s %s\r\ns=-\r\nc=IN %s %s\r\nt=0 0\r\n%s",
		s.id, s.version, family, addr, family, addr, media)
}

// Offer is our own offer: HD first.
func (s *Description) Offer(addr netip.Addr, port uint16) []byte {
	var m strings.Builder
	list := []Codec{G722, PCMU, PCMA}
	fmt.Fprintf(&m, "m=audio %d RTP/AVP", port)
	for _, c := range list {
		fmt.Fprintf(&m, " %d", c.PayloadType())
	}
	fmt.Fprintf(&m, " %d\r\nb=AS:%d\r\n", dtmf, bandwidth(addr))
	for _, c := range list {
		fmt.Fprintf(&m, "a=rtpmap:%d %s/8000\r\n", c.PayloadType(), c.Name())
	}
	fmt.Fprintf(&m, "a=rtpmap:%d telephone-event/8000\r\na=fmtp:%d 0-15\r\na=ptime:20\r\na=sendrecv\r\n", dtmf, dtmf)
	return s.describe(addr, m.String())
}

var errAudio = errors.New("no audio stream with G722, PCMU or PCMA")

// choice is the audio stream used in a description of the other side.
type choice struct {
	index  int
	stream Stream
	event  string  // payload type of telephone-event/8000, or ""
	also   []Codec // every codec of ours in it, under its static type
	dir    string  // the direction in our answer
}

// choose takes the first usable audio stream, and the best codec in it.
func choose(media []sdp.Media) (choice, error) {
	for i, m := range media {
		if m.Type != "audio" || m.Port == 0 || m.Proto != "RTP/AVP" || !m.Addr.IsValid() {
			continue
		}
		c, found := choice{index: i}, false
		for _, f := range m.Formats() {
			pt, err := strconv.ParseUint(f.PT, 10, 7)
			if err != nil {
				continue
			}
			if strings.EqualFold(f.Name, "telephone-event") && f.Rate == "8000" && c.event == "" {
				c.event, c.stream.Event = f.PT, uint8(pt)
			}
			for _, k := range []Codec{G722, PCMA, PCMU} {
				if !strings.EqualFold(f.Name, k.Name()) || f.Rate != "8000" {
					continue
				}
				if uint8(pt) == k.PayloadType() {
					c.also = append(c.also, k)
				}
				// HD comes first; between the others the other side's order
				// decides (RFC 3264 §6.1).
				if !found || k == G722 && c.stream.Codec != G722 {
					c.stream.Codec, c.stream.PayloadType, found = k, uint8(pt), true
				}
			}
		}
		if !found {
			continue
		}
		c.stream.Remote = netip.AddrPortFrom(m.Addr, m.Port)
		if m.RTCPPort != 0 && m.RTCPAddr.IsValid() {
			c.stream.RemoteRTCP = netip.AddrPortFrom(m.RTCPAddr, m.RTCPPort)
		}
		// RFC 3264 §6.1 — our direction mirrors theirs; §8.4 — 0.0.0.0 is the
		// old hold. Whoever holds us (sendonly) is not mixed in: hold music does
		// not belong in a conference (RFC 4575 §5.7.3 on-hold), and a phone that
		// holds sends nothing, which must not count as a lost party.
		held := m.Addr.IsUnspecified()
		c.dir = map[string]string{"sendonly": "recvonly", "recvonly": "sendonly", "inactive": "inactive"}[m.Direction]
		if c.dir == "" {
			c.dir = "sendrecv"
		}
		c.stream.Receive = m.Direction == "sendrecv" && !held
		c.stream.Send = (m.Direction == "sendrecv" || m.Direction == "recvonly") && !held
		return c, nil
	}
	return choice{}, errAudio
}

// ReadAnswer reads the answer to our offer. It may accept several codecs of our offer.
func ReadAnswer(body []byte) (Stream, error) {
	media, err := sdp.Parse(body)
	if err != nil {
		return Stream{}, err
	}
	c, err := choose(media)
	c.stream.Also = c.also
	return c.stream, err
}

// Answer answers an offer: the audio stream chosen, every other one refused
// (RFC 3264 §6). more, if not nil, gives further lines for the chosen one.
func (s *Description) Answer(offer []byte, addr netip.Addr, port uint16, more func(sdp.Media) []string) (Stream, []byte, error) {
	media, err := sdp.Parse(offer)
	if err != nil {
		return Stream{}, nil, err
	}
	c, err := choose(media)
	if err != nil {
		return Stream{}, nil, err
	}
	var b bytes.Buffer
	for i, m := range media {
		if i != c.index {
			// The port is 0; the rest of the "m=" line stays.
			f := strings.Fields(m.Line)
			f[1] = "0"
			b.WriteString(strings.Join(f, " ") + "\r\n")
			continue
		}
		pt := c.stream.PayloadType
		fmt.Fprintf(&b, "m=audio %d RTP/AVP %d", port, pt)
		if c.event != "" {
			b.WriteString(" " + c.event)
		}
		fmt.Fprintf(&b, "\r\nb=AS:%d\r\na=rtpmap:%d %s/8000\r\n", bandwidth(addr), pt, c.stream.Codec.Name())
		if c.event != "" {
			fmt.Fprintf(&b, "a=rtpmap:%s telephone-event/8000\r\na=fmtp:%s 0-15\r\n", c.event, c.event)
		}
		b.WriteString("a=ptime:20\r\na=" + c.dir + "\r\n")
		if more != nil {
			for _, l := range more(m) {
				b.WriteString(l + "\r\n")
			}
		}
	}
	return c.stream, s.describe(addr, b.String()), nil
}

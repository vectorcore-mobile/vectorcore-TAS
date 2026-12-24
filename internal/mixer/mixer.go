// Package mixer mixes the audio of a conference: it receives RTP from each
// party, and sends each party the sum of the others. It is the mixer of
// RFC 3550 §7.1, for the audio codecs G.722, PCMA and PCMU. It can play
// recordings too (Room.Play), and give what one party says and the keys it
// presses (Party.Hear, Party.Keys). It knows nothing about SIP; Description makes and
// reads the session descriptions (SDP) for it.
//
// CSRC lists are not sent. RFC 3550 §7.1 allows that, and §7.3 asks a mixer
// that sends them to forward the parties' CNAMEs as well, which can identify a
// party that wants to stay unnamed (TS 24.605 §4.6.3, §4.6.5).
package mixer

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"sync"
	"sync/atomic"
	"time"
)

const frame = 20 * time.Millisecond

// rtcpInterval is the least time between two reports (RFC 3550 §6.2). With two
// members in each session and 5 % of 64 kbit/s, the calculated interval is
// always less.
const rtcpInterval = 5 * time.Second

// Config configures a Mixer. Every field is required.
type Config struct {
	Address     netip.Addr // where the parties send to
	PortMin     uint16     // range of UDP ports: an even one for RTP, the next for RTCP
	PortMax     uint16
	JitterDelay time.Duration // audio held back to even out arrival times
	JitterMax   time.Duration // the most held; older audio is dropped
	RTPTimeout  time.Duration // a party that should send but does not is lost after this
}

// Validate reports every problem at once.
func (c Config) Validate() error {
	var errs []error
	if !c.Address.IsValid() || c.Address.IsUnspecified() || c.Address.IsMulticast() {
		errs = append(errs, errors.New("the media address must be one of this host's addresses"))
	}
	if c.PortMin < 1024 || c.PortMin%2 != 0 || c.PortMax%2 != 1 || c.PortMax <= c.PortMin {
		errs = append(errs, errors.New("the media ports must start at an even port from 1024 up and end at a higher, odd one"))
	}
	if c.JitterDelay < 0 || c.JitterDelay%frame != 0 {
		errs = append(errs, errors.New("the jitter delay must be a multiple of 20ms"))
	}
	if c.JitterMax < c.JitterDelay+2*frame || c.JitterMax > 2*time.Second {
		errs = append(errs, errors.New("the jitter maximum must be at least the jitter delay plus 40ms, and at most 2s"))
	}
	if c.RTPTimeout < time.Second {
		errs = append(errs, errors.New("the RTP timeout must be at least 1s"))
	}
	return errors.Join(errs...)
}

// ErrNoPorts means that every port pair is in use.
var ErrNoPorts = errors.New("mixer: no free port pair")

// ErrClosed means that the room or party is gone.
var ErrClosed = errors.New("mixer: closed")

// Mixer owns the ports.
type Mixer struct {
	cfg  Config
	log  *slog.Logger
	next atomic.Uint32 // port pair to try next
}

// New creates a Mixer.
func New(cfg Config, log *slog.Logger) (*Mixer, error) {
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	m := &Mixer{cfg: cfg, log: log}
	m.next.Store(random32())
	return m, nil
}

func random32() uint32 {
	var b [4]byte
	rand.Read(b[:])
	return binary.BigEndian.Uint32(b[:])
}

// listen opens a port pair: RTP on an even port, RTCP on the next one
// (RFC 3550 §11).
func (m *Mixer) listen() (rtp, rtcp *net.UDPConn, err error) {
	pairs := (uint32(m.cfg.PortMax) - uint32(m.cfg.PortMin) + 1) / 2
	for range pairs {
		port := m.cfg.PortMin + uint16(2*(m.next.Add(1)%pairs))
		rtp, err = net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.AddrPortFrom(m.cfg.Address, port)))
		if err != nil {
			continue
		}
		rtcp, err = net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.AddrPortFrom(m.cfg.Address, port+1)))
		if err == nil {
			return rtp, rtcp, nil
		}
		rtp.Close()
	}
	return nil, nil, fmt.Errorf("%w (last: %v)", ErrNoPorts, err)
}

// Room is one conference.
type Room struct {
	m    *Mixer
	stop chan struct{}
	done chan struct{}

	mu      sync.Mutex
	closed  bool
	parties []*Party
	play    *playing
}

// NewRoom starts an empty conference. Close ends it.
func (m *Mixer) NewRoom() *Room {
	r := &Room{m: m, stop: make(chan struct{}), done: make(chan struct{})}
	go r.run()
	return r
}

// Close removes every party and stops the mixing.
func (r *Room) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	parties := r.parties
	r.mu.Unlock()
	for _, p := range parties {
		p.Close()
	}
	close(r.stop)
	<-r.done
}

// run is the room's clock.
func (r *Room) run() {
	defer close(r.done)
	next := time.Now().Add(frame)
	t := time.NewTimer(frame)
	defer t.Stop()
	for {
		select {
		case <-r.stop:
			return
		case <-t.C:
		}
		now := time.Now()
		if now.Sub(next) > r.m.cfg.JitterMax {
			// The host stood still. The parties' buffers cannot fill the gap.
			r.m.log.Warn("conference mixer fell behind", "by", now.Sub(next))
			next = now
		}
		for !next.After(now) {
			r.mix(now)
			next = next.Add(frame)
		}
		t.Reset(time.Until(next))
	}
}

// mix handles 20 ms.
func (r *Room) mix(now time.Time) {
	r.mu.Lock()
	parties := append([]*Party(nil), r.parties...)
	r.mu.Unlock()
	// ITU-T G.722 §I.7: the sum is made of linear samples.
	var sum [frameSamples]int32
	ended := r.recording(&sum)
	for _, p := range parties {
		p.hear()
		if p.heard {
			for i, v := range p.in {
				sum[i] += int32(v)
			}
		}
	}
	for _, p := range parties {
		var out [frameSamples]int16
		for i, v := range sum {
			if p.heard {
				v -= int32(p.in[i])
			}
			out[i] = int16(min(max(v, math.MinInt16), math.MaxInt16))
		}
		p.speak(&out, now)
	}
	if ended != nil {
		go ended()
	}
}

// Stream is what was negotiated with a party.
type Stream struct {
	Codec       Codec
	PayloadType uint8
	// Also are further codecs the party may send with, under their static
	// payload types.
	Also       []Codec
	Event      uint8          // payload type of telephone events (RFC 4733); 0: none
	Remote     netip.AddrPort // RTP
	RemoteRTCP netip.AddrPort // not valid: no RTCP is sent
	Send       bool           // the party hears the conference
	Receive    bool           // the conference hears the party
}

// Party is one party's audio. The room's clock is the only user of heard, in.
type Party struct {
	r         *Room
	rtp, rtcp *net.UDPConn
	port      uint16
	lost      func()
	heard     bool
	in        [frameSamples]int16
	key       keys // used by the RTP reader only

	mu       sync.Mutex
	closed   bool
	on       bool
	pressed  func(key byte)
	listener func(audio []int16)
	s        Stream
	code     coder
	dec      coder // for what comes in: code, or one of Stream.Also
	decPT    uint8
	jit      jitter
	rec      reception
	out      packet
	packets  uint32
	octets   uint32
	received uint64
	refused  uint64
	missing  uint64
	alive    time.Time // last sign of life, or since when one is expected
	told     bool
	report   time.Time // when the next RTCP is due
	cname    string
	start    time.Time
}

// Add opens ports for a new party. Nothing is sent or heard before Set. lost
// is called once, on its own goroutine, when a party that should send has been
// silent on the network for RTPTimeout.
func (r *Room) Add(lost func()) (*Party, error) {
	rtp, rtcp, err := r.m.listen()
	if err != nil {
		return nil, err
	}
	now := time.Now()
	c := r.m.cfg
	p := &Party{r: r, rtp: rtp, rtcp: rtcp, lost: lost, start: now, cname: c.Address.String(),
		port: rtp.LocalAddr().(*net.UDPAddr).AddrPort().Port(),
		jit:  newJitter(octets(c.JitterDelay), octets(c.JitterMax)),
		// RFC 3550 §5.1 — random first values; §8 — a random SSRC.
		out: packet{seq: uint16(random32()), ts: random32(), ssrc: random32()}}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		rtp.Close()
		rtcp.Close()
		return nil, ErrClosed
	}
	r.parties = append(r.parties, p)
	go p.read(rtp, p.gotRTP)
	go p.read(rtcp, p.gotRTCP)
	return p, nil
}

func octets(d time.Duration) int { return int(d / frame * frameOctets) }

// Port is the local RTP port.
func (p *Party) Port() uint16 { return p.port }

// Set starts the party's audio, or changes it (hold, new address or codec).
func (p *Party) Set(s Stream) error {
	if !s.Remote.IsValid() || s.Remote.Port() == 0 {
		return errors.New("mixer: no address to send to")
	}
	s.Remote = netip.AddrPortFrom(s.Remote.Addr().Unmap(), s.Remote.Port())
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.closed {
		return ErrClosed
	}
	now := time.Now()
	if !p.on || s.Codec != p.s.Codec {
		p.code = newCoder(s.Codec)
		p.dec, p.decPT = p.code, s.PayloadType
		p.jit = newJitter(p.jit.delay, p.jit.size)
	}
	if !p.on {
		p.scheduleReport(now, 0.5) // §6.2 — half the time before the first one
	}
	if !p.on || s.Receive && !p.s.Receive {
		p.alive = now
	}
	p.s, p.on = s, true
	return nil
}

// scheduleReport is RFC 3550 §6.3.1: 0.5 to 1.5 times the interval, divided by
// e-3/2.
func (p *Party) scheduleReport(now time.Time, scale float64) {
	f := (0.5 + float64(random32())/math.MaxUint32) / (math.E - 1.5) * scale
	p.report = now.Add(time.Duration(f * float64(rtcpInterval)))
}

// Close ends the party's audio, with an RTCP BYE (RFC 3550 §7.3).
func (p *Party) Close() {
	p.mu.Lock()
	if p.closed {
		p.mu.Unlock()
		return
	}
	p.closed = true
	if p.on {
		p.sendReport(time.Now(), true)
	}
	p.mu.Unlock()
	p.rtp.Close()
	p.rtcp.Close()
	r := p.r
	r.mu.Lock()
	defer r.mu.Unlock()
	var rest []*Party
	for _, q := range r.parties {
		if q != p {
			rest = append(rest, q)
		}
	}
	r.parties = rest
}

// Stats are a party's counters.
type Stats struct {
	Codec    string
	Received uint64 // RTP packets used
	Refused  uint64 // packets from elsewhere, or not readable
	Late     uint64
	Missing  uint64 // 20 ms frames there was no audio for
	Sent     uint64
	Lost     int64         // on the network, as reported in RTCP
	Jitter   time.Duration // RFC 3550 §6.4.1
}

// Stats returns the counters.
func (p *Party) Stats() Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	s := Stats{Received: p.received, Refused: p.refused, Late: p.jit.late, Missing: p.missing,
		Sent: uint64(p.packets), Jitter: time.Duration(p.rec.jitter * float64(time.Second) / 8000)}
	if p.on {
		s.Codec = p.s.Codec.Name()
	}
	if p.rec.received > 0 {
		s.Lost = int64(p.rec.lost())
	}
	return s
}

func (p *Party) read(c *net.UDPConn, got func([]byte, netip.Addr, time.Time)) {
	buf := make([]byte, 2048)
	for {
		n, from, err := c.ReadFromUDPAddrPort(buf)
		if errors.Is(err, net.ErrClosed) {
			return
		}
		if err != nil {
			continue // an ICMP error of an earlier packet
		}
		got(buf[:n], from.Addr().Unmap(), time.Now())
	}
}

// clock is the RTP clock for measuring arrival times (RFC 3550 §6.4.1).
func (p *Party) clock(now time.Time) uint32 {
	return uint32(now.Sub(p.start) * 8000 / time.Second)
}

// accepts reports whether audio with a payload type is negotiated, and gets
// ready for it when the party changes its codec (RFC 3264 §5.1, §6.1: any codec
// of the answer may come at any time).
func (p *Party) accepts(pt uint8) bool {
	if pt == p.decPT {
		return true
	}
	c, ok := p.s.Codec, pt == p.s.PayloadType
	for _, a := range p.s.Also {
		if a.PayloadType() == pt {
			c, ok = a, true
		}
	}
	if !ok {
		return false
	}
	p.dec, p.decPT = newCoder(c), pt
	if pt == p.s.PayloadType {
		p.dec = p.code
	}
	p.jit = newJitter(p.jit.delay, p.jit.size)
	return true
}

func (p *Party) gotRTP(b []byte, from netip.Addr, now time.Time) {
	k, err := parseRTP(b)
	var pressed []byte
	var tell func(byte)
	defer func() { // without the lock
		for _, v := range pressed {
			tell(v)
		}
	}()
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.on {
		return
	}
	// Only the address of the negotiation may speak. The port may differ:
	// nothing in RFC 3550 or RFC 3264 ties the source port to the SDP.
	if err != nil || from != p.s.Remote.Addr() {
		p.refused++
		return
	}
	p.alive = now
	// Telephone events (RFC 4733) are not part of the mix.
	if p.s.Event != 0 && k.pt == p.s.Event {
		if p.s.Receive && p.pressed != nil {
			pressed, tell = p.key.read(k), p.pressed
		}
		return
	}
	// RFC 3550 §5.1 — unknown payload types are ignored.
	if !p.s.Receive || !p.accepts(k.pt) {
		return
	}
	p.received++
	p.rec.packet(k, p.clock(now))
	p.jit.push(k.ssrc, k.ts, k.payload)
}

func (p *Party) gotRTCP(b []byte, from netip.Addr, now time.Time) {
	ssrc, middle, sr, err := senderReport(b)
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.on {
		return
	}
	if err != nil || from != p.s.Remote.Addr() && from != p.s.RemoteRTCP.Addr().Unmap() {
		p.refused++
		return
	}
	if sr && p.rec.received > 0 && ssrc == p.rec.ssrc {
		p.rec.lastSR, p.rec.lastSRAt = middle, now
	}
}

// hear takes the party's next 20 ms.
func (p *Party) hear() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.heard = false
	if !p.on || p.closed || !p.s.Receive {
		return
	}
	var b [frameOctets]byte
	if p.jit.pull(b[:]) {
		p.dec.decode(&p.in, b[:])
		p.heard = true
	} else if p.jit.started {
		p.missing++
	}
	if p.listener != nil {
		if !p.heard {
			p.in = [frameSamples]int16{}
		}
		p.listener(p.in[:])
	}
}

// speak sends the party its next 20 ms, and does what else is due.
func (p *Party) speak(v *[frameSamples]int16, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.on || p.closed {
		return
	}
	if p.s.Send {
		var b [frameOctets]byte
		p.code.encode(b[:], v)
		p.out.pt, p.out.payload = p.s.PayloadType, b[:]
		// Errors are not fatal: the far end may not listen yet (ICMP).
		_, _ = p.rtp.WriteToUDPAddrPort(p.out.appendRTP(make([]byte, 0, rtpHeader+frameOctets)), p.s.Remote)
		p.packets++
		p.octets += frameOctets
		p.out.seq++ // the marker bit stays 0: no silence suppression (RFC 3551 §4.1)
	}
	p.out.ts += frameOctets // time goes on during hold (RFC 3550 §5.1)
	if !now.Before(p.report) {
		p.sendReport(now, false)
		p.scheduleReport(now, 1)
	}
	if p.s.Receive && !p.told && now.Sub(p.alive) > p.r.m.cfg.RTPTimeout {
		p.told = true
		if p.lost != nil {
			go p.lost()
		}
	}
}

func (p *Party) sendReport(now time.Time, bye bool) {
	if !p.s.RemoteRTCP.IsValid() || p.s.RemoteRTCP.Port() == 0 {
		return
	}
	var r *reception
	if p.rec.received > 0 {
		r = &p.rec
	}
	b := sender{ssrc: p.out.ssrc, ts: p.out.ts, packets: p.packets, octets: p.octets, cname: p.cname}.compound(r, bye, now)
	_, _ = p.rtcp.WriteToUDPAddrPort(b, p.s.RemoteRTCP)
}

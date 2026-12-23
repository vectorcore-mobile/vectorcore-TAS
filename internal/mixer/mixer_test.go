package mixer

import (
	"errors"
	"log/slog"
	"net"
	"net/netip"
	"sync"
	"testing"
	"time"
)

var loopback = netip.MustParseAddr("127.0.0.1")

func testConfig() Config {
	return Config{Address: loopback, PortMin: 42000, PortMax: 42099, JitterDelay: 60 * time.Millisecond,
		JitterMax: 200 * time.Millisecond, RTPTimeout: time.Second}
}

func newTest(t *testing.T, cfg Config) *Mixer {
	t.Helper()
	m, err := New(cfg, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestConfigValidate(t *testing.T) {
	if err := testConfig().Validate(); err != nil {
		t.Error(err)
	}
	for name, change := range map[string]func(*Config){
		"no address": func(c *Config) { c.Address = netip.Addr{} },
		"0.0.0.0":    func(c *Config) { c.Address = netip.IPv4Unspecified() },
		"odd start":  func(c *Config) { c.PortMin++ },
		"even end":   func(c *Config) { c.PortMax-- },
		"reversed":   func(c *Config) { c.PortMin, c.PortMax = 50000, 40001 },
		"delay":      func(c *Config) { c.JitterDelay = 30 * time.Millisecond },
		"maximum":    func(c *Config) { c.JitterMax = c.JitterDelay },
		"timeout":    func(c *Config) { c.RTPTimeout = 0 },
	} {
		c := testConfig()
		change(&c)
		if c.Validate() == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// phone is a party's other end: it sends a tone and records what it hears.
type phone struct {
	t         *testing.T
	p         *Party
	rtp, rtcp *net.UDPConn
	codec     Codec
	hz        float64
	stop      chan struct{}
	wg        sync.WaitGroup

	mu    sync.Mutex
	heard []int16
	last  packet
	seqOK bool
	rtcps [][]byte
}

func udp(t *testing.T, a netip.Addr) *net.UDPConn {
	t.Helper()
	c, err := net.ListenUDP("udp", net.UDPAddrFromAddrPort(netip.AddrPortFrom(a, 0)))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func addrOf(c *net.UDPConn) netip.AddrPort { return c.LocalAddr().(*net.UDPAddr).AddrPort() }

func (h *phone) stream(send, receive bool) Stream {
	return Stream{Codec: h.codec, PayloadType: h.codec.PayloadType(), Remote: addrOf(h.rtp), RemoteRTCP: addrOf(h.rtcp),
		Send: send, Receive: receive}
}

func join(t *testing.T, r *Room, codec Codec, hz float64, lost func()) *phone {
	t.Helper()
	p, err := r.Add(lost)
	if err != nil {
		t.Fatal(err)
	}
	h := &phone{t: t, p: p, rtp: udp(t, loopback), rtcp: udp(t, loopback), codec: codec, hz: hz, stop: make(chan struct{}), seqOK: true}
	if err := p.Set(h.stream(true, true)); err != nil {
		t.Fatal(err)
	}
	dec, enc := newCoder(codec), newCoder(codec)
	// Made before the talker starts, so that a slow machine is not still at it
	// when the test listens. One second: every tone used repeats after it.
	in := tone(hz, 6000, 16000)
	h.wg.Go(func() { // the talker
		k := packet{pt: codec.PayloadType(), seq: 65530, ts: 1<<32 - 1000, ssrc: uint32(hz)}
		to := netip.AddrPortFrom(loopback, p.Port())
		tick := time.NewTicker(frame)
		defer tick.Stop()
		for i := 0; ; i++ {
			var b [frameOctets]byte
			enc.encode(b[:], (*[frameSamples]int16)(in[i*frameSamples%len(in):]))
			k.payload = b[:]
			h.rtp.WriteToUDPAddrPort(k.appendRTP(nil), to)
			k.seq++
			k.ts += frameOctets
			select {
			case <-h.stop:
				return
			case <-tick.C:
			}
		}
	})
	go func() {
		buf := make([]byte, 2048)
		for {
			n, _, err := h.rtp.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			k, err := parseRTP(buf[:n])
			if err != nil || k.pt != codec.PayloadType() || len(k.payload) != frameOctets {
				t.Errorf("bad packet from the mixer: %+v %v", k, err)
				return
			}
			var out [frameSamples]int16
			dec.decode(&out, k.payload)
			h.mu.Lock()
			if h.last.ssrc != 0 && (k.seq != h.last.seq+1 || k.ssrc != h.last.ssrc) {
				h.seqOK = false
			}
			h.last = k
			h.last.payload = nil
			h.heard = append(h.heard, out[:]...)
			h.mu.Unlock()
		}
	}()
	go func() {
		for {
			buf := make([]byte, 2048)
			n, _, err := h.rtcp.ReadFromUDPAddrPort(buf)
			if err != nil {
				return
			}
			h.mu.Lock()
			h.rtcps = append(h.rtcps, buf[:n])
			h.mu.Unlock()
		}
	}()
	t.Cleanup(h.quiet)
	return h
}

func (h *phone) quiet() {
	select {
	case <-h.stop:
	default:
		close(h.stop)
	}
	h.wg.Wait()
}

// levels listens for a while and gives the level of each tone.
func (h *phone) levels(hz ...float64) []float64 {
	h.mu.Lock()
	h.heard = nil
	h.mu.Unlock()
	time.Sleep(500 * time.Millisecond)
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]float64, len(hz))
	if len(h.heard) < 16*300 {
		return out // hardly anything: silence
	}
	for i, f := range hz {
		out[i] = power(h.heard, f, 16000)
	}
	return out
}

func TestConference(t *testing.T) {
	m := newTest(t, testConfig())
	r := m.NewRoom()
	defer r.Close()
	tones := []float64{400, 1000, 1700}
	hd := join(t, r, G722, tones[0], nil)
	hd2 := join(t, r, G722, 5000, nil) // what only HD carries
	alaw := join(t, r, PCMA, tones[1], nil)
	ulaw := join(t, r, PCMU, tones[2], nil)
	all := []*phone{hd, hd2, alaw, ulaw}
	time.Sleep(200 * time.Millisecond)

	check := func(what string, h *phone, want ...bool) { // 400, 5000, 1000, 1700 Hz
		t.Helper()
		for i, l := range h.levels(400, 5000, 1000, 1700) {
			if want[i] && (l < 4800 || l > 7200) || !want[i] && l > 300 {
				t.Errorf("%s: tone %d at level %.0f, heard should be %v", what, i, l, want[i])
			}
		}
	}
	each := func(f func(h *phone)) {
		var wg sync.WaitGroup
		for _, h := range all {
			wg.Go(func() { f(h) })
		}
		wg.Wait()
	}
	each(func(h *phone) {
		switch h {
		case hd:
			check("HD hears the others", h, false, true, true, true)
		case hd2:
			check("second HD", h, true, false, true, true)
		case alaw:
			check("A-law, no 5 kHz", h, true, false, false, true)
		case ulaw:
			check("µ-law, no 5 kHz", h, true, false, true, false)
		}
	})

	// On hold: neither heard nor hearing. The others go on.
	if err := ulaw.p.Set(ulaw.stream(false, false)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	each(func(h *phone) {
		switch h {
		case hd:
			check("HD during the hold", h, false, true, true, false)
		case ulaw:
			check("held party", h, false, false, false, false)
		}
	})
	if err := ulaw.p.Set(ulaw.stream(true, true)); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	each(func(h *phone) {
		switch h {
		case hd:
			check("HD after the hold", h, false, true, true, true)
		case ulaw:
			check("party after the hold", h, true, false, true, false)
		}
	})

	// One leaves: it gets an RTCP BYE, and is no longer heard.
	alaw.p.Close()
	time.Sleep(100 * time.Millisecond)
	check("HD after one left", hd, false, true, false, true)
	alaw.mu.Lock()
	if n := len(alaw.rtcps); n == 0 {
		t.Error("no RTCP")
	} else if b := alaw.rtcps[n-1]; b[1] != rtcpSR || b[len(b)-7] != rtcpBYE {
		t.Errorf("last RTCP % x", b)
	}
	alaw.mu.Unlock()
	for _, h := range all {
		if h.mu.Lock(); !h.seqOK {
			t.Errorf("%s: sequence numbers or SSRC jump", h.codec.Name())
		}
		h.mu.Unlock()
	}
	if s := hd.p.Stats(); s.Codec != "G722" || s.Received < 50 || s.Lost != 0 || s.Refused != 0 || s.Sent < 50 {
		t.Errorf("%+v", s)
	}
}

func TestOnlyNegotiatedAddress(t *testing.T) {
	m := newTest(t, testConfig())
	r := m.NewRoom()
	defer r.Close()
	hd := join(t, r, G722, 400, nil)
	stranger := udp(t, netip.MustParseAddr("127.0.0.2"))
	b := packet{pt: 9, ssrc: 1, payload: make([]byte, frameOctets)}.appendRTP(nil)
	stranger.WriteToUDPAddrPort(b, netip.AddrPortFrom(loopback, hd.p.Port()))
	stranger.WriteToUDPAddrPort(b, netip.AddrPortFrom(loopback, hd.p.Port()+1))
	time.Sleep(50 * time.Millisecond)
	if s := hd.p.Stats(); s.Refused != 2 {
		t.Errorf("%+v", s)
	}
}

func TestLost(t *testing.T) {
	m := newTest(t, testConfig())
	r := m.NewRoom()
	defer r.Close()
	gone, held := make(chan bool, 2), make(chan bool, 2)
	a := join(t, r, PCMU, 400, func() { gone <- true })
	b := join(t, r, PCMU, 700, func() { held <- true })
	b.p.Set(b.stream(false, false))
	a.quiet()
	b.quiet()
	select {
	case <-gone:
	case <-time.After(3 * time.Second):
		t.Error("a silent party was not noticed")
	}
	time.Sleep(200 * time.Millisecond)
	if len(gone) != 0 || len(held) != 0 {
		t.Error("told twice, or about a held party")
	}
}

func TestPortsComeBack(t *testing.T) {
	cfg := testConfig()
	cfg.PortMin, cfg.PortMax = 42200, 42205
	m := newTest(t, cfg)
	for range 3 {
		r := m.NewRoom()
		for i := range 3 {
			p, err := r.Add(nil)
			if err != nil {
				t.Fatal(i, err)
			}
			if p.Port()%2 != 0 || p.Port() < cfg.PortMin || p.Port() > cfg.PortMax {
				t.Errorf("port %d", p.Port())
			}
		}
		if _, err := r.Add(nil); !errors.Is(err, ErrNoPorts) {
			t.Errorf("got %v", err)
		}
		r.Close()
		r.Close()
		if _, err := r.Add(nil); err == nil {
			t.Error("a party joined a closed room")
		}
	}
}

func BenchmarkMix6(b *testing.B) {
	m, _ := New(testConfig(), slog.New(slog.DiscardHandler))
	r := &Room{m: m}
	for i := range 6 {
		c := Codec(i % 2)
		p := &Party{r: r, on: true, s: Stream{Codec: c, Receive: true}, code: newCoder(c), jit: newJitter(0, 1600)}
		r.parties = append(r.parties, p)
	}
	frameBytes := make([]byte, frameOctets)
	for n := 0; b.Loop(); n++ {
		for _, p := range r.parties {
			p.jit.push(1, uint32(n*frameOctets), frameBytes)
		}
		r.mix(time.Time{})
		var out [frameSamples]int16
		for _, p := range r.parties {
			p.code.encode(frameBytes, &out)
		}
	}
}

// An answer may accept several codecs, and the party may send with any of them.
func TestAlso(t *testing.T) {
	r := newTest(t, testConfig()).NewRoom()
	p, err := r.Add(nil)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	from := netip.MustParseAddr("127.0.0.1")
	if err := p.Set(Stream{Codec: PCMU, PayloadType: 0, Also: []Codec{PCMU, PCMA}, Remote: netip.AddrPortFrom(from, 4000), Receive: true}); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		pt   uint8
		want uint64
	}{{0, 1}, {8, 2}, {9, 2}, {8, 3}, {0, 4}} {
		h := packet{pt: c.pt, payload: make([]byte, frameOctets)}
		p.gotRTP(h.appendRTP(nil), from, time.Now())
		if got := p.Stats().Received; got != c.want {
			t.Errorf("payload type %d: %d received", c.pt, got)
		}
	}
}

package mixer

import (
	"encoding/binary"
	"net/netip"
	"sync"
	"testing"
	"time"
)

func event(ts uint32, list ...uint16) packet { // event, duration, ...
	p := packet{pt: 101, ts: ts, ssrc: 7}
	for i := 0; i < len(list); i += 2 {
		p.payload = append(p.payload, byte(list[i]), 0x0a)
		p.payload = binary.BigEndian.AppendUint16(p.payload, list[i+1])
	}
	return p
}

func TestKeys(t *testing.T) {
	other := event(100, 2, 160)
	other.ssrc = 8
	for name, c := range map[string]struct {
		in   []packet
		want string
	}{
		"repeated reports":         {[]packet{event(100, 5, 160), event(100, 5, 320), event(100, 5, 480), event(100, 5, 480)}, "5"},
		"only the last one came":   {[]packet{event(100, 11, 480)}, "#"},
		"the same key twice":       {[]packet{event(100, 5, 160), event(900, 5, 160)}, "55"},
		"an old one comes late":    {[]packet{event(100, 1, 160), event(900, 2, 160), event(100, 1, 480)}, "12"},
		"held longer than 8 s":     {[]packet{event(100, 3, 0xffff), event(100+0xffff, 3, 160), event(100+2*0xffff, 3, 160)}, "3"},
		"timestamps wrap":          {[]packet{event(1<<32-100, 1, 160), event(700, 2, 160)}, "12"},
		"two in a packet":          {[]packet{event(100, 1, 400, 2, 160), event(100, 1, 400, 2, 320)}, "12"},
		"another source":           {[]packet{event(5000, 1, 160), other}, "12"},
		"star and letters":         {[]packet{event(1, 10, 160), event(1000, 15, 160)}, "*D"},
		"no key, no time, cut off": {[]packet{event(1, 16, 160), event(1000, 4, 0), {pt: 101, ts: 2000, ssrc: 7, payload: []byte{1, 2, 3}}}, ""},
	} {
		var k keys
		got := ""
		for _, p := range c.in {
			got += string(k.read(p))
		}
		if got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func FuzzKeys(f *testing.F) {
	f.Add(uint32(1), []byte{1, 2, 3, 4, 5, 6, 7, 8})
	f.Fuzz(func(t *testing.T, ts uint32, b []byte) {
		var k keys
		p := packet{ts: ts, payload: b}
		if n := len(k.read(p)); n > len(b)/4 {
			t.Fatal(n)
		}
		if again := k.read(p); len(b) < 8 && len(again) > 0 {
			t.Fatal("a repeated packet is news")
		}
	})
}

// What a party says arrives whole, and its keys, but not in the audio.
func TestHear(t *testing.T) {
	r := newTest(t, testConfig()).NewRoom()
	defer r.Close()
	h := join(t, r, G722, 440, nil)
	s := h.stream(true, true)
	s.Event = 101
	if err := h.p.Set(s); err != nil {
		t.Fatal(err)
	}
	var mu sync.Mutex
	var audio []int16
	pressed := make(chan byte, 10)
	h.p.Keys(func(k byte) { pressed <- k })
	time.Sleep(300 * time.Millisecond)
	h.p.Hear(func(a []int16) { mu.Lock(); defer mu.Unlock(); audio = append(audio, a...) })
	to := netip.AddrPortFrom(loopback, h.p.Port())
	for range 3 {
		h.rtp.WriteToUDPAddrPort(event(4711, 9, 480).appendRTP(nil), to)
	}
	time.Sleep(time.Second)
	h.p.Hear(nil)
	mu.Lock()
	defer mu.Unlock()
	if len(pressed) != 1 || <-pressed != '9' {
		t.Error("wrong keys")
	}
	if len(audio) < SampleRate*9/10 || len(audio)%frameSamples != 0 {
		t.Fatalf("%d samples", len(audio))
	}
	if a, b := power(audio, 440, 16000), power(audio, 1000, 16000); a <= 0 || b > a/100 {
		t.Errorf("440 Hz: %g, 1000 Hz: %g", a, b)
	}
}

func TestWAVHeader(t *testing.T) {
	b := WAVHeader(2)
	if len(b) != WAVHeaderSize || binary.LittleEndian.Uint32(b[4:]) != 40 {
		t.Fatalf("% x", b)
	}
	if c, err := ParseWAV(append(b, 1, 0, 0xff, 0xff)); err != nil || len(c) != 2 || c[1] != -1 {
		t.Error(c, err)
	}
}

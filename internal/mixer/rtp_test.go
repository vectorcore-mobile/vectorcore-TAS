package mixer

import (
	"bytes"
	"encoding/binary"
	"testing"
	"time"
)

func TestParseRTP(t *testing.T) {
	want := packet{pt: 9, seq: 65535, ts: 1 << 31, ssrc: 7, payload: []byte("audio")}
	b := want.appendRTP(nil)
	same := func(b []byte) {
		t.Helper()
		got, err := parseRTP(b)
		if err != nil || got.pt != 9 || got.seq != 65535 || got.ts != 1<<31 || got.ssrc != 7 || !bytes.Equal(got.payload, []byte("audio")) {
			t.Errorf("got %+v, %v", got, err)
		}
	}
	same(b)
	pad := append(bytes.Clone(b), 0, 0, 3)
	pad[0] |= 0x20
	same(pad)
	ext := append(bytes.Clone(b[:12]), 0, 0, 0, 9, 0xbe, 0xde, 0, 1, 1, 2, 3, 4)
	ext[0] |= 0x11 // one CSRC and an extension
	same(append(ext, "audio"...))
	for _, bad := range [][]byte{nil, b[:11], append([]byte{0x40}, b[1:]...), append([]byte{0x8f}, b[1:]...),
		append([]byte{0x90}, b[1:]...), append([]byte{0xa0}, b[1:]...)} {
		if _, err := parseRTP(bad); err == nil {
			t.Errorf("% x was accepted", bad)
		}
	}
}

func FuzzParseRTP(f *testing.F) {
	f.Add(packet{pt: 9, payload: []byte("x")}.appendRTP(nil))
	f.Add([]byte{0xb1, 9, 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 1, 0xbe, 0xde, 0, 0, 1, 2, 1})
	f.Fuzz(func(t *testing.T, b []byte) {
		if p, err := parseRTP(b); err == nil && (p.pt > 127 || len(p.payload) > len(b)-rtpHeader) {
			t.Errorf("%+v", p)
		}
	})
}

func FuzzSenderReport(f *testing.F) {
	s := sender{ssrc: 1, packets: 2, octets: 320, cname: "192.0.2.1"}
	f.Add(s.compound(&reception{received: 1}, true, time.Unix(0, 0)))
	f.Add(sender{cname: "x"}.compound(nil, false, time.Unix(0, 0)))
	f.Fuzz(func(t *testing.T, b []byte) { senderReport(b) })
}

func TestReception(t *testing.T) {
	var r reception
	at := uint32(0)
	for seq := 65530; seq < 65530+100; seq++ {
		if seq%10 == 0 && seq != 65530 {
			continue // 9 of 99 are lost
		}
		at = uint32(seq * 160)
		r.packet(packet{seq: uint16(seq), ts: at, ssrc: 5}, at+77)
	}
	if r.expected() != 100 || r.lost() != 9 || r.jitter != 0 {
		t.Errorf("expected %d, lost %d, jitter %v", r.expected(), r.lost(), r.jitter)
	}
	r.lastSR, r.lastSRAt = 0xabcd, time.Unix(100, 0)
	b := r.report(nil, time.Unix(101, 500e6))
	if len(b) != 24 || b[4] != 9*256/100 || binary.BigEndian.Uint32(b[4:])&0xffffff != 9 ||
		binary.BigEndian.Uint32(b[8:]) != 65530+99 || binary.BigEndian.Uint32(b[20:]) != 98304 {
		t.Errorf("% x", b)
	}
	if b = r.report(nil, time.Unix(102, 0)); b[4] != 0 {
		t.Errorf("fraction lost %d, want 0: nothing new", b[4])
	}
}

func TestCompound(t *testing.T) {
	r := &reception{ssrc: 9, received: 1}
	s := sender{ssrc: 0x01020304, ts: 5, packets: 3, octets: 480, cname: "192.0.2.10"}
	b := s.compound(r, true, time.Unix(1, 500e6))
	ssrc, middle, sr, err := senderReport(b)
	if err != nil || !sr || ssrc != s.ssrc || middle != (2208988801&0xffff)<<16|0x8000 {
		t.Errorf("%#x %#x %v %v", ssrc, middle, sr, err)
	}
	if len(b)%4 != 0 || !bytes.Contains(b, []byte("\x01\x0a192.0.2.10\x00")) || !bytes.HasSuffix(b, []byte{0x81, rtcpBYE, 0, 1, 1, 2, 3, 4}) {
		t.Errorf("% x", b)
	}
	s.packets = 0
	if b = s.compound(nil, false, time.Unix(1, 0)); b[1] != rtcpRR || b[0] != 0x80 {
		t.Errorf("% x", b)
	}
}

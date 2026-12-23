package mixer

import (
	"testing"
)

// Values read from ITU-T G.711 tables 1a, 1b and 2a (column 7), with the
// character signals of column 6.
func TestG711Tables(t *testing.T) {
	for _, c := range []struct {
		code byte // before the inversion of the even bits
		want int
	}{{0b00000000, -1}, {0b00100000, -66}, {0b00110000, -132}, {0b01000000, -264}, {0b01010000, -528},
		{0b01100000, -1056}, {0b01110000, -2112}, {0b01111111, -4032}, {0b10000000, 1}, {0b11111111, 4032}} {
		if got := alawValue(c.code ^ 0x55); got != c.want {
			t.Errorf("A-law %08b: %d, want %d", c.code, got, c.want)
		}
	}
	for _, c := range []struct {
		code byte
		want int
	}{{0b10000000, 8031}, {0b10001111, 4191}, {0b10011111, 2079}, {0b10101111, 1023}, {0b10111111, 495},
		{0b11001111, 231}, {0b11011111, 99}, {0b11101111, 33}, {0b11111110, 2}, {0b11111111, 0}, {0b00000000, -8031}} {
		if got := ulawValue(c.code); got != c.want {
			t.Errorf("µ-law %08b: %d, want %d", c.code, got, c.want)
		}
	}
}

func TestG711RoundTrip(t *testing.T) {
	for i := range 256 {
		c := byte(i)
		if got := encodeAlaw(alawToLinear[c]); got != c {
			t.Errorf("A-law %#x comes back as %#x", c, got)
		}
		// 0x7f is minus zero: it comes back as plus zero.
		if got := encodeUlaw(ulawToLinear[c]); got != c && c != 0x7f {
			t.Errorf("µ-law %#x comes back as %#x", c, got)
		}
	}
	// The error is at most half an interval: 1/32 of the value, or the least step.
	for v := -32124; v <= 32124; v += 7 {
		limit := max(v, -v)/32 + 17
		if d := int(alawToLinear[encodeAlaw(int16(v))]) - v; d > limit || -d > limit {
			t.Errorf("A-law %d is off by %d", v, d)
		}
		if d := int(ulawToLinear[encodeUlaw(int16(v))]) - v; d > limit || -d > limit {
			t.Errorf("µ-law %d is off by %d", v, d)
		}
	}
}

// ITU-T G.722 §I.8: as it is up to 3.4 kHz, removed above 4.6 kHz.
func TestLowPass(t *testing.T) {
	for _, hz := range []float64{100, 1000, 2000, 3400} {
		in := tone(hz, 10000, 16000)
		low, back := make([]int16, 8000), make([]int16, 16000)
		new(fir).down(low, in)
		new(fir).up(back, low)
		if got := power(back[1600:], hz, 16000); got < 9900 || got > 10100 {
			t.Errorf("%v Hz: level %.0f, want 10000", hz, got)
		}
		if got := power(back[1600:], 8000-hz, 16000); got > 15 {
			t.Errorf("%v Hz: image at %v Hz, level %.0f", hz, 8000-hz, got)
		}
	}
	for _, hz := range []float64{4600, 6000, 7900} {
		low := make([]int16, 8000)
		new(fir).down(low, tone(hz, 10000, 16000))
		if got := power(low[800:], 8000-hz, 8000); got > 15 {
			t.Errorf("%v Hz folds back at level %.0f", hz, got)
		}
	}
}

func seqBytes(from, n int) []byte {
	b := make([]byte, n)
	for i := range b {
		b[i] = byte((from + i) / frameOctets)
	}
	return b
}

func TestJitter(t *testing.T) {
	const f = frameOctets
	start := uint32(1<<32 - 3*f - 7) // the timestamp wraps on the way
	j := newJitter(2*f, 8*f)
	out := make([]byte, f)
	if j.pull(out) {
		t.Error("audio before the first packet")
	}
	push := func(n int) { j.push(1, start+uint32(n*f), seqBytes(n*f, f)) }
	push(0)
	push(2) // before 1
	push(1)
	for i := range 2 {
		if j.pull(out) {
			t.Fatalf("pull %d: audio before the delay", i)
		}
	}
	for n := range 12 {
		if n != 5 { // 5 is lost
			push(n + 3)
		}
		if n == 8 { // the packet lost before: playing goes on
			ok := j.pull(out)
			if ok {
				t.Error("frame 8 came from nowhere")
			}
			continue
		}
		if !j.pull(out) || out[0] != byte(n) || out[f-1] != byte(n) {
			t.Fatalf("frame %d: got %d", n, out[0])
		}
	}
	push(3)
	if j.late != 1 || j.resyncs != 0 {
		t.Errorf("late %d, resyncs %d", j.late, j.resyncs)
	}
	j.push(1, start+1000*f, seqBytes(0, f)) // far ahead: start again
	if j.resyncs != 1 || j.pull(out) || j.pull(out) || !j.pull(out) {
		t.Error("no restart after a jump")
	}
	j.push(2, 12345, seqBytes(0, f)) // a new source
	if j.filled != f || j.pull(out) {
		t.Error("no restart for a new source")
	}
	j.push(2, 12345, make([]byte, 8*f)) // more than fits
	if j.filled != f {
		t.Error("oversized packet used")
	}
	for range 10 {
		j.pull(out)
	}
	if j.filled != 0 {
		t.Errorf("filled = %d, want 0", j.filled)
	}
	j.push(2, 12345, seqBytes(0, f)) // late, but nothing is left: start again
	if j.resyncs != 2 || j.filled != f {
		t.Error("no restart when the stream fell behind")
	}
}

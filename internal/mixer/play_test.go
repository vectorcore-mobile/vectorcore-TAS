package mixer

import (
	"encoding/binary"
	"math"
	"net/netip"
	"testing"
	"time"
)

// wav makes a file with extra parts around the audio.
func wav(tag, channels uint16, rate uint32, bits uint16, samples []int16) []byte {
	b := []byte("RIFF\x00\x00\x00\x00WAVELIST\x03\x00\x00\x00abc\x00fmt \x10\x00\x00\x00")
	b = binary.LittleEndian.AppendUint16(b, tag)
	b = binary.LittleEndian.AppendUint16(b, channels)
	b = binary.LittleEndian.AppendUint32(b, rate)
	b = binary.LittleEndian.AppendUint32(b, rate*uint32(channels)*uint32(bits)/8)
	b = binary.LittleEndian.AppendUint16(b, channels*bits/8)
	b = binary.LittleEndian.AppendUint16(b, bits)
	b = append(b, "data"...)
	b = binary.LittleEndian.AppendUint32(b, uint32(2*len(samples)))
	for _, v := range samples {
		b = binary.LittleEndian.AppendUint16(b, uint16(v))
	}
	return b
}

func TestParseWAV(t *testing.T) {
	good := wav(1, 1, 16000, 16, []int16{1, -2, 32767})
	if c, err := ParseWAV(good); err != nil || len(c) != 3 || c[1] != -2 || c[2] != 32767 {
		t.Error(c, err)
	}
	if d := Clip(make([]int16, 8000)).Duration(); d != 500*time.Millisecond {
		t.Error(d)
	}
	for name, b := range map[string][]byte{
		"empty": nil, "other": []byte("OggS00000000000000"), "cut off": good[:len(good)-1], "no audio": good[:44],
		"A-law": wav(6, 1, 16000, 16, []int16{1}), "stereo": wav(1, 2, 16000, 16, []int16{1}),
		"8 kHz": wav(1, 1, 8000, 16, []int16{1}), "24 bit": wav(1, 1, 16000, 24, []int16{1}), "silent": wav(1, 1, 16000, 16, nil)} {
		if _, err := ParseWAV(b); err == nil {
			t.Errorf("%s: taken", name)
		}
	}
}

func FuzzParseWAV(f *testing.F) {
	f.Add(wav(1, 1, 16000, 16, []int16{1, 2, 3}))
	f.Add([]byte("RIFF\x00\x00\x00\x00WAVEfmt \xff\xff\xff\xff"))
	f.Fuzz(func(t *testing.T, b []byte) {
		if c, err := ParseWAV(b); err == nil && len(c) == 0 {
			t.Fatal("an empty clip")
		}
	})
}

// Every sample is played, in order, as often as asked; the end comes with the
// last frame.
func TestRecording(t *testing.T) {
	a, b := make(Clip, 400), make(Clip, 100)
	var want []int16
	for i := range a {
		a[i] = int16(i + 1)
	}
	for i := range b {
		b[i] = int16(-i - 1)
	}
	for range 2 {
		want = append(append(want, a...), b...)
	}
	r := &Room{}
	r.Play([]Clip{a, b}, 2, func() {})
	var got []int16
	frames := 0
	for ended := false; !ended && frames < 10; frames++ {
		var sum [frameSamples]int32
		ended = r.recording(&sum) != nil
		for _, v := range sum {
			got = append(got, int16(v))
		}
	}
	if n := (len(want) + frameSamples - 1) / frameSamples; frames != n {
		t.Fatalf("%d frames, want %d", frames, n)
	}
	for i, v := range got {
		if i < len(want) && v != want[i] || i >= len(want) && v != 0 {
			t.Fatalf("sample %d is %d", i, v)
		}
	}
	// Exactly whole frames: no empty one after them.
	r.Play([]Clip{make(Clip, 2*frameSamples)}, 1, func() {})
	var sum [frameSamples]int32
	if r.recording(&sum) != nil || r.recording(&sum) == nil || r.recording(&sum) != nil {
		t.Error("wrong end")
	}
}

func TestPlay(t *testing.T) {
	m := newTest(t, testConfig())
	r := m.NewRoom()
	defer r.Close()
	p, err := r.Add(func() { t.Error("lost") })
	if err != nil {
		t.Fatal(err)
	}
	c := udp(t, loopback)
	if err := p.Set(Stream{Codec: G722, PayloadType: 9, Remote: netip.MustParseAddrPort(c.LocalAddr().String()), Send: true}); err != nil {
		t.Fatal(err)
	}
	done := make(chan time.Time, 2)
	start := time.Now()
	r.Play([]Clip{make(Clip, 3200)}, 2, func() { done <- time.Now() }) // 400 ms
	select {
	case at := <-done:
		if d := at.Sub(start); d < 350*time.Millisecond {
			t.Errorf("over after %s", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no end")
	}
	if s := p.Stats(); s.Sent < 18 {
		t.Errorf("%d packets", s.Sent)
	}
}

func TestWAVG711(t *testing.T) {
	c := make(Clip, 16002) // 1 s and a bit, 500 Hz
	for i := range c {
		c[i] = int16(10000 * math.Sin(2*math.Pi*500*float64(i)/16000))
	}
	for _, alaw := range []bool{false, true} {
		b := c.WAVG711(alaw)
		n := 8001
		u32 := func(at int) int { return int(binary.LittleEndian.Uint32(b[at:])) }
		if len(b) != 58+n+1 || string(b[:4]) != "RIFF" || u32(4) != len(b)-8 || string(b[8:16]) != "WAVEfmt " || u32(16) != 18 ||
			u32(24) != 8000 || u32(28) != 8000 || string(b[38:42]) != "fact" || u32(46) != n || string(b[50:54]) != "data" || u32(54) != n {
			t.Fatalf("%q", b[:58])
		}
		value, tag := ulawValue, byte(7)
		if alaw {
			value, tag = alawValue, 6
		}
		if b[20] != tag || b[22] != 1 || b[32] != 1 || b[34] != 8 {
			t.Error(b[20:38])
		}
		// The tone is still there, as loud.
		scale := 32768.0 / 8192
		if alaw {
			scale = 32768.0 / 4096
		}
		var re, im float64
		for i, v := range b[58+200 : 58+200+7680] {
			x := float64(value(v)) * scale
			re += x * math.Cos(2*math.Pi*500*float64(i)/8000)
			im += x * math.Sin(2*math.Pi*500*float64(i)/8000)
		}
		if a := 2 * math.Hypot(re, im) / 7680; a < 9800 || a > 10200 {
			t.Error(alaw, a)
		}
	}
}

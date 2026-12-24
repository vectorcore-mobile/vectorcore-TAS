package mixer

import (
	"encoding/binary"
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

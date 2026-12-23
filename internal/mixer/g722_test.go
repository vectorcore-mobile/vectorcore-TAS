package mixer

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"math"
	"os"
	"testing"
)

const golden = "b4e4419cfc006e35ce9b7ce84a4e51b32465963a828d3b13502feaf327a78c95"

func pcm(b []byte) []int16 {
	v := make([]int16, len(b)/2)
	for i := range v {
		v[i] = int16(binary.LittleEndian.Uint16(b[2*i:]))
	}
	return v
}

// The ITU's own sequences (ITU-T G.191 software tools, src/g722/test_data).
// They are not in the repository, which would bring their licence with them:
// G722_VECTORS names a folder with inpsp.bin, codspw.cod (one octet in
// each 16-bit word) and outsp1.bin.
func TestG722Vectors(t *testing.T) {
	dir := os.Getenv("G722_VECTORS")
	if dir == "" {
		t.Skip("G722_VECTORS not set")
	}
	read := func(name string) []byte {
		b, err := os.ReadFile(dir + "/" + name)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	in, words, want := pcm(read("inpsp.bin")), read("codspw.cod"), pcm(read("outsp1.bin"))
	code := make([]byte, len(words)/2)
	for i := range code {
		code[i] = words[2*i]
	}
	got := make([]byte, len(in)/2)
	newG722Encoder().Encode(got, in)
	bad := 0
	for i := range code {
		if got[i] != code[i] {
			if bad == 0 {
				t.Errorf("encoder: octet %d is %#x, want %#x", i, got[i], code[i])
			}
			bad++
		}
	}
	out := make([]int16, 2*len(code))
	newG722Decoder().Decode(out, code)
	worst, badOut := 0, 0
	for i := range want {
		if d := int(out[i]) - int(want[i]); d != 0 {
			badOut++
			worst = max(worst, d, -d)
		}
	}
	t.Logf("encoder: %d of %d octets differ; decoder: %d of %d samples differ, by at most %d", bad, len(code), badOut, len(want), worst)
	if worst > 0 {
		t.Error("decoder differs")
	}
}

// tone is a sine at 16 kHz.
func tone(hz, level float64, n int) []int16 {
	v := make([]int16, n)
	for i := range v {
		v[i] = int16(level * math.Sin(2*math.Pi*hz*float64(i)/16000))
	}
	return v
}

// power is the level of one frequency (Goertzel), as the amplitude of a sine.
func power(v []int16, hz, rate float64) float64 {
	var re, im float64
	for i, x := range v {
		re += float64(x) * math.Cos(2*math.Pi*hz*float64(i)/rate)
		im += float64(x) * math.Sin(2*math.Pi*hz*float64(i)/rate)
	}
	return 2 * math.Hypot(re, im) / float64(len(v))
}

// The output for a made-up signal, as made by the code that passed
// TestG722Vectors, so that a change shows without the ITU's files.
func TestG722Golden(t *testing.T) {
	in := make([]int16, 16000)
	seed := uint32(1)
	for i := range in {
		seed = seed*1664525 + 1013904223
		level := float64(i%4000) * 8 // also the clipping range
		in[i] = int16(level*math.Sin(float64(i)*float64(i)/9000) + float64(int16(seed>>16))/64)
	}
	code := make([]byte, 8000)
	newG722Encoder().Encode(code, in)
	out := make([]int16, 16000)
	newG722Decoder().Decode(out, code)
	h := sha256.New()
	h.Write(code)
	binary.Write(h, binary.LittleEndian, out)
	if got := hex.EncodeToString(h.Sum(nil)); got != golden {
		t.Errorf("got %s", got)
	}
}

func TestG722Passes7kHz(t *testing.T) {
	for _, hz := range []float64{300, 1000, 3000, 5000, 6500} {
		in := tone(hz, 8000, 16000)
		code, out := make([]byte, 8000), make([]int16, 16000)
		newG722Encoder().Encode(code, in)
		newG722Decoder().Decode(out, code)
		if got := power(out[8000:], hz, 16000); got < 7000 || got > 9000 {
			t.Errorf("%v Hz: level %.0f, want about 8000", hz, got)
		}
	}
}

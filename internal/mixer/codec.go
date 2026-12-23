package mixer

// Codec is an audio codec a party can use.
type Codec int

const (
	G722 Codec = iota
	PCMA
	PCMU
)

// Name is the encoding name in SDP, and PayloadType the static payload type
// (RFC 3551 §6, table 4). The RTP clock is 8000 Hz for all three; for G722
// that is not its sampling rate (RFC 3551 §4.5.2).
func (c Codec) Name() string       { return [...]string{"G722", "PCMA", "PCMU"}[c] }
func (c Codec) PayloadType() uint8 { return [...]uint8{9, 8, 0}[c] }

// All three make one octet for each tick of the 8000 Hz RTP clock, so octets
// and timestamp units count the same.
const (
	frameOctets  = 160 // 20 ms, the default of RFC 3551 table 1
	frameSamples = 320 // at 16 kHz
)

// coder converts between a party's payload and 16 kHz audio, 20 ms at a time.
//
// Levels: 16-bit samples are taken over as they are between G.711 and G.722.
// OPEN: ITU-T G.722 §2.2 puts the overload point at +9 dBm0, G.711 §5 at about
// +3.1 dBm0, so by the text the same speech is 6 dB lower in G.722 samples.
// ffmpeg's G.722, which rtpengine uses, does not apply that. Applying it here
// alone would make outside callers 6 dB quieter than the phones. Compare the
// loudness in the lab (plan m2.6 step 5).
type coder interface {
	decode(out *[frameSamples]int16, in []byte)
	encode(out []byte, in *[frameSamples]int16)
}

func newCoder(c Codec) coder {
	switch c {
	case PCMA:
		return &g711{dec: &alawToLinear, enc: encodeAlaw}
	case PCMU:
		return &g711{dec: &ulawToLinear, enc: encodeUlaw}
	}
	return &g722{newG722Encoder(), newG722Decoder()}
}

type g722 struct {
	e *g722Encoder
	d *g722Decoder
}

func (g *g722) decode(out *[frameSamples]int16, in []byte) { g.d.Decode(out[:], in) }
func (g *g722) encode(out []byte, in *[frameSamples]int16) { g.e.Encode(out, in[:]) }

type g711 struct {
	dec      *[256]int16
	enc      func(int16) byte
	up, down fir
}

func (g *g711) decode(out *[frameSamples]int16, in []byte) {
	var v [frameOctets]int16
	for i, c := range in {
		v[i] = g.dec[c]
	}
	g.up.up(out[:], v[:])
}

func (g *g711) encode(out []byte, in *[frameSamples]int16) {
	var v [frameOctets]int16
	g.down.down(v[:], in[:])
	for i := range out {
		out[i] = g.enc(v[i])
	}
}

package mixer

// ITU-T G.722 (11/1988), 64 kbit/s (mode 1): 16 kHz audio in two sub-bands,
// each ADPCM coded. The names are those of §5 and §6. One octet holds two
// samples: IH in the two high bits, IL in the six low bits (§1.4.4).
//
// Samples are 16 bits here and 15 bits in the Recommendation (table 9). The
// filters keep the 16th bit, which §5.2 note 1 leaves open, so their shifts
// differ by one from the text; the sub-band signals are as in the text.

// Table 14: quantizer decision levels and output values, scale factor multipliers.
var (
	q6  = [30]int{0, 35, 72, 110, 150, 190, 233, 276, 323, 370, 422, 473, 530, 587, 650, 714, 786, 858, 940, 1023, 1121, 1219, 1339, 1458, 1612, 1765, 1980, 2195, 2557, 2919}
	qq6 = [31]int{0, 17, 54, 91, 130, 170, 211, 254, 300, 347, 396, 447, 501, 558, 618, 682, 750, 822, 899, 982, 1072, 1170, 1279, 1399, 1535, 1689, 1873, 2088, 2376, 2738, 3101}
	qq4 = [8]int{0, 150, 323, 530, 786, 1121, 1612, 2557}
	wl  = [8]int{-60, -30, 58, 172, 334, 538, 1198, 3042}
	qq2 = [3]int{0, 202, 926}
	wh  = [3]int{0, -214, 798}
)

const q2 = 564

// Table 15, ILB: log to linear, for method 2 of SCALEL and SCALEH.
var ilb = [32]int{2048, 2093, 2139, 2186, 2233, 2282, 2332, 2383, 2435, 2489, 2543, 2599, 2656, 2714, 2774, 2834, 2896, 2960, 3025, 3091, 3158, 3228, 3298, 3371, 3444, 3520, 3597, 3676, 3756, 3838, 3922, 4008}

// Table 11: QMF coefficients H0 to H23, scaled by 2^13.
var qmf = [24]int{3, -11, -11, 53, 12, -156, 32, 362, -210, -805, 951, 3876, 3876, 951, -805, -210, 362, 32, -156, 12, 53, -11, -11, 3}

// sat is the saturation of + and - (§6.2).
func sat(v int) int { return min(max(v, -32768), 32767) }

// limit is LIMIT (§6.2.1.6), and the same in the QMF (§5.2).
func limit(v int) int { return min(max(v, -16384), 16383) }

// mul is * (§6.2).
func mul(a, b int) int { return a * b >> 15 }

// band is the state of one sub-band: the variables with "*" in table 13.
type band struct {
	det, nb int
	a       [3]int // AL1, AL2 (index 0 unused)
	b, d    [7]int // BL1..6, DLT1..6 (index 0 unused)
	p, r    [3]int // PLT1..2, RLT1..2
	sz, s   int    // SZL, SL
}

// adapt is block 4 (§6.2.1.4, §6.2.2.4) for the new difference signal.
func (x *band) adapt(d int) {
	p, r := sat(d+x.sz), sat(x.s+d) // PARREC, RECONS
	// UPZERO
	wd1 := 128
	if d == 0 {
		wd1 = 0
	}
	for i := 1; i <= 6; i++ {
		wd2 := wd1
		if d < 0 != (x.d[i] < 0) {
			wd2 = -wd1
		}
		x.b[i] = sat(wd2 + mul(x.b[i], 32640))
	}
	// UPPOL2
	same1, same2 := p < 0 == (x.p[1] < 0), p < 0 == (x.p[2] < 0)
	wd2 := sat(2 * sat(2*x.a[1]))
	if same1 {
		wd2 = sat(-wd2)
	}
	wd3 := -128
	if same2 {
		wd3 = 128
	}
	a2 := sat(sat(wd2>>7+wd3) + mul(x.a[2], 32512))
	a2 = min(max(a2, -12288), 12288)
	// UPPOL1
	a1 := -192
	if same1 {
		a1 = 192
	}
	a1 = sat(a1 + mul(x.a[1], 32640))
	top := sat(15360 - a2)
	a1 = min(max(a1, -top), top)
	x.a[1], x.a[2] = a1, a2
	// The delays
	copy(x.d[2:], x.d[1:6])
	x.d[1] = d
	x.p[2], x.p[1] = x.p[1], p
	x.r[2], x.r[1] = x.r[1], r
	// FILTEZ, FILTEP, PREDIC
	x.sz = 0
	for i := 6; i >= 1; i-- {
		x.sz = sat(x.sz + mul(x.b[i], sat(2*x.d[i])))
	}
	sp := sat(mul(x.a[1], sat(2*x.r[1])) + mul(x.a[2], sat(2*x.r[2])))
	x.s = sat(sp + x.sz)
}

// scale is LOGSCL and SCALEL, or LOGSCH and SCALEH (§6.2.1.3, §6.2.2.3).
func (x *band) scale(w, top, shift int) {
	x.nb = min(max(mul(x.nb, 32512)+w, 0), top)
	v, n := ilb[x.nb>>6&31], shift-x.nb>>11
	if n < 0 {
		v <<= -n
	} else {
		v >>= n
	}
	x.det = v << 2
}

type g722Bands struct{ low, high band }

// newG722Bands is the reset state: DELAYL and DELAYH start at 32 and 8.
func newG722Bands() g722Bands { return g722Bands{low: band{det: 32}, high: band{det: 8}} }

// lowCode splits a 6-bit codeword (table 18) into interval and sign.
func lowCode(il int) (m int, neg bool) {
	switch {
	case il >= 62: // 111110 and 111111
		return 64 - il, true
	case il >= 32:
		return 62 - il, false
	case il >= 4:
		return 34 - il, true
	}
	return 1, true // only from transmission errors
}

// low4 is table 17: a 4-bit codeword as interval and sign.
func low4(ril int) (m int, neg bool) {
	switch {
	case ril >= 8:
		return 15 - ril, false
	case ril >= 1:
		return 8 - ril, true
	}
	return 0, false
}

func signed(v int, neg bool) int {
	if neg {
		return -v
	}
	return v
}

// updateLow is INVQAL and blocks 3L and 4L.
func (g *g722Bands) updateLow(il int) {
	m, neg := low4(il >> 2)
	d := mul(g.low.det, signed(qq4[m]<<3, neg))
	g.low.scale(wl[m], 18432, 8)
	g.low.adapt(d)
}

// updateHigh is INVQAH and blocks 3H and 4H. It returns YH.
func (g *g722Bands) updateHigh(ih int) int {
	// Table 21: 00 -2, 01 -1, 11 +1, 10 +2.
	m, neg := 2-ih&1, ih < 2
	d := mul(g.high.det, signed(qq2[m]<<3, neg))
	y := sat(g.high.s + d)
	g.high.scale(wh[m], 22528, 10)
	g.high.adapt(d)
	return y
}

type g722Encoder struct {
	g722Bands
	x [24]int // XIN to XIN23
}

func newG722Encoder() *g722Encoder { return &g722Encoder{g722Bands: newG722Bands()} }

// Encode makes one octet from every two samples.
func (e *g722Encoder) Encode(out []byte, in []int16) {
	for i := range out {
		copy(e.x[2:], e.x[:22])
		e.x[1], e.x[0] = int(in[2*i]), int(in[2*i+1])
		// §5.2.1 ACCUMA, ACCUMB, LOWT, HIGHT
		var xa, xb int
		for k := 0; k < 24; k += 2 {
			xa += e.x[k] * qmf[k]
			xb += e.x[k+1] * qmf[k+1]
		}
		xl, xh := limit((xa+xb)>>14), limit((xa-xb)>>14)

		// §6.2.1.1 SUBTRA, QUANTL
		el := sat(xl - e.low.s)
		wd := el
		if el < 0 {
			wd = 32767 - el&32767
		}
		m := 1
		for m < 30 && wd >= mul(q6[m]<<3, e.low.det) {
			m++
		}
		var il int // table 16
		switch {
		case el >= 0:
			il = 62 - m
		case m <= 2:
			il = 64 - m
		default:
			il = 34 - m
		}
		e.updateLow(il)

		// §6.2.2.1 SUBTRA, QUANTH
		eh := sat(xh - e.high.s)
		wd = eh
		if eh < 0 {
			wd = 32767 - eh&32767
		}
		ih := 0 // table 20
		if wd < mul(q2<<3, e.high.det) {
			ih = 1
		}
		if eh >= 0 {
			ih |= 2
		}
		e.updateHigh(ih)
		out[i] = byte(ih<<6 | il)
	}
}

type g722Decoder struct {
	g722Bands
	xd, xs [12]int
}

func newG722Decoder() *g722Decoder { return &g722Decoder{g722Bands: newG722Bands()} }

// Decode makes two samples from every octet.
func (d *g722Decoder) Decode(out []int16, in []byte) {
	for i, c := range in {
		il, ih := int(c&63), int(c>>6)
		// §6.2.1.5 INVQBL (mode 1), RECONS; §6.2.1.6 LIMIT
		m, neg := lowCode(il)
		rl := limit(sat(d.low.s + mul(d.low.det, signed(qq6[m]<<3, neg))))
		d.updateLow(il)
		rh := limit(d.updateHigh(ih))
		// §5.2.2 RECA, RECB, ACCUMC, ACCUMD, SELECT
		copy(d.xd[1:], d.xd[:11])
		copy(d.xs[1:], d.xs[:11])
		d.xd[0], d.xs[0] = rl-rh, rl+rh
		var x1, x2 int
		for k := range 12 {
			x1 += d.xd[k] * qmf[2*k]
			x2 += d.xs[k] * qmf[2*k+1]
		}
		out[2*i] = int16(sat(x1 >> 11))
		out[2*i+1] = int16(sat(x2 >> 11))
	}
}

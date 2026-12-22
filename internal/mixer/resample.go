package mixer

import "math"

// The step between 8 kHz (G.711) and 16 kHz (the mix). ITU-T G.722 §I.8: a
// zero sample is put between every two, and a low-pass filter at 16 kHz follows
// that leaves the band up to 3.4 kHz as it is and removes what is above
// 4.6 kHz. The other way round, the filter comes first and then every second
// sample is dropped.

const (
	lpTaps   = 63 // half-band: every second coefficient but the middle one is 0
	lpMiddle = lpTaps / 2
)

var lowPass = func() (h [lpTaps]float64) {
	// A windowed sinc with its edge at 4 kHz. Kaiser window, beta 6: more than
	// 60 dB of attenuation with this length and a 1.2 kHz transition.
	bessel := func(x float64) float64 {
		sum, term := 1.0, 1.0
		for k := 1.0; k < 30; k++ {
			term *= x / 2 / k * (x / 2 / k)
			sum += term
		}
		return sum
	}
	total := 0.0
	for i := range h {
		x := float64(i - lpMiddle)
		w := bessel(6*math.Sqrt(1-x*x/(lpMiddle+1)/(lpMiddle+1))) / bessel(6)
		if i == lpMiddle {
			h[i] = 0.5
		} else if (i-lpMiddle)%2 != 0 {
			h[i] = math.Sin(math.Pi*x/2) / (math.Pi * x) * w
		}
		total += h[i]
	}
	for i := range h {
		h[i] /= total
	}
	return h
}()

// fir keeps the last inputs at 16 kHz.
type fir struct {
	x   [2 * lpTaps]float64 // twice, so that a window never wraps
	pos int
}

func (f *fir) put(v float64) {
	f.x[f.pos], f.x[f.pos+lpTaps] = v, v
	f.pos = (f.pos + 1) % lpTaps
}

func (f *fir) out() float64 {
	sum := 0.0
	for i, h := range lowPass {
		sum += h * f.x[f.pos+i]
	}
	return sum
}

func round16(v float64) int16 {
	return int16(math.Round(min(max(v, math.MinInt16), math.MaxInt16)))
}

// up makes two samples of each one. The factor 2 makes up for the zeros.
func (f *fir) up(out, in []int16) {
	for i, v := range in {
		f.put(2 * float64(v))
		out[2*i] = round16(f.out())
		f.put(0)
		out[2*i+1] = round16(f.out())
	}
}

// down makes one sample of every two.
func (f *fir) down(out, in []int16) {
	for i := range out {
		f.put(float64(in[2*i]))
		f.put(float64(in[2*i+1]))
		out[i] = round16(f.out())
	}
}

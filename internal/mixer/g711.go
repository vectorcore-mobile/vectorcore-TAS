package mixer

// ITU-T G.711 (11/1988). The tables give uniform values of 13 bits (A-law) and
// 14 bits (µ-law); here they are scaled to 16 bits, by 8 and by 4.

var (
	alawToLinear, ulawToLinear [256]int16
	linearToAlaw               [8192]byte  // index: 13-bit value + 4096
	linearToUlaw               [16384]byte // index: 14-bit value + 8192
)

// alawValue is column 7 of tables 1a and 1b: the middle of the interval, in
// 1/4096 of the overload level.
func alawValue(c byte) int {
	c ^= 0x55 // note 2: the even bits are inverted
	seg, step := int(c>>4&7), int(c&15)
	v := 2*step + 1 // segment 1 is two groups of 16 intervals of 2
	if seg > 0 {
		v = (2*step + 33) << (seg - 1)
	}
	if c&0x80 == 0 { // bit 1 is 1 for positive values
		return -v
	}
	return v
}

// ulawValue is column 7 of tables 2a and 2b, in 1/8159 of the overload level.
func ulawValue(c byte) int {
	n := ^c // note 2: the signal is 255 - n
	seg, step := int(n>>4&7), int(n&15)
	v := (2*step+33)<<seg - 33
	if c&0x80 == 0 {
		return -v
	}
	return v
}

func init() {
	for i := range 256 {
		alawToLinear[i] = int16(alawValue(byte(i)) * 8)
		ulawToLinear[i] = int16(ulawValue(byte(i)) * 4)
	}
	// Encoding: the code whose interval holds the value, which is the code with
	// the nearest output value within a segment. §3.6 leaves the conversion from
	// uniform PCM to the implementation.
	fill := func(table []byte, half int, decision func(n int) int, code func(n int, neg bool) byte) {
		n := 0
		for v := 0; v < half; v++ {
			for n < 127 && v >= decision(n+1) {
				n++
			}
			table[half+v] = code(n, false)
			table[half-1-v] = code(n, true) // -1-v: the negative side mirrors
		}
	}
	fill(linearToAlaw[:], 4096, alawDecision, func(n int, neg bool) byte {
		c := byte(n)
		if !neg {
			c |= 0x80
		}
		return c ^ 0x55
	})
	fill(linearToUlaw[:], 8192, ulawDecision, func(n int, neg bool) byte {
		c := byte(255 - n)
		if neg {
			c &= 0x7f
		}
		return c
	})
}

// alawDecision is column 5 of table 1a: the lower end of interval n+1.
func alawDecision(n int) int {
	seg, step := n>>4, n&15
	if seg == 0 {
		return 2 * step
	}
	return (2*step + 32) << (seg - 1)
}

// ulawDecision is column 5 of table 2a: x0 = 0, x1 = 1, x2 = 3 ...
func ulawDecision(n int) int {
	if n == 0 {
		return 0
	}
	seg, step := n>>4, n&15
	return (2*step+32)<<seg - 33
}

func encodeAlaw(v int16) byte { return linearToAlaw[int(v>>3)+4096] }
func encodeUlaw(v int16) byte { return linearToUlaw[int(v>>2)+8192] }

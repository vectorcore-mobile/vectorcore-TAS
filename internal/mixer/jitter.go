package mixer

// jitter evens out the arrival times of one party's audio. It is a window of
// octets by RTP timestamp (one octet for each unit, see codec.go), read 20 ms
// at a time by the mixer's clock.
type jitter struct {
	delay   int    // audio held back when a stream starts
	size    int    // the most that is held
	buf     []byte // a power of two long: the index is right when timestamps wrap
	have    []bool
	filled  int
	started bool
	play    uint32 // timestamp of the next octet to play
	ssrc    uint32
	late    uint64 // packets that came after their time
	resyncs uint64
}

// newJitter: delay and size in octets.
func newJitter(delay, size int) jitter {
	n := 1
	for n < size {
		n *= 2
	}
	return jitter{delay: delay, size: size, buf: make([]byte, n), have: make([]bool, n)}
}

func (j *jitter) reset(play uint32) {
	clear(j.have)
	j.filled, j.started, j.play = 0, true, play
}

func (j *jitter) push(ssrc, ts uint32, payload []byte) {
	if len(payload) == 0 || len(payload) > j.size-j.delay {
		return
	}
	at := int(int32(ts - j.play))
	switch {
	case !j.started || ssrc != j.ssrc:
		j.reset(ts - uint32(j.delay))
		at = j.delay
	case at+len(payload) > j.size, at+len(payload) <= 0 && j.filled == 0:
		// Too far ahead, or late with nothing left to play: the two clocks or
		// the network's delay have moved.
		j.resyncs++
		j.reset(ts - uint32(j.delay))
		at = j.delay
	case at+len(payload) <= 0:
		j.late++
		return
	}
	j.ssrc = ssrc
	for i, c := range payload {
		if at+i < 0 {
			continue
		}
		k := int((j.play + uint32(at+i)) % uint32(len(j.buf)))
		if !j.have[k] {
			j.have[k] = true
			j.filled++
		}
		j.buf[k] = c
	}
}

// pull takes the next octets. It reports false if any of them is missing.
func (j *jitter) pull(out []byte) bool {
	if !j.started {
		return false
	}
	ok := true
	for i := range out {
		k := int((j.play + uint32(i)) % uint32(len(j.buf)))
		if j.have[k] {
			out[i] = j.buf[k]
			j.have[k] = false
			j.filled--
		} else {
			ok = false
		}
	}
	j.play += uint32(len(out))
	return ok
}

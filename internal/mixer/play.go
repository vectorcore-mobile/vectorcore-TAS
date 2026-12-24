package mixer

import (
	"encoding/binary"
	"errors"
	"fmt"
	"time"
)

// Clip is a recording: linear samples at SampleRate.
type Clip []int16

// SampleRate is the rate of a Clip.
const SampleRate = frameSamples * int(time.Second/frame)

// Duration is how long the clip plays.
func (c Clip) Duration() time.Duration {
	return time.Duration(len(c)) * time.Second / time.Duration(SampleRate)
}

// ParseWAV reads a WAV file: PCM, 16 bit, one channel, 16000 Hz.
//
// Format: "Multimedia Programming Interface and Data Specifications 1.0"
// (IBM and Microsoft, 1991), "Waveform Audio File Format"; its extensible form
// (tag 0xFFFE) holds the real format tag at offset 24.
func ParseWAV(b []byte) (Clip, error) {
	if len(b) < 12 || string(b[:4]) != "RIFF" || string(b[8:12]) != "WAVE" {
		return nil, errors.New("not a WAV file")
	}
	ready := false
	for b = b[12:]; len(b) >= 8; {
		id, n := string(b[:4]), uint64(binary.LittleEndian.Uint32(b[4:]))
		b = b[8:]
		if n > uint64(len(b)) {
			return nil, fmt.Errorf("the file ends inside its %q part", id)
		}
		v := b[:n]
		switch id {
		case "fmt ":
			if n < 16 {
				return nil, errors.New("the format part is too short")
			}
			tag := binary.LittleEndian.Uint16(v)
			if tag == 0xfffe && n >= 26 {
				tag = binary.LittleEndian.Uint16(v[24:])
			}
			channels, rate, bits := binary.LittleEndian.Uint16(v[2:]), binary.LittleEndian.Uint32(v[4:]), binary.LittleEndian.Uint16(v[14:])
			if tag != 1 || channels != 1 || rate != uint32(SampleRate) || bits != 16 {
				return nil, fmt.Errorf("must be PCM, 1 channel, %d Hz, 16 bit; this is format %d, %d channel(s), %d Hz, %d bit",
					SampleRate, tag, channels, rate, bits)
			}
			ready = true
		case "data":
			if !ready {
				return nil, errors.New("no format before the audio")
			}
			if n < 2 {
				return nil, errors.New("no audio in it")
			}
			c := make(Clip, n/2)
			for i := range c {
				c[i] = int16(binary.LittleEndian.Uint16(v[2*i:]))
			}
			return c, nil
		}
		// Each part starts at an even place.
		b = b[min(n+n%2, uint64(len(b))):]
	}
	return nil, errors.New("no audio in it")
}

// playing is what a room plays.
type playing struct {
	clips []Clip
	times int
	clip  int
	pos   int
	done  func()
}

// Play plays the clips one after the other, all of it times times, to every
// party that hears the room. done is called once, on its own goroutine, after
// the last sample was sent; not when the room is closed or Play called again.
func (r *Room) Play(clips []Clip, times int, done func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.play = &playing{clips: clips, times: times, done: done}
}

// recording adds the next 20 ms of the recording to the sum. It returns what
// to call when that was the end.
func (r *Room) recording(sum *[frameSamples]int32) (ended func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	p := r.play
	if p == nil {
		return nil
	}
	for i := 0; i < frameSamples; {
		if p.clip == len(p.clips) {
			p.clip = 0
			p.times--
		}
		if p.times <= 0 || len(p.clips) == 0 {
			break
		}
		c := p.clips[p.clip]
		if p.pos == len(c) {
			p.clip, p.pos = p.clip+1, 0
			continue
		}
		sum[i] += int32(c[p.pos])
		p.pos++
		i++
	}
	// At the end of the last clip nothing is left for the next 20 ms.
	last := p.times <= 0 || p.times == 1 && (p.clip == len(p.clips) || p.clip == len(p.clips)-1 && p.pos == len(p.clips[p.clip]))
	if !last {
		return nil
	}
	r.play = nil
	return p.done
}

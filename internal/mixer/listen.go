package mixer

import "encoding/binary"

// Hear gives f what the party says, 20 ms (a Clip's rate) at a time and without
// gaps: silence where audio is missing or the party is on hold not to be heard.
// f runs on the room's clock: it must not wait for anything, nor keep the slice.
// nil ends it; f may be running then.
func (p *Party) Hear(f func(audio []int16)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.listener = f
}

// Keys gives f each key the party presses, once, at its beginning: 0-9, *, #
// and A-D, from telephone events (RFC 4733 §3.2). f must not wait.
func (p *Party) Keys(f func(key byte)) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.pressed = f
}

// keys finds the key presses in a party's telephone events.
type keys struct {
	any   bool
	ssrc  uint32
	event byte
	from  uint32 // timestamp of the last event or segment
	upTo  uint32 // where the longest segment (RFC 4733 §2.5.1.3) of it ends
}

// read returns the keys whose first report is in the packet. RFC 4733 §2.5.1.2
// — all reports of an event have the timestamp of its beginning, so any one of
// them is enough, and the repeated ones are known by it.
func (k *keys) read(p packet) (pressed []byte) {
	if !k.any || p.ssrc != k.ssrc {
		*k = keys{ssrc: p.ssrc}
	}
	ts := p.ts
	// §2.5.1.5 — several events in a packet follow each other without a pause.
	for b := p.payload; len(b) >= 4; b = b[4:] {
		event, duration := b[0], uint32(binary.BigEndian.Uint16(b[2:]))
		start := ts
		ts += duration
		// §2.3.5 — duration 0 is for states only. Late ones are not news.
		if duration == 0 || k.any && int32(start-k.from) <= 0 {
			continue
		}
		// §2.5.1.3 — a key held for longer goes on in a new segment, which begins
		// where the last one ended.
		goesOn := k.any && event == k.event && start == k.upTo
		k.any, k.event, k.from, k.upTo = true, event, start, start+0xffff
		if !goesOn && int(event) < len(keyNames) {
			pressed = append(pressed, keyNames[event])
		}
	}
	return pressed
}

// keyNames are the DTMF events 0 to 15 (RFC 4733 §3.2, table 3).
const keyNames = "0123456789*#ABCD"

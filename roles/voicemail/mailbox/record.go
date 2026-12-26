package mailbox

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"vectorcore-tas/internal/mixer"
)

// Recording is a message or greeting being recorded. Write may run at the same
// time as the rest; Keep, KeepGreeting or Discard ends it.
type Recording struct {
	s       *Store
	box     string
	f       *os.File
	audio   chan []int16
	done    chan error
	ended   bool
	samples int // read after done
	lost    atomic.Uint64
}

// ahead is how much audio may wait for the disk: 5 s in pieces of 20 ms.
const ahead = 250

// Record starts a recording for a mailbox.
func (s *Store) Record(boxID string) (*Recording, error) {
	s.mu.Lock()
	b := s.boxes[boxID]
	s.mu.Unlock()
	if b == nil {
		return nil, ErrNotFound
	}
	f, err := os.CreateTemp(filepath.Join(s.dir, boxID), partPrefix)
	if err == nil {
		// The length in the header is written at the end.
		if _, err = f.Write(mixer.WAVHeader(0)); err != nil {
			f.Close()
			os.Remove(f.Name())
		}
	}
	if err != nil {
		return nil, fmt.Errorf("mailbox: %w", err)
	}
	r := &Recording{s: s, box: boxID, f: f, audio: make(chan []int16, ahead), done: make(chan error, 1)}
	go r.run()
	return r, nil
}

func (r *Recording) run() {
	w := bufio.NewWriterSize(r.f, 1<<16)
	var err error
	for a := range r.audio {
		if a == nil {
			break
		}
		if err != nil {
			continue
		}
		var b [2]byte
		for _, v := range a {
			binary.LittleEndian.PutUint16(b[:], uint16(v))
			if _, err = w.Write(b[:]); err != nil {
				break
			}
		}
		r.samples += len(a)
	}
	if err == nil {
		err = w.Flush()
	}
	r.done <- err
}

// Write adds audio. It never waits: when the disk is too slow the audio is lost.
func (r *Recording) Write(a []int16) {
	if len(a) == 0 {
		return // nil is the end
	}
	select {
	case r.audio <- append([]int16(nil), a...):
	default:
		r.lost.Add(1)
	}
}

// stop ends the writing. What is written after it is ignored.
func (r *Recording) stop() error {
	if r.ended {
		return os.ErrClosed
	}
	r.ended = true
	r.audio <- nil
	if n := r.lost.Load(); n > 0 {
		r.s.log.Warn("voicemail recording has gaps: the disk is too slow", "mailbox", r.box, "lost", time.Duration(n)*20*time.Millisecond)
	}
	return <-r.done
}

// Discard throws the recording away. After its end it does nothing.
func (r *Recording) Discard() {
	if !r.ended {
		_ = r.stop()
		r.f.Close()
		os.Remove(r.f.Name())
	}
}

// keep finishes the file, without the last cut of audio, under name.
func (r *Recording) keep(cut time.Duration, name string) (time.Duration, error) {
	err := r.stop()
	n := max(r.samples-int(cut*time.Duration(mixer.SampleRate)/time.Second), 0)
	if err == nil {
		err = r.f.Truncate(int64(mixer.WAVHeaderSize + 2*n))
	}
	if err == nil {
		_, err = r.f.WriteAt(mixer.WAVHeader(n), 0)
	}
	if err == nil {
		err = r.f.Sync()
	}
	return time.Duration(n) * time.Second / time.Duration(mixer.SampleRate), r.s.finish(r.f, err, r.box, name)
}

// Keep makes the recording a new message, without the last cut of audio. It
// fills in ID, UID, Length and New.
func (r *Recording) Keep(m Message, cut time.Duration) (Message, error) {
	m.ID = m.Received.UTC().Format("20060102T150405") + "-" + strings.ToLower(rand.Text()[:10])
	m.New = true
	var err error
	if m.Length, err = r.keep(cut, m.ID+".wav"); err != nil {
		return m, err
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.boxes[r.box]
	if b == nil { // deleted meanwhile
		return m, ErrNotFound
	}
	b.LastUID++
	m.UID = b.LastUID
	s.save(b)
	if err := s.writeJSON(r.box, m.ID+".json", m); err != nil {
		s.remove(r.box, m.ID+".wav")
		return m, err
	}
	b.messages = append(b.messages, m)
	s.tell(b, false, true)
	return m, nil
}

// KeepGreeting makes the recording the user's own greeting.
func (r *Recording) KeepGreeting(cut time.Duration) error {
	if _, err := r.keep(cut, greetingFile); err != nil {
		return err
	}
	s := r.s
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.boxes[r.box]
	if b == nil {
		return ErrNotFound
	}
	b.Greeting = true
	return s.save(b)
}

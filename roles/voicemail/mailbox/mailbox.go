// Package mailbox keeps voicemail: a directory for each mailbox, with its data
// in box.json, each message as a WAV file with a JSON file beside it, and the
// user's own greeting. The list of everything but the audio is in memory.
//
// There is no specification for this; the layout is our own (docs/plans/
// m6-voicemail-server.md §3). Every file is written under a temporary name and
// renamed, so a crash leaves none half written.
package mailbox

import (
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/sip"
)

// Message is one message.
type Message struct {
	ID       string        `json:"id"`
	From     string        `json:"from"` // the caller's identity; "" when withheld or not known
	Withheld bool          `json:"withheld,omitempty"`
	To       string        `json:"to"`               // the identity that was called
	Reason   string        `json:"reason,omitempty"` // why it was forwarded: RFC 4458 §2.2, e.g. "486"
	Received time.Time     `json:"received"`
	Length   time.Duration `json:"length_ns"`
	New      bool          `json:"new"`
}

// Box describes a mailbox.
type Box struct {
	ID string `json:"id"`
	// Home is the identity the mailbox was made with: whoever has it owns the
	// mailbox. Identities are all that lead to it (sip.UserKey).
	Home       string    `json:"home"`
	Identities []string  `json:"identities"`
	Created    time.Time `json:"created"`
	Greeting   bool      `json:"greeting"` // the user recorded one
	PIN        *pin      `json:"pin,omitempty"`
	// Told is how many new messages the user was last told of, for message
	// waiting by SMS.
	Told int `json:"told,omitempty"`
}

// HasPIN reports whether a PIN is set.
func (b Box) HasPIN() bool { return b.PIN != nil }

// pin is a PIN as it is stored. A PIN is short, so the hash only keeps it from
// being read at a glance: who has the files can find it by trying.
type pin struct {
	Salt []byte `json:"salt"`
	Hash []byte `json:"hash"`
}

const pinRounds = 100_000

func (p *pin) hash(v string) []byte {
	b, err := pbkdf2.Key(sha256.New, v, p.Salt, pinRounds, sha256.Size)
	if err != nil {
		panic(err) // only for impossible lengths
	}
	return b
}

// ErrNotFound means there is no such mailbox or message.
var ErrNotFound = errors.New("mailbox: not found")

type box struct {
	Box
	messages []Message // the oldest first
}

// Store is the mailboxes of one directory.
type Store struct {
	dir  string
	log  *slog.Logger
	lock *os.File
	// changed is told the identities of a mailbox whose messages changed.
	changed func(identities []string)

	mu    sync.Mutex
	boxes map[string]*box
	byKey map[string]*box
}

const (
	boxFile      = "box.json"
	greetingFile = "greeting.wav"
	partPrefix   = ".part-" // files being written
)

// Open reads the directory, and makes it if needed. One program at a time can
// use it.
func Open(dir string, log *slog.Logger) (*Store, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("mailbox: %w", err)
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("mailbox: %w", err)
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		lock.Close()
		return nil, fmt.Errorf("mailbox: %s is in use by another program: %w", dir, err)
	}
	s := &Store{dir: dir, log: log, lock: lock, boxes: map[string]*box{}, byKey: map[string]*box{}}
	list, err := os.ReadDir(dir)
	if err != nil {
		lock.Close()
		return nil, fmt.Errorf("mailbox: %w", err)
	}
	for _, e := range list {
		if !e.IsDir() {
			continue
		}
		b, err := s.load(e.Name())
		if err != nil {
			// The others still work; nothing of this one is touched.
			log.Error("mailbox not readable, left out", "mailbox", e.Name(), "err", err)
			continue
		}
		s.boxes[b.ID] = b
		for _, k := range b.Identities {
			s.byKey[k] = b
		}
	}
	return s, nil
}

// Close lets go of the directory.
func (s *Store) Close() error { return s.lock.Close() }

// OnChange sets who is told when messages come, go or become old. f gets the
// mailbox's identities; it must not wait or call the Store. Set it before use.
func (s *Store) OnChange(f func(identities []string)) { s.changed = f }

func (s *Store) load(name string) (*box, error) {
	b := &box{}
	if err := readJSON(filepath.Join(s.dir, name, boxFile), &b.Box); err != nil {
		return nil, err
	}
	if b.ID != name {
		return nil, fmt.Errorf("%s names mailbox %q", boxFile, b.ID)
	}
	list, err := os.ReadDir(filepath.Join(s.dir, name))
	if err != nil {
		return nil, err
	}
	audio := map[string]bool{}
	for _, e := range list {
		if id, ok := strings.CutSuffix(e.Name(), ".wav"); ok && !strings.HasPrefix(id, partPrefix) {
			audio[id] = true
		}
	}
	for _, e := range list {
		id, isData := strings.CutSuffix(e.Name(), ".json")
		switch {
		case strings.HasPrefix(e.Name(), partPrefix):
			// Being written when the program ended.
			s.remove(name, e.Name())
		case !isData || e.Name() == boxFile:
		default:
			var m Message
			if err := readJSON(filepath.Join(s.dir, name, e.Name()), &m); err != nil || m.ID != id || !audio[id] {
				s.log.Error("voicemail message not readable, left out", "mailbox", name, "message", id, "err", err)
				continue
			}
			b.messages = append(b.messages, m)
		}
	}
	b.Greeting = audio[strings.TrimSuffix(greetingFile, ".wav")]
	slices.SortFunc(b.messages, func(x, y Message) int { return x.Received.Compare(y.Received) })
	return b, nil
}

func (s *Store) remove(names ...string) {
	if err := os.Remove(filepath.Join(append([]string{s.dir}, names...)...)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		s.log.Error("mailbox: file not removed", "file", filepath.Join(names...), "err", err)
	}
}

func readJSON(path string, v any) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, v)
}

// writeJSON replaces a file as a whole.
func (s *Store) writeJSON(box, name string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Join(s.dir, box), partPrefix)
	if err != nil {
		return err
	}
	if _, err = f.Write(append(b, '\n')); err == nil {
		err = f.Sync()
	}
	return s.finish(f, err, box, name)
}

// finish closes a new file and gives it its name, or removes it after err.
func (s *Store) finish(f *os.File, err error, box, name string) error {
	if e := f.Close(); err == nil {
		err = e
	}
	if err == nil {
		err = os.Rename(f.Name(), filepath.Join(s.dir, box, name))
	}
	if err != nil {
		os.Remove(f.Name())
		return fmt.Errorf("mailbox: %w", err)
	}
	return nil
}

// Find returns the mailbox of identity, one of all the identities its
// subscriber has now. When the identity led to a mailbox whose home is not
// among them, the identity has a new owner: it no longer leads there, so
// that nobody hears the messages of who had the number before. (When every
// identity of a subscriber goes to another, that cannot be seen: the operator
// then deletes the mailbox.)
func (s *Store) Find(identity string, all []string) (Box, error) {
	keys := keysOf(append([]string{identity}, all...))
	s.mu.Lock()
	defer s.mu.Unlock()
	var b *box
	for _, k := range keys {
		if c := s.byKey[k]; c != nil && slices.Contains(keys, c.Home) {
			b = c
			break
		}
	}
	for _, k := range keys {
		if c := s.byKey[k]; c != nil && c != b {
			s.log.Warn("identity has a new owner; it no longer leads to the old mailbox", "identity", k, "mailbox", c.ID)
			c.Identities = slices.DeleteFunc(slices.Clone(c.Identities), func(v string) bool { return v == k })
			delete(s.byKey, k)
			s.save(c)
		}
	}
	if b == nil {
		return Box{}, ErrNotFound
	}
	if !slices.Equal(b.Identities, keys) && len(all) > 0 {
		for _, k := range b.Identities {
			delete(s.byKey, k)
		}
		b.Identities = keys
		for _, k := range keys {
			s.byKey[k] = b
		}
		s.save(b)
	}
	return b.Box, nil
}

// save writes box.json. The change is in use even if that fails.
func (s *Store) save(b *box) error {
	err := s.writeJSON(b.ID, boxFile, b.Box)
	if err != nil {
		s.log.Error("mailbox not saved", "mailbox", b.ID, "err", err)
	}
	return err
}

func keysOf(list []string) (out []string) {
	for _, v := range list {
		if k, ok := sip.UserKey(v); ok && !slices.Contains(out, k) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

// Known returns the mailbox an identity led to last, for when the HSS cannot
// be asked.
func (s *Store) Known(identity string) (Box, error) {
	k, _ := sip.UserKey(identity)
	s.mu.Lock()
	defer s.mu.Unlock()
	if b := s.byKey[k]; b != nil {
		return b.Box, nil
	}
	return Box{}, ErrNotFound
}

// Make returns the mailbox of identity as Find, and makes it if there is none.
func (s *Store) Make(identity string, all []string) (Box, error) {
	b, err := s.Find(identity, all)
	if err == nil {
		return b, nil
	}
	keys := keysOf(append([]string{identity}, all...))
	if len(keys) == 0 {
		return Box{}, fmt.Errorf("mailbox: %q is not a user identity", identity)
	}
	home := keys[0]
	if len(all) > 0 {
		if k, ok := sip.UserKey(all[0]); ok {
			home = k
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, k := range keys {
		if c := s.byKey[k]; c != nil { // made meanwhile
			return c.Box, nil
		}
	}
	n := &box{Box: Box{ID: strings.ToLower(rand.Text()), Home: home, Identities: keys, Created: time.Now().UTC().Truncate(time.Second)}}
	if err := os.Mkdir(filepath.Join(s.dir, n.ID), 0o700); err != nil {
		return Box{}, fmt.Errorf("mailbox: %w", err)
	}
	if err := s.writeJSON(n.ID, boxFile, n.Box); err != nil {
		os.Remove(filepath.Join(s.dir, n.ID))
		return Box{}, err
	}
	s.boxes[n.ID] = n
	for _, k := range keys {
		s.byKey[k] = n
	}
	s.log.Info("mailbox made", "mailbox", n.ID, "home", home)
	return n.Box, nil
}

// Boxes lists all mailboxes, by home.
func (s *Store) Boxes() []Box {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Box, 0, len(s.boxes))
	for _, b := range s.boxes {
		out = append(out, b.Box)
	}
	slices.SortFunc(out, func(a, b Box) int { return strings.Compare(a.Home+a.ID, b.Home+b.ID) })
	return out
}

// Get returns a mailbox and its messages, the oldest first.
func (s *Store) Get(id string) (Box, []Message, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.boxes[id]
	if b == nil {
		return Box{}, nil, ErrNotFound
	}
	return b.Box, slices.Clone(b.messages), nil
}

// Count returns how many new and old messages an identity has.
func (s *Store) Count(identity string) (fresh, old int) {
	k, _ := sip.UserKey(identity)
	s.mu.Lock()
	defer s.mu.Unlock()
	if b := s.byKey[k]; b != nil {
		for _, m := range b.messages {
			if m.New {
				fresh++
			} else {
				old++
			}
		}
	}
	return fresh, old
}

// Totals counts mailboxes and messages.
func (s *Store) Totals() (boxes, messages int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.boxes {
		messages += len(b.messages)
	}
	return len(s.boxes), messages
}

// tell runs with the lock held.
func (s *Store) tell(b *box) {
	if s.changed != nil {
		s.changed(slices.Clone(b.Identities))
	}
}

// at finds a message; the lock is held.
func (s *Store) at(boxID, id string) (*box, int, error) {
	b := s.boxes[boxID]
	if b == nil {
		return nil, 0, ErrNotFound
	}
	i := slices.IndexFunc(b.messages, func(m Message) bool { return m.ID == id })
	if i < 0 {
		return nil, 0, ErrNotFound
	}
	return b, i, nil
}

// Heard makes a message an old one.
func (s *Store) Heard(boxID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, i, err := s.at(boxID, id)
	if err != nil || !b.messages[i].New {
		return err
	}
	m := b.messages[i]
	m.New = false
	if err := s.writeJSON(boxID, id+".json", m); err != nil {
		return err
	}
	b.messages[i] = m
	s.tell(b)
	return nil
}

// Delete removes a message for good.
func (s *Store) Delete(boxID, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b, i, err := s.at(boxID, id)
	if err != nil {
		return err
	}
	s.drop(b, i)
	s.tell(b)
	return nil
}

func (s *Store) drop(b *box, i int) {
	id := b.messages[i].ID
	s.remove(b.ID, id+".json") // first: audio alone is not a message
	s.remove(b.ID, id+".wav")
	b.messages = slices.Delete(slices.Clone(b.messages), i, i+1)
}

// Expire removes every message received before t, and returns how many.
func (s *Store) Expire(t time.Time) (n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, b := range s.boxes {
		had := len(b.messages)
		for len(b.messages) > 0 && b.messages[0].Received.Before(t) {
			s.drop(b, 0)
		}
		if gone := had - len(b.messages); gone > 0 {
			n += gone
			s.tell(b)
		}
	}
	return n
}

// DeleteBox removes a mailbox with everything in it.
func (s *Store) DeleteBox(id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.boxes[id]
	if b == nil {
		return ErrNotFound
	}
	delete(s.boxes, id)
	for _, k := range b.Identities {
		if s.byKey[k] == b {
			delete(s.byKey, k)
		}
	}
	if len(b.messages) > 0 || b.Told > 0 {
		s.tell(b)
	}
	if err := os.RemoveAll(filepath.Join(s.dir, id)); err != nil {
		return fmt.Errorf("mailbox: %w", err)
	}
	return nil
}

func (s *Store) audio(boxID, name string) (mixer.Clip, error) {
	b, err := os.ReadFile(filepath.Join(s.dir, boxID, name))
	if err != nil {
		return nil, fmt.Errorf("mailbox: %w", err)
	}
	return mixer.ParseWAV(b)
}

// Audio returns a message's recording.
func (s *Store) Audio(boxID, id string) (mixer.Clip, error) {
	s.mu.Lock()
	_, _, err := s.at(boxID, id)
	s.mu.Unlock()
	if err != nil {
		return nil, err
	}
	return s.audio(boxID, id+".wav")
}

// Greeting returns the user's own greeting; ErrNotFound when there is none.
func (s *Store) Greeting(boxID string) (mixer.Clip, error) {
	s.mu.Lock()
	b := s.boxes[boxID]
	s.mu.Unlock()
	if b == nil || !b.Greeting {
		return nil, ErrNotFound
	}
	return s.audio(boxID, greetingFile)
}

// DeleteGreeting goes back to the default greeting.
func (s *Store) DeleteGreeting(boxID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.boxes[boxID]
	if b == nil {
		return ErrNotFound
	}
	s.remove(boxID, greetingFile)
	b.Greeting = false
	return s.save(b)
}

// SetPIN sets the PIN, or removes it ("").
func (s *Store) SetPIN(boxID, v string) error {
	var p *pin
	if v != "" {
		p = &pin{Salt: make([]byte, 16)}
		rand.Read(p.Salt)
		p.Hash = p.hash(v)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.boxes[boxID]
	if b == nil {
		return ErrNotFound
	}
	old := b.PIN
	b.PIN = p
	if err := s.save(b); err != nil {
		b.PIN = old
		return err
	}
	return nil
}

// SetTold notes how many new messages the user was told of.
func (s *Store) SetTold(boxID string, fresh int) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	b := s.boxes[boxID]
	if b == nil {
		return ErrNotFound
	}
	if b.Told == fresh {
		return nil
	}
	b.Told = fresh
	return s.save(b)
}

// CheckPIN reports whether v is the PIN. Without one nothing is right; that
// takes as long, so that the time does not tell who has a mailbox.
func (s *Store) CheckPIN(boxID, v string) bool {
	s.mu.Lock()
	b := s.boxes[boxID]
	var p *pin
	if b != nil {
		p = b.PIN
	}
	s.mu.Unlock()
	if p == nil {
		(&pin{}).hash(v)
		return false
	}
	return subtle.ConstantTimeCompare(p.hash(v), p.Hash) == 1
}

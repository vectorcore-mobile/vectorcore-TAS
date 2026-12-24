package mailbox

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func open(t *testing.T, dir string) *Store {
	t.Helper()
	s, err := Open(dir, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	return s
}

func record(t *testing.T, s *Store, box string, at time.Time, pieces int) Message {
	t.Helper()
	r, err := s.Record(box)
	if err != nil {
		t.Fatal(err)
	}
	a := make([]int16, 320)
	for i := range pieces {
		a[0] = int16(i + 1)
		r.Write(a)
	}
	m, err := r.Keep(Message{From: "tel:+15550199", To: "tel:+15550100", Reason: "486", Received: at}, 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	r.Discard() // nothing any more
	return m
}

var user = []string{"sip:user1@example.net", "tel:+15550100", "sip:+15550100@example.net;user=phone"}

func TestStore(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	var told [][]string
	s.OnChange(func(k []string) { told = append(told, k) })
	if _, err := s.Find("tel:+1-555-0100", user); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	b, err := s.Make("tel:+1-555-0100", user)
	if err != nil || b.Home != "sip:user1@example.net" || len(b.Identities) != 2 {
		t.Fatalf("%+v %v", b, err)
	}
	if again, err := s.Make("sip:user1@EXAMPLE.net", user); err != nil || again.ID != b.ID {
		t.Error(again, err)
	}
	now := time.Now()
	second := record(t, s, b.ID, now, 5)
	first := record(t, s, b.ID, now.Add(-48*time.Hour), 3)
	if second.Length != 80*time.Millisecond || !second.New {
		t.Errorf("%+v", second)
	}
	if err := s.Heard(b.ID, second.ID); err != nil {
		t.Error(err)
	}
	r, _ := s.Record(b.ID)
	r.Write([]int16{7, 8})
	if err := r.KeepGreeting(0); err != nil {
		t.Error(err)
	}
	if err := s.SetPIN(b.ID, "4711"); err != nil {
		t.Error(err)
	}
	if len(told) != 3 || len(told[0]) != 2 {
		t.Error(told)
	}

	// Another program cannot use it; after a crash all is there, in order, and
	// what was half written is gone.
	if _, err := Open(dir, s.log); err == nil {
		t.Error("opened twice")
	}
	part := filepath.Join(dir, b.ID, partPrefix+"123")
	os.WriteFile(part, []byte("RIFF"), 0o600)
	os.WriteFile(filepath.Join(dir, b.ID, "bad.json"), []byte("{"), 0o600)
	os.Mkdir(filepath.Join(dir, "other"), 0o700)
	s.Close()
	s = open(t, dir)
	got, list, err := s.Get(b.ID)
	if err != nil || len(list) != 2 || list[0].ID != first.ID || list[1].New || !list[0].New || !got.Greeting || !got.HasPIN() {
		t.Fatalf("%+v %+v %v", got, list, err)
	}
	if _, err := os.Stat(part); err == nil {
		t.Error("a part is left")
	}
	if n, old := s.Count("sip:user1@example.net"); n != 1 || old != 1 {
		t.Error(n, old)
	}
	if a, err := s.Audio(b.ID, second.ID); err != nil || len(a) != 4*320 || a[3*320] != 4 {
		t.Error(len(a), err)
	}
	if a, err := s.Greeting(b.ID); err != nil || len(a) != 2 || a[1] != 8 {
		t.Error(a, err)
	}
	if !s.CheckPIN(b.ID, "4711") || s.CheckPIN(b.ID, "4712") || s.CheckPIN(b.ID, "") || s.CheckPIN("x", "4711") {
		t.Error("PIN")
	}
	if f, err := os.ReadFile(filepath.Join(dir, b.ID, boxFile)); err != nil || strings.Contains(string(f), "4711") {
		t.Error("the PIN is in the file", err)
	}
	if n := s.Expire(now.Add(-time.Hour)); n != 1 {
		t.Error(n)
	}
	if err := s.Delete(b.ID, first.ID); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
	if err := s.DeleteGreeting(b.ID); err != nil {
		t.Error(err)
	}
	if err := s.Delete(b.ID, second.ID); err != nil {
		t.Error(err)
	}
	files, _ := os.ReadDir(filepath.Join(dir, b.ID))
	if len(files) != 2 { // box.json, bad.json
		t.Error(files)
	}
	if err := s.DeleteBox(b.ID); err != nil {
		t.Error(err)
	}
	if _, err := s.Known("tel:+15550100"); !errors.Is(err, ErrNotFound) {
		t.Error(err)
	}
}

// A number that goes to another subscriber does not open the old mailbox.
func TestNewOwner(t *testing.T) {
	dir := t.TempDir()
	s := open(t, dir)
	old, _ := s.Make("tel:+15550100", user)
	other := []string{"sip:user2@example.net", "tel:+15550100"}
	if _, err := s.Find("tel:+15550100", other); !errors.Is(err, ErrNotFound) {
		t.Fatal(err)
	}
	b, err := s.Make("tel:+15550100", other)
	if err != nil || b.ID == old.ID {
		t.Fatal(b, err)
	}
	s.Close()
	s = open(t, dir)
	if got, err := s.Known("tel:+15550100"); err != nil || got.ID != b.ID {
		t.Error(got, err)
	}
	// The old owner has a new number, and still the messages.
	if got, err := s.Find("tel:+15550177", []string{"sip:user1@example.net", "tel:+15550177"}); err != nil || got.ID != old.ID {
		t.Error(got, err)
	}
	if got, err := s.Known("tel:+15550177"); err != nil || got.ID != old.ID {
		t.Error(got, err)
	}
}

func TestDiscard(t *testing.T) {
	s := open(t, t.TempDir())
	b, _ := s.Make("tel:+15550100", nil)
	r, _ := s.Record(b.ID)
	r.Write(make([]int16, 320))
	r.Discard()
	r.Write(make([]int16, 320))
	r, _ = s.Record(b.ID)
	if err := s.DeleteBox(b.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Keep(Message{Received: time.Now()}, 0); err == nil {
		t.Error("kept in a deleted mailbox")
	}
	if files, _ := os.ReadDir(s.dir); len(files) != 1 {
		t.Error(files)
	}
}

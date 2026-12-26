package smpp

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"strings"
	"testing"
	"time"
)

// smsc is the other side, on loopback.
type smsc struct {
	t    *testing.T
	l    net.Listener
	conn net.Conn
}

func newSMSC(t *testing.T) *smsc {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	return &smsc{t: t, l: l}
}

func (s *smsc) accept() {
	s.t.Helper()
	s.l.(*net.TCPListener).SetDeadline(time.Now().Add(5 * time.Second))
	c, err := s.l.Accept()
	if err != nil {
		s.t.Fatal(err)
	}
	s.conn = c
	s.t.Cleanup(func() { c.Close() })
}

func (s *smsc) read(id uint32) pdu {
	s.t.Helper()
	s.conn.SetReadDeadline(time.Now().Add(5 * time.Second))
	p, err := readPDU(s.conn)
	if err != nil || p.id != id {
		s.t.Fatalf("got %+v %v, want 0x%08x", p, err, id)
	}
	return p
}

func (s *smsc) write(id, status, seq uint32, body string) {
	b := binary.BigEndian.AppendUint32(nil, uint32(16+len(body)))
	for _, v := range []uint32{id, status, seq} {
		b = binary.BigEndian.AppendUint32(b, v)
	}
	s.conn.Write(append(b, body...))
}

func (s *smsc) bind() {
	s.t.Helper()
	s.accept()
	s.write(bindTransmitterResp, 0, s.read(bindTransmitter).seq, "smsc\x00")
}

func start(t *testing.T, s *smsc, enquire time.Duration) (*Client, func()) {
	c, err := New(Config{Address: s.l.Addr().String(), SystemID: "vm", Password: "secret", ConnectTimeout: time.Second,
		AnswerTimeout: 300 * time.Millisecond, EnquireLink: enquire, Reconnect: 20 * time.Millisecond}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	stop := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("does not stop")
		}
	}
	t.Cleanup(stop)
	return c, stop
}

func bound(t *testing.T, c *Client, want bool) {
	t.Helper()
	for range 500 {
		if c.Bound() == want {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("bound is not", want)
}

var msg = Message{ServiceType: "VMN", From: Address{TONInternational, NPIISDN, "15550100"}, To: Address{TONInternational, NPIISDN, "15550101"},
	ESMClass: UserData, DataCoding: 0xC8, Text: []byte{4, 1, 2, 0, 3}}

type result struct {
	id  string
	err error
}

func submit(c *Client) chan result {
	out := make(chan result, 1)
	go func() {
		id, err := c.Submit(context.Background(), msg)
		out <- result{id, err}
	}()
	return out
}

func TestSession(t *testing.T) {
	s := newSMSC(t)
	c, stop := start(t, s, time.Hour)
	if _, err := c.Submit(context.Background(), msg); err != ErrNotBound {
		t.Error(err)
	}
	s.accept()
	p := s.read(bindTransmitter)
	if string(p.body) != "vm\x00secret\x00\x00\x34\x00\x00\x00" || p.seq != 1 {
		t.Errorf("%q %d", p.body, p.seq)
	}
	s.write(bindTransmitterResp, 0, p.seq, "smsc\x00")
	bound(t, c, true)

	got := submit(c)
	p = s.read(submitSM)
	// §4.4.1, field by field.
	want := "564d4e00" + "0101" + hex.EncodeToString([]byte("15550100")) + "00" + "0101" + hex.EncodeToString([]byte("15550101")) + "00" +
		"40" + "00" + "00" + "00" + "00" + "00" + "00" + "c8" + "00" + "05" + "0401020003"
	if hex.EncodeToString(p.body) != want {
		t.Errorf("%x\n%s", p.body, want)
	}
	s.write(submitSM|response, 0, p.seq, "id-1\x00")
	if r := <-got; r.err != nil || r.id != "id-1" {
		t.Error(r)
	}
	for status, id := range map[uint32]uint32{StatusThrottled: submitSM | response, statusInvCmdID: genericNack} {
		got = submit(c)
		s.write(id, status, s.read(submitSM).seq, "")
		var e StatusError
		if r := <-got; !errors.As(r.err, &e) || uint32(e) != status {
			t.Error(r)
		}
	}
	// No answer; the late one is dropped.
	got = submit(c)
	p = s.read(submitSM)
	if r := <-got; r.err == nil || !strings.Contains(r.err.Error(), "no response") {
		t.Error(r)
	}
	s.write(submitSM|response, 0, p.seq, "late\x00")
	// The SMSC's own requests.
	s.write(enquireLink, 0, 77, "")
	if p := s.read(enquireLink | response); p.seq != 77 {
		t.Error(p)
	}
	s.write(0x00000005, 0, 78, "x")
	if p := s.read(genericNack); p.seq != 78 || p.status != statusInvCmdID {
		t.Error(p)
	}
	// It ends the session: a new one is made. A waiting message fails at once.
	got = submit(c)
	s.read(submitSM)
	s.write(unbind, 0, 79, "")
	s.read(unbind | response)
	if r := <-got; r.err == nil {
		t.Error("submitted")
	}
	s.bind()
	bound(t, c, true)
	// We end it.
	go func() {
		s.write(unbind|response, 0, s.read(unbind).seq, "")
	}()
	stop()
	if c.Bound() {
		t.Error("bound")
	}
}

func TestReconnect(t *testing.T) {
	s := newSMSC(t)
	c, _ := start(t, s, 50*time.Millisecond)
	s.accept()
	s.write(bindTransmitterResp, 0x0E, s.read(bindTransmitter).seq, "") // wrong password
	s.bind()
	bound(t, c, true)
	s.write(enquireLink|response, 0, s.read(enquireLink).seq, "")
	s.read(enquireLink) // not answered
	bound(t, c, false)
	s.bind()
	bound(t, c, true)
	s.conn.Write([]byte{0, 0, 0, 3, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}) // not SMPP
	s.bind()
	bound(t, c, true)
}

func TestValidate(t *testing.T) {
	ok := Config{Address: "smsc:2775", SystemID: "a", ConnectTimeout: 1, AnswerTimeout: 1, EnquireLink: 1, Reconnect: 1}
	if err := ok.Validate(); err != nil {
		t.Error(err)
	}
	for want, change := range map[string]func(*Config){
		"host:port":             func(c *Config) { c.Address = "smsc" },
		"system_id is required": func(c *Config) { c.SystemID = "" },
		"at most 8":             func(c *Config) { c.Password = "123456789" },
		"ASCII":                 func(c *Config) { c.SystemType = "a\x00b" },
		"timers":                func(c *Config) { c.EnquireLink = 0 },
	} {
		c := ok
		change(&c)
		if err := c.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Error(want, err)
		}
	}
	for in, want := range map[string]Address{"+15550100": {1, 1, "15550100"}, "86": {0, 1, "86"}, "Voicemail": {5, 0, "Voicemail"}} {
		if a, err := ParseAddress(in); err != nil || a != want {
			t.Error(in, a, err)
		}
	}
	for _, in := range []string{"", "+", "+1a", "twelve chars", "é"} {
		if a, err := ParseAddress(in); err == nil {
			t.Error(in, a)
		}
	}
	m := msg
	m.Text = make([]byte, 255)
	if m.Validate() == nil {
		t.Error("too long")
	}
}

func FuzzReadPDU(f *testing.F) {
	f.Add([]byte{0, 0, 0, 17, 0x80, 0, 0, 4, 0, 0, 0, 0, 0, 0, 0, 1, 0})
	f.Fuzz(func(t *testing.T, b []byte) {
		p, err := readPDU(bytes.NewReader(b))
		if err == nil && (len(b) < 16+len(p.body) || !bytes.Equal(p.body, b[16:16+len(p.body)])) {
			t.Fatal(p)
		}
	})
}

func deliver(esm, dcs byte, text string, tail string) string {
	return "\x00\x01\x0115550100\x00\x00\x0115550\x00" + string([]byte{esm, 0, 0, 0, 0, 0, 0, dcs, 0, byte(len(text))}) + text + tail
}

func TestReceive(t *testing.T) {
	s := newSMSC(t)
	c, err := New(Config{Address: s.l.Addr().String(), SystemID: "vm", ConnectTimeout: time.Second, AnswerTimeout: time.Second, EnquireLink: time.Hour, Reconnect: time.Second}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan Message, 1)
	c.OnMessage = func(m Message) uint32 {
		got <- m
		if len(m.Text) == 1 {
			return StatusTemporary
		}
		return StatusOK
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { c.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	s.accept()
	s.write(bindTransceiver|response, 0, s.read(bindTransceiver).seq, "smsc\x00")
	for i, x := range []struct {
		body, text string
		status     uint32
	}{
		{deliver(0, 0, "STATUS", ""), "STATUS", 0},
		{deliver(UserData, 4, "x", ""), "x", StatusTemporary},
		{deliver(0, 4, "", "\x02\x0a\x00\x02ab\x04\x24\x00\x04long"), "long", 0},
		{deliver(receipt, 0, "id:1", ""), "", 0},
		{deliver(0, 0, "abc", "")[:20], "", StatusInvMsgLen},
		{deliver(0, 0, "", "\x04\x24\x00\x09long"), "", StatusInvMsgLen},
	} {
		s.write(deliverSM, 0, uint32(i+7), x.body)
		p := s.read(deliverSM | response)
		if p.status != x.status || p.seq != uint32(i+7) || string(p.body) != "\x00" {
			t.Errorf("%q: %+v", x.body, p)
		}
		if x.text == "" {
			continue
		}
		m := <-got
		if string(m.Text) != x.text || m.From != (Address{1, 1, "15550100"}) || m.To != (Address{0, 1, "15550"}) || m.ESMClass != x.body[20] {
			t.Errorf("%q: %+v", x.body, m)
		}
	}
	if len(got) != 0 {
		t.Error(<-got)
	}
}

func FuzzParseMessage(f *testing.F) {
	f.Add([]byte(deliver(0, 0, "STATUS", "\x04\x24\x00\x00")))
	f.Fuzz(func(t *testing.T, b []byte) {
		m, err := parseMessage(b)
		if err != nil || len(m.Text) > 254 {
			return
		}
		// What we write we read.
		if m, err = parseMessage(m.body()); err != nil {
			t.Fatal(m, err)
		}
	})
}

package voicemail

import (
	"encoding/binary"
	"encoding/hex"
	"io"
	"net"
	"sync"
	"testing"
	"time"

	"vectorcore-tas/internal/smpp"
	"vectorcore-tas/roles/voicemail/mailbox"
)

// fakeSMSC takes every message and answers with status.
type fakeSMSC struct {
	l net.Listener

	mu     sync.Mutex
	status uint32
	got    []string // submit_sm bodies, hexadecimal
	conn   net.Conn
	taken  []uint32 // command_status of our deliver_sm
}

func newFakeSMSC(t *testing.T, addr string) *fakeSMSC {
	t.Helper()
	l, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	f := &fakeSMSC{l: l}
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go f.serve(c)
		}
	}()
	return f
}

func (f *fakeSMSC) serve(c net.Conn) {
	defer c.Close()
	for {
		h := make([]byte, 16)
		if _, err := io.ReadFull(c, h); err != nil {
			return
		}
		body := make([]byte, binary.BigEndian.Uint32(h)-16)
		io.ReadFull(c, body)
		if h[4]&0x80 != 0 {
			f.mu.Lock()
			f.taken = append(f.taken, binary.BigEndian.Uint32(h[8:]))
			f.mu.Unlock()
			continue
		}
		status := uint32(0)
		f.mu.Lock()
		f.conn = c
		f.mu.Unlock()
		if h[7] == 4 {
			f.mu.Lock()
			f.got = append(f.got, hex.EncodeToString(body))
			status = f.status
			f.mu.Unlock()
		}
		binary.BigEndian.PutUint32(h, 17)
		h[4] = 0x80
		binary.BigEndian.PutUint32(h[8:], status)
		c.Write(append(h, 0))
	}
}

func (f *fakeSMSC) set(status uint32) {
	f.mu.Lock()
	f.status = status
	f.mu.Unlock()
}

func (f *fakeSMSC) sms() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.got...)
}

func withSMS(addr string) func(*Settings) {
	return func(s *Settings) {
		s.SMS = &SMSSettings{From: "+15550100086", Count: true, Delay: 100 * time.Millisecond}
		s.SMSC = smscSettings(addr)
	}
}

func smscSettings(addr string) *SMSCSettings {
	return &SMSCSettings{Retry: time.Second, Tries: 2, Config: smpp.Config{Address: addr, SystemID: "vm", ConnectTimeout: time.Second,
		AnswerTimeout: time.Second, EnquireLink: time.Hour, Reconnect: 50 * time.Millisecond}}
}

// sms is the whole submit_sm for user 1 with n new messages.
func sms(n byte) string {
	dcs := "c8"
	if n == 0 {
		dcs = "c0"
	}
	return "00" + "0101" + hex.EncodeToString([]byte("15550100086")) + "00" + "0101" + hex.EncodeToString([]byte("15550100001")) + "00" +
		"40" + "0000" + "0000" + "0000" + dcs + "00" + "05" + "04010200" + hex.EncodeToString([]byte{n})
}

func (r *rig) put(t *testing.T) mailbox.Message {
	t.Helper()
	b, err := r.s.Provision(t.Context(), "tel:+15550100001")
	if err != nil {
		t.Fatal(err)
	}
	rec, err := r.s.store.Record(b.ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Write(make([]int16, 1600))
	m, err := rec.Keep(mailbox.Message{Received: time.Now()}, 0)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func (r *rig) box(t *testing.T) mailbox.Box {
	t.Helper()
	b, err := r.s.store.Known("tel:+15550100001")
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func TestSMS(t *testing.T) {
	t.Parallel()
	f := newFakeSMSC(t, "127.0.0.1:0")
	r := newRig(t, withSMS(f.l.Addr().String()))
	soon(t, "connected", func() bool { return r.s.SMS().Connected })
	last := func(n int, want string) {
		t.Helper()
		soon(t, want, func() bool { l := f.sms(); return len(l) == n && l[n-1] == want })
	}
	// Two at once make one SMS.
	a, b := r.put(t), r.put(t)
	last(1, sms(2))
	id := r.box(t).ID
	soon(t, "noted", func() bool { return r.box(t).Told == 2 })
	r.s.store.Heard(id, a.ID)
	r.s.store.Heard(id, b.ID)
	last(2, sms(0))
	// Deleting an old message changes nothing for the phone.
	r.s.store.Delete(id, a.ID)
	// The SMSC has no room: again later, but not for ever.
	f.set(smpp.StatusQueueFull)
	r.put(t)
	last(3, sms(1))
	last(4, sms(1))
	soon(t, "given up", func() bool { return r.s.SMS().Refused == 1 && r.s.SMS().Waiting == 0 })
	// Refused for good: once.
	f.set(0x0B)
	r.put(t)
	last(5, sms(2))
	soon(t, "refused", func() bool { return r.s.SMS().Refused == 2 && r.s.SMS().Waiting == 0 })
	f.set(0)

	// A subscribed phone is told over SIP.
	user := "sip:+15550100001@" + home
	if x := r.subscribe(user, user, 600); x.StatusCode != 200 {
		t.Fatal(x.StatusCode)
	}
	r.put(t)
	soon(t, "noted", func() bool { return r.box(t).Told == 3 })
	if l := f.sms(); len(l) != 5 {
		t.Error(l[5:])
	}
	if s := r.s.SMS(); s.Sent != 2 {
		t.Error(s)
	}
}

// The SMSC comes later: nothing is lost. When the mailbox goes, so does the sign.
func TestSMSLater(t *testing.T) {
	t.Parallel()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	l.Close()
	r := newRig(t, withSMS(addr))
	r.put(t)
	time.Sleep(300 * time.Millisecond)
	if s := r.s.SMS(); s.Connected || s.Waiting != 1 || s.Refused != 0 {
		t.Error(s)
	}
	f := newFakeSMSC(t, addr)
	soon(t, "the SMS", func() bool { l := f.sms(); return len(l) == 1 && l[0] == sms(1) })
	r.s.store.DeleteBox(r.box(t).ID)
	soon(t, "the sign is gone", func() bool { l := f.sms(); return len(l) == 2 && l[1] == sms(0) })
	// An empty mailbox goes without an SMS.
	b, _ := r.s.store.Make("tel:+15550100001", nil)
	r.s.store.DeleteBox(b.ID)
	time.Sleep(300 * time.Millisecond)
	if l := f.sms(); len(l) != 2 {
		t.Error(l)
	}
}

// What the user does not know when the program starts is told then.
func TestSMSAtStart(t *testing.T) {
	t.Parallel()
	f := newFakeSMSC(t, "127.0.0.1:0")
	r := newRig(t, nil)
	r.put(t)
	withSMS(f.l.Addr().String())(&r.s.set)
	x, err := newTexter(r.s, *r.s.set.SMS)
	if err != nil {
		t.Fatal(err)
	}
	if r.s.smsc, err = smpp.New(r.s.set.SMSC.Config, r.s.log); err != nil {
		t.Fatal(err)
	}
	r.s.wg.Go(func() { r.s.smsc.Run(t.Context()) })
	r.s.wg.Go(func() { x.run(t.Context()) })
	soon(t, "the SMS", func() bool { l := f.sms(); return len(l) == 1 && l[0] == sms(1) })
	soon(t, "noted", func() bool { return r.box(t).Told == 1 })
}

func TestWaitingSMS(t *testing.T) {
	for _, c := range []struct {
		fresh int
		count bool
		dcs   byte
		text  string
	}{{0, true, 0xC0, "0401020000"}, {1, true, 0xC8, "0401020001"}, {300, true, 0xC8, "04010200ff"}, {0, false, 0xC0, ""}, {7, false, 0xC8, ""}} {
		m := waitingSMS(c.fresh, c.count)
		if m.DataCoding != c.dcs || hex.EncodeToString(m.Text) != c.text || (m.ESMClass == 0x40) != c.count {
			t.Errorf("%+v: %+v", c, m)
		}
	}
	if a, ok := number(mailbox.Box{Home: "sip:a@b", Identities: []string{"sip:a@b", "tel:5;phone-context=x", "tel:+15550100"}}); !ok || a.Value != "15550100" {
		t.Error(a, ok)
	}
	if a, ok := number(mailbox.Box{Home: "sip:a@b"}); ok {
		t.Error(a)
	}
}

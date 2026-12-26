package tas

import (
	"context"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/roles/tas/announce"
)

// These tests run the whole TAS on loopback sockets. One host plays the caller
// with its S-CSCF, and the called side.
type annRig struct {
	t     *testing.T
	front *Front
	svc   *announce.Service
	addr  netip.AddrPort // the TAS
	far   netip.AddrPort
	layer *txn.Layer
	rtp   *net.UDPConn
	audio chan struct{} // one for each packet

	called func(tx *txn.Server) // answers the INVITE that the TAS passes on

	mu  sync.Mutex
	out []string // INVITEs that left the TAS: the Route
	res chan *sip.Message
	inv *sip.Message
	seq int
}

func (r *annRig) Request(tx *txn.Server) {
	if tx.Req.Method == "INVITE" {
		r.mu.Lock()
		r.out = append(r.out, tx.Req.Get("Route"))
		r.mu.Unlock()
		r.called(tx)
		return
	}
	tx.Reply(200)
}
func (r *annRig) ACK(transport.Source, *sip.Message) {}

func refuse(code int, header ...string) func(*txn.Server) {
	return func(tx *txn.Server) {
		m := sip.NewResponse(tx.Req, code, tx.Tag)
		for i := 0; i < len(header); i += 2 {
			m.Add(header[i], header[i+1])
		}
		tx.Respond(m)
	}
}

func newAnnRig(t *testing.T, change func(*announce.Settings)) *annRig {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	srv, far := listen(t), listen(t)
	r := &annRig{t: t, addr: srv.Addr(), far: far.Addr(), audio: make(chan struct{}, 1000), res: make(chan *sip.Message, 50), called: refuse(480)}
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	r.rtp = c
	t.Cleanup(func() { c.Close() })
	go func() {
		b := make([]byte, 2000)
		for {
			n, err := c.Read(b)
			if err != nil {
				return
			}
			if n == 172 && b[1] == 9 { // 20 ms of G.722
				r.audio <- struct{}{}
			}
		}
	}()
	set := testSettings(t, testRules)
	set.Addr, set.Timers = r.addr, confTimers
	set.Trusted = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	short := []mixer.Clip{make(mixer.Clip, 1600)} // 100 ms
	a := &announce.Settings{Contact: "sip:" + r.addr.String(), Agent: set.warnAgent(), Timers: confTimers, SetupTime: time.Second, MaxTime: 2 * time.Second,
		Media: mixer.Config{Address: r.addr.Addr(), PortMin: 43000, PortMax: 43999, JitterMax: time.Second, RTPTimeout: time.Minute},
		Messages: []announce.Message{
			{Name: "bad-number", Codes: []int{404, 484}, Causes: []int{1, 28}, Clips: short, Times: 2},
			{Name: "not-available", Codes: []int{480}, Causes: []int{20}, NotAfterRinging: true, Clips: short, Times: 1}}}
	if change != nil {
		change(a)
	}
	set.Announcements = a
	tas := New(set, noDNS{}, log)
	p, err := proxy.New(proxy.Config{TimerC: 181 * time.Second, Schemes: schemes}, tas, log)
	if err != nil {
		t.Fatal(err)
	}
	r.front = tas.Front(p)
	layer := func(s *transport.Server, core txn.Core) *txn.Layer {
		l, err := txn.New(txn.Config{SentBy: s.Addr(), MaxTransactions: 1000,
			ServerTimers: func(transport.Source) txn.Timers { return confTimers }}, s, core, log)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	l := layer(srv, r.front)
	p.Attach(l, srv)
	tas.Attach(l, srv)
	if err := r.front.StartAnnouncements(); err != nil {
		t.Fatal(err)
	}
	r.svc = r.front.Announcements()
	r.layer = layer(far, r)
	srv.Start(l)
	far.Start(r.layer)
	return r
}

// offer is the captured iPhone's (testdata/pcaps/volte-iphone-nokia-calls.pcap
// frame 14), with G.722 as the P-CSCF adds it.
func (r *annRig) offer(current, strength string) string {
	s := fmt.Sprintf("v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\nm=audio %d RTP/AVP 104 9 100\r\n"+
		"a=rtpmap:104 AMR-WB/16000\r\na=rtpmap:9 G722/8000\r\na=rtpmap:100 telephone-event/8000\r\na=sendrecv\r\n", r.rtp.LocalAddr().(*net.UDPAddr).Port)
	if current != "" {
		s += "a=des:qos " + strength + " local sendrecv\r\na=curr:qos local " + current + "\r\na=des:qos optional remote sendrecv\r\na=curr:qos remote none\r\n"
	}
	return s
}

func (r *annRig) send(m *sip.Message, d transport.Dest, to chan *sip.Message) {
	r.t.Helper()
	_, err := r.layer.Send(m, d, confTimers, txn.Callbacks{Response: func(x *sip.Message) { to <- x }, Failed: func(error) {}})
	if err != nil {
		r.t.Fatal(err)
	}
}

// call sends the caller's INVITE. header changes it: name, value, ...
func (r *annRig) call(body string, header ...string) {
	r.t.Helper()
	d := transport.Dest{Network: "udp", Addr: r.addr}
	m := &sip.Message{Method: "INVITE", RequestURI: "tel:+15550100009"}
	for _, h := range [][2]string{{"Via", r.layer.Via(d, sip.NewBranch()).String()}, {"Max-Forwards", "70"},
		{"Route", "<sip:" + r.addr.String() + ";module=announcements;lr>, <sip:" + r.far.String() + ";lr;orig;odi=XYZ>"},
		{"Record-Route", "<sip:scscf.example;lr>, <sip:pcscf.example;lr>"},
		{"From", "<" + creatorURI + ">;tag=caller"}, {"To", "<tel:+15550100009>"}, {"Call-ID", sip.NewTag()}, {"CSeq", "7 INVITE"},
		{"Contact", "<sip:phone@" + r.far.String() + ">"}, {"P-Served-User", "<" + creatorURI + ">;sescase=orig;regstate=reg"},
		{"P-Early-Media", "supported"}, {"P-Charging-Vector", `icid-value=abc;orig-ioi="Type 3ims.example.org"`},
		{"Supported", "100rel, path, precondition, replaces, timer"}, {"Content-Type", "application/sdp"}} {
		m.Set(h[0], h[1])
	}
	for i := 0; i < len(header); i += 2 {
		if m.Del(header[i]); header[i+1] != "" {
			m.Set(header[i], header[i+1])
		}
	}
	m.Body = []byte(body)
	r.inv, r.seq = m, 7
	r.send(m, d, r.res)
}

// next is the next response to the INVITE other than 100; repeated 183s are
// skipped.
func (r *annRig) next(code int) *sip.Message {
	r.t.Helper()
	for {
		m := within(r.t, strconv.Itoa(code), r.res)
		if m.StatusCode == 100 || m.StatusCode == 183 && code != 183 {
			continue
		}
		if m.StatusCode != code {
			r.t.Fatalf("%d, want %d", m.StatusCode, code)
		}
		return m
	}
}

// in sends a request in the early dialog of the 183 and returns the answer.
func (r *annRig) in(p *sip.Message, method, body string, header ...string) *sip.Message {
	r.t.Helper()
	d := transport.Dest{Network: "udp", Addr: r.addr}
	c, err := sip.ParseNameAddr(p.Get("Contact"))
	if err != nil {
		r.t.Fatal(err)
	}
	r.seq++
	m := &sip.Message{Method: method, RequestURI: c.URI, Body: []byte(body)}
	for _, h := range [][2]string{{"Via", r.layer.Via(d, sip.NewBranch()).String()}, {"Max-Forwards", "70"}, {"From", p.Get("From")}, {"To", p.Get("To")},
		{"Call-ID", p.Get("Call-ID")}, {"CSeq", fmt.Sprint(r.seq, " ", method)}} {
		m.Set(h[0], h[1])
	}
	if body != "" {
		m.Set("Content-Type", "application/sdp")
	}
	for i := 0; i < len(header); i += 2 {
		m.Set(header[i], header[i+1])
	}
	got := make(chan *sip.Message, 10)
	r.send(m, d, got)
	return within(r.t, "answer to "+method, got)
}

func (r *annRig) prack(p *sip.Message, body string) *sip.Message {
	return r.in(p, "PRACK", body, "RAck", p.Get("RSeq")+" "+p.Get("CSeq"))
}

func (r *annRig) quiet(d time.Duration) {
	r.t.Helper()
	select {
	case <-r.audio:
		r.t.Error("audio too early")
	case <-time.After(d):
	}
}

func (r *annRig) idle() {
	r.t.Helper()
	soon(r.t, "idle", func() bool { return r.svc.Active() == 0 })
}

func status(t *testing.T, m *sip.Message, code int) {
	t.Helper()
	if m.StatusCode != code {
		t.Fatalf("%s %d, want %d", m.Get("CSeq"), m.StatusCode, code)
	}
}

// The iPhone's way: preconditions, optional, not reserved yet.
func TestAnnouncement(t *testing.T) {
	r := newAnnRig(t, nil)
	r.called = refuse(404)
	r.call(r.offer("none", "optional"))
	p := r.next(183)
	list, _ := p.List("Require")
	rr, _ := p.List("Record-Route")
	if strings.Join(list, ",") != "100rel,precondition" || p.Get("P-Early-Media") != "sendonly" || p.Get("Contact") != "<sip:"+r.addr.String()+">" ||
		len(rr) != 2 || rr[0] != "<sip:scscf.example;lr>" || p.Get("P-Charging-Vector") != `icid-value=abc;orig-ioi="Type 3ims.example.org";term-ioi="Type 3ims.example.net"` {
		t.Errorf("%s", p.Bytes())
	}
	for _, w := range []string{" RTP/AVP 9 100\r\n", "a=curr:qos local sendrecv\r\n", "a=curr:qos remote none\r\n", "a=conf:qos remote sendrecv\r\n"} {
		if !strings.Contains(string(p.Body), w) {
			t.Errorf("no %q in %s", w, p.Body)
		}
	}
	r.next(183) // again: no PRACK yet (RFC 3262 §3)
	status(t, r.in(p, "PRACK", "", "RAck", "1 7 INVITE"), 481)
	status(t, r.prack(p, ""), 200)
	r.quiet(100 * time.Millisecond) // RFC 3312 §6: no RTP before the reservation
	u := r.in(p, "UPDATE", r.offer("sendrecv", "optional"))
	status(t, u, 200)
	if b := string(u.Body); !strings.Contains(b, "a=curr:qos remote sendrecv\r\n") || strings.Contains(b, "a=conf") || u.Get("Require") != "precondition" || u.Get("Contact") == "" {
		t.Errorf("%s", u.Bytes())
	}
	within(t, "audio", r.audio)
	f := r.next(404)
	if f.Get("Reason") != "Q.850;cause=1" {
		t.Errorf("Reason %q", f.Get("Reason"))
	}
	r.idle()
	c := &r.svc.Counters
	if n := len(r.audio) + 1; n < 9 || c.Played.Load() != 1 || c.ByName["bad-number"].Load() != 1 {
		t.Errorf("%d packets, played %d", n, c.Played.Load())
	}
	status(t, r.in(p, "UPDATE", ""), 481) // over
}

// A phone without preconditions; the cause in Reason decides, and stays.
func TestAnnouncementPlain(t *testing.T) {
	r := newAnnRig(t, nil)
	r.called = refuse(480, "Reason", `Q.850;cause=1;text="Unallocated (unassigned) number"`)
	r.call(r.offer("", ""), "Supported", "100rel, timer")
	p := r.next(183)
	if p.Get("Require") != "100rel" || strings.Contains(string(p.Body), "qos") {
		t.Errorf("%s", p.Bytes())
	}
	status(t, r.prack(p, ""), 200)
	if f := r.next(480); f.Get("Reason") != `Q.850;cause=1;text="Unallocated (unassigned) number"` {
		t.Errorf("Reason %q", f.Get("Reason"))
	}
	if r.svc.Counters.ByName["bad-number"].Load() != 1 {
		t.Error("wrong message")
	}
}

// The caller hangs up while it listens.
func TestAnnouncementCancel(t *testing.T) {
	r := newAnnRig(t, func(s *announce.Settings) { s.Messages[1].Times = 10 })
	r.call(r.offer("sendrecv", "mandatory"))
	status(t, r.prack(r.next(183), ""), 200)
	within(t, "audio", r.audio)
	c := txn.CancelFor(r.inv)
	got := make(chan *sip.Message, 5)
	r.send(c, transport.Dest{Network: "udp", Addr: r.addr}, got)
	status(t, within(t, "200", got), 200)
	r.next(487)
	r.idle()
	if r.svc.Counters.Stopped.Load() != 1 || r.svc.Counters.Played.Load() != 0 {
		t.Error("counted wrong")
	}
}

// Ways to end other than the message's own end. Each gives the error.
func TestAnnouncementEnds(t *testing.T) {
	long := func(s *announce.Settings) { s.Messages[1].Times = 10; s.SetupTime = 300 * time.Millisecond }
	t.Run("no PRACK", func(t *testing.T) {
		r := newAnnRig(t, long)
		r.call(r.offer("", ""))
		r.next(183)
		if f := r.next(480); f.Get("Reason") != "Q.850;cause=20" {
			t.Error(f.Get("Reason"))
		}
		if r.idle(); r.svc.Counters.NotReady.Load() != 1 {
			t.Error("not counted")
		}
	})
	t.Run("mandatory and not reserved", func(t *testing.T) {
		r := newAnnRig(t, long)
		r.call(r.offer("none", "mandatory"))
		status(t, r.prack(r.next(183), ""), 200)
		r.next(480)
		if len(r.audio) != 0 {
			t.Error("audio")
		}
	})
	t.Run("optional and not reserved", func(t *testing.T) {
		r := newAnnRig(t, func(s *announce.Settings) { s.SetupTime = 300 * time.Millisecond })
		r.call(r.offer("none", "optional"))
		status(t, r.prack(r.next(183), ""), 200)
		within(t, "audio", r.audio)
		r.next(480)
	})
	t.Run("BYE", func(t *testing.T) {
		r := newAnnRig(t, long)
		r.call(r.offer("", ""))
		p := r.next(183)
		status(t, r.prack(p, ""), 200)
		status(t, r.in(p, "INFO", ""), 405)
		status(t, r.in(p, "UPDATE", "v=0\r\nm=audio 4000 RTP/AVP 104\r\n"), 488)
		status(t, r.in(p, "BYE", ""), 200)
		r.next(480)
	})
	t.Run("max_time", func(t *testing.T) {
		r := newAnnRig(t, func(s *announce.Settings) { s.Messages[1].Times = 100; s.MaxTime = 300 * time.Millisecond })
		r.call(r.offer("", ""))
		status(t, r.prack(r.next(183), ""), 200)
		r.next(480)
		if n := len(r.audio); n < 5 || n > 20 {
			t.Errorf("%d packets", n)
		}
	})
	t.Run("the TAS stops", func(t *testing.T) {
		r := newAnnRig(t, long)
		r.call(r.offer("", ""))
		status(t, r.prack(r.next(183), ""), 200)
		r.front.Close(context.Background())
		r.next(480)
	})
}

// When there is no message the caller gets the error at once.
func TestNoAnnouncement(t *testing.T) {
	ring := func(code int, header ...string) func(*txn.Server) {
		return func(tx *txn.Server) {
			refuse(code, header...)(tx)
			time.Sleep(20 * time.Millisecond)
			refuse(480)(tx)
		}
	}
	for _, c := range []struct {
		name    string
		called  func(*txn.Server)
		header  []string
		body    string
		code    int
		skipped uint64
	}{
		{"no message for it", refuse(486), nil, "x", 486, 0},
		{"no message for the cause", refuse(480, "Reason", "Q.850;cause=19"), nil, "x", 480, 0},
		{"it rang", ring(180), nil, "x", 480, 0},
		{"early media of the other side", ring(183, "P-Early-Media", "sendonly;gated"), nil, "x", 480, 1},
		{"no 100rel", refuse(480), []string{"Supported", "timer"}, "x", 480, 1},
		{"no codec", refuse(480), nil, "v=0\r\nc=IN IP4 127.0.0.1\r\nm=audio 4000 RTP/AVP 104\r\na=rtpmap:104 AMR-WB/16000\r\n", 480, 1},
		{"called side", refuse(480), []string{"P-Served-User", "<" + creatorURI + ">;sescase=term;regstate=reg"}, "x", 480, 0},
		{"forwarded", refuse(480), []string{"P-Served-User", "<" + creatorURI + ">;orig-cdiv"}, "x", 480, 0},
		{"callback", refuse(480), []string{"Priority", "psap-callback"}, "x", 480, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newAnnRig(t, nil)
			r.called = c.called
			if c.body == "x" {
				c.body = r.offer("none", "optional")
			}
			r.call(c.body, c.header...)
			for m := within(t, "answer", r.res); ; m = within(t, "answer", r.res) {
				if strings.Contains(m.Get("To"), "tag=ann-") {
					t.Fatalf("%s", m.Bytes())
				}
				if m.StatusCode >= 200 {
					status(t, m, c.code)
					break
				}
			}
			if n := r.svc.Counters.Skipped.Load(); n != c.skipped {
				t.Errorf("skipped %d", n)
			}
			if r.idle(); r.out[0] != "<sip:"+r.far.String()+";lr;orig;odi=XYZ>" {
				t.Error(r.out)
			}
		})
	}
}

// More callers than ports: the rest gets the error at once, and the ports come back.
func TestAnnouncementPorts(t *testing.T) {
	r := newAnnRig(t, func(s *announce.Settings) { s.Media.PortMin, s.Media.PortMax = 43998, 43999 })
	r.call(r.offer("", ""))
	p := r.next(183)
	first := r.res
	r.res = make(chan *sip.Message, 50)
	r.call(r.offer("", ""))
	r.next(480)
	if r.svc.Counters.NoMedia.Load() != 1 {
		t.Error("not counted")
	}
	r.res, r.seq = first, 7
	status(t, r.prack(p, ""), 200)
	r.next(480)
	r.idle()
	r.call(r.offer("", ""))
	r.next(183)
}

// A failure the TAS caused itself is told from a user who declines (603 both);
// the note never reaches the phone.
func TestAnnouncementMark(t *testing.T) {
	add := func(s *announce.Settings) {
		m := s.Messages[1]
		m.Name, m.Codes, m.Causes, m.When = "barred", nil, nil, announce.OutgoingBarred
		s.Messages = append(s.Messages, m)
	}
	agent := testSettings(t, testRules)
	marked := func(code int, when string) func(*txn.Server) {
		return refuse(code, "Warning", `399 other "text"`, "Warning", "399 "+agent.warnAgent()+` "`+when+`"`)
	}
	r := newAnnRig(t, add)
	r.called = marked(603, "outgoing-barred")
	r.call(r.offer("", ""))
	status(t, r.prack(r.next(183), ""), 200)
	if f := r.next(603); f.Get("Warning") != `399 other "text"` || f.Get("Reason") != "Q.850;cause=21" {
		t.Errorf("%s", f.Bytes())
	}
	if r.svc.Counters.ByName["barred"].Load() != 1 {
		t.Error("not played")
	}
	for _, c := range []func(*txn.Server){refuse(603), marked(603, "no-credit")} {
		r = newAnnRig(t, add)
		r.called = c
		r.call(r.offer("", ""))
		m := within(t, "answer", r.res)
		for m.StatusCode == 100 {
			m = within(t, "answer", r.res)
		}
		status(t, m, 603)
		if strings.Contains(m.Get("Warning"), "credit") {
			t.Error(m.Get("Warning"))
		}
	}
}

// The recordings that come with the TAS (sounds/) fit the messages of the example
// configuration; only no-credit has none.
func TestAnnouncementSounds(t *testing.T) {
	b, err := os.ReadFile("../../config/tas.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	head, rest, ok := strings.Cut(string(b), "\nannouncements:\n")
	part, tail, _ := strings.Cut(rest, "\n# Diameter, for Sh")
	if !ok || strings.Count(part, "enabled: false") != 4 {
		t.Fatal("the example is not as this test knows it")
	}
	part = strings.ReplaceAll(part, "enabled: false", "enabled: true")
	part = strings.Replace(part, "/etc/vectorcore/announcements", "../../sounds/en-us-callie/announcements", 1)
	part = strings.Replace(part, "no-credit.wav", "not-available.wav", 1)
	var c Config
	if err := config.Parse([]byte(head+"\nannouncements:\n"+part+"\n# Diameter, for Sh"+tail), &c); err != nil {
		t.Error(err)
	}
}

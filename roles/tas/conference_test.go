package tas

import (
	"context"
	"encoding/binary"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/ua"
	"vectorcore-tas/roles/tas/conference"
	"vectorcore-tas/roles/tas/store"
)

// These tests run the whole TAS on loopback sockets, against one host that
// plays the S-CSCF and every phone behind it.

const (
	creatorURI = "sip:+15550100001@" + home
	factoryURI = "sip:mmtel@conf-factory." + home
)

var confTimers = txn.Timers{T1: 50 * time.Millisecond, T2: 200 * time.Millisecond, T4: 200 * time.Millisecond, D: 32 * time.Second}

type confRig struct {
	t     *testing.T
	tas   *TAS
	front *Front
	addr  netip.AddrPort // the TAS
	net   netip.AddrPort // the S-CSCF and the phones
	agent *ua.Agent
	layer *txn.Layer
	loop  *ua.Loop

	mu     sync.Mutex
	in     []*sip.Message // requests from the TAS
	answer func(user string) *phone
}

func (r *confRig) saw(m *sip.Message) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.in = append(r.in, m)
}

func (r *confRig) got(method string) (out []*sip.Message) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.in {
		if m.Method == method {
			out = append(out, m)
		}
	}
	return out
}

// Request implements txn.Core for the phones' side.
func (r *confRig) Request(tx *txn.Server) {
	r.saw(tx.Req)
	if tx.Req.Method == "NOTIFY" {
		tx.Reply(200)
		return
	}
	if r.agent.Request(tx) {
		return
	}
	if tx.Req.Method != "INVITE" {
		tx.Reply(481)
		return
	}
	u, _ := sip.ParseURI(tx.Req.RequestURI)
	r.mu.Lock()
	p := r.answer(u.User)
	r.mu.Unlock()
	switch {
	case p == nil:
		tx.Reply(486)
	case p.silent: // rings
		tx.Reply(180)
	default:
		r.loop.Post(func() {
			p.s, _ = r.agent.Answer(r.loop, tx, ua.Identity{Contact: "<sip:" + u.User + "@" + r.net.String() + ">"}, p)
		})
	}
}

func (r *confRig) ACK(_ transport.Source, m *sip.Message) { r.agent.ACK(m) }

func listen(t *testing.T) *transport.Server {
	t.Helper()
	s, err := transport.Listen(netip.MustParseAddrPort("127.0.0.1:0"), transport.Limits{MaxMessageBytes: 65535, MaxTCPConnections: 10,
		TCPIdleTimeout: time.Minute, TCPWriteTimeout: time.Second, TCPConnectTimeout: time.Second, TCPQueue: 100}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		s.Close(ctx)
	})
	return s
}

func newConfRig(t *testing.T, change func(*conference.Settings)) *confRig {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	srv, far := listen(t), listen(t)
	r := &confRig{t: t, addr: srv.Addr(), net: far.Addr(), loop: ua.NewLoop()}
	t.Cleanup(r.loop.Stop)
	r.answer = func(user string) *phone { return newPhone(r, user) }

	set := testSettings(t, testRules)
	set.Addr, set.Timers = r.addr, confTimers
	set.Trusted = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	set.MMTel = testMMTel()
	set.MMTel.Barring = BarringSettings{AuthorizedWhenAbsent: true, Emergency: testEmergency, Home: testHome}
	c := conference.Settings{Factory: sip.URI{Scheme: "sip", User: "mmtel", HasUser: true, Host: "conf-factory." + home}, Addr: r.addr,
		Media: mixer.Config{Address: r.addr.Addr(), PortMin: 41000, PortMax: 41999, JitterDelay: 40 * time.Millisecond,
			JitterMax: 200 * time.Millisecond, RTPTimeout: time.Second},
		MaxParties: 6, EndWithCreator: true, SessionExpires: 1800 * time.Second, RingTime: 5 * time.Second}
	if change != nil {
		change(&c)
	}
	set.MMTel.Conference = &c
	r.tas = New(set, noDNS{}, log)
	r.tas.UseStore(store.New(store.NewMemoryHSS(), true, log))
	p, err := proxy.New(proxy.Config{TimerC: 181 * time.Second, Schemes: schemes}, r.tas, log)
	if err != nil {
		t.Fatal(err)
	}
	r.front = r.tas.Front(p)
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
	r.tas.Attach(l, srv)
	r.front.StartCalls(l, srv)
	if err := r.front.StartConferences(l, srv); err != nil {
		t.Fatal(err)
	}
	r.layer = layer(far, r)
	if r.agent, err = ua.New(ua.Config{Timers: confTimers, SessionExpires: 1800 * time.Second,
		Resolve: func(sip.URI) ([]transport.Dest, error) { return []transport.Dest{{Network: "udp", Addr: r.addr}}, nil }},
		r.layer, far, log); err != nil {
		t.Fatal(err)
	}
	srv.Start(l)
	far.Start(r.layer)
	return r
}

// phone is one user: a call, and an RTP socket that sends silence.
type phone struct {
	r      *confRig
	user   string
	rtp    *net.UDPConn
	silent bool // only rings
	mute   chan struct{}
	muted  sync.Once
	s      *ua.Session
	up     chan *sip.Message
	ended  chan string
	sdp    chan string // descriptions of the TAS
}

func newPhone(r *confRig, user string) *phone {
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		r.t.Fatal(err)
	}
	p := &phone{r: r, user: user, rtp: c, mute: make(chan struct{}), up: make(chan *sip.Message, 1), ended: make(chan string, 1), sdp: make(chan string, 10)}
	r.t.Cleanup(func() { p.stop(); c.Close() })
	return p
}

func (p *phone) stop() { p.muted.Do(func() { close(p.mute) }) }

// talk sends G.722 packets to the port in the description.
func (p *phone) talk(sdp string) {
	p.sdp <- sdp
	var port int
	for _, l := range strings.Split(sdp, "\r\n") {
		fmt.Sscanf(l, "m=audio %d ", &port)
	}
	go func() {
		b := make([]byte, 172)
		b[0], b[1] = 0x80, 9
		for n := uint16(0); ; n++ {
			binary.BigEndian.PutUint16(b[2:], n)
			binary.BigEndian.PutUint32(b[4:], uint32(n)*160)
			p.rtp.WriteToUDP(b, &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port})
			select {
			case <-p.mute:
				return
			case <-time.After(20 * time.Millisecond):
			}
		}
	}()
}

func (p *phone) describe(dir string) []byte {
	return fmt.Appendf(nil, "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n"+
		"m=audio %d RTP/AVP 104 100 8 0 9\r\na=rtpmap:104 AMR-WB/16000\r\na=rtpmap:100 telephone-event/8000\r\na=%s\r\n",
		p.rtp.LocalAddr().(*net.UDPAddr).Port, dir)
}

func (p *phone) Offer(_ *ua.Session, b []byte) []byte {
	p.talk(string(b))
	return p.describe("sendrecv")
}
func (p *phone) MakeOffer(*ua.Session) []byte        { return p.describe("sendrecv") }
func (p *phone) Answer(_ *ua.Session, b []byte) bool { p.talk(string(b)); return true }
func (p *phone) Progress(*ua.Session, *sip.Message)  {}
func (p *phone) Established(_ *ua.Session, m *sip.Message) {
	p.up <- m
}
func (p *phone) Refer(x *ua.Referral)                 { x.Reject(603) }
func (p *phone) Ended(_ *ua.Session, _ int, w string) { p.stop(); p.ended <- w }

func within[T any](t *testing.T, what string, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(5 * time.Second):
		t.Fatal("no ", what)
		panic("")
	}
}

func soon(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("not: ", what)
}

// create calls the factory as the iPhone does (temp/tas-02.pcap, iOS 27.2.1:
// the same header fields and Route entries; numbers and hosts replaced).
func (r *confRig) create(extra ...sip.Header) *phone {
	r.t.Helper()
	p := newPhone(r, "+15550100001")
	header := append([]sip.Header{
		{Name: "Accept-Contact", Value: `*;+g.3gpp.icsi-ref="urn%3Aurn-7%3A3gpp-service.ims.icsi.mmtel"`},
		{Name: "P-Early-Media", Value: "supported"},
		{Name: "P-Asserted-Identity", Value: "<" + creatorURI + ">"},
		{Name: "P-Asserted-Identity", Value: "<tel:+15550100001>"},
		{Name: "P-Charging-Vector", Value: `icid-value=abc;orig-ioi="Type 3ims.example.org"`},
		{Name: "P-Served-User", Value: "<" + creatorURI + ">;sescase=orig;regstate=reg"}}, extra...)
	r.loop.Post(func() {
		p.s = r.agent.Call(r.loop, ua.Call{Target: factoryURI, From: "<" + creatorURI + ">", To: "<" + factoryURI + ">",
			Route:  []string{"<sip:" + r.addr.String() + ";module=mmtel;lr>", "<sip:" + r.net.String() + ";lr;orig;odi=XYZ>"},
			Header: header, SDP: p.describe("sendrecv")}, ua.Identity{Contact: "<sip:phone@" + r.net.String() + ">"}, p)
	})
	return p
}

// request sends a request of the creator, in the dialog of ok or, with ok nil,
// to a URI outside it. It returns the final response.
func (r *confRig) request(method, target string, ok *sip.Message, cseq int, header ...string) *sip.Message {
	r.t.Helper()
	m := &sip.Message{Method: method, RequestURI: target}
	from, to, id := "<"+creatorURI+">;tag="+sip.NewTag(), "<"+target+">", sip.NewTag()
	if ok != nil {
		from, to, id = ok.Get("From"), ok.Get("To"), ok.Get("Call-ID")
	}
	d := transport.Dest{Network: "udp", Addr: r.addr}
	for _, h := range [][2]string{{"Via", r.layer.Via(d, sip.NewBranch()).String()}, {"Max-Forwards", "70"}, {"From", from}, {"To", to},
		{"Call-ID", id}, {"CSeq", fmt.Sprint(cseq, " ", method)}, {"Contact", "<sip:phone@" + r.net.String() + ">"},
		{"P-Asserted-Identity", "<" + creatorURI + ">"}} {
		m.Set(h[0], h[1])
	}
	for i := 0; i < len(header); i += 2 {
		m.Set(header[i], header[i+1])
	}
	got := make(chan *sip.Message, 10)
	_, err := r.layer.Send(m, d, confTimers, txn.Callbacks{Response: func(x *sip.Message) {
		if x.StatusCode >= 200 {
			got <- x
		}
	}, Failed: func(error) { got <- nil }})
	if err != nil {
		r.t.Fatal(err)
	}
	x := within(r.t, "response to "+method, got)
	if x == nil {
		r.t.Fatal(method, " failed")
	}
	return x
}

func confURI(t *testing.T, ok *sip.Message) string {
	t.Helper()
	n, err := sip.ParseNameAddr(ok.Get("Contact"))
	if _, focus := n.Params.Get("isfocus"); err != nil || !focus {
		t.Fatalf("Contact %q", ok.Get("Contact"))
	}
	return n.URI
}

func TestConferenceCreate(t *testing.T) {
	r := newConfRig(t, nil)
	p := r.create()
	ok := within(t, "200", p.up)
	uri := confURI(t, ok)
	if !strings.HasPrefix(uri, "sip:conf-") || !strings.HasSuffix(uri, "@"+r.addr.String()) {
		t.Error(uri)
	}
	// TS 24.229 §5.7.2.
	if v := ok.Get("P-Charging-Vector"); v != `icid-value=abc;orig-ioi="Type 3ims.example.org";term-ioi="Type 3ims.example.net"` {
		t.Error(v)
	}
	sdp := within(t, "SDP", p.sdp)
	if !strings.Contains(sdp, " RTP/AVP 9 100\r\n") || !strings.Contains(sdp, "b=AS:80\r\n") || !strings.Contains(sdp, "a=sendrecv") {
		t.Error(sdp)
	}
	soon(t, "one conference with audio", func() bool {
		l := r.front.Conferences().List()
		return len(l) == 1 && len(l[0].Parties) == 1 && l[0].Parties[0].Status == "connected" && l[0].Parties[0].Audio.Received > 5
	})
	// Hold keeps it, though no audio comes for longer than the RTP timeout.
	p.stop()
	b := p.describe("sendonly")
	m := r.reinvite(uri, ok, 2, b)
	if m.StatusCode != 200 || !strings.Contains(string(m.Body), "a=recvonly") {
		t.Error(m.StatusCode, string(m.Body))
	}
	time.Sleep(1500 * time.Millisecond)
	if l := r.front.Conferences().List(); len(l) != 1 || l[0].Parties[0].Status != "on-hold" {
		t.Error(l)
	}
	r.loop.Post(func() { p.s.End("bye") })
	soon(t, "over", func() bool { return r.front.Conferences().Active() == 0 && r.front.agent.Dialogs() == 0 })
}

// reinvite sends an INVITE in the creator's dialog, and its ACK.
func (r *confRig) reinvite(uri string, ok *sip.Message, cseq int, sdp []byte) *sip.Message {
	r.t.Helper()
	d := transport.Dest{Network: "udp", Addr: r.addr}
	m := &sip.Message{Method: "INVITE", RequestURI: uri, Body: sdp}
	for _, h := range [][2]string{{"Via", r.layer.Via(d, sip.NewBranch()).String()}, {"Max-Forwards", "70"}, {"From", ok.Get("From")},
		{"To", ok.Get("To")}, {"Call-ID", ok.Get("Call-ID")}, {"CSeq", fmt.Sprint(cseq, " INVITE")},
		{"Contact", "<sip:phone@" + r.net.String() + ">"}, {"Content-Type", "application/sdp"}} {
		m.Set(h[0], h[1])
	}
	got := make(chan *sip.Message, 10)
	if _, err := r.layer.Send(m, d, confTimers, txn.Callbacks{Response: func(x *sip.Message) {
		if x.StatusCode >= 200 {
			got <- x
		}
	}, Failed: func(error) {}}); err != nil {
		r.t.Fatal(err)
	}
	x := within(r.t, "answer to re-INVITE", got)
	ack := m.Clone()
	ack.Method, ack.Body = "ACK", nil
	ack.Del("Content-Type")
	ack.Set("CSeq", fmt.Sprint(cseq, " ACK"))
	ack.Set("Via", r.layer.Via(d, sip.NewBranch()).String())
	c, err := net.Dial("udp", r.addr.String())
	if err != nil {
		r.t.Fatal(err)
	}
	defer c.Close()
	c.Write(ack.Bytes())
	return x
}

func TestConferenceMerge(t *testing.T) {
	r := newConfRig(t, nil)
	phones := map[string]*phone{}
	r.answer = func(user string) *phone { p := newPhone(r, user); phones[user] = p; return p }
	of := func(user string) *phone { r.mu.Lock(); defer r.mu.Unlock(); return phones[user] }
	p := r.create()
	ok := within(t, "200", p.up)
	uri := confURI(t, ok)

	// IR.92 §2.3.3 — the subscription is outside the dialog.
	if x := r.request("SUBSCRIBE", uri, nil, 1, "Event", "conference", "Expires", "600"); x.StatusCode != 200 {
		t.Fatal(x.StatusCode)
	}
	// Two, when the ACK came after the SUBSCRIBE: the creator was still joining.
	soon(t, "first NOTIFY", func() bool { return len(r.got("NOTIFY")) >= 1 })
	b := "sip:+15550100002@" + home
	if x := r.request("REFER", uri, ok, 2, "Refer-To", "<"+b+"?Replaces=call1%3Bto-tag%3Dx%3Bfrom-tag%3Dy>",
		"P-Asserted-Identity", "<"+creatorURI+">"); x.StatusCode != 202 {
		t.Fatal(x.StatusCode)
	}
	soon(t, "INVITE", func() bool { return len(r.got("INVITE")) == 1 })
	inv := r.got("INVITE")[0]
	for h, want := range map[string]string{
		"Route":               "<sip:" + r.net.String() + ";lr;orig>",
		"P-Asserted-Identity": "<" + uri + ">",
		"P-Served-User":       "<" + creatorURI + ">",
		"Contact":             "<" + uri + ">;isfocus",
		"Replaces":            "call1;to-tag=x;from-tag=y",
		"Referred-By":         "<" + creatorURI + ">",
		"Accept-Contact":      `*;+g.3gpp.icsi-ref="urn%3Aurn-7%3A3gpp-service.ims.icsi.mmtel"`,
	} {
		if inv.Get(h) != want {
			t.Errorf("%s: %q", h, inv.Get(h))
		}
	}
	if inv.RequestURI != b || !strings.HasPrefix(inv.Get("From"), "<"+creatorURI+">;tag=") ||
		!strings.HasSuffix(inv.Get("P-Charging-Vector"), `;orig-ioi="Type 3ims.example.net"`) || !strings.Contains(string(inv.Body), " RTP/AVP 9 0 8 101\r\n") {
		t.Errorf("%s", inv.Bytes())
	}
	soon(t, "both in, and heard", func() bool {
		l := r.front.Conferences().List()
		return len(l) == 1 && len(l[0].Parties) == 2 && l[0].Parties[1].Status == "connected" && l[0].Parties[1].Audio.Received > 5
	})
	// The REFER's outcome, and the conference state.
	last := func(event string) string {
		out := ""
		for _, m := range r.got("NOTIFY") {
			if strings.HasPrefix(m.Get("Event"), event) {
				out = m.Get("Subscription-State") + "\n" + string(m.Body)
			}
		}
		return out
	}
	soon(t, "sipfrag 200", func() bool {
		return strings.HasPrefix(last("refer"), "terminated;reason=noresource\nSIP/2.0 200 OK")
	})
	soon(t, "state", func() bool {
		v := last("conference")
		return strings.Contains(v, `<user entity="`+b+`" state="full"><display-text>`+b+`</display-text><endpoint entity="`+b+`"><status>connected</status>`) &&
			strings.Contains(v, "<maximum-user-count>6</maximum-user-count>")
	})
	// Remove (TS 24.147 §5.3.2.6.2.2), here by the number.
	if x := r.request("REFER", uri, ok, 3, "Refer-To", "<sip:+15550100002@"+home+";user=phone;method=BYE>"); x.StatusCode != 202 {
		t.Fatal(x.StatusCode)
	}
	within(t, "BYE to the party", of("+15550100002").ended)
	soon(t, "disconnected", func() bool { return strings.Contains(last("conference"), "<status>disconnected</status>") })
	// Another; then the creator leaves, and everybody goes.
	if x := r.request("REFER", uri, ok, 4, "Refer-To", "<sip:+15550100003@"+home+">"); x.StatusCode != 202 {
		t.Fatal(x.StatusCode)
	}
	soon(t, "the third", func() bool { q := of("+15550100003"); return q != nil && len(q.up) == 1 })
	r.loop.Post(func() { p.s.End("bye") })
	within(t, "BYE to the third", of("+15550100003").ended)
	soon(t, "over", func() bool { return r.front.Conferences().Active() == 0 && r.front.agent.Dialogs() == 0 })
	soon(t, "subscription over", func() bool { return strings.HasPrefix(last("conference"), "terminated;reason=noresource") })
}

func TestConferenceRefusals(t *testing.T) {
	r := newConfRig(t, func(c *conference.Settings) { c.MaxParties = 3 })
	r.answer = func(user string) *phone {
		if user == "busy" {
			return nil
		}
		return newPhone(r, user)
	}
	// Without the user's S-CSCF, or without an identity.
	if x := r.request("INVITE", factoryURI, nil, 1); x.StatusCode != 403 {
		t.Error(x.StatusCode)
	}
	if x := r.request("SUBSCRIBE", "sip:conf-none@"+r.addr.String(), nil, 1, "Event", "conference"); x.StatusCode != 404 {
		t.Error(x.StatusCode)
	}
	p := r.create()
	ok := within(t, "200", p.up)
	uri := confURI(t, ok)
	for i, c := range []struct {
		method string
		inside bool
		want   int
		header []string
	}{
		{"INVITE", false, 403, nil},
		{"SUBSCRIBE", false, 403, []string{"Event", "conference", "P-Asserted-Identity", "<sip:stranger@example.net>"}},
		{"SUBSCRIBE", false, 489, []string{"Event", "presence"}},
		{"REFER", false, 403, []string{"Refer-To", "<sip:x@example.net>", "P-Asserted-Identity", "<sip:stranger@example.net>"}},
		{"REFER", true, 400, []string{"Refer-To", "<sip:x@example.net>, <sip:y@example.net>"}},
		{"REFER", true, 603, []string{"Refer-To", "<sip:x@example.net;method=MESSAGE>"}},
		{"REFER", true, 404, []string{"Refer-To", "<sip:x@example.net;method=BYE>"}},
		{"MESSAGE", false, 405, nil},
		{"REFER", true, 202, []string{"Refer-To", "<sip:busy@example.net>"}},
	} {
		var in *sip.Message
		if c.inside {
			in = ok
		}
		if x := r.request(c.method, uri, in, i+2, c.header...); x.StatusCode != c.want {
			t.Errorf("%d: %s: %d", i, c.method, x.StatusCode)
		}
	}
	soon(t, "the busy party is reported", func() bool {
		for _, m := range r.got("NOTIFY") {
			if strings.HasPrefix(string(m.Body), "SIP/2.0 486 ") {
				return true
			}
		}
		return false
	})
	// Two more fill it.
	for i, want := range []int{202, 202, 486} {
		if x := r.request("REFER", uri, ok, 20+i, "Refer-To", fmt.Sprintf("<sip:p%d@example.net>", i)); x.StatusCode != want {
			t.Errorf("REFER %d: %d", i, x.StatusCode)
		}
	}
	// Shutdown ends it.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	r.front.Close(ctx)
	if d := time.Since(start); d > 2*time.Second {
		t.Error("shutdown took ", d)
	}
	within(t, "BYE", p.ended)
	p = r.create()
	if why := within(t, "refusal", p.ended); why != "refused" {
		t.Error(why)
	}
}

// A party whose audio stops leaves; the conference goes on without its creator
// when the operator wants that, until the last party leaves.
func TestConferenceLostParty(t *testing.T) {
	r := newConfRig(t, func(c *conference.Settings) { c.EndWithCreator = false })
	q := make(chan *phone, 2)
	r.answer = func(user string) *phone { p := newPhone(r, user); q <- p; return p }
	p := r.create(sip.Header{Name: "Privacy", Value: "id"})
	ok := within(t, "200", p.up)
	uri := confURI(t, ok)
	r.request("REFER", uri, ok, 2, "Refer-To", "<sip:two@example.net>")
	two := within(t, "party", q)
	within(t, "ACK", two.up)
	// TS 24.229 §5.7.3 — with privacy, no number in From.
	if v := r.got("INVITE")[0]; !strings.HasPrefix(v.Get("From"), `"Anonymous" <sip:anonymous@anonymous.invalid>;tag=`) || v.Get("Privacy") != "id" {
		t.Errorf("%s", v.Bytes())
	}
	p.stop()
	within(t, "BYE to the silent creator", p.ended)
	time.Sleep(100 * time.Millisecond)
	if l := r.front.Conferences().List(); len(l) != 1 || len(l[0].Parties) != 1 {
		t.Fatal(l)
	}
	r.loop.Post(func() { two.s.End("bye") })
	soon(t, "over", func() bool { return r.front.Conferences().Active() == 0 })
}

// A party that never answers is given up, and the creator is told; one that
// the creator's own barring bars is not called (TS 24.605 §4.6.9).
func TestConferenceNotReached(t *testing.T) {
	r := newConfRig(t, func(c *conference.Settings) { c.RingTime = 300 * time.Millisecond })
	r.answer = func(user string) *phone { p := newPhone(r, user); p.silent = true; return p }
	doc := ocbDoc("", barRule("BOIC", "<international/>", "false"))
	if _, err := r.tas.Store().Put(context.Background(), creatorURI, []byte(doc), ""); err != nil {
		t.Fatal(err)
	}
	p := r.create()
	ok := within(t, "200", p.up)
	uri := confURI(t, ok)
	if x := r.request("REFER", uri, ok, 2, "Refer-To", "<tel:+442070000000>"); x.StatusCode != 603 {
		t.Error("barred: ", x.StatusCode)
	}
	if x := r.request("REFER", uri, ok, 3, "Refer-To", "<tel:+15550100002>"); x.StatusCode != 202 {
		t.Error(x.StatusCode)
	}
	soon(t, "CANCEL", func() bool { return len(r.got("CANCEL")) > 0 })
	soon(t, "408 reported", func() bool {
		for _, m := range r.got("NOTIFY") {
			if strings.HasPrefix(string(m.Body), "SIP/2.0 408 ") {
				return true
			}
		}
		return false
	})
	if r.got("CANCEL")[0].Get("P-Charging-Vector") != "" {
		t.Error("P-Charging-Vector in CANCEL")
	}
	if l := r.front.Conferences().List(); len(l) != 1 || len(l[0].Parties) != 1 {
		t.Error(l)
	}
	// The INVITE never got a final answer: closing waits for no more than that.
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
	defer cancel()
	r.front.Close(ctx)
	if ctx.Err() != nil {
		t.Error("the conference never finished")
	}
}

// Everything else still goes to the proxy.
func TestConferenceLeavesOthers(t *testing.T) {
	r := newConfRig(t, nil)
	if x := r.request("OPTIONS", "sip:"+r.addr.String(), nil, 1); x.StatusCode != 200 {
		t.Error(x.StatusCode)
	}
	for v, want := range map[string]bool{"<sip:tas;module=numbering;lr>": false, "<sip:tas;module=mmtel;lr>": true, "": true} {
		m := &sip.Message{Method: "INVITE"}
		if v != "" {
			m.Set("Route", v)
		}
		if forMMTel(m) != want {
			t.Error(v)
		}
	}
}

// The operator ends a conference by hand: everybody is hung up, and the second
// time there is nothing to end.
func TestConferenceEndByHand(t *testing.T) {
	r := newConfRig(t, nil)
	q := make(chan *phone, 2)
	r.answer = func(user string) *phone { p := newPhone(r, user); q <- p; return p }
	p := r.create()
	ok := within(t, "200", p.up)
	r.request("REFER", confURI(t, ok), ok, 2, "Refer-To", "<sip:two@example.net>")
	two := within(t, "party", q)
	within(t, "ACK", two.up)
	s := r.front.Conferences()
	var l []conference.Info
	soon(t, "two parties", func() bool { l = s.List(); return len(l) == 1 && len(l[0].Parties) == 2 })
	if s.End("conf-other", "test") {
		t.Error("ended one that is not there")
	}
	if !s.End(l[0].ID, "test") {
		t.Fatal("not ended")
	}
	if s.Active() != 0 || len(s.List()) != 0 {
		t.Error("still listed")
	}
	within(t, "BYE to the creator", p.ended)
	within(t, "BYE to the other party", two.ended)
	if s.End(l[0].ID, "test") {
		t.Error("ended twice")
	}
}

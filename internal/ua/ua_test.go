package ua

import (
	"context"
	"fmt"
	"log/slog"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
)

var testTimers = txn.Timers{T1: 25 * time.Millisecond, T2: 100 * time.Millisecond, T4: 100 * time.Millisecond, D: 32 * time.Second}

// node is one SIP host on the loopback address.
type node struct {
	t     *testing.T
	a     *Agent
	layer *txn.Layer
	srv   *transport.Server
	addr  netip.AddrPort

	mu   sync.Mutex
	log  []string // what arrived: methods and codes
	msgs []*sip.Message
	// outside gets requests that belong to no dialog.
	outside func(tx *txn.Server)
	// before, if set, may take a request away from the agent.
	before func(tx *txn.Server) bool
	onACK  func(m *sip.Message)
}

func (n *node) Request(tx *txn.Server) {
	n.saw(tx.Req)
	if n.before != nil && n.before(tx) || n.a.Request(tx) {
		return
	}
	if n.outside != nil {
		n.outside(tx)
		return
	}
	tx.Reply(481)
}

func (n *node) ACK(_ transport.Source, m *sip.Message) {
	n.saw(m)
	if n.onACK != nil {
		n.onACK(m)
	}
	n.a.ACK(m)
}

func (n *node) saw(m *sip.Message) {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.log = append(n.log, m.Method)
	n.msgs = append(n.msgs, m)
}

// ready makes what the test has set on the node visible to its goroutines,
// which take the lock first (saw).
func (n *node) ready() { n.mu.Lock(); n.mu.Unlock() }

// got returns the requests of a method that arrived.
func (n *node) got(method string) (out []*sip.Message) {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, m := range n.msgs {
		if m.Method == method {
			out = append(out, m)
		}
	}
	return out
}

func newNode(t *testing.T, change func(*Config)) *node {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	srv, err := transport.Listen(netip.MustParseAddrPort("127.0.0.1:0"), transport.Limits{MaxMessageBytes: 65535, MaxTCPConnections: 100,
		TCPIdleTimeout: time.Minute, TCPWriteTimeout: time.Second, TCPConnectTimeout: time.Second, TCPQueue: 100}, log)
	if err != nil {
		t.Fatal(err)
	}
	n := &node{t: t, srv: srv, addr: srv.Addr()}
	n.layer, err = txn.New(txn.Config{SentBy: n.addr, MaxTransactions: 1000,
		ServerTimers: func(transport.Source) txn.Timers { return testTimers }}, srv, n, log)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Timers: testTimers, SessionExpires: 1800 * time.Second,
		Resolve: func(u sip.URI) ([]transport.Dest, error) {
			a, err := netip.ParseAddr(u.Host)
			return []transport.Dest{{Network: "udp", Addr: netip.AddrPortFrom(a, uint16(u.Port))}}, err
		}}
	if change != nil {
		change(&cfg)
	}
	if n.a, err = New(cfg, n.layer, srv, log); err != nil {
		t.Fatal(err)
	}
	srv.Start(n.layer)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		srv.Close(ctx)
	})
	return n
}

func (n *node) uri(user string) string { return fmt.Sprintf("sip:%s@%s", user, n.addr) }
func (n *node) id(user string) Identity {
	return Identity{Contact: "<" + n.uri(user) + ">;isfocus"}
}

// events is a Handler that writes down what happens.
type events struct {
	t      *testing.T
	c      chan string
	answer string // to offers; "" refuses
	offer  string
	refuse bool // answers to our offer
	refer  func(*Referral)
	sub    func(m *sip.Message) (SubscriptionOptions, int)
}

func newEvents(t *testing.T) *events {
	return &events{t: t, c: make(chan string, 100), answer: "v=0 answer", offer: "v=0 offer"}
}

func (e *events) Offer(_ *Session, sdp []byte) []byte {
	e.c <- "offer " + string(sdp)
	if e.answer == "" {
		return nil
	}
	return []byte(e.answer)
}
func (e *events) MakeOffer(*Session) []byte { return []byte(e.offer) }
func (e *events) Answer(_ *Session, sdp []byte) bool {
	e.c <- "answer " + string(sdp)
	return !e.refuse
}
func (e *events) Progress(_ *Session, r *sip.Message) { e.c <- fmt.Sprint("progress ", r.StatusCode) }
func (e *events) Established(*Session, *sip.Message)  { e.c <- "up" }
func (e *events) Ended(_ *Session, code int, why string) {
	e.c <- strings.TrimSuffix(fmt.Sprintf("ended %s %d", why, code), " 0")
}
func (e *events) Refer(r *Referral) {
	if e.refer == nil {
		r.Reject(603)
		return
	}
	e.refer(r)
}
func (e *events) Subscribe(_ *Session, m *sip.Message) (SubscriptionOptions, int) {
	if e.sub == nil {
		return SubscriptionOptions{}, 489
	}
	return e.sub(m)
}

func (e *events) want(list ...string) {
	e.t.Helper()
	for _, w := range list {
		select {
		case got := <-e.c:
			if got != w {
				e.t.Fatalf("got %q, want %q", got, w)
			}
		case <-time.After(3 * time.Second):
			e.t.Fatalf("nothing came, want %q", w)
		}
	}
}

func (e *events) quiet(d time.Duration) {
	e.t.Helper()
	select {
	case got := <-e.c:
		e.t.Fatalf("unexpected %q", got)
	case <-time.After(d):
	}
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 300 {
		if ok() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("never: " + what)
}

func newLoop(t *testing.T) *Loop {
	l := NewLoop()
	t.Cleanup(l.Stop)
	return l
}

func do(l *Loop, f func()) {
	done := make(chan bool)
	l.Post(func() { f(); close(done) })
	<-done
}

// pair is a call from one node to another.
type pair struct {
	a, b   *node
	ea, eb *events
	la, lb *Loop
	sa, sb *Session
}

func (p *pair) dial(sdp string, header ...sip.Header) {
	p.a.ready()
	p.b.ready()
	do(p.la, func() {
		p.sa = p.a.a.Call(p.la, Call{Target: p.b.uri("bob"), From: "<sip:alice@example.net>", To: "<sip:bob@example.net>",
			SDP: []byte(sdp), Header: header}, p.a.id("alice"), p.ea)
	})
}

func newPair(t *testing.T) *pair {
	p := &pair{a: newNode(t, nil), b: newNode(t, nil), ea: newEvents(t), eb: newEvents(t), la: newLoop(t), lb: newLoop(t)}
	p.b.outside = func(tx *txn.Server) {
		if tx.Req.Method != "INVITE" {
			tx.Reply(481)
			return
		}
		p.lb.Post(func() { p.sb, _ = p.b.a.Answer(p.lb, tx, p.b.id("bob"), p.eb) })
	}
	return p
}

func (p *pair) up() {
	p.ea.t.Helper()
	p.dial("v=0 one")
	p.eb.want("offer v=0 one", "up")
	p.ea.want("answer v=0 answer", "up")
}

func (p *pair) clean() {
	p.ea.t.Helper()
	eventually(p.ea.t, "no dialogs left", func() bool { return p.a.a.Dialogs()+p.b.a.Dialogs() == 0 })
}

func TestCallAndHangUp(t *testing.T) {
	for _, first := range []string{"caller", "callee"} {
		p := newPair(t)
		p.up()
		inv := p.b.got("INVITE")[0]
		if inv.Get("Contact") != "<"+p.a.uri("alice")+">;isfocus" || inv.Get("Session-Expires") != "1800" ||
			inv.Get("Supported") != "100rel, timer" || inv.Get("Content-Type") != "application/sdp" {
			t.Errorf("INVITE:\n%s", inv.Bytes())
		}
		if first == "caller" {
			p.la.Post(func() { p.sa.End("done"); p.sa.End("again") })
			p.ea.want("ended done")
			p.eb.want("ended the other side hung up")
		} else {
			p.lb.Post(func() { p.sb.End("done") })
			p.eb.want("ended done")
			p.ea.want("ended the other side hung up")
		}
		p.clean()
		p.ea.quiet(20 * time.Millisecond)
		if len(p.b.got("ACK")) != 1 {
			t.Error("not one ACK")
		}
	}
}

func TestRefusedOfferAndRefusedAnswer(t *testing.T) {
	p := newPair(t)
	p.eb.answer = ""
	p.dial("v=0 one")
	p.eb.want("offer v=0 one", "ended the offer was refused")
	p.ea.want("ended refused 488")
	p.clean()

	p = newPair(t)
	p.ea.refuse = true
	p.dial("v=0 one")
	p.ea.want("answer v=0 answer", "ended no usable answer")
	p.eb.want("offer v=0 one")
	// The BYE follows the ACK at once and may be handled before it: requests
	// are taken concurrently, and UDP keeps no order either. Then the call ends
	// without having been up.
	select {
	case got := <-p.eb.c:
		if got == "up" {
			p.eb.want("ended the other side hung up")
		} else if got != "ended the other side hung up" {
			t.Fatalf("got %q", got)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the call did not end")
	}
	p.clean()
}

func TestInviteWithoutOffer(t *testing.T) {
	p := newPair(t)
	// The agent always offers when it calls, so this caller is made by hand.
	raw := func(method string, cseq int, to, body string) *sip.Message {
		m := &sip.Message{Method: method, RequestURI: p.b.uri("bob")}
		m.Set("Max-Forwards", "70")
		m.Set("From", "<sip:x@example.net>;tag=f")
		m.Set("To", to)
		m.Set("Call-ID", "nooffer")
		m.Set("CSeq", fmt.Sprint(cseq, " ", method))
		m.Set("Contact", "<"+p.a.uri("x")+">")
		setBody(m, "application/sdp", []byte(body))
		return m
	}
	dest := transport.Dest{Network: "udp", Addr: p.b.addr}
	send := func(m *sip.Message, got func(*sip.Message)) {
		m.Prepend("Via", p.a.layer.Via(dest, sip.NewBranch()).String())
		p.a.layer.Send(m, dest, testTimers, txn.Callbacks{Response: got, Failed: func(error) {}})
	}
	p.b.ready()
	ok := make(chan *sip.Message, 10)
	send(raw("INVITE", 1, "<sip:bob@example.net>", ""), func(r *sip.Message) {
		if r.StatusCode >= 200 {
			ok <- r
		}
	})
	r := <-ok
	if string(r.Body) != "v=0 offer" {
		t.Fatalf("no offer in the 200:\n%s", r.Bytes())
	}
	// It is repeated until the ACK.
	if again := <-ok; string(again.Bytes()) != string(r.Bytes()) {
		t.Error("another 200")
	}
	// An offer of the caller now crosses ours.
	upd := make(chan *sip.Message, 10)
	send(raw("UPDATE", 2, r.Get("To"), "v=0 crossing"), func(r *sip.Message) { upd <- r })
	if c := (<-upd).StatusCode; c != 491 {
		t.Errorf("crossing offer: %d", c)
	}
	ack := raw("ACK", 1, r.Get("To"), "v=0 late answer")
	ack.Prepend("Via", p.a.layer.Via(dest, sip.NewBranch()).String())
	p.a.srv.Send(dest, ack.Bytes(), nil)
	p.eb.want("answer v=0 late answer", "up")
	// RFC 3261 §12.2.2: an older CSeq gets 500.
	old := make(chan *sip.Message, 10)
	send(raw("UPDATE", 1, r.Get("To"), ""), func(r *sip.Message) { old <- r })
	if c := (<-old).StatusCode; c != 500 {
		t.Errorf("old CSeq: %d", c)
	}
	strange := raw("UPDATE", 9, r.Get("To"), "")
	strange.Set("Require", "timer, foo")
	send(strange, func(r *sip.Message) { old <- r })
	if r := <-old; r.StatusCode != 420 || r.Get("Unsupported") != "foo" {
		t.Errorf("got\n%s", r.Bytes())
	}
	wrong := raw("BYE", 10, r.Get("To"), "")
	wrong.Set("From", "<sip:x@example.net>;tag=other")
	send(wrong, func(r *sip.Message) { old <- r })
	if c := (<-old).StatusCode; c != 481 {
		t.Errorf("wrong tag: %d", c)
	}
}

func TestNoACK(t *testing.T) {
	p := newPair(t)
	// The caller's ACKs never arrive: the callee gives up after 64*T1.
	p.a.a.wire = dropACK{p.a.srv}
	p.dial("v=0 one")
	p.ea.want("answer v=0 answer", "up")
	p.eb.want("offer v=0 one", "ended no ACK")
	p.ea.want("ended the other side hung up")
}

type dropACK struct{ txn.Sender }

func (d dropACK) Send(to transport.Dest, b []byte, fail func(error)) {
	if !strings.HasPrefix(string(b), "ACK ") {
		d.Sender.Send(to, b, fail)
	}
}

func TestCalleeHangsUpBeforeACK(t *testing.T) {
	p := newPair(t)
	p.b.outside = func(tx *txn.Server) {
		p.lb.Post(func() {
			p.sb, _ = p.b.a.Answer(p.lb, tx, p.b.id("bob"), p.eb)
			p.sb.End("changed my mind") // RFC 3261 §15: the BYE waits for the ACK
		})
	}
	p.dial("v=0 one")
	p.eb.want("offer v=0 one", "ended changed my mind")
	p.ea.want("answer v=0 answer", "up", "ended the other side hung up")
	p.clean()
}

// scripted answers the INVITE by hand.
func (p *pair) scripted(f func(tx *txn.Server)) {
	p.b.outside = func(tx *txn.Server) {
		if tx.Req.Method == "INVITE" {
			go f(tx)
			return
		}
		tx.Reply(200)
	}
}

func (p *pair) response(tx *txn.Server, code int, tag, sdp string, header ...string) *sip.Message {
	r := sip.NewResponse(tx.Req, code, tag)
	r.Set("Contact", "<"+p.b.uri("bob-"+tag)+">")
	for i := 0; i < len(header); i += 2 {
		r.Set(header[i], header[i+1])
	}
	setBody(r, "application/sdp", []byte(sdp))
	return r
}

func TestCancel(t *testing.T) {
	p := newPair(t)
	var inv *txn.Server
	ready := make(chan bool)
	p.scripted(func(tx *txn.Server) { inv = tx; close(ready) })
	p.b.before = func(tx *txn.Server) bool {
		if tx.Req.Method == "CANCEL" {
			tx.Reply(200)
			inv.Reply(487)
			return true
		}
		return false
	}
	p.dial("v=0 one")
	<-ready
	p.la.Post(func() { p.sa.End("no longer needed") })
	p.ea.want("ended no longer needed")
	eventually(t, "a CANCEL", func() bool { return len(p.b.got("CANCEL")) == 1 })
	p.clean()
}

func TestAnswerCrossesCancel(t *testing.T) {
	p := newPair(t)
	p.scripted(func(tx *txn.Server) {
		tx.Respond(p.response(tx, 180, "x", ""))
		time.Sleep(50 * time.Millisecond) // the CANCEL is there by now
		tx.Respond(p.response(tx, 200, "x", "v=0 answer"))
	})
	p.b.before = func(tx *txn.Server) bool {
		if tx.Req.Method == "CANCEL" {
			tx.Reply(200)
			return true
		}
		return false
	}
	p.dial("v=0 one")
	p.ea.want("progress 180")
	p.la.Post(func() { p.sa.End("too late") })
	p.ea.want("ended too late")
	eventually(t, "ACK and BYE", func() bool { return len(p.b.got("ACK")) > 0 && len(p.b.got("BYE")) == 1 })
	p.ea.quiet(20 * time.Millisecond)
}

func TestCancelledByCaller(t *testing.T) {
	// The CANCEL comes before the INVITE is answered.
	b := newNode(t, nil)
	e, l := newEvents(t), newLoop(t)
	got := make(chan bool)
	b.outside = func(tx *txn.Server) {
		if tx.Req.Method == "CANCEL" {
			b.layer.FindInvite(tx.Req).CancelEarly()
			tx.Reply(200)
			close(got)
			return
		}
		go func() { <-got; l.Post(func() { b.a.Answer(l, tx, b.id("bob"), e) }) }()
	}
	a := newNode(t, nil)
	ea, la := newEvents(t), newLoop(t)
	b.ready()
	var s *Session
	do(la, func() {
		s = a.a.Call(la, Call{Target: b.uri("bob"), From: "<sip:a@example.net>", To: "<sip:b@example.net>", SDP: []byte("v=0")}, a.id("a"), ea)
	})
	time.Sleep(50 * time.Millisecond)
	la.Post(func() { s.End("off") })
	ea.want("ended off")
	e.want("ended cancelled")
	eventually(t, "no dialogs", func() bool { return a.a.Dialogs()+b.a.Dialogs() == 0 })
}

func TestReliableProvisional(t *testing.T) {
	p := newPair(t)
	p.scripted(func(tx *txn.Server) {
		early := func(seq, sdp string) {
			tx.Respond(p.response(tx, 183, "x", sdp, "Require", "100rel", "RSeq", seq,
				"Record-Route", "<sip:nowhere@"+p.b.addr.String()+";lr>"))
		}
		early("7", "v=0 early")
		early("7", "v=0 early") // repeated
		early("9", "")          // 8 is missing: not taken
		early("8", "")
		time.Sleep(50 * time.Millisecond)
		tx.Respond(p.response(tx, 180, "x", ""))
		tx.Respond(p.response(tx, 200, "x", "v=0 early"))
	})
	p.dial("v=0 one")
	p.ea.want("answer v=0 early", "progress 183", "progress 183", "progress 180", "up")
	pr := p.b.got("PRACK")
	slices.SortFunc(pr, func(a, b *sip.Message) int { return strings.Compare(a.Get("CSeq"), b.Get("CSeq")) })
	if len(pr) != 2 || pr[0].Get("RAck") != "7 1 INVITE" || pr[1].Get("RAck") != "8 1 INVITE" ||
		pr[0].Get("Route") == "" || pr[0].RequestURI != p.b.uri("bob-x") {
		t.Errorf("%d PRACKs", len(pr))
	}
	p.la.Post(func() { p.sa.End("done") })
	eventually(t, "BYE", func() bool { return len(p.b.got("BYE")) == 1 })
	n0, _, _ := pr[1].CSeq()
	n1, _, _ := p.b.got("BYE")[0].CSeq()
	ack, _, _ := p.b.got("ACK")[0].CSeq()
	if n1 <= n0 || ack != 1 {
		t.Errorf("CSeq: PRACK %d, BYE %d, ACK %d", n0, n1, ack)
	}
}

func TestForkedAnswers(t *testing.T) {
	p := newPair(t)
	p.scripted(func(tx *txn.Server) {
		tx.Respond(p.response(tx, 200, "x", "v=0 x"))
		tx.Respond(p.response(tx, 200, "y", "v=0 y"))
		tx.Respond(p.response(tx, 200, "x", "v=0 x")) // repeated
	})
	p.dial("v=0 one")
	p.ea.want("answer v=0 x", "up")
	eventually(t, "3 ACKs and a BYE", func() bool { return len(p.b.got("ACK")) == 3 && len(p.b.got("BYE")) == 1 })
	if to := p.b.got("BYE")[0].Get("To"); tagOf(to) != "y" {
		t.Errorf("BYE to %s", to)
	}
	p.ea.quiet(20 * time.Millisecond)
}

func TestIntervalTooSmall(t *testing.T) {
	p := newPair(t)
	n := 0
	p.scripted(func(tx *txn.Server) {
		if n++; n == 1 {
			r := sip.NewResponse(tx.Req, 422, "x")
			r.Set("Min-SE", "4000")
			tx.Respond(r)
			return
		}
		tx.Respond(p.response(tx, 200, "x", "v=0 x"))
	})
	p.dial("v=0 one")
	p.ea.want("answer v=0 x", "up")
	inv := p.b.got("INVITE")
	if len(inv) != 2 || inv[1].Get("Session-Expires") != "4000" || inv[1].Get("Min-SE") != "4000" || inv[1].Get("CSeq") != "2 INVITE" {
		t.Errorf("second INVITE:\n%s", inv[1].Bytes())
	}
}

func TestNextAddress(t *testing.T) {
	p := newPair(t)
	busy := newNode(t, nil)
	busy.outside = func(tx *txn.Server) { tx.Reply(503) }
	busy.ready()
	resolve := p.a.a.cfg.Resolve
	p.a.a.cfg.Resolve = func(u sip.URI) ([]transport.Dest, error) {
		d, err := resolve(u)
		return append([]transport.Dest{{Network: "udp", Addr: busy.addr}}, d...), err
	}
	p.up()
	if len(busy.got("INVITE")) != 1 {
		t.Error("the first address was not tried")
	}
}

func TestReinviteAndUpdate(t *testing.T) {
	p := newPair(t)
	p.up()
	// Hold and refusal, by the caller, sent by hand in its dialog.
	send := func(method, sdp string) *sip.Message {
		got := make(chan *sip.Message, 10)
		p.la.Post(func() {
			m := p.sa.d.newRequest(method)
			seq := p.sa.d.cseq
			p.sa.d.contact(m)
			setBody(m, "application/sdp", []byte(sdp))
			p.sa.d.send(m, func(_ *outgoing, r *sip.Message) {
				if r.StatusCode >= 200 {
					if method == "INVITE" && r.StatusCode < 300 {
						p.sa.d.ack(seq, nil)
					}
					got <- r
				}
			})
		})
		return <-got
	}
	if r := send("INVITE", "v=0 hold"); r.StatusCode != 200 || string(r.Body) != "v=0 answer" {
		t.Errorf("%s", r.Bytes())
	}
	p.eb.want("offer v=0 hold")
	if r := send("UPDATE", "v=0 resume"); r.StatusCode != 200 || string(r.Body) != "v=0 answer" {
		t.Errorf("%s", r.Bytes())
	}
	p.eb.want("offer v=0 resume")
	if r := send("UPDATE", ""); r.StatusCode != 200 || len(r.Body) != 0 {
		t.Errorf("%s", r.Bytes())
	}
	do(p.lb, func() { p.eb.answer = "" })
	if r := send("INVITE", "v=0 video"); r.StatusCode != 488 {
		t.Errorf("%s", r.Bytes())
	}
	p.eb.want("offer v=0 video")
	p.eb.quiet(50 * time.Millisecond) // the call goes on
	if r := send("INFO", ""); r.StatusCode != 405 || r.Get("Allow") != Allow {
		t.Errorf("%s", r.Bytes())
	}
}

func TestSessionTimer(t *testing.T) {
	// Short intervals are set by hand: 90 s is the least on the wire.
	p := newPair(t)
	p.up()
	if r := p.sb; r.refresh != nil && !r.refresh.stopped {
		t.Error("the callee refreshes, the caller should")
	}
	do(p.la, func() { p.sa.sendRefresh() }) // UPDATE
	eventually(t, "UPDATE", func() bool { return len(p.b.got("UPDATE")) == 1 })
	if m := p.b.got("UPDATE")[0]; m.Get("Session-Expires") != "1800;refresher=uac" || len(m.Body) != 0 {
		t.Errorf("%s", m.Bytes())
	}
	do(p.la, func() { p.sa.peerAllowsUpdate = false; p.sa.sendRefresh() }) // re-INVITE
	p.eb.want("offer v=0 one")
	p.ea.want("answer v=0 answer")
	eventually(t, "ACK", func() bool { return len(p.b.got("ACK")) == 2 })

	do(p.lb, func() { p.sb.setTimer(1, false) }) // nobody refreshes in time
	p.eb.want("ended the session expired")
	p.ea.want("ended the other side hung up")
	p.clean()

	// The other side is gone without a word: the refresh finds out.
	p = newPair(t)
	p.up()
	p.b.before = func(tx *txn.Server) bool { tx.Reply(481); return true }
	p.b.ready()
	do(p.la, func() { p.sa.sendRefresh() })
	p.ea.want("ended no answer to a session refresh")
}

func TestSessionTimerAnswers(t *testing.T) {
	for _, c := range []struct{ supported, se, want, require string }{ // RFC 4028 table 2
		{"", "", "", ""},
		{"", "600", "600;refresher=uas", ""}, // asked for by a proxy
		{"timer", "", "1800;refresher=uac", "timer"},
		{"timer", "600", "600;refresher=uac", "timer"},
		{"timer", "600;refresher=uac", "600;refresher=uac", "timer"},
		{"timer", "600;refresher=uas", "600;refresher=uas", "timer"},
	} {
		s := &Session{d: &dialog{a: &Agent{cfg: Config{SessionExpires: 1800 * time.Second}}, loop: newLoop(t)}}
		req, r := &sip.Message{Method: "INVITE"}, &sip.Message{StatusCode: 200}
		if c.supported != "" {
			req.Set("Supported", c.supported)
		}
		if c.se != "" {
			req.Set("Session-Expires", c.se)
		}
		s.sessionTimer(req, r)
		if r.Get("Session-Expires") != c.want || r.Get("Require") != c.require {
			t.Errorf("%+v: got %q, Require %q", c, r.Get("Session-Expires"), r.Get("Require"))
		}
		s.refresh.Stop()
		s.expiry.Stop()
	}
}

func states(n *node) (out []string) {
	for _, m := range n.got("NOTIFY") {
		st, _, _ := strings.Cut(m.Get("Subscription-State"), ";expires")
		out = append(out, m.Get("Event")+" "+st+" "+strings.TrimSpace(string(m.Body)))
	}
	return out
}

func TestRefer(t *testing.T) {
	p := newPair(t)
	var sub *Subscription
	p.eb.refer = func(r *Referral) {
		if r.Msg.Get("Refer-To") != "<sip:carol@example.net>" {
			t.Error(r.Msg.Get("Refer-To"))
		}
		sub = r.Accept(time.Minute)
	}
	p.a.before = func(tx *txn.Server) bool {
		if tx.Req.Method == "NOTIFY" {
			tx.Reply(200)
			return true
		}
		return false
	}
	p.up()
	code := make(chan int, 1)
	do(p.la, func() {
		m := p.sa.d.newRequest("REFER")
		p.sa.d.contact(m)
		m.Set("Refer-To", "<sip:carol@example.net>")
		p.sa.d.send(m, func(_ *outgoing, r *sip.Message) { code <- r.StatusCode })
	})
	if c := <-code; c != 202 {
		t.Fatal(c)
	}
	do(p.lb, func() { sub.Report(180, "Ringing"); sub.Report(200, "OK"); sub.Report(200, "OK") })
	eventually(t, "NOTIFYs", func() bool { return len(states(p.a)) == 2 })
	got := states(p.a)
	// 180 was still waiting when 200 came, and is left out.
	if got[0] != "refer;id=2 active SIP/2.0 100 Trying" || got[1] != "refer;id=2 terminated;reason=noresource SIP/2.0 200 OK" {
		t.Errorf("%q", got)
	}
	if ct := p.a.got("NOTIFY")[0].Get("Content-Type"); ct != "message/sipfrag;version=2.0" {
		t.Error(ct)
	}
	p.la.Post(func() { p.sa.End("done") })
	p.clean()
}

func TestSubscribe(t *testing.T) {
	b := newNode(t, nil)
	l := newLoop(t)
	ended := make(chan string, 10)
	n := 0
	var sub *Subscription
	o := SubscriptionOptions{Expires: time.Hour, Ended: func(_ *Subscription, why string) { ended <- why },
		Refreshed: func(s *Subscription) { n++; s.Notify("text/plain", fmt.Appendf(nil, "state %d", n)) }}
	b.outside = func(tx *txn.Server) {
		if Event(tx.Req) != "conference" {
			tx.Reply(489)
			return
		}
		l.Post(func() { sub, _ = b.a.Subscribe(l, tx, b.id("conf"), o) })
	}
	a := newNode(t, nil)
	notify := 200
	a.outside = func(tx *txn.Server) {
		a.mu.Lock()
		code := notify
		a.mu.Unlock()
		tx.Reply(code)
	}
	dest := transport.Dest{Network: "udp", Addr: b.addr}
	send := func(seq int, to, expires string) *sip.Message {
		m := &sip.Message{Method: "SUBSCRIBE", RequestURI: b.uri("conf")}
		m.Prepend("Via", a.layer.Via(dest, sip.NewBranch()).String())
		m.Set("From", "<sip:a@example.net>;tag=f")
		m.Set("To", to)
		m.Set("Call-ID", "sub")
		m.Set("CSeq", fmt.Sprint(seq, " SUBSCRIBE"))
		m.Set("Contact", "<"+a.uri("a")+">")
		m.Set("Event", "Conference")
		if expires != "" {
			m.Set("Expires", expires)
		}
		got := make(chan *sip.Message, 10)
		a.layer.Send(m, dest, testTimers, txn.Callbacks{Response: func(r *sip.Message) { got <- r }, Failed: func(error) { t.Error("no response") }})
		return <-got
	}
	a.ready()
	b.ready()
	r := send(1, "<sip:conf@example.net>", "7200")
	if r.StatusCode != 200 || r.Get("Expires") != "3600" || r.Get("Contact") == "" {
		t.Fatalf("%s", r.Bytes())
	}
	eventually(t, "first NOTIFY", func() bool { return len(states(a)) == 1 })
	if st := a.got("NOTIFY")[0].Get("Subscription-State"); st != "active;expires=3600" {
		t.Error(st)
	}
	// Changes that come close together are sent as one.
	time.Sleep(50 * time.Millisecond)
	do(l, func() {
		sub.Notify("text/plain", []byte("x"))
		sub.Notify("text/plain", []byte("y"))
		sub.Notify("text/plain", []byte("z"))
	})
	eventually(t, "3 NOTIFYs", func() bool { return len(states(a)) == 3 })
	if r := send(2, r.Get("To"), "600"); r.Get("Expires") != "600" {
		t.Errorf("%s", r.Bytes())
	}
	eventually(t, "refresh", func() bool { return len(states(a)) == 4 })
	time.Sleep(50 * time.Millisecond)
	send(3, r.Get("To"), "0")
	eventually(t, "end", func() bool { return len(states(a)) == 5 })
	want := []string{"Conference active state 1", "Conference active x", "Conference active z", "Conference active state 2",
		"Conference terminated;reason=timeout state 3"}
	if got := states(a); fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if why := <-ended; why != "timeout" || b.a.Dialogs() != 0 {
		t.Errorf("%s, %d dialogs", why, b.a.Dialogs())
	}
	// The subscriber no longer knows it: over.
	a.mu.Lock()
	notify = 481
	a.mu.Unlock()
	send(4, "<sip:conf@example.net>", "")
	if why := <-ended; why != "the NOTIFY failed" {
		t.Error(why)
	}
	eventually(t, "no dialogs", func() bool { return b.a.Dialogs() == 0 })
}

func TestSubscribeInsideCall(t *testing.T) {
	p := newPair(t)
	p.a.before = func(tx *txn.Server) bool {
		if tx.Req.Method == "NOTIFY" {
			tx.Reply(200)
			return true
		}
		return false
	}
	p.eb.sub = func(m *sip.Message) (SubscriptionOptions, int) {
		if Event(m) != "conference" {
			return SubscriptionOptions{}, 489
		}
		return SubscriptionOptions{Expires: time.Hour, Refreshed: func(s *Subscription) { s.Notify("text/plain", []byte("here")) }}, 0
	}
	p.up()
	codes := map[string]chan int{"presence": make(chan int, 1), "conference": make(chan int, 1)}
	for ev, code := range codes {
		do(p.la, func() {
			m := p.sa.d.newRequest("SUBSCRIBE")
			p.sa.d.contact(m)
			m.Set("Event", ev)
			p.sa.d.send(m, func(_ *outgoing, r *sip.Message) { code <- r.StatusCode })
		})
	}
	// The two answers may come in any order.
	if x, y := <-codes["presence"], <-codes["conference"]; x != 489 || y != 200 {
		t.Error(x, y)
	}
	eventually(t, "NOTIFY", func() bool { return len(states(p.a)) == 1 })
	// The call ends, the subscription stays (RFC 5057).
	p.la.Post(func() { p.sa.End("done") })
	p.eb.want("ended the other side hung up")
	if p.b.a.Dialogs() != 1 {
		t.Error("the subscription's dialog is gone")
	}
}

func TestSDPInMultipart(t *testing.T) {
	m := &sip.Message{Method: "INVITE"}
	setBody(m, "multipart/mixed;boundary=b", []byte("--b\r\nContent-Type: application/vnd.3gpp.x+xml\r\n\r\n<x/>\r\n--b\r\nContent-Type: application/sdp\r\n\r\nv=0\r\n--b--\r\n"))
	if got := string(SDP(m)); got != "v=0" {
		t.Errorf("%q", got)
	}
	setBody(m, "text/plain", []byte("v=0"))
	if SDP(m) != nil {
		t.Error("text taken for SDP")
	}
}

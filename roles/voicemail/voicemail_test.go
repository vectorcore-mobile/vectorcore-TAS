package voicemail

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"math"
	"net"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"vectorcore-tas/internal/mixer"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/ua"
	"vectorcore-tas/roles/voicemail/mailbox"
)

// These tests run the server on loopback sockets, against one host that plays
// the S-CSCF and the phones. Each prompt is a tone of its own, so that a phone
// knows what it hears.

const home = "ims.example.net"

var (
	testTimers = txn.Timers{T1: 50 * time.Millisecond, T2: 200 * time.Millisecond, T4: 200 * time.Millisecond, D: 32 * time.Second}
	promptHz   = func() map[string]float64 {
		m := map[string]float64{"voice": 3000, "tone": 1000}
		for i, n := range PromptNames() {
			hz := 400 + 40*float64(i)
			if hz >= 1000 {
				hz += 40
			}
			m[n] = hz
		}
		return m
	}()
)

func testPrompts() Prompts {
	p := Prompts{}
	for _, n := range PromptNames() {
		c := make(mixer.Clip, 10*320) // 160 ms of tone, 40 ms of silence
		for i := range 8 * 320 {
			c[i] = int16(8000 * math.Sin(2*math.Pi*promptHz[n]*float64(i)/16000))
		}
		p[n] = c
	}
	return p
}

type fakeHSS struct {
	mu    sync.Mutex
	users [][]string
	down  bool
}

func (f *fakeHSS) Identities(_ context.Context, id string) ([]string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.down {
		return nil, errors.New("down")
	}
	for _, u := range f.users {
		for _, v := range u {
			if k, _ := sip.UserKey(v); k == id {
				return u, nil
			}
		}
	}
	return nil, ErrUnknownUser
}

type rig struct {
	t     *testing.T
	s     *Service
	hss   *fakeHSS
	addr  netip.AddrPort // the server
	net   netip.AddrPort // the core and the phones
	agent *ua.Agent
	layer *txn.Layer
	loop  *ua.Loop

	mu     sync.Mutex
	notify []*sip.Message
}

func (r *rig) Request(tx *txn.Server) {
	if tx.Req.Method == "NOTIFY" {
		r.mu.Lock()
		r.notify = append(r.notify, tx.Req)
		r.mu.Unlock()
		tx.Reply(200)
		return
	}
	if !r.agent.Request(tx) {
		tx.Reply(481)
	}
}

func (r *rig) ACK(_ transport.Source, m *sip.Message) { r.agent.ACK(m) }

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

func testSettings(addr netip.AddrPort) Settings {
	return Settings{Addresses: []sip.URI{{Scheme: "sip", User: "voicemail", HasUser: true, Host: "vm." + home}}, Addr: addr,
		Trusted: []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}, SCSCF: []Element{{Net: netip.MustParsePrefix("127.0.0.1/32")}}, IOI: home, Prompts: testPrompts(),
		Media: mixer.Config{Address: addr.Addr(), PortMin: 44000, PortMax: 44999, JitterDelay: 40 * time.Millisecond,
			JitterMax: 200 * time.Millisecond, RTPTimeout: 2 * time.Second},
		Everybody: true, NationalPrefix: "+1", MaxCalls: 10, MaxCall: time.Minute, KeyTime: 5 * time.Second, SessionExpires: 1800 * time.Second,
		MinMessage: 700 * time.Millisecond, MaxMessage: 5 * time.Second, MaxMessages: 3, Keep: 24 * time.Hour,
		Silence: 1500 * time.Millisecond, SilenceDB: -45, PINMin: 4, PINMax: 8, PINTries: 2, BlockAfter: 3, BlockTime: time.Minute,
		MWI: true, MWIExpires: time.Hour}
}

// rigPort in an Element stands for the port of the rig's far side.
const rigPort = 65535

func newRig(t *testing.T, change func(*Settings)) *rig {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	srv, far := listen(t), listen(t)
	set := testSettings(srv.Addr())
	if change != nil {
		change(&set)
	}
	for i, e := range set.SCSCF {
		if e.Port == rigPort {
			set.SCSCF[i].Port = far.Addr().Port()
		}
	}
	store, err := mailbox.Open(t.TempDir(), log)
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{t: t, addr: srv.Addr(), net: far.Addr(), loop: ua.NewLoop(), hss: &fakeHSS{users: [][]string{
		{"sip:user1@" + home, "tel:+15550100001", "sip:+15550100001@" + home}, {"tel:+15550100002"}}}}
	if r.s, err = New(set, store, r.hss, log); err != nil {
		t.Fatal(err)
	}
	layer := func(s *transport.Server, core txn.Core) *txn.Layer {
		l, err := txn.New(txn.Config{SentBy: s.Addr(), MaxTransactions: 1000,
			ServerTimers: func(transport.Source) txn.Timers { return testTimers }}, s, core, log)
		if err != nil {
			t.Fatal(err)
		}
		return l
	}
	resolve := func(to netip.AddrPort) func(sip.URI) ([]transport.Dest, error) {
		return func(sip.URI) ([]transport.Dest, error) { return []transport.Dest{{Network: "udp", Addr: to}}, nil }
	}
	l := layer(srv, r.s)
	if err := r.s.Start(ua.Config{Timers: testTimers, Resolve: resolve(r.net)}, l, srv); err != nil {
		t.Fatal(err)
	}
	r.layer = layer(far, r)
	if r.agent, err = ua.New(ua.Config{Timers: testTimers, SessionExpires: 1800 * time.Second, Resolve: resolve(r.addr)}, r.layer, far, log); err != nil {
		t.Fatal(err)
	}
	srv.Start(l)
	far.Start(r.layer)
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r.s.Close(ctx)
		if calls, subs := r.s.Active(); calls != 0 || subs != 0 || ctx.Err() != nil {
			t.Errorf("left: %d calls, %d subscriptions", calls, subs)
		}
		store.Close()
		r.loop.Stop()
	})
	return r
}

// phone is one call: it speaks a tone when told to, and names what it hears.
type phone struct {
	r     *rig
	rtp   *net.UDPConn
	to    *net.UDPAddr
	s     *ua.Session
	up    chan *sip.Message
	ended chan int
	heard chan string
	voice atomic.Bool

	mu    sync.Mutex
	seq   uint16
	ts    uint32
	quit  chan struct{}
	once  sync.Once
	start sync.Once
}

func (r *rig) dial(target string, header ...string) *phone {
	r.t.Helper()
	c, err := net.ListenUDP("udp", &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		r.t.Fatal(err)
	}
	p := &phone{r: r, rtp: c, up: make(chan *sip.Message, 1), ended: make(chan int, 1), heard: make(chan string, 1000), quit: make(chan struct{})}
	r.t.Cleanup(func() { p.stop(); c.Close() })
	var h []sip.Header
	for i := 0; i < len(header); i += 2 {
		h = append(h, sip.Header{Name: header[i], Value: header[i+1]})
	}
	h = append(h, sip.Header{Name: "P-Charging-Vector", Value: `icid-value=abc;orig-ioi="Type 3x"`})
	r.loop.Post(func() {
		p.s = r.agent.Call(r.loop, ua.Call{Target: target, From: "<sip:caller@" + home + ">", To: "<" + target + ">",
			Route: []string{"<sip:" + r.addr.String() + ";lr>"}, Header: h, SDP: p.describe()}, ua.Identity{Contact: "<sip:phone@" + r.net.String() + ">"}, p)
	})
	return p
}

func (p *phone) stop() { p.once.Do(func() { close(p.quit) }) }

func (p *phone) hangUp() { p.r.loop.Post(func() { p.s.End("bye") }) }

func (p *phone) describe() []byte {
	return fmt.Appendf(nil, "v=0\r\no=- 1 1 IN IP4 127.0.0.1\r\ns=-\r\nc=IN IP4 127.0.0.1\r\nt=0 0\r\n"+
		"m=audio %d RTP/AVP 0 100\r\na=rtpmap:100 telephone-event/8000\r\na=sendrecv\r\n", p.rtp.LocalAddr().(*net.UDPAddr).Port)
}

func (p *phone) Offer(*ua.Session, []byte) []byte { return p.describe() }
func (p *phone) MakeOffer(*ua.Session) []byte     { return p.describe() }
func (p *phone) Answer(_ *ua.Session, b []byte) bool {
	var port int
	for l := range strings.SplitSeq(string(b), "\r\n") {
		fmt.Sscanf(l, "m=audio %d ", &port)
	}
	p.start.Do(func() {
		p.to = &net.UDPAddr{IP: net.IPv4(127, 0, 0, 1), Port: port}
		go p.talk()
		go p.listen()
	})
	return true
}
func (p *phone) Progress(*ua.Session, *sip.Message)        {}
func (p *phone) Established(_ *ua.Session, m *sip.Message) { p.up <- m }
func (p *phone) Refer(x *ua.Referral)                      { x.Reject(603) }
func (p *phone) Ended(_ *ua.Session, code int, _ string)   { p.stop(); p.ended <- code }

func (p *phone) packet(pt byte, ts uint32, payload []byte) {
	b := make([]byte, 12, 172)
	b[0], b[1] = 0x80, pt
	binary.BigEndian.PutUint16(b[2:], p.seq)
	binary.BigEndian.PutUint32(b[4:], ts)
	p.seq++
	p.rtp.WriteToUDP(append(b, payload...), p.to)
}

func (p *phone) talk() {
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()
	// PCMU of a tone of 3000 Hz at 8000 Hz repeats after 8 samples.
	loud := make([]byte, 160)
	for i := range loud {
		loud[i] = ulaw(int16(8000 * math.Sin(2*math.Pi*3000*float64(i)/8000)))
	}
	quiet := slices.Repeat([]byte{0xff}, 160)
	for {
		select {
		case <-p.quit:
			return
		case <-tick.C:
		}
		p.mu.Lock()
		if p.voice.Load() {
			p.packet(0, p.ts, loud)
		} else {
			p.packet(0, p.ts, quiet)
		}
		p.ts += 160
		p.mu.Unlock()
	}
}

// press presses keys, one after the other.
func (p *phone) press(keys string) {
	for _, k := range keys {
		p.mu.Lock()
		for i := range 3 {
			p.packet(100, p.ts, []byte{byte(strings.IndexRune("0123456789*#", k)), 0x8a, 0, byte(160 - i)})
		}
		p.ts += 160
		p.mu.Unlock()
		time.Sleep(30 * time.Millisecond)
	}
}

func (p *phone) listen() {
	var sound []float64
	b := make([]byte, 2000)
	for {
		n, err := p.rtp.Read(b)
		if err != nil {
			return
		}
		if n != 172 {
			continue
		}
		var v [160]float64
		loud := 0.0
		for i, c := range b[12:n] {
			v[i] = linear(c)
			loud += v[i] * v[i] / 160
		}
		if loud > 1e6 {
			sound = append(sound, v[:]...)
			continue
		}
		if len(sound) > 0 {
			p.heard <- name(sound)
			sound = nil
		}
	}
}

func name(v []float64) string {
	best, most := "", 0.0
	for k, hz := range promptHz {
		// Goertzel: how much of hz is in v, without a sine for each sample.
		w := 2 * math.Cos(2*math.Pi*hz/8000)
		var a, b float64
		for _, x := range v {
			a, b = x+w*a-b, a
		}
		if l := a*a + b*b - w*a*b; l > most {
			best, most = k, l
		}
	}
	return best
}

// ulaw and linear are G.711 µ-law.
func ulaw(v int16) byte {
	x, sign := int(v), byte(0)
	if x < 0 {
		x, sign = -x, 0x80
	}
	x = min(x, 32635) + 132
	exp := 7
	for m := 0x4000; exp > 0 && x&m == 0; m >>= 1 {
		exp--
	}
	return ^(sign | byte(exp<<4) | byte(x>>(exp+3)&15))
}

func linear(c byte) float64 {
	c = ^c
	v := (int(c&15)<<3+132)<<(c>>4&7) - 132
	if c&0x80 != 0 {
		v = -v
	}
	return float64(v)
}

func within[T any](t *testing.T, what string, c <-chan T) T {
	t.Helper()
	select {
	case v := <-c:
		return v
	case <-time.After(6 * time.Second):
		t.Fatal("no ", what)
		panic("")
	}
}

func soon(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(6 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("not: ", what)
}

// hears checks what the phone hears next, in order.
func (p *phone) hears(names ...string) {
	p.r.t.Helper()
	for _, n := range names {
		if got := within(p.r.t, n, p.heard); got != n {
			p.r.t.Fatalf("heard %q, want %q (of %q)", got, n, names)
		}
	}
}

const (
	address  = "sip:voicemail@vm." + home
	forUser1 = address + ";target=%2B15550100001;cause=486"
	served1  = "<sip:+15550100001@" + home + ">;sescase=orig;regstate=reg"
)

// leave leaves a message for user 1 and hangs up while speaking or after "#".
func (r *rig) leave(from string, hash bool, speak time.Duration) *sip.Message {
	r.t.Helper()
	p := r.dial(forUser1, "P-Asserted-Identity", "<"+from+">")
	ok := within(r.t, "200", p.up)
	p.hears("greeting", "tone")
	p.voice.Store(true)
	time.Sleep(speak)
	p.voice.Store(false)
	if hash {
		p.press("#")
		p.hears("message-saved")
	} else {
		p.hangUp()
	}
	within(r.t, "end", p.ended)
	return ok
}

func (r *rig) messages() []mailbox.Message {
	b, err := r.s.store.Known("tel:+15550100001")
	if err != nil {
		return nil
	}
	_, l, _ := r.s.store.Get(b.ID)
	return l
}

func TestMessage(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	ok := r.leave("tel:+15550100009", false, time.Second)
	if c := ok.Get("Contact"); c != "<sip:voicemail@"+r.addr.String()+`>;automata;actor="msg-taker"` {
		t.Error(c)
	}
	if v := ok.Get("P-Charging-Vector"); v != `icid-value=abc;orig-ioi="Type 3x";term-ioi="Type 3`+home+`"` {
		t.Error(v)
	}
	soon(t, "a message", func() bool { return len(r.messages()) == 1 })
	m := r.messages()[0]
	if !m.New || m.From != "tel:+15550100009" || m.To != "tel:+15550100001" || m.Reason != "486" || m.Withheld {
		t.Errorf("%+v", m)
	}
	if m.Length < 800*time.Millisecond || m.Length > 1800*time.Millisecond {
		t.Error(m.Length)
	}
	b, _ := r.s.store.Known("sip:user1@" + home)
	a, err := r.s.store.Audio(b.ID, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	var re, im float64
	for i, v := range a {
		re += float64(v) * math.Cos(2*math.Pi*3000*float64(i)/16000)
		im += float64(v) * math.Sin(2*math.Pi*3000*float64(i)/16000)
	}
	if l := 2 * math.Hypot(re, im) / float64(len(a)); l < 2000 {
		t.Errorf("the message has not what was said: %.0f", l)
	}
	// Nothing said: no message, and the call ends by itself.
	p := r.dial(forUser1, "P-Asserted-Identity", "<tel:+15550100009>")
	p.hears("greeting", "tone", "message-too-short")
	within(t, "end", p.ended)
	// Withheld; the mailbox from History-Info; "#" skips the greeting. The
	// second is the user who forwarded last.
	p = r.dial(address+";cause=408", "P-Asserted-Identity", "<tel:+15550100009>", "Privacy", "id", "History-Info",
		"<sip:+15550100002@"+home+">;index=1, <sip:+15550100001@"+home+";cause=302>;index=1.1;mp=1, <"+address+";cause=408>;index=1.2;mp=1.1")
	within(t, "200", p.up)
	p.press("#")
	soon(t, "the tone", func() bool { return within(t, "tone", p.heard) == "tone" })
	p.voice.Store(true)
	time.Sleep(800 * time.Millisecond)
	p.press("#")
	p.hears("message-saved")
	within(t, "end", p.ended)
	if l := r.messages(); len(l) != 2 || l[1].From != "" || !l[1].Withheld || l[1].Reason != "408" {
		t.Errorf("%+v", l)
	}
	// Full.
	r.leave("tel:+15550100009", true, 800*time.Millisecond)
	p = r.dial(forUser1)
	if c := within(t, "200", p.up).Get("Contact"); strings.Contains(c, "actor") || !strings.Contains(c, "automata") {
		t.Error(c)
	}
	p.hears("mailbox-full")
	within(t, "end", p.ended)
	if c := &r.s.Counters; c.Recorded.Load() != 3 || c.TooShort.Load() != 1 || c.Full.Load() != 1 {
		t.Error(c.Recorded.Load(), c.TooShort.Load(), c.Full.Load())
	}
}

// Silence and the longest time end a message, too.
func TestMessageEnds(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(s *Settings) { s.MaxMessage = 2 * time.Second })
	p := r.dial(forUser1)
	p.hears("greeting", "tone")
	p.voice.Store(true)
	time.Sleep(800 * time.Millisecond)
	p.voice.Store(false)
	p.hears("message-saved")
	within(t, "end", p.ended)
	p = r.dial(forUser1)
	p.hears("greeting", "tone")
	p.voice.Store(true)
	p.hears("message-saved")
	within(t, "end", p.ended)
	l := r.messages()
	if len(l) != 2 || l[0].From != "" || l[0].Withheld || l[0].Length > 1700*time.Millisecond || l[1].Length != 2*time.Second {
		t.Errorf("%+v", l)
	}
}

func TestListen(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	r.leave("tel:+15550100009", true, time.Second)
	r.leave("sip:somebody@"+home, true, time.Second)
	p := r.dial(address, "P-Served-User", served1)
	if c := within(t, "200", p.up).Get("Contact"); strings.Contains(c, "actor") {
		t.Error(c)
	}
	number := strings.Split("5550100009", "")
	p.hears("you-have", "2", "new-messages", "listen-new", "main-menu")
	p.press("2") // there are no saved ones: nothing happens
	p.press("1")
	p.hears("message-from")
	p.hears(number...)
	p.hears("voice", "message-menu")
	soon(t, "heard", func() bool { return !r.messages()[0].New })
	p.press("1")
	p.hears("message-from")
	p.press("2")
	p.hears("message-from", "unknown-caller", "voice")
	p.press("3")
	soon(t, "the end", func() bool { return within(t, "end", p.heard) == "no-more-messages" })
	p.hears("you-have", "1", "saved-message", "listen-saved", "main-menu")
	if l := r.messages(); len(l) != 1 || l[0].New {
		t.Fatalf("%+v", l)
	}
	p.press("2")
	p.hears("message-from")
	p.hangUp()
	within(t, "end", p.ended)
	// New and saved ones; a key need not wait for the end of the menu.
	r.leave("tel:+15550100009", true, time.Second)
	p = r.dial(address, "P-Served-User", served1)
	p.hears("you-have", "1", "new-message", "and", "1", "saved-message", "listen-new", "listen-saved", "main-menu")
	p.hears("you-have")
	p.press("2")
	soon(t, "the saved one", func() bool { return within(t, "from", p.heard) == "message-from" })
	if l := r.messages(); !l[1].New {
		t.Error("the new one was played")
	}
	p.hangUp()
	within(t, "end", p.ended)
}

func TestSpokenCount(t *testing.T) {
	names := PromptNames()
	for n, want := range map[int]string{0: "0", 1: "1", 13: "13", 20: "20", 21: "20 1", 30: "30", 99: "90 9", 100: "1 0 0", 342: "3 4 2"} {
		got := spokenCount(n)
		if strings.Join(got, " ") != want {
			t.Errorf("%d: %v", n, got)
		}
		for _, v := range got {
			if !slices.Contains(names, v) {
				t.Errorf("%d: no recording %s", n, v)
			}
		}
	}
}

// Without a key the menu comes twice, then the call ends.
func TestNoKey(t *testing.T) {
	t.Parallel()
	p := newRig(t, func(s *Settings) { s.KeyTime = time.Second }).dial(address, "P-Served-User", served1)
	p.hears("no-messages", "main-menu", "no-messages", "main-menu", "goodbye")
	within(t, "end", p.ended)
}

// An own greeting, heard by the next caller; then the standard one again.
func TestGreeting(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	p := r.dial(address, "P-Served-User", served1)
	p.hears("no-messages")
	p.press("0")
	p.hears("settings-menu")
	p.press("2")
	p.hears("record-greeting", "tone")
	p.voice.Store(true)
	time.Sleep(time.Second)
	p.voice.Store(false)
	time.Sleep(200 * time.Millisecond) // a pause before the tone, for name
	p.press("#")
	p.hears("greeting-saved", "settings-menu")
	p.press("1")
	p.hears("voice", "settings-menu")
	q := r.dial(forUser1)
	q.hears("voice", "tone")
	q.hangUp()
	within(t, "end", q.ended)
	p.press("3")
	p.hears("greeting-standard", "settings-menu")
	p.press("1")
	p.hears("greeting", "settings-menu")
	p.press("*")
	p.hears("no-messages")
	p.hangUp()
	within(t, "end", p.ended)
}

func TestPIN(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(s *Settings) { s.OtherPhones = true })
	// Not the user's own phone, whatever it says: P-Asserted-Identity can come
	// from another network.
	from := []string{"P-Asserted-Identity", "<tel:+15550100001>"}
	p := r.dial(address, from...)
	p.hears("enter-mailbox")
	p.hangUp()
	within(t, "end", p.ended)

	p = r.dial(address, "P-Served-User", served1)
	p.hears("no-messages")
	p.press("0")
	p.hears("settings-menu")
	p.press("4")
	p.hears("new-pin")
	p.press("4711#")
	p.hears("repeat-pin")
	p.press("4712#")
	p.hears("pin-not-saved", "settings-menu")
	p.press("4")
	p.hears("new-pin")
	p.press("4711#")
	p.hears("repeat-pin")
	p.press("4711#")
	p.hears("pin-saved", "settings-menu")
	p.hangUp()
	within(t, "end", p.ended)

	other := []string{"P-Asserted-Identity", "<tel:+15550100009>"}
	enter := func(p *phone, number, pin string) {
		t.Helper()
		p.hears("enter-mailbox")
		p.press(number + "#")
		p.hears("enter-pin")
		p.press(pin + "#")
	}
	p = r.dial(address, other...)
	enter(p, "5550100077", "4711") // no mailbox: the same words
	p.hears("wrong-pin")
	enter(p, "15550100001", "4711")
	p.hears("no-messages")
	p.hangUp()
	within(t, "end", p.ended)

	// Three wrong ones: the mailbox is blocked, for another caller too, but not
	// for the user's own phone.
	p = r.dial(address, other...)
	enter(p, "5550100001", "1111")
	p.hears("wrong-pin")
	enter(p, "5550100001", "2222")
	p.hears("wrong-pin", "goodbye")
	within(t, "end", p.ended)
	p = r.dial(address, other...)
	enter(p, "5550100001", "3333")
	p.hears("wrong-pin", "enter-mailbox")
	p.hangUp()
	within(t, "end", p.ended)
	p = r.dial(address)
	enter(p, "5550100001", "4711")
	p.hears("wrong-pin")
	p.hangUp()
	within(t, "end", p.ended)
	p = r.dial(address, "P-Served-User", served1)
	p.hears("no-messages")
	p.hangUp()
	within(t, "end", p.ended)
	if c := &r.s.Counters; c.WrongPIN.Load() != 5 || c.Blocked.Load() != 2 {
		t.Error(c.WrongPIN.Load(), c.Blocked.Load())
	}
}

func TestAlwaysPIN(t *testing.T) {
	t.Parallel()
	r := newRig(t, func(s *Settings) { s.AlwaysPIN, s.KeyTime = true, time.Second })
	p := r.dial(address, "P-Served-User", served1)
	p.hears("new-pin")
	p.press("123#")
	p.hears("repeat-pin")
	p.press("123#")
	p.hears("pin-not-saved", "new-pin")
	p.press("1234#")
	p.hears("repeat-pin")
	p.press("1234#")
	p.hears("pin-saved", "no-messages")
	p.hangUp()
	within(t, "end", p.ended)
	p = r.dial(address, "P-Served-User", served1)
	p.hears("enter-pin")
	p.press("1234") // the pause ends it
	p.hears("no-messages")
	p.hangUp()
	within(t, "end", p.ended)
}

func TestRefused(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	for name, c := range map[string]struct {
		target string
		header []string
		code   int
	}{
		"another address":           {"sip:other@vm." + home, nil, 404},
		"no such user":              {address + ";target=%2B15550199999;cause=486", nil, 404},
		"no mailbox named":          {address + ";cause=486", nil, 404},
		"asserted identity only":    {address, []string{"P-Asserted-Identity", "<tel:+15550100001>"}, 403},
		"a call to the user":        {address, []string{"P-Served-User", "<tel:+15550100001>;sescase=term;regstate=reg"}, 403},
		"not registered":            {address, []string{"P-Served-User", "<tel:+15550100001>;sescase=orig;regstate=unreg"}, 403},
		"an extension we have not":  {address, []string{"Require", "precondition"}, 420},
		"own call, no such user":    {address, []string{"P-Served-User", "<tel:+15550199999>;sescase=orig;regstate=reg"}, 404},
		"dialled as service number": {address + ";cause=380", nil, 403},
	} {
		if code := within(t, name, r.dial(c.target, c.header...).ended); code != c.code {
			t.Errorf("%s: %d, want %d", name, code, c.code)
		}
	}
	// The HSS is down: who is known is served.
	r.leave("tel:+15550100009", true, time.Second)
	r.hss.mu.Lock()
	r.hss.down = true
	r.hss.mu.Unlock()
	r.leave("tel:+15550100009", true, time.Second)
	if code := within(t, "refusal", r.dial(address+";target=%2B15550100002;cause=486").ended); code != 503 {
		t.Error(code)
	}
}

// P-Served-User and subscriptions count only from an S-CSCF: an I-CSCF passes on
// what someone outside wrote. Told apart by address, or by port on one address.
func TestNotFromSCSCF(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		scscf string
		ok    bool
	}{
		"another address": {"127.0.0.9", false}, "the address": {"127.0.0.1", true}, "a range": {"127.0.0.0/30", true},
		"another port": {"127.0.0.1:1", false}, "the port": {"127.0.0.1:65535", true},
	} {
		e, err := parseElement(c.scscf)
		if err != nil {
			t.Fatal(err)
		}
		r := newRig(t, func(s *Settings) { s.SCSCF = []Element{e} })
		call, sub := 403, 403
		if c.ok {
			call, sub = 200, 200
		}
		p := r.dial(address, "P-Served-User", served1)
		if c.ok {
			p.hears("no-messages")
			p.hangUp()
			within(t, "end", p.ended)
		} else if code := within(t, name, p.ended); code != call {
			t.Errorf("%s: call %d", name, code)
		}
		if m := r.subscribe("sip:+15550100001@"+home, "tel:+15550100001", 600); m.StatusCode != sub {
			t.Errorf("%s: subscription %d", name, m.StatusCode)
		}
		r.leave("tel:+15550100009", true, time.Second) // callers can always leave a message
	}
	for _, v := range []string{"", "x", "192.0.2.20:0", "192.0.2.20:x", "192.0.2.1/24"} {
		if _, err := parseElement(v); err == nil {
			t.Errorf("%q accepted", v)
		}
	}
}

// Closing keeps what is being said.
func TestClose(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	p := r.dial(forUser1)
	p.hears("greeting", "tone")
	p.voice.Store(true)
	time.Sleep(time.Second)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.s.Close(ctx)
	if len(r.messages()) != 1 {
		t.Error("lost")
	}
	within(t, "BYE", p.ended)
}

func (r *rig) subscribe(target, from string, expires int) *sip.Message {
	r.t.Helper()
	d := transport.Dest{Network: "udp", Addr: r.addr}
	m := &sip.Message{Method: "SUBSCRIBE", RequestURI: target}
	for _, h := range [][2]string{{"Via", r.layer.Via(d, sip.NewBranch()).String()}, {"Max-Forwards", "70"}, {"From", "<" + target + ">;tag=" + sip.NewTag()},
		{"To", "<" + target + ">"}, {"Call-ID", sip.NewTag()}, {"CSeq", "1 SUBSCRIBE"}, {"Contact", "<sip:phone@" + r.net.String() + ">"},
		{"P-Asserted-Identity", "<" + from + ">"}, {"Event", "message-summary"}, {"Expires", fmt.Sprint(expires)},
		{"P-Charging-Vector", "icid-value=abc"}} {
		m.Set(h[0], h[1])
	}
	got := make(chan *sip.Message, 10)
	if _, err := r.layer.Send(m, d, testTimers, txn.Callbacks{Response: func(x *sip.Message) {
		if x.StatusCode >= 200 {
			got <- x
		}
	}, Failed: func(error) {}}); err != nil {
		r.t.Fatal(err)
	}
	return within(r.t, "answer to SUBSCRIBE", got)
}

func (r *rig) notified() (out []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for _, m := range r.notify {
		state, _, _ := strings.Cut(m.Get("Subscription-State"), ";")
		out = append(out, state+" "+strings.ReplaceAll(string(m.Body), "\r\n", "|"))
	}
	return out
}

func TestMWI(t *testing.T) {
	t.Parallel()
	r := newRig(t, nil)
	user := "sip:+15550100001@" + home
	if x := r.subscribe(user, "tel:+15550100002", 600); x.StatusCode != 403 {
		t.Error("another user's:", x.StatusCode)
	}
	if x := r.subscribe(user, "sip:user1@"+home, 7200); x.StatusCode != 200 || x.Get("Expires") != "3600" {
		t.Fatal(x.StatusCode, x.Get("Expires"))
	}
	last := func(n int, want string) {
		t.Helper()
		soon(t, want, func() bool { l := r.notified(); return len(l) == n && l[n-1] == want })
	}
	account := "|Message-Account: " + user + "|Voice-Message: "
	last(1, "active Messages-Waiting: no"+account+"0/0 (0/0)|")
	r.leave("tel:+15550100009", true, time.Second)
	last(2, "active Messages-Waiting: yes"+account+"1/0 (0/0)|")
	l := r.messages()
	b, _ := r.s.store.Known("tel:+15550100001")
	r.s.store.Heard(b.ID, l[0].ID)
	last(3, "active Messages-Waiting: no"+account+"0/1 (0/0)|")
	r.mu.Lock()
	m := r.notify[2]
	r.mu.Unlock()
	if m.Get("Content-Type") != "application/simple-message-summary" || m.Get("P-Charging-Vector") != `icid-value=abc;orig-ioi="Type 3`+home+`"` {
		t.Errorf("%s", m.Bytes())
	}
	// A fetch.
	if x := r.subscribe(user, user, 0); x.StatusCode != 200 {
		t.Error(x.StatusCode)
	}
	last(4, "terminated Messages-Waiting: no"+account+"0/1 (0/0)|")
	if _, n := r.s.Active(); n != 1 {
		t.Error(n)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.s.Close(ctx)
	soon(t, "the last NOTIFY", func() bool { return len(r.notified()) == 5 })
	r.mu.Lock()
	defer r.mu.Unlock()
	if v := r.notify[4].Get("Subscription-State"); v != "terminated;reason=probation;retry-after=60" {
		t.Error(v)
	}
}

// Refused calls leave nothing behind. Not parallel: it counts what runs.
func TestRefusedLeavesNothing(t *testing.T) {
	r := newRig(t, func(s *Settings) { s.OtherPhones = false })
	loops := func() int {
		b := make([]byte, 1<<20)
		return strings.Count(string(b[:runtime.Stack(b, true)]), "ua.(*Loop).run(")
	}
	const own = 2 // of the rig, and for message waiting
	soon(t, "all started", func() bool { return loops() == own })
	for _, target := range []string{"sip:voicemail@vm." + home, "sip:voicemail@vm." + home + ";target=tel:+15559999;cause=486", "sip:voicemail@vm." + home + ";cause=486"} {
		for range 5 {
			if code := within(t, "refused", r.dial(target).ended); code < 400 {
				t.Error(code)
			}
		}
	}
	soon(t, "nothing left", func() bool { return loops() == own })
}

// However the number of a mailbox is entered, its wrong PINs count together.
func TestGuardName(t *testing.T) {
	r := newRig(t, nil)
	if _, code := r.s.find("tel:+15550100001"); code != 0 {
		t.Fatal(code)
	}
	c := &call{s: r.s}
	name := func(v string) string { b, _ := c.number(v); return other(b, v) }
	if a, b := name("15550100001"), name("5550100001"); a != b || a == name("15559999") {
		t.Error(a, b)
	}
}

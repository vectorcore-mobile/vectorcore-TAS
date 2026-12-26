package tas

import (
	"errors"
	"log/slog"
	"net/netip"
	"os"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/config"
	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/ro"
	"vectorcore-tas/internal/ro/rotest"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/roles/tas/ussd"
)

const ussdType = "application/vnd.3gpp.ussd+xml"

// ussdRig is a TAS with the USSD module, and the S-CSCF with the phone behind it.
type ussdRig struct {
	t         *testing.T
	front     *Front
	addr, far netip.AddrPort
	layer     *txn.Layer
	wire      *transport.Server
	res       chan *sip.Message // responses
	in        chan *sip.Message // requests from the TAS
}

func (r *ussdRig) Request(tx *txn.Server)             { r.in <- tx.Req; tx.Reply(200) }
func (r *ussdRig) ACK(transport.Source, *sip.Message) {}

func newUSSDRig(t *testing.T, change func(*Settings)) *ussdRig {
	t.Helper()
	log := slog.New(slog.DiscardHandler)
	srv, far := listen(t), listen(t)
	r := &ussdRig{t: t, addr: srv.Addr(), far: far.Addr(), wire: far, res: make(chan *sip.Message, 50), in: make(chan *sip.Message, 50)}
	set := testSettings(t, testRules)
	set.Addr, set.Timers = r.addr, confTimers
	set.Trusted = []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	set.USSD = &ussd.Settings{Addr: r.addr, Language: "en", Codes: []ussd.Code{{Code: "*135#", Text: "Your number is {number}", Enabled: true},
		{Code: "*1#", Text: "a < b & c\nd", Enabled: true}, {Code: "*2#", Text: "off"}, {Code: "*225#", Text: "{number} has {balance} USD", Enabled: true}},
		Balance: ussd.Balance{Decimals: 2, Currency: 840, Unavailable: "not now"}}
	if err := set.USSD.Validate(); err != nil {
		t.Fatal(err)
	}
	if change != nil {
		change(&set)
	}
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
	r.front.StartCalls(l, srv)
	if err := r.front.StartUSSD(l, srv); err != nil {
		t.Fatal(err)
	}
	r.layer = layer(far, r)
	srv.Start(l)
	far.Start(r.layer)
	return r
}

// invite is the INVITE of TS 24.390 table A.1-1, as the S-CSCF passes it on.
func (r *ussdRig) invite(code string, header ...string) *sip.Message {
	user := strings.ReplaceAll(code, "#", "%23") + ";phone-context=ims.example.org@ims.example.org;user=dialstring"
	m := &sip.Message{Method: "INVITE", RequestURI: "sip:" + user}
	for _, h := range [][2]string{{"Max-Forwards", "68"},
		{"Route", "<sip:" + r.addr.String() + ";module=ussd;lr>, <sip:" + r.far.String() + ";lr;orig;odi=XYZ>"},
		{"Record-Route", "<sip:" + r.far.String() + ";lr>"},
		{"From", "<sip:+15550100001@ims.example.org>;tag=171828"}, {"To", "<sip:" + user + ">"}, {"Call-ID", sip.NewTag()}, {"CSeq", "127 INVITE"},
		{"Contact", "<sip:phone@" + r.far.String() + `>;+g.3gpp.icsi-ref="urn%3Aurn-7%3gpp-service.ims.icsi.mmtel"`},
		{"P-Asserted-Identity", "<sip:+15550100001@ims.example.org>, <tel:+15550100001>"},
		{"P-Served-User", "<sip:+15550100001@ims.example.org>;sescase=orig;regstate=reg"},
		{"P-Charging-Vector", `icid-value=abc;orig-ioi="Type 3ims.example.org"`},
		{"Supported", "precondition, 100rel, gruu"}, {"Allow", "INVITE, ACK, CANCEL, BYE, PRACK, UPDATE, REFER, MESSAGE, INFO"},
		{"Accept", "application/sdp, application/3gpp-ims+xml, " + ussdType}, {"Recv-Info", "g.3gpp.ussd"},
		{"Content-Type", "multipart/mixed; boundary=outer"}} {
		m.Set(h[0], h[1])
	}
	m.Body = []byte(strings.ReplaceAll(`--outer
Content-Type: application/sdp

v=0
o=- 2987933615 2987933615 IN IP4 127.0.0.1
s=-
c=IN IP4 127.0.0.1
t=0 0
m=audio 0 RTP/AVP 97 96
a=rtpmap:97 AMR/8000
a=rtpmap:96 telephone-event/8000

--outer
Content-Type: application/vnd.3gpp.ussd+xml
Content-Disposition: render;handling=optional

<?xml version="1.0" encoding="UTF-8"?>
<ussd-data>
    <language>en</language>
    <ussd-string>`+code+`</ussd-string>
</ussd-data>
--outer--
`, "\n", "\r\n"))
	for i := 0; i < len(header); i += 2 {
		if m.Del(header[i]); header[i+1] != "" {
			m.Set(header[i], header[i+1])
		}
	}
	return m
}

func (r *ussdRig) send(m *sip.Message) *sip.Message {
	r.t.Helper()
	d := transport.Dest{Network: "udp", Addr: r.addr}
	m.Prepend("Via", r.layer.Via(d, sip.NewBranch()).String())
	if _, err := r.layer.Send(m, d, confTimers, txn.Callbacks{Response: func(x *sip.Message) {
		if x.StatusCode >= 200 {
			r.res <- x
		}
	}, Failed: func(error) {}}); err != nil {
		r.t.Fatal(err)
	}
	return within(r.t, "response to "+m.Method, r.res)
}

// inside is a request in the dialog of ok, our 200.
func (r *ussdRig) inside(ok *sip.Message, method, cseq string) *sip.Message {
	c, err := sip.ParseNameAddr(ok.Get("Contact"))
	if err != nil {
		r.t.Fatal(err)
	}
	m := &sip.Message{Method: method, RequestURI: c.URI}
	for _, h := range []string{"From", "To", "Call-ID"} {
		m.Set(h, ok.Get(h))
	}
	m.Set("Max-Forwards", "70")
	m.Set("CSeq", cseq+" "+method)
	return m
}

func (r *ussdRig) ack(ok *sip.Message) {
	d := transport.Dest{Network: "udp", Addr: r.addr}
	m := r.inside(ok, "ACK", "127")
	m.Prepend("Via", r.layer.Via(d, sip.NewBranch()).String())
	r.wire.Send(d, m.Bytes(), func(error) {})
}

// The flow of TS 24.390 annex A.1, with the contents of §4.5.4.2.
func TestUSSD(t *testing.T) {
	r := newUSSDRig(t, nil)
	run := func(code string, header ...string) *sip.Message {
		t.Helper()
		ok := r.send(r.invite(code, header...))
		if ok.StatusCode != 200 {
			t.Fatalf("%s", ok.Bytes())
		}
		for h, v := range map[string]string{"Recv-Info": "g.3gpp.ussd", "Accept": ussdType + ", application/sdp, multipart/mixed", "Content-Type": "application/sdp",
			"P-Charging-Vector": `icid-value=abc;orig-ioi="Type 3ims.example.org";term-ioi=`} {
			if !strings.HasPrefix(ok.Get(h), v) {
				t.Errorf("%s: %q", h, ok.Get(h))
			}
		}
		if !strings.HasSuffix(ok.Get("Allow"), ", INFO") || !strings.Contains(string(ok.Body), "\r\nm=audio 0 RTP/AVP 97 96\r\n") {
			t.Errorf("%s", ok.Bytes())
		}
		select {
		case m := <-r.in:
			t.Fatalf("before the ACK: %s", m.Bytes())
		case <-time.After(20 * time.Millisecond):
		}
		r.ack(ok)
		bye := within(t, "BYE", r.in)
		if bye.Method != "BYE" || bye.Get("Content-Type") != ussdType || !strings.Contains(bye.Get("P-Charging-Vector"), "icid-value=abc;orig-ioi=") {
			t.Errorf("%s", bye.Bytes())
		}
		return bye
	}
	want := func(m *sip.Message, body string) {
		t.Helper()
		if got := string(m.Body); got != `<?xml version="1.0" encoding="UTF-8"?>`+"\n"+body {
			t.Errorf("%s", got)
		}
	}
	answer := func(s string) string {
		return "<ussd-data><language>en</language><ussd-string>" + s + "</ussd-string></ussd-data>"
	}
	want(run("*135#"), answer("Your number is +15550100001"))
	want(run("*1#"), answer("a &lt; b &amp; c\nd"))
	want(run("*136#"), "<ussd-data><error-code>1</error-code></ussd-data>")
	want(run("*2#"), "<ussd-data><error-code>1</error-code></ussd-data>") // off
	want(run("*225#"), answer("not now"))                                 // charging is off
	// Served under an identity without a number.
	want(run("*135#", "P-Served-User", "<sip:alice@ims.example.org>;sescase=orig", "P-Asserted-Identity", "<sip:alice@ims.example.org>, <tel:15550100002>"), answer("Your number is 15550100002"))
	want(run("*135#", "P-Served-User", "", "P-Asserted-Identity", "<sip:alice@ims.example.org>"), "<ussd-data><error-code>1</error-code></ussd-data>")
	u := r.front.USSD()
	soon(t, "counted", func() bool { return u.Answered.Load() == 3 && u.Refused.Load() == 4 && u.Failed.Load() == 0 })
}

// RFC 6086 §5.2.2: INFO for the package we named is taken, others get 469.
func TestUSSDInfo(t *testing.T) {
	r := newUSSDRig(t, nil)
	ok := r.send(r.invite("*135#"))
	info := r.inside(ok, "INFO", "128")
	info.Set("Info-Package", "g.3gpp.ussd")
	status(t, r.send(info), 200)
	info = r.inside(ok, "INFO", "129")
	info.Set("Info-Package", "other")
	if m := r.send(info); m.StatusCode != 469 || m.Get("Recv-Info") != "g.3gpp.ussd" || m.Reason == "" {
		t.Errorf("%s", m.Bytes())
	}
	// The phone gives up before its ACK.
	status(t, r.send(r.inside(ok, "BYE", "130")), 200)
	soon(t, "counted", func() bool { return r.front.USSD().Failed.Load() == 1 })
	status(t, r.send(r.inside(ok, "BYE", "131")), 481)
}

// Without an ACK the dialog ends by itself.
func TestUSSDNoACK(t *testing.T) {
	r := newUSSDRig(t, nil)
	status(t, r.send(r.invite("*135#")), 200)
	if m := within(t, "BYE", r.in); m.Method != "BYE" || len(m.Body) != 0 {
		t.Errorf("%s", m.Bytes())
	}
	soon(t, "counted", func() bool { return r.front.USSD().Failed.Load() == 1 })
}

func TestUSSDRefused(t *testing.T) {
	r := newUSSDRig(t, nil)
	if m := r.send(r.invite("*135#", "Require", "precondition")); m.StatusCode != 420 || m.Get("Unsupported") != "precondition" {
		t.Errorf("%s", m.Bytes())
	}
	if m := r.send(r.invite("*135#", "Content-Type", "application/sdp")); m.StatusCode != 415 || m.Get("Accept") == "" {
		t.Errorf("%s", m.Bytes())
	}
	bad := r.invite("*135#")
	bad.Body = []byte(strings.Replace(string(bad.Body), "</ussd-data>", "", 1))
	status(t, r.send(bad), 400)
	noSDP := r.invite("*135#")
	noSDP.Body = []byte(strings.Replace(string(noSDP.Body), "m=audio", "m=", 1))
	status(t, r.send(noSDP), 488)
	// Without Recv-Info in the request there is none in the 200 (RFC 6086 §5.2.3).
	if m := r.send(r.invite("*135#", "Recv-Info", "")); m.StatusCode != 200 || m.Get("Recv-Info") != "" {
		t.Errorf("%s", m.Bytes())
	}

	off := newUSSDRig(t, func(s *Settings) { s.USSD = nil })
	status(t, off.send(off.invite("*135#")), 503)
	strange := newUSSDRig(t, func(s *Settings) { s.Trusted = []netip.Prefix{netip.MustParsePrefix("192.0.2.0/24")} })
	status(t, strange.send(strange.invite("*135#")), 403)
}

// An ordinary call whose phone names the info package passes, unchanged.
func TestUSSDOtherCall(t *testing.T) {
	r := newUSSDRig(t, nil)
	m := r.invite("*135#", "Content-Type", "application/sdp")
	m.RequestURI = "tel:+15550100009"
	m.Body = []byte("v=0\r\n")
	status(t, r.send(m), 200)
	got := within(t, "INVITE", r.in)
	if got.Method != "INVITE" || got.RequestURI != "tel:+15550100009" || string(got.Body) != "v=0\r\n" || got.Get("Route") != "<sip:"+r.far.String()+";lr;orig;odi=XYZ>" {
		t.Errorf("%s", got.Bytes())
	}
	if u := r.front.USSD(); u.Refused.Load()+u.Answered.Load() != 0 {
		t.Error("counted")
	}
}

// The example's section, switched on, and what may be wrong with it.
func TestUSSDConfig(t *testing.T) {
	b, err := os.ReadFile("../../config/tas.example.yaml")
	if err != nil {
		t.Fatal(err)
	}
	head, rest, ok := strings.Cut(string(b), "\nussd:\n")
	if !ok {
		t.Fatal("no ussd section")
	}
	rest = strings.Replace(rest, "enabled: false", "enabled: true", 1)
	for _, x := range [][3]string{{"", "", ""}, {"language: en", "language: en-US", "language"}, {`"*135#"`, `"*13x#"`, "digits"}, {`"Your number is {number}"`, `" "`, "text"},
		{"{enabled: true, code: \"*135#\"", "{code: \"*135#\"", ""}, // from before "enabled"
		{"{enabled: false, code", "{enabled: true, code", "charging.enabled"}, {`"Your balance is not available right now"`, `""`, "unavailable"}, {"decimals: 2", "decimals: 9", "decimals"},
		{"text: \"Your number is {number}\"}", "text: a}\n    - {code: \"*135#\", text: b}", "twice"}} {
		var c Config
		err := config.Parse([]byte(head+"\nussd:\n"+strings.Replace(rest, x[0], x[1], 1)), &c)
		if x[2] != "" {
			if err == nil || !strings.Contains(err.Error(), "ussd: ") || !strings.Contains(err.Error(), x[2]) {
				t.Errorf("%s: %v", x[1], err)
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		set, err := c.Settings()
		if err != nil || set.USSD == nil || set.USSD.Codes[0] != (ussd.Code{Code: "*135#", Text: "Your number is {number}", Enabled: true}) || set.USSD.Codes[1].Enabled {
			t.Errorf("%+v %v", set.USSD, err)
		}
	}
}

// {balance}: the OCS is asked while the dialog is set up, and the BYE has the
// amount or the text for none.
func TestUSSDBalance(t *testing.T) {
	r := newUSSDRig(t, nil)
	type reply struct {
		wait chan struct{}
		rotest.Reply
	}
	next := make(chan reply, 1)
	o := rotest.New(nil)
	o.Hook = func(rotest.Request) *rotest.Reply {
		x := <-next
		if x.wait != nil {
			<-x.wait
		}
		return &x.Reply
	}
	c, err := ro.New(ro.Config{OriginHost: "tas.example.net", OriginRealm: "example.net", DestinationRealm: "example.net",
		RequestTime: time.Minute, RenewBefore: 10 * time.Second, Tx: 5 * time.Second, RequestTimeout: 10 * time.Second}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	c.Attach(o)
	r.front.t.UseCharging(c, &ChargingSettings{})
	money := func(digits int64, currency uint32) rotest.Reply {
		return rotest.Reply{Result: 2001, Balance: rotest.Money(digits, -4, currency)}
	}
	for _, x := range []struct {
		rep  rotest.Reply
		slow bool // the answer comes after the ACK
		want string
	}{{money(98799, 840), false, "+15550100001 has 9.87 USD"}, {money(-50, 840), true, "+15550100001 has -0.01 USD"},
		{money(98799, 978), false, "not now"}, {rotest.Reply{Result: 2001}, true, "not now"}, {rotest.Reply{Result: 5030}, false, "not now"},
		{rotest.Reply{Err: errors.New("down")}, true, "not now"}} {
		var wait chan struct{}
		if x.slow {
			wait = make(chan struct{})
		}
		next <- reply{wait, x.rep}
		ok := r.send(r.invite("*225#"))
		status(t, ok, 200)
		r.ack(ok)
		if x.slow {
			select {
			case m := <-r.in:
				t.Fatalf("before the OCS answered: %s", m.Bytes())
			case <-time.After(20 * time.Millisecond):
			}
			close(wait)
		}
		bye := within(t, "BYE", r.in)
		if bye.Method != "BYE" || !strings.Contains(string(bye.Body), "<ussd-string>"+x.want+"</ussd-string>") {
			t.Errorf("%+v: %s", x, bye.Bytes())
		}
	}
	// The account is the one that pays for the user's calls.
	if q := o.Requests()[0]; q.Type != rotest.Event || q.Context != contextIMS || len(q.Subscriptions) != 2 || q.Subscriptions[0] != "15550100001" {
		t.Errorf("%+v", q)
	}
	u := r.front.USSD()
	soon(t, "counted", func() bool { return u.Answered.Load() == 2 && u.Refused.Load() == 4 && u.Failed.Load() == 0 })

	// The user gives up while the OCS is asked.
	wait := make(chan struct{})
	next <- reply{wait, money(1, 840)}
	ok := r.send(r.invite("*225#"))
	r.ack(ok)
	status(t, r.send(r.inside(ok, "BYE", "128")), 200)
	soon(t, "counted", func() bool { return u.Failed.Load() == 1 })
	close(wait)
	select {
	case m := <-r.in:
		t.Errorf("after the end: %s", m.Bytes())
	case <-time.After(50 * time.Millisecond):
	}
}

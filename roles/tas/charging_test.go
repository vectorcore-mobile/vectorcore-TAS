package tas

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/diameter/codec"
	"vectorcore-tas/internal/ro"
	"vectorcore-tas/internal/ro/rotest"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/ua"
	"vectorcore-tas/roles/tas/announce"
)

// call makes a call of the creator to a user through the charging module.
func (r *confRig) call(user string) *phone {
	r.t.Helper()
	p := newPhone(r, "+15550100001")
	to := "sip:" + user + "@" + home
	r.loop.Post(func() {
		p.s = r.agent.Call(r.loop, ua.Call{Target: to, From: "<" + creatorURI + ">", To: "<" + to + ">",
			Route: []string{"<sip:" + r.addr.String() + ";module=charging;lr>", "<sip:" + r.net.String() + ";lr;orig;odi=XYZ>"},
			Header: []sip.Header{{Name: "P-Asserted-Identity", Value: "<" + creatorURI + ">"},
				{Name: "P-Charging-Vector", Value: `icid-value=abc;orig-ioi="Type 3ims.example.org"`},
				{Name: "P-Served-User", Value: "<" + creatorURI + ">;sescase=orig;regstate=reg"}},
			SDP: p.describe("sendrecv")}, ua.Identity{Contact: "<sip:phone@" + r.net.String() + ">"}, p)
	})
	return p
}

const payerNumber = "15550100001" // the creator's

// chargingRig has an OCS where the creator has an hour.
func chargingRig(t *testing.T) (*confRig, func(string) *phone) {
	r, of, _ := chargingRigOCS(t, rotest.New(map[string]int{payerNumber: 3600}), nil)
	return r, of
}

func chargingRigOCS(t *testing.T, o *rotest.OCS, change func(*ChargingSettings)) (*confRig, func(string) *phone, *ro.Client) {
	r := newConfRig(t, nil)
	set := &ChargingSettings{RefusalCode: 403, Ro: ro.Config{OriginHost: "tas.example.net", OriginRealm: "example.net", DestinationRealm: "example.net",
		DestinationHosts: []string{"ocs.example.net"}, RequestTime: time.Minute, RenewBefore: 10 * time.Second,
		Tx: 5 * time.Second, RequestTimeout: 10 * time.Second}}
	if change != nil {
		change(set)
	}
	c, err := ro.New(set.Ro, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	c.Attach(o)
	r.tas.UseCharging(c, set)
	// Whatever a test does, no session is left at the OCS.
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		r.front.Close(ctx)
		if err := c.Drain(ctx); err != nil || o.Open() != 0 {
			t.Errorf("sessions left: %d here, %d at the OCS", c.Sessions(), o.Open())
		}
	})
	phones := map[string]*phone{}
	r.answer = func(user string) *phone { p := newPhone(r, user); phones[user] = p; return p }
	return r, func(user string) *phone { r.mu.Lock(); defer r.mu.Unlock(); return phones[user] }, c
}

func TestChargedCall(t *testing.T) {
	r, of := chargingRig(t)
	p := r.call("+15550100002")
	ok := within(t, "200", p.up)
	inv := r.got("INVITE")[0]
	// TS 24.229 §5.7.5.2.1 — our entry off the Route, the rest unchanged; a
	// new dialog; §5.7.5.1 — no orig-ioi.
	for h, want := range map[string]string{
		"Route":               "<sip:" + r.net.String() + ";lr;orig;odi=XYZ>",
		"P-Asserted-Identity": "<" + creatorURI + ">",
		"P-Served-User":       "<" + creatorURI + ">;sescase=orig;regstate=reg",
		"P-Charging-Vector":   "icid-value=abc",
		"Contact":             "<sip:" + r.addr.String() + ">",
		"Record-Route":        "<sip:" + r.addr.String() + ";lr>",
	} {
		if inv.Get(h) != want {
			t.Errorf("%s: %q, want %q", h, inv.Get(h), want)
		}
	}
	if inv.Get("Call-ID") == ok.Get("Call-ID") || inv.RequestURI != "sip:+15550100002@"+home {
		t.Errorf("%s", inv.Bytes())
	}
	if v := ok.Get("P-Charging-Vector"); v != `icid-value=abc;orig-ioi="Type 3ims.example.org";term-ioi="Type 3ims.example.net"` {
		t.Errorf("P-Charging-Vector of the 200: %q", v)
	}
	if l := r.tas.Calls(); len(l) != 1 || !l[0].Confirmed {
		t.Fatalf("calls %v", l)
	}
	r.loop.Post(func() { p.s.End("bye") })
	within(t, "BYE to the called phone", of("+15550100002").ended)
	soon(t, "over", func() bool { return len(r.tas.Calls()) == 0 })
}

func TestChargedCallRelease(t *testing.T) {
	r, of := chargingRig(t)
	p := r.call("+15550100002")
	within(t, "200", p.up)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	r.front.Close(ctx)
	// §5.7.5.3 — BYE for both dialogs.
	within(t, "BYE to the caller", p.ended)
	within(t, "BYE to the called phone", of("+15550100002").ended)
}

// The merge: the Replaces the creator gives names its own leg; the other
// phone must get its own call's IDs (TS 24.229 §5.7.5.1).
func TestChargedCallMerge(t *testing.T) {
	r, _ := chargingRig(t)
	p := r.call("+15550100002")
	ok := within(t, "200", p.up)
	inv := r.got("INVITE")[0]
	c := r.create()
	conf := within(t, "200 of the conference", c.up)
	tag := func(v string) string { n, _ := sip.ParseNameAddr(v); return n.Tag() }
	esc := strings.NewReplacer(";", "%3B", "=", "%3D", "@", "%40")
	repl := esc.Replace(ok.Get("Call-ID") + ";to-tag=" + tag(ok.Get("To")) + ";from-tag=" + tag(ok.Get("From")))
	if x := r.request("REFER", confURI(t, conf), conf, 2, "Refer-To", "<sip:+15550100002@"+home+"?Replaces="+repl+">"); x.StatusCode != 202 {
		t.Fatal(x.StatusCode)
	}
	soon(t, "INVITE", func() bool { return len(r.got("INVITE")) == 2 })
	got := r.got("INVITE")[1].Get("Replaces")
	if !strings.HasPrefix(got, inv.Get("Call-ID")+";to-tag=") || !strings.HasSuffix(got, ";from-tag="+tag(inv.Get("From"))) {
		t.Errorf("Replaces %q, want the IDs of\n%s", got, inv.Bytes())
	}
}

// The creator made both calls itself, so its phone names the parties by the
// number as dialled (lab 2026-12-23, iPhone: the merge failed with 404).
func TestConferenceDialledNumber(t *testing.T) {
	r, _ := chargingRig(t)
	c := r.create()
	conf := within(t, "200 of the conference", c.up)
	uri := confURI(t, conf)
	for i, x := range []struct{ n, want string }{
		{"15550100002", "sip:+15550100002@" + r.tas.cfg().MMTel.HomeDomain + ";user=phone"},
		{"+15550100003", "sip:+15550100003@" + home + ";user=phone"}, // as it came
	} {
		n, want := x.n, x.want
		if x := r.request("REFER", uri, conf, 2+i, "Refer-To", "<sip:"+n+"@"+home+";method=INVITE;user=phone>"); x.StatusCode != 202 {
			t.Fatal(x.StatusCode)
		}
		soon(t, "INVITE", func() bool { return len(r.got("INVITE")) == i+1 })
		if inv := r.got("INVITE")[i]; inv.RequestURI != want || inv.Get("To") != "<"+want+">" {
			t.Errorf("%s: Request-URI %q, To %q, want %q", n, inv.RequestURI, inv.Get("To"), want)
		}
	}
	// It is removed by the same name.
	soon(t, "joined", func() bool {
		l := r.front.Conferences().List()
		return len(l) == 1 && len(l[0].Parties) == 3 && l[0].Parties[1].Status == "connected"
	})
	if x := r.request("REFER", uri, conf, 4, "Refer-To", "<sip:15550100002@"+home+";method=BYE;user=phone>"); x.StatusCode != 202 {
		t.Error("removing by the dialled number:", x.StatusCode)
	}
}

// raw sends an INVITE of the creator and, if cancel, a CANCEL right after it.
func (r *confRig) raw(target, route string, cancel bool) *sip.Message {
	r.t.Helper()
	return r.rawAs("<"+creatorURI+">;sescase=orig;regstate=reg", target, route, cancel)
}

func (r *confRig) rawAs(served, target, route string, cancel bool) *sip.Message {
	r.t.Helper()
	d := transport.Dest{Network: "udp", Addr: r.addr}
	m := &sip.Message{Method: "INVITE", RequestURI: target}
	for _, h := range [][2]string{{"Via", r.layer.Via(d, sip.NewBranch()).String()}, {"Max-Forwards", "70"},
		{"Route", route}, {"Route", "<sip:" + r.net.String() + ";lr;orig;odi=XYZ>"},
		{"From", "<" + creatorURI + ">;tag=" + sip.NewTag()}, {"To", "<" + target + ">"}, {"Call-ID", sip.NewTag()},
		{"CSeq", "1 INVITE"}, {"Contact", "<sip:phone@" + r.net.String() + ">"}, {"P-Served-User", served}} {
		m.Add(h[0], h[1])
	}
	got := make(chan *sip.Message, 10)
	if _, err := r.layer.Send(m, d, confTimers, txn.Callbacks{Response: func(x *sip.Message) {
		if x.StatusCode >= 200 {
			got <- x
		}
	}, Failed: func(error) { got <- nil }}); err != nil {
		r.t.Fatal(err)
	}
	if cancel {
		if _, err := r.layer.Send(txn.CancelFor(m), d, confTimers, txn.Callbacks{Response: func(*sip.Message) {}, Failed: func(error) {}}); err != nil {
			r.t.Fatal(err)
		}
	}
	x := within(r.t, "final response", got)
	if x == nil {
		r.t.Fatal("INVITE failed")
	}
	return x
}

func TestChargedCallCancel(t *testing.T) {
	r, _ := chargingRig(t)
	r.answer = func(user string) *phone { p := newPhone(r, user); p.silent = true; return p }
	for range 20 {
		if x := r.raw("sip:+15550100002@"+home, "<sip:"+r.addr.String()+";module=charging;lr>", true); x.StatusCode != 487 {
			t.Fatal(x.StatusCode)
		}
	}
	soon(t, "over", func() bool { return len(r.tas.Calls()) == 0 })
}

func TestChargingOff(t *testing.T) {
	r := newConfRig(t, nil)
	if x := r.raw("sip:+15550100002@"+home, "<sip:"+r.addr.String()+";module=charging;lr>", false); x.StatusCode != 503 {
		t.Fatal(x.StatusCode)
	}
}

// A call to our own conference factory only passes on (as a proxy).
func TestChargingConferenceFactory(t *testing.T) {
	r, _ := chargingRig(t)
	r.raw(factoryURI, "<sip:"+r.addr.String()+";module=charging;lr>", false)
	if inv := r.got("INVITE"); len(inv) != 1 || inv[0].Count("Via") != 2 || len(r.tas.Calls()) != 0 {
		t.Errorf("INVITEs %d, calls %d", len(inv), len(r.tas.Calls()))
	}
}

func TestContactCrosses(t *testing.T) {
	for v, want := range map[string]bool{"<sip:conf@192.0.2.1>;isfocus": true, `<sip:a@192.0.2.1>;+sip.instance="<urn:x;isfocus>"`: false, "*": false} {
		if contactCrosses(v) != want {
			t.Errorf("%s: %v", v, !want)
		}
	}
}

func (r *confRig) chargingRoute() string { return "<sip:" + r.addr.String() + ";module=charging;lr>" }

// leaf finds values in Service-Information (AVP 873) by code.
func leaf(m *codec.Message, code uint32) (out []*codec.AVP) {
	var walk func([]*codec.AVP)
	walk = func(list []*codec.AVP) {
		for _, a := range list {
			switch a.Code {
			case code:
				out = append(out, a)
			case 873, 876, 2030, 2048, 823, 833, 838:
				k, _ := codec.DecodeGrouped(a)
				walk(k)
			}
		}
	}
	walk(m.AVPs)
	return out
}

func texts(m *codec.Message, code uint32) (out []string) {
	for _, a := range leaf(m, code) {
		out = append(out, string(a.Data))
	}
	return out
}

func number32(m *codec.Message, code uint32) int {
	l := leaf(m, code)
	if len(l) != 1 {
		return -1
	}
	v, _ := l[0].Uint32()
	return int(v)
}

func types(l []rotest.Request) (out []int) {
	for _, x := range l {
		out = append(out, x.Type)
	}
	return out
}

func TestRoCall(t *testing.T) {
	o := rotest.New(map[string]int{payerNumber: 3600})
	r, _, c := chargingRigOCS(t, o, nil)
	p := r.call("+15550100002")
	within(t, "200", p.up)
	soon(t, "the update", func() bool { return len(o.Requests()) == 2 })
	r.loop.Post(func() { p.s.End("bye") })
	soon(t, "over", func() bool { return c.Sessions() == 0 })
	l := o.Requests()
	if fmt.Sprint(types(l)) != "[1 2 3]" {
		t.Fatal(l)
	}
	inv := r.got("INVITE")[0]
	first, last := l[0], l[2]
	if first.Context != "17.32260@3gpp.org" || first.Requested != 60 || strings.Join(first.Subscriptions, " ") != payerNumber+" "+creatorURI {
		t.Errorf("first: %+v", first)
	}
	if last.Cause != 1 || number32(last.Message, 861) != 0 || fmt.Sprint(texts(last.Message, 824)) != "[BYE]" ||
		fmt.Sprint(texts(last.Message, 2320)) != "["+inv.Get("Call-ID")+"]" {
		t.Errorf("last: %+v, Cause-Code %d, %q", last, number32(last.Message, 861), texts(last.Message, 2320))
	}
	for code, want := range map[uint32]string{831: creatorURI, 832: "sip:+15550100002@" + home, 841: "abc", 839: "Type 3ims.example.org"} {
		if got := texts(first.Message, code); len(got) != 1 || got[0] != want {
			t.Errorf("AVP %d: %q, want %q", code, got, want)
		}
	}
	if number32(first.Message, 829) != 0 || number32(first.Message, 862) != 6 {
		t.Error("role or node wrong")
	}
}

func TestRoNoCredit(t *testing.T) {
	for _, code := range []int{403, 603} {
		o := rotest.New(map[string]int{payerNumber: 0})
		r, _, _ := chargingRigOCS(t, o, func(s *ChargingSettings) { s.RefusalCode = code })
		if x := r.raw("sip:+15550100002@"+home, r.chargingRoute(), false); x.StatusCode != code {
			t.Errorf("%d, not %d", x.StatusCode, code)
		}
		// A forwarding user without credit: the caller is not told why.
		if x := r.rawAs("<"+creatorURI+">;orig-cdiv", "sip:+15550100002@"+home+";user=phone;cause=486", r.chargingRoute(), false); x.StatusCode != 480 {
			t.Error(x.StatusCode)
		}
		if n := len(r.got("INVITE")); n != 0 || len(r.tas.Calls()) != 0 || r.tas.Counters.ChargingRefused.Load() != 2 {
			t.Errorf("%d INVITEs went on", n)
		}
		r.tas.announce.Store(new(announce.Service))
		if x := r.raw("sip:+15550100002@"+home, r.chargingRoute(), false); !strings.HasSuffix(x.Get("Warning"), ` "no-credit"`) {
			t.Errorf("Warning %q", x.Get("Warning"))
		}
		if x := r.rawAs("<"+creatorURI+">;orig-cdiv", "sip:+15550100002@"+home+";user=phone;cause=486", r.chargingRoute(), false); x.Get("Warning") != "" {
			t.Errorf("the caller is told why: %q", x.Get("Warning"))
		}
		r.tas.announce.Store(nil)
	}
}

// The credit ends during the call: both sides are hung up.
func TestRoCreditEnds(t *testing.T) {
	o := rotest.New(map[string]int{payerNumber: 2})
	r, of, _ := chargingRigOCS(t, o, nil)
	p := r.call("+15550100002")
	within(t, "200", p.up)
	from := time.Now()
	within(t, "BYE to the caller", p.ended)
	within(t, "BYE to the called phone", of("+15550100002").ended)
	if d := time.Since(from); d < 1500*time.Millisecond || d > 3500*time.Millisecond {
		t.Errorf("ended after %v, 2s were paid", d)
	}
	soon(t, "final request", func() bool { return o.Open() == 0 })
	l := o.Requests()
	if last := l[len(l)-1]; last.Type != 3 || last.Cause != 4 || o.Balance(payerNumber) != 0 || r.tas.Counters.ChargingStopped.Load() != 1 {
		t.Errorf("last %+v, balance %d", last, o.Balance(payerNumber))
	}
}

func TestRoAbort(t *testing.T) {
	o := rotest.New(map[string]int{payerNumber: 3600})
	r, of, c := chargingRigOCS(t, o, nil)
	p := r.call("+15550100002")
	within(t, "200", p.up)
	if a := c.Handle(rotest.Abort(o.Requests()[0].Session, "tas.example.net")); rotest.Result(a) != 2001 {
		t.Error("ASA", rotest.Result(a))
	}
	within(t, "BYE to the caller", p.ended)
	within(t, "BYE to the called phone", of("+15550100002").ended)
}

// The OCS does not answer.
func TestRoDown(t *testing.T) {
	for _, x := range []struct {
		handling ro.FailureHandling
		code     int
	}{{ro.Terminate, 403}, {ro.Continue, 486}} {
		o := rotest.New(nil)
		o.Hook = func(rotest.Request) *rotest.Reply { return &rotest.Reply{Silent: true} }
		r, _, _ := chargingRigOCS(t, o, func(s *ChargingSettings) {
			s.Ro.Tx, s.Ro.RequestTimeout, s.Ro.FailureHandling = 100*time.Millisecond, 200*time.Millisecond, x.handling
		})
		r.answer = func(string) *phone { return nil } // busy
		if got := r.raw("sip:+15550100002@"+home, r.chargingRoute(), false); got.StatusCode != x.code {
			t.Errorf("%v: %d, want %d", x.handling, got.StatusCode, x.code)
		}
	}
}

// A call that is not answered: busy, and cancelled by the caller.
func TestRoNotAnswered(t *testing.T) {
	o := rotest.New(map[string]int{payerNumber: 3600})
	r, _, c := chargingRigOCS(t, o, nil)
	for _, cancel := range []bool{false, true} {
		want := 486
		r.answer = func(string) *phone { return nil }
		if cancel {
			want = 487
			r.answer = func(u string) *phone { p := newPhone(r, u); p.silent = true; return p }
		}
		before := len(o.Requests())
		if x := r.raw("sip:+15550100002@"+home, r.chargingRoute(), cancel); x.StatusCode != want {
			t.Fatal(x.StatusCode)
		}
		soon(t, "final request", func() bool { return c.Sessions() == 0 })
		l := o.Requests()[before:]
		// A CANCEL that overtook the INVITE leaves no final response to note.
		last := l[len(l)-1]
		if code := number32(last.Message, 861); fmt.Sprint(types(l)) != "[1 3]" || last.Cause != 2 || last.Used > 0 || code != want && !(cancel && code == 2) {
			t.Errorf("%v: %v, Cause-Code %d", cancel, l, code)
		}
	}
	if o.Balance(payerNumber) != 3600 {
		t.Error("balance", o.Balance(payerNumber))
	}
}

func TestRoForwarded(t *testing.T) {
	o := rotest.New(map[string]int{payerNumber: 3600})
	r, _, c := chargingRigOCS(t, o, nil)
	r.answer = func(string) *phone { return nil }
	if x := r.rawAs("<"+creatorURI+">;orig-cdiv", "sip:+15550100002@"+home+";user=phone;cause=408", r.chargingRoute(), false); x.StatusCode != 486 {
		t.Fatal(x.StatusCode)
	}
	soon(t, "over", func() bool { return c.Sessions() == 0 })
	f := o.Requests()[0]
	if f.Context != "17.32275@3gpp.org" || number32(f.Message, 829) != 2 || number32(f.Message, 2031) != 6 || number32(f.Message, 2032) != 2 ||
		number32(f.Message, 2034) != 1 || strings.Join(texts(f.Message, 2035), "") != creatorURI {
		t.Errorf("%+v: role %d, service %d, mode %d", f, number32(f.Message, 829), number32(f.Message, 2031), number32(f.Message, 2032))
	}
}

// Calls nobody pays for pass as before, without the OCS.
func TestRoNotCharged(t *testing.T) {
	o := rotest.New(nil) // nobody has credit
	r, _, _ := chargingRigOCS(t, o, nil)
	set := *r.tas.cfg()
	ms := *set.MMTel
	ms.Voicemail.SIP = "sip:voicemail@vm.example.net"
	set.MMTel = &ms
	r.tas.Apply(set)
	r.answer = func(string) *phone { return nil }
	cdivCase, term := "<"+creatorURI+">;orig-cdiv", "<"+creatorURI+">;sescase=term;regstate=reg"
	orig := "<" + creatorURI + ">;sescase=orig;regstate=reg"
	for i, x := range []struct{ name, served, target string }{
		{"forwarded to voicemail", cdivCase, "sip:voicemail@vm.example.net;cause=408"},
		{"incoming", term, "sip:+15550100002@" + home},
		{"emergency", orig, "urn:service:sos.fire"},
	} {
		if got := r.rawAs(x.served, x.target, r.chargingRoute(), false); got.StatusCode != 486 {
			t.Errorf("%s: %d", x.name, got.StatusCode)
		}
		if inv := r.got("INVITE"); len(inv) != i+1 || inv[i].Count("Via") != 2 {
			t.Errorf("%s: did not pass as a proxy", x.name)
		}
	}
	if len(o.Requests()) != 0 {
		t.Error("the OCS was asked")
	}
	// Dialling voicemail oneself is a call like any other.
	if got := r.raw("sip:voicemail@vm.example.net", r.chargingRoute(), false); got.StatusCode != 403 {
		t.Error("own call to voicemail:", got.StatusCode)
	}
}

func TestServiceMode(t *testing.T) {
	for _, x := range []struct {
		ruri string
		hist []string
		mode uint32
		ok   bool
	}{
		{"sip:a@example.net;cause=302", nil, 0, true},
		{"sip:a@example.net;cause=486", nil, 1, true},
		{"sip:a@example.net;cause=503", []string{"<sip:a@example.net;cause=302>;index=1.1"}, 5, true},
		{"tel:+15550100002", []string{"<sip:b@example.net>;index=1", "<sip:a@example.net;cause=404>;index=1.1"}, 3, true},
		{"tel:+15550100002", nil, 0, false},
	} {
		if m, ok := serviceMode(x.ruri, x.hist); m != x.mode || ok != x.ok {
			t.Errorf("%s: %d %v", x.ruri, m, ok)
		}
	}
}

func TestSubscriptions(t *testing.T) {
	for uri, want := range map[string]string{
		"tel:+15550100001":                      "[{0 15550100001}]",
		"sip:+15550100001@example.net":          "[{0 15550100001} {2 sip:+15550100001@example.net}]",
		"sip:alice@example.net":                 "[{2 sip:alice@example.net}]",
		"tel:5551234;phone-context=example.net": "[]",
	} {
		if got := fmt.Sprint(subscriptions(uri)); got != want {
			t.Errorf("%s: %s, want %s", uri, got, want)
		}
	}
}

// What the API shows of a call and of the OCS.
func TestChargedCallShown(t *testing.T) {
	o := rotest.New(map[string]int{payerNumber: 90})
	r, _, _ := chargingRigOCS(t, o, nil)
	if h, ok := r.tas.OCS(); !ok || !h.LastAnswer.IsZero() || h.Failures != 0 {
		t.Errorf("before: %+v", h)
	}
	p := r.call("+15550100002")
	within(t, "200", p.up)
	soon(t, "the update", func() bool { return len(o.Requests()) == 2 })
	soon(t, "the grant", func() bool { l := r.tas.Calls(); return len(l) == 1 && l[0].Controlled && l[0].Allowance.Seconds > 0 })
	c := r.tas.Calls()[0]
	if c.Payer != creatorURI || c.Forwarding || c.Target != "sip:+15550100002@"+home || c.Session != o.Requests()[0].Session || c.Answered.IsZero() {
		t.Errorf("%+v", c)
	}
	if h, _ := r.tas.OCS(); h.LastAnswer.IsZero() || h.From == "" || h.Failures != 0 {
		t.Errorf("after: %+v", h)
	}
	r.loop.Post(func() { p.s.End("bye") })
	soon(t, "over", func() bool { return len(r.tas.Calls()) == 0 })
}

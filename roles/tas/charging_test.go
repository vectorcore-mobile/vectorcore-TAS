package tas

import (
	"context"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/internal/ua"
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

func chargingRig(t *testing.T) (*confRig, func(string) *phone) {
	r := newConfRig(t, nil)
	set := *r.tas.cfg()
	set.Charging = true
	r.tas.Apply(set)
	phones := map[string]*phone{}
	r.answer = func(user string) *phone { p := newPhone(r, user); phones[user] = p; return p }
	return r, func(user string) *phone { r.mu.Lock(); defer r.mu.Unlock(); return phones[user] }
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
	d := transport.Dest{Network: "udp", Addr: r.addr}
	m := &sip.Message{Method: "INVITE", RequestURI: target}
	for _, h := range [][2]string{{"Via", r.layer.Via(d, sip.NewBranch()).String()}, {"Max-Forwards", "70"},
		{"Route", route}, {"Route", "<sip:" + r.net.String() + ";lr;orig;odi=XYZ>"},
		{"From", "<" + creatorURI + ">;tag=" + sip.NewTag()}, {"To", "<" + target + ">"}, {"Call-ID", sip.NewTag()},
		{"CSeq", "1 INVITE"}, {"Contact", "<sip:phone@" + r.net.String() + ">"}, {"P-Served-User", "<" + creatorURI + ">;sescase=orig;regstate=reg"}} {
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

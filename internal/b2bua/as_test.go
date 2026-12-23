package b2bua

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
)

// These tests are for what an application server needs (ORIGIN.md): our own
// Record-Route, a Contact that crosses, one side for both legs.

// oneSide makes every call come in and go out on the inside.
func (r *rig) oneSide() {
	r.inside.RecordRoute = "<sip:10.0.0.1:5060;lr>"
	r.e.cfg.KeepContact = func(v string) bool { return strings.Contains(v, "isfocus") }
	r.h.route = func(*Incoming) Decision {
		return Decision{Side: r.inside, Targets: []Target{{RequestURI: "sip:+15551234@10.0.0.20",
			Route: []string{"<sip:10.0.0.20;lr;odi=1>"}, Dests: []transport.Dest{tcp("10.0.0.20:5060")}}}}
	}
}

func TestRecordRouteAndContact(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		defer r.e.Close()
		r.oneSide()
		r.alice.send(inAddr, strings.Replace(invite("", sdp), "transport=tcp>\r\n", "transport=tcp>;+g.3gpp.icsi-ref=\"mmtel\"\r\n", 1))
		bInv := r.bob.expect("INVITE")
		if bInv.Get("Contact") != `<sip:10.0.0.1:5060;transport=tcp>;+g.3gpp.icsi-ref="mmtel"` {
			t.Errorf("Contact %q", bInv.Get("Contact"))
		}
		if bInv.Get("Record-Route") != "<sip:10.0.0.1:5060;lr>" || bInv.Count("Record-Route") != 1 || bInv.Get("Route") != "<sip:10.0.0.20;lr;odi=1>" {
			t.Errorf("Record-Route, Route:\n%s", bInv.Bytes())
		}
		// Bob is a conference; a proxy between us and it recorded itself.
		ok := sip.NewResponse(bInv, 200, "bob1")
		ok.Add("Record-Route", "<sip:10.0.0.21;lr>, <sip:10.0.0.1:5060;lr>")
		ok.Add("Contact", "<sip:conf-1@10.0.0.99:5060>;isfocus")
		r.bob.sendMsg(inAddr, ok)
		got := r.alice.expect("200 INVITE")
		if got.Get("Contact") != "<sip:conf-1@10.0.0.99:5060>;isfocus" {
			t.Errorf("Contact %q", got.Get("Contact"))
		}
		if rr, _ := got.List("Record-Route"); strings.Join(rr, ",") != "<sip:10.0.0.1:5060;lr>,<sip:pcscf.inner.example;lr>" {
			t.Errorf("Record-Route %v", rr)
		}
		aTag := tagOf(got.Get("To"))
		r.alice.send(inAddr, inDialogReq("ACK", 10, aTag, "", ""))
		// Our own entry is not in the route set we use.
		ack := r.carol.expect("ACK")
		if rt, _ := ack.List("Route"); ack.RequestURI != "sip:conf-1@10.0.0.99:5060" || strings.Join(rt, ",") != "<sip:10.0.0.21;lr>" {
			t.Errorf("ACK:\n%s", ack.Bytes())
		}
	})
}

// A call whose B leg comes back through us as another call.
func TestChained(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		defer r.e.Close()
		r.oneSide()
		last := r.h.route
		pass := 0
		r.h.route = func(in *Incoming) Decision {
			if pass++; pass > 1 {
				return last(in)
			}
			return Decision{Side: r.inside, Targets: []Target{{Dests: []transport.Dest{tcp("10.0.0.1:5060")}}}}
		}
		r.alice.send(inAddr, invite("", sdp))
		bInv := r.bob.expect("INVITE")
		r.bob.reply(inAddr, bInv, 200, "bob1", "Record-Route: "+bInv.Get("Record-Route"), sdp)
		ok := r.alice.expect("200 INVITE")
		aTag := tagOf(ok.Get("To"))
		r.alice.send(inAddr, inDialogReq("ACK", 10, aTag, "", ""))
		r.bob.expect("ACK")
		if n := len(r.e.Calls()); n != 2 {
			t.Fatalf("%d calls", n)
		}
		// Alice's name for the call becomes bob's, across both; bob's stays.
		far := bInv.Get("Call-ID") + ";to-tag=bob1;from-tag=" + tagOf(bInv.Get("From"))
		for _, v := range []string{"alice-call@10.0.0.10;to-tag=" + aTag + ";from-tag=alice1", far} {
			m := &sip.Message{Method: "INVITE", RequestURI: "sip:bob@10.0.0.20"}
			m.Add("Replaces", v)
			r.e.Translate(r.inside, m)
			if m.Get("Replaces") != far {
				t.Errorf("Replaces %q became %q, want %q", v, m.Get("Replaces"), far)
			}
		}
		bye := bobReq(bInv, "BYE", 1, "", "")
		r.bob.send(inAddr, strings.Replace(bye, "sip:10.0.0.2:5060", "sip:10.0.0.1:5060", 1))
		r.bob.expect("200 BYE")
		r.alice.expect("BYE")
		if n := len(r.e.Calls()); n != 0 {
			t.Errorf("%d calls left", n)
		}
	})
}

// Cancelling a chained call cancels each pass.
func TestChainedCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		defer r.e.Close()
		r.oneSide()
		last := r.h.route
		pass := 0
		r.h.route = func(in *Incoming) Decision {
			if pass++; pass > 1 {
				return last(in)
			}
			return Decision{Side: r.inside, Targets: []Target{{Dests: []transport.Dest{tcp("10.0.0.1:5060")}}}}
		}
		inv := invite("", sdp)
		r.alice.send(inAddr, inv)
		bInv := r.bob.expect("INVITE")
		r.bob.reply(inAddr, bInv, 180, "bob1", "", "")
		r.alice.expect("180 INVITE")
		r.alice.send(inAddr, "CANCEL sip:+15551234@10.0.0.1 SIP/2.0\r\nVia: SIP/2.0/TCP 10.0.0.10:5060;branch=z9hG4bKinv1\r\n"+
			"Max-Forwards: 70\r\nFrom: <sip:+15550001@ims.example>;tag=alice1\r\nTo: <tel:+15551234>\r\n"+
			"Call-ID: alice-call@10.0.0.10\r\nCSeq: 10 CANCEL\r\nContent-Length: 0\r\n\r\n")
		r.alice.expect("200 CANCEL")
		r.alice.expect("487 INVITE")
		c := r.bob.expect("CANCEL")
		r.bob.reply(inAddr, c, 200, "bob1", "", "")
		r.bob.reply(inAddr, bInv, 487, "bob1", "", "")
		r.bob.expect("ACK")
		time.Sleep(time.Minute)
		if n := len(r.e.Calls()); n != 0 {
			t.Errorf("%d calls left", n)
		}
	})
}

// A cancelled INVITE that never gets a final response (RFC 3261 §9.1).
func TestCancelNoFinal(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		defer r.e.Close()
		r.alice.send(inAddr, invite("", sdp))
		bInv := r.bob.expect("INVITE")
		r.bob.reply(outAddr, bInv, 180, "bob1", "", "")
		r.alice.expect("180 INVITE")
		r.e.Calls()[0].Release("no credit")
		r.alice.expect("480 INVITE")
		r.bob.expect("CANCEL")
		time.Sleep(63 * timers.T1)
		if len(r.e.Calls()) != 1 {
			t.Error("ended before 64*T1")
		}
		time.Sleep(2 * timers.T1)
		if got := r.h.endedWith(); len(r.e.Calls()) != 0 || len(got) != 1 || got[0] != "no credit" {
			t.Errorf("ended %v", got)
		}
	})
}

// A 100 is a provisional response too: the CANCEL may go (RFC 3261 §9.1), and
// a phone that rings late does not bring the call back.
func TestCancelAfterTrying(t *testing.T) {
	for _, first := range []bool{true, false} { // the 100 before or after the release
		synctest.Test(t, func(t *testing.T) {
			r := newRig(t)
			defer r.e.Close()
			r.alice.send(inAddr, invite("", sdp))
			bInv := r.bob.expect("INVITE")
			if first {
				r.bob.reply(outAddr, bInv, 100, "", "", "")
			}
			r.e.Calls()[0].Release("no credit")
			r.alice.expect("480 INVITE")
			if !first {
				r.bob.none()
				r.bob.reply(outAddr, bInv, 100, "", "", "")
			}
			c := r.bob.expect("CANCEL")
			r.bob.reply(outAddr, c, 200, "bob1", "", "")
			time.Sleep(10 * timers.T1)
			r.bob.reply(outAddr, bInv, 180, "bob1", "", "")
			time.Sleep(55 * timers.T1)
			r.bob.none()
			r.alice.none()
			if got := r.h.endedWith(); len(r.e.Calls()) != 0 || len(got) != 1 || got[0] != "no credit" {
				t.Errorf("100 first %v: %d calls left, ended %v", first, len(r.e.Calls()), got)
			}
		})
	}
}

// A late 180 does not stop the wait for the end of a cancelled INVITE.
func TestCancelThenRinging(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		defer r.e.Close()
		r.alice.send(inAddr, invite("", sdp))
		bInv := r.bob.expect("INVITE")
		r.bob.reply(outAddr, bInv, 180, "bob1", "", "")
		r.alice.expect("180 INVITE")
		r.e.Calls()[0].Release("no credit")
		r.alice.expect("480 INVITE")
		r.bob.expect("CANCEL")
		time.Sleep(10 * timers.T1)
		r.bob.reply(outAddr, bInv, 180, "bob1", "", "")
		time.Sleep(55 * timers.T1)
		if len(r.e.Calls()) != 0 {
			t.Error("the call stayed")
		}
	})
}

// A 200 that crosses the CANCEL of a call released here is ended.
func TestReleaseCrossing(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		defer r.e.Close()
		r.alice.send(inAddr, invite("", sdp))
		bInv := r.bob.expect("INVITE")
		r.bob.reply(outAddr, bInv, 180, "bob1", "", "")
		r.alice.expect("180 INVITE")
		r.e.Calls()[0].Release("no credit")
		r.alice.expect("480 INVITE")
		r.bob.expect("CANCEL")
		r.bob.reply(outAddr, bInv, 200, "bob1", "", sdp)
		r.bob.expect("ACK")
		r.bob.expect("BYE")
		if got := r.h.endedWith(); len(got) != 1 || got[0] != "no credit" {
			t.Errorf("ended %v", got)
		}
	})
}

func TestShutdown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		defer r.e.Close()
		r.answered()
		r.e.Shutdown(context.Background())
		r.alice.expect("BYE")
		r.bob.expect("BYE")
		if got := r.h.endedWith(); len(got) != 1 || len(r.e.Calls()) != 0 {
			t.Errorf("ended %v, %d calls left", got, len(r.e.Calls()))
		}
	})
}

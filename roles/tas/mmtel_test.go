package tas

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/roles/tas/cdiv"
	"vectorcore-tas/roles/tas/simservs"
	"vectorcore-tas/roles/tas/store"
)

const servedNumber = "+00001234266" // the served user of iscRequest

// servedIdentity is the served user as the HSS knows it (P-Served-User).
const servedIdentity = "sip:" + servedNumber + "@" + home

func testMMTel() *MMTelSettings {
	return &MMTelSettings{HomeDomain: "ims.example.net",
		Sh:   ShSettings{AnswerTimeout: 5 * time.Second, CallTimeout: 2 * time.Second},
		CDIV: cdiv.Settings{MaxDiversions: 5, NoReplyTimer: 20 * time.Second, AuthorizedWhenAbsent: true}}
}

// cdivDoc wraps rules in a simservs document.
func cdivDoc(timer, rules string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">
<communication-diversion active="true">` + timer + `<cp:ruleset>` + rules + `</cp:ruleset></communication-diversion></simservs>`
}

func rule(id, conds, target string) string {
	return `<cp:rule id="` + id + `"><cp:conditions>` + conds + `</cp:conditions><cp:actions><forward-to><target>` +
		target + `</target></forward-to></cp:actions></cp:rule>`
}

// mmtelRig is a rig with the MMTel module on and the served user's document
// stored (doc "" stores none).
func mmtelRig(t *testing.T, doc string) *rig {
	t.Helper()
	return mmtelRigHSS(t, store.NewMemoryHSS(), doc)
}

// mmtelRigHSS is mmtelRig on a given HSS.
func mmtelRigHSS(t *testing.T, hss *store.MemoryHSS, doc string) *rig {
	t.Helper()
	set := testSettings(t, testRules)
	set.MMTel = testMMTel()
	r := newRig(t, set)
	st := store.New(hss, true, r.tas.log)
	if doc != "" {
		if _, err := st.Put(context.Background(), servedIdentity, []byte(doc), ""); err != nil {
			t.Fatal(err)
		}
	}
	r.tas.UseStore(st)
	r.tas.Attach(r.l, r)
	return r
}

// termInvite is a terminating INVITE to the served user, as the S-CSCF sends
// it to the MMTel module.
func termInvite(t testing.TB, branch, extra string) *sip.Message {
	ruri := "tel:" + servedNumber
	isc := "Route: <sip:tas.ims.example.net:5060;lr;module=mmtel>, <sip:192.0.2.20:6060;lr;odi=tok1>\n" +
		"P-Served-User: <sip:" + servedNumber + "@" + home + ">;sescase=term;regstate=reg\n" +
		"P-Charging-Vector: icid-value=icid1;orig-ioi=\"Type 3" + home + "\"\n" +
		"P-Asserted-Identity: <sip:+15550177@ims.example.net>\n"
	return parse(t, request("INVITE", ruri, branch, isc+extra))
}

// answer is the S-CSCF answering a request the TAS sent.
func (r *rig) answer(req *sip.Message, code int, extra ...string) []sent {
	r.t.Helper()
	res := sip.NewResponse(req, code, "callee"+req.Get("CSeq")[:1]+strings.ReplaceAll(req.RequestURI, ":", ""))
	for i := 0; i+1 < len(extra); i += 2 {
		res.Add(extra[i], extra[i+1])
	}
	return r.send(scscf, res)
}

// split sorts what went out into responses (to the S-CSCF) and requests.
func split(out []sent) (resp, req []*sip.Message) {
	for _, s := range out {
		if s.m.IsRequest() {
			req = append(req, s.m)
		} else {
			resp = append(resp, s.m)
		}
	}
	return
}

func codes(ms []*sip.Message) string {
	var s []string
	for _, m := range ms {
		if m.IsRequest() {
			s = append(s, m.Method)
		} else {
			s = append(s, strconv.Itoa(m.StatusCode))
		}
	}
	return strings.Join(s, ",")
}

func hist(m *sip.Message) string {
	l, _ := m.List("History-Info")
	return strings.Join(l, "|")
}

// The iPhone's CFU document (ref: vectorcore-xcap docs, observed): a target
// as typed, in local format, translated by the numbering rules.
func TestCFU(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := mmtelRig(t, cdivDoc("", rule("CFU", "", "tel:5550100;phone-context="+home)))
		resp, req := split(r.send(scscf, termInvite(t, "f1", "")))
		if len(resp) != 1 || len(req) != 1 || resp[0].StatusCode != 181 || req[0].Method != "INVITE" {
			t.Fatalf("sent %d responses, %d requests", len(resp), len(req))
		}
		target := "sip:+00001235550100@ims.example.net;user=phone;cause=302"
		inv := req[0]
		if inv.RequestURI != target {
			t.Errorf("Request-URI %q", inv.RequestURI)
		}
		if routes, _ := inv.List("Route"); len(routes) != 1 || !strings.Contains(routes[0], "odi=tok1") {
			t.Errorf("Route %q", routes)
		}
		want := "<tel:" + servedNumber + ">;index=1|<" + target + ">;index=1.1;mp=1"
		if hist(inv) != want {
			t.Errorf("History-Info\n %s\nwant\n %s", hist(inv), want)
		}
		if inv.Get("To") != "<tel:"+servedNumber+">" {
			t.Errorf("To changed: %s", inv.Get("To"))
		}
		n181 := resp[0]
		if n181.Get("P-Asserted-Identity") != "<sip:"+servedNumber+"@"+home+">" || hist(n181) != want {
			t.Errorf("181: %s", n181.Bytes())
		}
		if !strings.Contains(n181.Get("P-Charging-Vector"), `term-ioi="Type 3ims.example.net"`) {
			t.Errorf("181 P-Charging-Vector %q", n181.Get("P-Charging-Vector"))
		}
		if got := codes(func() []*sip.Message { s, _ := split(r.answer(inv, 200, "Contact", "<sip:c@192.0.2.99>")); return s }()); got != "200" {
			t.Errorf("200 passed on: %s", got)
		}
		if r.tas.Counters.Diverted.Load() != 1 {
			t.Error("counter")
		}
	})
}

func TestCFB(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := mmtelRig(t, cdivDoc("", rule("CFB", "<busy/>", "tel:+15550101")))
		fwd := one(t, r.send(scscf, termInvite(t, "b1", ""))).m
		if fwd.RequestURI != "tel:"+servedNumber || fwd.Count("History-Info") != 0 {
			t.Fatalf("first INVITE changed: %s", fwd.Bytes())
		}
		resp, req := split(r.answer(fwd, 486))
		if codes(req) != "ACK,INVITE" || codes(resp) != "181" {
			t.Fatalf("after 486: requests %s, responses %s", codes(req), codes(resp))
		}
		inv := req[1]
		target := "sip:+15550101@ims.example.net;user=phone;cause=486"
		want := "<sip:" + servedNumber + "@ims.example.net;user=phone?Reason=SIP%3Bcause%3D486>;index=1|<" + target + ">;index=1.1;mp=1"
		if inv.RequestURI != target || hist(inv) != want {
			t.Errorf("diverted INVITE: %s\n%s\nwant\n%s", inv.RequestURI, hist(inv), want)
		}
		resp, _ = split(r.answer(inv, 486))
		if codes(resp) != "486" {
			t.Errorf("the diverted-to user's 486: %s", codes(resp)) // diverted once only
		}
	})
}

func TestCFNRc(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { // a 500 without a provisional
		r := mmtelRig(t, cdivDoc("", rule("CFNRc", "<not-reachable/>", "tel:+15550103")))
		fwd := one(t, r.send(scscf, termInvite(t, "n1", ""))).m
		_, req := split(r.answer(fwd, 500))
		if len(req) != 2 || req[1].RequestURI != "sip:+15550103@ims.example.net;user=phone;cause=503" {
			t.Fatalf("after 500: %s", codes(req))
		}
	})
	synctest.Test(t, func(t *testing.T) { // after a 180 a 500 is not "not reachable"
		r := mmtelRig(t, cdivDoc("", rule("CFNRc", "<not-reachable/>", "tel:+15550103")))
		fwd := one(t, r.send(scscf, termInvite(t, "n2", ""))).m
		r.answer(fwd, 180)
		resp, req := split(r.answer(fwd, 500))
		if codes(req) != "ACK" || codes(resp) != "500" {
			t.Errorf("requests %s, responses %s", codes(req), codes(resp))
		}
	})
	synctest.Test(t, func(t *testing.T) { // no answer at all (timer B)
		r := mmtelRig(t, cdivDoc("", rule("CFNRc", "<not-reachable/>", "tel:+15550103")))
		r.send(scscf, termInvite(t, "n3", ""))
		time.Sleep(64*timers.T1 + time.Second)
		synctest.Wait()
		out := r.drain()
		var invites []*sip.Message
		for _, s := range out {
			if s.m.Method == "INVITE" && strings.Contains(s.m.RequestURI, "cause=503") {
				invites = append(invites, s.m)
			}
		}
		if len(invites) == 0 {
			t.Error("not diverted after a timeout")
		}
	})
}

// A call to an unregistered user (P-Served-User regstate=unreg, sent by the
// S-CSCF's TERMINATING_UNREGISTERED filters): CFNL at setup; never CFNRc
// (TS 24.604 §4.9.1.3 not-reachable NOTE 2).
func TestUnregistered(t *testing.T) {
	unreg := func(t *testing.T, branch string) *sip.Message {
		m := termInvite(t, branch, "")
		m.Set("P-Served-User", "<sip:"+servedNumber+"@"+home+">;sescase=term;regstate=unreg")
		return m
	}
	synctest.Test(t, func(t *testing.T) {
		r := mmtelRig(t, cdivDoc("", rule("CFNRc", "<not-reachable/>", "tel:+15550103")+
			rule("CFNL", "<not-registered/>", "tel:+15550104")))
		resp, req := split(r.send(scscf, unreg(t, "u1")))
		if codes(resp) != "181" || len(req) != 1 || req[0].RequestURI != "sip:+15550104@ims.example.net;user=phone;cause=404" {
			t.Errorf("CFNL: responses %s, requests %v", codes(resp), req)
		}
	})
	for _, code := range []int{480, 408} {
		synctest.Test(t, func(t *testing.T) {
			r := mmtelRig(t, cdivDoc("", rule("CFNRc", "<not-reachable/>", "tel:+15550103")))
			fwd := one(t, r.send(scscf, unreg(t, "u2"))).m
			resp, req := split(r.answer(fwd, code))
			if codes(req) != "ACK" || codes(resp) != strconv.Itoa(code) {
				t.Errorf("%d: requests %s, responses %s", code, codes(req), codes(resp))
			}
		})
	}
}

func TestCFNR(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := mmtelRig(t, cdivDoc("<NoReplyTimer>25</NoReplyTimer>", rule("CFNR", "<no-answer/>", "tel:+15550102")))
		fwd := one(t, r.send(scscf, termInvite(t, "r1", "Supported: 199\n"))).m
		ring, _ := split(r.answer(fwd, 180))
		servedTag := func() string { n, _ := sip.ParseNameAddr(ring[0].Get("To")); return n.Tag() }()
		time.Sleep(24 * time.Second)
		synctest.Wait()
		if r.drain() != nil {
			t.Fatal("something sent before the user's no reply timer (25 s)")
		}
		time.Sleep(time.Second + time.Millisecond)
		synctest.Wait()
		resp, req := split(r.drain())
		if codes(req) != "CANCEL,INVITE" || codes(resp) != "181" {
			t.Fatalf("at the timer: requests %s, responses %s", codes(req), codes(resp))
		}
		if req[0].Get("Reason") != "SIP;cause=408" {
			t.Errorf("CANCEL Reason %q", req[0].Get("Reason"))
		}
		inv := req[1]
		// No Reason in the served user's entry: the diversion follows the
		// timer, not a response.
		want := "<tel:" + servedNumber + ">;index=1|<sip:+15550102@ims.example.net;user=phone;cause=408>;index=1.1;mp=1"
		if hist(inv) != want {
			t.Errorf("History-Info %s", hist(inv))
		}
		r.answer(fwd, 487) // the cancelled branch: not passed on
		// §4.5.2.6.3 item 2 — an 18x from the diverted-to user without
		// P-Early-Media: a 199 on the served user's early dialog first.
		resp, _ = split(r.answer(inv, 180))
		if codes(resp) != "199,180" {
			t.Fatalf("after the new 180: %s", codes(resp))
		}
		if n, _ := sip.ParseNameAddr(resp[0].Get("To")); n.Tag() != servedTag {
			t.Errorf("199 To tag %q, want %q", n.Tag(), servedTag)
		}
		resp, _ = split(r.answer(inv, 200, "Contact", "<sip:c@192.0.2.99>"))
		if codes(resp) != "200" {
			t.Errorf("200: %s", codes(resp))
		}
	})
	synctest.Test(t, func(t *testing.T) { // the default timer; no rule: keeps ringing
		r := mmtelRig(t, cdivDoc("", rule("CFB", "<busy/>", "tel:+15550101")))
		fwd := one(t, r.send(scscf, termInvite(t, "r2", ""))).m
		r.answer(fwd, 180)
		time.Sleep(time.Minute)
		synctest.Wait()
		if out := r.drain(); len(out) != 0 {
			t.Errorf("sent %d messages without a no-answer rule", len(out))
		}
		r.answer(fwd, 487)
	})
}

// A 2xx from the served user that crosses the CANCEL is acknowledged and the
// dialog ended with BYE (§4.5.2.6.3 item 2; RFC 3261 §13.2.2.4).
func TestCFNRLate200(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := mmtelRig(t, cdivDoc("", rule("CFNR", "<no-answer/>", "tel:+15550102")))
		inv := termInvite(t, "l1", "Record-Route: <sip:192.0.2.20:6060;lr;orig>\n")
		fwd := one(t, r.send(scscf, inv)).m
		r.answer(fwd, 180)
		time.Sleep(20*time.Second + time.Millisecond)
		synctest.Wait()
		r.drain()
		_, req := split(r.answer(fwd, 200, "Contact", "<sip:served@192.0.2.98>",
			"Record-Route", "<sip:192.0.2.20:6060;lr;term>", "Record-Route", "<sip:192.0.2.20:6060;lr;orig>"))
		if codes(req) != "ACK,BYE" {
			t.Fatalf("after the late 200: %s", codes(req))
		}
		bye := req[1]
		if bye.RequestURI != "sip:served@192.0.2.98" || bye.Get("Reason") != "SIP;cause=408" ||
			bye.Get("Route") != "<sip:192.0.2.20:6060;lr;term>" {
			t.Errorf("BYE: %s", bye.Bytes())
		}
		if n, _, _ := bye.CSeq(); n != 2 {
			t.Errorf("BYE CSeq %d", n)
		}
		r.answer(bye, 200)
	})
}

// §4.5.2.6.1 — at the limit: 480 with a Warning.
func TestDiversionLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := mmtelRig(t, cdivDoc("", rule("CFU", "", "tel:+15550100")))
		var hi []string
		hi = append(hi, "History-Info: <sip:a@x>;index=1")
		idx := "1"
		for i := range 5 {
			idx += ".1"
			hi = append(hi, "History-Info: <sip:+1555010"+string(rune('0'+i))+"@x;user=phone;cause=302>;index="+idx)
		}
		res := code(t, r.send(scscf, termInvite(t, "d1", strings.Join(hi, "\n")+"\n")), 480)
		if res.Get("Warning") != `399 tas.ims.example.net "Too many diversions appeared"` {
			t.Errorf("Warning %q", res.Get("Warning"))
		}
		if r.tas.Counters.DivertRefused.Load() != 1 {
			t.Error("counter")
		}
	})
}

// §4.5.2.6.2.3 — the served user already last in History-Info: one entry
// added under it; and §4.5.2.7 — the stored History-Info added to a 180 that
// has none.
func TestServedUserLast(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := mmtelRig(t, cdivDoc("", rule("CFU", "", "sip:office@ims.example.net")))
		extra := "History-Info: <sip:+15550199@ims.example.net;user=phone>;index=1\n" +
			"History-Info: <sip:" + servedNumber + "@ims.example.net;user=phone;cause=302>;index=1.1;mp=1\n"
		_, req := split(r.send(scscf, termInvite(t, "s1", extra)))
		want := "<sip:+15550199@ims.example.net;user=phone>;index=1|<sip:" + servedNumber +
			"@ims.example.net;user=phone;cause=302>;index=1.1;mp=1|<sip:office@ims.example.net;cause=302>;index=1.1.1;mp=1.1"
		if len(req) != 1 || hist(req[0]) != want {
			t.Fatalf("History-Info\n %s\nwant\n %s", hist(req[0]), want)
		}
		resp, _ := split(r.answer(req[0], 180))
		if hist(resp[0]) != want {
			t.Errorf("180 History-Info %q", hist(resp[0]))
		}
	})
}

func TestMMTelPassOn(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := mmtelRig(t, cdivDoc("", rule("CFU", "", "tel:+15550100")))
		// The originating case and other methods are passed on unchanged.
		fwd := one(t, r.send(scscf, iscRequest(t, "INVITE", "tel:+15550188", "p1", "mmtel", "orig"))).m
		if fwd.RequestURI != "tel:+15550188" {
			t.Errorf("orig: %s", fwd.RequestURI)
		}
		fwd = one(t, r.send(scscf, iscRequest(t, "MESSAGE", "tel:"+servedNumber, "p2", "mmtel", "term"))).m
		if fwd.RequestURI != "tel:"+servedNumber {
			t.Errorf("MESSAGE: %s", fwd.RequestURI)
		}
		// RFC 7090 — a PSAP callback is not diverted.
		fwd = one(t, r.send(scscf, termInvite(t, "p3", "Priority: psap-callback\n"))).m
		if fwd.RequestURI != "tel:"+servedNumber {
			t.Errorf("PSAP callback diverted: %s", fwd.RequestURI)
		}
	})
	synctest.Test(t, func(t *testing.T) { // no document: passed on
		r := mmtelRig(t, "")
		fwd := one(t, r.send(scscf, termInvite(t, "p4", ""))).m
		if fwd.RequestURI != "tel:"+servedNumber {
			t.Errorf("no settings: %s", fwd.RequestURI)
		}
		r.answer(fwd, 486)
	})
	synctest.Test(t, func(t *testing.T) { // the module off: 503
		r := newRig(t, testSettings(t, ""))
		code(t, r.send(scscf, termInvite(t, "p5", "")), 503)
	})
}

// §4.9.1.3 media — the SDP offer decides between rules.
func TestCDIVMedia(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := mmtelRig(t, cdivDoc("", rule("video", "<media>video</media>", "tel:+15550110")+rule("audio", "<media>audio</media>", "tel:+15550111")))
		sdpBody := "v=0\r\no=- 1 1 IN IP4 192.0.2.5\r\ns=-\r\nc=IN IP4 192.0.2.5\r\nt=0 0\r\nm=audio 4000 RTP/AVP 0\r\n"
		m := termInvite(t, "m1", "Content-Type: application/sdp\n")
		m.Body = []byte(sdpBody)
		m.Set("Content-Length", strconv.Itoa(len(sdpBody)))
		_, req := split(r.send(scscf, m))
		if len(req) != 1 || !strings.HasPrefix(req[0].RequestURI, "sip:+15550111@") {
			t.Errorf("audio offer: %v", codes(req))
		}
	})
}

// drain returns what was sent since the last call, 100 Trying left out.
func (r *rig) drain() []sent {
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []sent
	for _, s := range r.out {
		if s.m.StatusCode != 100 {
			out = append(out, s)
		}
	}
	r.out = nil
	return out
}

func FuzzDivertHistory(f *testing.F) {
	f.Add("tel:+00001234266", "<sip:+00001234266@x;user=phone;cause=302>;index=1.1;mp=1", "SIP;cause=486")
	f.Add("sip:x@y", "", "")
	f.Fuzz(func(t *testing.T, ruri, hi, reason string) {
		if _, err := sip.ParseURI(ruri); err != nil {
			return // the proxy core answers 400 before a module sees it
		}
		m := &sip.Message{Method: "INVITE", RequestURI: ruri}
		if hi != "" {
			m.Add("History-Info", hi)
		}
		before, _ := m.List("History-Info")
		c := &divCall{ms: &MMTelSettings{HomeDomain: "ims.example.net"}, served: "sip:" + servedNumber + "@x"}
		key, _ := store.Key(c.served)
		edit := func(u string) string { return c.servedEntry(u, reason, 0) }
		if !divertHistory(m, key, "sip:+1@ims.example.net;user=phone;cause=302", edit) {
			if after, _ := m.List("History-Info"); len(after) != len(before) {
				t.Fatal("entries changed after a refusal")
			}
			return
		}
		l, err := m.List("History-Info")
		if err != nil || len(l) < 2 {
			t.Fatalf("%d entries, %v", len(l), err)
		}
		for _, e := range l {
			n, err := sip.ParseNameAddr(e)
			if idx, _ := n.Params.Get("index"); err != nil || !validIndex(idx) {
				t.Fatalf("entry %q in %q", e, l)
			}
		}
		if cdiv.Count(l) < cdiv.Count(before)+1 {
			t.Fatalf("the diversion is not counted: %q", l)
		}
	})
}

// TryCDIV gives the same answer as a call would.
func TestTryCDIV(t *testing.T) {
	doc := cdivDoc("<NoReplyTimer>30</NoReplyTimer>",
		rule("CFB", "<busy/>", "tel:+15550111")+rule("CFNR", "<no-answer/>", "tel:+15550122"))
	r := mmtelRig(t, doc)
	user := servedIdentity
	for _, c := range []struct {
		ev         simservs.Event
		rule, ruri string
		timer      int
	}{
		{simservs.Setup, "", "", 30},
		{simservs.Busy, "CFB", "sip:+15550111@ims.example.net;user=phone;cause=486", 0},
		{simservs.NoAnswer, "CFNR", "sip:+15550122@ims.example.net;user=phone;cause=408", 0},
		{simservs.NotReachable, "", "", 0},
	} {
		tr, err := r.tas.TryCDIV(user, simservs.Call{Event: c.ev})
		if err != nil || !tr.Found || tr.Rule != c.rule || tr.RequestURI != c.ruri || tr.NoReplyTimer != c.timer {
			t.Errorf("%v: %+v %v", c.ev, tr, err)
		}
	}
	if tr, _ := r.tas.TryCDIV("tel:+19999999999", simservs.Call{}); tr.Found || tr.Note == "" {
		t.Errorf("unknown user: %+v", tr)
	}
}

const vmURI = "sip:voicemail@vm.ims.example.net"

// vmRig is mmtelRig with a voicemail system and every default condition.
func vmRig(t *testing.T, doc string, overLimit bool) *rig {
	t.Helper()
	r := mmtelRig(t, doc)
	set := *r.tas.cfg()
	ms := *set.MMTel
	v, err := cdiv.VoicemailConfig{URI: vmURI, Defaults: simservs.DefaultConditions,
		OverLimit: map[bool]string{true: "allow", false: "reject"}[overLimit]}.Settings(ms.HomeDomain)
	if err != nil {
		t.Fatal(err)
	}
	ms.Voicemail = v
	set.MMTel = &ms
	r.tas.Apply(set)
	return r
}

// A user who calls their own number reaches voicemail, as their own call and not
// as a forwarded one (mmtel.voicemail.own_number).
func TestVoicemailOwnNumber(t *testing.T) {
	const alice = "sip:alice@" + home
	for name, c := range map[string]struct {
		off               bool
		ruri, served, pai string
		doc, want         string // want: the Request-URI sent on; "": as it came
	}{
		"own number":            {ruri: "tel:" + servedNumber, want: vmURI},
		"own number, SIP":       {ruri: "sip:" + servedNumber + "@" + home + ";user=phone", want: vmURI},
		"another number":        {ruri: "tel:+15550177"},
		"switched off":          {off: true, ruri: "tel:" + servedNumber},
		"known by a name":       {ruri: "tel:" + servedNumber, served: alice, pai: "<" + alice + ">, <tel:" + servedNumber + ">", want: vmURI},
		"name, another number":  {ruri: "tel:+15550177", served: alice, pai: "<" + alice + ">, <tel:" + servedNumber + ">"},
		"local number, no rule": {ruri: "tel:5550100;phone-context=" + home},
		"all outgoing barred":   {ruri: "tel:" + servedNumber, doc: ocbDoc("", barRule("BAOC", "", "false")), want: "603"},
	} {
		synctest.Test(t, func(t *testing.T) {
			r := vmRig(t, "", false)
			if c.doc != "" {
				r = withVoicemail(t, cbRig(t, c.doc))
			}
			set := *r.tas.cfg()
			ms := *set.MMTel
			ms.Voicemail.OwnNumber = !c.off
			set.MMTel = &ms
			r.tas.Apply(set)
			m := outInvite(t, c.ruri, "own")
			if c.served == "" {
				c.served, c.pai = "sip:"+servedNumber+"@"+home+";user=phone", "<tel:"+servedNumber+">"
			}
			m.Set("P-Served-User", "<"+c.served+">;sescase=orig;regstate=reg")
			m.Set("P-Asserted-Identity", c.pai)
			resp, req := split(r.send(scscf, m))
			if c.want == "603" {
				if codes(append(resp, req...)) != "603" {
					t.Errorf("%s: %s", name, codes(append(resp, req...)))
				}
				return
			}
			if c.want == "" {
				c.want = c.ruri
			}
			if len(req) != 1 || req[0].RequestURI != c.want || req[0].Get("History-Info") != "" {
				t.Errorf("%s: %v", name, req)
			}
		})
	}
}

// A user with no settings of their own gets the operator's voicemail default
// on busy (docs/plans/m2-voicemail.md T2): cause=486 (RFC 4458 §2) and the
// History-Info Asterisk reads the mailbox from.
func TestVoicemailDefault(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := vmRig(t, "", false)
		fwd := one(t, r.send(scscf, termInvite(t, "v1", ""))).m
		if fwd.RequestURI != "tel:"+servedNumber {
			t.Fatalf("first INVITE changed: %s", fwd.RequestURI)
		}
		_, req := split(r.answer(fwd, 486))
		if codes(req) != "ACK,INVITE" {
			t.Fatalf("after 486: %s", codes(req))
		}
		inv := req[1]
		if inv.RequestURI != vmURI+";cause=486" {
			t.Errorf("Request-URI %q", inv.RequestURI)
		}
		if h := hist(inv); !strings.HasPrefix(h, "<sip:"+servedNumber+"@ims.example.net;user=phone?Reason=SIP%3Bcause%3D486>;index=1|") {
			t.Errorf("History-Info %s", h)
		}
	})
}

// The user's own busy rule wins over the default.
func TestVoicemailUserFirst(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := vmRig(t, cdivDoc("", rule("CFB", "<busy/>", "tel:+15550101")), false)
		fwd := one(t, r.send(scscf, termInvite(t, "v2", ""))).m
		_, req := split(r.answer(fwd, 486))
		if len(req) != 2 || req[1].RequestURI != "sip:+15550101@ims.example.net;user=phone;cause=486" {
			t.Fatalf("after 486: %s", codes(req))
		}
	})
}

// TS 24.604 §4.5.2.6.1 — past the limit, a diversion to voicemail is allowed
// by operator policy (over_limit: allow) and refused otherwise.
func TestVoicemailOverLimit(t *testing.T) {
	hi := []string{"History-Info: <sip:a@x>;index=1"}
	idx := "1"
	for i := range 5 {
		idx += ".1"
		hi = append(hi, "History-Info: <sip:+1555010"+string(rune('0'+i))+"@x;user=phone;cause=302>;index="+idx)
	}
	extra := strings.Join(hi, "\n") + "\n"
	doc := cdivDoc("", rule("CFU", "", vmURI))
	synctest.Test(t, func(t *testing.T) {
		r := vmRig(t, doc, true)
		_, req := split(r.send(scscf, termInvite(t, "v3", extra)))
		if len(req) != 1 || req[0].RequestURI != vmURI+";cause=302" {
			t.Fatalf("allow: %s", codes(req))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		r := vmRig(t, doc, false)
		code(t, r.send(scscf, termInvite(t, "v4", extra)), 480)
	})
	synctest.Test(t, func(t *testing.T) { // allow is for voicemail only
		r := vmRig(t, cdivDoc("", rule("CFU", "", "tel:+15550100")), true)
		code(t, r.send(scscf, termInvite(t, "v5", extra)), 480)
	})
}

func TestTryCDIVVoicemail(t *testing.T) {
	r := vmRig(t, cdivDoc("", rule("CFB", "<busy/>", "tel:+15550111")), false)
	user := servedIdentity
	tr, err := r.tas.TryCDIV(user, simservs.Call{Event: simservs.Busy})
	if err != nil || !tr.Found || tr.Default || tr.Rule != "CFB" {
		t.Errorf("busy: %+v %v", tr, err)
	}
	tr, err = r.tas.TryCDIV(user, simservs.Call{Event: simservs.NoAnswer})
	if err != nil || !tr.Default || tr.RequestURI != vmURI+";cause=408" {
		t.Errorf("no-answer: %+v %v", tr, err)
	}
	tr, err = r.tas.TryCDIV("tel:+19999999999", simservs.Call{Event: simservs.Busy})
	if err != nil || tr.Found || !tr.Default || tr.RequestURI != vmURI+";cause=486" {
		t.Errorf("user with no settings: %+v %v", tr, err)
	}
}

// mmtel.voicemail.target: the mailbox in the Request-URI and in the
// History-Info entry of the voicemail system (RFC 4458 §2.1; RFC 7044: the
// hi-targeted-to-uri is the Request-URI sent).
func TestVoicemailTargetParam(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := vmRig(t, "", false)
		set := *r.tas.cfg()
		ms := *set.MMTel
		ms.Voicemail.Target = "number"
		set.MMTel = &ms
		r.tas.Apply(set)
		fwd := one(t, r.send(scscf, termInvite(t, "v6", ""))).m
		_, req := split(r.answer(fwd, 486))
		if len(req) != 2 {
			t.Fatalf("after 486: %s", codes(req))
		}
		want := vmURI + ";cause=486;target=" + servedNumber
		if req[1].RequestURI != want || !strings.HasSuffix(hist(req[1]), "<"+want+">;index=1.1;mp=1") {
			t.Errorf("%s\n%s", req[1].RequestURI, hist(req[1]))
		}
	})
}

// withVoicemail is r with the voicemail defaults on (as vmRig).
func withVoicemail(t *testing.T, r *rig) *rig {
	t.Helper()
	set := *r.tas.cfg()
	ms := *set.MMTel
	v, err := cdiv.VoicemailConfig{URI: vmURI, Defaults: simservs.DefaultConditions, OverLimit: "reject"}.Settings(ms.HomeDomain)
	if err != nil {
		t.Fatal(err)
	}
	ms.Voicemail = v
	set.MMTel = &ms
	r.tas.Apply(set)
	return r
}

// mmtelData is an MMTelServices document with the user's CDIV rules and an
// operator part (TS 29.364 §7.2.8.2).
func mmtelData(rules, operator string) []byte {
	return []byte(`<MMTelServices xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">` +
		`<complete-communication-diversion><communication-diversion active="true"><cp:ruleset>` + rules +
		`</cp:ruleset></communication-diversion>` + operator + `</complete-communication-diversion></MMTelServices>`)
}

// TS 29.364 §7.2.8.2.1: authorized="false" — no forwarding, not even the
// voicemail defaults.
func TestCDIVNotAuthorized(t *testing.T) {
	hss := store.NewMemoryHSS()
	hss.Set(servedIdentity, mmtelData(rule("CFB", "<busy/>", "tel:+15550111"),
		`<operator-communication-diversion authorized="false"/>`))
	r := withVoicemail(t, mmtelRigHSS(t, hss, ""))
	tr, err := r.tas.TryCDIV(servedIdentity, simservs.Call{Event: simservs.Busy})
	if err != nil || tr.Rule != "" || tr.RequestURI != "" || !strings.Contains(tr.Note, "not authorized") {
		t.Errorf("busy: %+v %v", tr, err)
	}
	synctest.Test(t, func(t *testing.T) {
		r := withVoicemail(t, mmtelRigHSS(t, hss, ""))
		fwd := one(t, r.send(scscf, termInvite(t, "na1", ""))).m
		resp, req := split(r.answer(fwd, 486))
		if len(req) != 1 || codes(resp) != "486" { // the ACK, and 486 back to the S-CSCF
			t.Errorf("after 486: %s / %s", codes(req), codes(resp))
		}
	})
}

// With authorized_when_absent off, a user with no operator part gets no
// forwarding (decision 1a).
func TestCDIVAuthorizedWhenAbsentOff(t *testing.T) {
	r := withVoicemail(t, mmtelRig(t, cdivDoc("", rule("CFB", "<busy/>", "tel:+15550111"))))
	set := *r.tas.cfg()
	ms := *set.MMTel
	ms.CDIV.AuthorizedWhenAbsent = false
	set.MMTel = &ms
	r.tas.Apply(set)
	// The TAS wrote a nil operator part with authorized="true": still allowed.
	if tr, _ := r.tas.TryCDIV(servedIdentity, simservs.Call{Event: simservs.Busy}); tr.Rule != "CFB" {
		t.Errorf("TAS-written operator part: %+v", tr)
	}
	// A user with no data at all: nothing.
	if tr, _ := r.tas.TryCDIV("sip:+15550999@"+home, simservs.Call{Event: simservs.Busy}); tr.Rule != "" || !strings.Contains(tr.Note, "not authorized") {
		t.Errorf("no data: %+v", tr)
	}
}

// Decision 1b: the operator's per-user values replace mmtel.cdiv; the user's
// own NoReplyTimer still comes first.
func TestCDIVOperatorValues(t *testing.T) {
	op := `<operator-communication-diversion authorized="true">` +
		`<communication-retention-on-invocation>clear-communication-on-invocation-of-diversion</communication-retention-on-invocation>` +
		`<retention-when-diverting-rejected-at-diverted-to-user>no-action-at-diverting-user</retention-when-diverting-rejected-at-diverted-to-user>` +
		`<total-number-of-diversions-for-each-communication>2</total-number-of-diversions-for-each-communication>` +
		`<cdiv-indication-timer>0</cdiv-indication-timer>` +
		`<communication-forwarding-on-no-reply-timer>40</communication-forwarding-on-no-reply-timer>` +
		`</operator-communication-diversion>`
	hss := store.NewMemoryHSS()
	hss.Set(servedIdentity, mmtelData(rule("CFNR", "<no-answer/>", "tel:+15550122"), op))
	r := mmtelRigHSS(t, hss, "")
	if tr, err := r.tas.TryCDIV(servedIdentity, simservs.Call{Event: simservs.Setup}); err != nil || tr.NoReplyTimer != 40 {
		t.Errorf("operator no-reply timer: %+v %v", tr, err)
	}
	ms := r.tas.cfg().MMTel
	d, _ := r.tas.store.Get(t.Context(), servedIdentity)
	if max, nr := (userSettings{operator: d.Operator}).limits(ms); max != 2 || nr != 40*time.Second {
		t.Errorf("limits = %d %v", max, nr)
	}
	// Out of range for the TAS (TS 22.082 §1.4.6: 1 to 5): mmtel.cdiv applies.
	if max, _ := (userSettings{operator: simservs.Operator{MaxDiversions: 9}}).limits(ms); max != ms.CDIV.MaxDiversions {
		t.Errorf("limit 9 used: %d", max)
	}
}

// Decision 2: with the HSS out of reach, the call goes on as for a user with
// no settings (the voicemail defaults), and it is counted.
func TestCDIVHSSDown(t *testing.T) {
	hss := store.NewMemoryHSS()
	r := withVoicemail(t, mmtelRigHSS(t, hss, cdivDoc("", rule("CFB", "<busy/>", "tel:+15550111"))))
	r.tas.store.Wait()
	// A fresh store, so nothing is held, then the HSS goes away.
	r.tas.UseStore(store.New(hss, true, r.tas.log))
	hss.Down = true
	tr, err := r.tas.TryCDIV(servedIdentity, simservs.Call{Event: simservs.Busy})
	if err != nil || !tr.Default || tr.RequestURI != vmURI+";cause=486" {
		t.Errorf("busy: %+v %v", tr, err)
	}
	if n := r.tas.Counters.HSSUnavailable.Load(); n != 1 {
		t.Errorf("counted %d", n)
	}
}

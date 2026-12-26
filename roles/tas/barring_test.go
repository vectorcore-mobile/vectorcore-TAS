package tas

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/roles/tas/announce"
	"vectorcore-tas/roles/tas/store"
)

// cbDoc is a simservs document with incoming barring rules, and other
// services' elements before it (e.g. communication-diversion).
func cbDoc(other, icbRules string) string {
	return `<?xml version="1.0" encoding="UTF-8"?>
<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">` + other +
		`<incoming-communication-barring active="true"><cp:ruleset>` + icbRules + `</cp:ruleset></incoming-communication-barring></simservs>`
}

func barRule(id, conds, allow string) string {
	return `<cp:rule id="` + id + `"><cp:conditions>` + conds + `</cp:conditions><cp:actions><allow>` + allow +
		`</allow></cp:actions></cp:rule>`
}

// cbRig is mmtelRig with the served user's barring stored.
func cbRig(t *testing.T, doc string) *rig {
	t.Helper()
	set := testSettings(t, testRules)
	set.MMTel = testMMTel()
	set.MMTel.Barring.AuthorizedWhenAbsent = true
	set.MMTel.Barring.Emergency = testEmergency
	set.MMTel.Barring.Home = testHome
	r := newRig(t, set)
	st := store.New(store.NewMemoryHSS(), true, r.tas.log)
	st.SetBarringAuthorizeAbsent(true)
	if _, err := st.Put(context.Background(), servedIdentity, []byte(doc), ""); err != nil {
		t.Fatal(err)
	}
	r.tas.UseStore(st)
	r.tas.Attach(r.l, r)
	return r
}

// TS 24.611 §4.5.2.6.1: barred → 603, and nothing is sent on.
func TestICBAll(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := cbRig(t, cbDoc("", barRule("BAIC", "", "false")))
		resp, req := split(r.send(scscf, termInvite(t, "b1", "")))
		if len(req) != 0 || codes(resp) != "603" {
			t.Fatalf("%s / %s", codes(resp), codes(req))
		}
		if r.tas.Counters.ICBRejected.Load() != 1 {
			t.Error("not counted")
		}
	})
}

// §4.5.2.6.2: ACR — P-Asserted-Identity with Privacy id → 433; without
// Privacy, or without P-Asserted-Identity, the call goes on.
func TestACR(t *testing.T) {
	doc := cbDoc("", barRule("ACR", "<anonymous/>", "false"))
	for _, c := range []struct {
		name, extra string
		want        string
	}{
		{"privacy id", "Privacy: id\n", "433"},
		{"privacy header;user", "Privacy: header;user\n", "433"},
		{"no privacy", "", "INVITE"},
		{"privacy none", "Privacy: none\n", "INVITE"},
	} {
		synctest.Test(t, func(t *testing.T) {
			r := cbRig(t, doc)
			resp, req := split(r.send(scscf, termInvite(t, "a1", c.extra)))
			if got := codes(append(resp, req...)); got != c.want {
				t.Errorf("%s: %s", c.name, got)
			}
		})
	}
	// Without P-Asserted-Identity: "In all other cases the communication
	// proceeds normally".
	m := termInvite(t, "a2", "Privacy: id\n")
	m.Del("P-Asserted-Identity")
	if anonymousForACR(m) {
		t.Error("no P-Asserted-Identity counted as anonymous")
	}
}

// §4.6.7: ICB before CDIV.
func TestICBBeforeCDIV(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		cfu := `<communication-diversion active="true"><cp:ruleset>` + rule("CFU", "", "tel:+15550111") + `</cp:ruleset></communication-diversion>`
		r := cbRig(t, cbDoc(cfu, barRule("BAIC", "", "false")))
		resp, req := split(r.send(scscf, termInvite(t, "c1", "")))
		if len(req) != 0 || codes(resp) != "603" || r.tas.Counters.Diverted.Load() != 0 {
			t.Errorf("%s / %s", codes(resp), codes(req))
		}
	})
}

// cp:identity against P-Asserted-Identity (or From), numbers by their digits;
// an allow rule wins (§4.9.1.3).
func TestICBIdentity(t *testing.T) {
	block := barRule("block", `<cp:identity><cp:one id="tel:+1-555-0177"/></cp:identity>`, "false")
	for _, c := range []struct {
		name, doc, extra, want string
	}{
		{"blocked caller (P-Asserted-Identity sip:+15550177@…)", cbDoc("", block), "", "603"},
		{"other caller", cbDoc("", barRule("block", `<cp:identity><cp:one id="tel:+15550199"/></cp:identity>`, "false")), "", "INVITE"},
		{"by domain", cbDoc("", barRule("dom", `<cp:identity><cp:many domain="IMS.example.net"/></cp:identity>`, "false")), "", "603"},
		{"all but one: allow wins", cbDoc("", barRule("BAIC", "", "false")+
			barRule("friend", `<cp:identity><cp:one id="sip:+15550177@ims.example.net"/></cp:identity>`, "true")), "", "INVITE"},
	} {
		synctest.Test(t, func(t *testing.T) {
			r := cbRig(t, c.doc)
			resp, req := split(r.send(scscf, termInvite(t, "i1", c.extra)))
			if got := codes(append(resp, req...)); got != c.want {
				t.Errorf("%s: %s", c.name, got)
			}
		})
	}
}

// communication-diverted: History-Info with a diversion cause.
func TestICBDiverted(t *testing.T) {
	doc := cbDoc("", barRule("no-fwd", "<communication-diverted/>", "false"))
	synctest.Test(t, func(t *testing.T) {
		r := cbRig(t, doc)
		hi := "History-Info: <sip:+15550188@ims.example.net;user=phone>;index=1\n" +
			"History-Info: <sip:" + servedNumber + "@ims.example.net;user=phone;cause=302>;index=1.1;mp=1\n"
		if resp, _ := split(r.send(scscf, termInvite(t, "d1", hi))); codes(resp) != "603" {
			t.Errorf("diverted: %s", codes(resp))
		}
		if resp, req := split(r.send(scscf, termInvite(t, "d2", ""))); codes(append(resp, req...)) != "INVITE" {
			t.Errorf("direct: %s", codes(append(resp, req...)))
		}
	})
}

// §4.5.2.6.1: PSAP callbacks are not barred (local policy, RFC 7090).
func TestICBPSAPCallback(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := cbRig(t, cbDoc("", barRule("BAIC", "", "false")))
		_, req := split(r.send(scscf, termInvite(t, "p1", "Priority: psap-callback\n")))
		if codes(req) != "INVITE" {
			t.Errorf("%s", codes(req))
		}
	})
}

// TS 29.364 §7.2.11.2.1: the operator has not authorized incoming barring:
// the user's rules do not apply; inactive barring bars nothing either.
func TestICBNotAuthorizedOrInactive(t *testing.T) {
	hss := store.NewMemoryHSS()
	hss.Set(servedIdentity, []byte(`<MMTelServices xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">`+
		`<complete-communication-barring><incoming-communication-barring><cp:ruleset>`+barRule("BAIC", "", "false")+
		`</cp:ruleset></incoming-communication-barring><outgoing-communication-barring/>`+
		`<operator-incoming-communication-barring authorized="false"/><operator-outgoing-communication-barring authorized="true"/>`+
		`</complete-communication-barring></MMTelServices>`))
	synctest.Test(t, func(t *testing.T) {
		r := mmtelRigHSS(t, hss, "")
		if _, req := split(r.send(scscf, termInvite(t, "n1", ""))); codes(req) != "INVITE" {
			t.Errorf("not authorized: %s", codes(req))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		doc := strings.Replace(cbDoc("", barRule("BAIC", "", "false")), `active="true"`, `active="false"`, 1)
		r := cbRig(t, doc)
		if _, req := split(r.send(scscf, termInvite(t, "n2", ""))); codes(req) != "INVITE" {
			t.Errorf("inactive: %s", codes(req))
		}
	})
}

var testEmergency = Emergency{Numbers: []string{"911", "112"}, URNs: []string{"urn:service:sos"}}

// ocbDoc is a simservs document with outgoing barring rules.
func ocbDoc(other, rules string) string {
	return strings.ReplaceAll(cbDoc(other, rules), "incoming-communication-barring", "outgoing-communication-barring")
}

func outInvite(t testing.TB, ruri, branch string) *sip.Message {
	return iscRequest(t, "INVITE", ruri, branch, "mmtel", "orig")
}

// TS 24.611 §4.5.2.4.1: OCB → 603; emergency destinations always go on;
// cp:identity is matched against the Request-URI, not To.
func TestOCB(t *testing.T) {
	baoc := ocbDoc("", barRule("BAOC", "", "false"))
	block := ocbDoc("", barRule("block", `<cp:identity><cp:one id="tel:+1-555-0177"/></cp:identity>`, "false"))
	for _, c := range []struct{ name, doc, ruri, want string }{
		{"all barred", baoc, "tel:+15550177", "603"},
		{"emergency number", baoc, "tel:911;phone-context=" + home, "INVITE"},
		{"emergency number, SIP", baoc, "sip:911@" + home + ";user=phone", "INVITE"},
		{"emergency URN", baoc, "urn:service:sos", "INVITE"},
		{"emergency sub-service", baoc, "urn:service:SOS.fire", "INVITE"},
		{"longer number starting with 911", baoc, "tel:9115550100;phone-context=" + home, "603"},
		{"blocked number", block, "sip:+15550177@" + home + ";user=phone", "603"},
		{"other number", block, "tel:+15550178", "INVITE"},
		{"incoming barring only", cbDoc("", barRule("BAIC", "", "false")), "tel:+15550177", "INVITE"},
		{"allow rule wins", ocbDoc("", barRule("BAOC", "", "false")+
			barRule("ok", `<cp:identity><cp:one id="tel:+15550177"/></cp:identity>`, "true")), "tel:+15550177", "INVITE"},
	} {
		synctest.Test(t, func(t *testing.T) {
			r := cbRig(t, c.doc)
			resp, req := split(r.send(scscf, outInvite(t, c.ruri, "o1")))
			if got := codes(append(resp, req...)); got != c.want {
				t.Errorf("%s: %s", c.name, got)
			}
			if n := r.tas.Counters.OCBRejected.Load(); (n == 1) != (c.want == "603") {
				t.Errorf("%s: counted %d", c.name, n)
			}
		})
	}
	// To names an allowed number, the Request-URI another: barred.
	synctest.Test(t, func(t *testing.T) {
		r := cbRig(t, ocbDoc("", barRule("BAOC", "", "false")+
			barRule("ok", `<cp:identity><cp:one id="tel:+15550177"/></cp:identity>`, "true")))
		m := outInvite(t, "tel:+15550199", "o2")
		m.Set("To", "<tel:+15550177>")
		if resp, req := split(r.send(scscf, m)); codes(append(resp, req...)) != "603" {
			t.Errorf("To: %s", codes(append(resp, req...)))
		}
	})
}

// The refusal says why, for the announcements module, only while that is on.
func TestOCBMark(t *testing.T) {
	for _, on := range []bool{false, true} {
		synctest.Test(t, func(t *testing.T) {
			r := cbRig(t, ocbDoc("", barRule("BAOC", "", "false")))
			want := ""
			if on {
				r.tas.announce.Store(new(announce.Service))
				want = "399 " + r.tas.cfg().warnAgent() + ` "outgoing-barred"`
			}
			resp, _ := split(r.send(scscf, outInvite(t, "tel:+15550177", "o9")))
			if m := resp[len(resp)-1]; m.StatusCode != 603 || m.Get("Warning") != want {
				t.Errorf("%d %q, want %q", m.StatusCode, m.Get("Warning"), want)
			}
		})
	}
}

// An emergency call does not wait for, or depend on, the HSS.
func TestOCBEmergencyHSSDown(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := cbRig(t, ocbDoc("", barRule("BAOC", "", "false")))
		hss := store.NewMemoryHSS()
		hss.Down = true
		r.tas.UseStore(store.New(hss, true, r.tas.log))
		if _, req := split(r.send(scscf, outInvite(t, "tel:911;phone-context="+home, "e1"))); codes(req) != "INVITE" {
			t.Errorf("%s", codes(req))
		}
		if r.tas.Counters.HSSUnavailable.Load() != 0 {
			t.Error("the HSS was asked")
		}
	})
}

// §4.6.7: OCB on the target of the user's own forwarding, at setup and after
// a busy answer.
func TestOCBForwardingTarget(t *testing.T) {
	cd := func(id, cond string) string {
		return `<communication-diversion active="true"><cp:ruleset>` + rule(id, cond, "tel:+15550111") + `</cp:ruleset></communication-diversion>`
	}
	baoc := barRule("BAOC", "", "false")
	synctest.Test(t, func(t *testing.T) {
		r := cbRig(t, ocbDoc(cd("CFU", ""), baoc))
		resp, req := split(r.send(scscf, termInvite(t, "t1", "")))
		if len(req) != 0 || codes(resp) != "603" || resp[0].Get("Warning") != "" || r.tas.Counters.Diverted.Load() != 0 {
			t.Errorf("CFU: %s / %s", codes(resp), codes(req))
		}
	})
	synctest.Test(t, func(t *testing.T) {
		r := cbRig(t, ocbDoc(cd("CFB", "<busy/>"), baoc))
		_, req := split(r.send(scscf, termInvite(t, "t2", "")))
		if codes(req) != "INVITE" {
			t.Fatalf("setup: %s", codes(req))
		}
		resp, req := split(r.answer(req[0], 486))
		if codes(resp) != "603" || strings.Contains(codes(req), "INVITE") {
			t.Errorf("CFB: %s / %s", codes(resp), codes(req))
		}
	})
	// The operator's voicemail stays reachable.
	synctest.Test(t, func(t *testing.T) {
		r := withVoicemail(t, cbRig(t, ocbDoc("", baoc)))
		_, req := split(r.send(scscf, termInvite(t, "t3", "")))
		if codes(req) != "INVITE" {
			t.Fatalf("setup: %s", codes(req))
		}
		if _, req = split(r.answer(req[0], 486)); !strings.Contains(codes(req), "INVITE") {
			t.Errorf("voicemail: %s", codes(req))
		}
	})
}

var testHome = Home{CountryCode: "1", InternationalPrefixes: []string{"011"}}

// TS 24.611 §4.9.1.4 international; all of +1 is home (m2.4 decision 5).
func TestInternational(t *testing.T) {
	for uri, want := range map[string]bool{
		"tel:+15550177":                                 false,
		"tel:+1-876-555-0100":                           false, // Caribbean, +1
		"tel:+442079460000":                             true,
		"tel:+44-20-7946-0000":                          true,
		"sip:+442079460000@" + home + ";user=phone":     true,
		"sip:+442079460000@" + home:                     false, // not a telephone number without user=phone
		"sip:alice@example.org":                         false,
		"tel:011442079460000;phone-context=" + home:     true,
		"tel:01115550100;phone-context=" + home:         false, // 011 1: home
		"sip:011442079460000@" + home + ";user=phone":   true,
		"tel:5550100;phone-context=" + home:             false,
		"tel:411;phone-context=" + home:                 false,
		"tel:79460000;phone-context=+44-20":             true,
		"tel:5550100;phone-context=+1212":               false,
		"sip:79460000;phone-context=+4420@h;user=phone": true,
		"urn:service:sos":                               false,
		"tel:":                                          false,
	} {
		if got := testHome.International(uri); got != want {
			t.Errorf("%s: %v", uri, got)
		}
	}
}

// Barring of outgoing international calls (IR.92 table 2.1 BOIC, BOIC-exHC),
// for the user's own calls and their forwarding target; "when roaming" bars
// nothing while roaming is unknown.
func TestOCBInternational(t *testing.T) {
	for _, c := range []struct{ conds, ruri, want string }{
		{"<international/>", "tel:+442079460000", "603"},
		{"<international/>", "tel:+15550177", "INVITE"},
		{"<international-exHC/>", "tel:+442079460000", "603"},
		{"<roaming/><international/>", "tel:+442079460000", "INVITE"},
		{"<rule-deactivated/><international/>", "tel:+442079460000", "INVITE"},
	} {
		synctest.Test(t, func(t *testing.T) {
			r := cbRig(t, ocbDoc("", barRule("r", c.conds, "false")))
			resp, req := split(r.send(scscf, outInvite(t, c.ruri, "x1")))
			if got := codes(append(resp, req...)); got != c.want {
				t.Errorf("%s %s: %s", c.conds, c.ruri, got)
			}
		})
	}
	synctest.Test(t, func(t *testing.T) {
		cfu := `<communication-diversion active="true"><cp:ruleset>` + rule("CFU", "", "tel:+442079460000") + `</cp:ruleset></communication-diversion>`
		r := cbRig(t, ocbDoc(cfu, barRule("BOIC", "<international/>", "false")))
		if resp, req := split(r.send(scscf, termInvite(t, "x2", ""))); len(req) != 0 || codes(resp) != "603" {
			t.Errorf("CFU abroad: %s / %s", codes(resp), codes(req))
		}
	})
}

// Request-URIs come from phones: reading them must not fail.
func FuzzInternational(f *testing.F) {
	for _, s := range []string{"tel:+44", "tel:1;phone-context=+4", "sip:+1;x=%zz@h;user=phone", "urn:service:sos.fire", "tel:;"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		testHome.International(s)
		testEmergency.Match(s)
		partyOf([]string{"<" + s + ">"})
	})
}

// TryBarring answers as a real call would.
func TestTryBarring(t *testing.T) {
	rules := func(r string) string { return "<cp:ruleset>" + r + "</cp:ruleset>" }
	doc := `<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">` +
		`<incoming-communication-barring>` + rules(barRule("ACR", "<anonymous/>", "false")+
		barRule("block", `<cp:identity><cp:one id="tel:+15550177"/></cp:identity>`, "false")) + `</incoming-communication-barring>` +
		`<outgoing-communication-barring>` + rules(barRule("BOIC", "<international/>", "false")) + `</outgoing-communication-barring></simservs>`
	r := cbRig(t, doc)
	for _, c := range []struct {
		call BarringTry
		code int
		rule string
		uri  string
	}{
		{BarringTry{Party: "tel:+15550177"}, 603, "block", ""},
		{BarringTry{Party: "tel:+15550178"}, 0, "", ""},
		{BarringTry{Party: "tel:+15550178", Anonymous: true}, 433, "ACR", ""},
		{BarringTry{Anonymous: true}, 0, "", ""},
		{BarringTry{Outgoing: true, Party: "+44 20 7946 0000"}, 603, "BOIC", "tel:+442079460000"},
		{BarringTry{Outgoing: true, Party: "011442079460000"}, 603, "BOIC", "tel:011442079460000;phone-context=ims.example.net"},
		{BarringTry{Outgoing: true, Party: "tel:+15550177"}, 0, "", "tel:+15550177"},
		{BarringTry{Outgoing: true, Party: "911"}, 0, "", "tel:911;phone-context=ims.example.net"},
	} {
		tr, err := r.tas.TryBarring(servedIdentity, c.call)
		if err != nil || tr.Code != c.code || tr.Barred != (c.code != 0) || tr.Rule != c.rule || tr.RequestURI != c.uri || (tr.Note == "") == !tr.Barred {
			t.Errorf("%+v: %+v %v", c.call, tr, err)
		}
	}
	if _, err := r.tas.TryBarring(servedIdentity, BarringTry{Outgoing: true}); err == nil {
		t.Error("no called party accepted")
	}
}

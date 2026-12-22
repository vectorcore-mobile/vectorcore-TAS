package tas

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"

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

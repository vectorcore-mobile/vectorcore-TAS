package simservs

import (
	"strings"
	"testing"
	"time"
)

// barringDoc has the IR.92 §2.3.9 programmes (table 2.1 and 2.3) and ACR, as
// the web UI writes them, plus an allow list.
const barringDoc = `<?xml version="1.0" encoding="UTF-8"?>
<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">
  <incoming-communication-barring active="true">
    <cp:ruleset>
      <cp:rule id="BAIC">
        <cp:conditions><rule-deactivated/></cp:conditions>
        <cp:actions><allow>false</allow></cp:actions>
      </cp:rule>
      <cp:rule id="BIC-roam">
        <cp:conditions><roaming/></cp:conditions>
        <cp:actions><allow>false</allow></cp:actions>
      </cp:rule>
      <cp:rule id="ACR">
        <cp:conditions><anonymous/></cp:conditions>
        <cp:actions><allow>false</allow></cp:actions>
      </cp:rule>
      <cp:rule id="block">
        <cp:conditions><cp:identity><cp:one id="tel:+15550199"/><cp:many domain="spam.example"/></cp:identity></cp:conditions>
        <cp:actions><allow>false</allow></cp:actions>
      </cp:rule>
    </cp:ruleset>
  </incoming-communication-barring>
  <outgoing-communication-barring active="true">
    <cp:ruleset>
      <cp:rule id="BAOC">
        <cp:conditions><rule-deactivated/></cp:conditions>
        <cp:actions><allow>false</allow></cp:actions>
      </cp:rule>
      <cp:rule id="BOIC">
        <cp:conditions><international/></cp:conditions>
        <cp:actions><allow>false</allow></cp:actions>
      </cp:rule>
      <cp:rule id="BOIC-exHC">
        <cp:conditions><international-exHC/></cp:conditions>
        <cp:actions><allow>false</allow></cp:actions>
      </cp:rule>
      <cp:rule id="family">
        <cp:conditions><cp:identity><cp:one id="tel:+445550100"/></cp:identity></cp:conditions>
        <cp:actions><allow>true</allow></cp:actions>
      </cp:rule>
    </cp:ruleset>
  </outgoing-communication-barring>
</simservs>`

func is(ids ...string) Party {
	return Party{Known: true, Is: func(u string) bool {
		for _, v := range ids {
			if v == u {
				return true
			}
		}
		return false
	}}
}

func TestBarringEvaluate(t *testing.T) {
	cb, err := ParseCB([]byte(barringDoc))
	if err != nil || cb == nil || cb.Incoming == nil || cb.Outgoing == nil {
		t.Fatalf("%+v %v", cb, err)
	}
	if err := Check([]byte(barringDoc)); err != nil {
		t.Fatal(err)
	}
	in, out := cb.Incoming, cb.Outgoing
	for _, c := range []struct {
		name string
		b    *Barring
		call BarringCall
		want Outcome
	}{
		{"plain call", in, BarringCall{Party: is("tel:+15550100")}, Outcome{}},
		{"deactivated BAIC bars nothing", in, BarringCall{}, Outcome{}},
		{"roaming", in, BarringCall{Roaming: true}, Outcome{Barred: true, Rule: "BIC-roam"}},
		{"anonymous: ACR", in, BarringCall{Anonymous: true}, Outcome{Barred: true, Rule: "ACR", Anonymous: true}},
		{"roaming and anonymous: still ACR", in, BarringCall{Roaming: true, Anonymous: true},
			Outcome{Barred: true, Rule: "BIC-roam", Anonymous: true}},
		{"identity one", in, BarringCall{Party: is("tel:+15550199")}, Outcome{Barred: true, Rule: "block"}},
		{"identity domain", in, BarringCall{Party: Party{Known: true, Domains: []string{"SPAM.example"}}},
			Outcome{Barred: true, Rule: "block"}},
		{"unknown party never matches identity", in, BarringCall{Party: Party{Domains: []string{"spam.example"}}}, Outcome{}},
		{"international", out, BarringCall{International: true, Party: is("tel:+33155501")},
			Outcome{Barred: true, Rule: "BOIC"}},
		// §4.9.1.3: one matching allow=true wins.
		{"allow list wins", out, BarringCall{International: true, InternationalExHC: true, Party: is("tel:+445550100")}, Outcome{}},
		{"national", out, BarringCall{Party: is("tel:+15550100")}, Outcome{}},
	} {
		if got := c.b.Evaluate(c.call); got != c.want {
			t.Errorf("%s: %+v, want %+v", c.name, got, c.want)
		}
	}
}

func TestBarringInactiveAndAbsent(t *testing.T) {
	cb, err := ParseCB([]byte(`<outgoing-communication-barring xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy" active="false">
<cp:ruleset><cp:rule id="BAOC"><cp:actions><allow>false</allow></cp:actions></cp:rule></cp:ruleset></outgoing-communication-barring>`))
	if err != nil || cb.Incoming != nil || cb.Outgoing == nil {
		t.Fatalf("%+v %v", cb, err)
	}
	if o := cb.Outgoing.Evaluate(BarringCall{}); o.Barred {
		t.Error("inactive service barred")
	}
	cb.Outgoing.Active = true
	if o := cb.Outgoing.Evaluate(BarringCall{}); !o.Barred || o.Rule != "BAOC" {
		t.Errorf("BAOC (no conditions: always matches): %+v", o)
	}
	var none *Barring
	if none.Evaluate(BarringCall{}).Barred {
		t.Error("nil barred")
	}
	if cb, err := ParseCB([]byte(`<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap"/>`)); cb != nil || err != nil {
		t.Errorf("no barring: %+v %v", cb, err)
	}
}

// RFC 4745 §10.2: a matching rule without <allow> counts as allow=false.
func TestBarringNoAllowAction(t *testing.T) {
	cb, err := ParseCB([]byte(`<incoming-communication-barring xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">
<cp:ruleset><cp:rule id="r"><cp:conditions><communication-diverted/></cp:conditions><cp:actions/></cp:rule></cp:ruleset></incoming-communication-barring>`))
	if err != nil {
		t.Fatal(err)
	}
	if o := cb.Incoming.Evaluate(BarringCall{Diverted: true}); !o.Barred {
		t.Error("matching rule without allow did not bar")
	}
	if o := cb.Incoming.Evaluate(BarringCall{}); o.Barred {
		t.Error("barred without a matching rule")
	}
}

func TestBarringConditions(t *testing.T) {
	mk := func(conds string) *Barring {
		cb, err := ParseCB([]byte(`<incoming-communication-barring xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy" xmlns:ocp="urn:oma:xml:xdm:common-policy">
<cp:ruleset><cp:rule id="r"><cp:conditions>` + conds + `</cp:conditions><cp:actions><allow>false</allow></cp:actions></cp:rule></cp:ruleset></incoming-communication-barring>`))
		if err != nil {
			t.Fatal(err)
		}
		return cb.Incoming
	}
	defer func(f func() time.Time) { timeNow = f }(timeNow)
	timeNow = func() time.Time { return time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC) }
	for _, c := range []struct {
		conds string
		call  BarringCall
		want  bool
	}{
		{`<request-name>INVITE</request-name>`, BarringCall{Method: "INVITE"}, true},
		{`<request-name>INVITE</request-name>`, BarringCall{Method: "MESSAGE"}, false},
		{`<media>video</media>`, BarringCall{Media: []string{"audio", "video"}}, true},
		{`<media>video</media>`, BarringCall{Media: []string{"audio"}}, false},
		{`<cp:validity><cp:from>2026-12-22T00:00:00Z</cp:from><cp:until>2026-12-23T00:00:00Z</cp:until></cp:validity>`, BarringCall{}, true},
		{`<cp:validity><cp:from>2026-12-23T00:00:00Z</cp:from><cp:until>2026-12-24T00:00:00Z</cp:until></cp:validity>`, BarringCall{}, false},
		// Conditions are ANDed.
		{`<communication-diverted/><anonymous/>`, BarringCall{Diverted: true}, false},
		{`<communication-diverted/><anonymous/>`, BarringCall{Diverted: true, Anonymous: true}, true},
		// Not evaluated: false (OPEN in barringConds).
		{`<presence-status>busy</presence-status>`, BarringCall{}, false},
		{`<ocp:other-identity/>`, BarringCall{Party: is("tel:+1")}, false},
		{`<cp:sphere value="work"/>`, BarringCall{}, false},
		// CDIV-only conditions are unknown to barring.
		{`<busy/>`, BarringCall{}, false},
		// <many/>: any known party; except by id and by domain.
		{`<cp:identity><cp:many/></cp:identity>`, BarringCall{Party: is("tel:+1")}, true},
		{`<cp:identity><cp:many><cp:except id="tel:+1"/></cp:many></cp:identity>`, BarringCall{Party: is("tel:+1")}, false},
		{`<cp:identity><cp:many><cp:except domain="ok.example"/></cp:many></cp:identity>`,
			BarringCall{Party: Party{Known: true, Domains: []string{"ok.example"}}}, false},
		{`<cp:identity><cp:many domain="x.example"><cp:except id="sip:a@x.example"/></cp:many></cp:identity>`,
			BarringCall{Party: Party{Known: true, Domains: []string{"x.example"}, Is: func(u string) bool { return u == "sip:b@x.example" }}}, true},
		{`<cp:identity><cp:many domain="b%C3%BCcher.example"/></cp:identity>`,
			BarringCall{Party: Party{Known: true, Domains: []string{"bücher.example"}}}, false},
		{`<cp:identity><cp:other/></cp:identity>`, BarringCall{Party: is("tel:+1")}, false},
	} {
		if got := mk(c.conds).Evaluate(c.call).Barred; got != c.want {
			t.Errorf("%s with %+v: %v", c.conds, c.call, got)
		}
	}
}

func TestBarringParseErrors(t *testing.T) {
	for _, doc := range []string{
		`<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap"><incoming-communication-barring/><incoming-communication-barring/></simservs>`,
		`<incoming-communication-barring xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" active="maybe"/>`,
		`<incoming-communication-barring xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" password-required="x"/>`,
		`<incoming-communication-barring xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy"><cp:ruleset><cp:rule id="a"/><cp:rule id="a"/></cp:ruleset></incoming-communication-barring>`,
		`<incoming-communication-barring xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy"><cp:ruleset><cp:rule/></cp:ruleset></incoming-communication-barring>`,
		`<incoming-communication-barring xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy"><cp:ruleset><cp:rule id="a"><cp:actions><allow>no</allow></cp:actions></cp:rule></cp:ruleset></incoming-communication-barring>`,
		`<communication-waiting xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap"/>`,
	} {
		if _, err := ParseCB([]byte(doc)); err == nil {
			t.Errorf("accepted: %s", doc)
		}
	}
	if err := Check([]byte(`<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap"><outgoing-communication-barring active="x"/></simservs>`)); err == nil {
		t.Error("Check accepted a bad barring element")
	}
}

func FuzzParseCB(f *testing.F) {
	f.Add([]byte(barringDoc))
	f.Add([]byte(`<incoming-communication-barring xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap"/>`))
	f.Fuzz(func(t *testing.T, b []byte) {
		cb, err := ParseCB(b)
		if err != nil || cb == nil {
			return
		}
		for _, x := range []*Barring{cb.Incoming, cb.Outgoing} {
			for _, call := range []BarringCall{{}, {Anonymous: true, Roaming: true, International: true,
				InternationalExHC: true, Diverted: true, Method: "INVITE", Media: []string{"audio"},
				Party: Party{Known: true, Domains: []string{"a.example"}, Is: func(u string) bool { return strings.HasPrefix(u, "tel:") }}}} {
				o := x.Evaluate(call)
				if o.Barred != (o.Rule != "") {
					t.Fatalf("outcome %+v", o)
				}
				if !o.Barred && o.Anonymous {
					t.Fatalf("anonymous without bar: %+v", o)
				}
			}
		}
	})
}

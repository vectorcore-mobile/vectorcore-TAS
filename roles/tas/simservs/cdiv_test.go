package simservs

import (
	"strings"
	"testing"
	"time"
)

// iphoneCFU is the node an iPhone PUTs to switch on call forwarding
// unconditional, with the number replaced.
// ref: vectorcore-xcap docs/vectorcore_xcap_real_server_handoff.md ("iPhone PUT: Enable CFU"; observed)
const iphoneCFU = `<ss:communication-diversion xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap" active="true">
  <cp:ruleset xmlns:cp="urn:ietf:params:xml:ns:common-policy">
    <cp:rule id="CFU">
      <cp:conditions/>
      <cp:actions>
        <ss:forward-to>
          <ss:target>tel:5550100;phone-context=ims.example.net</ss:target>
        </ss:forward-to>
      </cp:actions>
    </cp:rule>
  </cp:ruleset>
</ss:communication-diversion>`

// full has one rule of each kind the network offers (GSMA IR.92 §2.3.8
// table 2.2), in a whole simservs document.
const full = `<?xml version="1.0" encoding="UTF-8"?>
<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">
  <communication-waiting active="true"/>
  <communication-diversion active="true">
    <NoReplyTimer>25</NoReplyTimer>
    <cp:ruleset>
      <cp:rule id="CFU">
        <cp:conditions><rule-deactivated/></cp:conditions>
        <cp:actions><forward-to><target>tel:+15550100</target></forward-to></cp:actions>
      </cp:rule>
      <cp:rule id="CFB-video">
        <cp:conditions><busy/><media>video</media></cp:conditions>
        <cp:actions><forward-to><target>sip:video@ims.example.net</target></forward-to></cp:actions>
      </cp:rule>
      <cp:rule id="CFB">
        <cp:conditions><busy/></cp:conditions>
        <cp:actions><forward-to><target>tel:+15550101</target><notify-caller>false</notify-caller></forward-to></cp:actions>
      </cp:rule>
      <cp:rule id="CFNR">
        <cp:conditions><no-answer/></cp:conditions>
        <cp:actions><forward-to><target>tel:+15550102</target>
          <reveal-identity-to-target>not-reveal-GRUU</reveal-identity-to-target></forward-to></cp:actions>
      </cp:rule>
      <cp:rule id="CFNRc">
        <cp:conditions><not-reachable/></cp:conditions>
        <cp:actions><forward-to><target>tel:+15550103</target></forward-to></cp:actions>
      </cp:rule>
      <cp:rule id="CFNL">
        <cp:conditions><not-registered/></cp:conditions>
        <cp:actions><forward-to><target>tel:+15550104</target></forward-to></cp:actions>
      </cp:rule>
    </cp:ruleset>
  </communication-diversion>
</simservs>`

func mustCDIV(t *testing.T, doc string) *CDIV {
	t.Helper()
	c, err := ParseCDIV([]byte(doc))
	if err != nil || c == nil {
		t.Fatalf("ParseCDIV: %v, %v", c, err)
	}
	return c
}

func target(r *Rule) string {
	switch {
	case r == nil:
		return "<none>"
	case r.Forward == nil:
		return "<empty actions>"
	}
	return r.Forward.Target
}

func TestIPhoneCFU(t *testing.T) {
	c := mustCDIV(t, iphoneCFU)
	if !c.Active || c.NoReplyTimer != 0 || len(c.Rules) != 1 {
		t.Fatalf("%+v", c)
	}
	r := c.Select(Call{Event: Setup})
	if target(r) != "tel:5550100;phone-context=ims.example.net" || !r.Forward.NotifyCaller ||
		r.Forward.RevealIdentityToTarget != RevealTrue {
		t.Errorf("setup: %+v", r)
	}
	if got := c.Select(Call{Event: Busy}); got != nil {
		t.Errorf("busy: %s", target(got)) // an unconditional rule belongs to setup
	}
}

func TestSelect(t *testing.T) {
	c := mustCDIV(t, full)
	if c.NoReplyTimer != 25 {
		t.Errorf("NoReplyTimer %d", c.NoReplyTimer)
	}
	for _, tc := range []struct {
		name string
		call Call
		want string
	}{
		{"setup: CFU is deactivated", Call{Event: Setup, Media: []string{"audio"}}, "<none>"},
		{"setup, not registered", Call{Event: Setup, Unregistered: true}, "tel:+15550104"},
		{"busy, audio", Call{Event: Busy, Media: []string{"audio"}}, "tel:+15550101"},
		{"busy, video: first match", Call{Event: Busy, Media: []string{"audio", "video"}}, "sip:video@ims.example.net"},
		{"no answer", Call{Event: NoAnswer}, "tel:+15550102"},
		{"not reachable", Call{Event: NotReachable}, "tel:+15550103"},
		// §4.9.1.3 not-reachable NOTE 2: not registered is not "not reachable".
		{"not reachable, not registered", Call{Event: NotReachable, Unregistered: true}, "<none>"},
	} {
		if got := target(c.Select(tc.call)); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
	if r := c.Select(Call{Event: Busy}); r.Forward.NotifyCaller {
		t.Error("notify-caller false not read")
	}
	if r := c.Select(Call{Event: NoAnswer}); r.Forward.RevealIdentityToTarget != RevealNotGRUU {
		t.Error("reveal-identity-to-target not read")
	}
	if !c.Waits(NoAnswer) || !c.Waits(Busy) || !c.Waits(NotReachable) {
		t.Error("Waits")
	}
}

func TestInactive(t *testing.T) {
	c := mustCDIV(t, strings.Replace(iphoneCFU, `active="true"`, `active="false"`, 1))
	if c.Select(Call{Event: Setup}) != nil || c.Waits(Setup) {
		t.Error("an inactive service selected a rule")
	}
	if (*CDIV)(nil).Select(Call{}) != nil {
		t.Error("nil")
	}
}

func TestEmptyActionsAndTarget(t *testing.T) {
	c := mustCDIV(t, `<communication-diversion xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy"><cp:ruleset>
	<cp:rule id="stop"><cp:conditions><media>audio</media><media>video</media></cp:conditions><cp:actions/></cp:rule>
	<cp:rule id="audio"><cp:conditions><media>audio</media></cp:conditions><cp:actions><forward-to><target/></forward-to></cp:actions></cp:rule>
	</cp:ruleset></communication-diversion>`)
	if got := target(c.Select(Call{Media: []string{"audio", "video"}})); got != "<empty actions>" {
		t.Errorf("audio and video: %s", got)
	}
	if r := c.Select(Call{Media: []string{"audio"}}); r == nil || r.Forward == nil || r.Forward.Target != "" {
		t.Errorf("empty target: %+v", r)
	}
}

func TestUnknownConditions(t *testing.T) {
	// RFC 4745 §7 — an unknown or unsupported condition is false; so is
	// cp:identity until it is implemented.
	for _, cnd := range []string{`<x:mine xmlns:x="urn:example"/>`, `<cp:identity><cp:one id="sip:a@b"/></cp:identity>`,
		`<presence-status>busy</presence-status>`, `<roaming/>`} {
		c := mustCDIV(t, `<communication-diversion xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy"><cp:ruleset>
		<cp:rule id="r"><cp:conditions>`+cnd+`</cp:conditions><cp:actions><forward-to><target>tel:+1</target></forward-to></cp:actions></cp:rule>
		</cp:ruleset></communication-diversion>`)
		if r := c.Select(Call{}); r != nil {
			t.Errorf("%s matched", cnd)
		}
	}
}

func TestAnonymousAndValidity(t *testing.T) {
	timeNow = func() time.Time { return time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC) }
	defer func() { timeNow = time.Now }()
	doc := `<communication-diversion xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy"><cp:ruleset>
	<cp:rule id="anon"><cp:conditions><anonymous/></cp:conditions><cp:actions><forward-to><target>tel:+1</target></forward-to></cp:actions></cp:rule>
	<cp:rule id="old"><cp:conditions><cp:validity><cp:from>2025-01-01T00:00:00Z</cp:from><cp:until>2025-02-01T00:00:00Z</cp:until></cp:validity></cp:conditions><cp:actions><forward-to><target>tel:+2</target></forward-to></cp:actions></cp:rule>
	<cp:rule id="nozone"><cp:conditions><cp:validity><cp:from>2026-01-01T00:00:00</cp:from><cp:until>2027-01-01T00:00:00</cp:until></cp:validity></cp:conditions><cp:actions><forward-to><target>tel:+3</target></forward-to></cp:actions></cp:rule>
	<cp:rule id="now"><cp:conditions><cp:validity><cp:from>2025-01-01T00:00:00Z</cp:from><cp:until>2025-02-01T00:00:00Z</cp:until>
	<cp:from>2026-12-11T06:00:00-05:00</cp:from><cp:until>2026-12-12T00:00:00Z</cp:until></cp:validity></cp:conditions><cp:actions><forward-to><target>tel:+4</target></forward-to></cp:actions></cp:rule>
	</cp:ruleset></communication-diversion>`
	c := mustCDIV(t, doc)
	if got := target(c.Select(Call{Anonymous: true})); got != "tel:+1" {
		t.Errorf("anonymous: %s", got)
	}
	if got := target(c.Select(Call{})); got != "tel:+4" {
		t.Errorf("validity: %s", got)
	}
}

func TestParseErrors(t *testing.T) {
	ns := `xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy"`
	for _, doc := range []string{
		``,
		`<simservs ` + ns + `>`,
		`<other xmlns="urn:x"/>`,
		`<communication-diversion ` + ns + ` active="maybe"/>`,
		`<communication-diversion ` + ns + `><NoReplyTimer>4</NoReplyTimer></communication-diversion>`,
		`<communication-diversion ` + ns + `><NoReplyTimer>181</NoReplyTimer></communication-diversion>`,
		`<communication-diversion ` + ns + `><NoReplyTimer>x</NoReplyTimer></communication-diversion>`,
		`<communication-diversion ` + ns + `><cp:ruleset><cp:rule id="a"/><cp:rule id="a"/></cp:ruleset></communication-diversion>`,
		`<communication-diversion ` + ns + `><cp:ruleset><cp:rule/></cp:ruleset></communication-diversion>`,
		`<communication-diversion ` + ns + `><cp:ruleset><cp:rule id="a"><cp:actions><forward-to><target>x</target><notify-caller>yes</notify-caller></forward-to></cp:actions></cp:rule></cp:ruleset></communication-diversion>`,
		`<communication-diversion ` + ns + `><cp:ruleset><cp:rule id="a"><cp:actions><forward-to><target>x</target><reveal-identity-to-caller>no</reveal-identity-to-caller></forward-to></cp:actions></cp:rule></cp:ruleset></communication-diversion>`,
		`<simservs ` + ns + `><communication-diversion/><communication-diversion/></simservs>`,
		`<simservs ` + ns + `/><simservs ` + ns + `/>`,
		`<simservs ` + ns + `/>text`,
	} {
		if _, err := ParseCDIV([]byte(doc)); err == nil {
			t.Errorf("accepted: %s", doc)
		}
	}
	if c, err := ParseCDIV([]byte(`<simservs ` + ns + `><communication-waiting/></simservs>`)); c != nil || err != nil {
		t.Errorf("no CDIV: %v, %v", c, err)
	}
}

func TestCheck(t *testing.T) {
	if err := Check([]byte(full)); err != nil {
		t.Error(err)
	}
	if err := Check([]byte(iphoneCFU)); err == nil {
		t.Error("a lone communication-diversion element is not a document")
	}
}

func FuzzParseCDIV(f *testing.F) {
	f.Add([]byte(iphoneCFU))
	f.Add([]byte(full))
	f.Fuzz(func(t *testing.T, b []byte) {
		c, err := ParseCDIV(b)
		if err != nil {
			return
		}
		for _, e := range []Event{Setup, Busy, NoAnswer, NotReachable} {
			c.Select(Call{Event: e, Media: []string{"audio"}, Anonymous: true})
			c.Waits(e)
		}
		if c != nil && c.NoReplyTimer != 0 && (c.NoReplyTimer < MinNoReplyTimer || c.NoReplyTimer > MaxNoReplyTimer) {
			t.Errorf("NoReplyTimer %d accepted", c.NoReplyTimer)
		}
		_ = Check(b)
	})
}

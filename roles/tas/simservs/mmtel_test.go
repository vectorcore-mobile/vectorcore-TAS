package simservs

import (
	"bytes"
	"errors"
	"strings"
	"testing"
)

// stored is an MMTelServices document as another AS or the operator might
// write it: prefixed namespaces declared on the root, services before and
// after CDIV, an operator part with values.
const stored = `<?xml version="1.0" encoding="UTF-8"?>
<ss:MMTelServices xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">
  <ss:complete-originating-identity-presentation><ss:originating-identity-presentation active="true"/><ss:operator-originating-identity-presentation authorized="true"/></ss:complete-originating-identity-presentation>
  <ss:complete-communication-diversion>
    <ss:communication-diversion active="true">
      <cp:ruleset><cp:rule id="CFU"><cp:conditions/><cp:actions><ss:forward-to><ss:target>tel:+15550100</ss:target></ss:forward-to></cp:actions></cp:rule></cp:ruleset>
    </ss:communication-diversion>
    <ss:operator-communication-diversion authorized="true">
      <ss:communication-retention-on-invocation>clear-communication-on-invocation-of-diversion</ss:communication-retention-on-invocation>
      <ss:retention-when-diverting-rejected-at-diverted-to-user>no-action-at-diverting-user</ss:retention-when-diverting-rejected-at-diverted-to-user>
      <ss:total-number-of-diversions-for-each-communication>3</ss:total-number-of-diversions-for-each-communication>
      <ss:cdiv-indication-timer>10</ss:cdiv-indication-timer>
      <ss:communication-forwarding-on-no-reply-timer>25</ss:communication-forwarding-on-no-reply-timer>
    </ss:operator-communication-diversion>
  </ss:complete-communication-diversion>
  <ss:complete-communication-waiting><ss:communication-waiting active="true"/><ss:operator-communication-waiting authorized="true"/></ss:complete-communication-waiting>
</ss:MMTelServices>`

const opStored = `<ss:operator-communication-diversion authorized="true">`

func cdivOfDoc(t *testing.T, simservs []byte) *CDIV {
	t.Helper()
	cd, err := ParseCDIV(simservs)
	if err != nil {
		t.Fatalf("simservs not readable: %v\n%s", err, simservs)
	}
	return cd
}

func TestFromMMTel(t *testing.T) {
	m, err := FromMMTel([]byte(stored))
	if err != nil {
		t.Fatal(err)
	}
	o := m.Operator
	if !o.Present || !o.Authorized || o.Nil || o.MaxDiversions != 3 || o.NoReplyTimer != 25 {
		t.Errorf("operator = %+v", o)
	}
	cd := cdivOfDoc(t, m.Simservs)
	if r := cd.Select(Call{Event: Setup}); r == nil || r.Forward.Target != "tel:+15550100" {
		t.Errorf("rule = %+v", r)
	}
	if err := Check(m.Simservs); err != nil {
		t.Error(err)
	}

	m, err = FromMMTel([]byte(`<MMTelServices xmlns="` + NS + `"/>`))
	if err != nil || m.Simservs != nil || m.Operator.Present {
		t.Errorf("no CDIV = %+v %v", m, err)
	}
	for name, doc := range map[string]string{
		"other root":       `<simservs xmlns="` + NS + `"/>`,
		"no authorized":    `<MMTelServices xmlns="` + NS + `"><complete-communication-diversion><communication-diversion/><operator-communication-diversion/></complete-communication-diversion></MMTelServices>`,
		"timer over 180":   `<MMTelServices xmlns="` + NS + `"><complete-communication-diversion><communication-diversion/><operator-communication-diversion authorized="true"><communication-forwarding-on-no-reply-timer>181</communication-forwarding-on-no-reply-timer></operator-communication-diversion></complete-communication-diversion></MMTelServices>`,
		"undeclared":       `<x:MMTelServices/>`,
		"not well-formed":  `<MMTelServices xmlns="` + NS + `">`,
		"two roots":        `<a/><b/>`,
		"mismatched close": `<a></b>`,
	} {
		if _, err := FromMMTel([]byte(doc)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestPutCDIVNew(t *testing.T) {
	out, err := Put(nil, []byte(iphoneSimservs), Authorize{CDIV: true})
	if err != nil {
		t.Fatal(err)
	}
	m, err := FromMMTel(out)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !m.Operator.tasWritten() || m.Operator.MaxDiversions != 0 {
		t.Errorf("operator = %+v", m.Operator)
	}
	if r := cdivOfDoc(t, m.Simservs).Select(Call{Event: Setup}); r == nil || r.ID != "CFU" {
		t.Errorf("rule = %+v\n%s", r, out)
	}
	if _, err := Put(nil, []byte(iphoneSimservs), Authorize{CDIV: false}); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("not authorized when absent: %v", err)
	}
}

// iphoneSimservs is iphoneCFU in a simservs document.
const iphoneSimservs = `<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap">` + iphoneCFU + `</simservs>`

func TestPutCDIVReplaces(t *testing.T) {
	out, err := Put([]byte(stored), []byte(iphoneSimservs), Authorize{CDIV: false})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	// The operator's and other services' parts are kept byte for byte.
	for _, part := range []string{opStored, "<ss:total-number-of-diversions-for-each-communication>3<",
		`<ss:complete-originating-identity-presentation>`, `<ss:complete-communication-waiting>`} {
		if !strings.Contains(s, part) {
			t.Errorf("lost %q:\n%s", part, s)
		}
	}
	if strings.Contains(s, "tel:+15550100") || !strings.Contains(s, "tel:5550100;phone-context") {
		t.Errorf("user part not replaced:\n%s", s)
	}
	m, err := FromMMTel(out)
	if err != nil || m.Operator.MaxDiversions != 3 {
		t.Fatalf("%+v %v", m, err)
	}
	if r := cdivOfDoc(t, m.Simservs).Select(Call{Event: Setup}); r == nil || !strings.HasPrefix(r.Forward.Target, "tel:5550100") {
		t.Errorf("rule = %+v", r)
	}
}

func TestPutCDIVInsertsInOrder(t *testing.T) {
	doc := `<MMTelServices xmlns="` + NS + `">` +
		`<complete-originating-identity-presentation/>` +
		`<complete-communication-waiting/></MMTelServices>`
	out, err := Put([]byte(doc), []byte(iphoneSimservs), Authorize{CDIV: true})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	a, b, c := strings.Index(s, "complete-originating"), strings.Index(s, "complete-communication-diversion"), strings.Index(s, "complete-communication-waiting")
	if a < 0 || b < 0 || c < 0 || !(a < b && b < c) {
		t.Errorf("order wrong (TS 29.364 §7.2.1 xs:sequence):\n%s", s)
	}
	if _, err := FromMMTel(out); err != nil {
		t.Error(err)
	}

	// An empty root gets an end tag.
	out, err = Put([]byte(`<m:MMTelServices xmlns:m="`+NS+`"/>`), []byte(iphoneSimservs), Authorize{CDIV: true})
	if err != nil {
		t.Fatal(err)
	}
	if m, err := FromMMTel(out); err != nil || m.Simservs == nil || !strings.HasSuffix(string(out), "</m:MMTelServices>") {
		t.Errorf("%+v %v\n%s", m, err, out)
	}

	// Last when nothing comes after it.
	out, err = Put([]byte(`<MMTelServices xmlns="`+NS+`"><complete-originating-identity-presentation/></MMTelServices>`), []byte(iphoneSimservs), Authorize{CDIV: true})
	if err != nil || !strings.HasSuffix(string(out), "</complete-communication-diversion></MMTelServices>") {
		t.Errorf("%v\n%s", err, out)
	}
}

func TestPutCDIVAuthorization(t *testing.T) {
	off := strings.Replace(stored, opStored, `<ss:operator-communication-diversion authorized="false">`, 1)
	if _, err := Put([]byte(off), []byte(iphoneSimservs), Authorize{CDIV: true}); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("authorized=false: %v", err)
	}
	// A user part without operator part: one is added after it, or refused.
	noOp := `<MMTelServices xmlns="` + NS + `"><complete-communication-diversion><communication-diversion/></complete-communication-diversion></MMTelServices>`
	out, err := Put([]byte(noOp), []byte(iphoneSimservs), Authorize{CDIV: true})
	if err != nil {
		t.Fatal(err)
	}
	if m, err := FromMMTel(out); err != nil || !m.Operator.tasWritten() || m.Simservs == nil {
		t.Errorf("%+v %v\n%s", m, err, out)
	}
	if i, j := strings.Index(string(out), "<communication-diversion"), strings.Index(string(out), "<operator-communication-diversion"); i > j {
		t.Errorf("operator part before user part:\n%s", out)
	}
	if _, err := Put([]byte(noOp), []byte(iphoneSimservs), Authorize{CDIV: false}); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("no operator part, not authorized when absent: %v", err)
	}
}

func TestPutCDIVRefuses(t *testing.T) {
	barring := `<simservs xmlns="` + NS + `"><incoming-communication-barring active="true"/></simservs>`
	// Barring is the operator's (m2.4 decision 2): Put takes it when
	// authorized; the Ut path (Replace) never does.
	if _, err := Put(nil, []byte(barring), Authorize{CDIV: true}); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("communication barring without authorization: %v", err)
	}
	if _, err := Replace(nil, []byte(barring), true); !errors.Is(err, ErrOtherServices) {
		t.Errorf("communication barring over Ut: %v", err)
	}
	if _, err := Put(nil, []byte(`<simservs xmlns="`+NS+`"/>`), Authorize{CDIV: true}); err == nil {
		t.Error("no service element accepted")
	}
	two := `<simservs xmlns="` + NS + `"><communication-waiting/><communication-waiting/></simservs>`
	if _, err := Put(nil, []byte(two), Authorize{CDIV: true}); err == nil {
		t.Error("two communication-waiting elements accepted")
	}
	if _, err := Put(nil, []byte(`<simservs xmlns="`+NS+`"><communication-diversion active="maybe"/></simservs>`), Authorize{CDIV: true}); err == nil {
		t.Error("bad settings accepted")
	}
	if _, err := Put([]byte(`<other/>`), []byte(iphoneSimservs), Authorize{CDIV: true}); err == nil {
		t.Error("stored document that is not MMTelServices accepted")
	}
}

func TestDeleteCDIV(t *testing.T) {
	// Only what the TAS wrote: the data goes.
	mine, _ := Put(nil, []byte(iphoneSimservs), Authorize{CDIV: true})
	out, changed, err := DeleteCDIV(mine)
	if err != nil || !changed || out != nil {
		t.Errorf("TAS-written = %q %v %v", out, changed, err)
	}

	// With the operator's values and other services: only the user part goes.
	out, changed, err = DeleteCDIV([]byte(stored))
	if err != nil || !changed || out == nil {
		t.Fatalf("%q %v %v", out, changed, err)
	}
	s := string(out)
	if strings.Contains(s, "tel:+15550100") || !strings.Contains(s, opStored) || !strings.Contains(s, "complete-communication-waiting") {
		t.Errorf("delete:\n%s", s)
	}
	m, err := FromMMTel(out)
	if err != nil || m.Operator.MaxDiversions != 3 {
		t.Fatalf("%+v %v", m, err)
	}
	if cd := cdivOfDoc(t, m.Simservs); cd == nil || len(cd.Rules) != 0 {
		t.Errorf("user part after delete = %+v", cd)
	}
	// A second delete changes nothing.
	if _, changed, err := DeleteCDIV(out); err != nil || changed {
		t.Errorf("second delete: %v %v", changed, err)
	}
	// No CDIV at all.
	if out, changed, err := DeleteCDIV([]byte(`<MMTelServices xmlns="` + NS + `"/>`)); err != nil || changed || out == nil {
		t.Errorf("no CDIV: %q %v %v", out, changed, err)
	}
	// TAS-written CDIV next to another service: only the user part goes.
	both, _ := Put([]byte(`<MMTelServices xmlns="`+NS+`"><complete-communication-waiting/></MMTelServices>`), []byte(iphoneSimservs), Authorize{CDIV: true})
	if out, changed, err := DeleteCDIV(both); err != nil || !changed || out == nil || !bytes.Contains(out, []byte("complete-communication-waiting")) {
		t.Errorf("with another service: %q %v %v", out, changed, err)
	}
}

func FuzzMMTel(f *testing.F) {
	f.Add([]byte(stored), []byte(iphoneSimservs))
	f.Add([]byte(`<MMTelServices xmlns="`+NS+`"/>`), []byte(iphoneSimservs))
	f.Add([]byte(`<MMTelServices xmlns="`+NS+`"/>`), []byte(icbOnly))
	f.Add([]byte(stored), []byte(ocbOnly))
	f.Fuzz(func(t *testing.T, doc, simservs []byte) {
		if _, err := FromMMTel(doc); err != nil {
			return
		}
		out, err := Put(doc, simservs, Authorize{CDIV: true, Barring: true})
		if err != nil {
			return
		}
		// What was written can be read back. (Settings may read back as none
		// when all that was sent is an empty barring element, which is not
		// shown.)
		m, err := FromMMTel(out)
		if err != nil {
			t.Fatalf("written document not readable: %v\n%s", err, out)
		}
		if m.Simservs != nil {
			if _, err := ParseCDIV(m.Simservs); err != nil {
				t.Fatalf("settings not readable: %v\n%s", err, m.Simservs)
			}
			if _, err := ParseCB(m.Simservs); err != nil {
				t.Fatalf("barring not readable: %v\n%s", err, m.Simservs)
			}
		}
		if _, _, err := DeleteCDIV(out); err != nil {
			t.Fatalf("delete: %v", err)
		}
	})
}

// The stored document declares each namespace once where it is needed, not
// again on every element (lab, 2026-12-22): the web UI's document and a
// phone's prefixed one.
func TestPutCDIVDeclarations(t *testing.T) {
	webUI := `<?xml version="1.0" encoding="UTF-8"?>
<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">
<communication-diversion active="true"><cp:ruleset/></communication-diversion></simservs>`
	out, err := Put(nil, []byte(webUI), Authorize{CDIV: true})
	want := `<MMTelServices xmlns="` + NS + `"><complete-communication-diversion>` +
		`<communication-diversion active="true" xmlns:cp="urn:ietf:params:xml:ns:common-policy"><cp:ruleset/></communication-diversion>` +
		`<operator-communication-diversion xmlns:xsi="` + NSXSI + `" authorized="true" xsi:nil="true"/>` +
		`</complete-communication-diversion></MMTelServices>`
	if err != nil || string(out) != want {
		t.Fatalf("new data:\n%s\n%v\nwant\n%s", out, err, want)
	}
	// Saved again over itself: still one declaration each.
	again, err := Put(out, []byte(webUI), Authorize{CDIV: true})
	if err != nil || string(again) != want {
		t.Errorf("saved again:\n%s\n%v", again, err)
	}
	// Read as the web UI gets it, then saved back: unchanged (lab: the
	// default namespace came back on communication-diversion).
	read, err := FromMMTel([]byte(want))
	if err != nil {
		t.Fatal(err)
	}
	if back, err := Put([]byte(want), read.Simservs, Authorize{CDIV: true}); err != nil || string(back) != want {
		t.Errorf("read and saved back:\n%s\n%v", back, err)
	}
	// A phone's document with a prefix keeps its own declaration.
	phone := `<ss:simservs xmlns:ss="` + NS + `" xmlns:cp="urn:ietf:params:xml:ns:common-policy">` +
		`<ss:communication-diversion active="true"><cp:ruleset/></ss:communication-diversion></ss:simservs>`
	out, err = Put(nil, []byte(phone), Authorize{CDIV: true})
	if err != nil || strings.Count(string(out), `xmlns:ss=`) != 1 || strings.Count(string(out), `xmlns:cp=`) != 1 {
		t.Fatalf("phone:\n%s\n%v", out, err)
	}
	if got, err := FromMMTel(out); err != nil || !got.Operator.tasWritten() || Check(got.Simservs) != nil {
		t.Errorf("read back: %+v %v", got, err)
	}
	// Inside a document whose root binds the default namespace to something
	// else, the TAS's elements declare their own.
	other := `<x:MMTelServices xmlns:x="` + NS + `" xmlns="urn:example:other"/>`
	out, err = Put([]byte(other), []byte(webUI), Authorize{CDIV: true})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := FromMMTel(out); err != nil || !got.Operator.tasWritten() || Check(got.Simservs) != nil {
		t.Errorf("other default namespace:\n%s\n%+v %v", out, got, err)
	}
}

// Communication waiting and OIR are kept in the HSS without effect
// (docs/plans/m2.2-xcap.md decision 3), in tMMTelServicesType order, each with
// the TAS's nil operator part.
func TestPutOtherServices(t *testing.T) {
	cw := `<ss:simservs xmlns:ss="` + NS + `"><ss:communication-waiting active="false"/></ss:simservs>`
	oir := `<simservs xmlns="` + NS + `"><originating-identity-presentation-restriction active="true">` +
		`<default-behaviour>presentation-restricted</default-behaviour></originating-identity-presentation-restriction></simservs>`
	// CW first, even with CDIV not authorized when absent: CW does not depend on it.
	out, err := Put(nil, []byte(cw), Authorize{CDIV: false})
	if err != nil {
		t.Fatal(err)
	}
	if out, err = Put(out, []byte(iphoneSimservs), Authorize{CDIV: true}); err != nil {
		t.Fatal(err)
	}
	if out, err = Put(out, []byte(oir), Authorize{CDIV: false}); err != nil {
		t.Fatal(err)
	}
	order := []string{"complete-originating-identity-restriction", "complete-communication-diversion", "complete-communication-waiting"}
	last := -1
	for _, e := range order {
		i := strings.Index(string(out), "<"+e)
		if i < last {
			t.Fatalf("%s out of order:\n%s", e, out)
		}
		last = i
	}
	for _, op := range []string{"operator-originating-identity-presentation-restriction", "operator-communication-waiting"} {
		if !strings.Contains(string(out), "<"+op+` xmlns:xsi="`+NSXSI+`" authorized="true" xsi:nil="true"/>`) {
			t.Errorf("no nil %s:\n%s", op, out)
		}
	}
	m, err := FromMMTel(out)
	if err != nil || !m.Operator.tasWritten() {
		t.Fatalf("read back: %+v %v", m, err)
	}
	for _, e := range []string{`communication-waiting active="false"`, "<default-behaviour>presentation-restricted", `<cp:rule id="CFU">`} {
		if !strings.Contains(string(m.Simservs), e) {
			t.Errorf("read back without %s:\n%s", e, m.Simservs)
		}
	}
	if err := Check(m.Simservs); err != nil {
		t.Error(err)
	}
	// The whole document saved back, as the web UI does: unchanged.
	if back, err := Put(out, m.Simservs, Authorize{CDIV: true}); err != nil || string(back) != string(out) {
		t.Errorf("saved back:\n%s\n%v", back, err)
	}
	// A CDIV-only save keeps CW and OIR.
	again, err := Put(out, []byte(iphoneSimservs), Authorize{CDIV: true})
	if err != nil || !strings.Contains(string(again), `communication-waiting active="false"`) || !strings.Contains(string(again), "presentation-restricted") {
		t.Errorf("CDIV save lost the others:\n%s\n%v", again, err)
	}
	// Not authorized by the operator: 409 for the XCAP client (TS 24.623 §5.3.2.4).
	off := `<MMTelServices xmlns="` + NS + `"><complete-communication-waiting><communication-waiting/>` +
		`<operator-communication-waiting authorized="false"><calling-user-receives-notification-his-call-is-waiting>false</calling-user-receives-notification-his-call-is-waiting></operator-communication-waiting></complete-communication-waiting></MMTelServices>`
	if _, err := Put([]byte(off), []byte(cw), Authorize{CDIV: true}); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("CW not authorized: %v", err)
	}
	// Invalid user parts.
	for _, bad := range []string{
		`<simservs xmlns="` + NS + `"><communication-waiting active="maybe"/></simservs>`,
		`<simservs xmlns="` + NS + `"><communication-waiting><x/></communication-waiting></simservs>`,
		`<simservs xmlns="` + NS + `"><originating-identity-presentation-restriction><default-behaviour>sometimes</default-behaviour></originating-identity-presentation-restriction></simservs>`,
	} {
		if _, err := Put(nil, []byte(bad), Authorize{CDIV: true}); err == nil {
			t.Errorf("accepted %s", bad)
		}
	}
}

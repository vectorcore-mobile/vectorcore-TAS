package simservs

import (
	"errors"
	"strings"
	"testing"
)

const (
	icbOnly = `<simservs xmlns="` + NS + `" xmlns:cp="` + NSCP + `"><incoming-communication-barring active="true"><cp:ruleset><cp:rule id="ACR"><cp:conditions><anonymous/></cp:conditions><cp:actions><allow>false</allow></cp:actions></cp:rule></cp:ruleset></incoming-communication-barring></simservs>`
	ocbOnly = `<simservs xmlns="` + NS + `" xmlns:cp="` + NSCP + `"><outgoing-communication-barring active="true"><cp:ruleset><cp:rule id="BOIC"><cp:conditions><international/></cp:conditions><cp:actions><allow>false</allow></cp:actions></cp:rule></cp:ruleset></outgoing-communication-barring></simservs>`
)

func TestPutBarring(t *testing.T) {
	// Barring goes after waiting and before what follows it in
	// tMMTelServicesType (TS 29.364 §7.2.1).
	start := `<MMTelServices xmlns="` + NS + `"><complete-communication-waiting><communication-waiting/><operator-communication-waiting authorized="true"/></complete-communication-waiting><complete-message-waiting-indication/></MMTelServices>`
	out, err := Put([]byte(start), []byte(icbOnly), Authorize{Barring: true})
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	w, b, m := strings.Index(s, "complete-communication-waiting"), strings.Index(s, completeCB), strings.Index(s, "complete-message-waiting")
	if !(w < b && b < m) {
		t.Errorf("order:\n%s", s)
	}
	// All four children, in schema order; the unset one empty.
	i1, i2 := strings.Index(s, "<incoming-communication-barring"), strings.Index(s, "<outgoing-communication-barring/>")
	o1, o2 := strings.Index(s, "<operator-incoming-communication-barring"), strings.Index(s, "<operator-outgoing-communication-barring")
	if !(b < i1 && i1 < i2 && i2 < o1 && o1 < o2) || !strings.Contains(s, `authorized="true" xsi:nil="true"`) {
		t.Errorf("children:\n%s", s)
	}
	m2, err := FromMMTel(out)
	if err != nil {
		t.Fatal(err)
	}
	cb, err := ParseCB(m2.Simservs)
	if err != nil || cb == nil || cb.Incoming == nil || cb.Outgoing != nil {
		t.Fatalf("read back (the empty outgoing part is not shown): %+v %v\n%s", cb, err, m2.Simservs)
	}
	if !m2.Barring.Incoming.Present || !m2.Barring.Incoming.Authorized || !m2.Barring.Outgoing.Present {
		t.Errorf("operators %+v", m2.Barring)
	}
	// What is read back saves to the same bytes.
	if back, err := Put(out, m2.Simservs, Authorize{Barring: true}); err != nil || string(back) != s {
		t.Errorf("round trip:\n%s\n%v", back, err)
	}

	// The outgoing part alone: the incoming one is kept.
	out2, err := Put(out, []byte(ocbOnly), Authorize{Barring: true})
	if err != nil {
		t.Fatal(err)
	}
	m3, _ := FromMMTel(out2)
	cb, err = ParseCB(m3.Simservs)
	if err != nil || cb.Incoming == nil || cb.Outgoing == nil || cb.Outgoing.Rules[0].ID != "BOIC" ||
		cb.Incoming.Rules[0].ID != "ACR" || strings.Count(string(out2), completeCB) != 2 {
		t.Errorf("both:\n%s", out2)
	}
	if !strings.Contains(string(out2), "complete-communication-waiting><communication-waiting/>") {
		t.Errorf("other services changed:\n%s", out2)
	}
}

func TestPutBarringAuthorization(t *testing.T) {
	if _, err := Put(nil, []byte(icbOnly), Authorize{CDIV: true}); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("no operator part, not authorized when absent: %v", err)
	}
	// The operator has refused incoming barring and allowed outgoing.
	doc := `<MMTelServices xmlns="` + NS + `"><complete-communication-barring><incoming-communication-barring/><outgoing-communication-barring/><operator-incoming-communication-barring authorized="false"/><operator-outgoing-communication-barring authorized="true"/></complete-communication-barring></MMTelServices>`
	if _, err := Put([]byte(doc), []byte(icbOnly), Authorize{Barring: true}); !errors.Is(err, ErrNotAuthorized) {
		t.Errorf("authorized=false: %v", err)
	}
	out, err := Put([]byte(doc), []byte(ocbOnly), Authorize{})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `<operator-incoming-communication-barring authorized="false"/>`) {
		t.Errorf("operator part not kept:\n%s", out)
	}
	m, _ := FromMMTel(out)
	if m.Barring.Incoming.Authorized || !m.Barring.Outgoing.Authorized {
		t.Errorf("%+v", m.Barring)
	}
}

// The phone never sees barring and its saves keep it (m2.4 decision 2).
func TestUtKeepsBarring(t *testing.T) {
	stored, err := Put(nil, []byte(icbOnly), Authorize{CDIV: true, Barring: true})
	if err != nil {
		t.Fatal(err)
	}
	stored, err = Put(stored, []byte(iphoneSimservs), Authorize{CDIV: true, Barring: true})
	if err != nil {
		t.Fatal(err)
	}
	m, _ := FromMMTel(stored)
	view, err := UtView(m.Simservs)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(view), "barring") {
		t.Errorf("view has barring:\n%s", view)
	}
	back, err := FromUtView(view)
	if err != nil {
		t.Fatal(err)
	}
	out, err := Replace(stored, back, true)
	if err != nil {
		t.Fatal(err)
	}
	// (The Ut save may normalise CDIV, e.g. drop active="true"; barring must
	// be untouched.)
	cbOf := func(b []byte) string {
		x := string(b)
		i, j := strings.Index(x, "<"+completeCB), strings.Index(x, "</"+completeCB+">")
		if i < 0 || j < 0 {
			return ""
		}
		return x[i:j]
	}
	if cbOf(out) == "" || cbOf(out) != cbOf(stored) {
		t.Errorf("Ut save changed barring:\n%s\n%s", stored, out)
	}
	// A phone that sends barring anyway is refused.
	withCB := strings.Replace(string(back), "</simservs>", `<outgoing-communication-barring/></simservs>`, 1)
	if _, err := Replace(stored, []byte(withCB), true); !errors.Is(err, ErrOtherServices) {
		t.Errorf("barring over Ut: %v", err)
	}
}

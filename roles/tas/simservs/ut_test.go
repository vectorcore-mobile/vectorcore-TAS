package simservs

import (
	"errors"
	"strings"
	"testing"
)

func ids(t *testing.T, doc []byte) string {
	t.Helper()
	cd, err := ParseCDIV(doc)
	if err != nil {
		t.Fatalf("%v\n%s", err, doc)
	}
	if cd == nil {
		return ""
	}
	var out []string
	for _, r := range cd.Rules {
		out = append(out, r.ID)
	}
	return strings.Join(out, ",")
}

func TestUtView(t *testing.T) {
	v, err := UtView(nil)
	if err != nil || ids(t, v) != "CFU,CFB,CFNR,CFNRc,CFNL" || Check(v) != nil {
		t.Fatalf("%v\n%s", err, v)
	}
	// IR.92 §2.3.2 matching: a user rule with the conditions of a service
	// (rule-deactivated apart) stands for it; a rule with a starting id
	// takes that id.
	stored := wrap([]byte(`<communication-diversion xmlns:cp="`+NSCP+`"><NoReplyTimer>20</NoReplyTimer><cp:ruleset>`+
		`<cp:rule id="mine"><cp:conditions><rule-deactivated/></cp:conditions><cp:actions><forward-to><target>tel:+15550111</target></forward-to></cp:actions></cp:rule>`+
		`<cp:rule id="b"><cp:conditions><busy/></cp:conditions><cp:actions><forward-to><target>tel:+15550112</target></forward-to></cp:actions></cp:rule>`+
		`<cp:rule id="CFNR"><cp:conditions><media>audio</media></cp:conditions><cp:actions/></cp:rule>`+
		`</cp:ruleset></communication-diversion>`), []byte(`<communication-waiting active="false"/>`))
	v, err = UtView(stored)
	if err != nil || ids(t, v) != "mine,b,CFNR,CFNRc,CFNL" || Check(v) != nil {
		t.Fatalf("%v\n%s", err, v)
	}
	if !strings.Contains(string(v), `<NoReplyTimer>20</NoReplyTimer>`) || !strings.Contains(string(v), `<communication-waiting active="false"/>`) {
		t.Errorf("user's parts changed:\n%s", v)
	}
	back, err := FromUtView(v)
	if err != nil || string(back) != string(stored) {
		t.Errorf("round trip:\n%s\nwant\n%s\n%v", back, stored, err)
	}
	// Nothing but what the view added: back to no service at all.
	back, err = FromUtView(mustView(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	if svcs, _, _, err := userParts(back, false); err != nil || svcs != nil {
		t.Errorf("empty: %v %v\n%s", svcs, err, back)
	}
	// Only CW: the elements added for the view go.
	cwOnly := wrap([]byte(`<communication-waiting active="false"/>`))
	if back, err := FromUtView(mustView(t, cwOnly)); err != nil || string(back) != string(cwOnly) {
		t.Errorf("CW only:\n%s\n%v", back, err)
	}
	// A changed starting rule stays: CFB with a target, and CFNR activated.
	v = mustView(t, nil)
	v = []byte(strings.Replace(string(v), `<busy/><rule-deactivated/></cp:conditions><cp:actions><forward-to><target/>`,
		`<busy/><rule-deactivated/></cp:conditions><cp:actions><forward-to><target>tel:+15550111</target>`, 1))
	v = []byte(strings.Replace(string(v), `<no-answer/><rule-deactivated/>`, `<no-answer/>`, 1))
	if back, err := FromUtView(v); err != nil || ids(t, back) != "CFB,CFNR" {
		t.Errorf("changed rules: %v\n%s", err, back)
	}
	// Each service is in the view with its active attribute (TS 24.623 §6.2),
	// added where absent; an element in its starting form is not stored.
	for _, w := range []string{`<originating-identity-presentation-restriction xmlns="` + NS + `" active="false"/>`,
		`<communication-waiting active="true"/>`, `<communication-diversion xmlns:cp="` + NSCP + `" active="true">`} {
		if !strings.Contains(string(mustView(t, wrap([]byte(`<communication-diversion xmlns:cp="`+NSCP+`"><NoReplyTimer>9</NoReplyTimer></communication-diversion><communication-waiting/>`)))), w) {
			t.Errorf("view lacks %s", w)
		}
	}
	if back, err := FromUtView(mustView(t, wrap([]byte(`<communication-waiting/>`)))); err != nil || strings.Contains(string(back), "waiting") {
		t.Errorf("CW in its starting form stored: %v\n%s", err, back)
	}
	// OIR set by the user to restrict: kept, active="true" written as absent.
	oir := wrap([]byte(`<originating-identity-presentation-restriction/>`))
	if back, err := FromUtView(mustView(t, oir)); err != nil || string(back) != string(oir) {
		t.Errorf("OIR on:\n%s\n%v", back, err)
	}
	// An attribute on the user's empty element is the user's: kept.
	act := wrap([]byte(`<communication-diversion active="false"/>`))
	if back, err := FromUtView(mustView(t, act)); err != nil || ids(t, back) != "" || !strings.Contains(string(back), `active="false"`) {
		t.Errorf("active kept: %v\n%s", err, back)
	}
}

func mustView(t *testing.T, stored []byte) []byte {
	t.Helper()
	v, err := UtView(stored)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestReplace(t *testing.T) {
	cdiv := []byte(`<communication-diversion><NoReplyTimer>20</NoReplyTimer></communication-diversion>`)
	cw := []byte(`<communication-waiting/>`)
	m, err := Replace(nil, wrap(cdiv, cw), true)
	if err != nil {
		t.Fatal(err)
	}
	// CW gone from the document: removed, with its TAS-written operator part.
	m2, err := Replace(m, wrap(cdiv), true)
	if err != nil || strings.Contains(string(m2), "waiting") || !strings.Contains(string(m2), "NoReplyTimer") {
		t.Fatalf("%v\n%s", err, m2)
	}
	// Nothing left: nil.
	if m3, err := Replace(m2, wrap(), true); err != nil || m3 != nil {
		t.Errorf("%v\n%s", err, m3)
	}
	if m3, err := Replace(nil, wrap(), true); err != nil || m3 != nil {
		t.Errorf("nothing to nothing: %v %s", err, m3)
	}
	// The operator's own parts: CDIV keeps it with an empty user part; CW
	// cannot be removed.
	prov := []byte(`<MMTelServices xmlns="` + NS + `"><complete-communication-diversion>` + string(cdiv) +
		`<operator-communication-diversion authorized="true"><total-number-of-diversions-for-each-communication>3</total-number-of-diversions-for-each-communication></operator-communication-diversion></complete-communication-diversion>` +
		`<complete-communication-waiting><communication-waiting/><operator-communication-waiting authorized="true"/></complete-communication-waiting></MMTelServices>`)
	m4, err := Replace(prov, wrap(cw), true)
	if err != nil || strings.Contains(string(m4), "NoReplyTimer") || !strings.Contains(string(m4), "<communication-diversion/>") ||
		!strings.Contains(string(m4), "total-number") {
		t.Errorf("CDIV provisioned: %v\n%s", err, m4)
	}
	if _, err := Replace(prov, wrap(cdiv), true); !errorsIs(err, ErrCannotRemove) {
		t.Errorf("CW provisioned: %v", err)
	}
}

func errorsIs(err, target error) bool { return errors.Is(err, target) }

// FuzzUtView: for any document the TAS can read, the view is valid, and
// what is stored from it is stored again unchanged after another read.
func FuzzUtView(f *testing.F) {
	f.Add(`<simservs xmlns="` + NS + `"/>`)
	f.Add(string(wrap([]byte(`<communication-diversion xmlns:cp="` + NSCP + `"><cp:ruleset><cp:rule id="CFB"><cp:conditions><busy/></cp:conditions><cp:actions/></cp:rule></cp:ruleset></communication-diversion>`))))
	f.Add(string(wrap([]byte(`<communication-waiting active="false"/>`))))
	f.Add(string(wrap([]byte(`<originating-identity-presentation-restriction active = ' 1 '><default-behaviour>presentation-restricted</default-behaviour></originating-identity-presentation-restriction>`))))
	f.Fuzz(func(t *testing.T, doc string) {
		if Check([]byte(doc)) != nil {
			return
		}
		v, err := UtView([]byte(doc))
		if err != nil {
			return
		}
		if err := Check(v); err != nil {
			t.Fatalf("view not valid: %v\n%s", err, v)
		}
		back, err := FromUtView(v)
		if err != nil {
			t.Fatalf("FromUtView: %v\n%s", err, v)
		}
		// What is stored is stable: read and written again, unchanged.
		v2, err := UtView(back)
		if err != nil {
			t.Fatalf("view again: %v\n%s", err, back)
		}
		back2, err := FromUtView(v2)
		if err != nil || string(back2) != string(back) {
			t.Fatalf("stored again:\n%s\nwas\n%s\n%v", back2, back, err)
		}
	})
}

package xcap

import (
	"errors"
	"strings"
	"testing"
)

// doc is a simservs document as the TAS serves it, with white space and a
// comment that must survive every operation.
const doc = `<?xml version="1.0" encoding="UTF-8"?>
<simservs xmlns="http://uri.etsi.org/ngn/params/xml/simservs/xcap" xmlns:cp="urn:ietf:params:xml:ns:common-policy">
  <communication-diversion active="true">
    <NoReplyTimer>20</NoReplyTimer>
    <cp:ruleset>
      <cp:rule id="CFU"><cp:conditions><rule-deactivated/></cp:conditions><cp:actions><forward-to><target/></forward-to></cp:actions></cp:rule>
      <cp:rule id="CFB"><cp:conditions><busy/><rule-deactivated/></cp:conditions><cp:actions><forward-to><target/></forward-to></cp:actions></cp:rule>
      <!-- end of rules -->
    </cp:ruleset>
  </communication-diversion>
  <communication-waiting/>
</simservs>`

func sel(t *testing.T, s string) *Selector {
	t.Helper()
	x, err := parseSelector(s, map[string]string{"ss": ss, "cp": cp}, ss)
	if err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	return x
}

func isConflict(err error, kind string) bool {
	var c *Conflict
	return errors.As(err, &c) && c.Kind == kind
}

func TestGet(t *testing.T) {
	b, attr, err := Get([]byte(doc), sel(t, `simservs/ss:communication-diversion/cp:ruleset/cp:rule[@id="CFB"]`))
	if err != nil || attr || !strings.HasPrefix(string(b), `<cp:rule id="CFB">`) || !strings.HasSuffix(string(b), `</cp:rule>`) {
		t.Errorf("rule: %s %v", b, err)
	}
	// §8.3: no bindings of ancestors added.
	if strings.Contains(string(b), "xmlns") {
		t.Errorf("bindings added: %s", b)
	}
	if b, attr, err := Get([]byte(doc), sel(t, `simservs/communication-diversion/@active`)); err != nil || !attr || string(b) != "true" {
		t.Errorf("attribute: %s %v %v", b, attr, err)
	}
	if b, _, err := Get([]byte(doc), sel(t, `simservs/communication-diversion/cp:ruleset/*[2]`)); err != nil || !strings.Contains(string(b), `id="CFB"`) {
		t.Errorf("by position: %s %v", b, err)
	}
	for _, s := range []string{
		`simservs/communication-diversion/cp:ruleset/cp:rule`, // two: invalid
		`simservs/communication-diversion/cp:ruleset/cp:rule[@id="CFNR"]`,
		`simservs/communication-diversion/cp:ruleset/cp:rule[3]`,
		`other`,
		`simservs/communication-diversion/@missing`,
		`simservs/cp:communication-diversion`, // wrong namespace
	} {
		if _, _, err := Get([]byte(doc), sel(t, s)); !errors.Is(err, ErrNoMatch) {
			t.Errorf("%s: %v", s, err)
		}
	}
	if _, _, err := Get([]byte(doc), sel(t, `simservs/namespace::*`)); !errors.Is(err, ErrUnsupported) {
		t.Errorf("namespace: %v", err)
	}
	if _, _, err := Get([]byte(`<a>`), sel(t, `a`)); err == nil {
		t.Error("broken document read")
	}
}

// The iPhone's rule PUT (temp/xcap/XCAP-03.pcap frame 97): the rule
// replaced, everything else kept octet for octet.
func TestPutReplaceRule(t *testing.T) {
	frag := `<cp:rule xmlns:cp="urn:ietf:params:xml:ns:common-policy" id="CFU">
<cp:conditions xmlns:cp="urn:ietf:params:xml:ns:common-policy">
</cp:conditions>
<cp:actions xmlns:cp="urn:ietf:params:xml:ns:common-policy">
<ss:forward-to xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap">
<ss:target xmlns:ss="http://uri.etsi.org/ngn/params/xml/simservs/xcap">tel:+15550111</ss:target>
</ss:forward-to>
</cp:actions>
</cp:rule>`
	s := sel(t, `simservs/ss:communication-diversion/cp:ruleset/cp:rule[@id="CFU"]`)
	out, err := Put([]byte(doc), s, []byte(frag))
	if err != nil {
		t.Fatal(err)
	}
	old, _, _ := Get([]byte(doc), s)
	if want := strings.Replace(doc, string(old), frag, 1); string(out) != want {
		t.Errorf("got\n%s\nwant\n%s", out, want)
	}
	if b, _, err := Get(out, s); err != nil || string(b) != frag {
		t.Errorf("GET after PUT: %s %v", b, err)
	}
}

func TestPutCreate(t *testing.T) {
	// A third rule: "earliest last", right after the last cp:rule, before the
	// comment.
	frag := `<cp:rule id="CFNR"><cp:conditions><no-answer/></cp:conditions><cp:actions><forward-to><target/></forward-to></cp:actions></cp:rule>`
	out, err := Put([]byte(doc), sel(t, `simservs/communication-diversion/cp:ruleset/cp:rule[@id="CFNR"]`), []byte(frag))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `</cp:rule>`+frag+"\n      <!-- end of rules -->") {
		t.Errorf("position:\n%s", out)
	}
	// An element whose name has no sibling: last, after the text before the
	// parent's end tag.
	out, err = Put([]byte(doc), sel(t, `simservs/originating-identity-presentation-restriction`), []byte(`<originating-identity-presentation-restriction active="false"/>`))
	if err != nil || !strings.Contains(string(out), "<communication-waiting/>\n<originating-identity-presentation-restriction active=\"false\"/></simservs>") {
		t.Errorf("new service:\n%s\n%v", out, err)
	}
	// Into an empty-element tag.
	out, err = Put([]byte(`<simservs xmlns="`+ss+`" />`), sel(t, `simservs/communication-waiting`), []byte(`<communication-waiting/>`))
	if err != nil || string(out) != `<simservs xmlns="`+ss+`"><communication-waiting/></simservs>` {
		t.Errorf("empty parent: %s %v", out, err)
	}
	// Positions (§8.2.3 "earliest nth").
	base := `<simservs xmlns="` + ss + `"><x n="1"/><y/><x n="2"/></simservs>`
	for s, want := range map[string]string{
		`simservs/x[1]`:           `<simservs xmlns="` + ss + `"><x n="new"/><y/><x n="2"/></simservs>`, // replaces
		`simservs/x[1][@n="new"]`: `<simservs xmlns="` + ss + `"><x n="new"/><x n="1"/><y/><x n="2"/></simservs>`,
		`simservs/x[3]`:           `<simservs xmlns="` + ss + `"><x n="1"/><y/><x n="2"/><x n="new"/></simservs>`,
		`simservs/*[2]`:           ``, // replaces <y/> by an x: then *[2] selects it
	} {
		out, err := Put([]byte(base), sel(t, s), []byte(`<x n="new"/>`))
		if want == "" {
			if err != nil || string(out) != `<simservs xmlns="`+ss+`"><x n="1"/><x n="new"/><x n="2"/></simservs>` {
				t.Errorf("%s: %s %v", s, out, err)
			}
			continue
		}
		if err != nil || string(out) != want {
			t.Errorf("%s: %s %v", s, out, err)
		}
	}
	if _, err := Put([]byte(base), sel(t, `simservs/x[4]`), []byte(`<x/>`)); !isConflict(err, "cannot-insert") {
		t.Errorf("x[4]: %v", err)
	}
}

func TestPutConflicts(t *testing.T) {
	rule := `simservs/communication-diversion/cp:ruleset/cp:rule[@id="CFU"]`
	for _, c := range []struct{ sel, frag, kind string }{
		// The id does not match the selector (the iPhone's id="" PUT,
		// XCAP-02 frame 114, against a rule that exists would do this).
		{rule, `<cp:rule id="X"/>`, "cannot-insert"},
		{`simservs/communication-diversion/cp:ruleset/cp:rule[@id=""]`, `<cp:rule id="CFU"/>`, "cannot-insert"},
		{`simservs/other/cp:rule`, `<cp:rule/>`, "no-parent"},
		{rule, `<cp:rule id="CFU"/><cp:rule/>`, "not-xml-frag"},
		{rule, `<cp:rule id="CFU">`, "not-xml-frag"},
		{rule, `<?xml version="1.0"?><cp:rule id="CFU"/>`, "not-xml-frag"},
		{rule, `<zz:rule id="CFU"/>`, "not-xml-frag"},
		{rule, "<cp:rule id=\"CFU\">\xff</cp:rule>", "not-utf-8"},
		{`simservs/communication-diversion/cp:ruleset/cp:rule`, `<cp:rule/>`, "cannot-insert"},
		{`simservs`, `<simservs xmlns="urn:other"/>`, "cannot-insert"},
		{`other`, `<other/>`, "cannot-insert"},
		{`simservs`, `<simservs/>`, "cannot-insert"}, // no namespace: not ss:simservs
	} {
		if _, err := Put([]byte(doc), sel(t, c.sel), []byte(c.frag)); !isConflict(err, c.kind) {
			t.Errorf("%s %s: %v, want %s", c.sel, c.frag, err, c.kind)
		}
	}
	if _, err := Put([]byte(doc), sel(t, `simservs/namespace::*`), []byte(`<x/>`)); !errors.Is(err, ErrNamespace) {
		t.Errorf("namespace: %v", err)
	}
	// The whole document's root replaced.
	if out, err := Put([]byte(doc), sel(t, `simservs`), []byte(`<simservs xmlns="`+ss+`"/>`)); err != nil || !strings.HasSuffix(string(out), "?>\n<simservs xmlns=\""+ss+"\"/>") {
		t.Errorf("root: %s %v", out, err)
	}
	r := (&Conflict{Kind: "no-parent", Phrase: `a "b" <c>`}).Report()
	if !strings.Contains(string(r), `<no-parent phrase="a &#34;b&#34; &lt;c&gt;"/>`) {
		t.Errorf("report %s", r)
	}
}

func TestDelete(t *testing.T) {
	s := sel(t, `simservs/communication-diversion/cp:ruleset/cp:rule[@id="CFB"]`)
	old, _, _ := Get([]byte(doc), s)
	out, err := Delete([]byte(doc), s)
	if err != nil || string(out) != strings.Replace(doc, string(old), "", 1) {
		t.Errorf("%s %v", out, err)
	}
	if _, err := Delete(out, s); !errors.Is(err, ErrNoMatch) {
		t.Errorf("again: %v", err)
	}
	// [1] of two would then select the other: §8.4 cannot-delete.
	if _, err := Delete([]byte(doc), sel(t, `simservs/communication-diversion/cp:ruleset/cp:rule[1]`)); !isConflict(err, "cannot-delete") {
		t.Errorf("positional: %v", err)
	}
	if _, err := Delete([]byte(doc), sel(t, `simservs`)); !isConflict(err, "cannot-delete") {
		t.Errorf("root: %v", err)
	}
	if _, err := Delete([]byte(doc), sel(t, `simservs/namespace::*`)); !errors.Is(err, ErrNamespace) {
		t.Errorf("namespace: %v", err)
	}
}

func FuzzPut(f *testing.F) {
	f.Add(doc, `simservs/communication-diversion/cp:ruleset/cp:rule[@id="CFU"]`, `<cp:rule id="CFU"/>`)
	f.Add(doc, `simservs/communication-diversion/cp:ruleset/cp:rule[@id="X"]`, `<cp:rule id="X"/>`)
	f.Add(`<simservs xmlns="`+ss+`"/>`, `simservs/x[1]`, `<x/>`)
	f.Fuzz(func(t *testing.T, d, s, frag string) {
		x, err := parseSelector(s, map[string]string{"ss": ss, "cp": cp}, ss)
		if err != nil {
			return
		}
		out, err := Put([]byte(d), x, []byte(frag))
		if err == nil {
			if x.Attribute != nil || x.Namespace {
				t.Fatal("attribute or namespace put")
			}
			got, _, err := Get(out, x)
			if err != nil || strings.TrimSpace(string(got)) != strings.TrimSpace(frag) {
				t.Fatalf("GET after PUT: %q %v, put %q", got, err, frag)
			}
		}
		if out, err := Delete([]byte(d), x); err == nil {
			if _, _, err := Get(out, x); err == nil {
				t.Fatal("still selected after DELETE")
			}
		}
	})
}

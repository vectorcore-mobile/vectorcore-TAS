package xcap

import (
	"errors"
	"net/url"
	"strings"
	"testing"
)

const (
	ss = "http://uri.etsi.org/ngn/params/xml/simservs/xcap"
	cp = "urn:ietf:params:xml:ns:common-policy"
)

// The request lines of the iPhone captures (temp/xcap/XCAP-02.pcap frames 44
// and 84, XCAP-02 frame 104), user anonymised.
const (
	iphoneDoc  = "/simservs.ngn.etsi.org/users/sip:+15550100@ims.example.net/simservs.xml/~~/simservs/ss:communication-diversion?xmlns(ss=http://uri.etsi.org/ngn/params/xml/simservs/xcap)"
	iphoneRule = "/simservs.ngn.etsi.org/users/sip:+15550100@ims.example.net/simservs.xml/~~/simservs/ss:communication-diversion/cp:ruleset/cp:rule%5B@id=%22CFU%22%5D?xmlns(ss=http://uri.etsi.org/ngn/params/xml/simservs/xcap)xmlns(cp=urn:ietf:params:xml:ns:common-policy)"
	iphoneNoID = "/simservs.ngn.etsi.org/users/sip:+15550100@ims.example.net/simservs.xml/~~/simservs/ss:communication-diversion/cp:ruleset/cp:rule%5B@id=%22%22%5D?xmlns(ss=http://uri.etsi.org/ngn/params/xml/simservs/xcap)xmlns(cp=urn:ietf:params:xml:ns:common-policy)"
)

func parse(t *testing.T, root, requestURI string) (Ref, error) {
	t.Helper()
	u, err := url.ParseRequestURI(requestURI)
	if err != nil {
		t.Fatal(err)
	}
	return ParseRef(root, u.EscapedPath(), u.RawQuery, ss)
}

func TestParseRefIPhone(t *testing.T) {
	r, err := parse(t, "/", iphoneDoc)
	if err != nil {
		t.Fatal(err)
	}
	if r.AUID != "simservs.ngn.etsi.org" || r.Global || r.XUI != "sip:+15550100@ims.example.net" || r.Document != "simservs.xml" {
		t.Errorf("%+v", r)
	}
	if s := r.Node; s == nil || len(s.Steps) != 2 || s.Steps[0].Name.Space != ss || s.Steps[0].Name.Local != "simservs" ||
		s.Steps[1].Name.Space != ss || s.Steps[1].Name.Local != "communication-diversion" {
		t.Errorf("node %+v", r.Node)
	}

	r, err = parse(t, "/", iphoneRule)
	if err != nil {
		t.Fatal(err)
	}
	s := r.Node
	if len(s.Steps) != 4 || s.Steps[2].Name.Space != cp || s.Steps[2].Name.Local != "ruleset" {
		t.Fatalf("node %+v", s)
	}
	rule := s.Steps[3]
	if rule.Name.Space != cp || rule.Name.Local != "rule" || rule.Attr == nil || rule.Attr.Name.Space != "" ||
		rule.Attr.Name.Local != "id" || rule.Attr.Value != "CFU" || rule.Position != 0 {
		t.Errorf("rule step %+v %+v", rule, rule.Attr)
	}
	if got := s.String(); got != `simservs/communication-diversion/ruleset/rule[@id="CFU"]` {
		t.Errorf("String %q", got)
	}

	if r, err = parse(t, "/", iphoneNoID); err != nil || r.Node.Steps[3].Attr.Value != "" {
		t.Errorf("empty id: %+v %v", r, err)
	}
}

func TestParseRefDocument(t *testing.T) {
	for _, c := range []struct{ root, uri, xui, doc string }{
		{"/", "/simservs.ngn.etsi.org/users/sip:%2B15550100@ims.example.net/simservs.xml", "sip:+15550100@ims.example.net", "simservs.xml"},
		{"/xcap", "/xcap/simservs.ngn.etsi.org/users/tel:+15550100/simservs.xml", "tel:+15550100", "simservs.xml"},
		{"/xcap/", "/xcap/simservs.ngn.etsi.org/users/tel:+15550100/dir/simservs.xml", "tel:+15550100", "dir/simservs.xml"},
		// §6: %7E%7E is the separator too; a trailing slash before it.
		{"/", "/simservs.ngn.etsi.org/users/tel:+15550100/simservs.xml/%7E%7E/simservs", "tel:+15550100", "simservs.xml"},
	} {
		r, err := parse(t, c.root, c.uri)
		if err != nil || r.XUI != c.xui || r.Document != c.doc {
			t.Errorf("%s: %+v %v", c.uri, r, err)
		}
	}
	r, err := parse(t, "/", "/simservs.ngn.etsi.org/global/index")
	if err != nil || !r.Global || r.Document != "index" || r.XUI != "" {
		t.Errorf("global: %+v %v", r, err)
	}
	for _, c := range []struct{ root, uri string }{
		{"/", "/"},
		{"/", "/simservs.ngn.etsi.org"},
		{"/", "/simservs.ngn.etsi.org/users/tel:+15550100"},
		{"/", "/simservs.ngn.etsi.org/other/x/y"},
		{"/xcap", "/simservs.ngn.etsi.org/users/tel:+15550100/simservs.xml"},
		{"/xcap", "/xcapx/simservs.ngn.etsi.org/users/tel:+15550100/simservs.xml"},
	} {
		if _, err := parse(t, c.root, c.uri); !errors.Is(err, ErrNotXCAP) {
			t.Errorf("%s under %s: %v", c.uri, c.root, err)
		}
	}
}

func TestParseSelector(t *testing.T) {
	ns := map[string]string{"cp": cp, "ss": ss}
	for in, want := range map[string]string{
		`simservs`:                         `simservs`,
		`*/communication-diversion`:        `*/communication-diversion`,
		`simservs/x[2]`:                    `simservs/x[2]`,
		`simservs/x[2][@a="b"]`:            `simservs/x[2][@a="b"]`,
		`simservs/x[@a='b/c]d']`:           `simservs/x[@a="b/c]d"]`,
		`simservs/x[@a="&quot;&#65;&lt;"]`: `simservs/x[@a=""A<"]`,
		`simservs/x/@active`:               `simservs/x/@active`,
		`simservs/namespace::*`:            `simservs/namespace::*`,
	} {
		s, err := parseSelector(in, ns, ss)
		if err != nil {
			t.Errorf("%s: %v", in, err)
			continue
		}
		if got := s.String(); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
	for _, in := range []string{
		``, `/`, `simservs/`, `simservs//x`, `@a`, `namespace::*`,
		`simservs/x[0]`, `simservs/x[a]`, `simservs/x[1`, `simservs/x]`, `simservs/x[@a=b]`,
		`simservs/x[@a="b]`, `simservs/x[@a="b"][@c="d"]`, `simservs/x[@a="b"][1]`, `simservs/x[1][2]`,
		`simservs/x[1][@a="b"][@c="d"]`, `simservs/x[@a="<"]`, `simservs/x[@a="&bad;"]`,
		`zz:simservs`, `simservs/@a/b`, `simservs/1x`, `simservs/a b`, `simservs/x[@zz:a="b"]`,
	} {
		if _, err := parseSelector(in, ns, ss); !errors.Is(err, ErrSelector) {
			t.Errorf("%q accepted: %v", in, err)
		}
	}
}

func TestBindings(t *testing.T) {
	got, err := bindings(`xmlns(a=urn:x)  xmlns(b=urn:y^(1^))xpointer(/foo)xmlns(c=urn:z)`)
	if err != nil || got["a"] != "urn:x" || got["b"] != "urn:y(1)" || got["c"] != "urn:z" || len(got) != 3 {
		t.Errorf("%v %v", got, err)
	}
	for _, in := range []string{`xmlns(a=urn:x`, `xmlns`, `(a=b)`, `xmlns(=urn:x)`, `xmlns(a)`, `xmlns(a=b^x)`, `xmlns(1a=b)`} {
		if _, err := bindings(in); !errors.Is(err, ErrSelector) {
			t.Errorf("%q accepted: %v", in, err)
		}
	}
	if got, err := bindings(""); err != nil || len(got) != 0 {
		t.Errorf("empty: %v %v", got, err)
	}
}

func FuzzParseRef(f *testing.F) {
	for _, u := range []string{iphoneDoc, iphoneRule, iphoneNoID} {
		p, q, _ := strings.Cut(u, "?")
		f.Add(p, q)
	}
	f.Add("/a/users/b/c/~~/x[1][@y='z']/@w", "xmlns(p=urn:q)")
	f.Fuzz(func(t *testing.T, path, query string) {
		r, err := ParseRef("/", path, query, ss)
		if err != nil {
			return
		}
		if r.AUID == "" || r.Document == "" {
			t.Fatalf("accepted without AUID or document: %+v", r)
		}
		if r.Node != nil {
			if len(r.Node.Steps) == 0 {
				t.Fatal("selector without steps")
			}
			_ = r.Node.String()
		}
	})
}

// Package xcap is the XML Configuration Access Protocol of RFC 4825: XCAP URIs
// (document selector, node selector, namespace bindings) and, on a document
// held as bytes, the selection, insertion, replacement and removal of
// elements. It knows no application usage: what a document means is the
// caller's business.
package xcap

import (
	"encoding/xml"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode"
)

// ErrNotXCAP: the request URI is not under the XCAP root, or has no document
// selector. ErrSelector: the node selector or its namespace bindings cannot be
// read (RFC 4825 §6.3, §6.4).
var (
	ErrNotXCAP  = errors.New("xcap: not an XCAP URI")
	ErrSelector = errors.New("xcap: invalid node selector")
)

// Ref is an XCAP resource: a document, or a part of it chosen by a node
// selector (RFC 4825 §6).
type Ref struct {
	AUID     string // application usage, the first segment of the document selector (§6.2)
	Global   bool   // the "global" tree; otherwise "users"
	XUI      string // the user, percent-decoded (§6.2); empty in the global tree
	Document string // the rest of the document selector, e.g. "simservs.xml"
	Node     *Selector
}

// Selector is a node selector (RFC 4825 §6.3): element steps, then
// optionally an attribute or the namespace bindings.
type Selector struct {
	Steps     []Step
	Attribute *xml.Name // attribute-selector; nil: none
	Namespace bool      // namespace-selector "namespace::*"
}

// Step selects one element: by name (or any), position and attribute value.
type Step struct {
	Name     xml.Name // expanded: Space is the namespace URI
	Any      bool     // "*"
	Position int      // 1-based; 0: none
	Attr     *AttrTest
}

// AttrTest is the predicate [@name="value"].
type AttrTest struct {
	Name  xml.Name // expanded; an unprefixed attribute is in no namespace
	Value string   // with character and entity references replaced
}

// String gives the selector in its internal form (§6.3), for logs.
func (s *Selector) String() string {
	var b strings.Builder
	for i, st := range s.Steps {
		if i > 0 {
			b.WriteByte('/')
		}
		if st.Any {
			b.WriteByte('*')
		} else {
			b.WriteString(st.Name.Local)
		}
		if st.Position > 0 {
			b.WriteString("[" + strconv.Itoa(st.Position) + "]")
		}
		if st.Attr != nil {
			b.WriteString(`[@` + st.Attr.Name.Local + `="` + st.Attr.Value + `"]`)
		}
	}
	switch {
	case s.Attribute != nil:
		b.WriteString("/@" + s.Attribute.Local)
	case s.Namespace:
		b.WriteString("/namespace::*")
	}
	return b.String()
}

// ParseRef reads an XCAP request URI. root is the path of the XCAP root URI
// (§6.1, e.g. "/" or "/xcap"); escapedPath is the request path as sent
// (url.URL.EscapedPath), so that "~~" is found before percent-decoding;
// rawQuery holds the namespace bindings (§6.4). defaultNS is the application
// usage's default document namespace, for unprefixed names in the node
// selector.
func ParseRef(root, escapedPath, rawQuery, defaultNS string) (Ref, error) {
	root = "/" + strings.Trim(root, "/")
	p := escapedPath
	if root != "/" {
		if p != root && !strings.HasPrefix(p, root+"/") {
			return Ref{}, ErrNotXCAP
		}
		p = p[len(root):]
	}
	p = strings.TrimPrefix(p, "/")
	// §6: the first "~~" path segment separates the node selector; %7E%7E is
	// the same.
	docPart, nodePart, hasNode := cutSeparator(p)
	segs := strings.Split(strings.TrimSuffix(docPart, "/"), "/")
	for i, s := range segs {
		v, err := url.PathUnescape(s)
		if err != nil {
			return Ref{}, fmt.Errorf("%w: %v", ErrNotXCAP, err)
		}
		segs[i] = v
	}
	// §6.2: AUID, then "users"/XUI or "global", then the document.
	var r Ref
	switch {
	case len(segs) >= 4 && segs[1] == "users":
		r.AUID, r.XUI, r.Document = segs[0], segs[2], strings.Join(segs[3:], "/")
	case len(segs) >= 3 && segs[1] == "global":
		r.AUID, r.Global, r.Document = segs[0], true, strings.Join(segs[2:], "/")
	default:
		return Ref{}, ErrNotXCAP
	}
	if r.AUID == "" || r.Document == "" || (!r.Global && r.XUI == "") {
		return Ref{}, ErrNotXCAP
	}
	if !hasNode {
		return r, nil
	}
	sel, err := url.PathUnescape(nodePart)
	if err != nil {
		return Ref{}, fmt.Errorf("%w: %v", ErrSelector, err)
	}
	q, err := url.PathUnescape(rawQuery)
	if err != nil {
		return Ref{}, fmt.Errorf("%w: %v", ErrSelector, err)
	}
	ns, err := bindings(q)
	if err != nil {
		return Ref{}, err
	}
	if r.Node, err = parseSelector(sel, ns, defaultNS); err != nil {
		return Ref{}, err
	}
	return r, nil
}

// cutSeparator splits p at its first "~~" path segment.
func cutSeparator(p string) (doc, node string, ok bool) {
	segs := strings.Split(p, "/")
	for i, s := range segs {
		if s == "~~" || strings.EqualFold(s, "%7E%7E") {
			return strings.Join(segs[:i], "/"), strings.Join(segs[i+1:], "/"), true
		}
	}
	return p, "", false
}

// bindings reads the xmlns() pointer parts of the query (RFC 4825 §6.4;
// XPointer framework §3.3: SchemeName "(" SchemeData ")", "^" escaping
// "(", ")" and "^"; xmlns() scheme: "prefix=uri"). Parts of other schemes are
// ignored, as §6.4 requires.
func bindings(q string) (map[string]string, error) {
	ns := map[string]string{}
	for i := 0; i < len(q); {
		for i < len(q) && (q[i] == ' ' || q[i] == '\t' || q[i] == '\r' || q[i] == '\n') {
			i++
		}
		if i == len(q) {
			break
		}
		open := strings.IndexByte(q[i:], '(')
		if open <= 0 {
			return nil, fmt.Errorf("%w: namespace bindings %q", ErrSelector, q)
		}
		scheme := q[i : i+open]
		j, depth := i+open+1, 1
		var data strings.Builder
		for ; j < len(q) && depth > 0; j++ {
			switch c := q[j]; {
			case c == '^':
				if j+1 == len(q) || !strings.ContainsRune("()^", rune(q[j+1])) {
					return nil, fmt.Errorf("%w: namespace bindings %q", ErrSelector, q)
				}
				j++
				data.WriteByte(q[j])
			case c == '(':
				depth++
				data.WriteByte(c)
			case c == ')':
				if depth--; depth > 0 {
					data.WriteByte(c)
				}
			default:
				data.WriteByte(c)
			}
		}
		if depth != 0 {
			return nil, fmt.Errorf("%w: namespace bindings %q", ErrSelector, q)
		}
		if scheme == "xmlns" {
			prefix, uri, ok := strings.Cut(data.String(), "=")
			prefix, uri = strings.TrimSpace(prefix), strings.TrimSpace(uri)
			if !ok || !isNCName(prefix) || uri == "" {
				return nil, fmt.Errorf("%w: xmlns(%s)", ErrSelector, data.String())
			}
			ns[prefix] = uri
		}
		i = j
	}
	return ns, nil
}

// parseSelector reads a percent-decoded node selector (RFC 4825 §6.3).
func parseSelector(s string, ns map[string]string, defaultNS string) (*Selector, error) {
	steps, err := splitSteps(s)
	if err != nil {
		return nil, err
	}
	sel := &Selector{}
	for i, st := range steps {
		last := i == len(steps)-1
		switch {
		case last && i > 0 && st == "namespace::*":
			sel.Namespace = true
			continue
		case last && i > 0 && strings.HasPrefix(st, "@"):
			n, err := expand(st[1:], ns, "")
			if err != nil {
				return nil, err
			}
			sel.Attribute = &n
			continue
		}
		step, err := parseStep(st, ns, defaultNS)
		if err != nil {
			return nil, err
		}
		sel.Steps = append(sel.Steps, step)
	}
	if len(sel.Steps) == 0 {
		return nil, fmt.Errorf("%w: %q", ErrSelector, s)
	}
	return sel, nil
}

// splitSteps splits at "/" outside quoted attribute values.
func splitSteps(s string) ([]string, error) {
	var out []string
	var quote byte
	start := 0
	for i := 0; i < len(s); i++ {
		switch c := s[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '/':
			out = append(out, s[start:i])
			start = i + 1
		}
	}
	if quote != 0 {
		return nil, fmt.Errorf("%w: unclosed quote in %q", ErrSelector, s)
	}
	out = append(out, s[start:])
	for _, st := range out {
		if st == "" {
			return nil, fmt.Errorf("%w: empty step in %q", ErrSelector, s)
		}
	}
	return out, nil
}

// parseStep reads by-name, by-pos, by-attr or by-pos-attr (§6.3).
// Extension selectors are not understood: an error.
func parseStep(s string, ns map[string]string, defaultNS string) (Step, error) {
	bad := func() (Step, error) { return Step{}, fmt.Errorf("%w: step %q", ErrSelector, s) }
	name, rest, _ := strings.Cut(s, "[")
	var st Step
	if name == "*" {
		st.Any = true
	} else {
		n, err := expand(name, ns, defaultNS)
		if err != nil {
			return Step{}, err
		}
		st.Name = n
	}
	if rest == "" {
		if strings.Contains(s, "[") {
			return bad()
		}
		return st, nil
	}
	preds := "[" + rest
	for n := 0; preds != ""; n++ {
		if n == 2 || preds[0] != '[' {
			return bad()
		}
		end := predicateEnd(preds)
		if end < 0 {
			return bad()
		}
		p := preds[1:end]
		preds = preds[end+1:]
		switch {
		case strings.HasPrefix(p, "@"):
			if st.Attr != nil {
				return bad()
			}
			a, err := parseAttrTest(p[1:], ns)
			if err != nil {
				return Step{}, err
			}
			st.Attr = &a
		default:
			// by-pos-attr has the position first.
			if n != 0 || st.Position != 0 || p == "" || strings.TrimLeft(p, "0123456789") != "" {
				return bad()
			}
			v, err := strconv.Atoi(p)
			if err != nil || v < 1 {
				return bad()
			}
			st.Position = v
		}
	}
	return st, nil
}

// predicateEnd is the index of the "]" closing the predicate that starts
// p, outside quotes; -1 if none.
func predicateEnd(p string) int {
	var quote byte
	for i := 1; i < len(p); i++ {
		switch c := p[i]; {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == ']':
			return i
		}
	}
	return -1
}

// parseAttrTest reads `name="value"` or `name='value'`; the value is an
// AttValue (XML 1.0 production 10), so references in it are replaced.
func parseAttrTest(s string, ns map[string]string) (AttrTest, error) {
	name, v, ok := strings.Cut(s, "=")
	if !ok || len(v) < 2 || (v[0] != '"' && v[0] != '\'') || v[len(v)-1] != v[0] {
		return AttrTest{}, fmt.Errorf("%w: attribute test %q", ErrSelector, s)
	}
	n, err := expand(name, ns, "")
	if err != nil {
		return AttrTest{}, err
	}
	raw := v[1 : len(v)-1]
	if strings.ContainsAny(raw, "<"+v[:1]) {
		return AttrTest{}, fmt.Errorf("%w: attribute value %q", ErrSelector, raw)
	}
	var x struct {
		V string `xml:"v,attr"`
	}
	if err := xml.Unmarshal([]byte(`<x v=`+v[:1]+raw+v[:1]+`/>`), &x); err != nil {
		return AttrTest{}, fmt.Errorf("%w: attribute value %q", ErrSelector, raw)
	}
	return AttrTest{Name: n, Value: x.V}, nil
}

// expand turns a QName into an expanded name with the bindings of the query;
// an unprefixed name gets def (§6.3: the application usage's default
// document namespace for elements, no namespace for attributes).
func expand(qname string, ns map[string]string, def string) (xml.Name, error) {
	prefix, local, ok := strings.Cut(qname, ":")
	if !ok {
		prefix, local = "", qname
	}
	if !isNCName(local) || (ok && !isNCName(prefix)) {
		return xml.Name{}, fmt.Errorf("%w: name %q", ErrSelector, qname)
	}
	if !ok {
		return xml.Name{Space: def, Local: local}, nil
	}
	uri, bound := ns[prefix]
	if !bound {
		return xml.Name{}, fmt.Errorf("%w: prefix %q has no xmlns() binding", ErrSelector, prefix)
	}
	return xml.Name{Space: uri, Local: local}, nil
}

// isNCName is a loose check of the NCName production (Namespaces in XML
// §3): a letter or "_" first, then letters, digits, ".", "-", "_".
func isNCName(s string) bool {
	for i, r := range s {
		switch {
		case unicode.IsLetter(r) || r == '_':
		case i > 0 && (unicode.IsDigit(r) || r == '.' || r == '-' || unicode.Is(unicode.Mn, r)):
		default:
			return false
		}
	}
	return s != ""
}

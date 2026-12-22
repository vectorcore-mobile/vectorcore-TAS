package xcap

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"unicode/utf8"
)

// Errors of the element operations. ErrNoMatch: the node selector selects
// nothing, or more than one node (RFC 4825 §8.3, §8.4: 404). ErrNamespace: a
// PUT or DELETE of namespace bindings (§8.2, §8.4: 405, Allow: GET).
// ErrUnsupported: a part of RFC 4825 this server does not implement.
var (
	ErrNoMatch     = errors.New("xcap: the node selector selects no single node")
	ErrNamespace   = errors.New("xcap: namespace bindings can only be fetched")
	ErrUnsupported = errors.New("xcap: not implemented")
)

// Conflict is a 409 with a detailed conflict report (RFC 4825 §11).
type Conflict struct {
	Kind   string // the error element: no-parent, cannot-insert, cannot-delete, not-xml-frag, not-utf-8, schema-validation-error, constraint-failure
	Phrase string // text for a person (§11.1 "phrase")
}

func (c *Conflict) Error() string {
	if c.Phrase == "" {
		return "xcap: conflict: " + c.Kind
	}
	return "xcap: conflict: " + c.Kind + ": " + c.Phrase
}

// ErrorType is the MIME type of a conflict report (§11).
const ErrorType = "application/xcap-error+xml"

// Report is the application/xcap-error+xml document (§11.2).
func (c *Conflict) Report() []byte {
	var b bytes.Buffer
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" + `<xcap-error xmlns="urn:ietf:params:xml:ns:xcap-error"><` + c.Kind)
	if c.Phrase != "" {
		b.WriteString(` phrase="`)
		_ = xml.EscapeText(&b, []byte(c.Phrase))
		b.WriteString(`"`)
	}
	b.WriteString(`/></xcap-error>`)
	return b.Bytes()
}

func conflict(kind, format string, a ...any) error {
	return &Conflict{Kind: kind, Phrase: fmt.Sprintf(format, a...)}
}

// match returns the elements of cands that the step selects, in document
// order (§6.3: name, then the predicates in order).
func match(cands []*elem, st Step) []*elem {
	var out []*elem
	for _, c := range cands {
		if st.Any || c.name == st.Name {
			out = append(out, c)
		}
	}
	if st.Position > 0 {
		if st.Position > len(out) {
			return nil
		}
		out = out[st.Position-1 : st.Position]
	}
	if st.Attr != nil {
		var kept []*elem
		for _, c := range out {
			if v, ok := c.attr(st.Attr.Name); ok && v == st.Attr.Value {
				kept = append(kept, c)
			}
		}
		out = kept
	}
	return out
}

// find evaluates element steps from the document root (§6.3): each step must
// select exactly one element.
func find(root *elem, steps []Step) (*elem, error) {
	cands := []*elem{root} // the document's only child is the root element
	var cur *elem
	for _, st := range steps {
		m := match(cands, st)
		if len(m) != 1 {
			return nil, ErrNoMatch
		}
		cur = m[0]
		cands = cur.children
	}
	return cur, nil
}

func readDoc(doc []byte) (*elem, error) {
	root, err := scan(doc, nil, true)
	if err != nil {
		return nil, fmt.Errorf("xcap: stored document: %w", err)
	}
	return root, nil
}

// Get returns what the selector selects (§8.3): an element as it is in the
// document, without namespace bindings of its ancestors added; or an
// attribute value (attr true). Namespace bindings: ErrUnsupported.
func Get(doc []byte, sel *Selector) (body []byte, attr bool, err error) {
	if sel.Namespace {
		// OPEN: RFC 4825 §8.3/§10 — application/xcap-ns+xml is not built; no
		// client seen so far asks for it.
		return nil, false, ErrUnsupported
	}
	root, err := readDoc(doc)
	if err != nil {
		return nil, false, err
	}
	e, err := find(root, sel.Steps)
	if err != nil {
		return nil, false, err
	}
	if sel.Attribute != nil {
		v, ok := e.attr(*sel.Attribute)
		if !ok {
			return nil, false, ErrNoMatch
		}
		var b bytes.Buffer
		_ = xml.EscapeText(&b, []byte(v))
		return b.Bytes(), true, nil
	}
	return doc[e.start:e.end], false, nil
}

// Put places an element in the document (§8.2): it replaces the element the
// selector selects, or is inserted as a new child of the parent (§8.2.3) so
// that the selector then selects it. frag is the request body, an XML
// fragment body with one element (§8.2.2); its unprefixed names take the
// default namespace in force at the parent. The caller checks the
// Content-Type and validates the result against the application usage
// (§8.2.5).
func Put(doc []byte, sel *Selector, frag []byte) ([]byte, error) {
	switch {
	case sel.Namespace:
		return nil, ErrNamespace
	case sel.Attribute != nil:
		// OPEN: RFC 4825 §7.7 — attribute PUT is not built; the captured
		// phones replace elements only.
		return nil, ErrUnsupported
	}
	if !utf8.Valid(frag) {
		return nil, conflict("not-utf-8", "the body is not UTF-8")
	}
	root, err := readDoc(doc)
	if err != nil {
		return nil, err
	}
	steps := sel.Steps
	last := steps[len(steps)-1]
	var parent *elem
	cands := []*elem{root}
	var scope map[string]string
	if len(steps) > 1 {
		if parent, err = find(root, steps[:len(steps)-1]); err != nil {
			return nil, conflict("no-parent", "the parent element does not exist")
		}
		cands, scope = parent.children, parent.scope
	}
	if _, err := scan(frag, scope, false); err != nil {
		return nil, conflict("not-xml-frag", "%v", err)
	}
	var out []byte
	var at int
	switch m := match(cands, last); {
	case len(m) == 1: // §8.2.4 replacement
		at = m[0].start
		out = replace(doc, m[0].start, m[0].end, frag)
	case len(m) > 1:
		return nil, conflict("cannot-insert", "the selector selects more than one element")
	case parent == nil:
		return nil, conflict("cannot-insert", "the document has its root element")
	default: // §8.2.3 creation
		if out, at, err = insert(doc, parent, last, frag); err != nil {
			return nil, err
		}
	}
	// §8.2.4, §7.4: the request URI must now select the element placed.
	root2, err := scan(out, nil, true)
	if err != nil {
		return nil, conflict("not-xml-frag", "%v", err)
	}
	if e, err := find(root2, steps); err != nil || e.start != at {
		return nil, conflict("cannot-insert", "the selector would not select the element put")
	}
	return out, nil
}

// insert puts frag into parent at the position §8.2.3 gives.
func insert(doc []byte, parent *elem, st Step, frag []byte) ([]byte, int, error) {
	var same []*elem
	for _, c := range parent.children {
		if st.Any || c.name == st.Name {
			same = append(same, c)
		}
	}
	at := -1
	switch {
	case st.Position > 1:
		// "earliest nth": after the (n-1)th sibling of that name (any name
		// for a wildcard), as many sibling nodes after it as possible.
		if len(same) < st.Position-1 {
			return nil, 0, conflict("cannot-insert", "fewer than %d elements before position %d", st.Position-1, st.Position)
		}
		at = same[st.Position-2].end
	case st.Position == 1 && len(same) > 0:
		// Just before the first element of that name.
		at = same[0].start
	case len(same) > 0:
		// "earliest last": no element of that name after it, as many
		// sibling nodes after it as possible.
		at = same[len(same)-1].end
	}
	if at >= 0 {
		return replace(doc, at, at, frag), at, nil
	}
	// The last element child, after any text, comments and processing
	// instructions that followed the former last one.
	if parent.open == parent.end {
		// An empty-element tag: give it content and an end tag.
		tag := doc[parent.start:parent.open]
		open := append(append([]byte{}, bytes.TrimRight(tag[:len(tag)-2], " \t\r\n")...), '>')
		at = parent.start + len(open)
		with := append(append(open, frag...), []byte("</"+qname(parent.qname)+">")...)
		return replace(doc, parent.start, parent.end, with), at, nil
	}
	at = bytes.LastIndex(doc[:parent.end], []byte("</"))
	return replace(doc, at, at, frag), at, nil
}

func qname(n xml.Name) string {
	if n.Space == "" {
		return n.Local
	}
	return n.Space + ":" + n.Local
}

// Delete removes the element the selector selects (§8.4), keeping the white
// space around it. Removing the root element is refused (the document would
// be left without one).
func Delete(doc []byte, sel *Selector) ([]byte, error) {
	switch {
	case sel.Namespace:
		return nil, ErrNamespace
	case sel.Attribute != nil:
		// OPEN: RFC 4825 §7.8 — attribute DELETE is not built.
		return nil, ErrUnsupported
	}
	root, err := readDoc(doc)
	if err != nil {
		return nil, err
	}
	e, err := find(root, sel.Steps)
	if err != nil {
		return nil, err
	}
	if e == root {
		return nil, conflict("cannot-delete", "the root element cannot be removed; delete the document")
	}
	out := replace(doc, e.start, e.end, nil)
	root2, err := scan(out, nil, true)
	if err != nil {
		return nil, err
	}
	// §8.4: the request URI must not then select another element.
	if _, err := find(root2, sel.Steps); err == nil {
		return nil, conflict("cannot-delete", "the selector would then select another element")
	}
	return out, nil
}

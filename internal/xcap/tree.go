package xcap

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
)

// elem is one element of a document and where it lies in the bytes, so a
// part can be read, replaced or removed and everything else kept octet for
// octet (RFC 4825 §6.3: "whitespace is respected by XCAP").
type elem struct {
	name     xml.Name // expanded: Space is the namespace URI
	qname    xml.Name // as written: Space is the prefix
	attrs    []xml.Attr
	start    int // "<" of the start tag
	open     int // just after the start tag
	end      int // just after the end tag; == open for an empty-element tag
	scope    map[string]string
	children []*elem
}

func (e *elem) attr(n xml.Name) (string, bool) {
	for _, a := range e.attrs {
		if a.Name == n {
			return a.Value, true
		}
	}
	return "", false
}

var errNotWellFormed = errors.New("xcap: not well-formed")

// scan reads b, one element with white space, comments and processing
// instructions around it (a prolog when prolog is true), and returns that
// element. scope holds the namespace bindings in force where b sits (nil
// for a document).
func scan(b []byte, scope map[string]string, prolog bool) (*elem, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	var stack []*elem
	var root *elem
	for {
		off := int(d.InputOffset())
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %v", errNotWellFormed, err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if root != nil && len(stack) == 0 {
				return nil, fmt.Errorf("%w: more than one element", errNotWellFormed)
			}
			e := &elem{qname: t.Name, start: off, open: int(d.InputOffset()), scope: map[string]string{}}
			parent := scope
			if len(stack) > 0 {
				parent = stack[len(stack)-1].scope
			}
			for p, u := range parent {
				e.scope[p] = u
			}
			for _, a := range t.Attr {
				switch {
				case a.Name.Space == "" && a.Name.Local == "xmlns":
					e.scope[""] = a.Value
				case a.Name.Space == "xmlns":
					if a.Value == "" {
						return nil, fmt.Errorf("%w: empty binding for %q", errNotWellFormed, a.Name.Local)
					}
					e.scope[a.Name.Local] = a.Value
				}
			}
			uri, ok := e.scope[t.Name.Space]
			if !ok && t.Name.Space != "" {
				return nil, fmt.Errorf("%w: undeclared prefix %q", errNotWellFormed, t.Name.Space)
			}
			e.name = xml.Name{Space: uri, Local: t.Name.Local}
			for _, a := range t.Attr {
				if a.Name.Space == "xmlns" || (a.Name.Space == "" && a.Name.Local == "xmlns") {
					continue
				}
				n := xml.Name{Local: a.Name.Local} // unprefixed: no namespace
				if a.Name.Space != "" {
					u, ok := e.scope[a.Name.Space]
					if !ok {
						return nil, fmt.Errorf("%w: undeclared prefix %q", errNotWellFormed, a.Name.Space)
					}
					n.Space = u
				}
				for _, o := range e.attrs {
					if o.Name == n {
						return nil, fmt.Errorf("%w: attribute %s twice", errNotWellFormed, a.Name.Local)
					}
				}
				e.attrs = append(e.attrs, xml.Attr{Name: n, Value: a.Value})
			}
			if len(stack) > 0 {
				p := stack[len(stack)-1]
				p.children = append(p.children, e)
			} else {
				root = e
			}
			stack = append(stack, e)
		case xml.EndElement:
			if len(stack) == 0 || stack[len(stack)-1].qname != t.Name {
				return nil, fmt.Errorf("%w: end tag does not match", errNotWellFormed)
			}
			stack[len(stack)-1].end = int(d.InputOffset())
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) == 0 && len(bytes.TrimSpace(t)) != 0 {
				return nil, fmt.Errorf("%w: text outside the element", errNotWellFormed)
			}
		case xml.ProcInst, xml.Directive:
			if len(stack) == 0 && (!prolog || root != nil) {
				return nil, fmt.Errorf("%w: declaration or directive outside the element", errNotWellFormed)
			}
		}
	}
	if root == nil {
		return nil, fmt.Errorf("%w: no element", errNotWellFormed)
	}
	if len(stack) != 0 {
		return nil, fmt.Errorf("%w: element not closed", errNotWellFormed)
	}
	return root, nil
}

// replace returns b with [from,to) replaced by with.
func replace(b []byte, from, to int, with []byte) []byte {
	out := make([]byte, 0, len(b)-(to-from)+len(with))
	out = append(out, b[:from]...)
	out = append(out, with...)
	return append(out, b[to:]...)
}

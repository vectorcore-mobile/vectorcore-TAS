package simservs

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"
)

// span is one element of a document and where it lies in the bytes, so that a
// part can be cut out or replaced without rewriting the rest: the operator's
// and other application servers' parts of an MMTelServices document are kept
// exactly as they were (TS 29.364 §4: the HSS stores them without
// understanding them, so the TAS must not change what it does not own).
type span struct {
	name         xml.Name // as written (prefix in Space)
	space, local string   // namespace URI, local name
	start, open  int      // offsets: "<" of the start tag, just after it
	end          int      // just after the end tag ("/>" for an empty element)
	scope        map[string]string
	declared     map[string]bool // prefixes ("" for the default) declared on this element
	children     []*span
}

func (s *span) is(space, local string) bool { return s.space == space && s.local == local }

func (s *span) child(space, local string) *span {
	for _, c := range s.children {
		if c.is(space, local) {
			return c
		}
	}
	return nil
}

// scan reads b, which must be one well-formed element (prolog, comments and
// white space around it allowed), and returns its root span.
func scan(b []byte) (*span, error) {
	d := xml.NewDecoder(bytes.NewReader(b))
	var stack []*span
	var root *span
	for {
		off := int(d.InputOffset())
		tok, err := d.RawToken()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("simservs: %w", err)
		}
		switch t := tok.(type) {
		case xml.StartElement:
			if root != nil && len(stack) == 0 {
				return nil, errors.New("simservs: more than one root element")
			}
			s := &span{start: off, open: int(d.InputOffset()), scope: map[string]string{}, declared: map[string]bool{}}
			if len(stack) > 0 {
				for p, u := range stack[len(stack)-1].scope {
					s.scope[p] = u
				}
			}
			for _, a := range t.Attr {
				switch {
				case a.Name.Space == "" && a.Name.Local == "xmlns":
					s.scope[""], s.declared[""] = a.Value, true
				case a.Name.Space == "xmlns":
					s.scope[a.Name.Local], s.declared[a.Name.Local] = a.Value, true
				}
			}
			uri, ok := s.scope[t.Name.Space]
			if !ok && t.Name.Space != "" {
				return nil, fmt.Errorf("simservs: undeclared prefix %q", t.Name.Space)
			}
			s.space, s.local = uri, t.Name.Local
			s.name = t.Name
			if len(stack) > 0 {
				p := stack[len(stack)-1]
				p.children = append(p.children, s)
			} else {
				root = s
			}
			stack = append(stack, s)
		case xml.EndElement:
			if len(stack) == 0 || stack[len(stack)-1].name != t.Name {
				return nil, errors.New("simservs: end tag does not match")
			}
			stack[len(stack)-1].end = int(d.InputOffset())
			stack = stack[:len(stack)-1]
		case xml.CharData:
			if len(stack) == 0 && len(bytes.TrimSpace(t)) != 0 {
				return nil, errors.New("simservs: text outside the root element")
			}
		}
	}
	if root == nil {
		return nil, errors.New("simservs: no element")
	}
	if len(stack) != 0 {
		return nil, errors.New("simservs: element not closed")
	}
	return root, nil
}

// raw returns the element's bytes as a document of its own: namespace
// declarations it inherits are written on its start tag.
func (s *span) raw(b []byte) []byte { return s.rawIn(b, nil) }

// rawIn returns the element's bytes for a place where the namespaces of dest
// (prefix → URI, "" the default) are in scope: of the declarations it
// inherits, only those dest does not already make are written on its start
// tag. Its own declarations are kept as written.
func (s *span) rawIn(b []byte, dest map[string]string) []byte {
	var add []string
	for p, u := range s.scope {
		if s.declared[p] {
			continue
		}
		if du, ok := dest[p]; ok && du == u {
			continue
		}
		name := "xmlns"
		if p != "" {
			name += ":" + p
		}
		var v strings.Builder
		_ = xml.EscapeText(&v, []byte(u))
		add = append(add, " "+name+`="`+v.String()+`"`) // EscapeText escapes quotes
	}
	sort.Strings(add)
	tag := b[s.start:s.open]
	cut := len(tag) - 1 // before ">"
	if bytes.HasSuffix(tag, []byte("/>")) {
		cut = len(tag) - 2
	}
	var out bytes.Buffer
	out.Write(tag[:cut])
	out.WriteString(strings.Join(add, ""))
	out.Write(tag[cut:])
	out.Write(b[s.open:s.end])
	return out.Bytes()
}

// replace returns b with [from,to) replaced by with.
func replace(b []byte, from, to int, with []byte) []byte {
	out := make([]byte, 0, len(b)-(to-from)+len(with))
	out = append(out, b[:from]...)
	out = append(out, with...)
	return append(out, b[to:]...)
}

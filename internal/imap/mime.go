package imap

import (
	"bytes"
	"mime"
	"net/mail"
	"net/textproto"
	"strconv"
	"strings"
)

// part is a message or a part of one, as sent.
//
// A part of type message/rfc822 is taken as one piece, without its own
// structure (RFC 3501 §7.4.2 BODYSTRUCTURE): the messages here have none.
type part struct {
	header  []byte // with the empty line
	body    []byte
	fields  textproto.MIMEHeader
	kind    string // lower case, like audio/wav
	params  map[string]string
	parts   []*part
	isMulti bool
}

func parsePart(b []byte, depth int) *part {
	p := &part{body: b, kind: "text/plain"}
	if bytes.HasPrefix(b, []byte("\r\n")) { // no header at all
		p.header, p.body = b[:2], b[2:]
	} else if i := bytes.Index(b, []byte("\r\n\r\n")); i >= 0 {
		p.header, p.body = b[:i+4], b[i+4:]
	}
	if m, err := mail.ReadMessage(bytes.NewReader(p.header)); err == nil {
		p.fields = textproto.MIMEHeader(m.Header)
	}
	if k, v, err := mime.ParseMediaType(p.fields.Get("Content-Type")); err == nil && strings.Contains(k, "/") {
		p.kind, p.params = k, v
	}
	boundary := p.params["boundary"]
	if !strings.HasPrefix(p.kind, "multipart/") || boundary == "" || depth > 10 {
		return p
	}
	// RFC 2046 §5.1.1. The line end before a boundary belongs to it.
	rest := append([]byte("\r\n"), p.body...)
	mark := []byte("\r\n--" + boundary)
	from := -1
	for at := 0; ; {
		i := bytes.Index(rest[at:], mark)
		if i < 0 {
			break
		}
		i += at
		if from >= 0 {
			p.parts = append(p.parts, parsePart(rest[from:i], depth+1))
		}
		at = i + len(mark)
		end := bytes.Index(rest[at:], []byte("\r\n"))
		if bytes.HasPrefix(rest[at:], []byte("--")) || end < 0 {
			break
		}
		from = at + end + 2
		at = from - 2 // an empty part: its line end is that of the next boundary
	}
	p.isMulti = len(p.parts) > 0
	return p
}

func paramList(m map[string]string) string {
	if len(m) == 0 {
		return "NIL"
	}
	var out []string
	for _, k := range sorted(m) {
		out = append(out, quoted(strings.ToUpper(k))+" "+quoted(m[k]))
	}
	return "(" + strings.Join(out, " ") + ")"
}

func sorted(m map[string]string) (out []string) {
	for k := range m {
		i := 0
		for i < len(out) && out[i] < k {
			i++
		}
		out = append(out[:i], append([]string{k}, out[i:]...)...)
	}
	return out
}

// structure is BODY, or BODYSTRUCTURE with the extension data, RFC 3501 §7.4.2.
func (p *part) structure(extension bool) string {
	kind, sub, _ := strings.Cut(strings.ToUpper(p.kind), "/")
	disposition := "NIL"
	if v, m, err := mime.ParseMediaType(p.fields.Get("Content-Disposition")); err == nil {
		disposition = "(" + quoted(strings.ToUpper(v)) + " " + paramList(m) + ")"
	}
	var b strings.Builder
	b.WriteByte('(')
	if p.isMulti {
		for _, c := range p.parts {
			b.WriteString(c.structure(extension))
		}
		b.WriteString(" " + quoted(sub))
		if extension {
			b.WriteString(" " + paramList(p.params) + " " + disposition + " NIL NIL")
		}
	} else {
		encoding := p.fields.Get("Content-Transfer-Encoding")
		if encoding == "" {
			encoding = "7bit"
		}
		b.WriteString(quoted(kind) + " " + quoted(sub) + " " + paramList(p.params) + " " + quote(p.fields.Get("Content-Id")) + " " +
			quote(p.fields.Get("Content-Description")) + " " + quoted(strings.ToUpper(encoding)) + " " + strconv.Itoa(len(p.body)))
		if kind == "TEXT" {
			b.WriteString(" " + strconv.Itoa(bytes.Count(p.body, []byte("\n"))))
		}
		if extension {
			b.WriteString(" NIL " + disposition + " NIL NIL")
		}
	}
	b.WriteByte(')')
	return b.String()
}

// envelope is ENVELOPE, RFC 3501 §7.4.2.
func (p *part) envelope() string {
	addresses := func(name, instead string) string {
		v := p.fields.Get(name)
		if v == "" {
			v = p.fields.Get(instead)
		}
		list, err := mail.ParseAddressList(v)
		if err != nil || len(list) == 0 {
			return "NIL"
		}
		out := "("
		for _, a := range list {
			i := strings.LastIndexByte(a.Address, '@')
			out += "(" + quote(a.Name) + " NIL " + quote(a.Address[:max(i, 0)]) + " " + quote(a.Address[i+1:]) + ")"
		}
		return out + ")"
	}
	f := p.fields
	return "(" + strings.Join([]string{quote(f.Get("Date")), quote(f.Get("Subject")), addresses("From", ""), addresses("Sender", "From"),
		addresses("Reply-To", "From"), addresses("To", ""), addresses("Cc", ""), addresses("Bcc", ""), quote(f.Get("In-Reply-To")), quote(f.Get("Message-Id"))}, " ") + ")"
}

// headerLines returns the fields named, or with not all others, as sent.
func (p *part) headerLines(names []string, not bool) []byte {
	var out []byte
	take := false
	for line := range bytes.SplitAfterSeq(p.header, []byte("\r\n")) {
		if len(line) <= 2 {
			break
		}
		if line[0] != ' ' && line[0] != '\t' { // else it belongs to the field before
			name, _, _ := bytes.Cut(line, []byte(":"))
			take = not
			for _, n := range names {
				if strings.EqualFold(n, strings.TrimSpace(string(name))) {
					take = !not
				}
			}
		}
		if take {
			out = append(out, line...)
		}
	}
	return append(out, "\r\n"...)
}

// section returns BODY[spec], RFC 3501 §6.4.5. ok is false when it cannot be read;
// a part that is not there is nil.
func (p *part) section(spec string) (out []byte, ok bool) {
	for first := true; ; first = false {
		number, rest, _ := strings.Cut(spec, ".")
		n, err := strconv.ParseUint(number, 10, 16)
		if err != nil {
			if spec == "" {
				if first {
					return append(p.header[:len(p.header):len(p.header)], p.body...), true
				}
				return p.body, true
			}
			break
		}
		if n == 0 {
			return nil, false
		}
		// A message that is not multipart has only part 1, its body.
		if !p.isMulti && first && n == 1 {
			p = &part{header: p.header, body: p.body, fields: p.fields, kind: p.kind}
		} else if int(n) > len(p.parts) {
			return nil, true
		} else {
			p = p.parts[n-1]
		}
		if spec = rest; strings.EqualFold(spec, "MIME") {
			return p.header, true
		}
		if spec != "" && (spec[0] < '0' || spec[0] > '9') {
			return nil, true // HEADER and TEXT of a message/rfc822 part
		}
	}
	name, list, _ := strings.Cut(spec, " ")
	switch strings.ToUpper(name) {
	case "HEADER":
		return p.header, list == ""
	case "TEXT":
		return p.body, list == ""
	case "HEADER.FIELDS", "HEADER.FIELDS.NOT":
		t, err := tokens(list, nil)
		if err != nil || len(t) < 3 || t[0].kind != '(' || t[len(t)-1].kind != ')' {
			return nil, false
		}
		var names []string
		for _, v := range t[1 : len(t)-1] {
			if !v.text() {
				return nil, false
			}
			names = append(names, v.s)
		}
		return p.headerLines(names, strings.HasSuffix(strings.ToUpper(name), "NOT")), true
	}
	return nil, false
}

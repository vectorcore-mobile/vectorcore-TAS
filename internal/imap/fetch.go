package imap

import (
	"errors"
	"fmt"
	"net/mail"
	"slices"
	"strings"
	"time"
)

var errWrite = errors.New("imap: the client does not read")

// picked is a message a command is about.
type picked struct {
	seq int
	Message
}

// pick returns the messages of a set the client knows, and that still exist.
func (c *conn) pick(t token, uid bool) ([]picked, error) {
	if t.kind != 'a' {
		return nil, errSyntax
	}
	s, err := parseSet(t.s)
	if err != nil {
		return nil, err
	}
	n := uint32(len(c.uids))
	if !uid { // §9 seq-number: a number that is not in use is an error
		for _, r := range s {
			if max(r[0], r[1]) > n {
				return nil, errSyntax
			}
		}
	}
	return c.known(func(p picked, last uint32) bool {
		if uid {
			return s.has(p.UID, last)
		}
		return s.has(uint32(p.seq), n)
	})
}

// known returns the messages the client knows, that still exist, and that f takes. last is the
// largest UID.
func (c *conn) known(f func(p picked, last uint32) bool) (out []picked, err error) {
	folder, err := c.box.Folder()
	if err != nil || len(c.uids) == 0 {
		return nil, err
	}
	for _, m := range folder.Messages {
		if i, ok := slices.BinarySearch(c.uids, m.UID); ok {
			if p := (picked{i + 1, m}); f(p, c.uids[len(c.uids)-1]) {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

// message reads a message.
func (c *conn) message(uid uint32) (*part, error) {
	if c.last == nil || c.lastUID != uid {
		b, err := c.box.Raw(uid)
		if err != nil {
			return nil, err
		}
		c.last, c.lastUID = parsePart(b, 0), uid
	}
	return c.last, nil
}

func flags(m Message) string {
	switch {
	case m.Seen && m.Deleted:
		return `(\Seen \Deleted)`
	case m.Seen:
		return `(\Seen)`
	case m.Deleted:
		return `(\Deleted)`
	}
	return "()"
}

// item is one thing asked for in a FETCH.
type item struct {
	name    string // as in the answer
	section string // of BODY[...]
	sees    bool   // sets \Seen
	reads   bool   // needs the message itself
}

// items reads FETCH's list, RFC 3501 §6.4.5.
func items(list []token) (out []item, err error) {
	if len(list) >= 3 && list[0].kind == '(' && list[len(list)-1].kind == ')' {
		list = list[1 : len(list)-1]
	} else if len(list) == 1 {
		switch strings.ToUpper(list[0].s) {
		case "ALL":
			list = []token{{'a', "FLAGS"}, {'a', "INTERNALDATE"}, {'a', "RFC822.SIZE"}, {'a', "ENVELOPE"}}
		case "FAST":
			list = []token{{'a', "FLAGS"}, {'a', "INTERNALDATE"}, {'a', "RFC822.SIZE"}}
		case "FULL":
			list = []token{{'a', "FLAGS"}, {'a', "INTERNALDATE"}, {'a', "RFC822.SIZE"}, {'a', "ENVELOPE"}, {'a', "BODY"}}
		}
	} else {
		return nil, errSyntax
	}
	for _, t := range list {
		if t.kind != 'a' {
			return nil, errSyntax
		}
		name := strings.ToUpper(t.s)
		i := item{name: name, reads: true}
		switch name {
		case "UID", "FLAGS", "INTERNALDATE":
			i.reads = false
		case "RFC822.SIZE", "ENVELOPE", "BODY", "BODYSTRUCTURE":
		case "RFC822":
			i.sees = true
		case "RFC822.TEXT":
			i.section, i.sees = "TEXT", true
		case "RFC822.HEADER":
			i.section = "HEADER"
		default:
			head, spec, ok := strings.Cut(t.s, "[")
			spec, partial, closed := strings.Cut(spec, "]")
			head = strings.ToUpper(head)
			if !ok || !closed || head != "BODY" && head != "BODY.PEEK" {
				return nil, errSyntax
			}
			if partial != "" {
				return nil, NotAllowed // TS.46 §2.1.1 (Fetch)
			}
			if _, ok := (&part{}).section(spec); !ok {
				return nil, errSyntax
			}
			i.name, i.section, i.sees = "BODY["+spec+"]", spec, head == "BODY"
		}
		out = append(out, i)
	}
	return out, nil
}

func (c *conn) fetch(list []token, uid bool) error {
	if len(list) < 2 {
		return errSyntax
	}
	want, err := items(list[1:])
	if err != nil {
		return err
	}
	messages, err := c.pick(list[0], uid)
	if err != nil {
		return err
	}
	if uid && !slices.ContainsFunc(want, func(i item) bool { return i.name == "UID" }) {
		want = append([]item{{name: "UID"}}, want...) // §6.4.8
	}
	sees := !c.readOnly && slices.ContainsFunc(want, func(i item) bool { return i.sees })
	reads := slices.ContainsFunc(want, func(i item) bool { return i.reads })
	missing := false
	for _, m := range messages {
		var p *part
		if reads {
			if p, err = c.message(m.UID); err != nil {
				if errors.As(err, new(No)) { // deleted meanwhile
					missing = true
					continue
				}
				return err
			}
		}
		show := want
		if sees && !m.Seen {
			if err := c.box.SetFlags(m.UID, true, m.Deleted); err != nil {
				return err
			}
			m.Seen = true
			if !slices.ContainsFunc(want, func(i item) bool { return i.name == "FLAGS" }) {
				show = append(want[:len(want):len(want)], item{name: "FLAGS"})
			}
		}
		fmt.Fprintf(c.w, "* %d FETCH (", m.seq)
		for i, w := range show {
			if i > 0 {
				c.w.WriteByte(' ')
			}
			c.w.WriteString(w.name + " ")
			switch w.name {
			case "UID":
				fmt.Fprint(c.w, m.UID)
			case "FLAGS":
				c.w.WriteString(flags(m.Message))
			case "INTERNALDATE":
				c.w.WriteString(`"` + m.Received.Format(internalDate) + `"`)
			case "RFC822.SIZE":
				// Not only near the real one, as TS.46 allows.
				fmt.Fprint(c.w, len(p.header)+len(p.body))
			case "ENVELOPE":
				c.w.WriteString(p.envelope())
			case "BODY", "BODYSTRUCTURE":
				c.w.WriteString(p.structure(w.name != "BODY"))
			default:
				b, _ := p.section(w.section)
				if b == nil {
					c.w.WriteString("NIL")
					break
				}
				fmt.Fprintf(c.w, "{%d}\r\n", len(b))
				c.w.Write(b)
			}
		}
		c.printf(")")
		if err := c.flush(); err != nil {
			return fmt.Errorf("%w: %w", errWrite, err)
		}
	}
	if missing {
		return No("some messages are gone")
	}
	return nil
}

// store is STORE, §6.4.6.
func (c *conn) store(list []token, uid bool) error {
	if len(list) < 3 || list[1].kind != 'a' {
		return errSyntax
	}
	if c.readOnly {
		return No("read-only")
	}
	how, silent := strings.CutSuffix(strings.ToUpper(list[1].s), ".SILENT")
	if how != "FLAGS" && how != "+FLAGS" && how != "-FLAGS" {
		return errSyntax
	}
	names := list[2:]
	if names[0].kind == '(' {
		if names[len(names)-1].kind != ')' {
			return errSyntax
		}
		names = names[1 : len(names)-1]
	}
	seen, deleted := false, false
	for _, t := range names {
		switch {
		case t.kind != 'a':
			return errSyntax
		case t.is(`\Seen`):
			seen = true
		case t.is(`\Deleted`):
			deleted = true
		default:
			return NotAllowed // TS.46 §2.1.2
		}
	}
	messages, err := c.pick(list[0], uid)
	if err != nil {
		return err
	}
	for _, m := range messages {
		s, d := seen, deleted
		switch how {
		case "+FLAGS":
			s, d = m.Seen || seen, m.Deleted || deleted
		case "-FLAGS":
			s, d = m.Seen && !seen, m.Deleted && !deleted
		}
		if s != m.Seen || d != m.Deleted {
			if err := c.box.SetFlags(m.UID, s, d); err != nil {
				return err
			}
		}
		if m.Seen, m.Deleted = s, d; !silent {
			if uid {
				c.printf("* %d FETCH (UID %d FLAGS %s)", m.seq, m.UID, flags(m.Message))
			} else {
				c.printf("* %d FETCH (FLAGS %s)", m.seq, flags(m.Message))
			}
		}
	}
	return nil
}

// test decides on one message.
type test func(m picked, last uint32) (bool, error)

func (c *conn) search(list []token, uid bool) error {
	if len(list) >= 2 && list[0].is("CHARSET") {
		if !strings.EqualFold(list[1].s, "US-ASCII") && !strings.EqualFold(list[1].s, "UTF-8") {
			return No("[BADCHARSET (US-ASCII UTF-8)] charset")
		}
		list = list[2:]
	}
	f, rest, err := c.keys(list, false, 0)
	if err != nil {
		return err
	}
	if len(rest) > 0 {
		return errSyntax
	}
	var bad error
	found, err := c.known(func(p picked, last uint32) bool {
		ok, err := f(p, last)
		if err != nil {
			bad = err
		}
		return ok && err == nil
	})
	if err == nil {
		err = bad
	}
	if err != nil {
		return err
	}
	var b strings.Builder
	for _, m := range found {
		n := uint32(m.seq)
		if uid {
			n = m.UID
		}
		fmt.Fprintf(&b, " %d", n)
	}
	c.printf("* SEARCH%s", b.String())
	return nil
}

// keys reads search keys that must all be true, up to the end or ")".
func (c *conn) keys(list []token, inside bool, depth int) (test, []token, error) {
	var all []test
	for len(list) > 0 && list[0].kind != ')' {
		var f test
		var err error
		if f, list, err = c.searchKey(list, depth); err != nil {
			return nil, nil, err
		}
		all = append(all, f)
	}
	if len(all) == 0 || inside != (len(list) > 0) {
		return nil, nil, errSyntax
	}
	if inside {
		list = list[1:]
	}
	return func(m picked, last uint32) (bool, error) {
		for _, f := range all {
			if ok, err := f(m, last); !ok || err != nil {
				return false, err
			}
		}
		return true, nil
	}, list, nil
}

// searchKey reads one search key, RFC 3501 §6.4.4.
func (c *conn) searchKey(list []token, depth int) (test, []token, error) {
	fail := func(err error) (test, []token, error) { return nil, nil, err }
	if depth > 20 {
		return fail(errSyntax)
	}
	t := list[0]
	list = list[1:]
	if t.kind == '(' {
		return c.keys(list, true, depth+1)
	}
	if t.kind != 'a' {
		return fail(errSyntax)
	}
	is := func(f func(Message) bool) (test, []token, error) {
		return func(m picked, _ uint32) (bool, error) { return f(m.Message), nil }, list, nil
	}
	arg := func() (string, bool) {
		if len(list) == 0 || !list[0].text() {
			return "", false
		}
		v := list[0].s
		list = list[1:]
		return v, true
	}
	// has looks for a text in a field of the header.
	has := func(field string) (test, []token, error) {
		v, ok := arg()
		if !ok {
			return fail(errSyntax)
		}
		return func(m picked, _ uint32) (bool, error) {
			p, err := c.message(m.UID)
			if err != nil {
				return false, err
			}
			for _, l := range p.fields.Values(field) {
				if strings.Contains(strings.ToLower(l), strings.ToLower(v)) {
					return true, nil
				}
			}
			return false, nil
		}, list, nil
	}
	switch name := strings.ToUpper(t.s); name {
	case "ALL", "OLD", "UNANSWERED", "UNDRAFT", "UNFLAGGED": // no message is recent or has these flags
		return is(func(Message) bool { return true })
	case "ANSWERED", "DRAFT", "FLAGGED", "NEW", "RECENT":
		return is(func(Message) bool { return false })
	case "KEYWORD", "UNKEYWORD":
		if _, ok := arg(); !ok {
			return fail(errSyntax)
		}
		return is(func(Message) bool { return name == "UNKEYWORD" })
	case "SEEN":
		return is(func(m Message) bool { return m.Seen })
	case "UNSEEN":
		return is(func(m Message) bool { return !m.Seen })
	case "DELETED":
		return is(func(m Message) bool { return m.Deleted })
	case "UNDELETED":
		return is(func(m Message) bool { return !m.Deleted })
	case "BEFORE", "ON", "SINCE", "SENTBEFORE", "SENTON", "SENTSINCE":
		v, _ := arg()
		day, err := parseDate(v)
		if err != nil {
			return fail(errSyntax)
		}
		sent := strings.HasPrefix(name, "SENT")
		return func(m picked, _ uint32) (bool, error) {
			at := m.Received
			if sent {
				p, err := c.message(m.UID)
				if err != nil {
					return false, err
				}
				if at, err = mail.Header(p.fields).Date(); err != nil {
					return false, nil
				}
			}
			d := time.Date(at.Year(), at.Month(), at.Day(), 0, 0, 0, 0, time.UTC) // without time and zone
			switch strings.TrimPrefix(name, "SENT") {
			case "BEFORE":
				return d.Before(day), nil
			case "ON":
				return d.Equal(day), nil
			}
			return !d.Before(day), nil
		}, list, nil
	case "FROM", "TO", "CC", "BCC", "SUBJECT":
		return has(name)
	case "HEADER":
		v, ok := arg()
		if !ok {
			return fail(errSyntax)
		}
		return has(v)
	case "UID":
		v, _ := arg()
		s, err := parseSet(v)
		if err != nil {
			return fail(errSyntax)
		}
		return func(m picked, last uint32) (bool, error) { return s.has(m.UID, last), nil }, list, nil
	case "NOT":
		if len(list) == 0 {
			return fail(errSyntax)
		}
		f, rest, err := c.searchKey(list, depth+1)
		if err != nil {
			return fail(err)
		}
		return func(m picked, last uint32) (bool, error) {
			ok, err := f(m, last)
			return !ok, err
		}, rest, nil
	case "OR":
		if len(list) == 0 {
			return fail(errSyntax)
		}
		a, rest, err := c.searchKey(list, depth+1)
		if err != nil || len(rest) == 0 {
			return fail(errSyntax)
		}
		b, rest, err := c.searchKey(rest, depth+1)
		if err != nil {
			return fail(err)
		}
		return func(m picked, last uint32) (bool, error) {
			if ok, err := a(m, last); ok || err != nil {
				return ok, err
			}
			return b(m, last)
		}, rest, nil
	case "BODY", "TEXT", "LARGER", "SMALLER":
		return fail(NotAllowed) // TS.46 §2.1.1 (Search): must not be used
	default:
		s, err := parseSet(t.s)
		if err != nil {
			return fail(errSyntax)
		}
		return func(m picked, _ uint32) (bool, error) { return s.has(uint32(m.seq), uint32(len(c.uids))), nil }, list, nil
	}
}

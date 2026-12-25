package imap

import (
	"bufio"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"slices"
	"strconv"
	"strings"
	"time"
)

// conn is one connection. Only its own goroutine uses it, but for net.
type conn struct {
	s      *Server
	net    net.Conn // as accepted
	io     net.Conn // net, or TLS over it
	r      *bufio.Reader
	w      *bufio.Writer
	remote string
	tls    bool
	wrong  int // logins refused

	box      Mailbox // nil: not logged in
	key      string
	selected bool
	readOnly bool
	uids     []uint32 // what the client knows; sequence number 1 is the first

	// The last message read: clients ask for its parts one by one.
	lastUID uint32
	last    *part
}

const maxWrong = 3 // logins refused before the connection ends

var errBye = errors.New("imap: over") // the connection ends

func (c *conn) printf(format string, a ...any) { fmt.Fprintf(c.w, format+"\r\n", a...) }

func (c *conn) flush() error {
	c.io.SetWriteDeadline(time.Now().Add(c.s.cfg.WriteTimeout))
	return c.w.Flush()
}

func (c *conn) startTLS() error {
	t := tls.Server(c.io, c.s.cfg.TLS)
	t.SetDeadline(time.Now().Add(c.s.cfg.LoginTimeout))
	if err := t.Handshake(); err != nil {
		return err
	}
	t.SetDeadline(time.Time{})
	c.use(t) // nothing said before TLS is kept
	c.tls = true
	return nil
}

func (c *conn) run(tlsFirst bool) {
	log := c.s.log.With("remote", c.remote)
	until := time.Now().Add(c.s.cfg.LoginTimeout)
	if tlsFirst {
		if err := c.startTLS(); err != nil {
			log.Info("imap: no TLS", "err", err)
			return
		}
	}
	c.printf("* OK [CAPABILITY %s] ready", c.capability())
	for {
		if err := c.flush(); err != nil {
			return
		}
		if c.box != nil {
			until = time.Now().Add(c.s.cfg.IdleTimeout)
		}
		c.io.SetReadDeadline(until)
		text, literals, err := readCommand(c.r, func() error {
			c.printf("+ go on")
			return c.flush()
		})
		tag, rest, _ := strings.Cut(text, " ")
		if tag == "" || strings.ContainsAny(tag, "\x00(){%*\"\\+") {
			tag = "*"
		}
		switch {
		case err == errSyntax:
			c.printf("%s BAD syntax error", tag)
			continue
		case err == errTooLong:
			c.printf("%s NO %s", tag, NotAllowed) // such as APPEND
			continue
		case err != nil:
			if n, ok := err.(net.Error); ok && n.Timeout() {
				c.printf("* BYE too long without a command")
				_ = c.flush()
			}
			return
		}
		name, args, _ := strings.Cut(rest, " ")
		if err := c.command(tag, strings.ToUpper(name), args, literals); err != nil {
			_ = c.flush()
			if err != errBye {
				log.Info("imap: connection ended", "err", err)
			}
			return
		}
	}
}

func (c *conn) capability() string {
	v := "IMAP4rev1"
	if c.box == nil {
		if c.s.cfg.TLS != nil && !c.tls {
			v += " STARTTLS"
		}
		if c.s.cfg.RequireTLS && !c.tls {
			return v + " LOGINDISABLED"
		}
		v += " AUTH=DIGEST-MD5"
	}
	return v + " QUOTA METADATA"
}

// command runs one command. An error ends the connection.
func (c *conn) command(tag, name, args string, literals []string) error {
	ok := func(what string) { c.printf("%s OK %s", tag, what) }
	bad := func(what string) { c.printf("%s BAD %s", tag, what) }
	no := func(err error) {
		var n No
		if !errors.As(err, &n) {
			c.s.log.Error("imap: command failed", "command", name, "remote", c.remote, "err", err)
			n = ApplicationError
		}
		c.printf("%s NO %s", tag, string(n))
	}

	// In any state, RFC 3501 §6.1.
	switch name {
	case "":
		bad("no command")
		return nil
	case "CAPABILITY":
		c.printf("* CAPABILITY %s", c.capability())
		ok("CAPABILITY completed")
		return nil
	case "NOOP", "CHECK":
		if name == "CHECK" && !c.selected {
			break
		}
		if err := c.update(true); err != nil {
			no(err)
			return nil
		}
		ok(name + " completed")
		return nil
	case "LOGOUT":
		c.printf("* BYE logging out")
		ok("LOGOUT completed")
		return errBye
	}

	uid := false
	if name == "UID" { // §6.4.8
		sub, rest, _ := strings.Cut(args, " ")
		name, args = strings.ToUpper(sub), rest
		if uid = true; name != "FETCH" && name != "SEARCH" && name != "STORE" {
			no(NotAllowed)
			return nil
		}
	}
	list, err := tokens(args, literals)
	if err != nil {
		bad("syntax error")
		return nil
	}

	if c.box == nil { // §6.2
		switch name {
		case "STARTTLS":
			if c.s.cfg.TLS == nil || c.tls {
				no(NotAllowed)
				return nil
			}
			ok("begin TLS")
			if err := c.flush(); err != nil {
				return err
			}
			return c.startTLS()
		case "LOGIN", "AUTHENTICATE":
			if c.s.cfg.RequireTLS && !c.tls {
				c.printf("%s NO [PRIVACYREQUIRED] TLS is required", tag) // RFC 5530 §3
				return nil
			}
			if name == "LOGIN" {
				if len(list) != 2 || !list[0].text() || !list[1].text() {
					bad("LOGIN user password")
					return nil
				}
				return c.login(tag, list[0].s, func(p string) bool { return same(p, list[1].s) })
			}
			if len(list) != 1 || !list[0].is("DIGEST-MD5") {
				no(NotAllowed)
				return nil
			}
			return c.authenticate(tag)
		}
		if known(name) {
			bad("not logged in")
		} else {
			no(NotAllowed)
		}
		return nil
	}

	inbox := func(i int) bool { return len(list) > i && list[i].text() && strings.EqualFold(list[i].s, "INBOX") }
	switch name {
	case "SELECT", "EXAMINE":
		c.selected = false // §6.3.1: also when it fails
		if len(list) != 1 {
			bad(name + " folder")
		} else if !inbox(0) {
			no(No("no such folder"))
		} else if err := c.selectInbox(name == "EXAMINE"); err != nil {
			no(err)
		} else if c.readOnly {
			ok("[READ-ONLY] EXAMINE completed")
		} else {
			ok("[READ-WRITE] SELECT completed")
		}
		return nil
	case "LIST": // §6.3.8
		if len(list) != 2 || !list[0].text() || !list[1].text() {
			bad("LIST reference pattern")
			return nil
		}
		if list[1].s == "" {
			c.printf(`* LIST (\Noselect) NIL ""`)
		} else if match(strings.ToUpper(list[0].s+list[1].s), "INBOX") {
			c.printf(`* LIST (\Noinferiors) NIL INBOX`)
		}
		ok("LIST completed")
		return nil
	case "STATUS":
		if !inbox(0) {
			no(NotAllowed) // TS.46 §2.1.1 (Status), for the Greetings folder
			return nil
		}
		if v, err := c.status(list[1:]); err == errSyntax {
			bad("STATUS items")
		} else if err != nil {
			no(err)
		} else {
			c.printf("* STATUS INBOX (%s)", v)
			ok("STATUS completed")
		}
		return nil
	case "GETQUOTAROOT", "GETQUOTA": // RFC 2087 §4.2, §4.3
		if len(list) != 1 || !list[0].text() {
			bad(name + " name")
			return nil
		}
		if name == "GETQUOTAROOT" && !inbox(0) || name == "GETQUOTA" && list[0].s != "" {
			no(No("no such folder or quota root"))
			return nil
		}
		q, err := c.box.Quota()
		if err != nil {
			no(err)
			return nil
		}
		if name == "GETQUOTAROOT" {
			c.printf(`* QUOTAROOT INBOX ""`)
		}
		var items []string
		for _, r := range q {
			items = append(items, fmt.Sprintf("%s %d %d", r.Name, r.Used, r.Limit))
		}
		c.printf(`* QUOTA "" (%s)`, strings.Join(items, " "))
		ok(name + " completed")
		return nil
	case "GETMETADATA", "SETMETADATA": // RFC 5464 §4.2, §4.3
		c.metadata(tag, name, list)
		return nil
	}

	if known(name) && !c.selected {
		bad("no folder selected")
		return nil
	}
	switch name {
	case "CLOSE": // §6.4.2
		c.selected = false
		if !c.readOnly {
			if err := c.expunge(); err != nil {
				no(err)
				return nil
			}
		}
		ok("CLOSE completed")
	case "EXPUNGE": // §6.4.3
		if c.readOnly {
			no(No("read-only"))
			return nil
		}
		if err := c.expunge(); err != nil {
			no(err)
			return nil
		}
		if err := c.update(true); err != nil {
			no(err)
			return nil
		}
		ok("EXPUNGE completed")
	case "SEARCH", "FETCH", "STORE":
		run := map[string]func([]token, bool) error{"SEARCH": c.search, "FETCH": c.fetch, "STORE": c.store}[name]
		switch err := run(list, uid); {
		case err == errSyntax:
			bad(name + " syntax error")
		case errors.Is(err, errWrite):
			return err
		case err != nil:
			no(err)
		default:
			// §7.4.1: no EXPUNGE here, the client counts on its numbers.
			if err := c.update(uid); err != nil {
				no(err)
				return nil
			}
			ok(name + " completed")
		}
	default:
		text, err := c.box.Command(name, args)
		if err != nil {
			no(err)
			return nil
		}
		ok(text)
	}
	return nil
}

// known: the commands of TS.46 §2.1.1 table 4 that need a login, but for APPEND,
// which is only for greetings, and those are not here.
func known(name string) bool {
	return slices.Contains([]string{"SELECT", "EXAMINE", "LIST", "STATUS", "GETQUOTAROOT", "GETQUOTA", "GETMETADATA", "SETMETADATA", "CLOSE",
		"EXPUNGE", "SEARCH", "FETCH", "STORE", "CHECK"}, name)
}

// login lets the user in when right says so of their password.
func (c *conn) login(tag, user string, right func(password string) bool) error {
	password, box, err := c.s.backend.Account(user)
	if err == nil && !right(password) {
		err = InvalidPassword
	}
	if err == nil && !c.s.enter(box.Key()) {
		err = No("[LIMIT] too many sessions") // RFC 5530 §3
	}
	if err != nil {
		c.s.Counters.Refused.Add(1)
		var n No
		if !errors.As(err, &n) {
			c.s.log.Error("imap: login", "remote", c.remote, "err", err)
			n = ApplicationError
		}
		c.s.log.Info("imap: login refused", "user", user, "why", string(n), "remote", c.remote)
		c.wrong++
		time.Sleep(time.Duration(c.wrong) * 200 * time.Millisecond) // trying passwords takes long
		c.printf("%s NO %s", tag, string(n))
		if c.wrong >= maxWrong {
			c.printf("* BYE too many tries")
			return errBye
		}
		return nil
	}
	c.s.Counters.Logins.Add(1)
	c.box, c.key = box, box.Key()
	c.s.log.Debug("imap: login", "user", user, "remote", c.remote, "tls", c.tls)
	c.printf("%s OK login successful", tag)
	return nil
}

func (c *conn) authenticate(tag string) error {
	d := newDigest(c.s.cfg.Realm)
	ask := func(v string) (string, error) {
		c.printf("+ %s", base64.StdEncoding.EncodeToString([]byte(v)))
		if err := c.flush(); err != nil {
			return "", err
		}
		return readLine(c.r)
	}
	line, err := ask(d.challenge())
	if err != nil {
		return err
	}
	b, err := base64.StdEncoding.DecodeString(line) // "*" gives it up
	if err != nil {
		c.printf("%s BAD not finished", tag)
		return nil
	}
	p, err := d.parse(string(b))
	if err != nil {
		c.printf("%s BAD wrong digest-response", tag)
		return nil
	}
	var gone error
	err = c.login(tag, p["username"], func(password string) bool {
		if !p.right(password) {
			return false
		}
		// RFC 3501 §6.2.2: what the server still has to say is a challenge, and the
		// client answers it with nothing.
		if line, err := ask("rspauth=" + p.value(password, "")); err != nil || line != "" {
			gone = errors.New("the client did not take our proof")
			return false
		}
		return true
	})
	if gone != nil {
		return gone
	}
	return err
}

func (c *conn) selectInbox(readOnly bool) error {
	f, err := c.box.Folder()
	if err != nil {
		return err
	}
	c.selected, c.readOnly, c.uids = true, readOnly, nil
	unseen := 0
	for i, m := range f.Messages {
		c.uids = append(c.uids, m.UID)
		if !m.Seen && unseen == 0 {
			unseen = i + 1
		}
	}
	c.printf(`* FLAGS (\Seen \Deleted)`)
	c.printf("* %d EXISTS", len(c.uids))
	// Which session saw a message first is not kept.
	c.printf("* 0 RECENT")
	if unseen > 0 {
		c.printf("* OK [UNSEEN %d] first unseen", unseen)
	}
	flags := `\Seen \Deleted`
	if readOnly {
		flags = ""
	}
	c.printf("* OK [PERMANENTFLAGS (%s)] flags", flags)
	c.printf("* OK [UIDVALIDITY %d] UIDs", f.Validity)
	c.printf("* OK [UIDNEXT %d] next UID", f.Next)
	return nil
}

func (c *conn) status(items []token) (string, error) {
	if len(items) < 3 || items[0].kind != '(' || items[len(items)-1].kind != ')' {
		return "", errSyntax
	}
	f, err := c.box.Folder()
	if err != nil {
		return "", err
	}
	var out []string
	for _, t := range items[1 : len(items)-1] {
		n := uint32(0)
		switch name := strings.ToUpper(t.s); name {
		case "MESSAGES":
			n = uint32(len(f.Messages))
		case "RECENT":
		case "UIDNEXT":
			n = f.Next
		case "UIDVALIDITY":
			n = f.Validity
		case "UNSEEN":
			for _, m := range f.Messages {
				if !m.Seen {
					n++
				}
			}
		default:
			return "", errSyntax
		}
		out = append(out, strings.ToUpper(t.s), strconv.FormatUint(uint64(n), 10))
	}
	return strings.Join(out, " "), nil
}

// update tells the client what became of the folder, RFC 3501 §5.2. gone: also
// which messages are no longer there.
func (c *conn) update(gone bool) error {
	if !c.selected {
		return nil
	}
	f, err := c.box.Folder()
	if err != nil {
		return err
	}
	now := map[uint32]bool{}
	for _, m := range f.Messages {
		now[m.UID] = true
	}
	if gone {
		for i := 0; i < len(c.uids); {
			if now[c.uids[i]] {
				i++
				continue
			}
			c.uids = slices.Delete(c.uids, i, i+1)
			c.printf("* %d EXPUNGE", i+1)
		}
	}
	had := len(c.uids)
	for _, m := range f.Messages {
		if had == 0 || m.UID > c.uids[had-1] {
			c.uids = append(c.uids, m.UID)
		}
	}
	if len(c.uids) > had {
		c.printf("* %d EXISTS", len(c.uids))
		c.printf("* 0 RECENT")
	}
	return nil
}

func (c *conn) expunge() error {
	f, err := c.box.Folder()
	if err != nil {
		return err
	}
	var list []uint32
	for _, m := range f.Messages {
		if m.Deleted {
			list = append(list, m.UID)
		}
	}
	if list == nil {
		return nil
	}
	return c.box.Expunge(list)
}

// metadata has the answers of TS.46 §2.1.1 (Getmetadata, Setmetadata). Only
// server annotations: the folder is "".
func (c *conn) metadata(tag, name string, list []token) {
	bad := func() { c.printf("%s BAD %s invalid parameter", tag, name) }
	if len(list) < 2 || list[0].kind != 's' || list[0].s != "" {
		bad()
		return
	}
	list = list[1:]
	if list[0].kind == '(' {
		if len(list) < 3 || list[len(list)-1].kind != ')' {
			bad()
			return
		}
		list = list[1 : len(list)-1]
	} else if name == "SETMETADATA" || len(list) != 1 {
		bad()
		return
	}
	for _, t := range list {
		if !t.text() {
			bad()
			return
		}
	}
	if name == "GETMETADATA" {
		var out []string
		for _, t := range list {
			v, ok := c.box.Metadata(t.s)
			if !ok {
				c.printf("%s BAD GETMETADATA command not allowed", tag)
				return
			}
			out = append(out, t.s, quoted(v))
		}
		c.printf(`* METADATA "" (%s)`, strings.Join(out, " "))
	} else {
		if len(list)%2 != 0 {
			bad()
			return
		}
		for i := 0; i < len(list); i += 2 {
			if !c.box.SetMetadata(list[i].s, list[i+1].s) {
				bad()
				return
			}
		}
	}
	c.printf("%s OK %s complete", tag, name)
}

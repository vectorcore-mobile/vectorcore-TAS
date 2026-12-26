package imap

import (
	"bufio"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

const sample = "From: 15550199@vvm.example.net\r\nTo: 15550100@vvm.example.net\r\nDate: Fri, 25 Dec 2026 10:00:00 +0000\r\nSubject: voice \"mail\"\r\n" +
	"Message-ID: <1@x>\r\nContent-Duration: 3\r\nX-Long: a\r\n b\r\nMIME-Version: 1.0\r\nContent-Type: multipart/voice-message; boundary=\"b1\"\r\n\r\n" +
	"--b1\r\nContent-Type: audio/wav; codec=g711u\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment; filename=\"m.wav\"\r\n\r\nQUJD\r\n--b1--\r\n"

type fake struct {
	mu   sync.Mutex
	list []Message
	next uint32
	fail bool
	pass string
	meta string
	more string // at the end of a message
}

func (f *fake) Account(user string) (string, Mailbox, error) {
	switch user {
	case "chris":
		return f.pass, f, nil
	case "broken":
		return "", nil, errors.New("disk")
	}
	return "", nil, UnknownUser
}
func (f *fake) Key() string { return "chris" }
func (f *fake) Folder() (Folder, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail {
		return Folder{}, NotActivated
	}
	return Folder{77, f.next, slices.Clone(f.list)}, nil
}
func (f *fake) Raw(uid uint32) ([]byte, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, m := range f.list {
		if m.UID == uid {
			return []byte(sample + f.more), nil
		}
	}
	return nil, No("no such message")
}
func (f *fake) SetFlags(uid uint32, seen, deleted bool) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	for i := range f.list {
		if f.list[i].UID == uid {
			f.list[i].Seen, f.list[i].Deleted = seen, deleted
		}
	}
	return nil
}
func (f *fake) Expunge(uids []uint32) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.list = slices.DeleteFunc(f.list, func(m Message) bool { return slices.Contains(uids, m.UID) })
	return nil
}
func (f *fake) Quota() ([]Resource, error) {
	return []Resource{{"STORAGE", 1, 2}, {"voice", 3, 4}}, nil
}
func (f *fake) Metadata(n string) (string, bool) { return "", n == "/private/VVM/GreetingTypesAllowed" }
func (f *fake) SetMetadata(n, v string) bool {
	f.meta = v
	return n == "/private/VVM/Accept"
}
func (f *fake) Command(name, args string) (string, error) {
	if name == "XHELLO" {
		return "hello " + args, nil
	}
	return "", NotAllowed
}

type client struct {
	t   *testing.T
	c   net.Conn
	r   *bufio.Reader
	tag int
}

func start(t *testing.T, change func(*Config)) (*fake, *Server) {
	t.Helper()
	at := time.Date(2026, 12, 25, 11, 0, 0, 0, time.FixedZone("", 3600))
	f := &fake{pass: `se"cret`, next: 12, list: []Message{{UID: 3, Received: at, Seen: true}, {UID: 7, Received: at.AddDate(0, 0, 1)}, {UID: 11, Received: at.AddDate(0, 0, 2)}}}
	cfg := Config{Listen: "127.0.0.1:0", Realm: "vvm.example.net", MaxConnections: 5, MaxPerUser: 2, LoginTimeout: 5 * time.Second, IdleTimeout: 5 * time.Second, WriteTimeout: 5 * time.Second}
	if change != nil {
		change(&cfg)
	}
	s, err := Listen(cfg, f, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	s.Start()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if s.Close(ctx); ctx.Err() != nil || s.Open() != 0 {
			t.Error("did not close")
		}
	})
	return f, s
}

func dial(t *testing.T, addr string) *client {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(10 * time.Second))
	return &client{t: t, c: c, r: bufio.NewReader(c)}
}

func (c *client) line() string {
	c.t.Helper()
	l, err := c.r.ReadString('\n')
	if err != nil {
		c.t.Fatalf("%q %v", l, err)
	}
	return l
}

// answer reads up to the tagged line, literals included.
func (c *client) answer(tag string) string {
	c.t.Helper()
	all := ""
	for {
		l := c.line()
		all += l
		if i := strings.LastIndexByte(l, '{'); i >= 0 && strings.HasSuffix(l, "}\r\n") {
			n, _ := strconv.Atoi(l[i+1 : len(l)-3])
			b := make([]byte, n)
			io.ReadFull(c.r, b)
			all += string(b)
			continue
		}
		if strings.HasPrefix(l, tag+" ") {
			return all
		}
	}
}

func (c *client) do(cmd string) string {
	c.t.Helper()
	c.tag++
	tag := fmt.Sprint(c.tag)
	fmt.Fprintf(c.c, "%s %s\r\n", tag, cmd)
	return c.answer(tag)
}

// want runs a command; the answer must have each of these.
func (c *client) want(cmd string, parts ...string) string {
	c.t.Helper()
	a := c.do(cmd)
	for _, p := range parts {
		if !strings.Contains(a, p) {
			c.t.Errorf("%s: %q is not in\n%s", cmd, p, a)
		}
	}
	return a
}

func session(t *testing.T, s *Server) *client {
	t.Helper()
	c := dial(t, s.Addr())
	c.line()
	c.want(`LOGIN chris "se\"cret"`, " OK ")
	return c
}

func TestSession(t *testing.T) {
	f, s := start(t, nil)
	c := dial(t, s.Addr())
	if l := c.line(); !strings.HasPrefix(l, "* OK [CAPABILITY IMAP4rev1 AUTH=DIGEST-MD5 QUOTA METADATA]") {
		t.Error(l)
	}
	c.want("SELECT INBOX", "BAD not logged in")
	c.want("STARTTLS", "NO command not allowed")
	c.want("LOGIN chris wrong", "NO invalid password")
	c.want("LOGIN nobody x", "NO unknown user")
	fmt.Fprint(c.c, "a LOGIN {5}\r\n")
	if l := c.line(); !strings.HasPrefix(l, "+ ") {
		t.Fatal(l)
	}
	fmt.Fprint(c.c, "chris {7}\r\n")
	c.line()
	fmt.Fprint(c.c, "se\"cret\r\n")
	if a := c.answer("a"); !strings.Contains(a, "a OK") {
		t.Fatal(a)
	}
	c.want("CAPABILITY", "* CAPABILITY IMAP4rev1 QUOTA METADATA\r\n")
	c.want("FETCH 1 FLAGS", "BAD no folder selected")
	c.want("CHECK", "BAD no folder selected")
	c.want("SELECT Greetings", "NO no such folder")
	c.want("SELECT inbox", `* FLAGS (\Seen \Deleted)`, "* 3 EXISTS", "* OK [UNSEEN 2]", "[UIDVALIDITY 77]", "[UIDNEXT 12]", "OK [READ-WRITE]")
	c.want(`LIST "" "*"`, `* LIST (\Noinferiors) NIL INBOX`)
	c.want(`LIST "" ""`, `* LIST (\Noselect) NIL ""`)
	if a := c.want(`LIST "" "X%"`, "OK"); strings.Contains(a, "* LIST") {
		t.Error(a)
	}
	c.want("STATUS INBOX (MESSAGES UNSEEN UIDNEXT UIDVALIDITY RECENT)", "* STATUS INBOX (MESSAGES 3 UNSEEN 2 UIDNEXT 12 UIDVALIDITY 77 RECENT 0)")
	c.want("STATUS INBOX (SIZE)", "BAD")
	c.want("STATUS Greetings (MESSAGES)", "NO command not allowed")
	c.want("GETQUOTAROOT INBOX", `* QUOTAROOT INBOX ""`, `* QUOTA "" (STORAGE 1 2 voice 3 4)`)
	c.want(`GETQUOTA ""`, `* QUOTA "" (`)
	c.want(`GETMETADATA "" /private/VVM/GreetingTypesAllowed`, `* METADATA "" (/private/VVM/GreetingTypesAllowed "")`)
	c.want(`GETMETADATA "" /private/x`, "BAD GETMETADATA command not allowed")
	c.want(`SETMETADATA "" (/private/VVM/Accept "audio/wav; codec=g711a")`, "OK SETMETADATA complete")
	if f.meta != "audio/wav; codec=g711a" {
		t.Error(f.meta)
	}
	c.want(`SETMETADATA "" (/private/VVM/Accept)`, "BAD")
	c.want("XHELLO you", "OK hello you")
	c.want("IDLE", "NO command not allowed")
	c.want("UID COPY 1 x", "NO command not allowed")
	c.want("", "BAD")

	// APPEND is refused before the message is sent.
	c.want("APPEND INBOX {99999}", "NO command not allowed")

	c.want("SEARCH ALL", "* SEARCH 1 2 3\r\n")
	for q, want := range map[string]string{
		"1:* NOT DELETED": "3 7 11", "UID 7": "7", "UID 100:*": "11", "UNSEEN": "7 11", "SEEN": "3", "SINCE 26-Dec-2026": "7 11", "ON 25-Dec-2026": "3",
		"BEFORE 26-Dec-2026": "3", "SENTON 25-Dec-2026": "3 7 11", "OR UID 3 UID 7": "3 7", "(UNSEEN UID 3:7)": "7", `FROM "15550199"`: "3 7 11", "SUBJECT nothing": "",
		"HEADER X-Long b": "3 7 11", "NOT (OR 1 2)": "11", "CHARSET UTF-8 ALL": "3 7 11", "RECENT": "", "OLD KEYWORD x": "", "UNKEYWORD x 2": "7",
	} {
		c.want("UID SEARCH "+q, strings.TrimRight("* SEARCH "+want, " ")+"\r\n", " OK ")
	}
	for _, q := range []string{"", "(", "(ALL", "ALL)", "NOT", "OR ALL", "UID x", "SINCE x", "HEADER a", "0"} {
		c.want("SEARCH "+q, "BAD")
	}
	c.want("SEARCH TEXT x", "NO command not allowed")
	c.want("SEARCH CHARSET KOI8-R ALL", "NO [BADCHARSET")

	c.want("FETCH 1:2 FLAGS", `* 1 FETCH (FLAGS (\Seen))`, "* 2 FETCH (FLAGS ())")
	c.want("FETCH 4 FLAGS", "BAD")
	c.want("UID FETCH 4 FLAGS", " OK ")
	c.want("UID FETCH 7 ALL", "* 2 FETCH (UID 7 FLAGS () INTERNALDATE \"26-Dec-2026 11:00:00 +0100\" RFC822.SIZE "+strconv.Itoa(len(sample))+
		` ENVELOPE ("Fri, 25 Dec 2026 10:00:00 +0000" "voice \"mail\"" ((NIL NIL "15550199" "vvm.example.net")) ((NIL NIL "15550199" "vvm.example.net")) ((NIL NIL "15550199" "vvm.example.net")) ((NIL NIL "15550100" "vvm.example.net")) NIL NIL NIL "<1@x>"))`)
	const audio = `("AUDIO" "WAV" ("CODEC" "g711u") NIL NIL "BASE64" 4`
	c.want("FETCH 2 (BODY BODYSTRUCTURE)", "BODY ("+audio+`) "VOICE-MESSAGE")`,
		"BODYSTRUCTURE ("+audio+` NIL ("ATTACHMENT" ("FILENAME" "m.wav")) NIL NIL) "VOICE-MESSAGE" ("BOUNDARY" "b1") NIL NIL NIL))`)
	for spec, want := range map[string]string{
		"": sample, "HEADER": sample[:strings.Index(sample, "--b1")], "TEXT": sample[strings.Index(sample, "--b1"):], "1": "QUJD", "1.MIME": "Content-Type: audio/wav; codec=g711u\r\nContent-Transfer-Encoding: base64\r\nContent-Disposition: attachment; filename=\"m.wav\"\r\n\r\n",
		"HEADER.FIELDS (x-long date)": "Date: Fri, 25 Dec 2026 10:00:00 +0000\r\nX-Long: a\r\n b\r\n\r\n",
		"HEADER.FIELDS.NOT (FROM TO DATE SUBJECT MESSAGE-ID MIME-VERSION CONTENT-TYPE X-LONG)": "Content-Duration: 3\r\n\r\n",
	} {
		c.want("FETCH 2 BODY.PEEK["+spec+"]", fmt.Sprintf("* 2 FETCH (BODY[%s] {%d}\r\n%s)\r\n", spec, len(want), want))
	}
	c.want("FETCH 2 BODY[2]", `BODY[2] NIL`)
	c.want("FETCH 3 BODY.PEEK[]<0.5>", "NO command not allowed")
	for _, bad := range []string{"BODY[", "BODY[0]", "BODY[X]", "BODY[HEADER.FIELDS]", "SIZE", "(FLAGS", "FLAGS UID", "()"} {
		c.want("FETCH 3 "+bad, "BAD")
	}
	if f.list[1].Seen != true || f.list[2].Seen { // BODY[2] above was no PEEK
		t.Error(f.list)
	}
	c.want("FETCH 3 RFC822.TEXT", `RFC822.TEXT {`, `FLAGS (\Seen))`)

	c.want(`STORE 1 -FLAGS (\Seen)`, "* 1 FETCH (FLAGS ())")
	c.want(`STORE 1 +FLAGS \Flagged`, "NO command not allowed")
	c.want(`STORE 1 FLAGS`, "BAD")
	c.want(`UID STORE 3 FLAGS (\Seen \Deleted)`, `* 1 FETCH (UID 3 FLAGS (\Seen \Deleted))`)
	if a := c.want(`UID STORE 7 +FLAGS.SILENT (\Deleted)`, " OK "); strings.Contains(a, "FETCH") {
		t.Error(a)
	}
	// While another session removes and a new one comes.
	f.mu.Lock()
	f.list, f.next = append(f.list, Message{UID: 12}), 13
	f.mu.Unlock()
	if a := c.want("EXPUNGE", "* 1 EXPUNGE\r\n* 1 EXPUNGE\r\n* 2 EXISTS"); strings.Contains(a, "* 2 EXPUNGE") {
		t.Error(a)
	}
	f.Expunge([]uint32{11})
	if a := c.want("FETCH 1:2 UID", "* 2 FETCH (UID 12)"); strings.Contains(a, "EXPUNGE") || strings.Contains(a, "* 1 F") {
		t.Error(a)
	}
	c.want("NOOP", "* 1 EXPUNGE")
	c.want("EXAMINE INBOX", "PERMANENTFLAGS ()", "[READ-ONLY]")
	c.want(`STORE 1 +FLAGS (\Deleted)`, "NO read-only")
	c.want("EXPUNGE", "NO read-only")
	c.want("SELECT INBOX", "* 1 EXISTS")
	c.want(`STORE 1 +FLAGS (\Deleted)`, " OK ")
	c.want("CLOSE", " OK ")
	c.want("CLOSE", "BAD")
	c.want("SELECT INBOX", "* 0 EXISTS")
	c.want("UID SEARCH ALL", "* SEARCH\r\n")
	f.mu.Lock()
	f.fail = true
	f.mu.Unlock()
	c.want("NOOP", "NO service is not activated")
	c.want("LOGOUT", "* BYE", " OK ")
	if _, err := c.r.ReadByte(); err != io.EOF {
		t.Error(err)
	}
	if s.Counters.Logins.Load() != 1 || s.Counters.Refused.Load() != 2 {
		t.Error("counters")
	}
}

// The example of RFC 2831 §4.
func TestDigestVector(t *testing.T) {
	p := response{"username": "chris", "realm": "elwood.innosoft.com", "nonce": "OA6MG9tEQGm2hh", "nc": "00000001", "cnonce": "OA6MHXh6VqTrRk", "digest-uri": "imap/elwood.innosoft.com"}
	if v := p.value("secret", "AUTHENTICATE"); v != "d388dad90d4bbd760a152321f2143af7" {
		t.Error(v)
	}
	if v := p.value("secret", ""); v != "ea40f60335c427b5527b84dbabcdfffd" {
		t.Error(v)
	}
}

func TestDigest(t *testing.T) {
	_, s := start(t, func(c *Config) { c.MaxConnections = 50 })
	decode := func(l string) string {
		b, err := base64.StdEncoding.DecodeString(strings.TrimSpace(strings.TrimPrefix(l, "+ ")))
		if err != nil {
			t.Fatal(l, err)
		}
		return string(b)
	}
	try := func(password string, change func(string) string) (*client, string) {
		c := dial(t, s.Addr())
		c.line()
		fmt.Fprint(c.c, "a AUTHENTICATE DIGEST-MD5\r\n")
		p, err := params(decode(c.line()))
		if err != nil || p["qop"] != "auth" || p["algorithm"] != "md5-sess" || p["realm"] != "vvm.example.net" {
			t.Fatal(p, err)
		}
		p["username"], p["nc"], p["cnonce"], p["digest-uri"] = "chris", "00000001", "abc=", "imap/vvm.example.net"
		// As Android's client writes it.
		v := fmt.Sprintf(`CHARSET=utf-8,username="chris",realm="%s",nonce="%s",nc=00000001,cnonce="abc=",digest-uri="imap/vvm.example.net",response=%s,qop=auth`, p["realm"], p["nonce"], response(p).value(password, "AUTHENTICATE"))
		fmt.Fprintf(c.c, "%s\r\n", base64.StdEncoding.EncodeToString([]byte(change(v))))
		l := c.line()
		if strings.HasPrefix(l, "+ ") {
			if d := decode(l); d != "rspauth="+response(p).value(password, "") {
				t.Error(d)
			}
			fmt.Fprint(c.c, "\r\n")
			l = c.line()
		}
		return c, l
	}
	same := func(s string) string { return s }
	c, l := try(`se"cret`, same)
	if l != "a OK login successful\r\n" {
		t.Fatal(l)
	}
	c.want("SELECT INBOX", "* 3 EXISTS")
	if _, l := try("wrong", same); l != "a NO invalid password\r\n" {
		t.Error(l)
	}
	for _, x := range [][2]string{{"nonce=\"", "nonce=\"x"}, {"imap/", "smtp/"}, {"00000001", "00000002"}, {"=auth", "=auth-int"}, {`realm="`, `realm="x`}, {"CHARSET", "realm=x,CHARSET"}, {"CHARSET", `authzid="other",CHARSET`}} {
		if _, l := try(`se"cret`, func(s string) string { return strings.Replace(s, x[0], x[1], 1) }); l != "a BAD wrong digest-response\r\n" {
			t.Error(x, l)
		}
	}
	d := dial(t, s.Addr())
	d.line()
	d.want("AUTHENTICATE PLAIN", "NO command not allowed")
	fmt.Fprint(d.c, "a AUTHENTICATE DIGEST-MD5\r\n")
	d.line()
	fmt.Fprint(d.c, "*\r\n")
	if l := d.line(); l != "a BAD not finished\r\n" {
		t.Error(l)
	}
}

func TestLimits(t *testing.T) {
	_, s := start(t, func(c *Config) { c.LoginTimeout, c.IdleTimeout = time.Second, 700*time.Millisecond })
	a, b := session(t, s), session(t, s)
	c := dial(t, s.Addr())
	c.line()
	c.want(`LOGIN chris "se\"cret"`, "NO [LIMIT]")
	a.want("LOGOUT", "BYE")
	b.want("NOOP", "OK")
	time.Sleep(100 * time.Millisecond)
	c.want(`LOGIN chris "se\"cret"`, "OK")
	if l := b.line(); !strings.HasPrefix(l, "* BYE") {
		t.Error(l)
	}
	// Three wrong ones, and never logged in.
	d, e := dial(t, s.Addr()), dial(t, s.Addr())
	d.line()
	d.want("LOGIN broken x", "NO application error")
	d.want("LOGIN chris x", "NO")
	fmt.Fprint(d.c, "x LOGIN chris x\r\n")
	d.answer("x")
	if l := d.line(); !strings.HasPrefix(l, "* BYE") {
		t.Error(l)
	}
	e.line()
	if l := e.line(); !strings.HasPrefix(l, "* BYE") {
		t.Error(l)
	}
	// More connections than allowed.
	for range 5 {
		dial(t, s.Addr()).line()
	}
	x := dial(t, s.Addr())
	if _, err := x.r.ReadByte(); err == nil || s.Counters.TooMany.Load() != 1 {
		t.Error(err, s.Counters.TooMany.Load())
	}
}

func certificate(t *testing.T) *tls.Config {
	key, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	c := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), DNSNames: []string{"vvm.example.net"}}
	der, err := x509.CreateCertificate(rand.Reader, c, c, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return &tls.Config{Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}}
}

func TestTLS(t *testing.T) {
	_, s := start(t, func(c *Config) { c.TLS, c.RequireTLS, c.ListenTLS = certificate(t), true, "127.0.0.1:0" })
	c := dial(t, s.Addr())
	if l := c.line(); !strings.Contains(l, "IMAP4rev1 STARTTLS LOGINDISABLED]") {
		t.Error(l)
	}
	c.want("LOGIN chris x", "NO [PRIVACYREQUIRED]")
	c.want("AUTHENTICATE DIGEST-MD5", "NO [PRIVACYREQUIRED]")
	// What is sent along with STARTTLS must not be taken as if it came over TLS.
	fmt.Fprint(c.c, "a STARTTLS\r\nb NOOP\r\n")
	if l := c.line(); l != "a OK begin TLS\r\n" {
		t.Fatal(l)
	}
	x := tls.Client(c.c, &tls.Config{InsecureSkipVerify: true})
	if err := x.Handshake(); err != nil {
		t.Fatal(err)
	}
	c.c, c.r = x, bufio.NewReader(x)
	c.want("CAPABILITY", "* CAPABILITY IMAP4rev1 AUTH=DIGEST-MD5 QUOTA")
	c.want("STARTTLS", "NO command not allowed")
	c.want(`LOGIN chris "se\"cret"`, "OK")

	y, err := tls.Dial("tcp", s.listeners[1].Addr().String(), &tls.Config{InsecureSkipVerify: true})
	if err != nil {
		t.Fatal(err)
	}
	defer y.Close()
	d := &client{t: t, c: y, r: bufio.NewReader(y)}
	d.line()
	d.want(`LOGIN chris "se\"cret"`, "OK")
}

func TestConfig(t *testing.T) {
	if err := (Config{Listen: "x", RequireTLS: true}).Validate(); err == nil || strings.Count(err.Error(), "\n") != 4 {
		t.Error(err)
	}
}

func TestMatch(t *testing.T) {
	for p, want := range map[string]bool{"*": true, "%": true, "INBOX": true, "IN*": true, "*X": true, "I%X": true, "": false, "INBO": false, "*Y": false, "INBOX*": true, "**I**": true, "XINBOX": false} {
		if match(p, "INBOX") != want {
			t.Error(p)
		}
	}
}

func TestParts(t *testing.T) {
	// Two parts, one inside; an empty one; a boundary that never ends.
	m := "Content-Type: multipart/mixed; boundary=a\r\n\r\npre\r\n--a\r\nContent-Type: multipart/mixed; boundary=b\r\n\r\n--b\r\n\r\nin\r\n--b--\r\n--a\r\n\r\n--a\r\nContent-Type: text/plain\r\n\r\nx\r\ny\r\n--a--\r\nafter"
	p := parsePart([]byte(m), 0)
	for spec, want := range map[string]string{"1.1": "in", "3": "x\r\ny", "3.MIME": "Content-Type: text/plain\r\n\r\n"} {
		if b, ok := p.section(spec); !ok || string(b) != want {
			t.Errorf("%s: %q %v", spec, b, ok)
		}
	}
	if len(p.parts) != 3 || !strings.Contains(p.structure(false), `"7BIT" 4 1)`) {
		t.Error(p.structure(false))
	}
	one := parsePart([]byte("Subject: x\r\n\r\nbody"), 0)
	if b, _ := one.section("1"); string(b) != "body" {
		t.Errorf("%q", b)
	}
	if one.structure(true) != `("TEXT" "PLAIN" NIL NIL NIL "7BIT" 4 0 NIL NIL NIL NIL)` {
		t.Error(one.structure(true))
	}
}

func FuzzCommand(f *testing.F) {
	for _, s := range []string{`a LOGIN {3}` + "\r\nabc x\r\n", `a UID FETCH 1:*,3 (FLAGS BODY.PEEK[HEADER.FIELDS (date)])` + "\r\n", `a SEARCH OR (NOT 1) SINCE 1-Jan-2026` + "\r\n",
		`a SETMETADATA "" (/x "y")` + "\r\n", `a STORE 1 +FLAGS (\Seen)` + "\r\n"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		b := &fake{next: 9, list: []Message{{UID: 3}, {UID: 7}}}
		srv := &Server{cfg: Config{WriteTimeout: time.Second}, backend: b, log: slog.New(slog.DiscardHandler), users: map[string]int{}}
		here, there := net.Pipe()
		defer here.Close()
		go io.Copy(io.Discard, there)
		c := &conn{s: srv, net: here, box: b, selected: true, uids: []uint32{3, 7}}
		c.use(here)
		text, literals, err := readCommand(bufio.NewReader(strings.NewReader(s)), func() error { return nil })
		if err != nil {
			return
		}
		tag, rest, _ := strings.Cut(text, " ")
		name, args, _ := strings.Cut(rest, " ")
		c.command(tag, strings.ToUpper(name), args, literals)
	})
}

func FuzzPart(f *testing.F) {
	f.Add(sample, "1.MIME")
	f.Fuzz(func(t *testing.T, m, spec string) {
		p := parsePart([]byte(m), 0)
		p.section(spec)
		p.structure(true)
		p.envelope()
		if b, ok := p.section(""); !ok || string(b) != m {
			t.Fatal("not the whole message")
		}
	})
}

func FuzzDigest(f *testing.F) {
	f.Add(`charset=utf-8,username="chris",realm="r",nonce="n",nc=00000001,cnonce="c",digest-uri="imap/x",response=1,qop=auth`)
	f.Fuzz(func(t *testing.T, s string) {
		if p, err := (digest{"r", "n"}).parse(s); err == nil && p.right("secret") {
			t.Fatal(s)
		}
	})
}

// Each answer has its own time to be written, also one larger than the buffer that
// comes long after the last. A client that does not read is given up.
func TestWriteTimeout(t *testing.T) {
	const limit = 300 * time.Millisecond
	f, s := start(t, func(c *Config) { c.WriteTimeout = limit })
	f.more = strings.Repeat("0123456789\r\n", 20_000)
	c := session(t, s)
	c.want("SELECT INBOX", " OK ")
	time.Sleep(2 * limit)
	if a := c.do("UID FETCH 7 BODY.PEEK[]"); !strings.Contains(a, f.more) {
		t.Error("not all of it came")
	}
	// Slow, but reading all the time: longer than the limit in all.
	c = session(t, s) // it keeps the last message it read
	c.want("SELECT INBOX", " OK ")
	f.mu.Lock()
	f.more = strings.Repeat("0123456789\r\n", 2_000_000)
	f.mu.Unlock()
	fmt.Fprint(c.c, "x UID FETCH 11 BODY.PEEK[]\r\n")
	n, b, began, last := 0, make([]byte, 1<<20), time.Now(), ""
	for !strings.HasSuffix(last, "x OK FETCH completed\r\n") {
		m, err := c.r.Read(b)
		if n += m; err != nil {
			t.Fatal(n, err)
		}
		last = (last + string(b[max(m-50, 0):m]))[max(len(last)+min(m, 50)-50, 0):]
		time.Sleep(time.Duration(m) * 3 * limit / time.Duration(len(f.more)))
	}
	if time.Since(began) < 2*limit {
		t.Error("the test was too fast to show anything")
	}
	if n < len(f.more) {
		t.Error(n)
	}
	fmt.Fprint(c.c, "y UID FETCH 11 BODY.PEEK[]\r\n")
	for end := time.Now().Add(5 * time.Second); s.Open() > 1; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("still open")
		}
	}
}

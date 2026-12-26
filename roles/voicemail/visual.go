package voicemail

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf16"

	"vectorcore-tas/internal/imap"
	"vectorcore-tas/internal/smpp"
	"vectorcore-tas/roles/voicemail/mailbox"
)

// Visual voicemail: the phone shows the messages in a list, GSMA TS.46 V3.0. The
// phone turns it on by SMS, gets its IMAP login in a STATUS SMS and news in SYNC
// SMS, and reads the messages over IMAP. Not here (docs/plans/
// m6.1-visual-voicemail.md): leaving messages over SMTP (§2.2), greetings (§2.6), text of messages
// (§2.5), push and its REST interface (§2.10, §2.11).

// VisualSettings configure it.
type VisualSettings struct {
	IMAP imap.Config // the realm is Server
	// Server is the name or address phones reach IMAP at (srv); it is also the
	// domain of user names and message addresses.
	Server   string
	Number   string // where phones send their SMS, and where ours come from (dn)
	Phone    string // the number to call voicemail (tui)
	Language string // ISO 639-2 (lang)
	// Port is where the phone listens for our SMS when it does not say so itself:
	// clients of protocol 1.1 do not. 0: none.
	Port int
	// ProtocolID of our SMS, TS 23.040 §9.2.3.9. The example of TS.46 §2.8.1 is 64,
	// "type 0", which a phone acknowledges and then discards by TS 23.040.
	ProtocolID byte
	// AlwaysPrefix: "1:" or "2:" before the server also for clients of protocols
	// before 1.3 (status).
	AlwaysPrefix bool
	Plus         bool // callers' numbers with "+"
	ALaw         bool // else u-law
	Delay        time.Duration
}

func (s VisualSettings) validate() error {
	errs := []error{s.IMAP.Validate()}
	check := func(ok bool, what string) {
		if !ok {
			errs = append(errs, errors.New(what))
		}
	}
	// The lengths are those of TS.46 §2.8.4.2, but the "1:" is part of 30.
	check(s.Server != "" && len(s.Server) <= 28 && strings.Trim(strings.ToLower(s.Server), "abcdefghijklmnopqrstuvwxyz0123456789-.") == "",
		"the visual voicemail server must be a name or IPv4 address of at most 28 characters")
	a, err := smpp.ParseAddress(s.Number)
	check(err == nil && a.TON != smpp.TONAlphanumeric, "the visual voicemail SMS number must be a number")
	check(digits(strings.TrimPrefix(s.Phone, "+")) && len(s.Phone) <= 16, "the voicemail number must have at most 16 digits")
	check(len(s.Language) == 3 && strings.Trim(s.Language, "abcdefghijklmnopqrstuvwxyz") == "", "the visual voicemail language must be three letters (ISO 639-2)")
	check(s.Port >= 0 && s.Port <= 65535, "the visual voicemail SMS port must be 0 to 65535")
	check(s.Delay >= 0, "the visual voicemail delay must not be negative")
	return errors.Join(errs...)
}

// visual is the service.
type visual struct {
	*queue // of SYNC SMS
	s      *Service
	set    VisualSettings
	from   smpp.Address
	imap   *imap.Server
	ref    atomic.Uint32 // of the last SMS in several parts
	busy   chan struct{} // requests being answered

	Requests, Answered atomic.Uint64 // SMS from phones; STATUS SMS sent
}

const maxRequests = 50 // at once; the SMSC then keeps more for later

func newVisual(s *Service, set VisualSettings) (*visual, error) {
	from, err := smpp.ParseAddress(set.Number)
	if err != nil {
		return nil, err
	}
	return &visual{queue: newQueue(*s.set.SMSC, set.Delay), s: s, set: set, from: from, busy: make(chan struct{}, maxRequests)}, nil
}

func (v *visual) listen() (err error) {
	c := v.set.IMAP
	c.Realm = v.set.Server
	if v.imap, err = imap.Listen(c, v, v.s.log); err == nil {
		v.imap.Start()
	}
	return err
}

// Requests from phones.

// request is an SMS from a phone, TS.46 §2.8.6 to §2.8.8.
type request struct {
	what            string // Activate, Deactivate or STATUS
	client, prefix  string
	version, port   int
	hasPort, hasAny bool // it says a port; it says anything of the client
}

// parseRequest reads one. Names are case-sensitive (§2.8.6).
func parseRequest(s string) (r request, ok bool) {
	what, rest, _ := strings.Cut(strings.TrimRight(s, "\x00\r\n "), ":")
	if r.what = what; what != "Activate" && what != "Deactivate" && what != "STATUS" {
		return r, false
	}
	for f := range strings.SplitSeq(rest, ";") {
		name, value, is := strings.Cut(f, "=")
		if len(value) > 30 {
			return r, false
		}
		switch {
		case f == "":
		case !is:
			// The client prefix, "always followed by a colon"; the examples and Android
			// leave that out.
			if r.prefix = strings.TrimSuffix(f, ":"); len(r.prefix) > 30 {
				return r, false
			}
		case name == "pv":
			n, err := strconv.Atoi(value)
			if err != nil || n < 10 || n > 99 {
				return r, false
			}
			r.version, r.hasAny = n, true
		case name == "ct":
			r.client, r.hasAny = value, true
		case name == "pt":
			n, err := strconv.ParseUint(value, 10, 16)
			if err != nil {
				return r, false
			}
			r.port, r.hasPort = int(n), true
		}
	}
	return r, !strings.ContainsFunc(r.client+r.prefix, func(c rune) bool { return c < ' ' || c > '~' })
}

// requestOf reads the text of an SMS from the SMSC.
func requestOf(m smpp.Message) (request, bool) {
	b := m.Text
	if m.ESMClass&smpp.UserData != 0 { // the header, with the port it was sent to
		if len(b) == 0 || len(b) <= int(b[0]) {
			return request{}, false
		}
		b = b[1+int(b[0]):]
	}
	if m.DataCoding == 8 { // UCS2, SMPP v3.4 §5.2.19
		var u []uint16
		for ; len(b) >= 2; b = b[2:] {
			u = append(u, binary.BigEndian.Uint16(b))
		}
		return parseRequest(string(utf16.Decode(u)))
	}
	if r, ok := parseRequest(string(b)); ok {
		return r, true
	}
	// SMPP leaves open how the SMSC's default alphabet comes (§5.2.19, 0). Some, such as
	// vectorcore-smsc, pass on what was on the air: 7 bit for a character, packed
	// (TS 23.038 §6.1.2.1).
	return parseRequest(unpack(b))
}

// unpack reads packed 7-bit characters. Of the alphabet of TS 23.038 §6.2.1 only
// what differs from ASCII and may be in a request is changed.
func unpack(b []byte) string {
	var out []byte
	for i := range len(b) * 8 / 7 {
		at := i * 7
		v := uint16(b[at/8])
		if at/8+1 < len(b) {
			v |= uint16(b[at/8+1]) << 8
		}
		c := byte(v>>(at%8)) & 0x7f
		if i == len(b)*8/7-1 && len(b)%7 == 0 && c == 0 {
			break // seven bits left over, not a character
		}
		switch c {
		case 0x00:
			c = '@'
		case 0x02:
			c = '$'
		case 0x11:
			c = '_'
		}
		out = append(out, c)
	}
	return string(out)
}

// message takes an SMS from the SMSC; it must not wait.
func (v *visual) message(m smpp.Message) uint32 {
	if strings.TrimPrefix(m.To.Value, "+") != v.from.Value {
		v.s.log.Warn("visual voicemail: SMS for another number ignored", "to", m.To.Value, "from", m.From.Value)
		return smpp.StatusOK
	}
	r, ok := requestOf(m)
	if !ok {
		v.s.log.Info("visual voicemail: SMS not understood", "from", m.From.Value, "data_coding", m.DataCoding, "octets", len(m.Text))
		return smpp.StatusOK
	}
	number, ok := v.sender(m.From)
	if !ok {
		v.s.log.Warn("visual voicemail: the sender of an SMS is not an international number", "from", m.From.Value, "type", m.From.TON)
		return smpp.StatusOK
	}
	select {
	case v.busy <- struct{}{}:
	default:
		return smpp.StatusTemporary
	}
	v.s.mu.Lock()
	defer v.s.mu.Unlock()
	if v.s.closed {
		<-v.busy
		return smpp.StatusTemporary
	}
	v.Requests.Add(1)
	v.s.wg.Go(func() {
		defer func() { <-v.busy }()
		v.answer(number, r)
	})
	return smpp.StatusOK
}

// sender returns the phone's number, international without "+". The SMSC names it: the
// phone cannot write another.
func (v *visual) sender(a smpp.Address) (string, bool) {
	n, plus := strings.CutPrefix(a.Value, "+")
	switch {
	case !digits(n):
		return "", false
	case plus || a.TON == smpp.TONInternational:
		return n, true
	case a.TON == smpp.TONNational && v.s.set.NationalPrefix != "":
		return v.s.set.NationalPrefix[1:] + n, true
	}
	return "", false
}

// answer does what the phone asks and tells it the status, TS.46 §2.7, §2.8.4.
func (v *visual) answer(number string, r request) {
	log := v.s.log.With("from", number, "request", r.what, "client", r.client, "version", r.version)
	to := &mailbox.Visual{Number: number, Version: r.version, Prefix: r.prefix, Port: v.set.Port}
	if r.hasPort {
		to.Port = r.port
	}
	text, held := "", false
	b, code := v.s.find("tel:+" + number)
	if code == 0 {
		var err error
		b, err = v.s.store.ChangeVisual(b.ID, func(b mailbox.Box, x *mailbox.Visual) {
			first := x.Password == ""
			// Another phone of the user has it: only turning it on here takes it over.
			if held = x.Active && x.Number != number && r.what != "Activate"; held {
				return
			}
			if first || r.what == "Deactivate" || x.Number != number { // a phone that was turned off, or lost, no longer gets in
				x.Password = newPassword()
			}
			if x.Number != number || first || r.what == "Activate" {
				x.Number, x.Port, x.Prefix = number, to.Port, r.prefix
			}
			if r.hasAny {
				x.Client, x.Version = r.client, r.version
			}
			if r.hasPort {
				x.Port = r.port
			}
			if r.prefix != "" {
				x.Prefix = r.prefix
			}
			if active := r.what == "Activate" || r.what == "STATUS" && x.Active; active != x.Active {
				x.Active, x.Since = active, time.Now().UTC().Truncate(time.Second)
				// The phone reads the whole mailbox first.
				x.ToldUID, x.ToldChanges = b.LastUID, x.Changes
			}
		})
		if err != nil {
			log.Error("visual voicemail: not saved", "err", err)
			code = 500
		} else if held {
			to.Password = newPassword() // of no use; the field may not be empty
			b.Visual = to
			text = v.status(b)
		} else {
			to = b.Visual
			text = v.status(b)
		}
	}
	switch { // rc, §2.8.4.2
	case code == 404:
		text = "STATUS:st=U;rc=3" // mailbox unknown
	case code != 0:
		text = "STATUS:st=U;rc=1" // system error
	}
	// Not tried again: "the client may retry a command that has not returned a
	// response", §2.8.1.
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	if err := v.send(ctx, to, text); err != nil {
		v.Refused.Add(1)
		log.Warn("visual voicemail: status not sent", "err", err)
		return
	}
	v.Answered.Add(1)
	log.Info("visual voicemail: status sent", "mailbox", b.ID, "active", code == 0 && to.Active, "code", code)
}

// newPassword is at most 30 characters (§2.8.4.2), and enough that nobody finds
// it by trying: 128 bits.
func newPassword() string { return rand.Text() }

// status is what a STATUS SMS says, §2.8.4.2.
func (v *visual) status(b mailbox.Box) string {
	x, set := b.Visual, v.s.set
	st := "R" // ready: there is no tutorial (status N)
	if !x.Active {
		st = "P"
	}
	server := v.set.Server
	// Protocol 1.3, and TS.46, write "1:" before an address and "2:" before a name.
	// Android's client speaks 1.1 and takes all of srv as the server (ref: AOSP Dialer,
	// ImapHelper.java).
	if x.Version >= 13 || v.set.AlwaysPrefix {
		if _, err := netip.ParseAddr(server); err == nil {
			server = "1:" + server
		} else {
			server = "2:" + server
		}
	}
	// No SMTP (spt, smtp_u and smtp_pw are 0), no greetings from the phone (g_len, vs_len), no
	// text of messages (vtc, vt).
	return fmt.Sprintf("STATUS:st=%s;rc=0;srv=%s;tui=%s;dn=%s;ipt=%d;spt=0;u=%s;pw=%s;lang=%s;g_len=0;vs_len=0;pw_len=%d-%d;smtp_u=0;smtp_pw=0;vtc=N;vt=0",
		st, server, v.set.Phone, v.set.Number, v.port(), v.user(x), x.Password, v.set.Language, set.PINMin, set.PINMax)
}

// port is ipt, the one with STARTTLS or without TLS if there is one.
func (v *visual) port() int {
	a := v.set.IMAP.Listen
	if a == "" {
		a = v.set.IMAP.ListenTLS
	}
	_, p, _ := net.SplitHostPort(a)
	n, _ := strconv.Atoi(p)
	return n
}

func (v *visual) user(x *mailbox.Visual) string { return x.Number + "@" + v.set.Server }

// defaultPrefix is the client prefix, §2.8.2.2.
const defaultPrefix = "//VVM"

// send submits one text, in several SMS when it is long.
func (v *visual) send(ctx context.Context, to *mailbox.Visual, text string) error {
	prefix := to.Prefix
	if prefix == "" {
		prefix = defaultPrefix
	}
	for _, t := range segments([]byte(prefix+":"+text), to.Port, byte(v.ref.Add(1))) {
		m := smpp.Message{From: v.from, To: smpp.Address{TON: smpp.TONInternational, NPI: smpp.NPIISDN, Value: to.Number},
			ProtocolID: v.set.ProtocolID, DataCoding: 4, Text: t.text} // 8 bit, SMPP v3.4 §5.2.19
		if t.header {
			m.ESMClass = smpp.UserData
		}
		if _, err := v.s.smsc.Submit(ctx, m); err != nil {
			return err
		}
	}
	return nil
}

type segment struct {
	text   []byte
	header bool
}

// segments cuts a text into SMS of at most 140 octets with the user data header of
// TS 23.040 §9.2.3.24: the port (§9.2.3.24.4) in each, and the number of the part
// (§9.2.3.24.1) when there are several.
func segments(text []byte, port int, ref byte) (out []segment) {
	var address []byte
	if port > 0 {
		// TS.46 §2.8.1: to the client's port; ours, which nobody uses, is the same.
		p := binary.BigEndian.AppendUint16([]byte{0x05, 4}, uint16(port))
		address = binary.BigEndian.AppendUint16(p, uint16(port))
	}
	const most = 140
	with := func(header, t []byte) segment {
		if len(header) == 0 {
			return segment{t, false}
		}
		return segment{append(append([]byte{byte(len(header))}, header...), t...), true}
	}
	if one := with(address, text); len(one.text) <= most {
		return []segment{one}
	}
	size := most - 1 - 5 - len(address)
	parts := slices.Collect(slices.Chunk(text, size))
	for i, t := range parts {
		out = append(out, with(append([]byte{0x00, 3, ref, byte(len(parts)), byte(i + 1)}, address...), t))
	}
	return out
}

// News for phones.

func (v *visual) run(ctx context.Context) {
	for _, b := range v.s.store.Boxes() { // what could not be told before
		if x := b.Visual; x != nil && x.Active && (x.ToldUID < b.LastUID || x.ToldChanges != x.Changes) {
			v.changed(b.Identities)
		}
	}
	v.queue.run(ctx, v.tell)
}

// tell sends the SYNC SMS a phone needs, TS.46 §2.8.2.
func (v *visual) tell(ctx context.Context, n *notice) {
	b, err := v.s.store.Known(n.identities[0])
	if err != nil || b.Visual == nil || !b.Visual.Active {
		return
	}
	b, list, err := v.s.store.Get(b.ID)
	x := b.Visual
	if err != nil || x == nil || !x.Active {
		return
	}
	slices.SortFunc(list, func(p, q mailbox.Message) int { return int(int64(p.UID) - int64(q.UID)) })
	fresh := 0
	for _, m := range list {
		if m.New {
			fresh++
		}
	}
	// send returns false when the rest has to wait.
	send := func(what, text string, told func(*mailbox.Visual)) bool {
		err := v.send(ctx, x, text)
		switch v.sort(ctx, n, err) {
		case sent:
			v.s.log.Info("visual voicemail: phone told", "to", x.Number, "mailbox", b.ID, "event", what)
		case later:
			v.s.log.Debug("visual voicemail: SMS put off", "to", x.Number, "err", err)
			return false
		case refused:
			v.s.log.Warn("visual voicemail: the SMSC refused an SMS", "to", x.Number, "err", err)
		}
		if _, err := v.s.store.ChangeVisual(b.ID, func(_ mailbox.Box, y *mailbox.Visual) { told(y) }); err != nil && !errors.Is(err, mailbox.ErrNotFound) {
			v.s.log.Warn("visual voicemail: not noted that the phone knows", "mailbox", b.ID, "err", err)
		}
		return true
	}
	for _, m := range list {
		if m.UID <= x.ToldUID || !m.New {
			continue
		}
		if !send("new message", v.newMessage(m, fresh), func(y *mailbox.Visual) { y.ToldUID = max(y.ToldUID, m.UID) }) {
			return
		}
	}
	if x.ToldChanges == x.Changes {
		return
	}
	// "TUI session logout": one SMS after the call, not one for each message heard.
	if v.s.listening(b.ID) {
		v.again(n, max(v.delay, time.Second))
		return
	}
	send("mailbox update", fmt.Sprintf("SYNC:ev=MBU;c=%d", fresh), func(y *mailbox.Visual) { y.ToldChanges = x.Changes })
}

// newMessage is a SYNC SMS for a new message, §2.8.2.2.
func (v *visual) newMessage(m mailbox.Message, fresh int) string {
	from := ""
	if n, ok := v.caller(m); ok { // left out when the caller withheld it
		from = "s=" + n + ";"
	}
	return fmt.Sprintf("SYNC:ev=NM;id=%d;c=%d;t=v;%sdt=%s;l=%d", m.UID, fresh, from,
		m.Received.Local().Format("02/01/2006 15:04 -0700"), seconds(m.Length))
}

func seconds(d time.Duration) int { return int((d + time.Second/2) / time.Second) }

// caller returns the caller's telephone number, if there is one to show.
func (v *visual) caller(m mailbox.Message) (string, bool) {
	n, ok := strings.CutPrefix(m.From, "tel:+")
	if !ok || m.Withheld || !digits(n) {
		return "", false
	}
	if v.set.Plus {
		n = "+" + n
	}
	return n, true
}

// Reading over IMAP.

// Account implements imap.Backend.
func (v *visual) Account(user string) (string, imap.Mailbox, error) {
	number, domain, _ := strings.Cut(user, "@")
	b, err := v.s.store.Known("tel:+" + number)
	if err != nil || !strings.EqualFold(domain, v.set.Server) || b.Visual == nil || b.Visual.Number != number {
		return "", nil, imap.UnknownUser
	}
	if !b.Visual.Active {
		return "", nil, imap.NotActivated
	}
	return b.Visual.Password, &visualBox{v: v, id: b.ID, password: b.Visual.Password, alaw: v.set.ALaw}, nil
}

// visualBox is a mailbox in one IMAP session.
type visualBox struct {
	v        *visual
	id       string
	password string
	alaw     bool
}

// Key implements imap.Mailbox.
func (x *visualBox) Key() string { return x.id }

// messages lists the messages by UID, as long as the login is still good.
func (x *visualBox) messages() (mailbox.Box, []mailbox.Message, error) {
	b, list, err := x.v.s.store.Get(x.id)
	if err != nil || b.Visual == nil || !b.Visual.Active || b.Visual.Password != x.password {
		return b, nil, imap.NotActivated
	}
	slices.SortFunc(list, func(p, q mailbox.Message) int { return int(int64(p.UID) - int64(q.UID)) })
	return b, list, nil
}

// Folder implements imap.Mailbox.
func (x *visualBox) Folder() (f imap.Folder, err error) {
	b, list, err := x.messages()
	if err != nil {
		return f, err
	}
	f.Validity, f.Next = b.Validity(), b.LastUID+1
	for _, m := range list {
		f.Messages = append(f.Messages, imap.Message{UID: m.UID, Received: m.Received, Seen: !m.New, Deleted: m.Deleted})
	}
	return f, nil
}

func gone(err error) error {
	if errors.Is(err, mailbox.ErrNotFound) {
		return imap.No("no such message")
	}
	return err
}

// SetFlags implements imap.Mailbox.
func (x *visualBox) SetFlags(uid uint32, seen, deleted bool) error {
	return gone(x.v.s.store.SetFlags(x.id, uid, seen, deleted))
}

// Expunge implements imap.Mailbox.
func (x *visualBox) Expunge(uids []uint32) error { return gone(x.v.s.store.Expunge(x.id, uids)) }

// Raw implements imap.Mailbox: the headers of TS.46 §2.1.5.1.
func (x *visualBox) Raw(uid uint32) ([]byte, error) {
	b, list, err := x.messages()
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(m mailbox.Message) bool { return m.UID == uid })
	if i < 0 {
		return nil, imap.No("no such message")
	}
	m := list[i]
	clip, err := x.v.s.store.Audio(x.id, m.ID)
	if err != nil {
		return nil, gone(err)
	}
	server, codec := x.v.set.Server, "g711u"
	if x.alaw {
		codec = "g711a"
	}
	from, ok := x.v.caller(m)
	if !ok {
		from = "Unknown"
	}
	length, boundary := seconds(m.Length), "vm-"+m.ID
	var s strings.Builder
	line := func(format string, a ...any) { fmt.Fprintf(&s, format+"\r\n", a...) }
	line("From: %s@%s", from, server)
	line("To: %s@%s", b.Visual.Number, server)
	line("Date: %s", m.Received.Format(time.RFC1123Z))
	line("Subject: voice mail")
	line("Message-ID: <%s@%s>", m.ID, server)
	line("Message-Context: voice-message")
	line("Content-Duration: %d", length)
	line("MIME-Version: 1.0 (Voice Version 2.0)")
	line(`Content-Type: multipart/voice-message; boundary="%s"`, boundary)
	line("")
	// No text part, as the example of TS.46 has it: Android shows any text as what the
	// caller said (ref: AOSP Dialer, ImapHelper.java).
	line("--%s", boundary)
	line("Content-Type: audio/wav; codec=%s", codec) // §2.1.3 table 8
	line("Content-Transfer-Encoding: base64")
	line(`Content-Disposition: attachment; filename="message.wav"`)
	line("Content-Duration: %d", length)
	line("")
	audio := clip.WAVG711(x.alaw)
	for part := range slices.Chunk(audio, 57) { // lines of 76, RFC 2045 §6.8
		line("%s", base64.StdEncoding.EncodeToString(part))
	}
	line("--%s--", boundary)
	return []byte(s.String()), nil
}

// Quota implements imap.Mailbox: TS.46 §2.1.1 (Getquotaroot), voice in seconds.
func (x *visualBox) Quota() ([]imap.Resource, error) {
	_, list, err := x.messages()
	if err != nil {
		return nil, err
	}
	var used time.Duration
	for _, m := range list {
		used += m.Length
	}
	set := x.v.s.set
	most := time.Duration(set.MaxMessages) * set.MaxMessage
	kb := func(d time.Duration) int { return int(d.Seconds() * 32000 / 1024) } // as stored: 16 bit, 16000 Hz
	return []imap.Resource{{Name: "STORAGE", Used: kb(used), Limit: kb(most)}, {Name: "MESSAGE", Used: len(list), Limit: set.MaxMessages},
		{Name: "voice", Used: seconds(used), Limit: seconds(most)}}, nil
}

// The annotations of TS.46 §2.1.1 tables 6 and 7.
const (
	metaGreetings = "/private/VVM/GreetingTypesAllowed"
	metaAccept    = "/private/VVM/Accept"
)

// Metadata implements imap.Mailbox.
func (x *visualBox) Metadata(name string) (string, bool) {
	return "", strings.EqualFold(name, metaGreetings) // none
}

// SetMetadata implements imap.Mailbox: the formats the phone plays. Ours is sent if
// it names none we have.
func (x *visualBox) SetMetadata(name, value string) bool {
	if !strings.EqualFold(name, metaAccept) {
		return false
	}
	a, u := strings.Contains(value, "g711a"), strings.Contains(value, "g711u")
	if a != u {
		x.alaw = a
	}
	return true
}

// Command implements imap.Mailbox: TS.46 §2.3.1, a new PIN.
func (x *visualBox) Command(name, arguments string) (string, error) {
	if name != "XCHANGE_TUI_PWD" {
		return "", imap.NotAllowed
	}
	set, fields := x.v.s.set, strings.Fields(arguments)
	if len(fields) != 2 {
		return "", imap.No("unknown command")
	}
	pin, ok1 := strings.CutPrefix(fields[0], "PWD=")
	old, ok2 := strings.CutPrefix(fields[1], "OLD_PWD=")
	if !ok1 || !ok2 {
		return "", imap.No("unknown command")
	}
	b, _, err := x.messages()
	if err != nil {
		return "", err
	}
	// Without a PIN there is no old one to know: the user could set one by calling, too.
	if b.HasPIN() {
		who := "own " + x.id // as call.login
		if x.v.s.guard.blocked(who) {
			return "", imap.No("system error")
		}
		if !x.v.s.store.CheckPIN(x.id, old) {
			x.v.s.guard.failed(who)
			x.v.s.Counters.WrongPIN.Add(1)
			return "", imap.No("old password mismatch")
		}
		x.v.s.guard.passed(who)
	}
	switch {
	case !digits(pin):
		return "", imap.No("password contains invalid characters")
	case len(pin) < set.PINMin:
		return "", imap.No("password too short")
	case len(pin) > set.PINMax:
		return "", imap.No("password too long")
	}
	if err := x.v.s.store.SetPIN(x.id, pin); err != nil {
		x.v.s.log.Error("visual voicemail: PIN not saved", "mailbox", x.id, "err", err)
		return "", imap.No("system error")
	}
	x.v.s.log.Info("visual voicemail: PIN set", "mailbox", x.id)
	return "password changed successfully", nil
}

// Of the service.

// enter counts the calls that are in a mailbox.
func (s *Service) enter(box string, n int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.open[box] += n; s.open[box] <= 0 {
		delete(s.open, box)
	}
}

func (s *Service) listening(box string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.open[box] > 0
}

// VisualStatus is the state of visual voicemail.
type VisualStatus struct {
	Enabled, Connected             bool // Connected: with the SMSC
	Users                          int  // who have it active
	Sessions                       int  // IMAP connections
	Logins, LoginsRefused          uint64
	Requests, Answered, Sent, Lost uint64 // SMS: from phones, STATUS, SYNC; not taken by the SMSC
	Waiting                        int    // users to be told
}

// Visual returns the state of visual voicemail.
func (s *Service) Visual() (x VisualStatus) {
	v := s.visual
	if v == nil {
		return x
	}
	for _, b := range s.store.Boxes() {
		if b.Visual != nil && b.Visual.Active {
			x.Users++
		}
	}
	x.Connected = s.SMSCConnected()
	x.Enabled, x.Requests, x.Answered, x.Sent, x.Lost, x.Waiting = true, v.Requests.Load(), v.Answered.Load(), v.Sent.Load(), v.Refused.Load(), v.waiting()
	if v.imap != nil {
		x.Sessions, x.Logins, x.LoginsRefused = v.imap.Open(), v.imap.Counters.Logins.Load(), v.imap.Counters.Refused.Load()
	}
	return x
}

// StopVisual turns a user's visual voicemail off, as their phone can: for a phone
// that was lost. The phone may turn it on again by SMS.
func (s *Service) StopVisual(box string) error {
	b, _, err := s.store.Get(box)
	if err != nil || b.Visual == nil {
		return err
	}
	b, err = s.store.ChangeVisual(box, func(_ mailbox.Box, x *mailbox.Visual) {
		x.Password = newPassword()
		if x.Active {
			x.Active, x.Since = false, time.Now().UTC().Truncate(time.Second)
		}
	})
	if err != nil || s.visual == nil {
		return err
	}
	// §2.8.4.1: the phone is told when its status changes.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := s.visual.send(ctx, b.Visual, s.visual.status(b)); err != nil {
		s.log.Info("visual voicemail: the phone was not told that it is off", "to", b.Visual.Number, "err", err)
	}
	return nil
}

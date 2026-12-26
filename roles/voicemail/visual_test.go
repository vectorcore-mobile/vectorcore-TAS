package voicemail

import (
	"bufio"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"net"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"vectorcore-tas/internal/imap"
	"vectorcore-tas/internal/smpp"
	"vectorcore-tas/roles/voicemail/mailbox"
)

const vvm = "vvm.example.net"

func withVisual(f *fakeSMSC, change func(*VisualSettings)) func(*Settings) {
	return func(s *Settings) {
		s.SMSC = smscSettings(f.l.Addr().String())
		s.Visual = &VisualSettings{Server: vvm, Number: "15550", Phone: "+15550100086", Language: "eng", Port: 16500, Delay: 50 * time.Millisecond,
			IMAP: imap.Config{Listen: "127.0.0.1:0", Realm: vvm, MaxConnections: 20, MaxPerUser: 5, LoginTimeout: 5 * time.Second, IdleTimeout: 10 * time.Second, WriteTimeout: 5 * time.Second}}
		if change != nil {
			change(s.Visual)
		}
	}
}

// from is an SMS from a phone, as a deliver_sm.
func (f *fakeSMSC) from(t *testing.T, number string, esm, dcs byte, text string) {
	t.Helper()
	b := "\x00\x01\x01" + number + "\x00\x00\x0115550\x00" + string([]byte{esm, 0, 0, 0, 0, 0, 0, dcs, 0, byte(len(text))}) + text
	h := binary.BigEndian.AppendUint32(nil, uint32(16+len(b)))
	h = append(h, 0, 0, 0, 5, 0, 0, 0, 0, 0, 0, 0, 9)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.conn.Write(append(h, b...))
}

// texts puts the parts of our SMS together, each "number|port|text".
func (f *fakeSMSC) texts(t *testing.T) (out []string) {
	t.Helper()
	part := ""
	for _, x := range f.sms() {
		b, _ := hex.DecodeString(x)
		s := strings.SplitN(string(b[3:]), "\x00", 2)
		if s[0] != "15550" {
			t.Fatalf("%q", b)
		}
		to, rest, _ := strings.Cut(s[1][2:], "\x00")
		esm, dcs, text := rest[0], rest[7], rest[10:]
		if int(rest[9]) != len(text) || len(text) > 140 || dcs != 4 {
			t.Fatalf("%q", rest)
		}
		port, more := 0, false
		if esm == smpp.UserData {
			h := text[1 : 1+text[0]]
			text = text[1+text[0]:]
			for h != "" {
				v := h[2 : 2+h[1]]
				if h[0] == 5 {
					port = int(v[0])<<8 | int(v[1])
				} else if h[0] == 0 {
					more = v[1] != v[2]
				}
				h = h[2+h[1]:]
			}
		}
		if part += text; !more {
			out = append(out, fmt.Sprintf("%s|%d|%s", to, port, part))
			part = ""
		}
	}
	return out
}

func (f *fakeSMSC) wait(t *testing.T, n int) string {
	t.Helper()
	soon(t, fmt.Sprintf("SMS %d", n), func() bool { return len(f.texts(t)) >= n })
	l := f.texts(t)
	if len(l) != n {
		t.Fatalf("%d SMS: %q", len(l), l)
	}
	return l[n-1]
}

// android is what Android's client does over IMAP (AOSP Dialer, com.android.voicemail.impl).
type android struct {
	t   *testing.T
	c   net.Conn
	r   *bufio.Reader
	tag int
}

func (a *android) do(cmd string) string {
	a.t.Helper()
	a.tag++
	fmt.Fprintf(a.c, "%d %s\r\n", a.tag, cmd)
	all := ""
	for {
		l, err := a.r.ReadString('\n')
		if err != nil {
			a.t.Fatal(cmd, err)
		}
		all += l
		if i := strings.LastIndexByte(l, '{'); i >= 0 && strings.HasSuffix(l, "}\r\n") {
			n, _ := strconv.Atoi(l[i+1 : len(l)-3])
			b := make([]byte, n)
			io.ReadFull(a.r, b)
			all += string(b)
		}
		if strings.HasPrefix(l, strconv.Itoa(a.tag)+" ") {
			return all
		}
	}
}

func (a *android) must(cmd string) string {
	a.t.Helper()
	x := a.do(cmd)
	if !strings.Contains(x, fmt.Sprintf("%d OK", a.tag)) {
		a.t.Fatalf("%s: %s", cmd, x)
	}
	return x
}

func (r *rig) android(t *testing.T) *android {
	t.Helper()
	c, err := net.Dial("tcp", r.s.visual.imap.Addr())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	c.SetDeadline(time.Now().Add(20 * time.Second))
	a := &android{t: t, c: c, r: bufio.NewReader(c)}
	a.r.ReadString('\n')
	return a
}

func field(sms, name string) string {
	for f := range strings.SplitSeq(sms, ";") {
		if v, ok := strings.CutPrefix(f, name+"="); ok {
			return v
		}
	}
	return ""
}

func TestVisual(t *testing.T) {
	t.Parallel()
	f := newFakeSMSC(t, "127.0.0.1:0")
	r := newRig(t, withVisual(f, nil))
	soon(t, "connected", func() bool { return r.s.smsc.Bound() })
	const phone = "15550100001"
	r.put(t) // before the phone knows: no SMS

	// Off: the status says so, and there is no way in.
	f.from(t, phone, 0, 0, "STATUS")
	st := f.wait(t, 1)
	if !strings.HasPrefix(st, phone+"|16500|//VVM:STATUS:st=P;rc=0;srv="+vvm+";") {
		t.Fatal(st)
	}
	if a := r.android(t); !strings.Contains(a.do("LOGIN "+field(st, "u")+` "`+field(st, "pw")+`"`), "NO service is not activated") {
		t.Error("let in")
	}
	f.from(t, phone, 0, 0, "Activate:pv=11;ct=google.vvm.10")
	st = f.wait(t, 2)
	if want := phone + "|16500|//VVM:STATUS:st=R;rc=0;srv=" + vvm + ";tui=+15550100086;dn=15550;ipt=0;spt=0;u=" + phone + "@" + vvm + ";pw=" + field(st, "pw") +
		";lang=eng;g_len=0;vs_len=0;pw_len=4-8;smtp_u=0;smtp_pw=0;vtc=N;vt=0"; st != want || len(field(st, "pw")) != 26 {
		t.Fatalf("%s\n%s", st, want)
	}
	login := "LOGIN " + field(st, "u") + ` "` + field(st, "pw") + `"`

	// The first sync.
	a := r.android(t)
	a.must("CAPABILITY")
	a.must(login)
	a.must(`SELECT "INBOX"`)
	if x := a.must("UID SEARCH 1:* NOT DELETED"); !strings.HasPrefix(x, "* SEARCH 1\r\n") {
		t.Error(x)
	}
	x := a.must("UID FETCH 1 (UID FLAGS INTERNALDATE RFC822.SIZE BODY.PEEK[HEADER.FIELDS (date subject from content-type to cc message-id content-duration)] BODYSTRUCTURE)")
	for _, want := range []string{"FLAGS ()", "From: Unknown@" + vvm, "Content-Duration: 0", `(("AUDIO" "WAV" ("CODEC" "g711u") NIL NIL "BASE64" `, `"VOICE-MESSAGE" (`} {
		if !strings.Contains(x, want) {
			t.Errorf("%q is not in\n%s", want, x)
		}
	}
	x = a.must("UID FETCH 1 (UID BODY.PEEK[])")
	audio := regexp.MustCompile(`(?s)Content-Duration: 0\r\n\r\n([A-Za-z0-9+/=\r\n]+)\r\n--`).FindStringSubmatch(x)
	if audio == nil {
		t.Fatal(x)
	}
	if b, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(audio[1], "\r\n", "")); err != nil || len(b) != 58+800 || string(b[:4]) != "RIFF" || b[20] != 7 {
		t.Error(err, len(b))
	}
	if x := a.must(`GETQUOTAROOT "INBOX"`); !strings.Contains(x, `* QUOTA "" (STORAGE 3 468 MESSAGE 1 3 voice 0 15)`) {
		t.Error(x)
	}
	// Listened to on the phone: it knows, so there is no SMS.
	a.must(`UID STORE 1 +FLAGS.SILENT (\SEEN)`)
	if n, old := r.s.store.Count("tel:+" + phone); n != 0 || old != 1 {
		t.Error(n, old)
	}

	// A new message, from a caller.
	r.visualPut(t, mailbox.Message{From: "tel:+15550199", Received: time.Now()})
	if x := f.wait(t, 3); !regexp.MustCompile(`^` + phone + `\|16500\|//VVM:SYNC:ev=NM;id=2;c=1;t=v;s=15550199;dt=\d\d/\d\d/\d{4} \d\d:\d\d [+-]\d{4};l=0$`).MatchString(x) {
		t.Error(x)
	}
	r.visualPut(t, mailbox.Message{From: "tel:+15550199", Withheld: true, Received: time.Now()})
	if x := f.wait(t, 4); strings.Contains(x, "s=") || !strings.Contains(x, "id=3;c=2;t=v;dt=") {
		t.Error(x)
	}
	if x := a.must("NOOP"); !strings.Contains(x, "* 3 EXISTS") {
		t.Error(x)
	}
	if x := a.must("UID FETCH 2:3 BODY.PEEK[HEADER.FIELDS (FROM)]"); !strings.Contains(x, "From: 15550199@"+vvm) || !strings.Contains(x, "From: Unknown@"+vvm) {
		t.Error(x)
	}
	// Deleted on the phone.
	a.must(`UID STORE 1 +FLAGS.SILENT (\DELETED)`)
	if x := a.must("EXPUNGE"); !strings.Contains(x, "* 1 EXPUNGE") {
		t.Error(x)
	}

	// Heard in a call: one SMS, after the call.
	id := r.box(t).ID
	_, list, _ := r.s.store.Get(id)
	r.s.enter(id, 1)
	r.s.store.Heard(id, list[0].ID)
	r.s.store.Heard(id, list[1].ID)
	time.Sleep(300 * time.Millisecond)
	f.wait(t, 4)
	r.s.enter(id, -1)
	if x := f.wait(t, 5); x != phone+"|16500|//VVM:SYNC:ev=MBU;c=0" {
		t.Error(x)
	}
	soon(t, "noted", func() bool { v := r.box(t).Visual; return v.Changes == 2 && v.ToldChanges == 2 && v.ToldUID == 3 })

	// The PIN.
	a.must("XCHANGE_TUI_PWD PWD=4711 OLD_PWD=0")
	for cmd, want := range map[string]string{"PWD=1234 OLD_PWD=1": "old password mismatch", "PWD=123 OLD_PWD=4711": "password too short", "PWD=123456789 OLD_PWD=4711": "password too long",
		"PWD=12a4 OLD_PWD=4711": "password contains invalid characters", "PWD=1234": "unknown command"} {
		if x := a.do("XCHANGE_TUI_PWD " + cmd); !strings.Contains(x, "NO "+want+"\r\n") {
			t.Error(cmd, x)
		}
	}
	if !r.s.store.CheckPIN(id, "4711") {
		t.Error("PIN")
	}
	// Tried too often: not even the right one.
	for range 3 {
		a.do("XCHANGE_TUI_PWD PWD=1234 OLD_PWD=1")
	}
	if x := a.do("XCHANGE_TUI_PWD PWD=1234 OLD_PWD=4711"); !strings.Contains(x, "NO system error") {
		t.Error(x)
	}

	// Off: the session and the password are worth nothing now.
	f.from(t, phone, 0, 0, "Deactivate:pv=11;ct=google.vvm.10")
	if x := f.wait(t, 6); !strings.Contains(x, "st=P;rc=0") {
		t.Error(x)
	}
	if x := a.do("UID FETCH 2 FLAGS"); !strings.Contains(x, "NO service is not activated") {
		t.Error(x)
	}
	r.put(t)
	time.Sleep(200 * time.Millisecond)
	f.from(t, phone, 0, 0, "Activate:pv=11;ct=google.vvm.10")
	f.wait(t, 7)
	if x := a.do("UID FETCH 2 FLAGS"); !strings.Contains(x, "NO service is not activated") {
		t.Error("the session from before is let in again", x)
	}
	if x := r.android(t).do(login); !strings.Contains(x, "NO invalid password") {
		t.Error(x)
	}
	// Turned off by the operator.
	if err := r.s.StopVisual(id); err != nil {
		t.Error(err)
	}
	if x := f.wait(t, 8); !strings.Contains(x, "st=P") {
		t.Error(x)
	}
	if s := r.s.Visual(); s.Users != 0 || s.Requests != 4 || s.Answered != 4 || s.Sent != 3 || s.Lost != 0 || s.Waiting != 0 || s.Logins != 1 || s.LoginsRefused != 2 {
		t.Errorf("%+v", s)
	}
}

func (r *rig) visualPut(t *testing.T, m mailbox.Message) {
	t.Helper()
	rec, err := r.s.store.Record(r.box(t).ID)
	if err != nil {
		t.Fatal(err)
	}
	rec.Write(make([]int16, 1600))
	if _, err := rec.Keep(m, 0); err != nil {
		t.Fatal(err)
	}
}

// The ways a request comes, and who may ask.
func TestVisualRequests(t *testing.T) {
	t.Parallel()
	f := newFakeSMSC(t, "127.0.0.1:0")
	r := newRig(t, withVisual(f, func(v *VisualSettings) { v.Plus, v.ALaw = true, true }))
	soon(t, "connected", func() bool { return r.s.smsc.Bound() })
	const phone = "15550100001"
	// Protocol 1.3, to a port, with a prefix.
	f.from(t, phone, smpp.UserData, 4, "\x06\x05\x04\x40\x74\x40\x74Activate:pv=13;ct=abc;pt=5499;//ABC")
	if x := f.wait(t, 1); !strings.HasPrefix(x, phone+"|5499|//ABC:STATUS:st=R;rc=0;srv=2:"+vvm+";") {
		t.Error(x)
	}
	// Without a port; and 7 bit, packed.
	f.from(t, phone, 0, 0, string(pack("STATUS:pv=13;ct=abc;pt=0;//VVM:")))
	if x := f.wait(t, 2); !strings.HasPrefix(x, phone+"|0|//VVM:STATUS:st=R;") {
		t.Error(x)
	}
	r.visualPut(t, mailbox.Message{From: "tel:+15550199", Received: time.Now()})
	if x := f.wait(t, 3); !strings.Contains(x, ";s=+15550199;") {
		t.Error(x)
	}
	// Nobody we know; the HSS does not answer.
	f.from(t, "15559999", 0, 0, "Activate:pv=11;ct=abc")
	if x := f.wait(t, 4); x != "15559999|16500|//VVM:STATUS:st=U;rc=3" {
		t.Error(x)
	}
	r.hss.mu.Lock()
	r.hss.down = true
	r.hss.mu.Unlock()
	f.from(t, "15559999", 0, 0, "Activate:pv=11;ct=abc")
	if x := f.wait(t, 5); x != "15559999|16500|//VVM:STATUS:st=U;rc=1" {
		t.Error(x)
	}
	// Nonsense and names get no answer.
	f.from(t, phone, 0, 0, "Hello")
	f.from(t, "abc", 0, 0, "STATUS")
	time.Sleep(200 * time.Millisecond)
	f.wait(t, 5)
	if n := r.s.Visual().Requests; n != 4 {
		t.Error(n)
	}
	// A user name is the number of the phone that asked, not another of the user's.
	if _, err := r.s.store.Find("tel:+"+phone, []string{r.box(t).Home, "tel:+15550100099"}); err != nil {
		t.Fatal(err)
	}
	for user, want := range map[string]error{phone + "@" + vvm: nil, phone + "@VVM.example.net": nil, "15550100099@" + vvm: imap.UnknownUser, phone + "@x": imap.UnknownUser, "": imap.UnknownUser} {
		if _, _, err := r.s.visual.Account(user); err != want {
			t.Errorf("%q: %v", user, err)
		}
	}
}

// The SMSC has no room, or is away when a message comes.
func TestVisualLater(t *testing.T) {
	t.Parallel()
	f := newFakeSMSC(t, "127.0.0.1:0")
	r := newRig(t, func(s *Settings) {
		withVisual(f, nil)(s)
		s.SMS = &SMSSettings{From: "+15550100086", Count: true}
	})
	soon(t, "connected", func() bool { return r.s.smsc.Bound() })
	f.from(t, "15550100001", 0, 0, "Activate:pv=11;ct=abc")
	f.wait(t, 1)
	f.set(smpp.StatusQueueFull)
	r.visualPut(t, mailbox.Message{Received: time.Now()})
	soon(t, "tried", func() bool { return len(f.sms()) == 3 })
	f.set(0)
	soon(t, "sent", func() bool { return r.s.Visual().Sent == 1 })
	if l := f.sms(); len(l) != 4 || l[2] != l[3] {
		t.Error(l)
	}
	// The sign by SMS is not for a phone that shows the list.
	if s := r.s.SMS(); s.Sent != 0 || r.box(t).Told != 1 {
		t.Error(s)
	}
}

func pack(s string) (out []byte) {
	v, n := uint(0), 0
	for _, c := range []byte(s) {
		v |= uint(c) << n
		for n += 7; n >= 8; n -= 8 {
			out = append(out, byte(v))
			v >>= 8
		}
	}
	if n > 0 {
		out = append(out, byte(v))
	}
	return out
}

func TestParseRequest(t *testing.T) {
	for in, want := range map[string]request{
		"STATUS":                            {what: "STATUS"},
		"STATUS:pv=13;ct=a;pt=5499;//VVM":   {"STATUS", "a", "//VVM", 13, 5499, true, true},
		"Activate:pv=12;ct=a b;pt=0;//VVM:": {"Activate", "a b", "//VVM", 12, 0, true, true},
		"Deactivate:pv=11;ct=google.vvm.10": {"Deactivate", "google.vvm.10", "", 11, 0, false, true},
	} {
		if r, ok := parseRequest(in); !ok || r != want {
			t.Errorf("%s: %+v", in, r)
		}
		for n := range 9 { // every way the bits can end
			x := in + strings.Repeat(" ", n)
			if r, ok := requestOf(smpp.Message{Text: pack(x)}); !ok || r != want {
				t.Errorf("packed %q: %+v", x, r)
			}
		}
		var u []byte
		for _, c := range in {
			u = append(u, 0, byte(c))
		}
		if r, ok := requestOf(smpp.Message{Text: u, DataCoding: 8}); !ok || r != want {
			t.Errorf("UCS2 %s: %+v", in, r)
		}
	}
	// What vectorcore-smsc (a944262) makes of a text from a phone.
	smsc, _ := hex.DecodeString("c1313d6d0fd3cb3ab8bd178bedc6f4def9fd3eb3cb2ebbbded8ac100")
	if r, ok := requestOf(smpp.Message{Text: smsc}); !ok || r != (request{"Activate", "google.vvm.10", "", 11, 0, false, true}) {
		t.Errorf("%+v", r)
	}
	for _, in := range []string{"", "activate:pv=11", "Activate:pv=1", "Activate:pt=70000", "Activate:ct=" + strings.Repeat("x", 31), "STATUS:" + strings.Repeat("/", 31), "Activate:ct=a\nb", "STATUSX"} {
		if r, ok := parseRequest(in); ok {
			t.Errorf("%q: %+v", in, r)
		}
	}
	for _, m := range []smpp.Message{{ESMClass: smpp.UserData}, {ESMClass: smpp.UserData, Text: []byte{9, 1}}} {
		if _, ok := requestOf(m); ok {
			t.Error(m)
		}
	}
}

func TestSegments(t *testing.T) {
	text := []byte(strings.Repeat("0123456789", 30))
	for _, c := range []struct {
		n, port int
		sizes   []int
	}{{133, 16500, []int{140}}, {134, 16500, []int{140, 18}}, {140, 0, []int{140}}, {141, 0, []int{140, 13}}, {300, 1, []int{140, 140, 56}}} {
		var sizes []int
		all := ""
		for i, s := range segments(text[:c.n], c.port, 9) {
			sizes = append(sizes, len(s.text))
			if !s.header {
				all += string(s.text)
				continue
			}
			h := s.text[:1+s.text[0]]
			if len(c.sizes) > 1 && !strings.HasPrefix(string(h[1:]), string([]byte{0, 3, 9, byte(len(c.sizes)), byte(i + 1)})) || c.port > 0 && !strings.HasSuffix(string(h), string([]byte{5, 4, byte(c.port >> 8), byte(c.port), byte(c.port >> 8), byte(c.port)})) {
				t.Errorf("% x", h)
			}
			all += string(s.text[len(h):])
		}
		if !slices.Equal(sizes, c.sizes) || all != string(text[:c.n]) {
			t.Error(c, sizes)
		}
	}
}

func FuzzRequest(f *testing.F) {
	f.Add([]byte("Activate:pv=13;ct=a;pt=5499;//VVM"), byte(0), byte(0))
	f.Add([]byte("\x06\x05\x04\x40\x74\x40\x74STATUS"), byte(0x40), byte(4))
	f.Fuzz(func(t *testing.T, b []byte, esm, dcs byte) {
		r, ok := requestOf(smpp.Message{Text: b, ESMClass: esm, DataCoding: dcs})
		if ok && (len(r.prefix) > 30 || strings.ContainsAny(r.prefix, "\r\n;") || r.port > 65535) {
			t.Fatalf("%+v", r)
		}
	})
}

// A second phone of the same user: only turning it on there takes it over.
func TestVisualTwoPhones(t *testing.T) {
	t.Parallel()
	f := newFakeSMSC(t, "127.0.0.1:0")
	r := newRig(t, withVisual(f, nil))
	r.hss.mu.Lock()
	r.hss.users[0] = append(r.hss.users[0], "tel:+15550100003")
	r.hss.mu.Unlock()
	soon(t, "connected", func() bool { return r.s.smsc.Bound() })
	const one, two = "15550100001", "15550100003"
	f.from(t, one, 0, 0, "Activate:pv=11;ct=abc")
	pass := field(f.wait(t, 1), "pw")
	for i, what := range []string{"STATUS", "Deactivate:pv=11;ct=abc"} {
		f.from(t, two, 0, 0, what)
		x := f.wait(t, 2+i)
		if !strings.HasPrefix(x, two+"|") || !strings.Contains(x, "STATUS:st=P;") || field(x, "pw") == pass {
			t.Errorf("%s: %s", what, x)
		}
		if v := r.box(t).Visual; !v.Active || v.Number != one || v.Password != pass {
			t.Errorf("after %s: %+v", what, v)
		}
	}
	f.from(t, two, 0, 0, "Activate:pv=11;ct=abc")
	if x := f.wait(t, 4); !strings.Contains(x, "STATUS:st=R;") || r.box(t).Visual.Number != two || field(x, "pw") == pass {
		t.Error(x)
	}
}

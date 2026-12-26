package tas

import (
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/netip"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"go.yaml.in/yaml/v3"

	"vectorcore-tas/internal/proxy"
	"vectorcore-tas/internal/resolve"
	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
	"vectorcore-tas/roles/tas/numbering"
)

var (
	self   = netip.MustParseAddrPort("192.0.2.30:5060")
	scscf  = netip.MustParseAddrPort("192.0.2.20:6060")
	other  = netip.MustParseAddrPort("203.0.113.9:5060")
	timers = txn.Timers{T1: 500 * time.Millisecond, T2: 4 * time.Second, T4: 5 * time.Second, D: 33 * time.Second}
)

// The captured phones use the anonymised home domain and numbers of eleven
// digits starting 0000 (tools/anonymize_pcap.py keeps the length), so the test
// rules match those; config/tas.example.yaml has the real-world form.
const (
	home      = "ims.mnc001.mcc001.3gppnetwork.org"
	testRules = `
enabled: true
home_domains: [` + home + `]
prefixes: []
on_conflict: phone_context
default_class: home_local
caller_area: '^\+0000([0-9]{3})'
rules:
  - {name: eleven-digit, enabled: true, match: '^[0-9]{11}$', uri: 'tel:+{number}'}
  - {name: seven-digit, enabled: true, match: '^[2-9][0-9]{6}$', uri: 'tel:+0000{caller_area}{number}'}
  - {name: directory, enabled: true, match: '^411$', uri: 'sip:directory@services.example.net', service_access_number: true}
`
)

type noDNS struct{}

func (noDNS) LookupNAPTR(context.Context, string) ([]resolve.NAPTR, error) {
	return nil, errors.New("no")
}
func (noDNS) LookupSRV(context.Context, string, string, string) (string, []*net.SRV, error) {
	return "", nil, errors.New("no")
}
func (noDNS) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	return nil, errors.New("no")
}

type sent struct {
	dest transport.Dest
	m    *sip.Message
}

type rig struct {
	t   *testing.T
	tas *TAS
	l   *txn.Layer
	mu  sync.Mutex
	out []sent
}

func (r *rig) Send(d transport.Dest, b []byte, _ func(error)) {
	m, err := sip.ParseDatagram(b)
	if err != nil {
		r.t.Errorf("unreadable: %v", err)
		return
	}
	r.mu.Lock()
	r.out = append(r.out, sent{d, m})
	r.mu.Unlock()
}

func testSettings(t testing.TB, rules string) Settings {
	t.Helper()
	set := Settings{Addr: self, Names: []string{"tas.ims.example.net"}, IOI: "ims.example.net",
		DNSTimeout: time.Second, Timers: timers, Trusted: []netip.Prefix{netip.MustParsePrefix("192.0.2.20/32")}}
	if rules != "" {
		var c numbering.Config
		if err := yaml.Unmarshal([]byte(rules), &c); err != nil {
			t.Fatal(err)
		}
		var err error
		if set.Numbering, err = c.Settings(); err != nil {
			t.Fatal(err)
		}
	}
	return set
}

func newRig(t *testing.T, set Settings) *rig {
	r := &rig{t: t}
	log := slog.New(slog.DiscardHandler)
	r.tas = New(set, noDNS{}, log)
	p, err := proxy.New(proxy.Config{TimerC: 181 * time.Second, Schemes: schemes}, r.tas, log)
	if err != nil {
		t.Fatal(err)
	}
	if r.l, err = txn.New(txn.Config{SentBy: self, MaxTransactions: 100,
		ServerTimers: func(transport.Source) txn.Timers { return timers }, AtOnce: r.tas.AtOnce}, r, p, log); err != nil {
		t.Fatal(err)
	}
	p.Attach(r.l, r)
	return r
}

// send delivers a message from src and returns what was sent since, 100 Trying
// left out.
func (r *rig) send(src netip.AddrPort, m *sip.Message) []sent {
	r.t.Helper()
	r.l.HandleSIP(transport.Source{Network: "udp", Remote: src, Local: self}, m)
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []sent
	for _, s := range r.out {
		if s.m.StatusCode != 100 {
			out = append(out, s)
		}
	}
	r.out = nil
	return out
}

func parse(t testing.TB, text string) *sip.Message {
	t.Helper()
	m, err := sip.ParseDatagram([]byte(strings.ReplaceAll(text, "\n", "\r\n")))
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func request(method, ruri, branch, extra string) string {
	return method + ` ` + ruri + ` SIP/2.0
Via: SIP/2.0/UDP 192.0.2.20:6060;branch=z9hG4bK` + branch + `
Max-Forwards: 70
From: <sip:+00001234266@` + home + `>;tag=a1
To: <` + ruri + `>
Call-ID: c-` + branch + `@192.0.2.20
CSeq: 1 ` + method + `
` + extra + `Content-Length: 0

`
}

// iscRequest is an initial request as the S-CSCF sends it to an AS: TS 24.229
// §5.4.3.2 step 5 — the AS URI on top of Route, then the S-CSCF's own URI
// with its token; P-Served-User (RFC 5502), a P-Charging-Vector with the type 3
// orig-ioi (vectorcore-IMS roles/scscf/as.go).
func iscRequest(t testing.TB, method, ruri, branch, module, sescase string) *sip.Message {
	extra := "Route: <sip:tas.ims.example.net:5060;lr;module=" + module + ">, <sip:192.0.2.20:6060;lr;orig;odi=tok1>\n" +
		"P-Served-User: <sip:+00001234266@" + home + ">;sescase=" + sescase + ";regstate=reg\n" +
		"P-Charging-Vector: icid-value=icid1;orig-ioi=\"Type 3" + home + "\"\n"
	return parse(t, request(method, ruri, branch, extra))
}

// one checks that exactly one message went out and returns it.
func one(t *testing.T, out []sent) sent {
	t.Helper()
	if len(out) != 1 {
		var got []string
		for _, s := range out {
			got = append(got, s.m.Method+strconv.Itoa(s.m.StatusCode))
		}
		t.Fatalf("sent %v, want one message", got)
	}
	return out[0]
}

func code(t *testing.T, out []sent, want int) *sip.Message {
	t.Helper()
	s := one(t, out)
	if s.m.StatusCode != want {
		t.Fatalf("got %d %s, want %d", s.m.StatusCode, s.m.Method, want)
	}
	return s.m
}

// Requests that name no module are answered as by a plain UAS (M0 behaviour).
func TestLocalRequests(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, testSettings(t, ""))
		res := code(t, r.send(scscf, parse(t, request("OPTIONS", "sip:192.0.2.30:5060", "o1", ""))), 200)
		if res.Get("Allow") != allow || !strings.Contains(res.Get("To"), "tag=") {
			t.Errorf("200: Allow %q To %q", res.Get("Allow"), res.Get("To"))
		}
		res = code(t, r.send(scscf, parse(t, request("OPTIONS", "sip:192.0.2.30:5060", "o2", "Require: foo, bar\n"))), 420)
		if res.Get("Unsupported") != "foo, bar" {
			t.Errorf("Unsupported %q", res.Get("Unsupported"))
		}
		res = code(t, r.send(scscf, parse(t, request("MESSAGE", "sip:192.0.2.30:5060", "m1", ""))), 405)
		if res.Get("Allow") != allow {
			t.Errorf("405: Allow %q", res.Get("Allow"))
		}
		code(t, r.send(scscf, parse(t, request("FOO", "sip:192.0.2.30:5060", "f1", ""))), 501)
		code(t, r.send(scscf, parse(t, request("INVITE", "sip:192.0.2.30:5060", "i1", ""))), 405)
		// RFC 3261 §15.1.2 — a BYE of no dialog (lab: crossing ours on a merge).
		code(t, r.send(scscf, parse(t, request("BYE", "sip:192.0.2.30:5060", "b1", ""))), 481)
		// RFC 3261 §9.2 — a CANCEL matching the INVITE transaction gets 200.
		code(t, r.send(scscf, parse(t, request("CANCEL", "sip:192.0.2.30:5060", "i1", ""))), 200)
		// An unmatched CANCEL or ACK is not forwarded anywhere.
		if out := r.send(scscf, parse(t, request("CANCEL", "sip:192.0.2.30:5060", "x9", ""))); len(out) != 0 {
			t.Errorf("unmatched CANCEL: %d sent", len(out))
		}
		if out := r.send(scscf, parse(t, request("ACK", "sip:192.0.2.30:5060", "a7", ""))); len(out) != 0 {
			t.Errorf("ACK: %d sent", len(out))
		}
		c := &r.tas.Counters
		if c.Options.Load() != 1 || c.Rejected.Load() != 5 {
			t.Errorf("counters: options %d rejected %d", c.Options.Load(), c.Rejected.Load())
		}
	})
}

// readPcap reads the output of tools/anonymize_pcap.py (raw IPv4) and returns
// the SIP message of frame n.
// ref: internal/proxy/replay_test.go readPcap.
func readFrame(t *testing.T, name string, frame int) *sip.Message {
	t.Helper()
	b, err := os.ReadFile("../../testdata/pcaps/" + name)
	if err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	for n, b := 1, b[24:]; len(b) >= 16; n++ {
		size := int(le.Uint32(b[8:]))
		ip := b[16 : 16+size]
		b = b[16+size:]
		if n != frame {
			continue
		}
		l4 := ip[20:]
		data := l4[8:]
		if ip[9] == 6 {
			data = l4[20:]
		}
		m, err := sip.ParseDatagram(data)
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	t.Fatalf("%s: no frame %d", name, frame)
	return nil
}

// The Request-URIs our phones send for a national number (§5.7.1.7.1 item 2),
// in an ISC request: translated, sent back to the S-CSCF on its Route, IOIs as
// §5.7.4 says, responses passed back.
func TestNumberingFromCaptures(t *testing.T) {
	for _, c := range []struct {
		pcap  string
		frame int
	}{
		{"volte-iphone-mo-remote-bye.pcap", 20},        // pcap: frame 20, INVITE from an iPhone
		{"volte-nokia-udp-register-tcp-call.pcap", 41}, // pcap: frame 41, INVITE from a Nokia
	} {
		t.Run(c.pcap, func(t *testing.T) {
			captured := readFrame(t, c.pcap, c.frame)
			ruri := captured.RequestURI
			if !strings.HasPrefix(ruri, "tel:") || !strings.Contains(ruri, ";phone-context="+home) {
				t.Fatalf("frame %d: Request-URI %q is not the expected form", c.frame, ruri)
			}
			number, _, _ := strings.Cut(strings.TrimPrefix(ruri, "tel:"), ";")
			synctest.Test(t, func(t *testing.T) {
				r := newRig(t, testSettings(t, testRules))
				out := one(t, r.send(scscf, iscRequest(t, "INVITE", ruri, "n1", "numbering", "orig")))
				fwd := out.m
				if out.dest.Addr != scscf || fwd.Method != "INVITE" {
					t.Fatalf("sent %s to %v", fwd.Method, out.dest.Addr)
				}
				if fwd.RequestURI != "tel:+"+number {
					t.Errorf("Request-URI %q, want tel:+%s", fwd.RequestURI, number)
				}
				// §5.7.4 — our Route entry removed; the S-CSCF's kept.
				if routes, _ := fwd.List("Route"); len(routes) != 1 || routes[0] != "<sip:192.0.2.20:6060;lr;orig;odi=tok1>" {
					t.Errorf("Route %q", routes)
				}
				if fwd.Get("Max-Forwards") != "69" || fwd.Count("Via") != 2 || fwd.Get("Record-Route") != "" {
					t.Errorf("Max-Forwards %q, %d Via, Record-Route %q", fwd.Get("Max-Forwards"), fwd.Count("Via"), fwd.Get("Record-Route"))
				}
				if pcv := fwd.Get("P-Charging-Vector"); pcv != `icid-value=icid1;orig-ioi="Type 3ims.example.net"` {
					t.Errorf("request P-Charging-Vector %q", pcv)
				}
				if fwd.Get("History-Info") != "" {
					t.Errorf("History-Info added for a number that is no service access number")
				}
				// The response from the S-CSCF comes back to the S-CSCF.
				resp := sip.NewResponse(fwd, 180, "far")
				resp.Set("P-Charging-Vector", `icid-value=icid1;orig-ioi=x;term-ioi=y`)
				back := one(t, r.send(scscf, resp))
				if back.m.StatusCode != 180 || back.dest.Addr != scscf {
					t.Fatalf("response %d to %v", back.m.StatusCode, back.dest.Addr)
				}
				if pcv := back.m.Get("P-Charging-Vector"); pcv != `icid-value=icid1;orig-ioi="Type 3`+home+`";term-ioi="Type 3ims.example.net"` {
					t.Errorf("response P-Charging-Vector %q", pcv)
				}
				if r.tas.Counters.Translated.Load() != 1 {
					t.Error("Translated counter")
				}
			})
		})
	}
}

func TestNumberingCases(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, testSettings(t, testRules))
		// No rule matches: passed on unchanged (operator decision 2026-12-10).
		ruri := "tel:12;phone-context=" + home
		fwd := one(t, r.send(scscf, iscRequest(t, "INVITE", ruri, "u1", "numbering", "orig"))).m
		if fwd.RequestURI != ruri {
			t.Errorf("unmatched: Request-URI %q", fwd.RequestURI)
		}
		// Terminating session case: passed on unchanged.
		ruri = "tel:00001234567;phone-context=" + home
		fwd = one(t, r.send(scscf, iscRequest(t, "INVITE", ruri, "u2", "numbering", "term"))).m
		if fwd.RequestURI != ruri {
			t.Errorf("term: Request-URI %q", fwd.RequestURI)
		}
		// Seven digits with the caller's area code.
		fwd = one(t, r.send(scscf, iscRequest(t, "MESSAGE", "tel:5550123;phone-context="+home, "u3", "numbering", "orig"))).m
		if fwd.RequestURI != "tel:+00001235550123" {
			t.Errorf("seven digits: Request-URI %q", fwd.RequestURI)
		}
		// §5.7.1.22 — a service access number: cause=380 and History-Info (RFC 7044).
		ruri = "tel:411;phone-context=" + home
		fwd = one(t, r.send(scscf, iscRequest(t, "INVITE", ruri, "u4", "numbering", "orig"))).m
		target := "sip:directory@services.example.net;cause=380"
		if fwd.RequestURI != target {
			t.Errorf("service access: Request-URI %q", fwd.RequestURI)
		}
		hi, _ := fwd.List("History-Info")
		want := []string{"<" + ruri + ">;index=1", "<" + target + ">;index=1.1;mp=1"}
		if strings.Join(hi, "|") != strings.Join(want, "|") {
			t.Errorf("History-Info %q, want %q", hi, want)
		}
		if c := &r.tas.Counters; c.Translated.Load() != 2 || c.NotTranslated.Load() != 2 {
			t.Errorf("counters: translated %d, not %d", c.Translated.Load(), c.NotTranslated.Load())
		}
	})
}

// RFC 7044 §9.1, §10.3 — History-Info already present.
func TestRetarget(t *testing.T) {
	for _, c := range []struct {
		before, want []string
	}{
		{nil, []string{"<tel:411>;index=1", "<sip:x@y>;index=1.1;mp=1"}},
		{[]string{"<tel:411>;index=1.2"}, []string{"<tel:411>;index=1.2", "<sip:x@y>;index=1.2.1;mp=1.2"}},
		{[]string{"<sip:a@b>;index=1.1"}, []string{"<sip:a@b>;index=1.1", "<tel:411>;index=1.1.0", "<sip:x@y>;index=1.1.0.1;mp=1.1.0"}},
		{[]string{"<sip:a@b>"}, []string{"<sip:a@b>"}}, // no index: refused, unchanged
	} {
		m := parse(t, request("INVITE", "tel:411", "h1", ""))
		for _, h := range c.before {
			m.Add("History-Info", h)
		}
		retarget(m, "sip:x@y")
		got, _ := m.List("History-Info")
		if strings.Join(got, "|") != strings.Join(c.want, "|") {
			t.Errorf("%q: got %q, want %q", c.before, got, c.want)
		}
	}
}

func TestModuleRefusals(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ruri := "tel:00001234567;phone-context=" + home
		r := newRig(t, testSettings(t, testRules))
		// Not from a trusted S-CSCF.
		code(t, r.send(other, iscRequest(t, "INVITE", ruri, "r1", "numbering", "orig")), 403)
		// An unknown module: 503, so that the S-CSCF applies default handling.
		code(t, r.send(scscf, iscRequest(t, "INVITE", ruri, "r2", "cnam", "orig")), 503)
		// The module switched off.
		r.tas.Apply(testSettings(t, ""))
		code(t, r.send(scscf, iscRequest(t, "INVITE", ruri, "r3", "numbering", "orig")), 503)
	})
}

// TS 24.229 §5.4.3.2 b): a 100 before the 503 would keep the S-CSCF from going on
// without the module (seen in the lab 2026-12-26: every call failed).
func TestNo100WhenOff(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t, testSettings(t, testRules))
		first := func(module, branch string) int {
			t.Helper()
			m := iscRequest(t, "INVITE", "tel:00001234567;phone-context="+home, branch, module, "orig")
			r.l.HandleSIP(transport.Source{Network: "udp", Remote: scscf, Local: self}, m)
			synctest.Wait()
			r.mu.Lock()
			defer r.mu.Unlock()
			out := r.out
			r.out = nil
			if len(out) == 0 {
				t.Fatal("no answer")
			}
			return out[0].m.StatusCode
		}
		for i, module := range []string{"mmtel", "announcements", "ussd", "charging", "cnam"} {
			if c := first(module, fmt.Sprint("off", i)); c != 503 {
				t.Errorf("%s is off: %d comes first, want 503", module, c)
			}
		}
		if c := first("numbering", "on"); c != 100 {
			t.Errorf("numbering is on: %d comes first, want 100", c)
		}
	})
}

func FuzzRetarget(f *testing.F) {
	f.Add("tel:411", "<sip:a@b>;index=1.1")
	f.Add("sip:x@y", "")
	f.Fuzz(func(t *testing.T, ruri, hi string) {
		if _, err := sip.ParseURI(ruri); err != nil {
			return // the proxy core answers 400 before a module sees it
		}
		m := &sip.Message{Method: "INVITE", RequestURI: ruri}
		if hi != "" {
			m.Add("History-Info", hi)
		}
		before := m.Count("History-Info")
		if !retarget(m, "sip:x@y;cause=380") {
			if m.Count("History-Info") != before {
				t.Fatal("entries added after a refusal")
			}
			return
		}
		l, err := m.List("History-Info")
		if err != nil || len(l) < 2 {
			t.Fatalf("%d entries, %v", len(l), err)
		}
		for _, e := range l[before:] {
			n, err := sip.ParseNameAddr(e)
			if idx, _ := n.Params.Get("index"); err != nil || !validIndex(idx) {
				t.Fatalf("added %q", e)
			}
		}
	})
}

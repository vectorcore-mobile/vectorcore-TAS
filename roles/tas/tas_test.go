package tas

import (
	"log/slog"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"vectorcore-tas/internal/sip"
	"vectorcore-tas/internal/transport"
	"vectorcore-tas/internal/txn"
)

var (
	self  = netip.MustParseAddrPort("192.0.2.30:5060")
	scscf = netip.MustParseAddrPort("192.0.2.20:6060")
	// TS 24.229 table 7.7.1 values, as in config/tas.example.yaml.
	timers = txn.Timers{T1: 500 * time.Millisecond, T2: 4 * time.Second, T4: 5 * time.Second, D: 33 * time.Second}
)

type rig struct {
	t   *testing.T
	tas *TAS
	l   *txn.Layer
	mu  sync.Mutex
	out []*sip.Message
}

func (r *rig) Send(_ transport.Dest, b []byte, _ func(error)) {
	m, err := sip.ParseDatagram(b)
	if err != nil {
		r.t.Errorf("unreadable: %v", err)
		return
	}
	r.mu.Lock()
	r.out = append(r.out, m)
	r.mu.Unlock()
}

func newRig(t *testing.T) *rig {
	r := &rig{t: t}
	log := slog.New(slog.DiscardHandler)
	r.tas = New(log)
	var err error
	if r.l, err = txn.New(txn.Config{SentBy: self, MaxTransactions: 100,
		ServerTimers: func(transport.Source) txn.Timers { return timers }}, r, r.tas, log); err != nil {
		t.Fatal(err)
	}
	r.tas.Attach(r.l)
	return r
}

// send delivers a request and returns the responses sent since.
func (r *rig) send(text string) []*sip.Message {
	r.t.Helper()
	m, err := sip.ParseDatagram([]byte(strings.ReplaceAll(text, "\n", "\r\n")))
	if err != nil {
		r.t.Fatal(err)
	}
	r.l.HandleSIP(transport.Source{Network: "udp", Remote: scscf, Local: self}, m)
	synctest.Wait()
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.out
	r.out = nil
	return out
}

func request(method, branch, extra string) string {
	return method + ` sip:192.0.2.30:5060 SIP/2.0
Via: SIP/2.0/UDP 192.0.2.20:6060;branch=z9hG4bK` + branch + `
Max-Forwards: 70
From: <sip:scscf.ims.example.net>;tag=a1
To: <sip:192.0.2.30:5060>
Call-ID: c1@192.0.2.20
CSeq: 1 ` + method + `
` + extra + `Content-Length: 0

`
}

// one checks that exactly one response came, with code.
func one(t *testing.T, out []*sip.Message, code int) *sip.Message {
	t.Helper()
	if len(out) != 1 || out[0].StatusCode != code {
		var got []int
		for _, m := range out {
			got = append(got, m.StatusCode)
		}
		t.Fatalf("responses %v, want one %d", got, code)
	}
	return out[0]
}

func TestOptions(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		res := one(t, r.send(request("OPTIONS", "o1", "")), 200)
		if res.Get("Allow") != allow {
			t.Errorf("Allow %q", res.Get("Allow"))
		}
		if res.Get("Call-ID") != "c1@192.0.2.20" || !strings.Contains(res.Get("To"), "tag=") {
			t.Errorf("response headers: %q %q", res.Get("Call-ID"), res.Get("To"))
		}
		if r.tas.Counters.Options.Load() != 1 {
			t.Error("Options counter")
		}
	})
}

func TestRequire(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		res := one(t, r.send(request("OPTIONS", "o2", "Require: foo, bar\n")), 420)
		if res.Get("Unsupported") != "foo, bar" {
			t.Errorf("Unsupported %q", res.Get("Unsupported"))
		}
	})
}

func TestOtherMethods(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		res := one(t, r.send(request("MESSAGE", "m1", "")), 405)
		if res.Get("Allow") != allow {
			t.Errorf("Allow %q", res.Get("Allow"))
		}
		res = one(t, r.send(request("FOO", "f1", "")), 501)
		if res.Get("Allow") != "" {
			t.Errorf("Allow in 501: %q", res.Get("Allow"))
		}
		if r.tas.Counters.Rejected.Load() != 2 {
			t.Error("Rejected counter")
		}
	})
}

func TestInviteAndCancel(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		r := newRig(t)
		// The transaction layer may send 100 first (RFC 3261 §17.2.1).
		var final []*sip.Message
		for _, m := range r.send(request("INVITE", "i1", "")) {
			if m.StatusCode != 100 {
				final = append(final, m)
			}
		}
		one(t, final, 405)
		// RFC 3261 §9.2: a CANCEL matching the INVITE transaction gets 200.
		one(t, r.send(request("CANCEL", "i1", "")), 200)
		// One that matches nothing gets 481.
		one(t, r.send(request("CANCEL", "x9", "")), 481)
		// An ACK outside a transaction gets nothing.
		if out := r.send(request("ACK", "a7", "")); len(out) != 0 {
			t.Errorf("ACK answered: %d", len(out))
		}
	})
}
